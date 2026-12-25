// 职责: 在渠道列表健康列展示当前实例的 429 内存软冷却倒计时与机制说明。
// 关联文件:
//   frontend/src/features/channels/components/channels-columns.tsx
//   frontend/src/features/channels/data/channels.ts
//   frontend/src/features/channels/data/schema.ts
//   frontend/src/locales/en/channels.json
//   frontend/src/locales/zh-CN/channels.json
// 遵循的 Rules:
//   .agents/rules/frontend-i18n.md
// 注意事项:
//   软冷却仅存在当前实例内存且上限 5 分钟，倒计时归零后组件应自动隐藏。

import { memo, useEffect, useState } from 'react';
import { Clock } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';

interface ChannelCooldownBadgeProps {
  cooldownUntil: Date | string | null | undefined;
}

function formatRemainingDuration(remainingMs: number): string {
  const totalSeconds = Math.max(1, Math.ceil(remainingMs / 1000));
  const minutes = Math.floor(totalSeconds / 60);
  const seconds = totalSeconds % 60;
  if (minutes > 0) {
    return `${minutes}m ${seconds}s`;
  }
  return `${seconds}s`;
}

export const ChannelCooldownBadge = memo(({ cooldownUntil }: ChannelCooldownBadgeProps) => {
  const { t } = useTranslation();
  const targetMs = cooldownUntil ? new Date(cooldownUntil).getTime() : Number.NaN;
  const [nowMs, setNowMs] = useState(() => Date.now());

  useEffect(() => {
    if (!Number.isFinite(targetMs) || targetMs <= Date.now()) {
      return;
    }

    setNowMs(Date.now());
    const timer = window.setInterval(() => {
      const current = Date.now();
      setNowMs(current);
      if (current >= targetMs) {
        window.clearInterval(timer);
      }
    }, 1000);

    return () => window.clearInterval(timer);
  }, [targetMs]);

  if (!Number.isFinite(targetMs)) {
    return null;
  }

  const remainingMs = targetMs - nowMs;
  if (remainingMs <= 0) {
    return null;
  }

  const remainingText = formatRemainingDuration(remainingMs);
  const untilLabel = new Date(targetMs).toLocaleTimeString();

  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <div className='inline-flex cursor-help items-center gap-1 rounded-full bg-amber-500/10 px-2 py-0.5 text-[11px] font-medium text-amber-600 tabular-nums dark:text-amber-400'>
          <Clock className='h-3 w-3 shrink-0' />
          <span>{t('channels.columns.cooldownBadge', { remaining: remainingText })}</span>
        </div>
      </TooltipTrigger>
      <TooltipContent className='max-w-xs'>
        <div className='space-y-1 text-xs'>
          <div className='font-medium'>{t('channels.columns.cooldownTooltip.title', { time: untilLabel })}</div>
          <div className='text-muted-foreground'>{t('channels.columns.cooldownTooltip.description')}</div>
        </div>
      </TooltipContent>
    </Tooltip>
  );
});

ChannelCooldownBadge.displayName = 'ChannelCooldownBadge';
