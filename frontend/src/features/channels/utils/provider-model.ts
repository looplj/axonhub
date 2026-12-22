// 职责: 按显式服务商查找模型库价格，并把渠道类型解析为模型库服务商标识。
// 关联文件:
//   frontend/src/features/channels/components/channels-model-price-dialog.tsx
//   frontend/src/features/models/data/providers.schema.ts
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   同一模型 ID 可能同时存在于多个服务商目录中，不能跨服务商回退。
//   只映射目录中确认存在且语义无歧义的渠道类型族，其余返回空字符串。

import type { ProviderModel, ProvidersData } from '@/features/models/data/providers.schema';

const CATALOG_PROVIDER_ID_BY_CHANNEL_FAMILY: Record<string, string> = {
  anthropic: 'anthropic',
  bailian: 'alibaba',
  deepseek: 'deepseek',
  doubao: 'bytedance',
  gemini: 'google',
  longcat: 'longcat',
  minimax: 'minimax',
  mistral: 'mistral',
  moonshot: 'moonshot',
  openai: 'openai',
  xai: 'xai',
  xiaomi: 'xiaomi',
  zai: 'zai',
  zhipu: 'zai',
};

export type ProviderModelMatch = {
  providerId: string;
  model: ProviderModel;
};

export function normalizeProviderKeyFromChannelType(type?: string | null): string {
  if (!type) return '';
  const family = type.trim().toLowerCase().split('_')[0] || '';
  return CATALOG_PROVIDER_ID_BY_CHANNEL_FAMILY[family] ?? '';
}

export function findProviderModelById(
  providersData: ProvidersData,
  modelId: string,
  providerId?: string | null
): ProviderModelMatch | null {
  if (!modelId || !providerId) return null;
  const provider = providersData.providers[providerId];
  const model = provider?.models?.find((candidate) => candidate.id === modelId);
  return model ? { providerId, model } : null;
}
