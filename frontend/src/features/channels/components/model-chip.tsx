// 职责: 在渠道支持模型列表和 Claude 兼容设置中显示可移除的模型标签。
// 关联文件:
//   frontend/src/features/channels/components/channels-action-dialog.tsx
//   frontend/src/features/channels/components/commandcode-compatibility-settings.tsx
//   frontend/src/features/channels/components/manual-model-badge.tsx
//   frontend/src/components/ui/badge.tsx
//   frontend/src/locales/en/channels.json
//   frontend/src/locales/zh-CN/channels.json
// 遵循的 Rules:
//   .agents/rules/frontend-ui.md
//   .agents/rules/frontend-i18n.md

import { AlertTriangle, X } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { ManualModelBadge } from './manual-model-badge';

export function ModelId({ model }: { model: string }) {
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

interface ModelChipProps {
  model: string;
  isManual?: boolean;
  warning?: string;
  labelTestId?: string;
  removeTestId?: string;
  onRemove: () => void;
}

export function ModelChip({ model, isManual, warning, labelTestId, removeTestId, onRemove }: ModelChipProps) {
  const { t } = useTranslation();

  return (
    <Badge variant='secondary' className={cn('min-h-7 max-w-full min-w-0 text-xs', warning && 'border-amber-500/40')}>
      <Tooltip>
        <TooltipTrigger asChild>
          <span tabIndex={0} data-testid={labelTestId} className='min-w-0'>
            <ModelId model={model} />
          </span>
        </TooltipTrigger>
        <TooltipContent className='max-w-xs'>
          <p className='font-mono break-all'>{model}</p>
          {warning && <p className='mt-1'>{warning}</p>}
        </TooltipContent>
      </Tooltip>
      <ManualModelBadge isManual={isManual} className='ml-1' />
      {warning && <AlertTriangle aria-hidden='true' className='shrink-0 text-amber-600 dark:text-amber-400' />}
      <button
        type='button'
        aria-label={t('channels.models.remove', { model })}
        data-testid={removeTestId}
        data-model={model}
        onClick={onRemove}
        className='hover:text-destructive focus-visible:ring-ring ml-1 inline-flex shrink-0 items-center rounded-sm focus-visible:ring-2'
      >
        <X size={12} aria-hidden='true' />
      </button>
    </Badge>
  );
}
