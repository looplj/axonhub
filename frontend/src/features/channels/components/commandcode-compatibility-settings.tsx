// Purpose: Render the Claude Code compatibility setting and its upstream model picker on Command Code Anthropic channels.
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
import { AlertTriangle, Check, ChevronDown, Info, Loader2, RefreshCw, X } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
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
const MAX_HIDDEN_PREVIEW = 3;

interface CommandCodeCompatibilitySettingsProps {
  supportedModels: readonly string[];
  preview: {
    isUpdating: boolean;
    isError: boolean;
    onRetry: () => void;
  };
  portalContainer?: HTMLElement | null;
}

function ModelId({ model }: { model: string }) {
  // Reserve space for the model variant while allowing CSS to truncate the prefix to the available width.
  const characters = Array.from(model);
  const suffix = characters.splice(-14).join('');
  return (
    <span className='flex min-w-0'>
      <span className='min-w-0 truncate'>{characters.join('')}</span>
      <span className='min-w-0 shrink-0'>{suffix}</span>
    </span>
  );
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
        <span className='min-w-0 flex-1'>
          <ModelId model={model} />
        </span>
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
    <span
      className={cn(
        'bg-secondary/70 text-secondary-foreground inline-flex max-w-full min-w-0 items-center gap-1 rounded-md border py-0.5 pr-1 pl-2 text-xs',
        isStale && 'border-amber-500/40'
      )}
    >
      <Tooltip>
        <TooltipTrigger asChild>
          <span tabIndex={0} data-testid='commandcode-anthropic-compatibility-selected-model' className='min-w-0 font-mono'>
            <ModelId model={model} />
          </span>
        </TooltipTrigger>
        <TooltipContent className='max-w-xs'>
          <p className='font-mono break-all'>{model}</p>
          {isStale && <p className='mt-1'>{notInListLabel}</p>}
        </TooltipContent>
      </Tooltip>
      {isStale && <AlertTriangle aria-hidden='true' className='h-3 w-3 shrink-0 text-amber-600 dark:text-amber-400' />}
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
  const selectionStatusId = useId();
  const modelsTriggerRef = useRef<HTMLButtonElement>(null);
  const [popoverOpen, setPopoverOpen] = useState(false);
  const [search, setSearch] = useState('');
  const [activeModel, setActiveModel] = useState<string | null>(null);
  const [showActiveModelTooltip, setShowActiveModelTooltip] = useState(false);

  const enabled = useWatch({ control: form.control, name: ENABLED_FIELD }) === true;
  const selectedModels = useWatch({ control: form.control, name: MODELS_FIELD }) ?? [];

  const selection = useMemo(() => buildCompatibilityModelSelection({ supportedModels, selectedModels }), [supportedModels, selectedModels]);
  const selectedSet = useMemo(() => new Set(selection.selected), [selection.selected]);
  const staleSet = useMemo(() => new Set(selection.staleSelected), [selection.staleSelected]);
  const filteredCandidates = useMemo(() => filterCompatibilityCandidates(selection.candidates, search), [selection.candidates, search]);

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

  // Close the picker when an external form reset disables compatibility.
  useEffect(() => {
    if (!enabled) {
      setPopoverOpen(false);
      setSearch('');
      setActiveModel(null);
      setShowActiveModelTooltip(false);
    }
  }, [enabled]);

  const handlePopoverOpenChange = (open: boolean) => {
    setPopoverOpen(open);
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

  const label = t('channels.dialogs.commandCodeCompatibility.label');
  const tooltipTitle = t('channels.dialogs.commandCodeCompatibility.tooltip.title');
  const notInListLabel = t('channels.dialogs.commandCodeCompatibility.models.notInCurrentList');
  const hasSelection = selection.selected.length > 0;
  const hasNoCandidates = !preview.isError && selection.candidates.length === 0;
  const hasStatus = preview.isUpdating || preview.isError || hasNoCandidates || !hasSelection || selection.staleSelected.length > 0;
  const popoverEmptyState = resolveCompatibilityPopoverEmptyState({
    hasSearchQuery: search.trim().length > 0,
    hasCandidates: selection.candidates.length > 0,
    isError: preview.isError,
  });

  return (
    <div className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8' data-testid='commandcode-anthropic-compatibility'>
      <div className='min-w-0 text-sm leading-5 font-medium md:col-span-2 md:pt-2'>
        <span id={titleId}>{label}</span>{' '}
        <Tooltip>
          <TooltipTrigger asChild>
            <button
              type='button'
              aria-label={tooltipTitle}
              data-testid='commandcode-anthropic-compatibility-tooltip-trigger'
              className='text-muted-foreground hover:text-foreground focus-visible:ring-ring inline-flex rounded-sm align-middle outline-none focus-visible:ring-2'
            >
              <Info className='size-3.5' aria-hidden='true' />
            </button>
          </TooltipTrigger>
          <TooltipContent side='top' className='max-w-xs text-left text-wrap'>
            <p>{t('channels.dialogs.commandCodeCompatibility.description')}</p>
            <ul className='mt-1 list-disc space-y-1 pl-4'>
              <li>{t('channels.dialogs.commandCodeCompatibility.tooltip.system')}</li>
              <li>{t('channels.dialogs.commandCodeCompatibility.tooltip.thinking')}</li>
              <li>{t('channels.dialogs.commandCodeCompatibility.tooltip.images')}</li>
            </ul>
          </TooltipContent>
        </Tooltip>
      </div>

      <FormField
        control={form.control}
        name={MODELS_FIELD}
        render={({ field }) => (
          <FormItem className='min-w-0 md:col-span-6'>
            <div className='flex min-h-9 flex-wrap items-center gap-x-2.5 gap-y-1'>
              <FormField
                control={form.control}
                name={ENABLED_FIELD}
                render={({ field: enabledField }) => (
                  <Switch
                    ref={enabledField.ref}
                    checked={enabled}
                    onBlur={enabledField.onBlur}
                    onCheckedChange={(checked) => {
                      enabledField.onChange(checked);
                      if (!checked) handlePopoverOpenChange(false);
                    }}
                    aria-labelledby={titleId}
                    aria-describedby={hasSelection === enabled ? undefined : selectionStatusId}
                    className='shrink-0'
                    data-testid='commandcode-anthropic-compatibility-enabled'
                  />
                )}
              />

              {!enabled && hasSelection && (
                <p
                  id={selectionStatusId}
                  role='status'
                  className='text-muted-foreground bg-muted/60 inline-flex max-w-full items-center gap-1.5 rounded-md px-2 py-1 text-xs'
                >
                  <Info className='size-3.5 shrink-0' aria-hidden='true' />
                  {t('channels.dialogs.commandCodeCompatibility.models.retained', {
                    count: selection.selected.length,
                    defaultValue: '{{count}} models retained while disabled',
                  })}
                </p>
              )}

              {enabled && (
                <Popover open={popoverOpen} onOpenChange={handlePopoverOpenChange}>
                  <PopoverTrigger asChild>
                    <Button
                      type='button'
                      variant='outline'
                      size='sm'
                      className='text-xs font-normal'
                      ref={(node) => {
                        modelsTriggerRef.current = node;
                        field.ref(node);
                      }}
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
                    className='w-[min(26rem,calc(100vw-2rem))] p-0'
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
                        className='text-base md:text-sm'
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
                                aria-label={t('channels.dialogs.commandCodeCompatibility.models.remove', { model })}
                                onSelect={() => handleRemoveModel(field.onChange, model)}
                              >
                                <Check className='size-4 shrink-0' aria-hidden='true' />
                                <ModelOptionLabel
                                  model={model}
                                  isStale
                                  notInListLabel={notInListLabel}
                                  tooltipOpen={showActiveModelTooltip && activeModel === model}
                                />
                                <AlertTriangle aria-hidden='true' className='h-3.5 w-3.5 shrink-0 text-amber-600 dark:text-amber-400' />
                                <span
                                  aria-hidden='true'
                                  data-testid='commandcode-anthropic-compatibility-remove-hidden-model'
                                  data-model={model}
                                  className='text-destructive inline-flex size-5 shrink-0 items-center justify-center'
                                >
                                  <X className='size-3.5' />
                                </span>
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
                                    <span className='sr-only'>({t('channels.dialogs.commandCodeCompatibility.models.selectedState')})</span>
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
              )}
              {enabled && hasSelection && (
                <Button
                  type='button'
                  variant='ghost'
                  size='sm'
                  className='text-muted-foreground hover:text-destructive ml-auto h-8 px-2 text-xs'
                  onClick={() => {
                    field.onChange([]);
                    modelsTriggerRef.current?.focus();
                  }}
                  data-testid='commandcode-anthropic-compatibility-clear'
                >
                  {t('channels.dialogs.commandCodeCompatibility.models.clear')}
                </Button>
              )}
            </div>

            {enabled && hasSelection && (
              <div
                role='group'
                aria-label={t('channels.dialogs.commandCodeCompatibility.models.label')}
                className='flex min-w-0 flex-wrap items-center gap-1.5'
              >
                {visibleSelected.map((model) => (
                  <SelectedModelChip
                    key={model}
                    model={model}
                    isStale={staleSet.has(model)}
                    removeLabel={t('channels.dialogs.commandCodeCompatibility.models.remove', { model })}
                    notInListLabel={notInListLabel}
                    onRemove={() => {
                      handleRemoveModel(field.onChange, model);
                      modelsTriggerRef.current?.focus();
                    }}
                  />
                ))}
                {hiddenSelectedCount > 0 && (
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <Badge variant='secondary' className='hover:bg-accent cursor-pointer outline-none' asChild>
                        <button
                          type='button'
                          aria-haspopup='dialog'
                          aria-expanded={popoverOpen}
                          data-testid='commandcode-anthropic-compatibility-more'
                          onClick={() => handlePopoverOpenChange(true)}
                        >
                          <span aria-hidden='true'>+{hiddenSelectedCount}</span>
                          <span className='sr-only'>
                            {t('channels.dialogs.commandCodeCompatibility.models.moreLabel', { count: hiddenSelectedCount })}
                          </span>
                        </button>
                      </Badge>
                    </TooltipTrigger>
                    <TooltipContent className='max-w-xs text-left'>
                      <ul className='font-mono break-all'>
                        {hiddenSelected.slice(0, MAX_HIDDEN_PREVIEW).map((model) => (
                          <li key={model}>{model}</li>
                        ))}
                      </ul>
                      {hiddenSelectedCount > MAX_HIDDEN_PREVIEW && (
                        <p className='mt-1'>
                          {t('channels.dialogs.commandCodeCompatibility.models.moreLabel', {
                            count: hiddenSelectedCount - MAX_HIDDEN_PREVIEW,
                          })}
                        </p>
                      )}
                    </TooltipContent>
                  </Tooltip>
                )}
              </div>
            )}

            {enabled && hasStatus && (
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
                {hasNoCandidates && (
                  <p role='status' className='text-muted-foreground text-xs'>
                    {t('channels.dialogs.commandCodeCompatibility.models.empty')}
                  </p>
                )}
                {!hasSelection && (
                  <p id={selectionStatusId} role='status' className='text-xs text-amber-600 dark:text-amber-400'>
                    {t('channels.dialogs.commandCodeCompatibility.models.inactive')}
                  </p>
                )}
                {selection.staleSelected.length > 0 && (
                  <p role='status' className='text-xs text-amber-600 dark:text-amber-400'>
                    {t('channels.dialogs.commandCodeCompatibility.models.staleHint', { count: selection.staleSelected.length })}
                  </p>
                )}
              </div>
            )}
            {enabled && <FormMessage />}
          </FormItem>
        )}
      />
    </div>
  );
}
