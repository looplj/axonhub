// 职责: 展示渠道额度窗口、积分余额、逐 API key 额度账户、路由状态及可用的手动重置操作。
// 关联文件:
//   frontend/src/features/system/data/quotas.ts
//   frontend/src/features/system/data/mistral-quota.ts
//   frontend/src/features/system/data/vercel-quota.ts
//   frontend/src/components/claude-reset-credits.tsx
//   frontend/src/locales/en/system.json
//   frontend/src/locales/zh-CN/system.json
// 注意事项:
//   多密钥渠道折叠时按窗口展示可服务 key 的平均用量（最省 key 只决定重置标记），
//   限流窗口不能相加；逐 key 明细只在展开后挂载。
//   Mistral 是例外：月度花费按 ISO 币种汇总（多币种总电池取有可用 key 参与的币种池最小值），不渲染 PeriodQuotaEstimate；
//   Vercel 按 key 区分 Standard 与 Token Pass-scoped 作用域（后者不回退 AI Gateway Credits），按团队摘要 budget_group 去重汇总美元额度与积分余额，不渲染 PeriodQuotaEstimate；
//   金额必须经 currencies.format 格式化，不能硬编码货币符号。
import { useEffect, useId, useMemo, useState, type ReactNode } from 'react';
import { format } from 'date-fns';
import { useQueryClient } from '@tanstack/react-query';
import { Loader2, RefreshCw, Zap, Battery, BatteryLow, BatteryMedium, BatteryFull, BatteryWarning, ArrowUpDown } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import {
  DropdownMenu,
  DropdownMenuTrigger,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
} from '@/components/ui/dropdown-menu';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { ClaudeResetCredits } from '@/components/claude-reset-credits';
import type { ChannelQuotaRoutingMode } from '@/features/channels/data/schema';
import { getChannelQuotaRoutingIndicator } from '@/features/channels/utils/quota-routing-status';
import {
  isMistralChannelType,
  mistralAccountBudgetPool,
  mistralBarPercent,
  mistralChannelBudgetPool,
  mistralKeyCaption,
  sumMistralCurrencyBars,
  type MistralBudgetPool,
} from '@/features/system/data/mistral-quota';
import {
  formatVercelUSD,
  isVercelChannelType,
  summarizeVercelChannel,
  vercelAccountBatteryPercent,
  vercelAccountCreditsUSD,
  vercelBarPercent,
  vercelKeyCaption,
  vercelWindowLabelKey,
} from '@/features/system/data/vercel-quota';
import {
  useProviderQuotaStatuses,
  ProviderQuotaBalance,
  ProviderQuotaChannel,
  ProviderQuotaLimit,
  ProviderCodexCredits,
  ProviderNanoGPTQuotaData,
  NanoGPTQuotaWindow,
  ProviderSyntheticQuotaData,
  ProviderNeuralWattQuotaData,
  ProviderApertisQuotaData,
  ProviderCharmHyperQuotaData,
  formatCodexCreditBalance,
  formatQuotaBalance,
  parseQuotaBalances,
  ProviderKimiCodeQuotaData,
  ProviderMinimaxQuotaData,
  ProviderZhipuQuotaData,
  ProviderAPIKeyQuota,
  ZhipuWindowRow,
  ProviderZenmuxQuotaData,
  ClineQuotaWindow,
  isClineActivePassQuotaData,
  isClineUnavailablePassQuotaData,
  ProviderCommandCodeQuotaData,
  CommandCodeQuotaWindow,
  ProviderOllamaQuotaData,
  resetChannelQuotaNow,
  checkProviderQuotas,
} from '@/features/system/data/quotas';
import { useGeneralSettings, useQuotaRoutingSettings, type QuotaRoutingMode } from '@/features/system/data/system';
import { capitalizeZenmuxTier, getZenmuxMonthlyQuotaUSD, getZenmuxUsagePercentage } from '@/features/system/data/zenmux-quota-display';

const syntheticWeeklyRegenTickPct = 0.02;

const BADGE_COLOR_CLASSES: Record<string, string> = {
  green: 'bg-green-500/10 text-green-500 border-green-500/20 hover:bg-green-500/20',
  red: 'bg-red-500/10 text-red-500 border-red-500/20 hover:bg-red-500/20',
  amber: 'bg-amber-500/10 text-amber-500 border-amber-500/20 hover:bg-amber-500/20',
  blue: 'bg-blue-500/10 text-blue-500 border-blue-500/20 hover:bg-blue-500/20',
};

const STATUS_LABELS = {
  available: 'quota.status.available',
  warning: 'quota.status.warning',
  exhausted: 'quota.status.exhausted',
  unknown: 'quota.status.unknown',
} as const;

// Codex reset credits expire (typically 30 days after they are granted). Show
// the redeem action shortly before the earliest credit lapses even while the
// channel still has quota left, otherwise the credit is wasted.
const RESET_CREDIT_EXPIRING_SOON_MS = 72 * 60 * 60 * 1000;

function isResetCreditExpiringSoon(expiresAt?: string, now = Date.now()): boolean {
  if (!expiresAt) return false;
  const expiresAtMs = new Date(expiresAt).getTime();
  if (Number.isNaN(expiresAtMs)) return false;
  // A credit that already lapsed is stale cached quota data, not a redemption
  // reminder: only a credit that is still valid can be "expiring soon".
  return expiresAtMs > now && expiresAtMs - now <= RESET_CREDIT_EXPIRING_SOON_MS;
}

// Effective routing mode for a channel: its own mode wins unless it defers
// via INHERIT to the global default. Null when the global default is
// unavailable (e.g. the viewer lacks read_settings scope) — the mode badge is
// then omitted instead of guessing.
function resolveEffectiveRoutingMode(
  channelMode: ChannelQuotaRoutingMode,
  globalDefaultMode?: QuotaRoutingMode | null
): QuotaRoutingMode | null {
  if (channelMode && channelMode !== 'INHERIT') return channelMode;
  return globalDefaultMode ?? null;
}

// Most restrictive mode wins for grouped labels: a shared account advertises
// the strictest effective mode across every channel sharing it
// (BACKPRESSURE > REMOVE_ON_EXHAUSTED > IGNORE_QUOTA).
function mostRestrictiveRoutingMode(modes: Array<QuotaRoutingMode | null>): QuotaRoutingMode | null {
  const restrictiveness: Record<QuotaRoutingMode, number> = { BACKPRESSURE: 3, REMOVE_ON_EXHAUSTED: 2, IGNORE_QUOTA: 1 };
  let best: QuotaRoutingMode | null = null;
  for (const mode of modes) {
    if (mode && (!best || restrictiveness[mode] > restrictiveness[best])) best = mode;
  }
  return best;
}

// Resolve each displayed row once. Filtering the complete channel list for
// every grouped row made quota rendering quadratic as the channel count grew.
function buildEffectiveModeByChannel(
  channels: readonly ProviderQuotaChannel[],
  displayChannels: readonly ProviderQuotaChannel[],
  defaultMode?: QuotaRoutingMode | null
): Map<string, QuotaRoutingMode | null> {
  const modesByAccount = new Map<string, Array<QuotaRoutingMode | null>>();
  for (const channel of channels) {
    if (!channel.accountKey) continue;
    const modes = modesByAccount.get(channel.accountKey);
    const mode = resolveEffectiveRoutingMode(channel.quotaRoutingMode, defaultMode);
    if (modes) modes.push(mode);
    else modesByAccount.set(channel.accountKey, [mode]);
  }

  const modesByChannel = new Map<string, QuotaRoutingMode | null>();
  for (const channel of displayChannels) {
    const mode = channel.sharedAccountNames
      ? mostRestrictiveRoutingMode(channel.accountKey ? (modesByAccount.get(channel.accountKey) ?? []) : [])
      : resolveEffectiveRoutingMode(channel.quotaRoutingMode, defaultMode);
    modesByChannel.set(channel.id, mode);
  }
  return modesByChannel;
}

type BatteryLevel = 'full' | 'medium' | 'low' | 'empty' | 'warning';

function getBatteryIcon(level: BatteryLevel) {
  switch (level) {
    case 'full':
      return BatteryFull;
    case 'medium':
      return BatteryMedium;
    case 'low':
      return BatteryLow;
    case 'warning':
      return BatteryWarning;
    default:
      return Battery;
  }
}

// getBatteryLevel maps a 0-100 used percentage onto the battery icon. It only
// accepts a known percentage; a pool with no current observation is handled by
// the caller, which must render the trigger's warning state instead of a level
// that implies stored charge.
export function getBatteryLevel(percentage: number, status: string): BatteryLevel {
  if (status === 'exhausted') return 'warning';
  const remaining = 100 - percentage;
  if (remaining < 5) return 'empty';
  if (remaining < 20) return 'low';
  if (remaining < 80) return 'medium';
  return 'full';
}

function isOpenaiType(t: string): t is 'openai' | 'openai_responses' {
  return t === 'openai' || t === 'openai_responses';
}

function isCommandCodeType(t: string): t is 'commandcode' | 'commandcode_anthropic' {
  return t === 'commandcode' || t === 'commandcode_anthropic';
}

function isOllamaType(t: string): t is 'ollama' | 'ollama_anthropic' {
  return t === 'ollama' || t === 'ollama_anthropic';
}
const COMMAND_CODE_PLAN_LABELS: Record<string, string> = {
  'individual-go': 'Go',
  'individual-goat': 'GOAT',
  'individual-pro': 'Pro',
  'individual-max': 'Max 10x',
  'individual-ultra': 'Max 20x',
};

function getCommandCodePlanLabel(planId?: string, planLabel?: string): string {
  const normalizedPlanId = planId?.trim().toLowerCase();
  return (normalizedPlanId && COMMAND_CODE_PLAN_LABELS[normalizedPlanId]) || planLabel?.trim() || planId?.trim() || '';
}

function isMinimaxType(t: string): t is 'minimax' | 'minimax_anthropic' {
  return t === 'minimax' || t === 'minimax_anthropic';
}

function isZenmuxType(t: string): t is 'zenmux' | 'zenmux_responses' | 'zenmux_anthropic' | 'zenmux_gemini' | 'zenmux_video' {
  return t === 'zenmux' || t === 'zenmux_responses' || t === 'zenmux_anthropic' || t === 'zenmux_gemini' || t === 'zenmux_video';
}

function getDurationPercent(startAt?: string | null, endAt?: string | null): number | undefined {
  if (!startAt || !endAt) return undefined;
  const start = new Date(startAt).getTime();
  const end = new Date(endAt).getTime();
  if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start) return undefined;
  return Math.max(0, Math.min(100, ((Date.now() - start) / (end - start)) * 100));
}

// Fraction of a limit's reset window that has elapsed, derived from the
// PeriodStart/NextResetAt pair the backend stamps on windowed limits.
function getLimitDurationPercent(limit: ProviderQuotaLimit): number | undefined {
  return getDurationPercent(limit.periodStart, limit.nextResetAt);
}

function getClineUsagePercent(window?: ClineQuotaWindow): number {
  return window?.usage_percent ?? (window?.usage_ratio ?? 0) * 100;
}

// getChannelPercentage maps provider quota data onto the 0-100 used percentage
// shown by the quota badge.
function getChannelPercentage(channel: ProviderQuotaChannel): number | undefined {
  // Mistral keys report monthly money, not rate windows: spend adds up per
  // currency, and the channel battery follows the least-used currency pool
  // that still has a usable key (mirroring other multi-key channels).
  if (isMistralChannelType(channel.type)) {
    if (channel.quotaStatus.status === 'exhausted') return 100;
    const bars = sumMistralCurrencyBars(channel.quotaStatus.apiKeyQuotas);
    const activeBars = bars.filter((bar) => bar.hasUsableKey);
    if (activeBars.length > 0) return Math.min(...activeBars.map((bar) => bar.percent));
    const hasServiceableKey = channel.quotaStatus.apiKeyQuotas.some(
      (account) => !account.disabled && !account.errorCode && (account.status === 'available' || account.status === 'warning')
    );
    return hasServiceableKey ? 0 : undefined;
  }

  if (isVercelChannelType(channel.type)) {
    if (channel.quotaStatus.status === 'exhausted') return 100;
    const isChannelUnknown = channel.quotaStatus.status === 'unknown';
    const serviceable = channel.quotaStatus.apiKeyQuotas.filter(
      (account) =>
        !account.disabled &&
        !account.errorCode &&
        account.status !== 'unknown' &&
        (!isChannelUnknown || account.status === 'available' || account.status === 'warning')
    );
    if (serviceable.length === 0) return undefined;
    const percents = serviceable
      .map((account) => vercelAccountBatteryPercent(account))
      .filter((value): value is number => value !== undefined);
    return percents.length > 0 ? Math.min(...percents) : undefined;
  }

  if (channel.quotaStatus.apiKeyQuotas.length > 0) {
    if (channel.quotaStatus.status === 'exhausted') return 100;

    const serviceable = channel.quotaStatus.apiKeyQuotas.filter(
      (account) => !account.disabled && !account.errorCode && account.status !== 'unknown'
    );
    // No key has a current observation. Reporting 0% would draw a full battery,
    // and the stored provider payload is the previous check's data, not this one.
    if (serviceable.length === 0) return undefined;

    const accountPercentages = serviceable.flatMap((account) => {
      const windows = account.limits.filter(
        (limit) => limit.type === 'token' && limit.window !== 'pay_as_you_go' && limit.window !== 'credits'
      );
      return windows.length > 0 ? [Math.max(...windows.map((limit) => limit.usageRatio * 100))] : [];
    });
    if (accountPercentages.length > 0) return Math.min(...accountPercentages);
  }

  let percentage = 0;
  if (channel.type === 'claudecode') {
    const qd = channel.quotaStatus.quotaData;
    const util5h = qd.windows?.['5h']?.utilization || 0;
    const util7d = qd.windows?.['7d']?.utilization || 0;
    percentage = Math.max(util5h, util7d) * 100;
  } else if (channel.type === 'codex') {
    const qd = channel.quotaStatus.quotaData;
    percentage = qd.rate_limit?.primary_window?.used_percent || 0;
  } else if (channel.type === 'xai_subscription') {
    const qd = channel.quotaStatus.quotaData;
    percentage = Math.max(qd.billing?.weekly?.usage_percent ?? 0, qd.billing?.monthly?.usage_percent ?? 0);
  } else if (channel.type === 'cline') {
    const qd = channel.quotaStatus.quotaData;
    percentage = isClineActivePassQuotaData(qd)
      ? Math.max(getClineUsagePercent(qd.windows.last5h), getClineUsagePercent(qd.windows.last7d), getClineUsagePercent(qd.windows.last30d))
      : 0;
  } else if (channel.type === 'github_copilot') {
    const qd = channel.quotaStatus.quotaData;
    let lowestRemaining = 100;
    const limitedQuotas = qd.limited_user_quotas;
    const totalQuotas = qd.total_quotas;

    if (limitedQuotas) {
      Object.entries(limitedQuotas).forEach(([key, remaining]) => {
        if (typeof remaining === 'number') {
          const total = totalQuotas?.[key] ?? remaining;
          if (total > 0) {
            lowestRemaining = Math.min(lowestRemaining, (remaining / total) * 100);
          }
        }
      });
    }

    if (qd.quota_snapshots) {
      Object.values(qd.quota_snapshots).forEach((snapshot) => {
        if (snapshot && !snapshot.unlimited && typeof snapshot.percent_remaining === 'number') {
          lowestRemaining = Math.min(lowestRemaining, snapshot.percent_remaining);
        }
      });
    }

    percentage = 100 - lowestRemaining;
  } else if (channel.type === 'nanogpt' || channel.type === 'nanogpt_responses') {
    const qd = channel.quotaStatus.quotaData;
    let maxPercent = 0;
    if (qd.windows?.weeklyInputTokens) maxPercent = Math.max(maxPercent, (qd.windows.weeklyInputTokens.percentUsed ?? 0) * 100);
    if (qd.windows?.dailyInputTokens) maxPercent = Math.max(maxPercent, (qd.windows.dailyInputTokens.percentUsed ?? 0) * 100);
    if (qd.windows?.dailyImages) maxPercent = Math.max(maxPercent, (qd.windows.dailyImages.percentUsed ?? 0) * 100);
    percentage = maxPercent;
  } else if (channel.type === 'opencode_go' || channel.type === 'opencode_go_anthropic') {
    percentage = Math.max(0, ...channel.quotaStatus.limits.map((limit) => limit.usageRatio * 100));
  } else if (isOllamaType(channel.type)) {
    const qd = channel.quotaStatus.quotaData as ProviderOllamaQuotaData | undefined;
    percentage = Math.max(
      qd?.windows?.monthly?.usage_percent ?? 0,
      qd?.windows?.['5h']?.usage_percent ?? 0,
      qd?.windows?.weekly?.usage_percent ?? 0
    );
    // Purchased credits keep the channel usable, so the battery stops at "low" instead of "empty".
    if ((qd?.credits?.purchased_usd ?? 0) > 0) {
      percentage = Math.min(percentage, 94);
    }
  } else if (isCommandCodeType(channel.type)) {
    const qd = channel.quotaStatus.quotaData as ProviderCommandCodeQuotaData | undefined;
    percentage = Math.max(
      qd?.windows?.five_hour?.usage_percent ?? 0,
      qd?.windows?.weekly?.usage_percent ?? 0,
      qd?.credits?.monthly_limit_usd != null && qd.credits.monthly_limit_usd > 0
        ? ((qd.credits.monthly_limit_usd - (qd.credits.monthly_remaining_usd ?? 0)) / qd.credits.monthly_limit_usd) * 100
        : 0
    );
  } else if (channel.type === 'moonshot_coding') {
    const qd = channel.quotaStatus.quotaData as ProviderKimiCodeQuotaData | undefined;
    percentage = Math.max(0, ...(qd?.rows ?? []).map((row) => (row.limit > 0 ? (row.used / row.limit) * 100 : 0)));
  } else if (channel.type === 'minimax' || channel.type === 'minimax_anthropic') {
    const qd = channel.quotaStatus.quotaData as ProviderMinimaxQuotaData | undefined;
    percentage = Math.max(0, ...(qd?.rows ?? []).map((row) => Math.max(row.intervalPercent, row.weeklyPercent)));
  } else if (channel.type === 'zhipu' || channel.type === 'zhipu_anthropic' || channel.type === 'zai' || channel.type === 'zai_anthropic') {
    const qd = channel.quotaStatus.quotaData as ProviderZhipuQuotaData | undefined;
    percentage = Math.max(0, ...(qd?.rows ?? []).map((row) => row.usedPercent));
  } else if (isOpenaiType(channel.type) && channel.providerType === 'synthetic') {
    const qd = channel.quotaStatus.quotaData as ProviderSyntheticQuotaData | undefined;
    const weeklyPct = qd?.planWeeklyLimit?.percentRemaining ?? qd?.weeklyTokenLimit?.percentRemaining ?? 100;
    percentage = 100 - weeklyPct;
  } else if (isOpenaiType(channel.type) && channel.providerType === 'neuralwatt') {
    const qd = channel.quotaStatus.quotaData as ProviderNeuralWattQuotaData | undefined;
    const kwhIncluded = qd?.subscription?.kwh_included ?? 0;
    const kwhUsed = qd?.subscription?.kwh_used ?? 0;
    if (kwhIncluded > 0) {
      percentage = (kwhUsed / kwhIncluded) * 100;
    }
  } else if (isOpenaiType(channel.type) && channel.providerType === 'apertis') {
    percentage = getApertisPercentage(channel.quotaStatus.quotaData as ProviderApertisQuotaData | undefined);
  } else if (isOpenaiType(channel.type) && channel.providerType === 'charm_hyper') {
    const qd = channel.quotaStatus.quotaData as ProviderCharmHyperQuotaData | undefined;
    const balance = qd?.balance;
    if (typeof balance === 'number') {
      percentage = Math.max(0, Math.min(100, (1.0 - balance / 100) * 100));
    }
  } else if (isZenmuxType(channel.type)) {
    percentage = getZenmuxUsagePercentage(channel.quotaStatus.limits);
  }
  return percentage;
}
function getApertisPercentage(qd: ProviderApertisQuotaData | undefined): number {
  if (!qd) return 0;
  if (qd.is_subscriber && qd.subscription?.cycle_quota_limit) {
    return (qd.subscription.cycle_quota_used / qd.subscription.cycle_quota_limit) * 100;
  }
  if (qd.payg && !qd.payg.token_is_unlimited && typeof qd.payg.token_total === 'number' && typeof qd.payg.token_used === 'number') {
    return (qd.payg.token_used / qd.payg.token_total) * 100;
  }
  return 0;
}

