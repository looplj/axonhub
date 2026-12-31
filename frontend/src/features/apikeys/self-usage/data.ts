// 职责: 构造自服务用量时间范围并通过严格的 Bearer 凭证请求图表数据。
// 关联文件:
//   frontend/src/features/apikeys/self-usage/index.tsx
//   frontend/src/lib/app-path.ts
//   internal/server/api/api_key.go
//   frontend/src/locales/en/apikeys.json
//   frontend/src/locales/zh-CN/apikeys.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   API key 只能进入 Authorization 请求头，不得进入 URL、请求体或持久化缓存。
import { z } from 'zod';
import { appPath } from '@/lib/app-path';

export type UsagePreset = '24h' | '7d' | '30d';
export type UsageBucket = 'hour' | 'day';

export interface APIKeyUsageRange {
  startTime: string;
  endTime: string;
  bucket: UsageBucket;
}

const usageValuesSchema = {
  request_count: z.number().int().nonnegative(),
  total_tokens: z.number().int().nonnegative(),
  total_cost: z.number(),
};

const usageBucketSchema = z.object({
  start_time: z.string(),
  end_time: z.string(),
  ...usageValuesSchema,
});

const usageResponseSchema = z.object({
  ...usageValuesSchema,
  start_time: z.string().optional(),
  end_time: z.string().optional(),
  bucket: z.enum(['hour', 'day']).optional(),
  buckets: z.array(usageBucketSchema).optional(),
});

export type APIKeyUsageBucket = z.infer<typeof usageBucketSchema>;
export type APIKeyUsageResponse = z.infer<typeof usageResponseSchema>;

export class APIKeyUsageRequestError extends Error {
  constructor(
    message: string,
    readonly status?: number
  ) {
    super(message);
    this.name = 'APIKeyUsageRequestError';
  }
}

export function usageRangeForPreset(preset: UsagePreset, now: Date): APIKeyUsageRange {
  const end = new Date(now);
  const utcDayStart = Date.UTC(end.getUTCFullYear(), end.getUTCMonth(), end.getUTCDate());
  const utcHourStart = Date.UTC(end.getUTCFullYear(), end.getUTCMonth(), end.getUTCDate(), end.getUTCHours());

  let start: Date;
  let bucket: UsageBucket;
  switch (preset) {
    case '24h':
      start = new Date(utcHourStart - 23 * 60 * 60 * 1000);
      bucket = 'hour';
      break;
    case '7d':
      start = new Date(utcDayStart - 6 * 24 * 60 * 60 * 1000);
      bucket = 'day';
      break;
    case '30d':
      start = new Date(utcDayStart - 29 * 24 * 60 * 60 * 1000);
      bucket = 'day';
      break;
  }

  return { startTime: start.toISOString(), endTime: end.toISOString(), bucket };
}

export function toDateTimeLocalValue(timestamp: string): string {
  const date = new Date(timestamp);
  const pad = (value: number) => String(value).padStart(2, '0');

  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

export function fromDateTimeLocalValue(value: string): string {
  const date = new Date(value);
  if (!value || Number.isNaN(date.getTime())) {
    throw new Error('Invalid date');
  }

  return date.toISOString();
}

export async function fetchAPIKeyUsage(
  apiKey: string,
  range: APIKeyUsageRange,
  signal?: AbortSignal,
  fetcher: typeof fetch = globalThis.fetch
): Promise<APIKeyUsageResponse> {
  const parameters = new URLSearchParams({
    start_time: range.startTime,
    end_time: range.endTime,
    bucket: range.bucket,
  });
  const response = await fetcher(`${appPath('/v1/usage')}?${parameters.toString()}`, {
    method: 'GET',
    headers: {
      Accept: 'application/json',
      Authorization: `Bearer ${apiKey}`,
    },
    credentials: 'omit',
    cache: 'no-store',
    signal,
  });

  const body: unknown = await response.json().catch(() => null);
  if (!response.ok) {
    const message =
      body && typeof body === 'object' && 'error' in body && body.error && typeof body.error === 'object' && 'message' in body.error
        ? String(body.error.message)
        : `Usage request failed with status ${response.status}`;
    throw new APIKeyUsageRequestError(message, response.status);
  }

  return usageResponseSchema.parse(body);
}
