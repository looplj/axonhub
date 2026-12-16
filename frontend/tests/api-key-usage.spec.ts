// 职责: 验证 API key 自服务用量页面的公开访问、图表交互和凭证隔离。
// 关联文件:
//   frontend/src/routes/(public)/api-key-usage.tsx
//   frontend/src/features/apikeys/self-usage/index.tsx
//   frontend/src/features/apikeys/self-usage/data.ts
// 遵循的 Rules:
//   .agents/rules/e2e.md
// 注意事项:
//   测试拦截所有用量请求，不验证真实 API key，也不修改服务器数据。

import { expect, test, type Page } from '@playwright/test';

const secret = 'ah-browser-secret';
const otherSecret = 'ah-other-browser-secret';

async function mockPublicSystem(page: Page) {
  await page.route('**/admin/system/status', (route) => route.fulfill({ json: { isInitialized: true } }));
}

function usageResponse(startTime: string, endTime: string, bucket: string) {
  const secondStart = new Date(new Date(startTime).getTime() + (bucket === 'hour' ? 60 * 60 * 1000 : 24 * 60 * 60 * 1000)).toISOString();
  return {
    request_count: 2,
    total_tokens: 300,
    total_cost: 1.25,
    start_time: startTime,
    end_time: endTime,
    bucket,
    buckets: [
      { start_time: startTime, end_time: secondStart, request_count: 1, total_tokens: 100, total_cost: 0.75 },
      { start_time: secondStart, end_time: endTime, request_count: 1, total_tokens: 200, total_cost: 0.5 },
    ],
  };
}

