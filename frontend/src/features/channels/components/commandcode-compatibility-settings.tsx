// Purpose: Render the full-width setting row and expanded model picker for Claude Code compatibility mode and upstream model selection on Command Code Anthropic channels.
// Related files:
//   frontend/src/features/channels/components/channels-action-dialog.tsx
//   frontend/src/features/channels/data/commandcode-compatibility.ts
//   frontend/src/features/channels/data/schema.ts
//   frontend/src/locales/en/channels.json
//   frontend/src/locales/zh-CN/channels.json
// Applicable rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-ui.md
// Notes:
//   Candidates always equal the current supportedModels; model preview only provides updating/error state; historical selections are preserved in full and removable.
//   Toggling off changes only enabled and keeps models; an empty selection can be saved and matches no requests (final matching is performed exactly by model on the backend).

'use client';

import { useEffect, useId, useMemo, useRef, useState } from 'react';
import { useFormContext, useWatch } from 'react-hook-form';
import { useTranslation } from 'react-i18next';
import { AlertTriangle, Check, ChevronDown, Info, Loader2, RefreshCw, X } from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Command, CommandEmpty, CommandInput, CommandItem, CommandList } from '@/components/ui/command';
import { FormField, FormItem, FormMessage } from '@/components/ui/form';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Switch } from '@/components/ui/switch';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import {
  buildCompatibilityModelSelection,
  dedupeModelIds,
  filterCompatibilityCandidates,
  toggleCompatibilityModel,
} from '../data/commandcode-compatibility';

export type CompatibilityPopoverEmptyState = 'noMatches' | 'updateFailed' | 'empty';

export function resolveCompatibilityPopoverEmptyState({
  hasSearchQuery,
  hasCandidates,
  isError,
}: {
  hasSearchQuery: boolean;
  hasCandidates: boolean;
  isError: boolean;
}): CompatibilityPopoverEmptyState {
  if (hasSearchQuery) return 'noMatches';
  if (isError) return 'updateFailed';
  return hasCandidates ? 'noMatches' : 'empty';
}

type CompatibilityFormValues = {
  settings: {
    commandCodeCompatibility: {
      enabled?: boolean | null;
      models?: string[] | null;
    } | null;
  };
};

const ENABLED_FIELD = 'settings.commandCodeCompatibility.enabled' as const;
const MODELS_FIELD = 'settings.commandCodeCompatibility.models' as const;

/** Maximum number of selected chips shown directly; overflow is represented by +N and remains manageable via removal actions. */
const MAX_VISIBLE_SELECTED = 3;

interface CommandCodeCompatibilitySettingsProps {
  supportedModels: readonly string[];
  preview: {
    isUpdating: boolean;
    isError: boolean;
    onRetry: () => void;
  };
  portalContainer?: HTMLElement | null;
}

function ModelOptionLabel({
  model,
  isStale,
  notInListLabel,
  tooltipOpen,
}: {
  model: string;
  isStale: boolean;
  notInListLabel: string;
  tooltipOpen: boolean;
}) {
  return (
    <Tooltip open={tooltipOpen}>
      <TooltipTrigger asChild>
        <span className='min-w-0 flex-1 truncate'>{model}</span>
      </TooltipTrigger>
      <TooltipContent className='max-w-xs'>
        <p className='font-mono break-all'>{model}</p>
        {isStale && <p className='mt-1'>{notInListLabel}</p>}
      </TooltipContent>
    </Tooltip>
  );
}

