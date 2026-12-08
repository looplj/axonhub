import assert from 'node:assert/strict';
import test from 'node:test';
import {
  isMistralChannelType,
  mistralAccountBudgetPool,
  mistralChannelBudgetPool,
  mistralKeyCaption,
  sumMistralCurrencyBars,
  mistralBarPercent,
} from './mistral-quota.ts';

test('recognizes mistral_studio and mistral_vibe channel types and resolves their budget pools', () => {
  assert.equal(isMistralChannelType('mistral_studio'), true);
  assert.equal(isMistralChannelType('mistral_vibe'), true);
  assert.equal(isMistralChannelType('mistral'), false);
  assert.equal(isMistralChannelType('openai'), false);

  assert.equal(mistralChannelBudgetPool('mistral_vibe'), 'vibe');
  assert.equal(mistralChannelBudgetPool('mistral_studio'), 'studio');
  assert.equal(mistralChannelBudgetPool('openai'), undefined);

  assert.equal(mistralAccountBudgetPool({ budget_pool: 'vibe' }, 'mistral_studio'), 'vibe');
  assert.equal(mistralAccountBudgetPool({ budget_pool: 'STUDIO' }, 'mistral_vibe'), 'studio');
  assert.equal(mistralAccountBudgetPool({}, 'mistral_vibe'), 'vibe');
  assert.equal(mistralAccountBudgetPool(undefined, 'mistral_studio'), 'studio');
  assert.equal(mistralAccountBudgetPool({}, 'openai'), undefined);
});

test('sums active and quota-parked keys per currency, deduplicates shared budget_group, and skips manually disabled or failed keys', () => {
  const bars = sumMistralCurrencyBars([
    {
      disabled: false,
      status: 'available',
      quotaData: { currency: 'USD', budget_group: 'grp-studio-a' },
      limits: [{ type: 'token', periodCost: 1, periodQuota: 10, nextResetAt: '2026-12-01T00:00:00Z' }],
    },
    {
      disabled: false,
      status: 'available',
      // Second Studio key in the same Mistral workspace shares grp-studio-a and must not double-count.
      quotaData: { currency: 'USD', budget_group: 'grp-studio-a' },
      limits: [{ type: 'token', periodCost: 1, periodQuota: 10, nextResetAt: '2026-12-01T00:00:00Z' }],
    },
    {
      disabled: true,
      quotaDisabled: true,
      status: 'exhausted',
      quotaData: { currency: 'USD', budget_group: 'grp-vibe-a' },
      limits: [{ type: 'token', periodCost: 15, periodQuota: 15, nextResetAt: '2026-11-20T00:00:00Z' }],
    },
    {
      disabled: true,
      quotaDisabled: false,
      status: 'available',
      quotaData: { currency: 'USD' },
      limits: [{ type: 'token', periodCost: 50, periodQuota: 100, nextResetAt: '2026-11-19T00:00:00Z' }],
    },
    {
      disabled: false,
      status: 'available',
      quotaData: { currency: 'EUR' },
      limits: [{ type: 'token', periodCost: 2, periodQuota: 20, nextResetAt: '2026-12-15T00:00:00Z' }],
    },
    { disabled: false, status: 'available', quotaData: { plan_type: 'mistral_code' }, limits: [] },
    { errorCode: 'check_failed', status: 'unknown', quotaData: { currency: 'USD' }, limits: [{ type: 'token', periodCost: 5, periodQuota: 10 }] },
  ]);
  assert.equal(bars.length, 2);
  const usd = bars.find((b) => b.currency === 'USD');
  const eur = bars.find((b) => b.currency === 'EUR');
  assert.equal(usd.used, 16);
  assert.equal(usd.cap, 25);
  assert.equal(usd.hasUsableKey, true);
  assert.equal(usd.nextResetAt, '2026-11-20T00:00:00Z');
  assert.equal(eur.used, 2);
  assert.equal(eur.cap, 20);
  assert.equal(eur.hasUsableKey, true);
});

test('does not poison budget_group dedup when first key has no valid limit and compares resets chronologically', () => {
  const bars = sumMistralCurrencyBars([
    {
      disabled: false,
      status: 'available',
      quotaData: { currency: 'USD', budget_group: 'grp-a' },
      limits: [],
    },
    {
      disabled: false,
      status: 'available',
      quotaData: { currency: 'USD', budget_group: 'grp-a' },
      limits: [{ type: 'token', periodCost: 4, periodQuota: 20, nextResetAt: '2026-12-01T00:00:00Z' }],
    },
    {
      disabled: true,
      quotaDisabled: true,
      status: 'exhausted',
      quotaData: { currency: 'USD', budget_group: 'grp-b' },
      // 2026-12-01T01:00:00+02:00 is 2026-11-30T23:00:00Z (earlier than 2026-12-01T00:00:00Z).
      limits: [{ type: 'token', periodCost: 10, periodQuota: 10, nextResetAt: '2026-12-01T01:00:00+02:00' }],
    },
    {
      disabled: true,
      quotaDisabled: true,
      status: 'exhausted',
      quotaData: { currency: 'EUR', budget_group: 'grp-eur' },
      limits: [{ type: 'token', periodCost: 15, periodQuota: 15, nextResetAt: '2026-12-05T00:00:00Z' }],
    },
  ]);
  const usd = bars.find((b) => b.currency === 'USD');
  const eur = bars.find((b) => b.currency === 'EUR');
  assert.equal(usd.used, 14);
  assert.equal(usd.cap, 30);
  assert.equal(usd.hasUsableKey, true);
  assert.equal(usd.nextResetAt, '2026-12-01T01:00:00+02:00');
  assert.equal(eur.hasUsableKey, false);
});

test('PAYG percent can exceed 100', () => {
  assert.equal(mistralBarPercent(195, 150), 130);
});

test('percent is 0 for a missing or non-positive cap', () => {
  assert.equal(mistralBarPercent(5, 0), 0);
  assert.equal(mistralBarPercent(Number.NaN, 10), 0);
});

test('keys without a currency never form a bar', () => {
  const bars = sumMistralCurrencyBars([
    { status: 'available', quotaData: {}, limits: [{ type: 'token', periodCost: 1, periodQuota: 10 }] },
  ]);
  assert.deepEqual(bars, []);
});

test('captions map product kinds, subscription plans and PAYG', () => {
  assert.deepEqual(mistralKeyCaption({ plan_type: 'API', plan_name: 'EDU', payg: false }), {
    kind: 'studio',
    plan: 'student',
    payg: false,
  });
  assert.deepEqual(mistralKeyCaption({ plan_type: 'CHAT', plan_name: 'INDIVIDUAL' }), {
    kind: 'vibe',
    plan: 'pro',
    payg: false,
  });
  assert.deepEqual(mistralKeyCaption({ plan_type: 'mistral_code', codestral_plan: 'E' }), {
    kind: 'codestral',
    plan: 'codestral_enterprise',
    payg: false,
  });
  assert.deepEqual(mistralKeyCaption({ plan_type: 'API', plan_name: 'TEAM', payg: true }), {
    kind: 'studio',
    plan: 'team',
    payg: true,
  });
});