// UsageTimeBar shows usage on a single progress bar with a small triangle below
// it marking how far the reset window has elapsed (time progress). Hovering
// reveals the detailed figures via tooltip, keeping the row compact.
function UsageTimeBar({
  usagePercent,
  durationPercent,
  tooltip,
  ariaLabel,
  ariaValueText,
}: {
  usagePercent: number;
  durationPercent?: number;
  tooltip: ReactNode;
  // Providers that publish several meters per row give each one an explicit
  // name and value, so the focus stop is not an unnamed generic element.
  ariaLabel?: string;
  ariaValueText?: string;
}) {
  const clamped = Math.min(Math.max(usagePercent || 0, 0), 100);
  const markerLeft = durationPercent === undefined ? undefined : Math.min(Math.max(durationPercent, 0), 100);
  const u = clamped / 100;
  let severity = u;
  if (durationPercent !== undefined && durationPercent > 0) {
    const d = Math.max(durationPercent / 100, 0.01);
    severity = u * (u / d);
  }
  severity = Math.min(1, Math.max(0, severity));

  // Tailwind 500 colors approximation for a modern, theme-friendly gradient:
  // Green (142, 71%, 45%), Yellow (45, 93%, 47%), Red (0, 84%, 60%)
  let h: number;
  let s: number;
  let l: number;
  if (severity < 0.5) {
    const n = severity * 2; // 0 to 1
    h = 142 - n * (142 - 45);
    s = 71 + n * (93 - 71);
    l = 45 + n * (47 - 45);
  } else {
    const n = (severity - 0.5) * 2; // 0 to 1
    h = 45 - n * 45;
    s = 93 - n * (93 - 84);
    l = 47 + n * (60 - 47);
  }

  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <div
          className='relative cursor-default pb-1.5'
          tabIndex={0}
          role={ariaLabel ? 'progressbar' : undefined}
          aria-label={ariaLabel}
          aria-valuemin={ariaLabel ? 0 : undefined}
          aria-valuemax={ariaLabel ? 100 : undefined}
          aria-valuenow={ariaLabel ? Math.round(clamped) : undefined}
          aria-valuetext={ariaValueText}
        >
          <div className='bg-muted/60 h-1.5 w-full overflow-hidden rounded-full'>
            <div
              className='h-full transition-all duration-500'
              style={{ width: `${clamped}%`, backgroundColor: `hsl(${Math.round(h)}, ${Math.round(s)}%, ${Math.round(l)}%)` }}
            />
          </div>
          {markerLeft !== undefined && (
            <div className='absolute top-2 -translate-x-1/2' style={{ left: `${markerLeft}%` }} aria-hidden>
              {/* upward triangle pointing at the bar, marking elapsed time */}
              <div className='border-b-muted-foreground h-0 w-0 border-x-[3px] border-b-[4px] border-x-transparent' />
            </div>
          )}
        </div>
      </TooltipTrigger>
      <TooltipContent side='top'>{tooltip}</TooltipContent>
    </Tooltip>
  );
}

