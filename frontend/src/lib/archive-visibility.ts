// 职责: 维护模型和渠道列表的启用、停用及归档状态筛选。
// 关联文件:
//   frontend/src/features/models/index.tsx
//   frontend/src/features/channels/index.tsx
// 遵循的 Rules:
//   .agents/rules/frontend-general.md

export const DEFAULT_STATUSES = ['enabled', 'disabled'] as const;
export const ALL_STATUSES = ['enabled', 'disabled', 'archived'] as const;

export function toggleStatusSelection(statuses: readonly string[], status: string): string[] {
  const requested = new Set(statuses.length > 0 ? statuses : DEFAULT_STATUSES);
  if (requested.has(status)) {
    requested.delete(status);
  } else {
    requested.add(status);
  }

  const selected = ALL_STATUSES.filter((statusValue) => requested.has(statusValue));
  const isDefault = selected.length === DEFAULT_STATUSES.length && DEFAULT_STATUSES.every((value) => selected.includes(value));
  return selected.length === 0 || isDefault ? [] : [...selected];
}
