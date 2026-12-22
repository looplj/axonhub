import type { QuotaRoutingMode } from '@/features/system/data/system';
import { parseQuotaLimits, type ProviderQuotaChannel, type ProviderQuotaLimit } from '@/features/system/data/quotas';
import type { Channel } from '../data/schema';

export const quotaRoutingLabels = {
  exhausted: { key: 'quota.status.remove_on_exhausted', color: 'red' },
  backpressure: { key: 'quota.status.backpressure', color: 'amber' },
  ignore_quota: { key: 'quota.status.ignore_quota', color: 'blue' },
  FALLBACK_ONLY: { key: 'quota.codex.routing.FALLBACK_ONLY', color: 'blue' },
  CONTINUATION_ONLY: { key: 'quota.codex.routing.CONTINUATION_ONLY', color: 'blue' },
  ALWAYS: { key: 'quota.codex.routing.ALWAYS', color: 'blue' },
} as const;

export type ChannelQuotaRoutingIndicator = keyof typeof quotaRoutingLabels;
type RoutingChannel = Pick<Channel, 'type' | 'providerQuotaStatus' | 'settings'> | ProviderQuotaChannel;

export function isCodexPlanExhausted(channel: Pick<Channel, 'type' | 'providerQuotaStatus'>): boolean {
  return channel.type === 'codex' && channel.providerQuotaStatus?.status === 'exhausted';
}

export function getChannelQuotaRoutingIndicator(
  channel: RoutingChannel,
  globalDefaultMode?: QuotaRoutingMode,
  effectiveModeOverride?: QuotaRoutingMode | null
): ChannelQuotaRoutingIndicator | undefined {
  const { settings, quota, limits } =
    'quotaStatus' in channel
      ? { settings: channel, quota: channel.quotaStatus, limits: channel.quotaStatus.limits }
      : { settings: channel.settings, quota: channel.providerQuotaStatus, limits: undefined };
  const channelMode = settings?.quotaRoutingMode;
  const effectiveMode = effectiveModeOverride ?? (channelMode && channelMode !== 'INHERIT' ? channelMode : globalDefaultMode);
  if (channel.type === 'codex' && quota?.status === 'exhausted') {
    if (!effectiveMode) return undefined;
    if (effectiveMode === 'IGNORE_QUOTA') return 'ignore_quota';
    // A stale or rounded balance does not authorize credit routing. Only
    // the server can verify the amount and grant a time-limited observation.
    const policy = settings?.codexCreditPolicy;
    const data: Record<string, unknown> = quota.quotaData;
    const deadline = data?._codex_credits_valid_until;
    if (!policy || policy === 'DISABLED' || data?.error_code || data?.error) return 'exhausted';
    return typeof deadline === 'string' && Date.parse(deadline) > Date.now() ? policy : 'exhausted';
  }
  if (effectiveMode === 'IGNORE_QUOTA') return undefined;

  if (quota?.status === 'exhausted') return 'exhausted';

  if (effectiveMode === 'BACKPRESSURE' && hasQuotaWindowPressure(limits ?? parseQuotaLimits(quota?.quotaData))) return 'backpressure';

  return undefined;
}

function hasQuotaWindowPressure(limits: readonly ProviderQuotaLimit[]): boolean {
  const now = Date.now();
  return limits.some((limit) => {
    if (limit.window === 'pay_as_you_go' || limit.window === 'credits' || limit.status === 'exhausted' || !limit.periodStart || !limit.nextResetAt) {
      return false;
    }

    const periodStart = Date.parse(limit.periodStart);
    const nextResetAt = Date.parse(limit.nextResetAt);
    if (!Number.isFinite(periodStart) || !Number.isFinite(nextResetAt) || periodStart >= now || nextResetAt <= now || nextResetAt <= periodStart) {
      return false;
    }

    const elapsedRatio = (now - periodStart) / (nextResetAt - periodStart);
    return limit.usageRatio > elapsedRatio;
  });
}
