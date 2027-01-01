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

// Counts describe the current status filter, not which types belong to the selected provider.
export function filterChannelTypesByProvider(provider: string, providers: Readonly<Record<string, string>>): string[] {
  if (provider === 'all') return [];
  const types = Object.keys(providers).filter((type) => providers[type] === provider);
  // A type returned by a newer server has its own tab until the client knows its provider.
  return types.length ? types : [provider];
}

export function selectVisibleChannelTypeGroups(
  typeCounts: readonly ChannelTypeCountLike[],
  selectedTab: string,
  resolveProvider: ProviderResolver
): ChannelTypeGroup[] {
  const groups = groupChannelTypesByProvider(typeCounts, resolveProvider);
  const visible = groups.slice(0, 8);
  if (selectedTab !== 'all' && !visible.some((group) => group.provider === selectedTab)) {
    const selected = groups.find((group) => group.provider === selectedTab);
    visible.push(selected ?? { provider: selectedTab, types: [], totalCount: 0 });
  }
  return visible;
}
