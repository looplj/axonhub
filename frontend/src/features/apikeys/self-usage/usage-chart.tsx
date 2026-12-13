// 职责: 将自服务 API key 用量时间桶渲染为趋势图、汇总卡片和明细表。
// 关联文件:
//   frontend/src/features/apikeys/self-usage/data.ts
//   frontend/src/features/apikeys/self-usage/index.tsx
//   frontend/src/locales/en/apikeys.json
//   frontend/src/locales/zh-CN/apikeys.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   时间标签固定使用 UTC，成本只显示数值，不猜测实例货币。
import { useTranslation } from 'react-i18next';
import { Bar, CartesianGrid, ComposedChart, Legend, Line, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts';
import { formatNumber } from '@/utils/format-number';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import type { APIKeyUsageResponse } from './data';

interface UsageChartProps {
  usage: APIKeyUsageResponse;
}

export function APIKeyUsageChart({ usage }: UsageChartProps) {
  const { t, i18n } = useTranslation();
  const locale = i18n.language.startsWith('zh') ? 'zh-CN' : 'en-US';
  const formatCost = (value: number | string) => new Intl.NumberFormat(locale, { maximumFractionDigits: 6 }).format(Number(value));
  const formatBucketTime = (timestamp: string, includeTime: boolean) =>
    new Date(timestamp).toLocaleString(locale, {
      month: 'short',
      day: 'numeric',
      hour: includeTime ? '2-digit' : undefined,
      minute: includeTime ? '2-digit' : undefined,
      hour12: false,
      timeZone: 'UTC',
    });

  const points = (usage.buckets ?? []).map((bucket) => ({
    ...bucket,
    label: formatBucketTime(bucket.start_time, usage.bucket === 'hour'),
  }));
  const summary = [
    { key: 'requests', label: t('apiKeyUsage.summary.requests'), value: usage.request_count },
    { key: 'tokens', label: t('apiKeyUsage.summary.tokens'), value: usage.total_tokens },
    { key: 'cost', label: t('apiKeyUsage.summary.cost'), value: usage.total_cost },
  ];

  return (
    <div className='space-y-6' data-testid='api-key-usage-results'>
      <div className='grid gap-4 sm:grid-cols-3'>
        {summary.map((item) => (
          <Card key={item.key} data-testid={`api-key-usage-summary-${item.key}`}>
            <CardHeader className='pb-2'>
              <CardDescription>{item.label}</CardDescription>
              <CardTitle className='text-2xl tabular-nums'>
                {item.key === 'cost' ? formatCost(item.value) : formatNumber(item.value)}
              </CardTitle>
            </CardHeader>
          </Card>
        ))}
      </div>

      <Card>
        <CardHeader>
          <CardTitle>{t('apiKeyUsage.chart.title')}</CardTitle>
          <CardDescription>{t('apiKeyUsage.chart.utc')}</CardDescription>
        </CardHeader>
        <CardContent className='pl-2'>
          <div data-testid='api-key-usage-chart'>
            <ResponsiveContainer width='100%' height={320}>
              <ComposedChart data={points} margin={{ top: 8, right: 12, left: 0, bottom: 0 }}>
                <CartesianGrid strokeDasharray='3 3' stroke='var(--border)' vertical={false} />
                <XAxis dataKey='label' stroke='var(--muted-foreground)' fontSize={12} minTickGap={24} />
                <YAxis
                  yAxisId='tokens'
                  stroke='var(--chart-2)'
                  fontSize={12}
                  tickFormatter={(value) => formatNumber(Number(value))}
                  width={62}
                />
                <YAxis
                  yAxisId='requests'
                  orientation='right'
                  stroke='var(--chart-1)'
                  fontSize={12}
                  tickFormatter={(value) => formatNumber(Number(value))}
                  width={46}
                />
                <YAxis
                  yAxisId='cost'
                  orientation='right'
                  stroke='var(--chart-3)'
                  fontSize={12}
                  tickFormatter={formatCost}
                  width={58}
                  hide
                />
                <Tooltip
                  formatter={(value, name) => [
                    name === t('apiKeyUsage.summary.cost') ? formatCost(Number(value)) : formatNumber(Number(value)),
                    String(name ?? ''),
                  ]}
                  labelFormatter={(_label, payload) => {
                    const point = payload?.[0]?.payload as { start_time?: string } | undefined;
                    return point?.start_time ? formatBucketTime(point.start_time, true) : String(_label);
                  }}
                />
                <Legend verticalAlign='top' height={36} />
                <Bar
                  yAxisId='tokens'
                  dataKey='total_tokens'
                  name={t('apiKeyUsage.summary.tokens')}
                  fill='var(--chart-2)'
                  radius={[4, 4, 0, 0]}
                  isAnimationActive={false}
                />
                <Line
                  yAxisId='requests'
                  type='monotone'
                  dataKey='request_count'
                  name={t('apiKeyUsage.summary.requests')}
                  stroke='var(--chart-1)'
                  strokeWidth={2}
                  dot={false}
                  isAnimationActive={false}
                />
                <Line
                  yAxisId='cost'
                  type='monotone'
                  dataKey='total_cost'
                  name={t('apiKeyUsage.summary.cost')}
                  stroke='var(--chart-3)'
                  strokeWidth={2}
                  dot={false}
                  isAnimationActive={false}
                />
              </ComposedChart>
            </ResponsiveContainer>
          </div>

          <details className='mt-4'>
            <summary className='cursor-pointer text-sm font-medium'>{t('apiKeyUsage.chart.showTable')}</summary>
            <div className='mt-3 max-h-72 overflow-auto rounded-md border'>
              <table className='w-full text-sm'>
                <thead className='bg-muted sticky top-0'>
                  <tr>
                    <th className='px-3 py-2 text-left font-medium'>{t('apiKeyUsage.chart.bucketStart')}</th>
                    <th className='px-3 py-2 text-right font-medium'>{t('apiKeyUsage.summary.requests')}</th>
                    <th className='px-3 py-2 text-right font-medium'>{t('apiKeyUsage.summary.tokens')}</th>
                    <th className='px-3 py-2 text-right font-medium'>{t('apiKeyUsage.summary.cost')}</th>
                  </tr>
                </thead>
                <tbody>
                  {points.map((point) => (
                    <tr key={point.start_time} className='border-t' data-testid='api-key-usage-bucket-row'>
                      <td className='px-3 py-2 whitespace-nowrap'>{formatBucketTime(point.start_time, true)}</td>
                      <td className='px-3 py-2 text-right tabular-nums'>{formatNumber(point.request_count)}</td>
                      <td className='px-3 py-2 text-right tabular-nums'>{formatNumber(point.total_tokens)}</td>
                      <td className='px-3 py-2 text-right tabular-nums'>{formatCost(point.total_cost)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </details>
        </CardContent>
      </Card>
    </div>
  );
}
