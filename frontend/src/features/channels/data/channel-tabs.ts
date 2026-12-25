// 职责: 按 Provider 标识分组渠道标签并筛选当前标签对应的渠道类型。
// 关联文件:
//   frontend/src/features/channels/components/channels-type-tabs.tsx
//   frontend/src/features/channels/index.tsx
//   frontend/src/features/channels/data/config_channels.ts
// 遵循的 Rules:
//   .agents/rules/frontend-general.md

export interface ChannelTypeCountLike {
  type: string;
  count: number;
}

export interface ChannelTypeGroup {
  provider: string;
  types: string[];
  totalCount: number;
}

export type ProviderResolver = (channelType: string) => string;

export function groupChannelTypesByProvider(
  typeCounts: readonly ChannelTypeCountLike[],
  resolveProvider: ProviderResolver
): ChannelTypeGroup[] {
  const groups = new Map<string, { types: string[]; totalCount: number }>();

  typeCounts.forEach(({ type, count }) => {
    const provider = resolveProvider(type) || type;
    const group = groups.get(provider) ?? { types: [], totalCount: 0 };
    group.types.push(type);
    group.totalCount += count;
    groups.set(provider, group);
  });

  return Array.from(groups.entries())
    .map(([provider, { types, totalCount }]) => ({ provider, types, totalCount }))
    .sort((a, b) => b.totalCount - a.totalCount || a.provider.localeCompare(b.provider));
}

export function filterChannelTypesByProvider(
  typeCounts: readonly ChannelTypeCountLike[],
  provider: string,
  resolveProvider: ProviderResolver
): string[] {
  if (provider === 'all') {
    return [];
  }

  return typeCounts.filter(({ type }) => (resolveProvider(type) || type) === provider).map(({ type }) => type);
}
