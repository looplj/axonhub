// 职责: 在模型和渠道列表中统一状态多选和归档可见性开关。
// 关联文件:
//   frontend/src/components/data-table-faceted-filter.tsx
//   frontend/src/lib/archive-visibility.ts
//   frontend/src/features/channels/components/data-table-toolbar.tsx
//   frontend/src/features/models/components/models-table.tsx
//   frontend/src/locales/en.json
//   frontend/src/locales/zh.json
import type { Column } from '@tanstack/react-table';
import { useTranslation } from 'react-i18next';
import { hasArchivedStatus, withArchivedStatus } from '@/lib/archive-visibility';
import { DataTableFacetedFilter } from '@/components/data-table-faceted-filter';
import { Checkbox } from '@/components/ui/checkbox';

interface ArchiveStatusFilterProps<TData> {
  column: Column<TData, unknown>;
  resource: 'channels' | 'models';
}

export function ArchiveStatusFilter<TData>({ column, resource }: ArchiveStatusFilterProps<TData>) {
  const { t } = useTranslation();
  const value = column.getFilterValue();
  const statuses = Array.isArray(value) ? value : [];
  const id = `show-archived-${resource}`;

  return (
    <DataTableFacetedFilter
      column={column}
      title={t('common.columns.status')}
      options={[
        { value: 'enabled', label: t('channels.status.enabled') },
        { value: 'disabled', label: t('channels.status.disabled') },
        { value: 'archived', label: t('common.status.archived') },
      ]}
      footer={
        <label
          htmlFor={id}
          className='hover:bg-accent flex min-h-9 cursor-pointer items-center gap-2 rounded-sm px-2 text-sm focus-within:ring-2 focus-within:ring-ring/50 pointer-coarse:min-h-11'
          onPointerDown={(event) => event.stopPropagation()}
          onClick={(event) => event.stopPropagation()}
        >
          <Checkbox
            id={id}
            data-testid={id}
            checked={hasArchivedStatus(statuses)}
            onCheckedChange={(checked) => column.setFilterValue(withArchivedStatus(statuses, checked === true))}
          />
          {t('common.showArchived')}
        </label>
      }
    />
  );
}
