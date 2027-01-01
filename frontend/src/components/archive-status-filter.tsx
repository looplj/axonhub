// 职责: 在模型和渠道列表中统一状态多选，默认显示启用和停用状态。
// 关联文件:
//   frontend/src/components/data-table-faceted-filter.tsx
//   frontend/src/lib/archive-visibility.ts
//   frontend/src/features/channels/components/data-table-toolbar.tsx
//   frontend/src/features/models/components/models-table.tsx
//   frontend/src/locales/en/base.json
//   frontend/src/locales/zh-CN/base.json
import type { Column } from '@tanstack/react-table';
import { useTranslation } from 'react-i18next';
import { DEFAULT_STATUSES, toggleStatusSelection } from '@/lib/archive-visibility';
import { DataTableFacetedFilter } from '@/components/data-table-faceted-filter';

interface ArchiveStatusFilterProps<TData> {
  column: Column<TData, unknown>;
}

export function ArchiveStatusFilter<TData>({ column }: ArchiveStatusFilterProps<TData>) {
  const { t } = useTranslation();

  return (
    <DataTableFacetedFilter
      column={column}
      title={t('common.columns.status')}
      defaultValues={DEFAULT_STATUSES}
      onToggleValue={toggleStatusSelection}
      options={[
        { value: 'enabled', label: t('channels.status.enabled') },
        { value: 'disabled', label: t('channels.status.disabled') },
        { value: 'archived', label: t('common.status.archived') },
      ]}
    />
  );
}