function SelectedModelChip({
  model,
  isStale,
  removeLabel,
  notInListLabel,
  onRemove,
}: {
  model: string;
  isStale: boolean;
  removeLabel: string;
  notInListLabel: string;
  onRemove: () => void;
}) {
  return (
    <span className='bg-secondary/70 text-secondary-foreground inline-flex max-w-full min-w-0 items-center gap-1 rounded-md border py-0.5 pr-1 pl-2 text-xs'>
      <Tooltip>
        <TooltipTrigger asChild>
          <span
            tabIndex={0}
            data-testid='commandcode-anthropic-compatibility-selected-model'
            className='min-w-0 truncate font-mono'
          >
            {model}
          </span>
        </TooltipTrigger>
        <TooltipContent className='max-w-xs'>
          <p className='font-mono break-all'>{model}</p>
          {isStale && <p className='mt-1'>{notInListLabel}</p>}
        </TooltipContent>
      </Tooltip>
      {isStale && (
        <AlertTriangle
          aria-hidden='true'
          className='h-3 w-3 shrink-0 text-amber-600 dark:text-amber-400'
        />
      )}
      <button
        type='button'
        aria-label={removeLabel}
        data-testid='commandcode-anthropic-compatibility-remove-model'
        data-model={model}
        onClick={onRemove}
        className='hover:text-destructive focus-visible:ring-ring inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-sm outline-none focus-visible:ring-2'
      >
        <X className='h-3 w-3' aria-hidden='true' />
      </button>
    </span>
  );
}