function formatTokenCount(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}K`;
  return `${n}`;
}

const WINDOW_LABEL_KEYS: Record<string, string> = {
  '5h': 'quota.window.5h',
  daily_free_energy: 'quota.label.daily_free_energy',
  '7d': 'quota.window.7d',
  '30d': 'quota.window.30d',
  daily: 'quota.window.daily',
  weekly: 'quota.window.weekly',
  monthly: 'quota.window.monthly',
  payg: 'quota.label.token_usage',
  credits: 'quota.label.credits_remaining',
  overage: 'quota.label.overage_window',
  cycle: 'quota.label.subscription',
  kwh: 'quota.label.kwh_remaining',
};

// quotaWindowLabel resolves a stored window identifier through the shared map.
function quotaWindowLabel(t: (key: string) => string, window?: string) {
  return window && WINDOW_LABEL_KEYS[window] ? t(WINDOW_LABEL_KEYS[window]) : window;
}

// quotaPercentClass colors a usage percentage by severity, theme-aware so both
// the light and dark popover keep AA contrast at 11–12px.
function quotaPercentClass(percent: number) {
  if (percent >= 100) return 'text-red-600 dark:text-red-400';
  if (percent >= 80) return 'text-amber-700 dark:text-amber-500';
  return 'text-muted-foreground';
}

// quotaAccountState separates ownership (disabled, quota-parked) from the
// provider's latest observation, because a parked key whose check failed must
// say so instead of presenting the old observation as the current fact.
function quotaAccountState(t: (key: string) => string, account: ProviderAPIKeyQuota): { label: string; className: string } {
  const observation = account.errorCode
    ? { label: t('quota.label.account_error'), className: 'text-red-600 dark:text-red-400' }
    : account.status === 'unknown'
      ? { label: t('quota.label.unavailable'), className: 'text-muted-foreground' }
      : {
          label: t(STATUS_LABELS[account.status]),
          className:
            account.status === 'exhausted'
              ? 'text-red-600 dark:text-red-400'
              : account.status === 'warning'
                ? 'text-amber-700 dark:text-amber-500'
                : 'text-muted-foreground',
        };

  if (!account.disabled) return observation;

  const ownership = {
    label: t(account.quotaDisabled ? 'quota.label.quota_disabled' : 'quota.label.account_disabled'),
    className: 'text-amber-700 dark:text-amber-500',
  };
  // A quota-parked key that the provider now reports exhausted says one thing,
  // not the same thing twice.
  if (account.quotaDisabled && !account.errorCode && account.status === 'exhausted') return ownership;

  // Composed line: an error keeps its urgency, otherwise the disabled fact is
  // what the operator must not miss.
  return {
    label: `${observation.label} · ${ownership.label}`,
    className: account.errorCode ? 'text-red-600 dark:text-red-400' : 'text-amber-700 dark:text-amber-500',
  };
}

// quotaWindowCreditAmounts reads the provider's raw credit figures for one
// window of one key. The shared details replaced the provider-specific tooltip,
// so these amounts have to travel with the shared rows instead of being lost.
function quotaWindowCreditAmounts(
  account: ProviderAPIKeyQuota,
  limit: ProviderQuotaLimit
): { remaining: number; total: number } | undefined {
  const rawWindow = limit.window === '5h' ? 'five_hour' : limit.window === 'weekly' ? 'weekly_limit' : undefined;
  if (!rawWindow) return undefined;

  const rows = (account.quotaData as ProviderZhipuQuotaData | undefined)?.rows;
  const row = rows?.find((entry) => entry.window === rawWindow);
  if (!row || row.remaining == null || row.usage == null) return undefined;

  return { remaining: row.remaining, total: row.usage };
}

// APIKeyBalanceRows is the money-only rendering shared by balance accounts and
// by detail rows whose key has no token windows.
function APIKeyBalanceRows({ balances, compact }: { balances: ProviderQuotaBalance[]; compact?: boolean }) {
  const { t } = useTranslation();

  return (
    <div className='space-y-0.5'>
      {balances.map((balance, index) => {
        const currency = balance.currency?.trim().toUpperCase();
        const total = formatQuotaBalance(balance.total);
        const granted = formatQuotaBalance(balance.granted);
        const toppedUp = formatQuotaBalance(balance.topped_up);
        const extras = compact
          ? []
          : [
              granted !== undefined ? `${t('quota.label.granted_balance')} ${granted}` : '',
              toppedUp !== undefined ? `${t('quota.label.topped_up_balance')} ${toppedUp}` : '',
            ].filter(Boolean);

        return (
          <div key={`${currency}-${index}`} className='flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5 text-[11px]'>
            <span className='text-foreground font-medium whitespace-nowrap tabular-nums'>
              {total !== undefined ? (currency ? `${currency} ${total}` : total) : t('quota.label.unavailable')}
            </span>
            {extras.length > 0 && (
              <span className='text-muted-foreground flex flex-wrap gap-x-2 tabular-nums'>
                {extras.map((extra) => (
                  <span key={extra} className='whitespace-nowrap'>
                    {extra}
                  </span>
                ))}
              </span>
            )}
          </div>
        );
      })}
    </div>
  );
}

// APIKeyQuotaDetails is the expanded per-key breakdown: every visible key with
// all of its window bars at once, so keys can be compared row by row.
function APIKeyQuotaDetails({
  accounts,
  formatTimeToReset,
}: {
  accounts: ProviderAPIKeyQuota[];
  formatTimeToReset: (resetAt?: string) => string;
}) {
  const { t } = useTranslation();
  const [showDisabledAccounts, setShowDisabledAccounts] = useState(false);
  const hiddenCount = accounts.filter((account) => account.disabled && !account.quotaDisabled).length;
  const visibleAccounts = accounts.filter((account) => showDisabledAccounts || !(account.disabled && !account.quotaDisabled));

  return (
    <div className='space-y-2.5'>
      {visibleAccounts.map((account, accountIndex) => {
        const state = quotaAccountState(t, account);
        const limits = account.limits.filter((limit) => limit.type === 'token');
        const label = `${t('quota.label.key_index', { index: account.index })}${account.suffix ? ` · ****${account.suffix}` : ''}`;

        return (
          <div
            key={account.ref ?? `account-${accountIndex}`}
            className={accountIndex > 0 ? 'border-border/60 space-y-1.5 border-t border-dashed pt-2.5' : 'space-y-1.5'}
          >
            <div className='flex items-baseline justify-between gap-3'>
              <span className='text-foreground truncate text-xs font-medium' title={label}>
                {label}
              </span>
              <span className={`shrink-0 text-[11px] ${state.className}`}>{state.label}</span>
            </div>

            {limits.length > 0 ? (
              <div className='grid grid-cols-1 gap-x-6 gap-y-2 @lg:grid-cols-3'>
                {limits.map((limit, index) => {
                  const usedPercent = limit.usageRatio * 100;
                  const known = limit.status !== 'unknown';
                  const creditAmounts = known ? quotaWindowCreditAmounts(account, limit) : undefined;

                  return (
                    <div key={`${limit.window}-${index}`} className='min-w-0 space-y-1'>
                      <div className='flex items-baseline justify-between gap-2 text-xs'>
                        <span className='text-muted-foreground truncate font-medium'>{quotaWindowLabel(t, limit.window)}</span>
                        {known && (
                          <span className={`shrink-0 font-normal tabular-nums ${quotaPercentClass(usedPercent)}`}>
                            {Math.round(usedPercent)}%
                          </span>
                        )}
                      </div>
                      {known ? (
                        <>
                          <UsageTimeBar
                            usagePercent={usedPercent}
                            durationPercent={getLimitDurationPercent(limit)}
                            ariaLabel={t('quota.label.key_usage', { window: quotaWindowLabel(t, limit.window), key: label })}
                            ariaValueText={`${Math.round(usedPercent)}%`}
                            tooltip={
                              <div className='space-y-0.5'>
                                <div className='font-medium'>{quotaWindowLabel(t, limit.window)}</div>
                                <div>{t('quota.label.percent_used', { percent: Math.round(usedPercent) })}</div>
                                {limit.nextResetAt && <div>{formatTimeToReset(limit.nextResetAt)}</div>}
                              </div>
                            }
                          />
                          {creditAmounts && (
                            <div className='text-muted-foreground text-[11px] tabular-nums'>
                              {t('quota.label.credits_amount', {
                                remaining: creditAmounts.remaining.toLocaleString(),
                                total: creditAmounts.total.toLocaleString(),
                              })}
                            </div>
                          )}
                          {limit.nextResetAt && (
                            <div className='text-muted-foreground text-[11px] tabular-nums'>{formatTimeToReset(limit.nextResetAt)}</div>
                          )}
                        </>
                      ) : (
                        <div className='text-muted-foreground text-[11px]'>{t('quota.label.unavailable')}</div>
                      )}
                    </div>
                  );
                })}
              </div>
            ) : account.balances.length > 0 ? (
              <APIKeyBalanceRows balances={account.balances} compact />
            ) : null}
          </div>
        );
      })}

      {hiddenCount > 0 && (
        <button
          type='button'
          className='text-primary hover:text-primary/80 focus-visible:ring-ring/50 -my-1 rounded py-1 text-[11px] font-medium hover:underline focus-visible:ring-2 focus-visible:outline-none'
          onClick={() => setShowDisabledAccounts((shown) => !shown)}
        >
          {showDisabledAccounts
            ? t('quota.label.hide_disabled_accounts', { count: hiddenCount })
            : t('quota.label.show_disabled_accounts', { count: hiddenCount })}
        </button>
      )}
    </div>
  );
}

// APIKeyQuotaList renders one channel whose API keys are independent quota
// accounts. Collapsed, it answers the routing question: one meter per window for
// the channel's window usage (the serviceable keys' average), plus how many
// keys are usable and how many are spent. The per-key breakdown is one click
// away, because it is several windows' worth of detail most checks do not need.
function APIKeyQuotaList({
  accounts,
  formatTimeToReset,
}: {
  accounts: ProviderAPIKeyQuota[];
  formatTimeToReset: (resetAt?: string) => string;
}) {
  const { t } = useTranslation();
  const [showKeys, setShowKeys] = useState(false);
  const [showDisabledAccounts, setShowDisabledAccounts] = useState(false);
  const detailId = `${useId()}-per-key-detail`;

  const usableCount = accounts.filter(
    (account) => !account.disabled && !account.errorCode && (account.status === 'available' || account.status === 'warning')
  ).length;
  const exhaustedCount = accounts.filter((account) => account.status === 'exhausted').length;
  const hiddenBalanceCount = accounts.filter((account) => account.disabled && !account.quotaDisabled).length;
  const visibleBalanceAccounts = accounts.filter((account) => showDisabledAccounts || !(account.disabled && !account.quotaDisabled));
  const hasKeyWindows = accounts.some((account) => account.limits.some((limit) => limit.type === 'token'));

  // Channel usage per window: rate windows are not pooled, so the meter averages
  // what the serviceable keys have used — the least-used key alone would let one
  // fresh, zero-usage account hide everyone else's spend. Unreadable and
  // unconfigured keys contribute nothing rather than a fabricated zero.
  const capacity = (() => {
    const order: string[] = [];
    const byWindow = new Map<string, { account: ProviderAPIKeyQuota; limit: ProviderQuotaLimit }[]>();

    for (const account of accounts) {
      // A key with an exhausted window cannot serve, even when another of its
      // windows still has room; only a serviceable key sets channel capacity.
      if (account.disabled || account.errorCode || account.status === 'exhausted') continue;
      for (const limit of account.limits) {
        if (limit.type !== 'token' || limit.status === 'unknown' || !limit.window) continue;
        if (!byWindow.has(limit.window)) {
          byWindow.set(limit.window, []);
          order.push(limit.window);
        }
        byWindow.get(limit.window)!.push({ account, limit });
      }
    }

    return order.map((window) => {
      const candidates = byWindow.get(window)!;
      const leastUsed = candidates.reduce((chosen, candidate) =>
        candidate.limit.usageRatio < chosen.limit.usageRatio ? candidate : chosen
      );
      // The meter reports the window's average usage across the serviceable keys:
      // the least-used key would let one fresh, zero-usage account hide everyone
      // else's spend. The least-used key still supplies the reset marker, since
      // its window lasts longest.
      const usageRatio = candidates.reduce((sum, candidate) => sum + candidate.limit.usageRatio, 0) / candidates.length;

      return { window, limit: leastUsed.limit, usageRatio, keysWithWindow: candidates.length };
    });
  })();

  const balanceDisabledToggle = hiddenBalanceCount > 0 && (
    <button
      type='button'
      className='text-primary hover:text-primary/80 focus-visible:ring-ring/50 -my-1 rounded py-1 text-[11px] font-medium hover:underline focus-visible:ring-2 focus-visible:outline-none'
      onClick={() => setShowDisabledAccounts((shown) => !shown)}
    >
      {showDisabledAccounts
        ? t('quota.label.hide_disabled_accounts', { count: hiddenBalanceCount })
        : t('quota.label.show_disabled_accounts', { count: hiddenBalanceCount })}
    </button>
  );

  return (
    <div className='@container mt-3 space-y-2'>
      <div className='flex flex-wrap items-baseline justify-between gap-x-2 text-[11px]'>
        <span className='text-muted-foreground tabular-nums'>
          {t('quota.label.accounts_summary', { usable: usableCount, total: accounts.length })}
        </span>
        {exhaustedCount > 0 && (
          <span className='text-red-600 tabular-nums dark:text-red-400'>{t('quota.label.exhausted_count', { count: exhaustedCount })}</span>
        )}
      </div>

      {capacity.length > 0 && (
        <div className='space-y-1.5'>
          {capacity.map(({ window, limit, usageRatio, keysWithWindow }) => {
            const percent = usageRatio * 100;
            const detail =
              keysWithWindow < accounts.length
                ? t('quota.label.channel_capacity', { window: quotaWindowLabel(t, window), count: keysWithWindow })
                : undefined;

            return (
              <div key={`capacity-${window}`} className='space-y-1'>
                <div className='flex items-baseline justify-between gap-2 text-xs'>
                  <span className='text-muted-foreground truncate font-medium'>{quotaWindowLabel(t, window)}</span>
                  <span className={`shrink-0 font-normal tabular-nums ${quotaPercentClass(percent)}`}>{Math.round(percent)}%</span>
                </div>
                <UsageTimeBar
                  usagePercent={percent}
                  durationPercent={getLimitDurationPercent(limit)}
                  ariaLabel={t('quota.label.channel_capacity', { window: quotaWindowLabel(t, window), count: keysWithWindow })}
                  ariaValueText={`${Math.round(percent)}%`}
                  tooltip={
                    <div className='space-y-0.5'>
                      <div className='font-medium'>{quotaWindowLabel(t, window)}</div>
                      <div>{t('quota.label.percent_used', { percent: Math.round(percent) })}</div>
                      {detail && <div>{detail}</div>}
                      {limit.nextResetAt && <div>{formatTimeToReset(limit.nextResetAt)}</div>}
                    </div>
                  }
                />
                {limit.nextResetAt && (percent >= 80 || limit.status === 'exhausted') && (
                  <div className='text-muted-foreground text-[11px] tabular-nums'>{formatTimeToReset(limit.nextResetAt)}</div>
                )}
              </div>
            );
          })}
        </div>
      )}

      {!hasKeyWindows ? (
        <div className='space-y-2'>
          {visibleBalanceAccounts.map((account, accountIndex) => (
            <div key={account.ref ?? `account-${accountIndex}`} className='space-y-0.5'>
              <div className='flex items-baseline justify-between gap-3'>
                <span className='text-foreground truncate text-xs font-medium'>
                  {`${t('quota.label.key_index', { index: account.index })}${account.suffix ? ` · ****${account.suffix}` : ''}`}
                </span>
                {(() => {
                  const state = quotaAccountState(t, account);
                  return <span className={`shrink-0 text-[11px] ${state.className}`}>{state.label}</span>;
                })()}
              </div>
              <APIKeyBalanceRows balances={account.balances} />
            </div>
          ))}
          {balanceDisabledToggle}
        </div>
      ) : (
        <>
          <button
            type='button'
            aria-expanded={showKeys}
            aria-controls={detailId}
            onClick={() => setShowKeys((shown) => !shown)}
            className='text-primary hover:text-primary/80 focus-visible:ring-ring/50 -my-1 rounded py-1 text-[11px] font-medium hover:underline focus-visible:ring-2 focus-visible:outline-none'
          >
            {showKeys ? t('quota.label.hide_key_details') : t('quota.label.show_key_details', { count: accounts.length })}
          </button>
          {/* The panel stays mounted so aria-controls always resolves; its rows
              mount only while open. */}
          <div id={detailId} hidden={!showKeys} className='space-y-2.5'>
            {showKeys && <APIKeyQuotaDetails accounts={accounts} formatTimeToReset={formatTimeToReset} />}
          </div>
        </>
      )}
    </div>
  );
}

// MistralKeyDetails renders the expanded per-key rows of a Mistral channel.
function MistralKeyDetails({
  channelType,
  accounts,
  formatTimeToReset,
}: {
  channelType?: string;
  accounts: ProviderAPIKeyQuota[];
  formatTimeToReset: (resetAt?: string) => string;
}) {
  const { t, i18n } = useTranslation();
  const [showDisabledAccounts, setShowDisabledAccounts] = useState(false);

  const formatMoney = (val: number, currency: string) =>
    t('currencies.format', {
      val,
      currency,
      locale: i18n.language.startsWith('zh') ? 'zh-CN' : 'en-US',
      minimumFractionDigits: 2,
      maximumFractionDigits: 2,
    });

  const hiddenCount = accounts.filter((account) => account.disabled && !account.quotaDisabled).length;
  const visibleAccounts = accounts.filter((account) => showDisabledAccounts || !(account.disabled && !account.quotaDisabled));
  const monthlyLabel = t('quota.window.monthly');

  return (
    <div className='space-y-2.5'>
      {visibleAccounts.map((account, accountIndex) => {
        const state = quotaAccountState(t, account);
        const keyLabel = `${t('quota.label.key_index', { index: account.index })}${account.suffix ? ` · ****${account.suffix}` : ''}`;
        const caption = mistralKeyCaption(account.quotaData as Parameters<typeof mistralKeyCaption>[0]);
        const captionParts = [
          caption.kind ? t(`quota.label.mistral.kind.${caption.kind}`) : '',
          // An unrecognised plan name from Mistral is shown as reported.
          caption.plan ? t(`quota.label.mistral.plan.${caption.plan}`, { defaultValue: caption.plan }) : '',
          caption.payg ? t('quota.label.mistral.payg') : '',
        ].filter(Boolean);
        const currency = typeof account.quotaData?.currency === 'string' ? account.quotaData.currency : '';
        const pool = mistralAccountBudgetPool(account.quotaData as { budget_pool?: unknown } | undefined, channelType);
        const poolLabel = pool ? t(`quota.label.mistral.pool_monthly.${pool}`) : monthlyLabel;
        // Codestral keys carry no spend allowance, so they show the caption only.
        const limit =
          caption.kind === 'codestral' || !currency
            ? undefined
            : account.limits.find((l) => (!l.type || l.type === 'token') && l.periodQuota != null && l.periodQuota > 0);
        const noBudget =
          !limit &&
          caption.kind !== 'codestral' &&
          !account.errorCode &&
          account.status === 'exhausted' &&
          Boolean(currency) &&
          pool != null;
        const used = limit?.periodCost ?? 0;
        const percent = limit ? mistralBarPercent(used, limit.periodQuota as number) : 0;
        const money = limit ? `${formatMoney(used, currency)} / ${formatMoney(limit.periodQuota as number, currency)}` : '';

        return (
          <div
            key={account.ref ?? `account-${accountIndex}`}
            className={accountIndex > 0 ? 'border-border/60 space-y-1.5 border-t border-dashed pt-2.5' : 'space-y-1.5'}
          >
            <div className='flex items-baseline justify-between gap-3'>
              <span className='text-foreground truncate text-xs font-medium' title={keyLabel}>
                {keyLabel}
              </span>
              <span className={`shrink-0 text-[11px] ${state.className}`}>{state.label}</span>
            </div>
            {captionParts.length > 0 && <div className='text-muted-foreground text-[11px]'>{captionParts.join(' · ')}</div>}
            {noBudget && <div className='text-muted-foreground text-[11px]'>{t(`quota.label.mistral.no_budget.${pool}`)}</div>}
            {limit && (
              <div className='min-w-0 space-y-1'>
                <div className='flex items-baseline justify-between gap-2 text-xs'>
                  <span className='text-muted-foreground truncate font-medium'>{`${poolLabel} · ${currency}`}</span>
                  <span className={`shrink-0 font-normal tabular-nums ${quotaPercentClass(percent)}`}>{Math.round(percent)}%</span>
                </div>
                <UsageTimeBar
                  usagePercent={Math.min(100, percent)}
                  durationPercent={getLimitDurationPercent(limit)}
                  ariaLabel={t('quota.label.key_usage', { window: poolLabel, key: keyLabel })}
                  ariaValueText={`${Math.round(percent)}% · ${money}`}
                  tooltip={
                    <div className='space-y-0.5'>
                      <div className='font-medium'>{`${poolLabel} · ${currency}`}</div>
                      <div>{money}</div>
                      <div>{t('quota.label.percent_used', { percent: Math.round(percent) })}</div>
                      {limit.nextResetAt && <div>{formatTimeToReset(limit.nextResetAt)}</div>}
                    </div>
                  }
                />
                <div className='text-muted-foreground flex flex-wrap items-baseline justify-between gap-x-2 text-[11px] tabular-nums'>
                  <span>{money}</span>
                  {limit.nextResetAt && <span>{formatTimeToReset(limit.nextResetAt)}</span>}
                </div>
              </div>
            )}
          </div>
        );
      })}

      {hiddenCount > 0 && (
        <button
          type='button'
          className='text-primary hover:text-primary/80 focus-visible:ring-ring/50 -my-1 rounded py-1 text-[11px] font-medium hover:underline focus-visible:ring-2 focus-visible:outline-none'
          onClick={() => setShowDisabledAccounts((shown) => !shown)}
        >
          {showDisabledAccounts
            ? t('quota.label.hide_disabled_accounts', { count: hiddenCount })
            : t('quota.label.show_disabled_accounts', { count: hiddenCount })}
        </button>
      )}
    </div>
  );
}

// MistralQuotaList renders a Mistral channel. Each key reports its own monthly
// spend allowance in money, so collapsed it adds the keys up per ISO currency
// (one bar each, never mixing currencies); the expanded rows name each key's
// product, subscription plan and PAYG state.
function MistralQuotaList({
  channelType,
  accounts,
  formatTimeToReset,
}: {
  channelType?: string;
  accounts: ProviderAPIKeyQuota[];
  formatTimeToReset: (resetAt?: string) => string;
}) {
  const { t, i18n } = useTranslation();
  const [showKeys, setShowKeys] = useState(false);
  const detailId = `${useId()}-mistral-key-detail`;

  const formatMoney = (val: number, currency: string) =>
    t('currencies.format', {
      val,
      currency,
      locale: i18n.language.startsWith('zh') ? 'zh-CN' : 'en-US',
      minimumFractionDigits: 2,
      maximumFractionDigits: 2,
    });

  const usableCount = accounts.filter(
    (account) => !account.disabled && !account.errorCode && (account.status === 'available' || account.status === 'warning')
  ).length;
  const exhaustedCount = accounts.filter((account) => account.status === 'exhausted').length;
  const bars = sumMistralCurrencyBars(accounts);
  const monthlyLabel = t('quota.window.monthly');
  const channelPool =
    mistralChannelBudgetPool(channelType) ??
    accounts
      .map((account) => mistralAccountBudgetPool(account.quotaData as { budget_pool?: unknown } | undefined))
      .find((pool): pool is MistralBudgetPool => pool != null);
  const poolLabel = channelPool ? t(`quota.label.mistral.pool_monthly.${channelPool}`) : monthlyLabel;
  const hasOnlyNoBudgetKeys =
    bars.length === 0 &&
    channelPool != null &&
    accounts.some(
      (account) =>
        !(account.disabled && !account.quotaDisabled) &&
        !account.errorCode &&
        account.status === 'exhausted' &&
        typeof account.quotaData?.currency === 'string' &&
        account.quotaData.currency !== ''
    );

  return (
    <div className='@container mt-3 space-y-2'>
      <div className='flex flex-wrap items-baseline justify-between gap-x-2 text-[11px]'>
        <span className='text-muted-foreground tabular-nums'>
          {t('quota.label.accounts_summary', { usable: usableCount, total: accounts.length })}
        </span>
        {exhaustedCount > 0 && (
          <span className='text-red-600 tabular-nums dark:text-red-400'>{t('quota.label.exhausted_count', { count: exhaustedCount })}</span>
        )}
      </div>

      {hasOnlyNoBudgetKeys && (
        <div className='text-muted-foreground text-[11px]'>{t(`quota.label.mistral.no_budget.${channelPool}`)}</div>
      )}

      {bars.length > 0 && (
        <div className='space-y-1.5'>
          {bars.map((bar) => {
            const label = `${poolLabel} · ${bar.currency}`;
            const money = `${formatMoney(bar.used, bar.currency)} / ${formatMoney(bar.cap, bar.currency)}`;
            const percent = Math.round(bar.percent);

            return (
              <div key={`mistral-${bar.currency}`} className='space-y-1'>
                <div className='flex items-baseline justify-between gap-2 text-xs'>
                  <span className='text-muted-foreground truncate font-medium'>{label}</span>
                  <span className={`shrink-0 font-normal tabular-nums ${quotaPercentClass(bar.percent)}`}>{percent}%</span>
                </div>
                <UsageTimeBar
                  usagePercent={Math.min(100, bar.percent)}
                  durationPercent={getDurationPercent(bar.periodStart, bar.nextResetAt)}
                  ariaLabel={label}
                  ariaValueText={`${percent}% · ${money}`}
                  tooltip={
                    <div className='space-y-0.5'>
                      <div className='font-medium'>{label}</div>
                      <div>{money}</div>
                      <div>{t('quota.label.percent_used', { percent })}</div>
                      {bar.nextResetAt && <div>{formatTimeToReset(bar.nextResetAt)}</div>}
                    </div>
                  }
                />
                <div className='text-muted-foreground flex flex-wrap items-baseline justify-between gap-x-2 text-[11px] tabular-nums'>
                  <span>{money}</span>
                  {bar.nextResetAt && <span>{formatTimeToReset(bar.nextResetAt)}</span>}
                </div>
              </div>
            );
          })}
        </div>
      )}

      <button
        type='button'
        aria-expanded={showKeys}
        aria-controls={detailId}
        onClick={() => setShowKeys((shown) => !shown)}
        className='text-primary hover:text-primary/80 focus-visible:ring-ring/50 -my-1 rounded py-1 text-[11px] font-medium hover:underline focus-visible:ring-2 focus-visible:outline-none'
      >
        {showKeys ? t('quota.label.hide_key_details') : t('quota.label.show_key_details', { count: accounts.length })}
      </button>
      <div id={detailId} hidden={!showKeys} className='space-y-2.5'>
        {showKeys && <MistralKeyDetails channelType={channelType} accounts={accounts} formatTimeToReset={formatTimeToReset} />}
      </div>
    </div>
  );
}

// VercelKeyDetails renders the per-key Token Pass windows, key scope, and AI Gateway Credits rows.
function VercelKeyDetails({
  accounts,
  formatTimeToReset,
  showKeyHeader = true,
}: {
  accounts: ProviderAPIKeyQuota[];
  formatTimeToReset: (resetAt?: string) => string;
  showKeyHeader?: boolean;
}) {
  const { t, i18n } = useTranslation();
  const [showDisabledAccounts, setShowDisabledAccounts] = useState(false);

  const formatUSD = (val: number) => formatVercelUSD(t, i18n.language, val);

  const hiddenCount = showKeyHeader ? accounts.filter((account) => account.disabled && !account.quotaDisabled).length : 0;
  const visibleAccounts = showKeyHeader
    ? accounts.filter((account) => showDisabledAccounts || !(account.disabled && !account.quotaDisabled))
    : accounts;
  const preferredOrder = ['5h', 'monthly'];

  return (
    <div className='space-y-2.5'>
      {visibleAccounts.map((account, accountIndex) => {
        const state = quotaAccountState(t, account);
        const keyLabel = `${t('quota.label.key_index', { index: account.index })}${account.suffix ? ` · ****${account.suffix}` : ''}`;
        const caption = vercelKeyCaption(account.quotaData);
        const creditsUSD = vercelAccountCreditsUSD(account);

        const captionParts = [
          caption.keyScope ? t(`quota.label.vercel.scope.${caption.keyScope}`) : '',
          caption.hasTokenPass && !caption.creditsOnlyModels
            ? caption.tokenPassTier === 'token_pass_plus'
              ? t('quota.label.vercel.pool.token_pass_plus')
              : t('quota.label.vercel.pool.token_pass')
            : creditsUSD !== undefined
              ? t('quota.label.vercel.pool.credits')
              : '',
          caption.creditsFallback ? t('quota.label.vercel.credits_fallback') : '',
          caption.softBlocked ? t('quota.label.vercel.soft_blocked') : '',
          caption.unavailableReason
            ? t(`quota.label.vercel.reason.${caption.unavailableReason}`, { defaultValue: caption.unavailableReason })
            : '',
        ].filter(Boolean);

        const windows = account.limits
          .filter((limit) => (!limit.type || limit.type === 'token') && limit.window !== 'pay_as_you_go' && limit.window !== 'credits')
          .sort((a, b) => {
            const idxA = a.window ? preferredOrder.indexOf(a.window) : -1;
            const idxB = b.window ? preferredOrder.indexOf(b.window) : -1;
            return (idxA === -1 ? 99 : idxA) - (idxB === -1 ? 99 : idxB);
          });

        return (
          <div
            key={account.ref ?? `account-${accountIndex}`}
            className={accountIndex > 0 ? 'border-border/60 space-y-2 border-t border-dashed pt-2.5' : 'space-y-2'}
          >
            {showKeyHeader && (
              <div className='flex items-baseline justify-between gap-3'>
                <span className='text-foreground truncate text-xs font-medium' title={keyLabel}>
                  {keyLabel}
                </span>
                <span className={`shrink-0 text-[11px] ${state.className}`}>{state.label}</span>
              </div>
            )}
            {captionParts.length > 0 && <div className='text-muted-foreground text-[11px]'>{captionParts.join(' · ')}</div>}

            {windows.map((limit, idx) => {
              const labelKey = vercelWindowLabelKey(limit.window);
              const windowLabel = labelKey ? t(labelKey) : quotaWindowLabel(t, limit.window);
              const percent = vercelBarPercent(limit.periodCost, limit.periodQuota, limit.usageRatio);
              const hasMoney =
                limit.periodCost != null &&
                limit.periodQuota != null &&
                Number.isFinite(limit.periodCost) &&
                Number.isFinite(limit.periodQuota) &&
                limit.periodQuota > 0;
              const money = hasMoney ? `${formatUSD(limit.periodCost as number)} / ${formatUSD(limit.periodQuota as number)}` : '';
              const isInactive5h = limit.window === '5h' && caption.windowInactive && !limit.nextResetAt;
              const resetText = limit.nextResetAt
                ? formatTimeToReset(limit.nextResetAt)
                : isInactive5h
                  ? t('quota.label.vercel.window_not_started')
                  : '';

              return (
                <div key={`${limit.window ?? 'win'}-${idx}`} className='min-w-0 space-y-1'>
                  <div className='flex items-baseline justify-between gap-2 text-xs'>
                    <span className='text-muted-foreground truncate font-medium'>{windowLabel}</span>
                    <span className={`shrink-0 font-normal tabular-nums ${quotaPercentClass(percent)}`}>{Math.round(percent)}%</span>
                  </div>
                  <UsageTimeBar
                    usagePercent={Math.min(100, percent)}
                    durationPercent={getLimitDurationPercent(limit)}
                    ariaLabel={t('quota.label.key_usage', { window: windowLabel, key: keyLabel })}
                    ariaValueText={money ? `${Math.round(percent)}% · ${money}` : `${Math.round(percent)}%`}
                    tooltip={
                      <div className='space-y-0.5'>
                        <div className='font-medium'>{windowLabel}</div>
                        {money && <div>{money}</div>}
                        <div>{t('quota.label.percent_used', { percent: Math.round(percent) })}</div>
                        {resetText && <div>{resetText}</div>}
                      </div>
                    }
                  />
                  {(money || resetText) && (
                    <div className='text-muted-foreground flex flex-wrap items-baseline justify-between gap-x-2 text-[11px] tabular-nums'>
                      <span>{money}</span>
                      {resetText && <span>{resetText}</span>}
                    </div>
                  )}
                </div>
              );
            })}

            {creditsUSD !== undefined && (
              <div className='flex items-center justify-between text-xs'>
                <span className='text-muted-foreground font-medium'>{t('quota.label.vercel.credits_balance')}</span>
                <span className='text-foreground font-medium tabular-nums'>{formatUSD(creditsUSD)}</span>
              </div>
            )}
          </div>
        );
      })}

      {hiddenCount > 0 && (
        <button
          type='button'
          className='text-primary hover:text-primary/80 focus-visible:ring-ring/50 -my-1 rounded py-1 text-[11px] font-medium hover:underline focus-visible:ring-2 focus-visible:outline-none'
          onClick={() => setShowDisabledAccounts((shown) => !shown)}
        >
          {showDisabledAccounts
            ? t('quota.label.hide_disabled_accounts', { count: hiddenCount })
            : t('quota.label.show_disabled_accounts', { count: hiddenCount })}
        </button>
      )}
    </div>
  );
}

// VercelQuotaList renders single-key or multi-key Vercel AI Gateway channels.
// Multi-key channels deduplicate same-team keys via budget_group to display USD Token Pass
// totals, reset times, and AI Gateway Credits, degrading gracefully when budget_group is absent.
function VercelQuotaList({
  accounts,
  formatTimeToReset,
}: {
  accounts: ProviderAPIKeyQuota[];
  formatTimeToReset: (resetAt?: string) => string;
}) {
  const { t, i18n } = useTranslation();
  const [showKeys, setShowKeys] = useState(false);
  const detailId = `${useId()}-vercel-key-detail`;

  const formatUSD = (val: number) => formatVercelUSD(t, i18n.language, val);

  if (accounts.length === 1) {
    return (
      <div className='@container mt-3 space-y-2'>
        <VercelKeyDetails accounts={accounts} formatTimeToReset={formatTimeToReset} showKeyHeader={false} />
      </div>
    );
  }

  const usableCount = accounts.filter(
    (account) => !account.disabled && !account.errorCode && (account.status === 'available' || account.status === 'warning')
  ).length;
  const exhaustedCount = accounts.filter((account) => account.status === 'exhausted').length;
  const summary = summarizeVercelChannel(accounts);
  const inlinePureCreditsFallback = summary.windows.length === 0 && summary.hasMultipleCreditKeysWithoutGroup;

  return (
    <div className='@container mt-3 space-y-2'>
      <div className='flex flex-wrap items-baseline justify-between gap-x-2 text-[11px]'>
        <span className='text-muted-foreground tabular-nums'>
          {t('quota.label.accounts_summary', { usable: usableCount, total: accounts.length })}
        </span>
        {exhaustedCount > 0 && (
          <span className='text-red-600 tabular-nums dark:text-red-400'>{t('quota.label.exhausted_count', { count: exhaustedCount })}</span>
        )}
      </div>

      {summary.windows.length > 0 && (
        <div className='space-y-1.5'>
          {summary.windows.map((bar) => {
            const labelKey = vercelWindowLabelKey(bar.window);
            const label = labelKey ? t(labelKey) : quotaWindowLabel(t, bar.window);
            const percent = Math.round(bar.percent);
            const mixedMoney = bar.mixedTiers
              ? `${formatUSD(bar.mixedTiers.pass.usedUSD)}/${formatUSD(bar.mixedTiers.pass.capUSD)} + ${formatUSD(bar.mixedTiers.plus.usedUSD)}/${formatUSD(bar.mixedTiers.plus.capUSD)}`
              : '';
            const money =
              mixedMoney ||
              (bar.usedUSD != null && bar.capUSD != null ? `${formatUSD(bar.usedUSD)} / ${formatUSD(bar.capUSD)}` : '');
            const resetText = bar.nextResetAt
              ? formatTimeToReset(bar.nextResetAt)
              : bar.allInactive
                ? t('quota.label.vercel.window_not_started')
                : '';
            const hasMoneySummary = Boolean(bar.mixedTiers || (bar.usedUSD != null && bar.capUSD != null));
            const summaryLabelKey = hasMoneySummary ? 'quota.label.vercel.window_summary' : 'quota.label.channel_capacity';
            const detail =
              bar.keyCount < accounts.length
                ? t(summaryLabelKey, { window: label, count: bar.keyCount })
                : undefined;
            const percentLine = bar.mixedTiers
              ? `${t('quota.label.percent_used', { percent })} · ${t('quota.label.vercel.capacity_weighted')}`
              : t('quota.label.percent_used', { percent });

            return (
              <div key={`vercel-capacity-${bar.window}`} className='space-y-1'>
                <div className='flex items-baseline justify-between gap-2 text-xs'>
                  <span className='text-muted-foreground truncate font-medium'>{label}</span>
                  <span className={`shrink-0 font-normal tabular-nums ${quotaPercentClass(bar.percent)}`}>{percent}%</span>
                </div>
                <UsageTimeBar
                  usagePercent={Math.min(100, bar.percent)}
                  durationPercent={getDurationPercent(bar.periodStart, bar.nextResetAt)}
                  ariaLabel={t(summaryLabelKey, { window: label, count: bar.keyCount })}
                  ariaValueText={money ? `${percent}% · ${money}` : `${percent}%`}
                  tooltip={
                    <div className='space-y-0.5'>
                      <div className='font-medium'>{label}</div>
                      {bar.mixedTiers ? (
                        <>
                          <div>{`${t('quota.label.vercel.pool.token_pass')} · ${formatUSD(bar.mixedTiers.pass.usedUSD)} / ${formatUSD(bar.mixedTiers.pass.capUSD)}`}</div>
                          <div>{`${t('quota.label.vercel.pool.token_pass_plus')} · ${formatUSD(bar.mixedTiers.plus.usedUSD)} / ${formatUSD(bar.mixedTiers.plus.capUSD)}`}</div>
                        </>
                      ) : (
                        money && <div>{money}</div>
                      )}
                      <div>{percentLine}</div>
                      {detail && <div>{detail}</div>}
                      {resetText && <div>{resetText}</div>}
                    </div>
                  }
                />
                {(money || resetText) && (
                  <div className='text-muted-foreground flex flex-wrap items-baseline justify-between gap-x-2 text-[11px] tabular-nums'>
                    <span>{money}</span>
                    {resetText && <span>{resetText}</span>}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}

      {summary.creditsUSD !== undefined && (
        <div className='flex items-center justify-between text-xs'>
          <span className='text-muted-foreground font-medium'>{t('quota.label.vercel.credits_balance')}</span>
          <span className='text-foreground font-medium tabular-nums'>{formatUSD(summary.creditsUSD)}</span>
        </div>
      )}

      {inlinePureCreditsFallback ? (
        <VercelKeyDetails accounts={accounts} formatTimeToReset={formatTimeToReset} />
      ) : (
        <>
          <button
            type='button'
            aria-expanded={showKeys}
            aria-controls={detailId}
            onClick={() => setShowKeys((shown) => !shown)}
            className='text-primary hover:text-primary/80 focus-visible:ring-ring/50 -my-1 rounded py-1 text-[11px] font-medium hover:underline focus-visible:ring-2 focus-visible:outline-none'
          >
            {showKeys ? t('quota.label.hide_key_details') : t('quota.label.show_key_details', { count: accounts.length })}
          </button>
          <div id={detailId} hidden={!showKeys} className='space-y-2.5'>
            {showKeys && <VercelKeyDetails accounts={accounts} formatTimeToReset={formatTimeToReset} />}
          </div>
        </>
      )}
    </div>
  );
}

// periodStart only exists because the backend priced the window from usage
// logs: only limits with a pinned period start take part in the cost
// aggregation, and that pricing runs for no provider that reports the window's
// money itself (Synthetic regenerates its weekly pool in ticks, and its limits
// carry a regen time, not a window start). Its presence is therefore the
// documented marker of a log-derived figure; a limit without one shows
// provider-reported money.
function periodMoneyIsProviderReported(limit: Pick<ProviderQuotaLimit, 'periodStart'>): boolean {
  return limit.periodStart == null;
}

// PeriodQuotaEstimate prices each limit window: the backend sums what the
// channel cost during the window from AxonHub usage logs and divides by the
// usage ratio the provider reported, which yields what the whole window is
// worth — or the provider reports the window's money itself (Synthetic's
// weekly credits), in which case those figures are shown directly. Windows
// without a money figure are simply absent. The tooltip explains whichever
// source produced the displayed rows, so a channel that mixes both never
// suggests one explains the other's rows.
function PeriodQuotaEstimate({ limits, currency }: { limits: ProviderQuotaLimit[]; currency?: string }) {
  const { t, i18n } = useTranslation();
  const { data: generalSettings } = useGeneralSettings();

  const priced = limits.filter((limit) => limit.periodQuota != null);
  if (priced.length === 0) return null;

  // The tooltip must describe the rows it hangs over: when some rows are
  // provider-reported and others log-derived, the shared dual-source wording
  // is chosen so neither reading is dropped.
  const sources = priced.map((limit) => (periodMoneyIsProviderReported(limit) ? 'provider' : 'log'));
  const hintKey =
    sources.includes('provider') && sources.includes('log')
      ? 'quota.label.period_quota_hint_mixed'
      : sources[0] === 'provider'
        ? 'quota.label.period_quota_hint_provider'
        : 'quota.label.period_quota_hint';

  const formatCurrency = (val: number) =>
    t('currencies.format', {
      val,
      currency: currency || generalSettings?.currencyCode || 'USD',
      locale: i18n.language.startsWith('zh') ? 'zh-CN' : 'en-US',
      minimumFractionDigits: 2,
      maximumFractionDigits: 2,
    });

  return (
    <div className='border-border/60 mt-3 space-y-2 border-t border-dashed pt-3'>
      <Tooltip>
        <TooltipTrigger asChild>
          <span className='text-muted-foreground cursor-default text-xs font-medium'>{t('quota.label.period_quota')}</span>
        </TooltipTrigger>
        <TooltipContent side='top' className='max-w-[260px]'>
          {t(hintKey)}
        </TooltipContent>
      </Tooltip>

      {priced.map((limit, index) => {
        const labelKey = limit.window ? WINDOW_LABEL_KEYS[limit.window] : undefined;
        const label = labelKey
          ? t(labelKey)
          : limit.window === 'primary' || limit.window === 'secondary'
            ? t('quota.label.token_usage')
            : limit.window || t('quota.label.token_usage');

        // A mark next to the window name identifies provider-reported rows
        // while a sibling row of the same channel is log-derived, so the two
        // readings stay separately attributable.
        const sourceMark =
          sources.includes('provider') && sources.includes('log') && periodMoneyIsProviderReported(limit)
            ? ` · ${t('quota.label.period_quota_provider_source')}`
            : '';

        return (
          <div key={`${limit.window ?? limit.type}-${index}`} className='flex items-center justify-between text-xs'>
            <span className='text-muted-foreground'>
              {label}
              {sourceMark}
            </span>
            <span className='text-foreground font-medium'>
              {t('quota.label.period_quota_value', {
                // The backend only estimates a quota once it has a cost, so
                // both figures are always available here.
                used: formatCurrency(limit.periodCost ?? 0),
                total: formatCurrency(limit.periodQuota as number),
              })}
            </span>
          </div>
        );
      })}
    </div>
  );
}

function CodexCreditBalance({ credits }: { credits?: ProviderCodexCredits | null }) {
  const { t } = useTranslation();
  if (!credits) return null;

  const balance = formatCodexCreditBalance(credits.balance);
  let value;
  if (credits.unlimited === true) {
    value = t('quota.label.unlimited');
  } else if (balance !== undefined) {
    value = t('quota.codex.creditBalanceValue', { balance });
  } else {
    value = credits.has_credits === true ? t('quota.codex.balanceUnknown') : t('quota.status.unknown');
  }

  return (
    <div className='border-border/60 flex items-baseline justify-between gap-2 border-t border-dashed pt-3 text-xs'>
      <span className='text-muted-foreground shrink-0 font-medium'>{t('quota.codex.creditBalance')}</span>
      <span className='text-foreground text-right font-medium wrap-anywhere tabular-nums'>{value}</span>
    </div>
  );
}

// Cached quota data can outlive the reset credit it describes: a credit that
// lapsed after the last quota poll is no longer redeemable. Excluding those
// keeps the "expires at" row from advertising a date in the past.
function isResetCreditUnexpired(reset: { expiresAt?: string }, now = Date.now()): boolean {
  if (!reset.expiresAt) return false;
  const expiresAtMs = new Date(reset.expiresAt).getTime();
  return !Number.isNaN(expiresAtMs) && expiresAtMs > now;
}

// QuotaRow renders one channel's quota details in the provider quota popover.
function QuotaRow({
  channel,
  effectiveMode,
  fullWidth,
}: {
  channel: ProviderQuotaChannel;
  effectiveMode: QuotaRoutingMode | null;
  // The wide popover lays channels out two-up; a channel that publishes one
  // meter per API key needs the whole width to keep its windows in one row.
  fullWidth?: boolean;
}) {
  const { t, i18n } = useTranslation();
  const queryClient = useQueryClient();
  const [isResetting, setIsResetting] = useState(false);
  const quota = channel.quotaStatus;

  const status = quota.status;
  const clinePassUnavailable = channel.type === 'cline' && isClineUnavailablePassQuotaData(channel.quotaStatus.quotaData);
  const statusLabel = clinePassUnavailable ? t('quota.status.cline_pass_unavailable') : t(STATUS_LABELS[status]);

  // Mode-aware effect badge, shown only under quota pressure: IGNORE_QUOTA
  // channels are exempt from gating (blue), BACKPRESSURE channels are being
  // throttled (amber), REMOVE_ON_EXHAUSTED channels are removed once exhausted
  // (red). Without a resolvable mode the badge is omitted.
  let modeBadge: { key: string; color: string } | null = null;
  const routingIndicator = getChannelQuotaRoutingIndicator(channel, undefined, effectiveMode, quota.limits, status);
  if (routingIndicator === 'exhausted') modeBadge = { key: 'quota.status.remove_on_exhausted', color: 'red' };
  else if (routingIndicator === 'backpressure') modeBadge = { key: 'quota.status.backpressure', color: 'amber' };

  // A pool with no current observation renders the trigger's unknown
  // treatment: the warning icon without a battery level that implies charge.
  const percentage = getChannelPercentage(channel);
  const batteryUnknown = percentage === undefined;
  const batteryLevel = batteryUnknown ? 'warning' : getBatteryLevel(percentage, status);
  const BatteryIcon = getBatteryIcon(batteryLevel);

  const handleResetCodexQuota = async () => {
    if (channel.type !== 'codex') return;

    setIsResetting(true);
    try {
      await resetChannelQuotaNow(channel.id);
      toast.success(t('quota.codex.resetSuccess'));
      // Trigger a backend quota refresh, then refetch the cached statuses.
      await checkProviderQuotas();
      await queryClient.invalidateQueries({ queryKey: ['provider-quotas'] });
    } catch (err) {
      toast.error(t('quota.codex.resetError'), {
        description: err instanceof Error ? err.message : String(err),
      });
    } finally {
      setIsResetting(false);
    }
  };

  const calcDurationPercent = (limit?: number, resetAfter?: number) => {
    if (limit == null || resetAfter == null || !Number.isFinite(limit) || !Number.isFinite(resetAfter) || limit <= 0) return undefined;
    const elapsed = limit - resetAfter;
    return Math.max(0, Math.min(100, (elapsed / limit) * 100));
  };

  const getClaudeDurationPercent = (windowKey: string, resetTs?: number) => {
    if (!resetTs) return undefined;
    let limit = 0;
    if (windowKey === '5h') limit = 5 * 3600;
    else if (windowKey === '7d') limit = 7 * 24 * 3600;
    else return undefined;

    const now = Date.now() / 1000;
    const resetAfter = resetTs - now;
    return calcDurationPercent(limit, resetAfter);
  };

  const getClineDurationPercent = (key: 'last5h' | 'last7d' | 'last30d', window: ClineQuotaWindow): number | undefined => {
    const limits: Record<'last5h' | 'last7d' | 'last30d', number> = {
      last5h: 5 * 3600,
      last7d: 7 * 24 * 3600,
      last30d: 30 * 24 * 3600,
    };
    if (!window.next_reset_at) return undefined;
    const resetAfter = (new Date(window.next_reset_at).getTime() - Date.now()) / 1000;
    return calcDurationPercent(limits[key], resetAfter);
  };

  const formatClineCost = (units?: number, scale?: number) => {
    if (units == null || !scale) return '';
    return t('currencies.format', {
      val: units / scale,
      currency: 'USD',
      locale: i18n.language === 'zh' ? 'zh-CN' : 'en-US',
      minimumFractionDigits: 6,
    });
  };

  const formatTimeToReset = (resetAtOrSeconds?: string | number | null, usedPercent?: number, regenerates?: boolean | number) => {
    if (!resetAtOrSeconds) return '';

    let resetTimeMs: number;
    if (typeof resetAtOrSeconds === 'number') {
      resetTimeMs = Date.now() + resetAtOrSeconds * 1000;
    } else {
      resetTimeMs = new Date(resetAtOrSeconds).getTime();
    }

    if (usedPercent === 0) return t('quota.label.no_usage_yet');

    const now = Date.now();
    const diffMs = resetTimeMs - now;
    const isRegen = regenerates != null && regenerates !== false;
    const regenPct = typeof regenerates === 'number' ? Math.round(regenerates * 100) : null;
    if (diffMs < 0) return isRegen ? t('quota.label.regenerating_now') : t('quota.label.reset_now');

    const diffMins = Math.floor(diffMs / 60000);
    const diffHours = Math.floor(diffMins / 60);
    const diffDays = Math.floor(diffHours / 24);

    const d = t('quota.label.d');
    const h = t('quota.label.h');
    const m = t('quota.label.m');

    let timeStr: string;
    if (diffDays > 0) timeStr = `${diffDays}${d} ${diffHours % 24}${h}`;
    else if (diffHours > 0) timeStr = `${diffHours}${h} ${diffMins % 60}${m}`;
    else timeStr = `${diffMins}${m}`;

    if (isRegen && regenPct != null) {
      return t('quota.label.regenerates_pct_in_time', { percent: regenPct, time: timeStr });
    }
    return isRegen ? t('quota.label.regenerates_in_time', { time: timeStr }) : t('quota.label.resets_in_time', { time: timeStr });
  };

  const formatDate = (timestamp?: number) => {
    if (!timestamp) return '';
    const date = new Date(timestamp * 1000);
    const now = new Date();

    if (date.toDateString() === now.toDateString()) {
      return `${t('quota.label.today')}, ${date.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false })}`;
    }

    if (date.getFullYear() === now.getFullYear()) {
      return format(date, 'MM-dd HH:mm');
    }

    return format(date, 'yyyy-MM-dd HH:mm');
  };

  const formatQuotaResetTime = (value?: string) => {
    if (!value) return '';
    const date = new Date(value);
    return Number.isNaN(date.getTime()) ? value : format(date, 'yyyy-MM-dd HH:mm');
  };

  // Compact remaining time for an expiring reset credit, e.g. "2d 3h". The
  // quota unit labels keep the hint localized without a second formatter key.
  const formatResetCreditRemaining = (expiresAt?: string) => {
    if (!expiresAt) return '';
    const diffMs = new Date(expiresAt).getTime() - Date.now();
    if (Number.isNaN(diffMs)) return '';
    // Callers only pass credits that are still valid, but one less than a
    // minute from expiry must not read as "0m".
    const totalMinutes = Math.max(1, Math.floor(diffMs / 60000));
    const days = Math.floor(totalMinutes / (24 * 60));
    const hours = Math.floor((totalMinutes % (24 * 60)) / 60);
    const minutes = totalMinutes % 60;
    if (days > 0) return `${days}${t('quota.label.d')} ${hours}${t('quota.label.h')}`;
    if (hours > 0) return `${hours}${t('quota.label.h')} ${minutes}${t('quota.label.m')}`;
    return `${minutes}${t('quota.label.m')}`;
  };
  return (
    <div className={`min-w-0 space-y-3 border-b py-3 first:pt-1 last:border-0 last:pb-1 ${fullWidth ? 'col-span-full' : ''}`}>
      <div className='flex items-center justify-between'>
        <div className='flex min-w-0 flex-1 items-center gap-2'>
          <BatteryIcon
            className={`h-4 w-4 shrink-0 ${status === 'exhausted' || batteryUnknown ? 'text-red-500' : status === 'warning' ? 'text-yellow-500' : 'text-muted-foreground'}`}
          />
          <span className='text-foreground truncate font-medium' title={channel.name}>
            {channel.name}
          </span>
        </div>
        <div className='ml-2 flex shrink-0 items-center gap-1.5'>
          <Badge
            variant={status === 'exhausted' ? 'destructive' : 'outline'}
            className={status === 'available' ? BADGE_COLOR_CLASSES.green : status === 'warning' ? BADGE_COLOR_CLASSES.amber : ''}
          >
            {statusLabel}
          </Badge>
          {modeBadge && (
            <Badge variant='outline' className={BADGE_COLOR_CLASSES[modeBadge.color]}>
              {t(modeBadge.key)}
            </Badge>
          )}
        </div>
      </div>

      {channel.type === 'claudecode' && (
        <div className='mt-4 space-y-4'>
          {(() => {
            const qd = channel.quotaStatus.quotaData;
            if (!qd) return null;
            return (
              <>
                {qd.windows?.['5h'] && (
                  <div className='space-y-2.5'>
                    <div className='space-y-1'>
                      <div className='flex items-center justify-between text-xs'>
                        <span className='text-muted-foreground font-medium'>{t('quota.window.5h')}</span>
                        <span className='text-foreground font-medium'>
                          {t('quota.label.percent_used', { percent: Math.round((qd.windows['5h'].utilization || 0) * 100) })}
                        </span>
                      </div>
                      <UsageTimeBar
                        usagePercent={(qd.windows['5h'].utilization || 0) * 100}
                        durationPercent={getClaudeDurationPercent('5h', qd.windows['5h'].reset)}
                        tooltip={
                          <div className='space-y-0.5'>
                            <div className='font-medium'>{t('quota.window.5h')}</div>
                            <div>{t('quota.label.percent_used', { percent: Math.round((qd.windows['5h'].utilization || 0) * 100) })}</div>
                            {getClaudeDurationPercent('5h', qd.windows['5h'].reset) !== undefined && (
                              <div>
                                {t('quota.label.time_elapsed')}: {Math.round(getClaudeDurationPercent('5h', qd.windows['5h'].reset) || 0)}%
                              </div>
                            )}
                            {quota.nextResetAt && (
                              <div>
                                {formatTimeToReset(quota.nextResetAt)} ({formatDate(new Date(quota.nextResetAt).getTime() / 1000)})
                              </div>
                            )}
                          </div>
                        }
                      />
                    </div>
                  </div>
                )}
                {qd.windows?.['7d'] && (
                  <div className='border-border/60 space-y-2.5 border-t border-dashed pt-3'>
                    <div className='space-y-1'>
                      <div className='flex items-center justify-between text-xs'>
                        <span className='text-muted-foreground font-medium'>{t('quota.window.7d')}</span>
                        <span className='text-foreground font-medium'>
                          {t('quota.label.percent_used', { percent: Math.round((qd.windows['7d'].utilization || 0) * 100) })}
                        </span>
                      </div>
                      <UsageTimeBar
                        usagePercent={(qd.windows['7d'].utilization || 0) * 100}
                        durationPercent={getClaudeDurationPercent('7d', qd.windows['7d'].reset)}
                        tooltip={
                          <div className='space-y-0.5'>
                            <div className='font-medium'>{t('quota.window.7d')}</div>
                            <div>{t('quota.label.percent_used', { percent: Math.round((qd.windows['7d'].utilization || 0) * 100) })}</div>
                            {getClaudeDurationPercent('7d', qd.windows['7d'].reset) !== undefined && (
                              <div>
                                {t('quota.label.time_elapsed')}: {Math.round(getClaudeDurationPercent('7d', qd.windows['7d'].reset) || 0)}%
                              </div>
                            )}
                            {qd.windows['7d'].reset && (
                              <div>
                                {formatTimeToReset(new Date(qd.windows['7d'].reset * 1000).toISOString())} (
                                {formatDate(qd.windows['7d'].reset)})
                              </div>
                            )}
                          </div>
                        }
                      />
                    </div>
                  </div>
                )}
                {qd.model_windows?.map((modelWindow) => {
                  const label = t('quota.claude.modelWeekly', { model: modelWindow.model });
                  const usedPercent = (modelWindow.utilization || 0) * 100;
                  const durationPercent = getClaudeDurationPercent('7d', modelWindow.reset);
                  return (
                    <div key={modelWindow.model} className='border-border/60 space-y-2.5 border-t border-dashed pt-3'>
                      <div className='space-y-1'>
                        <div className='flex items-center justify-between text-xs'>
                          <span className='text-muted-foreground font-medium'>{label}</span>
                          <span className='text-foreground font-medium'>
                            {t('quota.label.percent_used', { percent: Math.round(usedPercent) })}
                          </span>
                        </div>
                        <UsageTimeBar
                          usagePercent={usedPercent}
                          durationPercent={durationPercent}
                          tooltip={
                            <div className='space-y-0.5'>
                              <div className='font-medium'>{label}</div>
                              <div>{t('quota.label.percent_used', { percent: Math.round(usedPercent) })}</div>
                              {durationPercent !== undefined && (
                                <div>
                                  {t('quota.label.time_elapsed')}: {Math.round(durationPercent)}%
                                </div>
                              )}
                              {modelWindow.reset && (
                                <div>
                                  {formatTimeToReset(new Date(modelWindow.reset * 1000).toISOString())} ({formatDate(modelWindow.reset)})
                                </div>
                              )}
                            </div>
                          }
                        />
                      </div>
                    </div>
                  );
                })}
                {qd.windows?.['overage'] && (
                  <div className='border-border/60 space-y-2.5 border-t border-dashed pt-3'>
                    <div className='space-y-1'>
                      <div className='flex items-center justify-between text-xs'>
                        <span className='text-muted-foreground font-medium'>{t('quota.label.overage_window')}</span>
                        <span className='text-foreground font-medium'>
                          {t('quota.label.percent_used', { percent: Math.round((qd.windows['overage'].utilization || 0) * 100) })}
                        </span>
                      </div>
                      <UsageTimeBar
                        usagePercent={(qd.windows['overage'].utilization || 0) * 100}
                        tooltip={
                          <div className='space-y-0.5'>
                            <div className='font-medium'>{t('quota.label.overage_window')}</div>
                            <div>
                              {t('quota.label.percent_used', { percent: Math.round((qd.windows['overage'].utilization || 0) * 100) })}
                            </div>
                          </div>
                        }
                      />
                    </div>
                  </div>
                )}

                <ClaudeResetCredits channelID={channel.id} resets={qd._resets} />

                {(quota.nextResetAt || qd.representative_claim) && (
                  <div className='text-muted-foreground flex items-center justify-between pt-1 text-[11px]'>
                    <span>
                      {qd.representative_claim === 'five_hour'
                        ? t('quota.label.5h_limiting')
                        : qd.representative_claim === 'seven_day'
                          ? t('quota.label.7d_limiting')
                          : ''}
                    </span>
                  </div>
                )}
              </>
            );
          })()}
        </div>
      )}

      {channel.type === 'github_copilot' && (
        <div className='mt-3 space-y-3'>
          {(() => {
            const qd = channel.quotaStatus.quotaData;
            if (!qd) return null;
            const items: React.ReactNode[] = [];
            const limited = qd.limited_user_quotas;
            const total = qd.total_quotas;

            if (limited) {
              Object.entries(limited).forEach(([key, rem]) => {
                if (typeof rem === 'number') {
                  const tot = total?.[key] ?? rem;
                  const displayRem = rem / 10;
                  const displayTot = tot / 10;
                  const usedPct = tot > 0 ? (1 - rem / tot) * 100 : 0;
                  const labelKey =
                    key === 'completions' ? 'quota.label.inline_suggestions' : key === 'chat' ? 'quota.label.chat_messages' : '';
                  const label = labelKey ? t(labelKey) : key.replace(/_/g, ' ');

                  items.push(
                    <div key={key} className='border-border/60 space-y-2.5 border-t border-dashed pt-3 first:border-0 first:pt-0'>
                      <div className='space-y-1'>
                        <div className='flex items-center justify-between text-xs'>
                          <span className='text-muted-foreground font-medium'>
                            {label}{' '}
                            <span className='font-normal opacity-70'>
                              ({Math.round(displayRem)}/{Math.round(displayTot)})
                            </span>
                          </span>
                          <span className='text-foreground font-medium'>
                            {t('quota.label.percent_used', { percent: Math.round(usedPct) })}
                          </span>
                        </div>
                        <UsageTimeBar
                          usagePercent={usedPct}
                          tooltip={
                            <div className='space-y-0.5'>
                              <div className='font-medium'>{label}</div>
                              <div>
                                {Math.round(displayRem)}/{Math.round(displayTot)}
                              </div>
                              <div>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</div>
                              {quota.nextResetAt && (
                                <div>
                                  {formatTimeToReset(quota.nextResetAt)} ({formatDate(new Date(quota.nextResetAt).getTime() / 1000)})
                                </div>
                              )}
                            </div>
                          }
                        />
                      </div>
                    </div>
                  );
                }
              });
            }

            if (qd.quota_snapshots) {
              Object.entries(qd.quota_snapshots).forEach(([key, snapshot]) => {
                if (snapshot) {
                  const usedPct = snapshot.unlimited ? 0 : 100 - (snapshot.percent_remaining || 0);
                  const labelKey =
                    key === 'premium_interactions'
                      ? 'quota.label.premium_interactions'
                      : key === 'premium_models'
                        ? 'quota.label.premium_models'
                        : key === 'completions'
                          ? 'quota.label.inline_suggestions'
                          : key === 'chat'
                            ? 'quota.label.chat_messages'
                            : '';
                  const label = labelKey ? t(labelKey) : key.replace(/_/g, ' ');

                  const displayRem = snapshot.quota_remaining || snapshot.remaining || 0;
                  const displayTot = snapshot.entitlement || 0;

                  items.push(
                    <div key={key} className='border-border/60 space-y-2.5 border-t border-dashed pt-3 first:border-0 first:pt-0'>
                      <div className='space-y-1'>
                        <div className='flex items-center justify-between text-xs'>
                          <span className='text-muted-foreground font-medium'>
                            {label}{' '}
                            {!snapshot.unlimited && (
                              <span className='font-normal opacity-70'>
                                ({Math.round(displayRem)}/{Math.round(displayTot)})
                              </span>
                            )}
                          </span>
                          <span className='text-foreground font-medium'>
                            {snapshot.unlimited
                              ? t('quota.label.unlimited')
                              : t('quota.label.percent_used', { percent: Math.round(usedPct) })}
                          </span>
                        </div>
                        {!snapshot.unlimited && (
                          <UsageTimeBar
                            usagePercent={usedPct}
                            tooltip={
                              <div className='space-y-0.5'>
                                <div className='font-medium'>{label}</div>
                                <div>
                                  {Math.round(displayRem)}/{Math.round(displayTot)}
                                </div>
                                <div>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</div>
                                {quota.nextResetAt && (
                                  <div>
                                    {formatTimeToReset(quota.nextResetAt)} ({formatDate(new Date(quota.nextResetAt).getTime() / 1000)})
                                  </div>
                                )}
                              </div>
                            }
                          />
                        )}
                      </div>
                    </div>
                  );
                }
              });
            }

            return items;
          })()}
        </div>
      )}

      {channel.type === 'codex' && (
        <div className='mt-3 space-y-3'>
          {(() => {
            const qd = channel.quotaStatus.quotaData;
            if (!qd) return null;
            const availableResets = qd._resets?.resets ?? [];
            const availableResetCount = availableResets.length;
            const nextExpiringReset = availableResets
              .filter((reset) => isResetCreditUnexpired(reset))
              .sort((a, b) => new Date(a.expiresAt!).getTime() - new Date(b.expiresAt!).getTime())[0];
            const latestGrantedReset = availableResets
              .filter((reset) => reset.grantedAt && !Number.isNaN(new Date(reset.grantedAt).getTime()))
              .sort((a, b) => new Date(b.grantedAt!).getTime() - new Date(a.grantedAt!).getTime())[0];
            const resetTime = nextExpiringReset?.expiresAt ?? latestGrantedReset?.grantedAt;
            const expiringSoonReset =
              nextExpiringReset && isResetCreditExpiringSoon(nextExpiringReset.expiresAt) ? nextExpiringReset : undefined;
            const resetCreditExpiryHint = expiringSoonReset?.expiresAt
              ? t('quota.codex.resetCreditExpiringSoon', { time: formatResetCreditRemaining(expiringSoonReset.expiresAt) })
              : undefined;
            const hasResetInfo = qd._resets?.supported === true && !qd._resets.error;
            const canAttemptReset = qd._resets?.supported === true && (Boolean(qd._resets.error) || availableResetCount > 0);
            return (
              <>
                {quota.limits
                  .filter((limit) => limit.type === 'token')
                  .map((limit, index) => {
                    const labelKey = limit.window === '5h' || limit.window === '7d' ? WINDOW_LABEL_KEYS[limit.window] : undefined;
                    const label = labelKey ? t(labelKey) : t('quota.label.token_usage');
                    const usedPercent = limit.status === 'exhausted' ? 100 : limit.usageRatio * 100;
                    const durationPercent = getLimitDurationPercent(limit);

                    return (
                      <div
                        key={`${limit.window}-${index}`}
                        className={index > 0 ? 'border-border/60 space-y-1.5 border-t border-dashed pt-3' : 'space-y-1.5'}
                      >
                        <div className='space-y-1'>
                          <div className='flex items-center justify-between text-xs'>
                            <span className='text-muted-foreground font-medium'>{label}</span>
                            <span className='text-foreground font-medium'>
                              {t('quota.label.percent_used', { percent: Math.round(usedPercent) })}
                            </span>
                          </div>
                          <UsageTimeBar
                            usagePercent={usedPercent}
                            durationPercent={durationPercent}
                            tooltip={
                              <div className='space-y-0.5'>
                                <div className='font-medium'>{label}</div>
                                <div>{t('quota.label.percent_used', { percent: Math.round(usedPercent) })}</div>
                                {durationPercent !== undefined && (
                                  <div>
                                    {t('quota.label.time_elapsed')}: {Math.round(durationPercent)}%
                                  </div>
                                )}
                                {limit.nextResetAt && <div>{formatTimeToReset(limit.nextResetAt)}</div>}
                              </div>
                            }
                          />
                        </div>
                      </div>
                    );
                  })}

                <CodexCreditBalance credits={qd.credits} />

                <div className='border-border/60 space-y-2 border-t border-dashed pt-3'>
                  <div className='flex items-center justify-between text-xs'>
                    <span className='text-muted-foreground font-medium'>{t('quota.codex.availableResets')}</span>
                    <span className='text-foreground font-medium'>
                      {hasResetInfo ? t('quota.codex.availableResetsCount', { count: availableResetCount }) : t('quota.label.unavailable')}
                    </span>
                  </div>
                  {resetTime && (
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>
                        {nextExpiringReset ? t('quota.codex.expiresAt') : t('quota.codex.grantedAt')}
                      </span>
                      <span className='text-foreground font-medium'>{formatQuotaResetTime(resetTime)}</span>
                    </div>
                  )}
                  {(status === 'exhausted' || status === 'warning' || Boolean(expiringSoonReset)) && (
                    <div className='flex flex-col items-end gap-1 pt-1'>
                      {resetCreditExpiryHint && (
                        <p className='text-xs font-medium text-amber-600 dark:text-amber-400' role='status'>
                          {resetCreditExpiryHint}
                        </p>
                      )}
                      <Button
                        size='sm'
                        variant='outline'
                        className='h-7 text-xs'
                        disabled={isResetting || !canAttemptReset}
                        title={!canAttemptReset ? t('quota.codex.noResetCredits') : resetCreditExpiryHint}
                        onClick={handleResetCodexQuota}
                      >
                        {isResetting ? <Loader2 className='mr-1.5 h-3.5 w-3.5 animate-spin' /> : <Zap className='mr-1.5 h-3.5 w-3.5' />}
                        {t('quota.codex.resetNow')}
                      </Button>
                    </div>
                  )}
                </div>
              </>
            );
          })()}
        </div>
      )}

      {channel.type === 'xai_subscription' && (
        <div className='mt-4 space-y-4'>
          {(() => {
            const qd = channel.quotaStatus.quotaData;
            const weekly = qd.billing?.weekly;
            const monthly = qd.billing?.monthly;
            const weeklyDurationPercent = weekly?.reset_at
              ? calcDurationPercent(7 * 24 * 3600, (new Date(weekly.reset_at).getTime() - Date.now()) / 1000)
              : undefined;
            const monthlyDurationPercent = monthly?.reset_at
              ? calcDurationPercent(30 * 24 * 3600, (new Date(monthly.reset_at).getTime() - Date.now()) / 1000)
              : undefined;
            return (
              <>
                {qd.plan_type ? (
                  <div className='text-muted-foreground flex items-center justify-between text-xs'>
                    <span>{t('quota.label.plan')}</span>
                    <span className='text-foreground font-medium'>{qd.plan_type}</span>
                  </div>
                ) : null}
                {weekly ? (
                  <div className='space-y-1.5'>
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>{t('quota.window.weekly')}</span>
                      <span className='text-foreground font-medium'>
                        {t('quota.label.percent_used', { percent: Math.round(weekly.usage_percent ?? 0) })}
                      </span>
                    </div>
                    <UsageTimeBar
                      usagePercent={weekly.usage_percent ?? 0}
                      durationPercent={weeklyDurationPercent}
                      tooltip={
                        <div className='space-y-0.5'>
                          <div className='font-medium'>{t('quota.window.weekly')}</div>
                          <div>{t('quota.label.percent_used', { percent: Math.round(weekly.usage_percent ?? 0) })}</div>
                          {weeklyDurationPercent !== undefined && (
                            <div>
                              {t('quota.label.time_elapsed')}: {Math.round(weeklyDurationPercent)}%
                            </div>
                          )}
                          {weekly.reset_at && <div>{formatTimeToReset(weekly.reset_at)}</div>}
                        </div>
                      }
                    />
                  </div>
                ) : null}
                {monthly ? (
                  <div className='border-border/60 space-y-1.5 border-t border-dashed pt-3'>
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>
                        {t('quota.window.monthly')}{' '}
                        {monthly.limit_usd ? (
                          <span className='font-normal opacity-70'>
                            (
                            {t('currencies.format', {
                              val: monthly.used_usd ?? 0,
                              currency: 'USD',
                              locale: i18n.language === 'zh' ? 'zh-CN' : 'en-US',
                              minimumFractionDigits: 2,
                            })}
                            {' / '}
                            {t('currencies.format', {
                              val: monthly.limit_usd,
                              currency: 'USD',
                              locale: i18n.language === 'zh' ? 'zh-CN' : 'en-US',
                              minimumFractionDigits: 2,
                            })}
                            )
                          </span>
                        ) : null}
                      </span>
                      <span className='text-foreground font-medium'>
                        {t('quota.label.percent_used', { percent: Math.round(monthly.usage_percent ?? 0) })}
                      </span>
                    </div>
                    <UsageTimeBar
                      usagePercent={monthly.usage_percent ?? 0}
                      durationPercent={monthlyDurationPercent}
                      tooltip={
                        <div className='space-y-0.5'>
                          <div className='font-medium'>{t('quota.window.monthly')}</div>
                          <div>{t('quota.label.percent_used', { percent: Math.round(monthly.usage_percent ?? 0) })}</div>
                          {monthlyDurationPercent !== undefined && (
                            <div>
                              {t('quota.label.time_elapsed')}: {Math.round(monthlyDurationPercent)}%
                            </div>
                          )}
                          {monthly.reset_at && <div>{formatTimeToReset(monthly.reset_at)}</div>}
                        </div>
                      }
                    />
                  </div>
                ) : null}
              </>
            );
          })()}
        </div>
      )}

      {channel.type === 'cline' && (
        <div className='mt-3 space-y-3'>
          {(() => {
            const qd = channel.quotaStatus.quotaData;
            const items: React.ReactNode[] = [];

            if (isClineUnavailablePassQuotaData(qd)) {
              items.push(
                <div key='pass-unavailable' className='text-muted-foreground bg-muted/40 rounded p-2 text-[11px]'>
                  {t('quota.label.cline_pass_unavailable')}
                </div>
              );
            }

            if (isClineActivePassQuotaData(qd)) {
              const entries: Array<['last5h' | 'last7d' | 'last30d', string]> = [
                ['last5h', 'quota.window.5h'],
                ['last7d', 'quota.window.7d'],
                ['last30d', 'quota.window.30d'],
              ];

              entries.forEach(([key, labelKey], index) => {
                const window = qd.windows[key];
                const usedPct = getClineUsagePercent(window);
                const hasUsagePercent = window.usage_percent != null || window.usage_ratio != null;
                const durationPct = getClineDurationPercent(key, window);
                const used = formatClineCost(window.used_cost_units, qd.cost_scale);
                const limit = formatClineCost(window.limit_cost_units, qd.cost_scale);
                const resetText = window.next_reset_at ? formatTimeToReset(window.next_reset_at) : '';

                items.push(
                  <div key={key} className={index > 0 ? 'border-border/60 space-y-1.5 border-t border-dashed pt-3' : 'space-y-1.5'}>
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>
                        {t(labelKey)}{' '}
                        {used && limit ? (
                          <span className='font-normal opacity-70'>
                            ({used}/{limit})
                          </span>
                        ) : null}
                      </span>
                      <span className='text-foreground font-medium'>
                        {hasUsagePercent ? t('quota.label.percent_used', { percent: Math.round(usedPct) }) : t('quota.label.unavailable')}
                      </span>
                    </div>
                    {hasUsagePercent ? (
                      <UsageTimeBar
                        usagePercent={usedPct}
                        durationPercent={durationPct}
                        tooltip={
                          <div className='space-y-0.5'>
                            <div className='font-medium'>{t(labelKey)}</div>
                            <div>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</div>
                            {durationPct !== undefined && (
                              <div>
                                {t('quota.label.time_elapsed')}: {Math.round(durationPct)}%
                              </div>
                            )}
                            {resetText && <div>{resetText}</div>}
                          </div>
                        }
                      />
                    ) : (
                      <div className='text-muted-foreground text-[11px]'>{t('quota.label.unavailable')}</div>
                    )}
                  </div>
                );
              });
            }

            if (qd.balance?.raw_balance != null) {
              items.push(
                <div key='balance' className='border-border/60 flex items-center justify-between border-t border-dashed pt-3 text-xs'>
                  <span className='text-muted-foreground font-medium'>{t('quota.label.cline_balance')}</span>
                  <span className='text-foreground font-medium'>{qd.balance.raw_balance.toLocaleString()}</span>
                </div>
              );
            } else if (qd.model_scope === 'direct_only') {
              items.push(
                <div
                  key='balance-unavailable'
                  className='border-border/60 flex items-center justify-between border-t border-dashed pt-3 text-xs'
                >
                  <span className='text-muted-foreground font-medium'>{t('quota.label.cline_balance')}</span>
                  <span className='text-muted-foreground'>{t('quota.label.unavailable')}</span>
                </div>
              );
            }

            if (qd.model_scope === 'mixed') {
              items.push(
                <div key='mixed-note' className='text-muted-foreground bg-muted/40 rounded p-2 text-[11px]'>
                  {t('quota.label.cline_mixed_pool_note')}
                </div>
              );
            }

            if (qd.model_scope === 'direct_only') {
              items.push(
                <div key='direct-note' className='text-muted-foreground bg-muted/40 rounded p-2 text-[11px]'>
                  {t('quota.label.cline_direct_pool_note')}
                </div>
              );
            }

            if (items.length === 0) {
              items.push(
                <div key='unavailable' className='text-muted-foreground bg-muted/40 rounded p-2 text-[11px]'>
                  {t('quota.label.unavailable')}
                </div>
              );
            }

            return items;
          })()}
        </div>
      )}

      {(channel.type === 'nanogpt' || channel.type === 'nanogpt_responses') && (
        <div className='mt-3 space-y-3'>
          {(() => {
            const qd = channel.quotaStatus.quotaData as ProviderNanoGPTQuotaData | undefined;
            if (!qd) return null;
            const items: React.ReactNode[] = [];

            const windowEntries: [string, NanoGPTQuotaWindow | null | undefined, boolean][] = [
              ['weekly_input_tokens', qd.windows?.weeklyInputTokens, true],
              ['daily_images', qd.windows?.dailyImages, false],
              ['daily_input_tokens', qd.windows?.dailyInputTokens, true],
            ];

            windowEntries.forEach(([key, window, isTokens], idx) => {
              if (!window) return;
              const label = t(`quota.window.${key}`);
              const pct = (window.percentUsed ?? 0) * 100;
              const usedStr = isTokens ? formatTokenCount(window.used ?? 0) : `${window.used ?? 0}`;
              const total = (window.used ?? 0) + (window.remaining ?? 0);
              const totalStr = isTokens ? formatTokenCount(total) : `${total}`;
              const durationPct = window.resetAt
                ? calcDurationPercent(isTokens ? 7 * 24 * 3600 : 24 * 3600, (new Date(window.resetAt).getTime() - Date.now()) / 1000)
                : undefined;

              items.push(
                <div key={key} className={idx > 0 ? 'border-border/60 space-y-2.5 border-t border-dashed pt-3' : 'space-y-2.5'}>
                  <div className='space-y-1'>
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>
                        {label}{' '}
                        <span className='font-normal opacity-70'>
                          ({usedStr}/{totalStr})
                        </span>
                      </span>
                      <span className='text-foreground font-medium'>{Math.round(pct)}%</span>
                    </div>
                    <UsageTimeBar
                      usagePercent={pct}
                      durationPercent={durationPct}
                      tooltip={
                        <div className='space-y-0.5'>
                          <div className='font-medium'>{label}</div>
                          <div>
                            {usedStr}/{totalStr}
                          </div>
                          <div>{t('quota.label.percent_used', { percent: Math.round(pct) })}</div>
                          {durationPct !== undefined && (
                            <div>
                              {t('quota.label.time_elapsed')}: {Math.round(durationPct)}%
                            </div>
                          )}
                          {window.resetAt && <div>{formatTimeToReset(new Date(window.resetAt).toISOString())}</div>}
                        </div>
                      }
                    />
                  </div>
                </div>
              );
            });

            if (qd.state && qd.state !== 'active') {
              const stateKey = `quota.label.state_${qd.state}`;
              items.push(
                <div key='state' className='flex items-center gap-1.5 pt-1'>
                  <Badge
                    variant='outline'
                    className='h-4 border-yellow-500/30 px-1.5 py-0 text-[10px] font-semibold tracking-wider text-yellow-500 uppercase'
                  >
                    {t(stateKey)}
                  </Badge>
                </div>
              );
            }

            return items;
          })()}
        </div>
      )}

      {/* One key has nothing to compare: keep that channel's native window rows. */}
      {quota.apiKeyQuotas.length > 1 && !isMistralChannelType(channel.type) && !isVercelChannelType(channel.type) && (
        <APIKeyQuotaList accounts={quota.apiKeyQuotas} formatTimeToReset={formatTimeToReset} />
      )}

      {/* Mistral keys are summed per currency even when there is only one key. */}
      {isMistralChannelType(channel.type) && quota.apiKeyQuotas.length !== 0 && (
        <MistralQuotaList channelType={channel.type} accounts={quota.apiKeyQuotas} formatTimeToReset={formatTimeToReset} />
      )}

      {/* Vercel keys display Token Pass windows, key scope, and AI Gateway Credits per key. */}
      {isVercelChannelType(channel.type) && quota.apiKeyQuotas.length !== 0 && (
        <VercelQuotaList accounts={quota.apiKeyQuotas} formatTimeToReset={formatTimeToReset} />
      )}

      {quota.apiKeyQuotas.length < 2 && (channel.type === 'opencode_go' || channel.type === 'opencode_go_anthropic') && (
        <div className='mt-3 space-y-3'>
          {(() => {
            // OpenCode Go renders from the normalized limits: its checker maps
            // the rolling/weekly/monthly windows onto the shared 5h/weekly/
            // monthly labels, so the shared window bar rendering applies.
            const preferredWindows = ['5h', 'weekly', 'monthly'];
            const items: React.ReactNode[] = [];

            quota.limits
              .filter((limit) => limit.type === 'token' && limit.window && preferredWindows.includes(limit.window))
              .sort((a, b) => preferredWindows.indexOf(a.window!) - preferredWindows.indexOf(b.window!))
              .forEach((limit) => {
                const labelKey = limit.window ? WINDOW_LABEL_KEYS[limit.window] : undefined;
                if (!labelKey) return;
                const usedPercent = limit.status === 'exhausted' ? 100 : limit.usageRatio * 100;
                const durationPercent = getLimitDurationPercent(limit);
                const resetText = limit.nextResetAt ? formatTimeToReset(limit.nextResetAt) : '';

                items.push(
                  <div
                    key={limit.window}
                    className={items.length > 0 ? 'border-border/60 space-y-1.5 border-t border-dashed pt-3' : 'space-y-1.5'}
                  >
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>{t(labelKey)}</span>
                      <span className='text-foreground font-medium'>
                        {t('quota.label.percent_used', { percent: Math.round(usedPercent) })}
                      </span>
                    </div>
                    <UsageTimeBar
                      usagePercent={usedPercent}
                      durationPercent={durationPercent}
                      tooltip={
                        <div className='space-y-0.5'>
                          <div className='font-medium'>{t(labelKey)}</div>
                          <div>{t('quota.label.percent_used', { percent: Math.round(usedPercent) })}</div>
                          {durationPercent !== undefined && (
                            <div>
                              {t('quota.label.time_elapsed')}: {Math.round(durationPercent)}%
                            </div>
                          )}
                          {resetText && <div>{resetText}</div>}
                        </div>
                      }
                    />
                  </div>
                );
              });

            if (items.length === 0) {
              items.push(
                <div key='unavailable' className='bg-muted/40 text-muted-foreground rounded p-2 text-[11px]'>
                  {t('quota.label.unavailable')}
                </div>
              );
            }

            return items;
          })()}
        </div>
      )}

      {isOllamaType(channel.type) && (
        <div className='mt-3 space-y-3'>
          {(() => {
            const qd = channel.quotaStatus.quotaData as ProviderOllamaQuotaData | undefined;
            if (!qd) return null;

            const entries: Array<['monthly' | '5h' | 'weekly', string]> = [
              ['monthly', 'quota.window.monthly'],
              ['5h', 'quota.window.5h'],
              ['weekly', 'quota.window.weekly'],
            ];

            const windows = entries.flatMap(([key, labelKey]) => {
              const window = qd.windows?.[key];
              return window ? [{ key, labelKey, window }] : [];
            });

            const items: React.ReactNode[] = windows.map(({ key, labelKey, window }, index) => {
              const usedPct = window.usage_percent ?? 0;
              const resetText = window.reset_time ? formatTimeToReset(window.reset_time) : '';
              return (
                <div key={key} className={index > 0 ? 'border-border/60 space-y-1.5 border-t border-dashed pt-3' : 'space-y-1.5'}>
                  <div className='flex items-center justify-between text-xs'>
                    <span className='text-muted-foreground font-medium'>{t(labelKey)}</span>
                    <span className='text-foreground font-medium'>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</span>
                  </div>
                  <UsageTimeBar
                    usagePercent={usedPct}
                    tooltip={
                      <div className='space-y-0.5'>
                        <div className='font-medium'>{t(labelKey)}</div>
                        <div>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</div>
                        {resetText && <div>{resetText}</div>}
                      </div>
                    }
                  />
                </div>
              );
            });

            const purchased = qd.credits?.purchased_usd;
            if (purchased != null && purchased > 0) {
              items.push(
                <div
                  key='purchased'
                  className={`flex items-center justify-between text-xs ${items.length > 0 ? 'border-border/60 border-t border-dashed pt-3' : ''}`}
                >
                  <span className='text-muted-foreground font-medium'>{t('quota.label.ollama.purchased_credits')}</span>
                  <span className='text-foreground font-medium'>
                    {t('currencies.format', {
                      val: purchased,
                      currency: 'USD',
                      locale: i18n.language === 'zh' ? 'zh-CN' : 'en-US',
                      minimumFractionDigits: 2,
                    })}
                  </span>
                </div>
              );
            }

            return items;
          })()}
        </div>
      )}

      {isCommandCodeType(channel.type) && (
        <div className='mt-3 space-y-3'>
          {(() => {
            const qd = channel.quotaStatus.quotaData as ProviderCommandCodeQuotaData | undefined;
            if (!qd) return null;

            const currency = (val: number | null | undefined) =>
              t('currencies.format', {
                val: val ?? 0,
                currency: 'USD',
                locale: i18n.language === 'zh' ? 'zh-CN' : 'en-US',
                minimumFractionDigits: 2,
              });

            const items: React.ReactNode[] = [];

            // 5h / weekly windows: $used/$cap with reset countdown.
            const windowEntries: Array<['five_hour' | 'weekly', CommandCodeQuotaWindow | null | undefined, string, number]> = [
              ['five_hour', qd.windows?.five_hour, 'quota.window.5h', 5 * 3600],
              ['weekly', qd.windows?.weekly, 'quota.window.weekly', 7 * 24 * 3600],
            ];

            windowEntries.forEach(([key, window, labelKey, windowSeconds], index) => {
              if (!window) return;
              const usedUsd = window.used_usd ?? 0;
              const capUsd = window.cap_usd ?? 0;
              const usedPct = window.usage_percent ?? (capUsd > 0 ? (usedUsd / capUsd) * 100 : 0);
              let durationPct: number | undefined;
              if (window.reset_time) {
                const resetAfter = (new Date(window.reset_time).getTime() - Date.now()) / 1000;
                durationPct = calcDurationPercent(windowSeconds, resetAfter);
              }
              const resetText = window.reset_time ? formatTimeToReset(window.reset_time, usedPct === 0 ? undefined : usedPct) : '';
              items.push(
                <div key={key} className={index > 0 ? 'border-border/60 space-y-1.5 border-t border-dashed pt-3' : 'space-y-1.5'}>
                  <div className='flex items-center justify-between text-xs'>
                    <span className='text-muted-foreground font-medium'>
                      {t(labelKey)}{' '}
                      {capUsd > 0 ? (
                        <span className='font-normal opacity-70'>
                          ({currency(usedUsd)}/{currency(capUsd)})
                        </span>
                      ) : null}
                    </span>
                    <span className='text-foreground font-medium'>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</span>
                  </div>
                  <UsageTimeBar
                    usagePercent={usedPct}
                    durationPercent={durationPct}
                    tooltip={
                      <div className='space-y-0.5'>
                        <div className='font-medium'>{t(labelKey)}</div>
                        {capUsd > 0 && (
                          <div>
                            {currency(usedUsd)} / {currency(capUsd)}
                          </div>
                        )}
                        <div>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</div>
                        {durationPct !== undefined && (
                          <div>
                            {t('quota.label.time_elapsed')}: {Math.round(durationPct)}%
                          </div>
                        )}
                        {resetText && <div>{resetText}</div>}
                      </div>
                    }
                  />
                </div>
              );
            });

            const monthlyRemaining = qd.credits?.monthly_remaining_usd;
            const monthlyLimit = qd.credits?.monthly_limit_usd;
            const monthlyUsed = monthlyLimit != null && monthlyRemaining != null ? Math.max(0, monthlyLimit - monthlyRemaining) : undefined;
            const monthlyPct = monthlyUsed != null && monthlyLimit != null && monthlyLimit > 0 ? (monthlyUsed / monthlyLimit) * 100 : 0;
            const monthlyDurationPct = qd.current_period_end
              ? calcDurationPercent(30 * 24 * 3600, (new Date(qd.current_period_end).getTime() - Date.now()) / 1000)
              : undefined;
            const monthlyResetText = qd.current_period_end
              ? formatTimeToReset(qd.current_period_end, monthlyUsed === 0 ? undefined : monthlyPct)
              : '';

            if (monthlyUsed != null && monthlyLimit != null && monthlyLimit > 0) {
              items.push(
                <div key='monthly' className='border-border/60 space-y-1.5 border-t border-dashed pt-3'>
                  <div className='flex items-center justify-between text-xs'>
                    <span className='text-muted-foreground font-medium'>
                      {t('quota.window.monthly')}{' '}
                      <span className='font-normal opacity-70'>
                        ({currency(monthlyUsed)}/{currency(monthlyLimit)})
                      </span>
                    </span>
                    <span className='text-foreground font-medium'>
                      {t('quota.label.percent_used', { percent: Math.round(monthlyPct) })}
                    </span>
                  </div>
                  <UsageTimeBar
                    usagePercent={monthlyPct}
                    durationPercent={monthlyDurationPct}
                    tooltip={
                      <div className='space-y-0.5'>
                        <div className='font-medium'>{t('quota.window.monthly')}</div>
                        <div>
                          {currency(monthlyUsed)} / {currency(monthlyLimit)}
                        </div>
                        <div>{t('quota.label.percent_used', { percent: Math.round(monthlyPct) })}</div>
                        {monthlyDurationPct !== undefined && (
                          <div>
                            {t('quota.label.time_elapsed')}: {Math.round(monthlyDurationPct)}%
                          </div>
                        )}
                        {monthlyResetText && <div>{monthlyResetText}</div>}
                      </div>
                    }
                  />
                </div>
              );
            }

            const topUp = qd.credits?.purchased_credits_usd;
            if (topUp != null && topUp > 0) {
              items.push(
                <div key='topup' className='border-border/60 flex items-center justify-between border-t border-dashed pt-3 text-xs'>
                  <span className='text-muted-foreground font-medium'>{t('quota.label.commandcode.top_up')}</span>
                  <span className='text-foreground font-medium'>{currency(topUp)}</span>
                </div>
              );
            }

            const planLabel = getCommandCodePlanLabel(qd.plan_id, qd.plan_label);
            if (planLabel) {
              items.push(
                <div key='plan' className='border-border/60 flex items-center justify-between border-t border-dashed pt-3 text-xs'>
                  <span className='text-muted-foreground font-medium'>{t('quota.label.plan')}</span>
                  <span className='text-foreground font-medium'>{planLabel}</span>
                </div>
              );
            }

            if (items.length === 0) {
              items.push(
                <div key='empty' className='text-muted-foreground bg-muted/40 rounded p-2 text-[11px]'>
                  {t('quota.label.commandcode.no_windows')}
                </div>
              );
            }

            return items;
          })()}
        </div>
      )}

      {channel.type === 'moonshot_coding' && (
        <div className='mt-3 space-y-3'>
          {(() => {
            const qd = channel.quotaStatus.quotaData as ProviderKimiCodeQuotaData | undefined;
            if (!qd) return null;

            const rows = qd.rows ?? [];
            const wallet = qd.boosterWallet;

            return (
              <>
                {rows.map((row, index) => {
                  const percentage = row.limit > 0 ? Math.min(100, (row.used / row.limit) * 100) : 0;
                  return (
                    <div
                      key={`${row.label}-${index}`}
                      className={index > 0 ? 'border-border/60 space-y-1.5 border-t border-dashed pt-3' : 'space-y-1.5'}
                    >
                      <div className='flex items-center justify-between text-xs'>
                        <span className='text-muted-foreground font-medium'>
                          {row.label}{' '}
                          <span className='font-normal opacity-70'>
                            ({row.used.toLocaleString()}/{row.limit.toLocaleString()})
                          </span>
                        </span>
                        <span className='text-foreground font-medium'>
                          {t('quota.label.percent_used', { percent: Math.round(percentage) })}
                        </span>
                      </div>
                      <UsageTimeBar
                        usagePercent={percentage}
                        tooltip={
                          <div className='space-y-0.5'>
                            <div className='font-medium'>{row.label}</div>
                            <div>
                              {row.used.toLocaleString()}/{row.limit.toLocaleString()}
                            </div>
                            <div>{t('quota.label.percent_used', { percent: Math.round(percentage) })}</div>
                            {(row.resetAt || row.resetAfterSeconds) && <div>{formatTimeToReset(row.resetAt ?? row.resetAfterSeconds)}</div>}
                          </div>
                        }
                      />
                    </div>
                  );
                })}
                {wallet && (
                  <div className='border-border/60 space-y-1.5 border-t border-dashed pt-3 text-xs'>
                    <div className='flex items-center justify-between'>
                      <span className='text-muted-foreground font-medium'>{t('quota.label.booster_balance')}</span>
                      <span className='text-foreground font-medium'>
                        {t('currencies.format', {
                          val: wallet.balanceCents / 100,
                          currency: wallet.currency,
                          locale: i18n.language === 'zh' ? 'zh-CN' : 'en-US',
                          minimumFractionDigits: 2,
                        })}
                      </span>
                    </div>
                    {wallet.monthlyChargeLimitEnabled && (
                      <div className='flex items-center justify-between'>
                        <span className='text-muted-foreground'>{t('quota.label.monthly_spend')}</span>
                        <span className='text-foreground'>
                          {t('currencies.format', {
                            val: wallet.monthlyUsedCents / 100,
                            currency: wallet.currency,
                            locale: i18n.language === 'zh' ? 'zh-CN' : 'en-US',
                            minimumFractionDigits: 2,
                          })}
                          {' / '}
                          {wallet.monthlyChargeLimitCents > 0
                            ? t('currencies.format', {
                                val: wallet.monthlyChargeLimitCents / 100,
                                currency: wallet.currency,
                                locale: i18n.language === 'zh' ? 'zh-CN' : 'en-US',
                                minimumFractionDigits: 2,
                              })
                            : t('quota.label.unlimited')}
                        </span>
                      </div>
                    )}
                  </div>
                )}
              </>
            );
          })()}
        </div>
      )}

      {isMinimaxType(channel.type) && (
        <div className='mt-3 space-y-3'>
          {(() => {
            const qd = channel.quotaStatus.quotaData as ProviderMinimaxQuotaData | undefined;
            if (!qd) return null;

            const rows = qd.rows ?? [];

            return (
              <>
                {rows.map((row, index) => {
                  const intervalUsed = Math.round(row.intervalUsedPercent);
                  const intervalTotal = Math.round(row.intervalTotalPercent);
                  const showIntervalTotal = intervalTotal !== 100;

                  const hasWeekly = row.weeklyStatus && row.weeklyStatus !== '';
                  const weeklyUsed = Math.round(row.weeklyUsedPercent);
                  const weeklyTotal = Math.round(row.weeklyTotalPercent);
                  const showWeeklyTotal = weeklyTotal !== 100;

                  return (
                    <div
                      key={`${row.modelName}-${index}`}
                      className={index > 0 ? 'border-border/60 space-y-3 border-t border-dashed pt-3' : 'space-y-3'}
                    >
                      {rows.length > 1 && (
                        <div className='text-muted-foreground text-[11px] font-medium tracking-wide uppercase'>{row.modelName}</div>
                      )}
                      <div className='space-y-1.5'>
                        <div className='flex items-center justify-between text-xs'>
                          <span className='text-muted-foreground font-medium'>{t('quota.window.5h')}</span>
                          <span className='text-foreground font-medium'>
                            {showIntervalTotal
                              ? `${intervalUsed}% / ${intervalTotal}%`
                              : t('quota.label.percent_used', { percent: intervalUsed })}
                          </span>
                        </div>
                        <UsageTimeBar
                          usagePercent={row.intervalPercent}
                          durationPercent={
                            row.intervalResetAt
                              ? calcDurationPercent(5 * 3600, (new Date(row.intervalResetAt).getTime() - Date.now()) / 1000)
                              : undefined
                          }
                          tooltip={
                            <div className='space-y-0.5'>
                              <div className='font-medium'>{t('quota.window.5h')}</div>
                              <div>
                                {showIntervalTotal
                                  ? `${intervalUsed}% / ${intervalTotal}%`
                                  : t('quota.label.percent_used', { percent: intervalUsed })}
                              </div>
                              {row.intervalResetAt && <div>{formatTimeToReset(row.intervalResetAt)}</div>}
                            </div>
                          }
                        />
                      </div>
                      {hasWeekly && (
                        <div className='border-border/60 space-y-1.5 border-t border-dashed pt-3'>
                          <div className='flex items-center justify-between text-xs'>
                            <span className='text-muted-foreground font-medium'>{t('quota.window.weekly')}</span>
                            <span className='text-foreground font-medium'>
                              {showWeeklyTotal
                                ? `${weeklyUsed}% / ${weeklyTotal}%`
                                : t('quota.label.percent_used', { percent: weeklyUsed })}
                            </span>
                          </div>
                          <UsageTimeBar
                            usagePercent={row.weeklyPercent}
                            durationPercent={
                              row.weeklyResetAt
                                ? calcDurationPercent(7 * 24 * 3600, (new Date(row.weeklyResetAt).getTime() - Date.now()) / 1000)
                                : undefined
                            }
                            tooltip={
                              <div className='space-y-0.5'>
                                <div className='font-medium'>{t('quota.window.weekly')}</div>
                                <div>
                                  {showWeeklyTotal
                                    ? `${weeklyUsed}% / ${weeklyTotal}%`
                                    : t('quota.label.percent_used', { percent: weeklyUsed })}
                                </div>
                                {row.weeklyResetAt && <div>{formatTimeToReset(row.weeklyResetAt)}</div>}
                              </div>
                            }
                          />
                        </div>
                      )}
                    </div>
                  );
                })}
              </>
            );
          })()}
        </div>
      )}

      {quota.apiKeyQuotas.length < 2 &&
        (channel.type === 'zhipu' || channel.type === 'zhipu_anthropic' || channel.type === 'zai' || channel.type === 'zai_anthropic') && (
          <div className='mt-3 space-y-3'>
            {(() => {
              const qd = channel.quotaStatus.quotaData as ProviderZhipuQuotaData | undefined;
              if (!qd) return null;

              const windowLabels: Record<string, string> = {
                five_hour: t('quota.window.5h'),
                weekly_limit: t('quota.window.weekly'),
              };

              const renderWindowRows = (rows: ZhipuWindowRow[]) =>
                rows.map((row, index) => {
                  const percentage = Math.min(100, row.usedPercent);
                  return (
                    <div
                      key={`${row.window}-${index}`}
                      className={index > 0 ? 'border-border/60 space-y-1.5 border-t border-dashed pt-3' : 'space-y-1.5'}
                    >
                      <div className='flex items-center justify-between text-xs'>
                        <span className='text-muted-foreground font-medium'>{windowLabels[row.window] ?? row.window}</span>
                        <span className='text-foreground font-medium'>
                          {t('quota.label.percent_used', { percent: Math.round(percentage) })}
                        </span>
                      </div>
                      <UsageTimeBar
                        usagePercent={percentage}
                        durationPercent={
                          row.resetAt
                            ? calcDurationPercent(
                                row.window === 'five_hour' ? 5 * 3600 : 7 * 24 * 3600,
                                (new Date(row.resetAt).getTime() - Date.now()) / 1000
                              )
                            : undefined
                        }
                        tooltip={
                          <div className='space-y-0.5'>
                            <div className='font-medium'>{windowLabels[row.window] ?? row.window}</div>
                            <div>{t('quota.label.percent_used', { percent: Math.round(percentage) })}</div>
                            {row.remaining != null && row.usage != null && (
                              <div>
                                {t('quota.label.credits_amount', {
                                  remaining: row.remaining.toLocaleString(),
                                  total: row.usage.toLocaleString(),
                                })}
                              </div>
                            )}
                            {row.resetAt && <div>{formatTimeToReset(row.resetAt)}</div>}
                          </div>
                        }
                      />
                    </div>
                  );
                });

              return <>{renderWindowRows(qd.rows ?? [])}</>;
            })()}
          </div>
        )}

      {isOpenaiType(channel.type) && channel.providerType === 'synthetic' && (
        <div className='mt-3 space-y-3'>
          {(() => {
            const qd = channel.quotaStatus.quotaData as ProviderSyntheticQuotaData | undefined;
            if (!qd) return null;
            const items: React.ReactNode[] = [];

            const planWeekly = qd.planWeeklyLimit;
            const weeklyPercentRemaining = planWeekly?.percentRemaining ?? qd.weeklyTokenLimit?.percentRemaining;
            const weeklyNextRegenAt = planWeekly?.nextRegenAt ?? qd.weeklyTokenLimit?.nextRegenAt;
            const regenTick = planWeekly?.nextRegenPercent != null ? planWeekly.nextRegenPercent / 100 : syntheticWeeklyRegenTickPct;
            if (planWeekly || qd.weeklyTokenLimit) {
              const pctRemaining = weeklyPercentRemaining ?? 100;
              const usedPct = 100 - pctRemaining;
              const remainingCredits = qd.weeklyTokenLimit?.remainingCredits;
              const maxCredits = qd.weeklyTokenLimit?.maxCredits;
              const usedCredits =
                remainingCredits != null && maxCredits != null
                  ? `$${(parseFloat(maxCredits.replace('$', '')) - parseFloat(remainingCredits.replace('$', ''))).toFixed(2)}`
                  : null;
              items.push(
                <div key='weekly' className='space-y-2.5'>
                  <div className='space-y-1'>
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>
                        {t('quota.label.weekly_token_limit')}
                        {usedCredits != null && maxCredits != null && (
                          <span className='font-normal opacity-70'>
                            {' '}
                            ({usedCredits}/{maxCredits})
                          </span>
                        )}
                      </span>
                      <span className='text-foreground font-medium'>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</span>
                    </div>
                    <UsageTimeBar
                      usagePercent={usedPct}
                      durationPercent={
                        weeklyNextRegenAt
                          ? calcDurationPercent(7 * 24 * 3600, (new Date(weeklyNextRegenAt).getTime() - Date.now()) / 1000)
                          : undefined
                      }
                      tooltip={
                        <div className='space-y-0.5'>
                          <div className='font-medium'>{t('quota.label.weekly_token_limit')}</div>
                          {usedCredits != null && maxCredits != null && (
                            <div>
                              {usedCredits}/{maxCredits}
                            </div>
                          )}
                          <div>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</div>
                          {weeklyNextRegenAt && <div>{formatTimeToReset(weeklyNextRegenAt, usedPct, regenTick)}</div>}
                        </div>
                      }
                    />
                  </div>
                </div>
              );
            }

            if (qd.rollingFiveHourLimit) {
              const fiveHrRemaining = qd.rollingFiveHourLimit.remaining ?? 0;
              const fiveHrMax = qd.rollingFiveHourLimit.max ?? 0;
              const fiveHrUsed = fiveHrMax - fiveHrRemaining;
              const fiveHrUsedPct = fiveHrMax > 0 ? (fiveHrUsed / fiveHrMax) * 100 : 0;
              items.push(
                <div key='5h' className='border-border/60 space-y-2.5 border-t border-dashed pt-3'>
                  <div className='space-y-1'>
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>
                        {t('quota.label.rolling_5h_limit')}{' '}
                        <span className='font-normal opacity-70'>
                          ({Math.round(fiveHrUsed)}/{Math.round(fiveHrMax)})
                        </span>
                      </span>
                      <span className='text-foreground font-medium'>
                        {t('quota.label.percent_used', { percent: Math.round(fiveHrUsedPct) })}
                      </span>
                    </div>
                    <UsageTimeBar
                      usagePercent={fiveHrUsedPct}
                      durationPercent={
                        qd.rollingFiveHourLimit.nextTickAt
                          ? calcDurationPercent(5 * 3600, (new Date(qd.rollingFiveHourLimit.nextTickAt).getTime() - Date.now()) / 1000)
                          : undefined
                      }
                      tooltip={
                        <div className='space-y-0.5'>
                          <div className='font-medium'>{t('quota.label.rolling_5h_limit')}</div>
                          <div>
                            {Math.round(fiveHrUsed)}/{Math.round(fiveHrMax)}
                          </div>
                          <div>{t('quota.label.percent_used', { percent: Math.round(fiveHrUsedPct) })}</div>
                          {qd.rollingFiveHourLimit.nextTickAt && (
                            <div>
                              {formatTimeToReset(
                                qd.rollingFiveHourLimit.nextTickAt,
                                fiveHrUsedPct,
                                qd.rollingFiveHourLimit.tickPercent ?? 0.05
                              )}
                            </div>
                          )}
                        </div>
                      }
                    />
                  </div>
                  {qd.rollingFiveHourLimit.limited && (
                    <Badge
                      variant='outline'
                      className='h-4 border-yellow-500/30 px-1.5 py-0 text-[10px] font-semibold tracking-wider text-yellow-500 uppercase'
                    >
                      {t('quota.status.limited')}
                    </Badge>
                  )}
                </div>
              );
            }

            const searchHourly = qd.search?.hourly;
            if (searchHourly && searchHourly.requests != null && (searchHourly.limit ?? 0) > 0) {
              const searchUsed = searchHourly.requests ?? 0;
              const searchLimit = searchHourly.limit ?? 0;
              const searchUsedPct = (searchUsed / searchLimit) * 100;
              items.push(
                <div key='search' className='border-border/60 space-y-2.5 border-t border-dashed pt-3'>
                  <div className='space-y-1'>
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>
                        {t('quota.label.search_requests')}{' '}
                        <span className='font-normal opacity-70'>
                          ({searchUsed}/{searchLimit})
                        </span>
                      </span>
                      <span className='text-foreground font-medium'>
                        {t('quota.label.percent_used', { percent: Math.round(searchUsedPct) })}
                      </span>
                    </div>
                    <UsageTimeBar
                      usagePercent={searchUsedPct}
                      durationPercent={
                        searchHourly.renewsAt
                          ? calcDurationPercent(3600, (new Date(searchHourly.renewsAt).getTime() - Date.now()) / 1000)
                          : undefined
                      }
                      tooltip={
                        <div className='space-y-0.5'>
                          <div className='font-medium'>{t('quota.label.search_requests')}</div>
                          <div>
                            {searchUsed}/{searchLimit}
                          </div>
                          <div>{t('quota.label.percent_used', { percent: Math.round(searchUsedPct) })}</div>
                          {searchHourly.renewsAt && <div>{formatTimeToReset(searchHourly.renewsAt)}</div>}
                        </div>
                      }
                    />
                  </div>
                </div>
              );
            }

            return items;
          })()}
        </div>
      )}

      {isOpenaiType(channel.type) && channel.providerType === 'neuralwatt' && (
        <div className='mt-3 space-y-3'>
          {(() => {
            const qd = channel.quotaStatus.quotaData as ProviderNeuralWattQuotaData | undefined;
            if (!qd) return null;
            const items: React.ReactNode[] = [];

            // Current-month usage (cost, requests, kWh) is shown in the kWh
            // tooltip; it is independent of the daily free energy promo.
            let monthlySpendLine: string | null = null;
            if (qd.usage_current_month) {
              const cm = qd.usage_current_month;
              const cmParts: string[] = [];
              if (cm.cost_usd != null) cmParts.push(`$${cm.cost_usd.toFixed(2)}`);
              if (cm.requests != null) cmParts.push(`${cm.requests.toLocaleString('en-US')} ${t('quota.label.requests')}`);
              if (cm.energy_kwh != null) cmParts.push(`${cm.energy_kwh.toFixed(3)} kWh`);
              if (cmParts.length > 0) {
                monthlySpendLine = `${t('quota.label.monthly_spend')}: ${cmParts.join(', ')}`;
              }
            }

            if (qd.subscription) {
              const kwhIncluded = qd.subscription.kwh_included ?? 0;
              const kwhUsed = qd.subscription.kwh_used ?? 0;
              const usedPct = kwhIncluded > 0 ? (kwhUsed / kwhIncluded) * 100 : 0;
              const kwhLimit = quota.limits.find((l) => l.window === 'kwh');
              // getLimitDurationPercent takes a non-optional limit (strict TS); the limit
              // can be absent on stale cached quota data, so guard it.
              const durationPercent = kwhLimit ? getLimitDurationPercent(kwhLimit) : undefined;

              items.push(
                <div key='kwh' className='space-y-2.5'>
                  <div className='space-y-1'>
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>
                        {t('quota.label.kwh_remaining')}
                        <span className='font-normal opacity-70'>
                          {' '}
                          ({kwhUsed}/{kwhIncluded})
                        </span>
                      </span>
                      <span className='text-foreground font-medium'>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</span>
                    </div>
                    <UsageTimeBar
                      usagePercent={usedPct}
                      durationPercent={durationPercent}
                      tooltip={
                        <div className='space-y-0.5'>
                          <div className='font-medium'>{t('quota.label.kwh_remaining')}</div>
                          <div>
                            {kwhUsed}/{kwhIncluded}
                          </div>
                          <div>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</div>
                          {durationPercent !== undefined && (
                            <div>
                              {t('quota.label.time_elapsed')}: {Math.round(durationPercent)}%
                            </div>
                          )}
                          {monthlySpendLine && <div>{monthlySpendLine}</div>}
                          {kwhLimit?.nextResetAt && <div>{formatTimeToReset(kwhLimit.nextResetAt)}</div>}
                        </div>
                      }
                    />
                  </div>
                </div>
              );

              if (qd.subscription.in_overage) {
                items.push(
                  <div key='overage' className='flex items-center gap-1.5 pt-1'>
                    <Badge variant='destructive' className='h-4 px-1.5 py-0 text-[10px] font-semibold tracking-wider uppercase'>
                      {t('quota.label.in_overage')}
                    </Badge>
                  </div>
                );
              }
            }

            if (qd.daily_free_energy) {
              const dfe = qd.daily_free_energy;
              const dfeIncluded = dfe.kwh_included ?? 0;
              if (dfeIncluded > 0) {
                // Mirrors the server's kwh_used -> kwh_remaining derivation so
                // the label matches the bar when only the remaining amount is
                // reported.
                const dfeUsed = dfe.kwh_used ?? (dfe.kwh_remaining != null ? Math.max(0, dfeIncluded - dfe.kwh_remaining) : 0);
                const dfeLimit = quota.limits.find((l) => l.window === 'daily_free_energy');
                const usagePercent = dfeLimit ? dfeLimit.usageRatio * 100 : (dfeUsed / dfeIncluded) * 100;
                // The limit carries no periodStart (deliberately display-only), so the
                // elapsed marker comes from the known 24h cadence and the raw reset.
                const dfeReset = dfe.reset_at;
                const dfeResetMs = dfeReset ? Date.parse(dfeReset) : Number.NaN;
                // Date.parse can yield NaN for provider garbage; isFinite keeps
                // the popover renderable (toISOString throws on non-finite time).
                const durationPercent = Number.isFinite(dfeResetMs)
                  ? getDurationPercent(new Date(dfeResetMs - 24 * 3600 * 1000).toISOString(), dfeReset)
                  : undefined;

                items.push(
                  <div key='daily_free_energy' className='space-y-2.5'>
                    <div className='space-y-1'>
                      <div className='flex items-center justify-between text-xs'>
                        <span className='text-muted-foreground font-medium'>
                          {t('quota.label.daily_free_energy')}
                          <span className='font-normal opacity-70'>
                            {' '}
                            ({dfeUsed}/{dfeIncluded})
                          </span>
                        </span>
                        <span className='text-foreground font-medium'>
                          {t('quota.label.percent_used', { percent: Math.round(usagePercent) })}
                        </span>
                      </div>
                      <UsageTimeBar
                        usagePercent={usagePercent}
                        durationPercent={durationPercent}
                        tooltip={
                          <div className='space-y-0.5'>
                            <div className='font-medium'>{t('quota.label.daily_free_energy')}</div>
                            <div>
                              {dfeUsed}/{dfeIncluded}
                            </div>
                            <div>{t('quota.label.percent_used', { percent: Math.round(usagePercent) })}</div>
                            {durationPercent !== undefined && (
                              <div>
                                {t('quota.label.time_elapsed')}: {Math.round(durationPercent)}%
                              </div>
                            )}
                            {dfeReset && <div>{formatTimeToReset(dfeReset)}</div>}
                            {dfe.model_labels?.length ? (
                              <div>
                                {t('quota.label.daily_free_energy_models')}: {dfe.model_labels.join(', ')}
                              </div>
                            ) : null}
                          </div>
                        }
                      />
                    </div>
                  </div>
                );
              }
            }

            if (qd.balance) {
              items.push(
                <div key='credits' className='border-border/60 space-y-2.5 border-t border-dashed pt-3'>
                  <div className='flex items-center justify-between text-xs'>
                    <span className='text-muted-foreground font-medium'>{t('quota.label.credits_remaining')}</span>
                    <span className='text-foreground font-medium'>
                      {qd.balance.credits_remaining_usd != null ? `$${qd.balance.credits_remaining_usd.toFixed(2)}` : '$0.00'}
                    </span>
                  </div>
                </div>
              );
            }

            if (quota.nextResetAt && !qd.subscription) {
              items.push(
                <div key='reset' className='text-muted-foreground pt-1 text-right text-[11px]'>
                  {formatTimeToReset(quota.nextResetAt)}
                </div>
              );
            }

            return items;
          })()}
        </div>
      )}

      {isOpenaiType(channel.type) && channel.providerType === 'apertis' && (
        <div className='mt-3 space-y-3'>
          {(() => {
            const qd = channel.quotaStatus.quotaData as ProviderApertisQuotaData | undefined;
            if (!qd) return null;
            const items: React.ReactNode[] = [];

            // Subscription cycle quota (takes priority if subscriber)
            if (qd.is_subscriber && qd.subscription && qd.subscription.cycle_quota_limit > 0) {
              const subUsed = qd.subscription.cycle_quota_used;
              const subTotal = qd.subscription.cycle_quota_limit;
              const subPct = (subUsed / subTotal) * 100;
              const planLabel = qd.subscription.plan_type
                ? `${qd.subscription.plan_type.charAt(0).toUpperCase() + qd.subscription.plan_type.slice(1)} Plan`
                : t('quota.label.subscription');

              items.push(
                <div key='subscription' className='space-y-2.5'>
                  <div className='space-y-1'>
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>
                        {planLabel}
                        <span className='font-normal opacity-70'>
                          {' '}
                          ({subUsed}/{subTotal})
                        </span>
                      </span>
                      <span className='text-foreground font-medium'>{t('quota.label.percent_used', { percent: Math.round(subPct) })}</span>
                    </div>
                    <UsageTimeBar
                      usagePercent={subPct}
                      durationPercent={getDurationPercent(qd.subscription.cycle_start, qd.subscription.cycle_end)}
                      tooltip={
                        <div className='space-y-0.5'>
                          <div className='font-medium'>{planLabel}</div>
                          <div>
                            {subUsed}/{subTotal}
                          </div>
                          <div>{t('quota.label.percent_used', { percent: Math.round(subPct) })}</div>
                          {qd.subscription.cycle_end && <div>{formatTimeToReset(qd.subscription.cycle_end)}</div>}
                        </div>
                      }
                    />
                  </div>
                </div>
              );

              // PAYG fallback info
              if (qd.subscription.payg_fallback_enabled) {
                const spent = qd.subscription.payg_spent_usd;
                const limit = qd.subscription.payg_limit_usd;
                const fallbackPct = spent != null && limit != null && limit > 0 ? (spent / limit) * 100 : 0;
                items.push(
                  <div key='fallback' className='border-border/60 space-y-2.5 border-t border-dashed pt-3'>
                    <div className='space-y-1'>
                      <div className='flex items-center justify-between text-xs'>
                        <span className='text-muted-foreground font-medium'>
                          {t('quota.label.payg_fallback')}
                          {spent != null && limit != null && (
                            <span className='font-normal opacity-70'>
                              {' '}
                              (${spent.toFixed(2)}/${limit.toFixed(2)})
                            </span>
                          )}
                        </span>
                        <span className='text-foreground font-medium'>
                          {spent != null && limit != null ? t('quota.label.percent_used', { percent: Math.round(fallbackPct) }) : ''}
                        </span>
                      </div>
                      {spent != null && limit != null && limit > 0 && (
                        <UsageTimeBar
                          usagePercent={fallbackPct}
                          tooltip={
                            <div className='space-y-0.5'>
                              <div className='font-medium'>{t('quota.label.payg_fallback')}</div>
                              <div>
                                ${spent.toFixed(2)}/${limit.toFixed(2)}
                              </div>
                              <div>{t('quota.label.percent_used', { percent: Math.round(fallbackPct) })}</div>
                            </div>
                          }
                        />
                      )}
                    </div>
                  </div>
                );
              }
            }

            // For active subscribers without PAYG fallback, PAYG is only meaningful if there are real credits.
            // Otherwise it's just noise (0 credits, unlimited tokens, no fallback = nothing to show).
            const hasPaygCredits =
              qd.payg && (qd.payg.account_credits > 0 || (typeof qd.payg.token_used === 'number' && qd.payg.token_used > 0));
            const isPaygRelevant =
              !qd.is_subscriber || qd.subscription?.status !== 'active' || qd.subscription?.payg_fallback_enabled || hasPaygCredits;
            if (
              isPaygRelevant &&
              qd.payg &&
              !qd.payg.token_is_unlimited &&
              typeof qd.payg.token_total === 'number' &&
              typeof qd.payg.token_used === 'number' &&
              qd.payg.token_total > 0
            ) {
              const tokenUsed = qd.payg.token_used;
              const tokenTotal = qd.payg.token_total;
              const tokenPct = (tokenUsed / tokenTotal) * 100;
              const hasSubSection = items.length > 0;
              items.push(
                <div key='payg' className={hasSubSection ? 'border-border/60 space-y-2.5 border-t border-dashed pt-3' : 'space-y-2.5'}>
                  <div className='space-y-1'>
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>
                        {t('quota.label.token_usage')}
                        <span className='font-normal opacity-70'>
                          {' '}
                          (${tokenUsed.toFixed(2)}/${tokenTotal.toFixed(2)})
                        </span>
                      </span>
                      <span className='text-foreground font-medium'>
                        {t('quota.label.percent_used', { percent: Math.round(tokenPct) })}
                      </span>
                    </div>
                    <UsageTimeBar
                      usagePercent={tokenPct}
                      tooltip={
                        <div className='space-y-0.5'>
                          <div className='font-medium'>{t('quota.label.token_usage')}</div>
                          <div>
                            ${tokenUsed.toFixed(2)}/${tokenTotal.toFixed(2)}
                          </div>
                          <div>{t('quota.label.percent_used', { percent: Math.round(tokenPct) })}</div>
                        </div>
                      }
                    />
                  </div>
                </div>
              );
            }

            // Account balance — hidden for active subscribers without meaningful PAYG
            if (isPaygRelevant && qd.payg && qd.payg.account_credits !== undefined) {
              const hasSubSection = items.length > 0;
              items.push(
                <div key='balance' className={hasSubSection ? 'border-border/60 space-y-2.5 border-t border-dashed pt-3' : 'space-y-2.5'}>
                  <div className='flex items-center justify-between text-xs'>
                    <span className='text-muted-foreground font-medium'>{t('quota.label.account_balance')}</span>
                    <span className='text-foreground font-medium'>
                      {qd.payg.token_is_unlimited
                        ? `${t('quota.label.unlimited')} · $${qd.payg.account_credits.toFixed(2)}`
                        : `$${qd.payg.account_credits.toFixed(2)}`}
                    </span>
                  </div>
                </div>
              );
            }

            // Monthly token spending limit (if configured) — hidden for active subscribers without fallback
            if (isPaygRelevant && qd.payg?.token_monthly_limit_usd != null && qd.payg.token_monthly_used_usd != null) {
              const monthlyPct =
                qd.payg.token_monthly_limit_usd > 0 ? (qd.payg.token_monthly_used_usd / qd.payg.token_monthly_limit_usd) * 100 : 0;
              items.push(
                <div key='monthly' className='border-border/60 space-y-2.5 border-t border-dashed pt-3'>
                  <div className='space-y-1'>
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>
                        {t('quota.label.monthly_limit')}
                        <span className='font-normal opacity-70'>
                          {' '}
                          (${qd.payg.token_monthly_used_usd.toFixed(2)}/${qd.payg.token_monthly_limit_usd.toFixed(2)})
                        </span>
                      </span>
                      <span className='text-foreground font-medium'>
                        {t('quota.label.percent_used', { percent: Math.round(monthlyPct) })}
                      </span>
                    </div>
                    <UsageTimeBar
                      usagePercent={monthlyPct}
                      tooltip={
                        <div className='space-y-0.5'>
                          <div className='font-medium'>{t('quota.label.monthly_limit')}</div>
                          <div>
                            ${qd.payg.token_monthly_used_usd.toFixed(2)}/${qd.payg.token_monthly_limit_usd.toFixed(2)}
                          </div>
                          <div>{t('quota.label.percent_used', { percent: Math.round(monthlyPct) })}</div>
                        </div>
                      }
                    />
                  </div>
                </div>
              );
            }

            if (quota.nextResetAt && (!qd.subscription || qd.subscription.cycle_quota_limit <= 0)) {
              items.push(
                <div key='reset' className='text-muted-foreground pt-1 text-right text-[11px]'>
                  {formatTimeToReset(quota.nextResetAt)}
                </div>
              );
            }

            return items;
          })()}
        </div>
      )}

      {isOpenaiType(channel.type) && channel.providerType === 'charm_hyper' && (
        <div className='mt-3 space-y-3'>
          {(() => {
            const qd = channel.quotaStatus.quotaData as ProviderCharmHyperQuotaData | undefined;
            if (!qd || typeof qd.balance !== 'number') return null;
            const balance = qd.balance;
            const usedPct = Math.max(0, Math.min(100, (1.0 - balance / 100) * 100));
            return (
              <div className='space-y-2.5'>
                <div className='space-y-1'>
                  <div className='flex items-center justify-between text-xs'>
                    <span className='text-muted-foreground font-medium'>{t('quota.label.credits_remaining')}</span>
                    <span className='text-foreground font-medium'>{Number.isInteger(balance) ? balance : balance.toFixed(2)}</span>
                  </div>
                  <UsageTimeBar
                    usagePercent={usedPct}
                    tooltip={
                      <div className='space-y-0.5'>
                        <div className='font-medium'>{t('quota.label.credits_remaining')}</div>
                        <div>{Number.isInteger(balance) ? balance : balance.toFixed(2)}</div>
                        <div>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</div>
                      </div>
                    }
                  />
                </div>
              </div>
            );
          })()}
        </div>
      )}

      {quota.apiKeyQuotas.length < 2 &&
        (channel.type === 'deepseek' ||
          channel.type === 'deepseek_anthropic' ||
          (isOpenaiType(channel.type) && channel.providerType === 'deepseek')) && (
          <div className='mt-3 space-y-3'>
            {(() => {
              const balances = parseQuotaBalances(channel.quotaStatus.quotaData);
              if (balances.length === 0) return null;

              return balances.map((balance, index) => {
                const currency = balance.currency?.trim().toUpperCase();
                const total = formatQuotaBalance(balance.total);
                const granted = formatQuotaBalance(balance.granted);
                const toppedUp = formatQuotaBalance(balance.topped_up);

                return (
                  <div
                    key={`${balance.account ?? ''}-${currency ?? 'balance'}-${index}`}
                    className={index > 0 ? 'border-border/60 space-y-1 border-t border-dashed pt-3' : 'space-y-1'}
                  >
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>
                        {t('quota.label.account_balance')}
                        {currency ? ` (${currency})` : ''}
                        {balance.account ? ` · ${balance.account}` : ''}
                      </span>
                      <span className='text-foreground font-medium'>
                        {total !== undefined ? (currency ? `${currency} ${total}` : total) : t('quota.label.unavailable')}
                      </span>
                    </div>
                    {granted !== undefined && (
                      <div className='flex items-center justify-between text-[11px]'>
                        <span className='text-muted-foreground font-medium'>{t('quota.label.granted_balance')}</span>
                        <span className='text-foreground font-medium'>{granted}</span>
                      </div>
                    )}
                    {toppedUp !== undefined && (
                      <div className='flex items-center justify-between text-[11px]'>
                        <span className='text-muted-foreground font-medium'>{t('quota.label.topped_up_balance')}</span>
                        <span className='text-foreground font-medium'>{toppedUp}</span>
                      </div>
                    )}
                  </div>
                );
              });
            })()}
          </div>
        )}

      {isZenmuxType(channel.type) && (
        <div className='mt-3 space-y-3'>
          {(() => {
            const qd = channel.quotaStatus.quotaData as ProviderZenmuxQuotaData | undefined;
            if (!qd) return null;
            const items: React.ReactNode[] = [];

            // Channels configured with the same ZenMux management key share one
            // account, so the popover shows one row per account and lists the
            // member channels behind it.
            const sharedNames = channel.sharedAccountNames ?? [];
            if (sharedNames.length > 1) {
              items.push(
                <div key='shared-account' className='bg-muted/40 text-muted-foreground rounded p-2 text-[11px]'>
                  <div>{t('quota.label.shared_account_channels', { count: sharedNames.length })}</div>
                  <div>{sharedNames.join(', ')}</div>
                </div>
              );
            }

            const monthlyUSD = getZenmuxMonthlyQuotaUSD(qd);
            if (qd.plan?.tier || monthlyUSD != null) {
              const tier = qd.plan?.tier ? capitalizeZenmuxTier(qd.plan.tier) : '';
              const monthlyQuota =
                monthlyUSD != null
                  ? ` (${t('currencies.format', { val: monthlyUSD, currency: 'USD', locale: 'en-US', minimumFractionDigits: 2, maximumFractionDigits: 2 })})`
                  : '';
              items.push(
                <div key='plan' className='flex items-center justify-between text-xs'>
                  <span className='text-muted-foreground font-medium'>{t('quota.label.plan')}</span>
                  <span className='text-foreground font-medium'>
                    {tier}
                    {monthlyQuota}
                  </span>
                </div>
              );
            }

            // 5h/7d windows reuse the shared window progress-bar rendering driven
            // by the normalized _limits data (window/usageRatio/nextResetAt).
            quota.limits
              .filter((limit) => limit.window === '5h' || limit.window === '7d')
              .sort((a, b) => (a.window === '5h' ? -1 : b.window === '5h' ? 1 : 0))
              .forEach((limit) => {
                const labelKey = limit.window ? WINDOW_LABEL_KEYS[limit.window] : undefined;
                if (!labelKey) return;
                const usedPct = limit.usageRatio * 100;
                const durationPct = getLimitDurationPercent(limit);
                const resetText = limit.nextResetAt ? formatTimeToReset(limit.nextResetAt) : '';

                items.push(
                  <div
                    key={limit.window}
                    className={items.length > 0 ? 'border-border/60 space-y-1.5 border-t border-dashed pt-3' : 'space-y-1.5'}
                  >
                    <div className='flex items-center justify-between text-xs'>
                      <span className='text-muted-foreground font-medium'>{t(labelKey)}</span>
                      <span className='text-foreground font-medium'>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</span>
                    </div>
                    <UsageTimeBar
                      usagePercent={usedPct}
                      durationPercent={durationPct}
                      tooltip={
                        <div className='space-y-0.5'>
                          <div className='font-medium'>{t(labelKey)}</div>
                          <div>{t('quota.label.percent_used', { percent: Math.round(usedPct) })}</div>
                          {durationPct !== undefined && (
                            <div>
                              {t('quota.label.time_elapsed')}: {Math.round(durationPct)}%
                            </div>
                          )}
                          {resetText && <div>{resetText}</div>}
                        </div>
                      }
                    />
                  </div>
                );
              });

            if (items.length === 0) {
              items.push(
                <div key='unavailable' className='bg-muted/40 text-muted-foreground rounded p-2 text-[11px]'>
                  {t('quota.label.unavailable')}
                </div>
              );
            }

            return items;
          })()}
        </div>
      )}

      {/* Mistral and Vercel report provider-side spend; the log-derived estimate would repeat it as an approximation. */}
      {!isMistralChannelType(channel.type) && !isVercelChannelType(channel.type) && (
        <PeriodQuotaEstimate limits={quota.limits} currency={channel.providerType === 'synthetic' ? 'USD' : undefined} />
      )}
    </div>
  );
}

function QuotaBadgeTrigger({ channels, isLoading, isError }: { channels: ProviderQuotaChannel[]; isLoading?: boolean; isError?: boolean }) {
  if (isLoading) {
    return <Loader2 className='text-muted-foreground h-5 w-5 animate-spin' />;
  }

  if (isError) {
    return <BatteryWarning className='h-5 w-5 text-red-500 transition-colors' />;
  }

  const percentages = channels.map(getChannelPercentage).filter((percentage): percentage is number => percentage !== undefined);
  const highestUsed = percentages.length > 0 ? Math.max(...percentages) : 0;

  const hasExhausted = channels.some((c) => c.quotaStatus.status === 'exhausted');
  const hasWarning = channels.some((c) => c.quotaStatus.status === 'warning');

  let level: BatteryLevel = 'full';
  if (hasExhausted) level = 'warning';
  else if (hasWarning) level = 'low';
  else if (channels.length > 0 && percentages.length === 0) level = 'warning';
  else level = getBatteryLevel(highestUsed, 'available');

  const BatteryIcon = getBatteryIcon(level);
  const isWarning = level === 'warning';
  const textColor = isWarning ? 'text-red-500' : level === 'low' ? 'text-yellow-500' : 'text-muted-foreground';

  return <BatteryIcon className={`h-5 w-5 ${textColor} transition-colors`} />;
}

// The popover never exposes t() publicly, so the contract stays local to this
// module: a plain translate function from useTranslation().
type TranslateFn = ReturnType<typeof useTranslation>['t'];

type QuotaSortMode = 'preferred' | 'alphabetical' | 'created';

const QUOTA_GROUPED_STORAGE_KEY = 'provider-quota-grouped';
const QUOTA_SORT_MODE_STORAGE_KEY = 'provider-quota-sort-mode';
// Above this many channels the popover widens into the two-column layout and
// grows the grouping controls; every visibility gate reads this one constant.
const WIDE_QUOTA_POPOVER_CHANNEL_COUNT = 4;

// Preferences persist the same way the channels table view options do:
// best-effort localStorage reads at mount and writes on change, silently
// ignoring unavailable or full storage so the in-memory choice still works.
function readStoredBoolean(key: string, fallback: boolean): boolean {
  try {
    const stored = localStorage.getItem(key);
    if (stored === 'true') return true;
    if (stored === 'false') return false;
    return fallback;
  } catch {
    return fallback;
  }
}

function readStoredSortMode(key: string): QuotaSortMode {
  try {
    const stored = localStorage.getItem(key);
    return stored === 'alphabetical' || stored === 'created' ? stored : 'preferred';
  } catch {
    return 'preferred';
  }
}

function writeStoredPreference(key: string, value: string): void {
  try {
    localStorage.setItem(key, value);
  } catch {
    // Storage can be disabled or full; the in-memory preference still works.
  }
}

function getQuotaSortLabelKey(sortMode: QuotaSortMode): string {
  switch (sortMode) {
    case 'preferred':
      return 'system.providerQuota.sort.channelList';
    case 'alphabetical':
      return 'system.providerQuota.sort.alphabetical';
    case 'created':
      return 'system.providerQuota.sort.created';
  }
}

type QuotaCategory = {
  key: string;
  label: string;
};

function getChannelCategory(channel: ProviderQuotaChannel, t: TranslateFn): QuotaCategory {
  const channelType = channel.type as string;
  if (channelType === 'antigravity') {
    return { key: 'antigravity', label: t('channels.types.antigravity') || 'Antigravity' };
  }
  if (channelType === 'codex') {
    return { key: 'codex', label: t('channels.types.codex') || 'Codex' };
  }
  if (channelType === 'claudecode') {
    return { key: 'claudecode', label: t('channels.types.claudecode') || 'Claude Code' };
  }
  if (channelType === 'github_copilot') {
    return { key: 'github_copilot', label: t('channels.types.github_copilot') || 'GitHub Copilot' };
  }
  if (channelType === 'cline') {
    return { key: 'cline', label: t('channels.types.cline') || 'Cline' };
  }
  if (channelType === 'xai_subscription') {
    return { key: 'xai_subscription', label: t('channels.types.xai_subscription') || 'xAI' };
  }
  if (channelType === 'nanogpt' || channelType === 'nanogpt_responses') {
    return { key: 'nanogpt', label: 'NanoGPT' };
  }
  if (isOllamaType(channelType)) {
    return { key: 'ollama', label: t('channels.types.ollama') || 'Ollama' };
  }
  if (isCommandCodeType(channelType)) {
    return { key: 'commandcode', label: t('channels.types.commandcode') || 'Command Code' };
  }
  if (channelType === 'moonshot_coding') {
    return { key: 'moonshot_coding', label: t('channels.types.moonshot_coding') || 'Kimi Coding' };
  }
  if (isMinimaxType(channelType)) {
    return { key: 'minimax', label: t('channels.types.minimax') || 'Minimax' };
  }
  if (channelType === 'zhipu' || channelType === 'zhipu_anthropic' || channelType === 'zai' || channelType === 'zai_anthropic') {
    return { key: 'zhipu', label: t('channels.types.zhipu') || '智谱' };
  }
  if (isZenmuxType(channelType)) {
    return { key: 'zenmux', label: 'ZenMux' };
  }
  if (isVercelChannelType(channelType)) {
    return { key: 'vercel', label: t('channels.providers.vercel') || 'Vercel' };
  }
  if (channelType === 'opencode_go' || channelType === 'opencode_go_anthropic') {
    return { key: 'opencode_go', label: t('channels.types.opencode_go') || 'OpenCode Go' };
  }
  if (isOpenaiType(channelType)) {
    // OpenAI-compatible providers have dedicated labels in the locales
    // (charm_hyper → "Hyper"), so a raw-slug capitalization would mangle
    // underscored names.
    if (channel.providerType) {
      const key = `system.quota.collection.providers.${channel.providerType}`;
      const providerLabel = t(key);
      return { key: channel.providerType, label: providerLabel !== key ? providerLabel : channel.providerType };
    }
    return { key: 'openai', label: t('channels.types.openai') || 'OpenAI' };
  }
  const typeKey = `channels.types.${channelType}`;
  const translated = t(typeKey);
  const label = translated !== typeKey ? translated : channelType;
  return { key: channelType, label };
}

// A category filter only applies while its controls are visible (grouped view
// in the wide popover). Otherwise rows would vanish with no way to clear the
// selection — for example when the channel count drops below the wide
// threshold while a category is selected.
function resolveActiveQuotaCategory(
  grouped: boolean,
  channelCount: number,
  selectedCategory: string,
  categories: ReadonlyArray<QuotaCategory>
): string {
  if (!grouped || channelCount <= WIDE_QUOTA_POPOVER_CHANNEL_COUNT) return 'all';
  return selectedCategory !== 'all' && categories.some((c) => c.key === selectedCategory) ? selectedCategory : 'all';
}

// Channel-list-order mode mirrors the operator's channel list: the load
// balancer ranks higher OrderingWeight higher, ties fall back to the backend
// default (Channel.ID ASC). Alphabetical mode: category label, then channel
// name; the former hardcoded category priorities had no operational rationale
// and made pill order diverge from what users expect when scanning for a
// provider. Created mode: backend default order (Channel.ID ASC), i.e. the
// pre-pills-pr creation order.
function sortQuotaChannels(channels: readonly ProviderQuotaChannel[], sortMode: QuotaSortMode, t: TranslateFn): ProviderQuotaChannel[] {
  const byCreated = (a: ProviderQuotaChannel, b: ProviderQuotaChannel) => a.id.localeCompare(b.id, 'en', { numeric: true });
  const compare =
    sortMode === 'alphabetical'
      ? (a: ProviderQuotaChannel, b: ProviderQuotaChannel) => {
          const catA = getChannelCategory(a, t);
          const catB = getChannelCategory(b, t);
          if (catA.label === catB.label) {
            return catA.key.localeCompare(catB.key) || a.name.localeCompare(b.name);
          }
          return catA.label.localeCompare(catB.label) || a.name.localeCompare(b.name);
        }
      : sortMode === 'preferred'
        ? (a: ProviderQuotaChannel, b: ProviderQuotaChannel) => b.orderingWeight - a.orderingWeight || byCreated(a, b)
        : byCreated;

  return [...channels].sort(compare);
}

// One display item per grid cell: either a full-width section header or a
// channel row. Multi-channel categories need a header as the visual boundary
// (and a pill-filter target); single-channel categories skip the header so
// the two-column grid keeps packing channel rows side-by-side across category
// boundaries instead of stranding an empty cell beside every one-of-a-kind
// channel — which also stopped the "NANOGPT" header / "NanoGPT" row repeat.
type QuotaDisplayItem = { kind: 'header'; cat: QuotaCategory & { count: number } } | { kind: 'row'; channel: ProviderQuotaChannel };

function buildQuotaDisplayItems(
  channels: ProviderQuotaChannel[],
  categoryList: Array<QuotaCategory & { count: number }>,
  activeCategory: string,
  t: TranslateFn
): QuotaDisplayItem[] {
  if (activeCategory !== 'all') {
    return channels.map((channel) => ({ kind: 'row' as const, channel }));
  }

  const byCategory = new Map<string, ProviderQuotaChannel[]>();
  for (const channel of channels) {
    const key = getChannelCategory(channel, t).key;
    const members = byCategory.get(key);
    if (members) {
      members.push(channel);
    } else {
      byCategory.set(key, [channel]);
    }
  }

  const items: QuotaDisplayItem[] = [];
  for (const cat of categoryList) {
    const members = byCategory.get(cat.key) ?? [];
    if (members.length > 1) {
      items.push({ kind: 'header', cat });
    }
    for (const channel of members) {
      items.push({ kind: 'row', channel });
    }
  }
  return items;
}

export function QuotaBadges({ isRefreshing, onRefresh }: { isRefreshing: boolean; onRefresh: () => void }) {
  const { t } = useTranslation();
  const { channels, isLoading, isError, error } = useProviderQuotaStatuses();
  const { data: routingSettings } = useQuotaRoutingSettings();
  const [selectedCategory, setSelectedCategory] = useState<string>('all');
  const [grouped, setGrouped] = useState(() => readStoredBoolean(QUOTA_GROUPED_STORAGE_KEY, true));
  const [sortMode, setSortMode] = useState<QuotaSortMode>(() => readStoredSortMode(QUOTA_SORT_MODE_STORAGE_KEY));

  useEffect(() => {
    writeStoredPreference(QUOTA_GROUPED_STORAGE_KEY, String(grouped));
  }, [grouped]);

  useEffect(() => {
    writeStoredPreference(QUOTA_SORT_MODE_STORAGE_KEY, sortMode);
  }, [sortMode]);

  const dedupedChannels = useMemo(
    () =>
      channels.reduce((acc: ProviderQuotaChannel[], channel: ProviderQuotaChannel) => {
        if (channel.type === 'nanogpt_responses') {
          const existing = acc.find((c) => c.type === 'nanogpt');
          if (!existing) {
            acc.push(channel);
          }
        } else if (isOpenaiType(channel.type) && channel.providerType) {
          const existing = acc.find((c) => isOpenaiType(c.type) && c.providerType === channel.providerType);
          if (!existing) {
            acc.push(channel);
          }
        } else if (channel.accountKey) {
          // Channels sharing one ZenMux account (same non-empty accountKey) collapse
          // into a single row: the first channel carries the shared quota, later
          // members only contribute their names to the shared-account note. The
          // representative is a shallow copy so the parsed query data stays untouched.
          const existing = acc.find((c) => c.accountKey === channel.accountKey);
          if (existing) {
            existing.sharedAccountNames = [...(existing.sharedAccountNames ?? [existing.name]), channel.name];
          } else {
            acc.push({ ...channel, sharedAccountNames: [channel.name] });
          }
        } else {
          acc.push(channel);
        }
        return acc;
      }, [] as ProviderQuotaChannel[]),
    [channels]
  );

  const sortedChannels = useMemo(() => sortQuotaChannels(dedupedChannels, sortMode, t), [dedupedChannels, sortMode, t]);

  const categories = useMemo(() => {
    const categoryCounts = sortedChannels.reduce(
      (acc, ch) => {
        const cat = getChannelCategory(ch, t);
        acc[cat.key] = (acc[cat.key] || 0) + 1;
        return acc;
      },
      {} as Record<string, number>
    );

    return Array.from(
      new Map(
        sortedChannels.map((ch) => {
          const cat = getChannelCategory(ch, t);
          return [cat.key, { key: cat.key, label: cat.label, count: categoryCounts[cat.key] }];
        })
      ).values()
    );
  }, [sortedChannels, t]);

  const activeCategory = resolveActiveQuotaCategory(grouped, sortedChannels.length, selectedCategory, categories);

  const groupedChannels = useMemo(
    () => (activeCategory === 'all' ? sortedChannels : sortedChannels.filter((ch) => getChannelCategory(ch, t).key === activeCategory)),
    [activeCategory, sortedChannels, t]
  );
  const displayItems = useMemo(
    () =>
      grouped
        ? buildQuotaDisplayItems(groupedChannels, categories, activeCategory, t)
        : groupedChannels.map((channel) => ({ kind: 'row' as const, channel })),
    [grouped, groupedChannels, categories, activeCategory, t]
  );
  const effectiveModeByChannel = useMemo(
    () => buildEffectiveModeByChannel(channels, dedupedChannels, routingSettings?.defaultMode),
    [channels, dedupedChannels, routingSettings?.defaultMode]
  );

  if (!isLoading && !isError && channels.length === 0) return null;
  const renderContent = () => {
    if (isLoading) {
      return (
        <div className='text-muted-foreground flex items-center gap-2 px-1 py-3 text-sm'>
          <Loader2 className='h-4 w-4 animate-spin' />
          <span>{t('system.providerQuota.loading')}</span>
        </div>
      );
    }

    if (isError) {
      return (
        <div className='rounded bg-red-500/10 p-2 text-xs break-words text-red-500'>
          <span className='font-medium'>{t('system.providerQuota.error')}:</span>{' '}
          {error instanceof Error ? error.message : t('quota.label.unavailable')}
        </div>
      );
    }

    return (
      <div
        className={`max-h-[60vh] overflow-y-auto pr-1 pl-1 ${sortedChannels.length > WIDE_QUOTA_POPOVER_CHANNEL_COUNT ? 'grid grid-cols-1 gap-x-4 sm:grid-cols-2' : ''}`}
      >
        {displayItems.map((item) =>
          item.kind === 'header' ? (
            <div key={`header-${item.cat.key}`} className='col-span-full flex items-center gap-2 pt-3 pb-1 first:pt-1'>
              <span className='text-muted-foreground/80 text-[11px] font-semibold tracking-wider uppercase'>{item.cat.label}</span>
              <span className='bg-muted/70 py-0.2 text-muted-foreground/70 rounded-full px-1.5 text-[10px] font-medium'>
                {item.cat.count}
              </span>
              <div className='bg-border/40 h-[1px] flex-1' />
            </div>
          ) : (
            // Deliberately unmemoized: rows derive reset countdowns and
            // elapsed-time markers from Date.now(), and React Query's
            // structural sharing keeps channel objects identical across
            // unchanged polls — memoizing here froze those clocks.
            <QuotaRow
              key={item.channel.id}
              channel={item.channel}
              effectiveMode={effectiveModeByChannel.get(item.channel.id) ?? null}
              fullWidth={item.channel.quotaStatus.apiKeyQuotas.length > 1}
            />
          )
        )}
      </div>
    );
  };

  return (
    <Popover>
      <PopoverTrigger asChild>
        <button type='button' className='hover:bg-muted relative rounded-md p-2 transition-colors'>
          <QuotaBadgeTrigger channels={sortedChannels} isLoading={isLoading} isError={isError} />
        </button>
      </PopoverTrigger>
      <PopoverContent
        className={
          !isLoading && !isError && sortedChannels.length > WIDE_QUOTA_POPOVER_CHANNEL_COUNT
            ? 'w-[640px] max-w-[calc(100vw-2rem)]'
            : 'w-80 max-w-[calc(100vw-2rem)]'
        }
        align='end'
      >
        <div className='space-y-1.5'>
          <div className='flex items-center justify-between'>
            <div className='text-muted-foreground text-xs font-medium tracking-wide uppercase'>{t('system.providerQuota.title')}</div>
            <div className='flex items-center gap-1.5'>
              {sortedChannels.length > WIDE_QUOTA_POPOVER_CHANNEL_COUNT && (
                // Same wide-popover gate as the pill strip: grouping only
                // matters once the list is big enough to scan, and the narrow
                // header stays uncluttered.
                <label className='text-muted-foreground flex cursor-pointer items-center gap-1.5 text-xs select-none'>
                  <Checkbox className='size-3.5' checked={grouped} onCheckedChange={(checked) => setGrouped(checked === true)} />
                  <span>{t('system.providerQuota.grouped')}</span>
                </label>
              )}
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <button
                    type='button'
                    className='text-muted-foreground hover:bg-muted flex items-center gap-1 rounded-md px-1.5 py-1 text-xs transition-colors'
                    aria-label={t('system.providerQuota.sort.label')}
                  >
                    <ArrowUpDown className='h-3.5 w-3.5' />
                    <span>{t(getQuotaSortLabelKey(sortMode))}</span>
                  </button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align='end' className='min-w-40'>
                  <DropdownMenuRadioGroup value={sortMode} onValueChange={(value) => setSortMode(value as typeof sortMode)}>
                    <DropdownMenuRadioItem value='preferred'>{t('system.providerQuota.sort.channelList')}</DropdownMenuRadioItem>
                    <DropdownMenuRadioItem value='alphabetical'>{t('system.providerQuota.sort.alphabetical')}</DropdownMenuRadioItem>
                    <DropdownMenuRadioItem value='created'>{t('system.providerQuota.sort.created')}</DropdownMenuRadioItem>
                  </DropdownMenuRadioGroup>
                </DropdownMenuContent>
              </DropdownMenu>
              <button
                onClick={onRefresh}
                disabled={isRefreshing || isLoading}
                className='text-muted-foreground hover:text-foreground transition-colors disabled:opacity-50'
                aria-label={t('system.providerQuota.refresh.label')}
              >
                {isRefreshing ? <Loader2 className='h-4 w-4 animate-spin' /> : <RefreshCw className='h-4 w-4' />}
              </button>
            </div>
          </div>

          {grouped && !isLoading && !isError && sortedChannels.length > WIDE_QUOTA_POPOVER_CHANNEL_COUNT && (
            // Pills as their own single scrollable line below the header —
            // nothing competes with the title row, and the line can never
            // wrap into the multi-row strip that ate the popover before.
            // Ungrouped view drops them with the section headers.
            <div className='flex items-center gap-1 overflow-x-auto pb-1.5'>
              <button
                type='button'
                aria-pressed={activeCategory === 'all'}
                onClick={() => setSelectedCategory('all')}
                className={`shrink-0 rounded-full px-2 py-0.5 text-[11px] font-medium whitespace-nowrap transition-colors ${
                  activeCategory === 'all'
                    ? 'bg-primary text-primary-foreground'
                    : 'bg-muted/70 text-muted-foreground hover:bg-muted hover:text-foreground'
                }`}
              >
                {t('common.all')} ({sortedChannels.length})
              </button>
              {categories.map((cat) => (
                <button
                  key={cat.key}
                  type='button'
                  aria-pressed={activeCategory === cat.key}
                  onClick={() => setSelectedCategory(cat.key)}
                  className={`shrink-0 rounded-full px-2 py-0.5 text-[11px] font-medium whitespace-nowrap transition-colors ${
                    activeCategory === cat.key
                      ? 'bg-primary text-primary-foreground'
                      : 'bg-muted/70 text-muted-foreground hover:bg-muted hover:text-foreground'
                  }`}
                >
                  {cat.label} ({cat.count})
                </button>
              ))}
            </div>
          )}

          {renderContent()}
        </div>
      </PopoverContent>
    </Popover>
  );
}
