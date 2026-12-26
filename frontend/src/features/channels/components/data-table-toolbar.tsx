import { useMemo, useEffect } from 'react';
import { Cross2Icon } from '@radix-ui/react-icons';
import { IconChevronsDown, IconChevronsUp, IconSearch } from '@tabler/icons-react';
import { Table } from '@tanstack/react-table';
import { useQueryModels } from '@/gql/models';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { hasArchivedStatus, withArchivedStatus } from '@/lib/archive-visibility';
import { DataTableFacetedFilter } from '@/components/data-table-faceted-filter';
import { useHorizontalScroll } from '@/hooks/use-horizontal-scroll';
import { useAllChannelTags } from '../data/channels';
import { useChannels } from '../context/channels-context';
import { CHANNEL_CONFIGS } from '../data/config_channels';
import { DataTableViewOptions } from './data-table-view-options';

interface DataTableToolbarProps<TData> {
  table: Table<TData>;
  isFiltered?: boolean;
  selectedCount?: number;
  selectedTypeTab?: string;
  showErrorOnly?: boolean;
  onExitErrorOnlyMode?: () => void;
}

export function DataTableToolbar<TData>({
  table,
  isFiltered: externalIsFiltered,
  selectedCount: externalSelectedCount,
  selectedTypeTab = 'all',
  showErrorOnly,
  onExitErrorOnlyMode,
}: DataTableToolbarProps<TData>) {
  const { t } = useTranslation();
  const scrollRef = useHorizontalScroll<HTMLDivElement>();
  const { showTypeTabs, setShowTypeTabs } = useChannels();
  const tableState = table.getState();
  const isFiltered = externalIsFiltered ?? tableState.columnFilters.length > 0;

  // Get all channel tags from GraphQL
  const { data: allTags = [] } = useAllChannelTags();

  // Fetch models using the models query
  const { mutate: fetchModels, data: modelsData } = useQueryModels();

  // Fetch models on component mount
  useEffect(() => {
    fetchModels({
      statusIn: ['enabled', 'disabled'],
      includeMapping: true,
      includePrefix: true,
    });
  }, [fetchModels]);

  const tagOptions = useMemo(
    () =>
      allTags.map((tag) => ({
        value: tag,
        label: tag,
      })),
    [allTags]
  );

  const modelOptions = useMemo(() => {
    if (!modelsData) return [];
    return modelsData.map((model) => ({
      value: model.id,
      label: model.id,
    }));
  }, [modelsData]);

  // Generate channel types from CHANNEL_CONFIGS
  const channelTypes = useMemo(
    () =>
      Object.values(CHANNEL_CONFIGS).map((config) => ({
        value: config.channelType,
        label: t(`channels.types.${config.channelType}`),
      })),
    [t]
  );

  const stopPropagation = (event: React.SyntheticEvent) => event.stopPropagation();
  const statusColumn = table.getColumn('status');
  const rawStatusFilter = statusColumn?.getFilterValue();
  const currentStatuses = Array.isArray(rawStatusFilter)
    ? rawStatusFilter.filter((value): value is string => typeof value === 'string')
    : [];
  const archivedFooter = (
    <div className='flex items-center space-x-2 px-2 py-1.5' onPointerDown={stopPropagation} onClick={stopPropagation}>
      <Checkbox
        id='show-archived-channels'
        data-testid='show-archived-channels'
        checked={hasArchivedStatus(currentStatuses)}
        onCheckedChange={(checked) => statusColumn?.setFilterValue(withArchivedStatus(currentStatuses, checked === true))}
        onPointerDown={stopPropagation}
        onClick={stopPropagation}
      />
      <label htmlFor='show-archived-channels' className='cursor-pointer text-sm' onClick={stopPropagation}>
        {t('common.showArchived')}
      </label>
    </div>
  );

  const channelStatuses = useMemo(
    () => [
      {
        value: 'enabled',
        label: t('channels.status.enabled'),
      },
      {
        value: 'disabled',
        label: t('channels.status.disabled'),
      },
      {
        value: 'archived',
        label: t('channels.status.archived'),
      },
    ],
    [t]
  );

  return (
    <div ref={scrollRef} className='flex flex-wrap items-center gap-2 md:gap-4'>
      <div className='relative w-[150px] shrink-0 lg:flex-1 lg:w-auto'>
        <IconSearch className='text-muted-foreground absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2' />
        <Input
          placeholder={t('channels.filters.filterByName')}
          value={(table.getColumn('name')?.getFilterValue() as string) ?? ''}
          onChange={(event) => table.getColumn('name')?.setFilterValue(event.target.value)}
          className='h-8 pl-8'
        />
      </div>
      <Button variant='outline' size='sm' className='h-8' onClick={() => setShowTypeTabs(!showTypeTabs)}>
        {showTypeTabs ? (
          <IconChevronsDown className='mr-1 h-4 w-4' />
        ) : (
          <IconChevronsUp className='mr-1 h-4 w-4' />
        )}
        {t('channels.filters.providerToggle')}
      </Button>
      {table.getColumn('status') && (
        <DataTableFacetedFilter column={statusColumn} title={t('channels.filters.status')} options={channelStatuses} footer={archivedFooter} />
      )}
      {table.getColumn('tags') && tagOptions?.length > 0 && (
        <DataTableFacetedFilter column={table.getColumn('tags')} title={t('channels.filters.tags')} options={tagOptions} singleSelect />
      )}
      {table.getColumn('model') && modelOptions?.length > 0 && (
        <DataTableFacetedFilter column={table.getColumn('model')} title={t('channels.filters.model')} options={modelOptions} singleSelect />
      )}
      {isFiltered && (
        <Button
          variant='ghost'
          onClick={() => table.resetColumnFilters()}
          className='h-8 px-2 lg:px-3'
        >
          {t('common.filters.reset')}
          <Cross2Icon className='ml-2 h-4 w-4' />
        </Button>
      )}
      {showErrorOnly && onExitErrorOnlyMode && (
        <Button
          variant='outline'
          onClick={onExitErrorOnlyMode}
          className='h-8 border-orange-600 text-orange-600 hover:bg-orange-600 hover:text-white'
        >
          {t('channels.errorBanner.exitErrorOnlyButton')}
        </Button>
      )}
      <DataTableViewOptions table={table} />
    </div>
  );
}