test('API-key-only visitor can chart usage without URL, storage, or admin-session leakage', async ({ page }) => {
  const pageErrors: string[] = [];
  const graphqlCalls: string[] = [];
  const usageCalls: Array<{ url: URL; authorization: string | undefined; body: string | null }> = [];
  page.on('pageerror', (error) => pageErrors.push(error.message));
  await mockPublicSystem(page);
  await page.route('**/admin/graphql', async (route) => {
    graphqlCalls.push(route.request().url());
    await route.fulfill({ status: 500, json: { errors: [{ message: 'admin GraphQL must not be called' }] } });
  });
  await page.route('**/v1/usage?*', async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    usageCalls.push({ url, authorization: request.headers().authorization, body: request.postData() });
    await route.fulfill({
      json: usageResponse(url.searchParams.get('start_time') ?? '', url.searchParams.get('end_time') ?? '', url.searchParams.get('bucket') ?? ''),
    });
  });

  await page.goto('/api-key-usage', { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('api-key-usage-key-input')).toBeVisible();
  await expect(page.getByTestId('api-key-usage-results')).toHaveCount(0);

  await page.getByTestId('api-key-usage-key-input').fill(secret);
  await page.getByTestId('api-key-usage-submit').click();
  await expect(page.getByTestId('api-key-usage-results')).toBeVisible();
  await expect(page.getByTestId('api-key-usage-summary-tokens')).toContainText('300');
  await expect(page.getByTestId('api-key-usage-chart')).toBeVisible();
  await page.locator('summary').click();
  await expect(page.getByTestId('api-key-usage-bucket-row')).toHaveCount(2);

  expect(usageCalls).toHaveLength(1);
  expect(usageCalls[0].authorization).toBe(`Bearer ${secret}`);
  expect(usageCalls[0].url.searchParams.get('bucket')).toBe('day');
  expect(usageCalls[0].url.toString()).not.toContain(secret);
  expect(usageCalls[0].body).toBeNull();
  expect(graphqlCalls).toEqual([]);
  expect(page.url()).not.toContain(secret);
  const storedSecrets = await page.evaluate(() => Object.entries(localStorage).concat(Object.entries(sessionStorage)).map((entry) => entry.join('=')).join('\n'));
  expect(storedSecrets).not.toContain(secret);

  await page.getByTestId('api-key-usage-bucket').click();
  await page.getByRole('option', { name: 'Hourly', exact: true }).click();
  await expect.poll(() => usageCalls.length).toBe(2);
  expect(usageCalls[1].url.searchParams.get('bucket')).toBe('hour');

  await page.getByTestId('api-key-usage-apply').click();
  await expect.poll(() => usageCalls.length).toBe(3);
  expect(usageCalls[2].url.searchParams.get('bucket')).toBe('hour');
  await page.getByTestId('api-key-usage-refresh').click();
  await expect.poll(() => usageCalls.length).toBe(4);
  expect(usageCalls[3].url.searchParams.get('bucket')).toBe('hour');

  await page.getByTestId('api-key-usage-start').fill('2026-12-01T00:00');
  await page.getByTestId('api-key-usage-end').fill('2026-12-02T00:00');
  await page.getByTestId('api-key-usage-bucket').click();
  await page.getByRole('option', { name: 'Daily', exact: true }).click();
  await expect.poll(() => usageCalls.length).toBe(5);
  await expect(page.getByTestId('api-key-usage-results')).toBeVisible();
  expect(usageCalls[4].url.searchParams.get('bucket')).toBe('day');
  const customStart = await page.evaluate(() => new Date('2026-12-01T00:00').toISOString());
  const customEnd = await page.evaluate(() => new Date('2026-12-02T00:00').toISOString());
  expect(usageCalls[4].url.searchParams.get('start_time')).toBe(customStart);
  expect(usageCalls[4].url.searchParams.get('end_time')).toBe(customEnd);
  expect(usageCalls[4].url.toString()).not.toContain(secret);

  await page.getByTestId('api-key-usage-clear').click();
  await expect(page.getByTestId('api-key-usage-results')).toHaveCount(0);
  await page.getByTestId('api-key-usage-key-input').fill(otherSecret);
  await page.reload({ waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('api-key-usage-key-input')).toHaveValue('');
  expect(page.url()).not.toContain(otherSecret);
  expect(pageErrors).toEqual([]);
});

test('invalid self-service key does not clear an existing user JWT or redirect', async ({ page }) => {
  const adminCalls: string[] = [];
  await mockPublicSystem(page);
  await page.route('**/admin/graphql', async (route) => {
    adminCalls.push(route.request().url());
    await route.fulfill({ status: 401, json: { errors: [{ message: 'expired account session' }] } });
  });
  await page.route('**/v1/usage?*', (route) => route.fulfill({ status: 401, json: { error: { message: 'Invalid API key' } } }));
  await page.addInitScript(() => localStorage.setItem('axonhub_access_token', 'existing-user-jwt'));
  await page.goto('/api-key-usage');

  await page.getByTestId('api-key-usage-key-input').fill(secret);
  await page.getByTestId('api-key-usage-submit').click();

  await expect(page.getByTestId('api-key-usage-error')).toBeVisible();
  await expect(page).toHaveURL(/\/api-key-usage$/);
  expect(await page.evaluate(() => localStorage.getItem('axonhub_access_token'))).toBe('existing-user-jwt');
  expect(await page.evaluate(() => sessionStorage.getItem('axonhub_access_token'))).toBeNull();
  expect(adminCalls).toEqual([]);
});

for (const staleStatus of [200, 401]) {
  test(`stale ${staleStatus} response cannot replace a newer request or clear state`, async ({ page }) => {
    let requestCount = 0;
    let releaseFirst: () => void = () => {};
    const firstResponseGate = new Promise<void>((resolve) => {
      releaseFirst = resolve;
    });

    await mockPublicSystem(page);
    await page.route('**/v1/usage?*', async (route) => {
      requestCount += 1;
      const url = new URL(route.request().url());
      if (requestCount === 1) {
        await firstResponseGate;
        if (staleStatus === 401) {
          await route.fulfill({ status: 401, json: { error: { message: 'Invalid API key' } } });
        } else {
          await route.fulfill({ json: { request_count: 1, total_tokens: 9000, total_cost: 99, bucket: 'day', buckets: [] } });
        }
        return;
      }
      await route.fulfill({
        json: usageResponse(url.searchParams.get('start_time') ?? '', url.searchParams.get('end_time') ?? '', url.searchParams.get('bucket') ?? ''),
      });
    });

    await page.goto('/api-key-usage');
    await page.getByTestId('api-key-usage-key-input').fill(secret);
    await page.getByTestId('api-key-usage-submit').click();
    await expect.poll(() => requestCount).toBe(1);

    await page.getByTestId('api-key-usage-clear').click();
    await page.getByTestId('api-key-usage-key-input').fill(otherSecret);
    await page.getByTestId('api-key-usage-submit').click();
    await expect(page.getByTestId('api-key-usage-results')).toBeVisible();
    await expect(page.getByTestId('api-key-usage-summary-tokens')).toContainText('300');

    releaseFirst();
    await page.waitForLoadState('networkidle');
    await expect(page.getByTestId('api-key-usage-results')).toBeVisible();
    await expect(page.getByTestId('api-key-usage-summary-tokens')).toContainText('300');
    await expect(page.getByTestId('api-key-usage-error')).toHaveCount(0);
  });
}
