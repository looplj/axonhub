// 职责: 解析 Vercel AI Gateway 逐 key 的 Token Pass 窗口、订阅档位、密钥作用域、团队去重分组与 AI Gateway Credits 余额汇总。
// 关联文件:
//   frontend/src/components/quota-badges.tsx
//   frontend/src/features/system/data/quotas.ts
//   frontend/src/locales/en/system.json
//   frontend/src/locales/zh-CN/system.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
// 注意事项:
//   同一团队的多个密钥共享同一 budget_group，汇总 Token Pass 窗口金额与 AI Gateway Credits 余额时每个团队只计一次；缺少 budget_group 的多密钥先对已知团队去重再退化为百分比平均与重置时间。
//   Token Pass 月费账面额度为 5 美元，Token Pass Plus 月费账面额度为 20 美元且无 5 小时窗口，但 Plus 档的实际可用 Token 容量恒为基础档的 2 倍而非 4 倍；跨档位混放汇总月度百分比时 Plus 账面金额乘 0.5 容量系数以实现 1:2 容量加权，账面美元则按两档分别小计。
//   Token Pass 限定密钥不能回退使用 AI Gateway Credits，不得把账户 credits_balance 计入可用积分余额。
//   本文件必须保持无导入，单测直接通过 Node 加载。

export type VercelChannelType = 'vercel';
export type VercelKeyScope = 'standard' | 'token_pass_only';
export type VercelTokenPassTier = 'token_pass' | 'token_pass_plus';

export type VercelKeyCaption = {
  keyScope: VercelKeyScope | undefined;
  budgetGroup: string | undefined;
  hasTokenPass: boolean;
  tokenPassTier: VercelTokenPassTier | undefined;
  creditsFallback: boolean;
  creditsOnlyModels: boolean;
  windowInactive: boolean;
  softBlocked: boolean;
  unavailableReason: string | undefined;
};

export type VercelQuotaLimitLike = {
  type?: string;
  status?: string;
  window?: string;
  usageRatio: number;
  periodCost?: number;
  periodQuota?: number;
  nextResetAt?: string;
  periodStart?: string;
};

export type VercelQuotaAccountLike = {
  disabled?: boolean;
  quotaDisabled?: boolean;
  errorCode?: string;
  status?: string;
  quotaData?: Record<string, unknown>;
  limits: VercelQuotaLimitLike[];
  balances?: Array<{ currency?: string; total: number }>;
};

export type VercelTierSubtotal = {
  usedUSD: number;
  capUSD: number;
};

export type VercelWindowSummary = {
  window: string;
  percent: number;
  usedUSD?: number;
  capUSD?: number;
  mixedTiers?: {
    pass: VercelTierSubtotal;
    plus: VercelTierSubtotal;
  };
  nextResetAt?: string;
  periodStart?: string;
  allInactive: boolean;
  groupCount: number;
  keyCount: number;
};

export type VercelChannelSummary = {
  windows: VercelWindowSummary[];
  creditsUSD?: number;
  hasMultipleCreditKeysWithoutGroup: boolean;
};

// 将 Plus 档 20 美元账面额度折算到与基础档 5 美元相同的 1:2 真实容量基准。
const VERCEL_PASS_CAPACITY_SCALE = 1.0;
const VERCEL_PLUS_CAPACITY_SCALE = 0.5;

export function formatVercelUSD(
  t: (key: string, options?: Record<string, unknown>) => string,
  language: string,
  val: number
): string {
  const safe = Number.isFinite(val) ? val : 0;
  const locale = language.startsWith('zh') ? 'zh-CN' : 'en-US';
  if (safe > 0 && safe < 0.0001) {
    return `<${t('currencies.format', {
      val: 0.0001,
      currency: 'USD',
      locale,
      minimumFractionDigits: 4,
      maximumFractionDigits: 4,
    })}`;
  }
  const maxDigits = safe > 0 && safe < 0.01 ? 4 : 2;
  return t('currencies.format', {
    val: safe,
    currency: 'USD',
    locale,
    minimumFractionDigits: 2,
    maximumFractionDigits: maxDigits,
  });
}