export function CommandCodeCompatibilitySettings({ supportedModels, preview, portalContainer }: CommandCodeCompatibilitySettingsProps) {
  const { t } = useTranslation();
  const form = useFormContext<CompatibilityFormValues>();
  const titleId = useId();
  const descriptionId = useId();
  const modelsTitleId = useId();
  const switchRef = useRef<HTMLButtonElement | null>(null);
  const [popoverOpen, setPopoverOpen] = useState(false);
  const [search, setSearch] = useState('');
  const [activeModel, setActiveModel] = useState<string | null>(null);
  const [showActiveModelTooltip, setShowActiveModelTooltip] = useState(false);

  const enabled = useWatch({ control: form.control, name: ENABLED_FIELD }) === true;
  const selectedModels = useWatch({ control: form.control, name: MODELS_FIELD }) ?? [];

  const selection = useMemo(
    () => buildCompatibilityModelSelection({ supportedModels, selectedModels }),
    [supportedModels, selectedModels]
  );
  const selectedSet = useMemo(() => new Set(selection.selected), [selection.selected]);
  const staleSet = useMemo(() => new Set(selection.staleSelected), [selection.staleSelected]);
  const filteredCandidates = useMemo(
    () => filterCompatibilityCandidates(selection.candidates, search),
    [selection.candidates, search]
  );

  const visibleSelected = selection.selected.slice(0, MAX_VISIBLE_SELECTED);
  const hiddenSelected = selection.selected.slice(MAX_VISIBLE_SELECTED);
  const hiddenSelectedCount = hiddenSelected.length;
  // Candidate selections hidden by the +N truncation are already listed in the
  // candidate list (selected state, toggle removes them). Only stale hidden
  // selections need their own popover rows; duplicating candidates there would
  // show the same model twice. The search box filters these overflow rows too.
  const filteredStaleHiddenSelected = filterCompatibilityCandidates(
    hiddenSelected.filter((model) => staleSet.has(model)),
    search
  );

  // Turning the switch off also closes the picker popover; the collapsed section is unreachable, so focus returns to the switch.
  useEffect(() => {
    if (!enabled) {
      setPopoverOpen(false);
      setSearch('');
      setActiveModel(null);
      setShowActiveModelTooltip(false);
    }
  }, [enabled]);

  const resetPopoverState = () => {
    setSearch('');
    setActiveModel(null);
    setShowActiveModelTooltip(false);
  };

  const latestSelectedModels = (): string[] => dedupeModelIds(form.getValues(MODELS_FIELD) ?? []);

  const handleToggleModel = (onChange: (models: string[]) => void, model: string) => {
    onChange(toggleCompatibilityModel(latestSelectedModels(), model));
  };

  const handleRemoveModel = (onChange: (models: string[]) => void, model: string) => {
    onChange(latestSelectedModels().filter((item) => item !== model));
  };

  const clearSelection = (onChange: (models: string[]) => void) => {
    onChange([]);
  };

  const label = t('channels.dialogs.commandCodeCompatibility.label');
  const tooltipTitle = t('channels.dialogs.commandCodeCompatibility.tooltip.title');
  const notInListLabel = t('channels.dialogs.commandCodeCompatibility.models.notInCurrentList');
  const popoverEmptyState = resolveCompatibilityPopoverEmptyState({
    hasSearchQuery: search.trim().length > 0,
    hasCandidates: selection.candidates.length > 0,
    isError: preview.isError,
  });

  return (
    <div className='space-y-3 rounded-md border p-3' data-testid='commandcode-anthropic-compatibility'>
      <FormField
        control={form.control}
        name={ENABLED_FIELD}
        render={({ field }) => (
          <FormItem className='grid-cols-1'>
            <div className='flex items-start justify-between gap-3'>
              <div className='min-w-0 space-y-1'>
                <div className='flex items-center gap-1.5'>
                  <span id={titleId} className='text-sm leading-none font-medium'>
                    {label}
                  </span>
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <button
                        type='button'
                        aria-label={tooltipTitle}
                        data-testid='commandcode-anthropic-compatibility-tooltip-trigger'
                        className='text-muted-foreground hover:text-foreground inline-flex shrink-0 items-center outline-none focus-visible:ring-ring focus-visible:ring-2 focus-visible:ring-offset-2 rounded-sm'
                      >
                        <Info className='h-3.5 w-3.5' aria-hidden='true' />
                      </button>
                    </TooltipTrigger>
                    <TooltipContent side='top' className='max-w-xs'>
                      <p className='font-medium'>{tooltipTitle}</p>
                      <ul className='mt-1 list-disc space-y-1 pl-4 text-left'>
                        <li>{t('channels.dialogs.commandCodeCompatibility.tooltip.system')}</li>
                        <li>{t('channels.dialogs.commandCodeCompatibility.tooltip.thinking')}</li>
                        <li>{t('channels.dialogs.commandCodeCompatibility.tooltip.images')}</li>
                      </ul>
                    </TooltipContent>
                  </Tooltip>
                </div>
                <p id={descriptionId} className='text-muted-foreground text-xs'>
                  {t('channels.dialogs.commandCodeCompatibility.description')}
                </p>
              </div>
              <Switch
                ref={(node: HTMLButtonElement | null) => {
                  switchRef.current = node;
                  field.ref(node);
                }}
                checked={field.value === true}
                onBlur={field.onBlur}
                onCheckedChange={(checked) => {
                  field.onChange(checked);
                  if (!checked) {
                    setPopoverOpen(false);
                    resetPopoverState();
                    switchRef.current?.focus();
                  }
                }}
                aria-labelledby={titleId}
                aria-describedby={descriptionId}
                className='mt-0.5 shrink-0'
                data-testid='commandcode-anthropic-compatibility-enabled'
              />
            </div>
          </FormItem>
        )}
      />

      {!enabled && selection.selected.length > 0 && (
        <p
          role='status'
          className='text-muted-foreground bg-muted/60 inline-flex max-w-full items-center gap-1.5 rounded-md px-2 py-1 text-xs'
        >
          <Info className='h-3.5 w-3.5 shrink-0' aria-hidden='true' />
          <span className='min-w-0'>
            {t('channels.dialogs.commandCodeCompatibility.models.retained', {
              count: selection.selected.length,
              defaultValue: '{{count}} models retained while disabled',
            })}
          </span>
        </p>
      )}

      {enabled && (
        <FormField
          control={form.control}
          name={MODELS_FIELD}
          render={({ field }) => (
            <FormItem className='grid-cols-1 space-y-2 border-t pt-3' role='group' aria-labelledby={modelsTitleId}>
              <div className='flex min-w-0 flex-wrap items-center justify-between gap-2'>
                <span id={modelsTitleId} className='text-sm font-medium'>
                  {t('channels.dialogs.commandCodeCompatibility.models.label')}
                </span>
                {selection.selected.length > 0 && (
                  <Button
                    type='button'
                    variant='ghost'
                    size='sm'
                    className='h-6 shrink-0 px-2 text-xs'
                    onClick={() => clearSelection(field.onChange)}
                    data-testid='commandcode-anthropic-compatibility-clear'
                  >
                    {t('channels.dialogs.commandCodeCompatibility.models.clear')}
                  </Button>
                )}
              </div>

              <div className='flex min-w-0 flex-wrap items-center gap-1.5'>
                {visibleSelected.map((model) => (
                  <SelectedModelChip
                    key={model}
                    model={model}
                    isStale={staleSet.has(model)}
                    removeLabel={t('channels.dialogs.commandCodeCompatibility.models.remove', { model })}
                    notInListLabel={notInListLabel}
                    onRemove={() => handleRemoveModel(field.onChange, model)}
                  />
                ))}
                {hiddenSelectedCount > 0 && (
                  <Badge
                    variant='secondary'
                    className='shrink-0'
                    data-testid='commandcode-anthropic-compatibility-more'
                  >
                    <span aria-hidden='true'>+{hiddenSelectedCount}</span>
                    <span className='sr-only'>
                      {t('channels.dialogs.commandCodeCompatibility.models.moreLabel', { count: hiddenSelectedCount })}
                    </span>
                  </Badge>
                )}

                <Popover
                  open={popoverOpen}
                  onOpenChange={(open) => {
                    setPopoverOpen(open);
                    resetPopoverState();
                  }}
                >
                  <PopoverTrigger asChild>
                    <Button
                      type='button'
                      variant='outline'
                      size='sm'
                      className='h-7 shrink-0 font-normal'
                      ref={field.ref}
                      onBlur={field.onBlur}
                      data-testid='commandcode-anthropic-compatibility-models'
                    >
                      {t('channels.dialogs.commandCodeCompatibility.models.selectButton')}
                      <ChevronDown className='h-3.5 w-3.5 opacity-60' aria-hidden='true' />
                    </Button>
                  </PopoverTrigger>
                  <PopoverContent
                    align='start'
                    side='bottom'
                    collisionPadding={8}
                    container={portalContainer ?? undefined}
                    className='w-72 max-w-[calc(100vw-2rem)] p-0'
                  >
                    <Command
                      shouldFilter={false}
                      value={activeModel ?? ''}
                      onValueChange={(value) => setActiveModel(value || null)}
                      onPointerMove={(event) => {
                        if ((event.target as HTMLElement).closest('[cmdk-item]')) {
                          setShowActiveModelTooltip(true);
                        }
                      }}
                      onPointerLeave={() => setShowActiveModelTooltip(false)}
                      onKeyDown={(event) => {
                        if (['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) {
                          setShowActiveModelTooltip(true);
                        }
                      }}
                      label={t('channels.dialogs.commandCodeCompatibility.models.search')}
                      data-testid='commandcode-anthropic-compatibility-search-root'
                    >
                      <CommandInput
                        value={search}
                        onValueChange={(value) => {
                          setSearch(value);
                          setActiveModel(null);
                          setShowActiveModelTooltip(false);
                        }}
                        placeholder={t('channels.dialogs.commandCodeCompatibility.models.search')}
                        data-testid='commandcode-anthropic-compatibility-search'
                        autoCorrect='off'
                        autoCapitalize='none'
                        spellCheck={false}
                      />
                      <CommandList className='max-h-60' data-testid='commandcode-anthropic-compatibility-list'>
                        {filteredCandidates.length === 0 && filteredStaleHiddenSelected.length === 0 ? (
                          <CommandEmpty data-testid='commandcode-anthropic-compatibility-empty'>
                            {t(`channels.dialogs.commandCodeCompatibility.models.${popoverEmptyState}`)}
                          </CommandEmpty>
                        ) : (
                          <>
                            {filteredStaleHiddenSelected.map((model) => (
                              <CommandItem
                                key={model}
                                value={model}
                                data-testid='commandcode-anthropic-compatibility-hidden-selected'
                                data-model={model}
                                className='font-mono'
                                onSelect={() => handleRemoveModel(field.onChange, model)}
                              >
                                <Check className='size-4 shrink-0' aria-hidden='true' />
                                <ModelOptionLabel
                                  model={model}
                                  isStale
                                  notInListLabel={notInListLabel}
                                  tooltipOpen={showActiveModelTooltip && activeModel === model}
                                />
                                <AlertTriangle
                                  aria-hidden='true'
                                  className='h-3.5 w-3.5 shrink-0 text-amber-600 dark:text-amber-400'
                                />
                                <span className='sr-only'>
                                  ({t('channels.dialogs.commandCodeCompatibility.models.selectedState')})
                                </span>
                                <button
                                  type='button'
                                  aria-label={t('channels.dialogs.commandCodeCompatibility.models.remove', { model })}
                                  data-testid='commandcode-anthropic-compatibility-remove-hidden-model'
                                  data-model={model}
                                  onClick={(event) => {
                                    event.stopPropagation();
                                    handleRemoveModel(field.onChange, model);
                                  }}
                                  className='hover:text-destructive focus-visible:ring-ring inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-sm outline-none focus-visible:ring-2'
                                >
                                  <X className='h-3.5 w-3.5' aria-hidden='true' />
                                </button>
                              </CommandItem>
                            ))}
                            {filteredCandidates.map((model) => {
                              const isSelected = selectedSet.has(model);
                              return (
                                <CommandItem
                                  key={model}
                                  value={model}
                                  data-testid='commandcode-anthropic-compatibility-option'
                                  data-model={model}
                                  className='font-mono'
                                  onSelect={() => handleToggleModel(field.onChange, model)}
                                >
                                  {isSelected ? (
                                    <Check className='size-4 shrink-0' aria-hidden='true' />
                                  ) : (
                                    <span className='size-4 shrink-0' aria-hidden='true' />
                                  )}
                                  <ModelOptionLabel
                                    model={model}
                                    isStale={false}
                                    notInListLabel={notInListLabel}
                                    tooltipOpen={showActiveModelTooltip && activeModel === model}
                                  />
                                  {isSelected && (
                                    <span className='sr-only'>
                                      ({t('channels.dialogs.commandCodeCompatibility.models.selectedState')})
                                    </span>
                                  )}
                                </CommandItem>
                              );
                            })}
                          </>
                        )}
                      </CommandList>
                    </Command>
                  </PopoverContent>
                </Popover>
              </div>

              <div className='space-y-1'>
                {preview.isUpdating && (
                  <p role='status' className='text-muted-foreground inline-flex items-center gap-1.5 text-xs'>
                    <Loader2 className='h-3.5 w-3.5 animate-spin' aria-hidden='true' />
                    {t('channels.dialogs.commandCodeCompatibility.models.updating')}
                  </p>
                )}
                {preview.isError && (
                  <p role='alert' className='text-destructive flex flex-wrap items-center gap-2 text-xs'>
                    <span>{t('channels.dialogs.commandCodeCompatibility.models.updateFailed')}</span>
                    <Button
                      type='button'
                      variant='link'
                      size='sm'
                      className='h-auto shrink-0 p-0 text-xs'
                      onClick={preview.onRetry}
                      data-testid='commandcode-anthropic-compatibility-retry-preview'
                    >
                      <RefreshCw className='h-3 w-3' aria-hidden='true' />
                      {t('common.buttons.retry')}
                    </Button>
                  </p>
                )}
                {!preview.isError && selection.candidates.length === 0 && (
                  <p role='status' className='text-muted-foreground text-xs'>
                    {t('channels.dialogs.commandCodeCompatibility.models.empty')}
                  </p>
                )}
                {selection.selected.length === 0 && (
                  <p role='status' className='text-muted-foreground text-xs'>
                    {t('channels.dialogs.commandCodeCompatibility.models.inactive')}
                  </p>
                )}
                {selection.staleSelected.length > 0 && (
                  <p role='status' className='text-muted-foreground text-xs'>
                    {t('channels.dialogs.commandCodeCompatibility.models.staleHint', { count: selection.staleSelected.length })}
                  </p>
                )}
              </div>

              <FormMessage />
            </FormItem>
          )}
        />
      )}
    </div>
  );
}
