// 职责: 按显式服务商查找模型库价格，并把渠道类型解析为模型库服务商标识。
// 关联文件:
//   frontend/src/features/channels/components/channels-model-price-dialog.tsx
//   frontend/src/features/models/data/providers.schema.ts
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   同一模型 ID 可能同时存在于多个服务商目录中，不能跨服务商回退。
//   在线原始目录与内置开发者目录的 ID 可能不同（如 zhipuai/zai、alibaba-cn/alibaba、
//   doubao/bytedance）；自动预选必须按当前 providersData 实际存在的 ID 决定，
//   有地区/云平台/订阅差异的渠道族保守留空。

import type { ProviderModel, ProvidersData } from '@/features/models/data/providers.schema';

// 候选按优先级排列：在线原始目录 ID 优先，内置开发者目录 ID 作为回退。
const CATALOG_PROVIDER_IDS_BY_CHANNEL_FAMILY: Record<string, readonly string[]> = {
  anthropic: ['anthropic'],
  bailian: ['alibaba-cn', 'alibaba'],
  deepseek: ['deepseek'],
  doubao: ['doubao', 'bytedance'],
  gemini: ['google'],
  longcat: ['longcat'],
  minimax: ['minimax'],
  mistral: ['mistral'],
  moonshot: ['moonshot'],
  openai: ['openai'],
  xai: ['xai'],
  xiaomi: ['xiaomi'],
  zai: ['zai'],
  zhipu: ['zhipuai', 'zai'],
};

// 仅改变协议前缀的后缀不改变服务商与价格口径；
// 地区/云平台/套餐类后缀（_gcp、_vertex、_subscription、_coding、_studio、_vibe 等）保守留空。
const PROTOCOL_VARIANT_SUFFIXES = new Set(['', 'anthropic', 'openai', 'responses']);

export type ProviderModelMatch = {
  providerId: string;
  model: ProviderModel;
};

function getCatalogProviderCandidatesFromChannelType(type?: string | null): readonly string[] {
  if (!type) return [];
  const parts = type.trim().toLowerCase().split('_');
  const family = parts[0] || '';
  const suffix = parts.slice(1).join('_');
  if (!PROTOCOL_VARIANT_SUFFIXES.has(suffix)) return [];
  return CATALOG_PROVIDER_IDS_BY_CHANNEL_FAMILY[family] ?? [];
}

/** 返回无目录上下文时的首选（在线原始目录）服务商 ID，兼容既有调用与测试。 */
export function normalizeProviderKeyFromChannelType(type?: string | null): string {
  return getCatalogProviderCandidatesFromChannelType(type)[0] ?? '';
}

/** 按当前 providersData 实际存在的目录 ID 解析默认服务商；无法确认时返回空字符串。 */
export function resolveDefaultProviderIdFromChannelType(
  type: string | null | undefined,
  providersData?: ProvidersData | null
): string {
  const candidates = getCatalogProviderCandidatesFromChannelType(type);
  if (!providersData || candidates.length === 0) return '';
  return candidates.find((providerId) => Boolean(providersData.providers[providerId])) ?? '';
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

/**
 * 行内切换模型时，已绑定原模型的卡片若在所选服务商目录中未命中目标模型，
 * 必须阻止提交，避免把旧模型的价格静默保存到新模型上。
 * 新建空卡片、复制价格卡片与手动定价（当前 modelId 为空）不受限制。
 */
export function shouldBlockUnmatchedInlineModelSwitch(currentModelId?: string | null): boolean {
  return Boolean(currentModelId?.trim());
}
