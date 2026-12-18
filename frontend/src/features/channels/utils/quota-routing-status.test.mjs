import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import ts from 'typescript';

const source = readFileSync(join(import.meta.dirname, 'quota-routing-status.ts'), 'utf8');
const transpiled = ts.transpileModule(
  source
    .replace(/^import type[^\n]*\n/gm, '')
    .replace(/^import[^\n]*\n/gm, 'const parseQuotaLimits = (quotaData) => Array.isArray(quotaData?._limits) ? quotaData._limits : [];\n'),
  {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2023 },
}).outputText;
const { getChannelQuotaRoutingIndicator, isCodexPlanExhausted } = await import(`data:text/javascript;base64,${Buffer.from(transpiled).toString('base64')}`);

const status = (value, quotaData = {}) => ({ status: value, quotaData });

const fresh = { _codex_credits_valid_until: '2099-01-01T00:00:00Z', credits: { balance: '1e-325', has_credits: true } };

test('Codex plan exhaustion and credit eligibility stay distinct in both routing views', () => {
  for (const mode of ['REMOVE_ON_EXHAUSTED', 'BACKPRESSURE']) {
    for (const policy of [undefined, 'DISABLED', 'FALLBACK_ONLY', 'CONTINUATION_ONLY', 'ALWAYS']) {
      const expected = !policy || policy === 'DISABLED' ? 'exhausted' : policy;
      const channel = {
        type: 'codex',
        providerQuotaStatus: status('exhausted', fresh),
        settings: { quotaRoutingMode: 'INHERIT', codexCreditPolicy: policy },
      };
      assert.equal(getChannelQuotaRoutingIndicator(channel, mode), expected);
      assert.equal(getChannelQuotaRoutingIndicator({
        type: 'codex', quotaStatus: channel.providerQuotaStatus, ...channel.settings,
      }, undefined, mode), expected);
      assert.equal(getChannelQuotaRoutingIndicator(channel, 'IGNORE_QUOTA'), 'ignore_quota');
      assert.equal(getChannelQuotaRoutingIndicator(channel), undefined, 'a hidden global setting must not be guessed');
      assert.equal(isCodexPlanExhausted(channel), true, 'manual tests still need a warning');
    }
  }
});

test('raw balances without a valid server credit observation do not permit credit routing', () => {
  for (const data of [
    {}, { credits: { balance: '42' } }, { ...fresh, error_code: 'check_failed' },
    { ...fresh, _codex_credits_valid_until: '2020-01-01T00:00:00Z' },
    { ...fresh, _codex_credits_valid_until: 'invalid' },
  ]) {
    assert.equal(getChannelQuotaRoutingIndicator({
      type: 'codex', providerQuotaStatus: status('exhausted', data),
      settings: { quotaRoutingMode: 'REMOVE_ON_EXHAUSTED', codexCreditPolicy: 'ALWAYS' },
    }), 'exhausted');
  }
});

test('Codex credit policies leave active plans and other providers alone', () => {
  const settings = { quotaRoutingMode: 'REMOVE_ON_EXHAUSTED', codexCreditPolicy: 'ALWAYS' };
  for (const state of ['available', 'warning', 'unknown']) {
    const channel = { type: 'codex', providerQuotaStatus: status(state, fresh), settings };
    assert.equal(getChannelQuotaRoutingIndicator(channel), undefined);
    assert.equal(isCodexPlanExhausted(channel), false);
  }
  const channel = { type: 'openai', providerQuotaStatus: status('exhausted', fresh), settings };
  assert.equal(getChannelQuotaRoutingIndicator(channel), 'exhausted');
  assert.equal(isCodexPlanExhausted(channel), false);
});

test('exhausted status is shown when the backend removes exhausted channels', () => {
  assert.equal(
    getChannelQuotaRoutingIndicator({ providerQuotaStatus: status('exhausted'), settings: { quotaRoutingMode: 'REMOVE_ON_EXHAUSTED' } }),
    'exhausted'
  );
});

test('ignore quota mode does not show a quota routing indicator', () => {
  assert.equal(
    getChannelQuotaRoutingIndicator({ providerQuotaStatus: status('exhausted'), settings: { quotaRoutingMode: 'IGNORE_QUOTA' } }),
    undefined
  );
});

test('a pressured quota window is shown as backpressure for an effective backpressure mode', () => {
  const now = Date.now();
  assert.equal(
    getChannelQuotaRoutingIndicator(
      {
        providerQuotaStatus: status('available', {
          _limits: [{ type: 'token', window: '5h', status: 'available', usageRatio: 0.8, periodStart: new Date(now - 60 * 60 * 1000).toISOString(), nextResetAt: new Date(now + 60 * 60 * 1000).toISOString() }],
        }),
        settings: { quotaRoutingMode: 'INHERIT' },
      },
      'BACKPRESSURE'
    ),
    'backpressure'
  );
});

test('only raw channel rows in backpressure mode need quota window parsing', () => {
  const quota = status('available', {
    get _limits() { throw new Error('unexpected quota window parsing'); },
  });
  assert.equal(getChannelQuotaRoutingIndicator({ providerQuotaStatus: quota }, 'REMOVE_ON_EXHAUSTED'), undefined);

  const now = Date.now();
  const limits = [{
    window: '5h', status: 'available', usageRatio: 0.8,
    periodStart: new Date(now - 3600000).toISOString(), nextResetAt: new Date(now + 3600000).toISOString(),
  }];
  assert.equal(getChannelQuotaRoutingIndicator({ quotaStatus: { ...quota, limits } }, 'BACKPRESSURE'), 'backpressure');
});

test('an available quota window without pressure does not show a quota routing indicator', () => {
  const now = Date.now();
  assert.equal(
    getChannelQuotaRoutingIndicator({
      providerQuotaStatus: status('available', {
        _limits: [{ type: 'token', window: '5h', status: 'available', usageRatio: 0.2, periodStart: new Date(now - 60 * 60 * 1000).toISOString(), nextResetAt: new Date(now + 60 * 60 * 1000).toISOString() }],
      }),
      settings: { quotaRoutingMode: 'BACKPRESSURE' },
    }),
    undefined
  );
});

test('a pressured quota window does not show backpressure when the channel removes only on exhaustion', () => {
  const now = Date.now();
  assert.equal(
    getChannelQuotaRoutingIndicator({
      providerQuotaStatus: status('available', {
        _limits: [{ type: 'token', window: '5h', status: 'available', usageRatio: 0.8, periodStart: new Date(now - 60 * 60 * 1000).toISOString(), nextResetAt: new Date(now + 60 * 60 * 1000).toISOString() }],
      }),
      settings: { quotaRoutingMode: 'REMOVE_ON_EXHAUSTED' },
    }),
    undefined
  );
});
