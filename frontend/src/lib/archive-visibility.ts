// 职责: 维护模型和渠道列表的启用、停用及归档状态筛选。
// 关联文件:
//   frontend/src/features/models/index.tsx
//   frontend/src/features/channels/index.tsx
// 遵循的 Rules:
//   .agents/rules/frontend-general.md

export const DEFAULT_STATUSES = ['enabled', 'disabled'] as const;
export const ALL_STATUSES = ['enabled', 'disabled', 'archived'] as const;

export function hasArchivedStatus(statuses: readonly string[]): boolean {
  return statuses.includes('archived');
}

export function withArchivedStatus(statuses: readonly string[], includeArchived: boolean): string[] {
  const requested = new Set(includeArchived && statuses.length === 0 ? DEFAULT_STATUSES : statuses);
  if (includeArchived) {
    requested.add('archived');
  } else {
    requested.delete('archived');
  }

  const selected = ALL_STATUSES.filter((status) => requested.has(status));
  const isDefault = selected.length === DEFAULT_STATUSES.length && DEFAULT_STATUSES.every((status) => selected.includes(status));
  return selected.length === 0 || isDefault ? [] : [...selected];
}
