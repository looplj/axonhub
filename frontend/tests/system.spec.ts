import { test, expect } from '@playwright/test'
import { gotoAndEnsureAuth, waitForGraphQLOperation } from './auth.utils'

test.describe('Admin System Management', () => {
  test.beforeEach(async ({ page }) => {
    await gotoAndEnsureAuth(page, '/system')
  })

  test('can view system tabs and update brand settings', async ({ page }) => {
    await expect(
      page.getByRole('heading', { name: /System|系统/i }).first()
    ).toBeVisible()

    const brandTab = page.getByRole('tab', { name: /Brand|品牌/i })
    await brandTab.click()
    await expect(brandTab).toHaveAttribute('aria-selected', 'true')

    const brandInput = page.getByLabel(/Brand Name|品牌名称/i)
    await expect(brandInput).toBeVisible()

    const originalValue = await brandInput.inputValue()
    const newValue = originalValue.includes('pw-test')
      ? `${originalValue}-${Date.now().toString().slice(-4)}`
      : `pw-test-${Date.now().toString().slice(-4)}`

    await brandInput.fill(newValue)
    const saveButton = page.getByRole('button', { name: /Save Settings|保存设置/i })
    await expect(saveButton).toBeEnabled()

    await Promise.all([
      waitForGraphQLOperation(page, 'UpdateBrandSettings'),
      saveButton.click()
    ])

    await expect(brandInput).toHaveValue(newValue)

    if (newValue !== originalValue) {
      await brandInput.fill(originalValue)
      const revertButton = page.getByRole('button', { name: /Save Settings|保存设置/i })
      await expect(revertButton).toBeEnabled()
      await Promise.all([
        waitForGraphQLOperation(page, 'UpdateBrandSettings'),
        revertButton.click()
      ])
      await expect(brandInput).toHaveValue(originalValue)
    }
  })

  test('storage settings live on the operations page', async ({ page }) => {
    await page.goto('/system/operations?tab=storage')
    await expect(page.locator('#default-data-storage')).toBeVisible()
  })

  test('request-body Zstd sends only explicit changes and shows saved state after reload', async ({ page }) => {
    const skipTour = page.getByTestId('onboarding-skip-tour')
    await page.addLocatorHandler(skipTour, () => skipTour.click())
    let policy = {
      storeChunks: false,
      livePreview: false,
      storeRequestBody: true,
      requestBodyZstd: true,
      storeResponseBody: true,
      cleanupOptions: [],
    }
    let rejectSave = false
    const updates: Array<Partial<typeof policy>> = []
    await page.route('**/admin/graphql', async (route) => {
      const { operationName, variables } = route.request().postDataJSON()
      if (operationName === 'StoragePolicy') {
        return route.fulfill({ json: { data: { storagePolicy: policy } } })
      }
      if (operationName === 'UpdateStoragePolicy') {
        updates.push(variables.input)
        if (rejectSave) return route.fulfill({ json: { errors: [{ message: 'Update rejected' }] } })
        policy = { ...policy, ...variables.input }
        return route.fulfill({ json: { data: { updateStoragePolicy: true } } })
      }
      return route.fallback()
    })

    await page.goto('/system/operations?tab=storage')
    const compression = page.getByTestId('storage-policy-request-body-zstd')
    const requestBodies = page.getByRole('switch', { name: /Store Request Body|存储请求体/i })
    const save = page.getByTestId('storage-policy-save')
    await expect(compression).toBeChecked()
    await expect(save).toBeDisabled()

    await compression.click()
    await compression.click()
    await expect(save).toBeDisabled()

    await page.locator('#storage-policy-store-response-body').click()
    await save.click()
    await expect.poll(() => updates.length).toBe(1)
    expect(updates[0]).toMatchObject({ storeResponseBody: false })
    expect(updates[0]).not.toHaveProperty('requestBodyZstd')
    await expect(compression).toBeChecked()

    await requestBodies.click()
    await expect(compression).toBeDisabled()
    await expect(compression).toBeChecked()
    await save.click()
    await expect.poll(() => updates.length).toBe(2)
    expect(updates[1]).not.toHaveProperty('requestBodyZstd')

    await requestBodies.click()
    await compression.click()
    rejectSave = true
    await save.click()
    await expect(page.getByRole('alert').filter({ hasText: /Failed to update system settings|系统设置更新失败/i })).toBeVisible()
    await expect(page.getByText(/You have unsaved changes|您有未保存的更改/i)).toBeVisible()
    await expect(save).toBeEnabled()
    expect(updates[2]).toMatchObject({ storeRequestBody: true, requestBodyZstd: false })

    rejectSave = false
    await save.click()
    await expect.poll(() => updates.length).toBe(4)
    expect(updates[3]).toMatchObject({ storeRequestBody: true, requestBodyZstd: false })
    await expect(page.getByText(/You have unsaved changes|您有未保存的更改/i)).toBeHidden()
    await expect(save).toBeDisabled()
    await page.reload()
    await expect(compression).toBeEnabled()
    await expect(compression).not.toBeChecked()
    await expect(compression).toHaveAccessibleDescription(/Older instances still cannot read already-compressed chunks|旧版实例仍无法读取已压缩的分块/i)
    await expect(save).toBeDisabled()
  })
  test('can control provider quota collection with existing system settings UI', async ({ page }) => {
    await page.goto('/system/requests?tab=quota')

    const title = page.getByText(/^(Provider Quota Collection|提供商配额采集)$/i)
    await expect(title).toBeVisible()

    const collectionCard = title.locator('xpath=ancestor::*[@data-slot="card"]')
    const globalSwitch = collectionCard.getByRole('switch', { name: /Enable Provider Quota Collection|启用提供商配额采集/i })
    const minimaxSwitch = collectionCard.getByRole('switch', { name: /MiniMax/i })
    const saveButton = collectionCard.getByRole('button', { name: /Save|保存/i })
    const originalGlobal = await globalSwitch.isChecked()
    const originalMinimax = await minimaxSwitch.isChecked()

    try {
      if (!originalGlobal) await globalSwitch.click()
      await expect(minimaxSwitch).toBeEnabled()

      await globalSwitch.click()
      await expect(minimaxSwitch).toBeDisabled()
      await globalSwitch.click()

      await minimaxSwitch.click()
      await Promise.all([
        waitForGraphQLOperation(page, 'UpdateProviderQuotaCollectionSettings'),
        saveButton.click()
      ])
    } finally {
      if (!(await globalSwitch.isChecked())) await globalSwitch.click()
      if ((await minimaxSwitch.isChecked()) !== originalMinimax) await minimaxSwitch.click()
      if ((await globalSwitch.isChecked()) !== originalGlobal) await globalSwitch.click()

      await Promise.all([
        waitForGraphQLOperation(page, 'UpdateProviderQuotaCollectionSettings'),
        saveButton.click()
      ])

      await expect(globalSwitch).toBeChecked({ checked: originalGlobal })
      await expect(minimaxSwitch).toBeChecked({ checked: originalMinimax })
    }
  })
})
