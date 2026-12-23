import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import ts from 'typescript';

const source = readFileSync(join(import.meta.dirname, 'vercel-quota.ts'), 'utf8');
const { outputText } = ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2023 },
});
const {
  isVercelChannelType,
  formatVercelUSD,
  vercelKeyCaption,
  vercelBarPercent,
  vercelAccountCreditsUSD,
  vercelAccountBatteryPercent,
  summarizeVercelChannel,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`);

test('recognizes the single Vercel channel type', () => {
  assert.equal(isVercelChannelType('vercel'), true);
  assert.equal(isVercelChannelType('vercel_responses'), false);
  assert.equal(isVercelChannelType('vercel_anthropic'), false);
  assert.equal(isVercelChannelType('openai'), false);
  assert.equal(isVercelChannelType('cline'), false);
});

test('extracts Vercel key scope, budget_group, Token Pass tier, softBlock, credits fallback, and unavailable reason', () => {
  const stdCaption = vercelKeyCaption({
    key_scope: 'standard',
    budget_group: 'vteam_abc123',
    has_token_pass: true,
    soft_blocked: true,
    status_basis: 'mixed_pool_pass_exhausted',
    token_pass: { tier: 'token_pass', window: { state: 'active' } },
  });
  assert.equal(stdCaption.keyScope, 'standard');
  assert.equal(stdCaption.budgetGroup, 'vteam_abc123');
  assert.equal(stdCaption.hasTokenPass, true);
  assert.equal(stdCaption.tokenPassTier, 'token_pass');
  assert.equal(stdCaption.creditsFallback, true);
  assert.equal(stdCaption.softBlocked, true);
  assert.equal(stdCaption.windowInactive, false);
  assert.equal(stdCaption.unavailableReason, undefined);

  const plusCaption = vercelKeyCaption({
    key_scope: 'standard',
    has_token_pass: true,
    token_pass: { tier: 'token_pass_plus', granted: '20', remaining: '18' },
  });
  assert.equal(plusCaption.tokenPassTier, 'token_pass_plus');

  const scopedCaption = vercelKeyCaption({
    key_scope: 'token_pass_only',
    has_token_pass: true,
    token_pass: { window: { state: 'inactive' } },
  });
  assert.equal(scopedCaption.keyScope, 'token_pass_only');
  assert.equal(scopedCaption.tokenPassTier, 'token_pass');
  assert.equal(scopedCaption.windowInactive, true);
  assert.equal(scopedCaption.softBlocked, false);

  const unverified = vercelKeyCaption({
    key_scope: 'standard',
    has_token_pass: false,
    availability_status: 'unavailable',
    availability_reason: 'customer_verification_required',
  });
  assert.equal(unverified.unavailableReason, 'customer_verification_required');
  assert.equal(unverified.tokenPassTier, undefined);
});

test('hides spendable AI Gateway Credits on Token Pass-scoped keys and caps fallback battery at 94%', () => {
  assert.equal(
    vercelAccountCreditsUSD({
      quotaData: { key_scope: 'token_pass_only', credits_balance: '5.00' },
      balances: [{ currency: 'USD', total: 5 }],
    }),
    undefined
  );
  assert.equal(
    vercelAccountCreditsUSD({
      quotaData: { key_scope: 'standard', credits_balance: '4.95' },
      balances: [{ currency: 'USD', total: 4.95 }],
    }),
    4.95
  );

  assert.equal(vercelBarPercent(0.25, 1, 0.25), 25);
  assert.equal(
    vercelAccountBatteryPercent({
      status: 'warning',
      quotaData: { key_scope: 'standard', has_token_pass: true, status_basis: 'mixed_pool_pass_exhausted' },
      balances: [{ currency: 'USD', total: 4.5 }],
      limits: [{ type: 'token', window: '5h', usageRatio: 0.999, periodCost: 1.05, periodQuota: 1.0 }],
    }),
    94
  );
  assert.equal(
    vercelAccountBatteryPercent({
      status: 'available',
      quotaData: { key_scope: 'standard', has_token_pass: false },
      balances: [{ currency: 'USD', total: 5 }],
      limits: [],
    }),
    0
  );
});

test('summarizeVercelChannel deduplicates same-team keys, applies 1:2 capacity weighting across Pass and Plus, and emits per-tier subtotals', () => {
  const sameTeamLimitsA = [
    { type: 'token', window: '5h', usageRatio: 1, periodCost: 1, periodQuota: 1, nextResetAt: '2099-01-01T05:00:00Z' },
    { type: 'token', window: 'monthly', usageRatio: 1, periodCost: 5, periodQuota: 5, nextResetAt: '2099-02-01T00:00:00Z' },
  ];

  // Two distinct Token Pass teams (both exhausted $5/$5 => $10/$10) + two distinct Token Pass Plus teams (both $0/$20 => $0/$40)
  // Real capacity used: (10 * 1.0 + 0 * 0.5) / (10 * 1.0 + 40 * 0.5) = 10 / 30 = 33.33%
  const summary = summarizeVercelChannel([
    {
      status: 'exhausted',
      quotaData: { key_scope: 'token_pass_only', budget_group: 'vteam_pass_1', has_token_pass: true, token_pass: { tier: 'token_pass' } },
      limits: sameTeamLimitsA,
      balances: [],
    },
    {
      status: 'warning',
      quotaData: { key_scope: 'standard', budget_group: 'vteam_pass_1', has_token_pass: true, token_pass: { tier: 'token_pass' } },
      limits: sameTeamLimitsA,
      balances: [{ currency: 'USD', total: 4.99 }],
    },
    {
      status: 'exhausted',
      quotaData: { key_scope: 'token_pass_only', budget_group: 'vteam_pass_2', has_token_pass: true, token_pass: { tier: 'token_pass' } },
      limits: sameTeamLimitsA,
      balances: [],
    },
    {
      status: 'available',
      quotaData: { key_scope: 'standard', budget_group: 'vteam_plus_1', has_token_pass: true, token_pass: { tier: 'token_pass_plus' } },
      limits: [{ type: 'token', window: 'monthly', usageRatio: 0, periodCost: 0, periodQuota: 20, nextResetAt: '2099-01-15T00:00:00Z' }],
      balances: [{ currency: 'USD', total: 10 }],
    },
    {
      status: 'available',
      quotaData: { key_scope: 'standard', budget_group: 'vteam_plus_2', has_token_pass: true, token_pass: { tier: 'token_pass_plus' } },
      limits: [{ type: 'token', window: 'monthly', usageRatio: 0, periodCost: 0, periodQuota: 20, nextResetAt: '2099-01-20T00:00:00Z' }],
      balances: [{ currency: 'USD', total: 5 }],
    },
  ]);

  assert.equal(summary.windows.length, 2);
  // 5h window: 2 distinct Token Pass teams ($1/$1 + $1/$1 = $2/$2)
  assert.equal(summary.windows[0].window, '5h');
  assert.equal(summary.windows[0].usedUSD, 2);
  assert.equal(summary.windows[0].capUSD, 2);
  assert.equal(summary.windows[0].mixedTiers, undefined);

  // Monthly window: 1:2 capacity-weighted 10 / 30 = 33.333...%, split into pass ($10/$10) and plus ($0/$40)
  assert.equal(summary.windows[1].window, 'monthly');
  assert.equal(summary.windows[1].usedUSD, undefined);
  assert.equal(summary.windows[1].capUSD, undefined);
  assert.deepEqual(summary.windows[1].mixedTiers, {
    pass: { usedUSD: 10, capUSD: 10 },
    plus: { usedUSD: 0, capUSD: 40 },
  });
  assert.ok(Math.abs(summary.windows[1].percent - 100 / 3) < 1e-9);
  assert.equal(summary.windows[1].nextResetAt, '2099-01-15T00:00:00Z');

  // Credits: vteam_pass_1 ($4.99) + vteam_plus_1 ($10) + vteam_plus_2 ($5) = $19.99
  assert.ok(Math.abs((summary.creditsUSD ?? 0) - 19.99) < 1e-9);

  // Homogeneous Plus-only teams keep a single combined USD total ($5.00 / $40.00 = 12.5%)
  const homogeneousPlus = summarizeVercelChannel([
    {
      status: 'available',
      quotaData: { key_scope: 'standard', budget_group: 'vteam_plus_1', has_token_pass: true, token_pass: { tier: 'token_pass_plus' } },
      limits: [{ type: 'token', window: 'monthly', usageRatio: 0.25, periodCost: 5, periodQuota: 20, nextResetAt: '2099-01-15T00:00:00Z' }],
      balances: [],
    },
    {
      status: 'available',
      quotaData: { key_scope: 'standard', budget_group: 'vteam_plus_2', has_token_pass: true, token_pass: { tier: 'token_pass_plus' } },
      limits: [{ type: 'token', window: 'monthly', usageRatio: 0, periodCost: 0, periodQuota: 20, nextResetAt: '2099-01-20T00:00:00Z' }],
      balances: [],
    },
  ]);
  assert.equal(homogeneousPlus.windows[0].mixedTiers, undefined);
  assert.equal(homogeneousPlus.windows[0].usedUSD, 5);
  assert.equal(homogeneousPlus.windows[0].capUSD, 40);
  assert.equal(homogeneousPlus.windows[0].percent, 12.5);

  // Partial budget_group: deduplicates known same-team keys first before fallback averaging,
  // excludes soft-blocked credits, and ignores exhausted zero-credit ungrouped keys.
  const partialGroup = summarizeVercelChannel([
    {
      status: 'available',
      quotaData: { key_scope: 'standard', budget_group: 'vteam_same', has_token_pass: true, token_pass: { tier: 'token_pass' } },
      limits: [{ type: 'token', window: 'monthly', usageRatio: 0.6, periodCost: 3, periodQuota: 5 }],
      balances: [{ currency: 'USD', total: 8 }],
    },
    {
      status: 'available',
      quotaData: { key_scope: 'token_pass_only', budget_group: 'vteam_same', has_token_pass: true, token_pass: { tier: 'token_pass' } },
      limits: [{ type: 'token', window: 'monthly', usageRatio: 0.6, periodCost: 3, periodQuota: 5 }],
      balances: [],
    },
    {
      status: 'available',
      quotaData: { key_scope: 'standard', has_token_pass: true, token_pass: { tier: 'token_pass' } },
      limits: [{ type: 'token', window: 'monthly', usageRatio: 0.2, periodCost: 1, periodQuota: 5 }],
      balances: [{ currency: 'USD', total: 0 }],
    },
    {
      status: 'available',
      quotaData: { key_scope: 'unknown', has_token_pass: true, credits_balance: '12.50', token_pass: { tier: 'token_pass' } },
      limits: [],
      balances: [],
    },
    {
      status: 'exhausted',
      quotaDisabled: true,
      quotaData: { key_scope: 'standard', has_token_pass: false },
      limits: [],
      balances: [{ currency: 'USD', total: 0 }],
    },
    {
      status: 'exhausted',
      quotaData: { key_scope: 'standard', budget_group: 'vteam_blocked', soft_blocked: true, has_token_pass: false },
      limits: [],
      balances: [{ currency: 'USD', total: 50 }],
    },
  ]);
  // vteam_same deduplicated once (60%) + ungrouped key (20%) => (60 + 20) / 2 = 40%
  assert.equal(partialGroup.windows[0].percent, 40);
  assert.equal(partialGroup.windows[0].keyCount, 3);
  assert.equal(partialGroup.creditsUSD, 8);
  assert.equal(partialGroup.hasMultipleCreditKeysWithoutGroup, false);
  assert.equal(
    vercelAccountCreditsUSD({
      quotaData: { key_scope: 'unknown', has_token_pass: true, credits_balance: '12.50' },
      balances: [],
    }),
    undefined,
    'unknown key_scope on a Token Pass team must not leak raw credits_balance as spendable Credits'
  );

  // Same-team deduplication compares normalized percentages rather than mixing USD with percent,
  // and prefers complete USD data over percent-only snapshots at equal usage.
  const mixedUnitsSameTeam = summarizeVercelChannel([
    {
      status: 'available',
      quotaData: { key_scope: 'standard', budget_group: 'vteam_units', has_token_pass: true, token_pass: { tier: 'token_pass' } },
      limits: [{ type: 'token', window: 'monthly', usageRatio: 0.4, periodCost: 2, periodQuota: 5 }],
      balances: [],
    },
    {
      status: 'available',
      quotaData: { key_scope: 'token_pass_only', budget_group: 'vteam_units', has_token_pass: true, token_pass: { tier: 'token_pass' } },
      limits: [{ type: 'token', window: 'monthly', usageRatio: 0.3 }],
      balances: [],
    },
  ]);
  assert.equal(mixedUnitsSameTeam.windows[0].percent, 40);
  assert.equal(mixedUnitsSameTeam.windows[0].usedUSD, 2);
  assert.equal(mixedUnitsSameTeam.windows[0].capUSD, 5);

  // Small non-zero USD balances use adaptive precision instead of rounding down to $0.00.
  const mockT = (_key, opts) =>
    new Intl.NumberFormat(opts.locale, {
      style: 'currency',
      currency: opts.currency,
      minimumFractionDigits: opts.minimumFractionDigits,
      maximumFractionDigits: opts.maximumFractionDigits,
    }).format(opts.val);
  assert.equal(formatVercelUSD(mockT, 'en', 0), '$0.00');
  assert.equal(formatVercelUSD(mockT, 'en', 5), '$5.00');
  assert.equal(formatVercelUSD(mockT, 'en', 0.004), '$0.004');
  assert.equal(formatVercelUSD(mockT, 'en', 0.00004), '<$0.0001');
});
