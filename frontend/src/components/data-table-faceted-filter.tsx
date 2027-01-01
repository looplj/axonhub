import * as React from 'react';
import { CheckIcon, PlusCircledIcon } from '@radix-ui/react-icons';
import { Column } from '@tanstack/react-table';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList, CommandSeparator } from '@/components/ui/command';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Separator } from '@/components/ui/separator';

interface DataTableFacetedFilterProps<TData, TValue> {
  column?: Column<TData, TValue>;
  title?: string;
  options?: {
    label: string;
    value: string;
    icon?: React.ComponentType<{ className?: string }>;
  }[];
  singleSelect?: boolean;
  defaultValues?: readonly string[];
  onToggleValue?: (values: string[], value: string) => string[];
  footer?: React.ReactNode;
  searchValue?: string;
  onSearchValueChange?: (value: string) => void;
  isLoading?: boolean;
  hasMore?: boolean;
  isLoadingMore?: boolean;
  onLoadMore?: () => void | Promise<unknown>;
}

/** Renders the searchable faceted filter backed by a TanStack Table column. */
export function DataTableFacetedFilter<TData, TValue>({
  column,
  title,
  options = [],
  singleSelect = false,
  defaultValues,
  onToggleValue,
  footer,
  searchValue,
  onSearchValueChange,
  isLoading = false,
  hasMore = false,
  isLoadingMore = false,
  onLoadMore,
}: DataTableFacetedFilterProps<TData, TValue>) {
  const { t } = useTranslation();

  const facets = column?.getFacetedUniqueValues() || new Map();
  const filterValue = column?.getFilterValue();
  const storedValues = singleSelect ? new Set(filterValue ? [filterValue as string] : []) : new Set((filterValue || []) as string[]);
  const selectedValues = defaultValues && !storedValues.size ? new Set(defaultValues) : storedValues;

  return (
    <Popover
      onOpenChange={(open) => {
        if (!open) onSearchValueChange?.('');
      }}
    >
      <PopoverTrigger asChild>
        <Button variant='outline' size='sm' className='h-8 border-dashed'>
          <PlusCircledIcon className='h-4 w-4' />
          {title}
          {storedValues?.size > 0 && (
            <>
              <Separator orientation='vertical' className='mx-2 h-4' />
              <Badge variant='secondary' className='rounded-sm px-1 font-normal lg:hidden'>
                {storedValues.size}
              </Badge>
              <div className='hidden space-x-1 lg:flex'>
                {storedValues.size > 2 ? (
                  <Badge variant='secondary' className='rounded-sm px-1 font-normal'>
                    {t('common.selectedItems', { count: storedValues.size })}
                  </Badge>
                ) : (
                  options
                    ?.filter((option) => storedValues.has(option.value))
                    .map((option) => (
                      <Badge variant='secondary' key={option.value} className='rounded-sm px-1 font-normal'>
                        {option.label}
                      </Badge>
                    ))
                )}
              </div>
            </>
          )}
        </Button>
      </PopoverTrigger>
      <PopoverContent className='w-[200px] p-0' align='start'>
        <Command shouldFilter={onSearchValueChange ? false : undefined}>
          <CommandInput
            placeholder={title}
            value={onSearchValueChange ? (searchValue ?? '') : undefined}
            onValueChange={onSearchValueChange}
          />
          <CommandList hasMore={hasMore} isLoadingMore={isLoadingMore} onLoadMore={onLoadMore}>
            {!onSearchValueChange && <CommandEmpty>{t('common.noResultsFound')}</CommandEmpty>}
            {onSearchValueChange && options.length === 0 ? (
              <div className='py-6 text-center text-sm'>{isLoading ? t('common.loading') : t('common.noResultsFound')}</div>
            ) : (
              <CommandGroup>
                {options?.map((option) => {
                  const isSelected = selectedValues.has(option.value);
                  return (
                    <CommandItem
                      key={option.value}
                      onSelect={() => {
                        if (singleSelect) {
                          // Single select mode: set value directly or clear if already selected
                          column?.setFilterValue(isSelected ? undefined : option.value);
                        } else if (onToggleValue) {
                          const next = onToggleValue(Array.from(storedValues), option.value);
                          column?.setFilterValue(next.length ? next : undefined);
                        } else {
                          // Multi select mode: toggle selection
                          if (isSelected) {
                            selectedValues.delete(option.value);
                          } else {
                            selectedValues.add(option.value);
                          }
                          const filterValues = Array.from(selectedValues);
                          column?.setFilterValue(filterValues?.length ? filterValues : undefined);
                        }
                      }}
                    >
                      <div
                        className={cn(
                          'border-primary flex h-4 w-4 items-center justify-center rounded-sm border',
                          isSelected ? 'bg-primary text-primary-foreground' : 'opacity-50 [&_svg]:invisible'
                        )}
                      >
                        <CheckIcon className={cn('h-4 w-4')} />
                      </div>
                      {option.icon && <option.icon className='text-muted-foreground h-4 w-4' />}
                      <span>{option.label}</span>
                      {facets?.has(option.value) && (
                        <span className='ml-auto flex h-4 w-4 items-center justify-center font-mono text-xs'>
                          {facets.get(option.value)}
                        </span>
                      )}
                    </CommandItem>
                  );
                })}
              </CommandGroup>
            )}
            {isLoadingMore && <div className='py-2 text-center text-sm'>{t('common.loading')}</div>}
            {footer && (
              <>
                <CommandSeparator />
                <CommandGroup>{footer}</CommandGroup>
              </>
            )}
            {storedValues.size > 0 && (
              <>
                <CommandSeparator />
                <CommandGroup>
                  <CommandItem onSelect={() => column?.setFilterValue(undefined)} className='justify-center text-center'>
                    {t('common.clearFilters')}
                  </CommandItem>
                </CommandGroup>
              </>
            )}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  );
}
