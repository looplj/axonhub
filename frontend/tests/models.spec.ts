import { test, expect, type Page, type Request } from '@playwright/test'
import { gotoAndEnsureAuth, waitForGraphQLOperation } from './auth.utils'

function isGraphQLOperation(request: Request, operationName: string) {
  if (!request.url().includes('/admin/graphql') || request.method() !== 'POST') return false
  try {
    return request.postDataJSON()?.operationName === operationName
  } catch {
    return false
  }
}

async function captureGraphQL(page: Page, operationName: string, action: () => Promise<unknown>) {
  const [request, response] = await Promise.all([
    page.waitForRequest((request) => isGraphQLOperation(request, operationName)),
    page.waitForResponse((response) => isGraphQLOperation(response.request(), operationName)),
    action(),
  ])
  const body = await response.json()
  expect(body.errors, `${operationName} errors`).toBeUndefined()
  return { variables: request.postDataJSON().variables, data: body.data }
}

test.describe('Admin Models Management', () => {
  test.beforeEach(async ({ page }) => {
    test.setTimeout(60000)
    await gotoAndEnsureAuth(page, '/models')

    const modelsTable = page.getByTestId('models-table')
    await modelsTable.waitFor({ state: 'visible', timeout: 20000 })

    // Handle driver.js onboarding overlay (it has allowClose: false, so Escape won't work)
    const driverOverlay = page.locator('#driver-popover-content')
    if (await driverOverlay.isVisible().catch(() => false)) {
      // Click the highlighted settings button to dismiss the onboarding
      const settingsButton = page.locator('[data-settings-button]')
      if (await settingsButton.isVisible().catch(() => false)) {
        await settingsButton.click()
        await page.waitForTimeout(500)
      }
      // Wait for driver overlay to disappear
      await expect(driverOverlay).not.toBeVisible({ timeout: 5000 }).catch(() => {})
    }

    // Close any dialog that may have opened (e.g., settings dialog from clicking the button)
    const settingsDialog = page.getByRole('dialog').filter({ hasText: /Model Settings|模型设置/i })
    if (await settingsDialog.isVisible().catch(() => false)) {
      await page.keyboard.press('Escape')
      await expect(settingsDialog).not.toBeVisible({ timeout: 5000 }).catch(() => {})
    }
  })

  test('can create, edit, filter, toggle status, and delete a model', async ({ page }) => {
    const uniqueSuffix = Date.now().toString().slice(-6)
    const baseName = `pw-model-${uniqueSuffix}`
    const updatedName = `${baseName}-updated`

    // Open create dialog
    const createButton = page
      .getByRole('button', { name: /Add Model|创建模型|新增模型|创建|Add/i })
      .first()
    await expect(createButton).toBeVisible()
    await createButton.click()

    const dialog = page.locator('[data-slot="dialog-content"]')
    await expect(dialog).toBeVisible()

    // Select developer
    const developerCombo = dialog.locator('[role="combobox"]').first()
    await developerCombo.click()
    const developerOption = page
      .getByRole('option', { name: /Moonshot AI|Moonshot/i })
      .or(page.getByRole('option', { name: /OpenAI/i }))
      .first()
    await developerOption.click()

    // Select a modelId from provider list
    const modelIdInput = dialog.getByPlaceholder(/model id/i).first()
    await modelIdInput.click()
    await modelIdInput.fill('kimi')
    const modelOption = page.getByRole('option', { name: /kimi-k2-thinking/i }).first()
    await expect(modelOption).toBeVisible()
    await modelOption.click()

    // Override default name/group with deterministic values
    const nameInput = dialog.getByLabel(/Name|名称/i)
    await nameInput.fill(baseName)
    const groupInput = dialog.getByLabel(/Group|分组/i)
    await groupInput.fill(`group-${uniqueSuffix}`)
    const remarkInput = dialog.getByLabel(/Remark|备注/i)
    if (await remarkInput.count()) {
      await remarkInput.fill('Created via Playwright E2E')
    }

    await Promise.all([
      waitForGraphQLOperation(page, 'CreateModel'),
      dialog.getByRole('button', { name: /Create|创建|保存|Save/i }).last().click(),
    ])
    await expect(dialog).not.toBeVisible({ timeout: 20000 })
    await waitForGraphQLOperation(page, 'GetModels')

    const modelsTable = page.getByTestId('models-table')
    const createdRow = modelsTable.locator('tbody tr').filter({ hasText: baseName })
    await expect(createdRow).toBeVisible({ timeout: 20000 })

    // Edit the created model
    const rowActions = createdRow.getByTestId('row-actions').first()
    await rowActions.click()
    const editMenuItem = page.getByRole('menuitem', { name: /Edit|编辑/i }).first()
    await editMenuItem.click()

    const editDialog = page.getByRole('dialog').filter({ hasText: /Edit Model|编辑/i }).first()
    await expect(editDialog).toBeVisible()
    const editNameInput = editDialog.getByLabel(/Name|名称/i)
    await editNameInput.fill(updatedName)

    await Promise.all([
      waitForGraphQLOperation(page, 'UpdateModel'),
      editDialog.getByRole('button', { name: /Save|保存|Update|更新/i }).last().click(),
    ])
    await expect(editDialog).not.toBeVisible({ timeout: 20000 })
    await waitForGraphQLOperation(page, 'GetModels')

    const updatedRow = modelsTable.locator('tbody tr').filter({ hasText: updatedName })
    await expect(updatedRow).toBeVisible({ timeout: 20000 })

    // Verify filtering by name works with the updated name
    const filterInput = page.getByPlaceholder(/Filter by name|名称|搜索/i)
    await filterInput.fill(updatedName)
    await page.waitForTimeout(800)
    await expect(updatedRow).toBeVisible()
    await filterInput.fill('')
    await page.waitForTimeout(400)

    // Toggle status via switch (enable/disable)
    const statusSwitch = updatedRow.locator('[data-testid="model-status-switch"]').first()
    await statusSwitch.click()
    const statusDialog = page.getByRole('alertdialog').or(page.getByRole('dialog'))
    await expect(statusDialog).toBeVisible()
    const confirmStatusButton = statusDialog
      .getByRole('button', { name: /Confirm|确认|确定|Enable|Disable/i })
      .last()
    await Promise.all([
      waitForGraphQLOperation(page, 'UpdateModel'),
      confirmStatusButton.click(),
    ])
    await expect(statusDialog).not.toBeVisible({ timeout: 20000 })
    await waitForGraphQLOperation(page, 'GetModels')

    // Delete the created model
    const actionsAfterToggle = updatedRow.getByTestId('row-actions').first()
    await actionsAfterToggle.click()
    const deleteMenuItem = page.getByRole('menuitem', { name: /Delete|删除/i }).first()
    await deleteMenuItem.click()

    const deleteDialog = page.getByRole('alertdialog').or(page.getByRole('dialog'))
    await expect(deleteDialog).toBeVisible()
    const deleteButton = deleteDialog.getByRole('button', { name: /Delete|删除|Confirm|确认/i }).last()
    await Promise.all([
      waitForGraphQLOperation(page, 'DeleteModel'),
      deleteButton.click(),
    ])
    await expect(deleteDialog).not.toBeVisible({ timeout: 20000 })
    await waitForGraphQLOperation(page, 'GetModels')

    await expect(modelsTable.locator('tbody tr').filter({ hasText: updatedName })).toHaveCount(0)
  })

  test('hides and restores an archived model in every status view', async ({ page }) => {
    test.setTimeout(120000)
    const modelsTable = page.getByTestId('models-table')
    await page.evaluate(async () => {
      const response = await fetch('/admin/graphql', {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          Authorization: `Bearer ${localStorage.getItem('axonhub_access_token') ?? ''}`,
        },
        body: JSON.stringify({
          query: 'mutation CompleteSystemModelSettingOnboarding($input: CompleteSystemModelSettingOnboardingInput!) { completeSystemModelSettingOnboarding(input: $input) }',
          variables: { input: {} },
        }),
      })
      const body = await response.json()
      if (body.errors?.length) throw new Error(JSON.stringify(body.errors))
    })
    await page.reload()
    await modelsTable.waitFor({ state: 'visible', timeout: 20000 })
    const uniqueSuffix = `${Date.now().toString().slice(-6)}${Math.random().toString(36).slice(2, 6)}`
    const modelName = `pw-archive-model-${uniqueSuffix}`
    const statusFilterButton = page
      .locator('button[aria-haspopup="dialog"]')
      .filter({ hasText: /Status|状态/i })
      .first()

    const modelID = `kimi-archive-${uniqueSuffix}`
    const created = await page.evaluate(async ({ modelName, modelID, group }) => {
      const response = await fetch('/admin/graphql', {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          Authorization: `Bearer ${localStorage.getItem('axonhub_access_token') ?? ''}`,
        },
        body: JSON.stringify({
          query: 'mutation CreateModel($input: CreateModelInput!) { createModel(input: $input) { id name } }',
          variables: {
            input: {
              developer: 'openai',
              modelID,
              type: 'chat',
              name: modelName,
              icon: 'openai',
              group,
              modelCard: {},
              settings: {
                associations: [],
                loadBalancerStrategy: 'default',
                traceStickyMode: 'default',
              },
            },
          },
        }),
      })
      const body = await response.json()
      if (body.errors?.length) throw new Error(JSON.stringify(body.errors))
      return body.data.createModel
    }, { modelName, modelID, group: `group-${uniqueSuffix}` })
    expect(created.name).toBe(modelName)
    await page.reload()
    await modelsTable.waitFor({ state: 'visible', timeout: 20000 })

    const createdRow = modelsTable.locator('tbody tr').filter({ hasText: modelName })
    await expect(createdRow).toBeVisible({ timeout: 20000 })
    const settingsDialog = page.getByRole('dialog', { name: /Model Settings|模型设置/i })
    if (await settingsDialog.isVisible().catch(() => false)) {
      await settingsDialog.getByRole('button', { name: /Close|关闭/i }).click()
      await expect(settingsDialog).not.toBeVisible()
    }
    await createdRow.getByTestId('row-actions').click()
    await page.getByRole('menuitem', { name: /Archive|归档/i }).click()
    const archiveDialog = page.getByRole('alertdialog').or(page.getByRole('dialog'))
    await Promise.all([
      captureGraphQL(page, 'UpdateModelStatus', () => archiveDialog.getByRole('button', { name: /Archive|归档/i }).last().click()),
      waitForGraphQLOperation(page, 'GetModels'),
    ])
    await expect(archiveDialog).not.toBeVisible()

    const defaultQuery = await captureGraphQL(page, 'GetModels', async () => {
      await page.reload()
      await modelsTable.waitFor({ state: 'visible', timeout: 20000 })
    })
    expect(defaultQuery.variables.where.statusIn).toEqual(['enabled', 'disabled'])
    await expect(modelsTable.locator('tbody tr').filter({ hasText: modelName })).toHaveCount(0)

    await statusFilterButton.click()
    // Enabled and Disabled are checked by default; adding Archived shows all three.
    const archivedFilter = page.getByRole('option', { name: /^Archived|已归档/i }).first()
    const allStatusesQuery = captureGraphQL(page, 'GetModels', () => archivedFilter.click())
    expect((await allStatusesQuery).variables.where.statusIn).toEqual(['enabled', 'disabled', 'archived'])
    const archivedRow = modelsTable.locator('tbody tr').filter({ hasText: modelName })
    await expect(archivedRow).toBeVisible()

    await page.getByRole('option', { name: /Clear filters|清除筛选/i }).click()
    await expect(statusFilterButton).not.toContainText(/Archived|已归档/i)
    await expect(modelsTable.locator('tbody tr').filter({ hasText: modelName })).toHaveCount(0)
    // Adding Archived to the defaults shows all three; deselecting the
    // other two leaves Archived only.
    await archivedFilter.click()
    await page.getByRole('option', { name: /^(Enabled|启用)/i }).first().click()
    const archivedOnlyQuery = captureGraphQL(page, 'GetModels', () =>
      page.getByRole('option', { name: /^(Disabled|禁用)/i }).first().click(),
    )
    expect((await archivedOnlyQuery).variables.where.statusIn).toEqual(['archived'])
    await page.keyboard.press('Escape')
    await expect(archivedRow).toBeVisible()

    await archivedRow.locator('td').first().getByRole('button').click()
    await expect(modelsTable).toContainText(/Model ID|模型 ID/i)
    await archivedRow.getByTestId('row-actions').click()
    await page.getByRole('menuitem', { name: /Restore|恢复/i }).click()
    const restoreDialog = page.getByRole('alertdialog').or(page.getByRole('dialog'))
    await Promise.all([
      captureGraphQL(page, 'UpdateModelStatus', () => restoreDialog.getByRole('button', { name: /Restore|恢复/i }).last().click()),
      waitForGraphQLOperation(page, 'GetModels'),
    ])
    await expect(archivedRow).toHaveCount(0)

    const restoredDefaultQuery = captureGraphQL(page, 'GetModels', async () => {
      await statusFilterButton.click()
      await page.getByRole('option', { name: /Clear filters|清除筛选/i }).click()
      await page.keyboard.press('Escape')
    })
    expect((await restoredDefaultQuery).variables.where.statusIn).toEqual(['enabled', 'disabled'])
    await expect(modelsTable.locator('tbody tr').filter({ hasText: modelName })).toHaveCount(1)
  })
})
