// 职责: 把 Mistral 逐 key 额度加成按币种条，并映射类型/套餐标签。
// 关联文件:
//   frontend/src/components/quota-badges.tsx
// 注意事项:
//   不同币种不能相加，每个 ISO 币种一条独立的条；没有币种的 key 不参与汇总。
//   同一工作区同一渠道额度池的多个 key（相同 budget_group）共享同一月度预算，只计一次。
//   PAYG 用量可以超过额度，percent 不做 100 封顶，封顶只发生在进度条填充处。
//   本文件必须保持无导入，单测直接用 node 加载它。

export type MistralKind = 'vibe' | 'studio' | 'codestral';
export type MistralBudgetPool = 'vibe' | 'studio';
export type MistralPlan = 'free' | 'pro' | 'student' | 'team' | 'codestral_free' | 'codestral_enterprise' | string;

export function isMistralChannelType(type: string): type is 'mistral_studio' | 'mistral_vibe' {
  return type === 'mistral_studio' || type === 'mistral_vibe';
}

export function mistralChannelBudgetPool(type?: string): MistralBudgetPool | undefined {
  if (type === 'mistral_vibe') return 'vibe';
  if (type === 'mistral_studio') return 'studio';
  return undefined;
}

export function mistralAccountBudgetPool(
  raw: { budget_pool?: unknown } | undefined,
  channelType?: string
): MistralBudgetPool | undefined {
  const pool = typeof raw?.budget_pool === 'string' ? raw.budget_pool.toLowerCase() : '';
  if (pool === 'vibe' || pool === 'studio') return pool;
  return mistralChannelBudgetPool(channelType);
}

export function mistralKeyCaption(raw: { plan_type?: string; plan_name?: string; payg?: boolean; codestral_plan?: string }): {
  kind: MistralKind | undefined;
  plan: MistralPlan | undefined;
  payg: boolean;
} {
  const type = (raw.plan_type ?? '').toUpperCase();
  let kind: MistralKind | undefined;
  if (type === 'CHAT') kind = 'vibe';
  else if (type === 'API') kind = 'studio';
  else if (type === 'MISTRAL_CODE') kind = 'codestral';

  let plan: MistralPlan | undefined;
  if (kind === 'codestral') {
    const code = (raw.codestral_plan ?? raw.plan_name ?? '').toUpperCase();
    plan = code === 'E' ? 'codestral_enterprise' : code === 'F' ? 'codestral_free' : code || undefined;
  } else {
    switch ((raw.plan_name ?? '').toUpperCase()) {
      case 'FREE':
        plan = 'free';
        break;
      case 'INDIVIDUAL':
        plan = 'pro';
        break;
      case 'EDU':
        plan = 'student';
        break;
      case 'TEAM':
        plan = 'team';
        break;
      default:
        plan = raw.plan_name || undefined;
    }
  }

  return { kind, plan, payg: raw.payg === true };
}

export function mistralBarPercent(used: number, cap: number): number {
  if (!(cap > 0) || !Number.isFinite(used)) return 0;
  return (used / cap) * 100;
}

export type MistralCurrencyBar = {
  currency: string;
  used: number;
  cap: number;
  percent: number;
  hasUsableKey: boolean;
  nextResetAt?: string;
  periodStart?: string;
};

function isEarlierResetAt(candidate: string, current?: string): boolean {
  const candidateMs = Date.parse(candidate);
  if (!Number.isFinite(candidateMs)) return false;
  if (!current) return true;
  const currentMs = Date.parse(current);
  if (!Number.isFinite(currentMs)) return true;
  return candidateMs < currentMs;
}

export function sumMistralCurrencyBars(
  accounts: Array<{
    disabled?: boolean;
    quotaDisabled?: boolean;
    errorCode?: string;
    status?: string;
    quotaData?: Record<string, unknown>;
    limits: Array<{ type?: string; periodCost?: number; periodQuota?: number; nextResetAt?: string; periodStart?: string }>;
  }>
): MistralCurrencyBar[] {
  const by = new Map<string, { used: number; cap: number; hasUsableKey: boolean; nextResetAt?: string; periodStart?: string }>();
  const seenGroups = new Set<string>();
  for (const account of accounts) {
    // Manually disabled keys are out of rotation; quota-parked keys still spent their monthly pool allowance.
    if (account.errorCode || (account.disabled && !account.quotaDisabled)) continue;
    const currency = typeof account.quotaData?.currency === 'string' ? account.quotaData.currency : '';
    if (!currency) continue;
    const isUsable = !account.disabled && (account.status === 'available' || account.status === 'warning');
    const budgetGroup = typeof account.quotaData?.budget_group === 'string' ? account.quotaData.budget_group : '';
    const groupKey = budgetGroup ? `${currency}:${budgetGroup}` : '';
    if (groupKey && seenGroups.has(groupKey)) {
      const existing = by.get(currency);
      if (existing && isUsable) existing.hasUsableKey = true;
      continue;
    }
    let contributed = false;
    for (const limit of account.limits) {
      if (limit.type && limit.type !== 'token') continue;
      const cap = limit.periodQuota;
      const used = limit.periodCost;
      if (cap == null || cap <= 0 || used == null || !Number.isFinite(cap) || !Number.isFinite(used)) continue;
      const row = by.get(currency) ?? { used: 0, cap: 0, hasUsableKey: false };
      row.used += used;
      row.cap += cap;
      if (isUsable) row.hasUsableKey = true;
      // The bar's time marker follows the soonest reset among the summed keys.
      if (limit.nextResetAt && isEarlierResetAt(limit.nextResetAt, row.nextResetAt)) {
        row.nextResetAt = limit.nextResetAt;
        row.periodStart = limit.periodStart;
      }
      by.set(currency, row);
      contributed = true;
    }
    if (groupKey && contributed) {
      seenGroups.add(groupKey);
    }
  }
  return [...by.entries()].map(([currency, row]) => ({
    currency,
    used: row.used,
    cap: row.cap,
    percent: mistralBarPercent(row.used, row.cap),
    hasUsableKey: row.hasUsableKey,
    nextResetAt: row.nextResetAt,
    periodStart: row.periodStart,
  }));
}