export function isVercelChannelType(type: string): type is VercelChannelType {
  return type === 'vercel';
}

export function vercelWindowLabelKey(window?: string): 'quota.label.vercel.window.5h' | 'quota.label.vercel.window.monthly' | undefined {
  if (window === '5h') return 'quota.label.vercel.window.5h';
  if (window === 'monthly') return 'quota.label.vercel.window.monthly';
  return undefined;
}

export function vercelKeyCaption(raw: Record<string, unknown> | undefined): VercelKeyCaption {
  const scopeRaw = typeof raw?.key_scope === 'string' ? raw.key_scope.toLowerCase() : '';
  const keyScope: VercelKeyScope | undefined =
    scopeRaw === 'token_pass_only' ? 'token_pass_only' : scopeRaw === 'standard' ? 'standard' : undefined;

  const groupRaw = typeof raw?.budget_group === 'string' ? raw.budget_group.trim() : '';
  const budgetGroup = groupRaw !== '' ? groupRaw : undefined;

  const tokenPassObj =
    raw?.token_pass && typeof raw.token_pass === 'object' ? (raw.token_pass as Record<string, unknown>) : undefined;
  const hasTokenPass = raw?.has_token_pass === true || tokenPassObj != null;

  let tokenPassTier: VercelTokenPassTier | undefined;
  if (hasTokenPass) {
    const tierRaw = typeof tokenPassObj?.tier === 'string' ? tokenPassObj.tier.toLowerCase() : '';
    if (tierRaw === 'token_pass_plus') {
      tokenPassTier = 'token_pass_plus';
    } else if (tierRaw === 'token_pass') {
      tokenPassTier = 'token_pass';
    } else if (tokenPassObj && !('window' in tokenPassObj)) {
      // Token Pass Plus omits `window` on /v1/credits (`window: null`), so `tpSummary` omits `window`.
      tokenPassTier = 'token_pass_plus';
    } else if (tokenPassObj && tokenPassObj.window === null) {
      tokenPassTier = 'token_pass_plus';
    } else {
      tokenPassTier = 'token_pass';
    }
  }

  const windowObj =
    tokenPassObj?.window && typeof tokenPassObj.window === 'object'
      ? (tokenPassObj.window as Record<string, unknown>)
      : undefined;
  const windowInactive = windowObj?.state === 'inactive';

  const statusBasis = typeof raw?.status_basis === 'string' ? raw.status_basis : '';
  const creditsFallback = statusBasis === 'mixed_pool_pass_exhausted';
  const creditsOnlyModels = statusBasis === 'credits_only_models';
  const softBlocked = raw?.soft_blocked === true;

  const availabilityStatus = typeof raw?.availability_status === 'string' ? raw.availability_status.toLowerCase() : '';
  const reasonRaw = typeof raw?.availability_reason === 'string' ? raw.availability_reason.trim() : '';
  const unavailableReason = availabilityStatus === 'unavailable' && reasonRaw ? reasonRaw : undefined;

  return {
    keyScope,
    budgetGroup,
    hasTokenPass,
    tokenPassTier,
    creditsFallback,
    creditsOnlyModels,
    windowInactive,
    softBlocked,
    unavailableReason,
  };
}

export function vercelBarPercent(used?: number | null, cap?: number | null, fallbackUsageRatio?: number): number {
  if (cap != null && cap > 0 && used != null && Number.isFinite(used) && Number.isFinite(cap)) {
    return Math.max(0, (used / cap) * 100);
  }
  if (fallbackUsageRatio != null && Number.isFinite(fallbackUsageRatio)) {
    return Math.max(0, fallbackUsageRatio * 100);
  }
  return 0;
}

