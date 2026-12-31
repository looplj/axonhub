// 职责: 验证自服务用量趋势图及其汇总和时间桶明细可以正常渲染。
// 关联文件:
//   frontend/src/features/apikeys/self-usage/usage-chart.tsx
//   frontend/src/features/apikeys/self-usage/data.ts
//   frontend/src/locales/en/apikeys.json
//   frontend/src/locales/zh-CN/apikeys.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import i18n from '@/lib/i18n';
import type { APIKeyUsageResponse } from './data';
import { APIKeyUsageChart } from './usage-chart';

const usage: APIKeyUsageResponse = {
  request_count: 2,
  total_tokens: 300,
  total_cost: 1.25,
  start_time: '2026-12-13T00:00:00Z',
  end_time: '2026-12-14T00:00:00Z',
  bucket: 'day',
  buckets: [
    {
      start_time: '2026-12-12T00:00:00Z',
      end_time: '2026-12-13T00:00:00Z',
      request_count: 1,
      total_tokens: 100,
      total_cost: 0.75,
    },
    {
      start_time: '2026-12-13T00:00:00Z',
      end_time: '2026-12-14T00:00:00Z',
      request_count: 1,
      total_tokens: 200,
      total_cost: 0.5,
    },
  ],
};

describe('APIKeyUsageChart', () => {
  it('renders totals, chart container, and each bucket', async () => {
    await i18n.changeLanguage('en');
    const html = renderToStaticMarkup(createElement(APIKeyUsageChart, { usage }));

    expect(html).toContain('api-key-usage-chart');
    expect(html).toContain('api-key-usage-summary-tokens');
    expect(html.match(/data-testid="api-key-usage-bucket-row"/g)).toHaveLength(2);
    expect(html).toContain('1.25');
  });
});