export function vercelAccountCreditsUSD(account: {
  quotaData?: Record<string, unknown>;
  balances?: Array<{ currency?: string; total: number }>;
}): number | undefined {
  const caption = vercelKeyCaption(account.quotaData);
  if (caption.keyScope === 'token_pass_only' || (caption.hasTokenPass && caption.keyScope !== 'standard')) {
    return undefined;
  }

  for (const balance of account.balances ?? []) {
    const currency = (balance.currency ?? 'USD').trim().toUpperCase();
    if ((!currency || currency === 'USD') && Number.isFinite(balance.total)) {
      return balance.total;
    }
  }

  const rawBalance = account.quotaData?.credits_balance;
  if (typeof rawBalance === 'string' && rawBalance.trim() !== '') {
    const parsed = Number(rawBalance);
    if (Number.isFinite(parsed)) return parsed;
  }
  if (typeof rawBalance === 'number' && Number.isFinite(rawBalance)) {
    return rawBalance;
  }

  return undefined;
}

export function vercelAccountBatteryPercent(account: {
  status?: string;
  quotaData?: Record<string, unknown>;
  limits: Array<{ type?: string; window?: string; usageRatio: number; periodCost?: number; periodQuota?: number }>;
  balances?: Array<{ currency?: string; total: number }>;
}): number | undefined {
  if (account.status === 'unknown') return undefined;
  if (account.status === 'exhausted') return 100;

  const caption = vercelKeyCaption(account.quotaData);
  const windows = account.limits.filter(
    (limit) => (!limit.type || limit.type === 'token') && limit.window !== 'pay_as_you_go' && limit.window !== 'credits'
  );

  if (windows.length === 0) {
    const credits = vercelAccountCreditsUSD(account);
    if (credits !== undefined) {
      return credits > 0 ? 0 : 100;
    }
    return account.status === 'available' || account.status === 'warning' ? 0 : undefined;
  }

  const worst = Math.max(...windows.map((limit) => vercelBarPercent(limit.periodCost, limit.periodQuota, limit.usageRatio)));
  // When Token Pass is exhausted on a Standard key with positive AI Gateway Credits,
  // cap the battery percentage at 94 so the icon displays "low" instead of "empty".
  if (caption.creditsFallback && (vercelAccountCreditsUSD(account) ?? 0) > 0) {
    return Math.min(worst, 94);
  }
  return Math.min(worst, 100);
}

function isEarlierVercelResetAt(candidate: string, current?: string): boolean {
  const candidateMs = Date.parse(candidate);
  if (!Number.isFinite(candidateMs)) return false;
  if (!current) return true;
  const currentMs = Date.parse(current);
  if (!Number.isFinite(currentMs)) return true;
  return candidateMs < currentMs;
}

function resolveAccountTokenPassTier(caption: VercelKeyCaption, limits: VercelQuotaLimitLike[]): VercelTokenPassTier {
  if (caption.tokenPassTier) {
    return caption.tokenPassTier;
  }
  const has5h = limits.some((l) => l.window === '5h');
  if (has5h) {
    return 'token_pass';
  }
  // When an older snapshot lacks `token_pass` metadata in RawData, fall back to nominal cap heuristic (> $10 => Plus).
  const monthly = limits.find((l) => l.window === 'monthly');
  if (monthly?.periodQuota != null && monthly.periodQuota > 10) {
    return 'token_pass_plus';
  }
  return 'token_pass';
}

export function summarizeVercelChannel(accounts: VercelQuotaAccountLike[]): VercelChannelSummary {
  type WindowCandidate = {
    accountDisabled: boolean;
    accountStatus?: string;
    budgetGroup: string;
    tier: VercelTokenPassTier;
    windowInactive: boolean;
    hasMoney: boolean;
    percent: number;
    limit: VercelQuotaLimitLike;
  };

  type CreditCandidate = {
    budgetGroup: string;
    credits: number;
  };

  const preferredOrder = ['5h', 'monthly'];
  const byWindow = new Map<string, WindowCandidate[]>();
  const spendableCreditEntries: CreditCandidate[] = [];
  const unavailableZeroCreditEntries: CreditCandidate[] = [];

  for (const account of accounts) {
    // Manually disabled keys are out of rotation; quota-parked keys still reflect team pool consumption.
    if (account.errorCode || (account.disabled && !account.quotaDisabled)) continue;

    const caption = vercelKeyCaption(account.quotaData);
    const budgetGroup = caption.budgetGroup ?? '';
    const tier = resolveAccountTokenPassTier(caption, account.limits);

    for (const limit of account.limits) {
      if (
        (limit.type && limit.type !== 'token') ||
        !limit.window ||
        limit.window === 'pay_as_you_go' ||
        limit.window === 'credits' ||
        limit.status === 'unknown'
      ) {
        continue;
      }

      const hasMoney =
        limit.periodCost != null &&
        limit.periodQuota != null &&
        Number.isFinite(limit.periodCost) &&
        Number.isFinite(limit.periodQuota) &&
        limit.periodQuota > 0;
      const percent = vercelBarPercent(limit.periodCost, limit.periodQuota, limit.usageRatio);
      const windowInactive = limit.window === '5h' && caption.windowInactive && !limit.nextResetAt;

      if (!byWindow.has(limit.window)) byWindow.set(limit.window, []);
      byWindow.get(limit.window)!.push({
        accountDisabled: Boolean(account.disabled),
        accountStatus: account.status,
        budgetGroup,
        tier,
        windowInactive,
        hasMoney,
        percent,
        limit,
      });
    }

    const credits = vercelAccountCreditsUSD(account);
    if (credits !== undefined) {
      const isUnavailable =
        (typeof account.quotaData?.availability_status === 'string' &&
          account.quotaData.availability_status.toLowerCase() === 'unavailable') ||
        caption.softBlocked ||
        Boolean(caption.unavailableReason);
      if (!isUnavailable) {
        spendableCreditEntries.push({ budgetGroup, credits });
      } else if (credits === 0) {
        unavailableZeroCreditEntries.push({ budgetGroup, credits: 0 });
      }
    }
  }

  const deduplicateCandidates = (items: WindowCandidate[]): WindowCandidate[] => {
    const byGroup = new Map<string, WindowCandidate>();
    items.forEach((candidate, idx) => {
      const key = candidate.budgetGroup || `__ungrouped_${idx}__`;
      const existing = byGroup.get(key);
      if (!existing) {
        byGroup.set(key, candidate);
        return;
      }
      const percentDiff = candidate.percent - existing.percent;
      if (
        percentDiff > 1e-9 ||
        (Math.abs(percentDiff) <= 1e-9 && candidate.hasMoney && !existing.hasMoney) ||
        (Math.abs(percentDiff) <= 1e-9 &&
          candidate.hasMoney === existing.hasMoney &&
          candidate.limit.nextResetAt &&
          !existing.limit.nextResetAt)
      ) {
        byGroup.set(key, candidate);
      }
    });
    return [...byGroup.values()];
  };

  const weightedVercelPercent = (items: WindowCandidate[], window: string): number => {
    const weighted = items.reduce(
      (acc, item) => {
        const weight = window === 'monthly' && item.tier === 'token_pass_plus' ? 2 : 1;
        return { sum: acc.sum + Math.min(100, item.percent) * weight, weight: acc.weight + weight };
      },
      { sum: 0, weight: 0 }
    );
    return weighted.weight > 0 ? weighted.sum / weighted.weight : 0;
  };

  const windows: VercelWindowSummary[] = [...byWindow.entries()]
    .sort(([a], [b]) => {
      const idxA = preferredOrder.indexOf(a);
      const idxB = preferredOrder.indexOf(b);
      return (idxA === -1 ? 99 : idxA) - (idxB === -1 ? 99 : idxB);
    })
    .map(([window, candidates]) => {
      const canDeduplicate = candidates.length === 1 || candidates.every((c) => c.budgetGroup !== '');
      const reps = deduplicateCandidates(candidates);

      if (canDeduplicate) {
        const allHaveMoney = reps.every((r) => r.hasMoney);
        let usedUSD: number | undefined;
        let capUSD: number | undefined;
        let mixedTiers: { pass: VercelTierSubtotal; plus: VercelTierSubtotal } | undefined;
        let percent: number;

        if (allHaveMoney && window === 'monthly') {
          let passUsed = 0;
          let passCap = 0;
          let plusUsed = 0;
          let plusCap = 0;
          for (const rep of reps) {
            if (rep.tier === 'token_pass_plus') {
              plusUsed += rep.limit.periodCost as number;
              plusCap += rep.limit.periodQuota as number;
            } else {
              passUsed += rep.limit.periodCost as number;
              passCap += rep.limit.periodQuota as number;
            }
          }

          const weightedUsed = passUsed * VERCEL_PASS_CAPACITY_SCALE + plusUsed * VERCEL_PLUS_CAPACITY_SCALE;
          const weightedCap = passCap * VERCEL_PASS_CAPACITY_SCALE + plusCap * VERCEL_PLUS_CAPACITY_SCALE;
          percent = vercelBarPercent(weightedUsed, weightedCap);

          if (passCap > 0 && plusCap > 0) {
            mixedTiers = {
              pass: { usedUSD: passUsed, capUSD: passCap },
              plus: { usedUSD: plusUsed, capUSD: plusCap },
            };
          } else {
            usedUSD = passUsed + plusUsed;
            capUSD = passCap + plusCap;
          }
        } else if (allHaveMoney) {
          usedUSD = reps.reduce((sum, r) => sum + (r.limit.periodCost as number), 0);
          capUSD = reps.reduce((sum, r) => sum + (r.limit.periodQuota as number), 0);
          percent = vercelBarPercent(usedUSD, capUSD);
        } else {
          percent = weightedVercelPercent(reps, window);
        }

        let nextResetAt: string | undefined;
        let periodStart: string | undefined;
        for (const rep of reps) {
          if (rep.limit.nextResetAt && isEarlierVercelResetAt(rep.limit.nextResetAt, nextResetAt)) {
            nextResetAt = rep.limit.nextResetAt;
            periodStart = rep.limit.periodStart;
          }
        }

        const allInactive = !nextResetAt && window === '5h' && reps.every((r) => r.windowInactive);

        return {
          window,
          percent,
          usedUSD,
          capUSD,
          mixedTiers,
          nextResetAt,
          periodStart,
          allInactive,
          groupCount: reps.length,
          keyCount: candidates.length,
        };
      }

      const active = reps.filter((c) => !c.accountDisabled && c.accountStatus !== 'exhausted');
      const pool = active.length > 0 ? active : reps;
      const leastUsed = pool.reduce((chosen, c) => (c.percent < chosen.percent ? c : chosen));
      const avgPercent = weightedVercelPercent(pool, window);

      let nextResetAt = leastUsed.limit.nextResetAt;
      let periodStart = leastUsed.limit.periodStart;
      if (!nextResetAt) {
        const withReset = pool.find((c) => c.limit.nextResetAt);
        nextResetAt = withReset?.limit.nextResetAt;
        periodStart = withReset?.limit.periodStart;
      }
      const allInactive = !nextResetAt && window === '5h' && pool.every((c) => c.windowInactive);

      return {
        window,
        percent: avgPercent,
        nextResetAt,
        periodStart,
        allInactive,
        groupCount: pool.length,
        keyCount: candidates.length,
      };
    });

  const hasPositiveCredits = spendableCreditEntries.some((c) => c.credits > 0);
  const filteredSpendableCredits = hasPositiveCredits
    ? spendableCreditEntries.filter((c) => !(c.budgetGroup === '' && c.credits === 0))
    : spendableCreditEntries;
  const creditPool = filteredSpendableCredits.length > 0 ? filteredSpendableCredits : unavailableZeroCreditEntries;
  let creditsUSD: number | undefined;
  let hasMultipleCreditKeysWithoutGroup = false;

  if (creditPool.length === 1 || (creditPool.length > 1 && creditPool.every((c) => c.budgetGroup !== ''))) {
    const byGroup = new Map<string, number>();
    for (const entry of creditPool) {
      const key = entry.budgetGroup || '__single__';
      const existing = byGroup.get(key);
      byGroup.set(key, existing === undefined ? entry.credits : Math.min(existing, entry.credits));
    }
    creditsUSD = [...byGroup.values()].reduce((sum, val) => sum + val, 0);
  } else if (creditPool.length > 1) {
    hasMultipleCreditKeysWithoutGroup = true;
  }

  return {
    windows,
    creditsUSD,
    hasMultipleCreditKeysWithoutGroup,
  };
}
