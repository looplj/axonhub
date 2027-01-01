import React from 'react';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import { renderToStaticMarkup } from 'react-dom/server';
import ts from 'typescript';

const componentsDir = import.meta.dirname;
const srcRoot = join(componentsDir, '..');

function read(relativePath) {
  return readFileSync(join(srcRoot, relativePath), 'utf8');
}

// Isolate the Codex render branch (between the Codex and XAI branch markers)
// so assertions about the usage bars cannot bleed into neighboring providers.
function isolateCodexBlock(source) {
  const start = source.indexOf("{channel.type === 'codex' &&");
  const end = source.indexOf("{channel.type === 'xai_subscription' &&", start);

  assert.ok(start !== -1, 'Codex render branch should exist in quota-badges source');
  assert.ok(end !== -1 && end > start, 'XAI render branch should follow the Codex branch');

  return source.slice(start, end);
}

test('Codex usage windows render as combined usage and time bars', () => {
  const quotaBadges = read('components/quota-badges.tsx');
  const codexBlock = isolateCodexBlock(quotaBadges);

  // Each window has one shared bar whose fill reflects usage and whose marker
  // reflects the reset-window elapsed time.
  assert.equal((codexBlock.match(/<UsageTimeBar\s/g) || []).length, 1, 'Codex normalized limits should use one combined bar');
  assert.match(codexBlock, /quota\.limits\s*\.filter\([\s\S]*?\.map\(\(limit,\s*index\)/, 'Codex bars should render normalized limits');
  assert.match(codexBlock, /limit\.window === '5h'/, 'Codex five-hour label should be selected from the normalized window');
  assert.match(codexBlock, /limit\.window === '7d'/, 'Codex seven-day label should be selected from the normalized window');
  assert.match(codexBlock, /WINDOW_LABEL_KEYS\[limit\.window\]/, 'Codex labels should resolve through the shared translation map');
  assert.match(codexBlock, /t\('quota\.label\.token_usage'\)/, 'Codex unknown windows should use the neutral quota label');
  assert.doesNotMatch(codexBlock, /quota\.label\.primary_window/);
  assert.doesNotMatch(codexBlock, /quota\.label\.secondary_window/);
});

test('quota popover has no standalone progress-bar renders', () => {
  const quotaBadges = read('components/quota-badges.tsx');

  assert.doesNotMatch(quotaBadges, /\bProgressBar\b/, 'all quota bars should use the combined UsageTimeBar component');
});

test('Command Code monthly hover matches the other windows', () => {
  const source = read('components/quota-badges.tsx');
  const commandCodeBlock = source.slice(
    source.indexOf('{isCommandCodeType(channel.type) &&'),
    source.indexOf("{channel.type === 'moonshot_coding' &&")
  );

  assert.match(commandCodeBlock, /monthlyDurationPct[\s\S]*quota\.label\.time_elapsed/);
  assert.doesNotMatch(commandCodeBlock, /quota\.label\.commandcode\.monthly_remaining/);
  assert.doesNotMatch(commandCodeBlock, /subscription_status/);
});

test('Codex reset can be attempted after a transient reset-list failure', () => {
  const quotaBadges = read('components/quota-badges.tsx');
  const codexBlock = isolateCodexBlock(quotaBadges);

  assert.match(
    codexBlock,
    /const canAttemptReset =\s*qd\._resets\?\.supported === true && \(Boolean\(qd\._resets\.error\) \|\| availableResetCount > 0\)/,
    'a supported provider should allow a fresh reset attempt when reset-list metadata failed'
  );
  assert.match(
    codexBlock,
    /disabled=\{isResetting \|\| !canAttemptReset\}/,
    'the reset button should use the retry-aware availability condition'
  );
});

test('Ollama badge derives percentage from the heaviest of the monthly/5h/weekly windows', () => {
  const source = read('components/quota-badges.tsx');
  const start = source.indexOf('} else if (isOllamaType(channel.type)) {');
  const end = source.indexOf('} else if (', start + 5);
  const percentBlock = source.slice(start, end);

  assert.match(
    percentBlock,
    /Math\.max\(\s*qd\?\.windows\?\.monthly\?\.usage_percent \?\? 0,\s*qd\?\.windows\?\.\[['"]5h['"]\]\?\.usage_percent \?\? 0,\s*qd\?\.windows\?\.weekly\?\.usage_percent \?\? 0\s*\)/,
    'ollama badge percentage should be the max of the monthly, 5h and weekly window usage'
  );
});

test('Ollama badge stays out of empty while purchased credits remain', () => {
  const source = read('components/quota-badges.tsx');
  const start = source.indexOf('} else if (isOllamaType(channel.type)) {');
  const end = source.indexOf('} else if (', start + 5);
  const percentBlock = source.slice(start, end);

  assert.match(
    percentBlock,
    /if \(\(qd\?\.credits\?\.purchased_usd \?\? 0\) > 0\) \{\s*percentage = Math\.min\(percentage, 94\);/,
    'purchased credits should cap the ollama badge percentage below the empty threshold'
  );
});

test('Ollama badge renders both the 5h and weekly windows with a reset countdown', () => {
  const source = read('components/quota-badges.tsx');
  const start = source.indexOf('{isOllamaType(channel.type) &&');
  const end = source.indexOf('{isCommandCodeType(channel.type) &&', start);
  const ollamaBlock = source.slice(start, end);

  assert.match(ollamaBlock, /QuotaWindow5h|'5h'/);
  assert.match(ollamaBlock, /'quota\.window\.5h'/);
  assert.match(ollamaBlock, /'quota\.window\.weekly'/);
  assert.match(ollamaBlock, /formatTimeToReset\(window\.reset_time\)/);
  assert.doesNotMatch(ollamaBlock, /durationPercent/);
});

test('quota window identifiers resolve to localized labels', () => {
  const quotaBadges = read('components/quota-badges.tsx');

  assert.match(quotaBadges, /payg:\s*'quota\.label\.token_usage'/);
  assert.match(quotaBadges, /credits:\s*'quota\.label\.credits_remaining'/);
  assert.match(quotaBadges, /'5h':\s*'quota\.window\.5h'/);
  assert.match(quotaBadges, /'7d':\s*'quota\.window\.7d'/);
  assert.match(quotaBadges, /limit\.window === 'primary' \|\| limit\.window === 'secondary'/);
});

test('Apertis duration marker shares timestamp validation', () => {
  const quotaBadges = read('components/quota-badges.tsx');
  const apertisStart = quotaBadges.indexOf("{isOpenaiType(channel.type) && channel.providerType === 'apertis' &&");
  const apertisEnd = quotaBadges.indexOf("{isOpenaiType(channel.type) && channel.providerType === 'charm_hyper' &&");

  assert.match(quotaBadges, /function getDurationPercent\([\s\S]*?Number\.isFinite\(start\)[\s\S]*?end <= start/);
  assert.match(
    quotaBadges.slice(apertisStart, apertisEnd),
    /durationPercent=\{getDurationPercent\(qd\.subscription\.cycle_start, qd\.subscription\.cycle_end\)\}/
  );
});

test('NeuralWatt kWh bar shares the elapsed-window marker and label', () => {
  const quotaBadges = read('components/quota-badges.tsx');
  const start = quotaBadges.indexOf("{isOpenaiType(channel.type) && channel.providerType === 'neuralwatt' &&");
  const end = quotaBadges.indexOf("{isOpenaiType(channel.type) && channel.providerType === 'apertis' &&");

  assert.ok(start !== -1, 'NeuralWatt popover branch should exist in quota-badges source');
  assert.ok(end !== -1 && end > start, 'the Apertis branch should follow the NeuralWatt branch');

  const neuralwattBlock = quotaBadges.slice(start, end);

  assert.match(neuralwattBlock, /const durationPercent = kwhLimit \? getLimitDurationPercent\(kwhLimit\) : undefined/);
  assert.match(neuralwattBlock, /durationPercent=\{durationPercent\}/);
  assert.match(neuralwattBlock, /quota\.label\.time_elapsed/);
  assert.match(quotaBadges, /kwh:\s*'quota\.label\.kwh_remaining'/);

  // The display-only daily free energy bar: raw reset + 24h cadence derive the
  // elapsed marker, and the covered-model tooltip line comes from the promo.
  assert.match(neuralwattBlock, /window === 'daily_free_energy'/);
  assert.match(neuralwattBlock, /quota\.label\.daily_free_energy/);
  assert.match(neuralwattBlock, /usage_current_month/);
  assert.match(neuralwattBlock, /Number\.isFinite\(dfeResetMs\)/);
  assert.match(neuralwattBlock, /new Date\(dfeResetMs - 24 \* 3600 \* 1000\)/);
  // The kWh tooltip labels itself with the monthly reset, independent of the
  // overall reset value.
  assert.match(neuralwattBlock, /kwhLimit\?\.nextResetAt/);
});

test('channels table translates the daily free energy window', () => {
  assert.match(read('features/channels/components/channels-columns.tsx'), /daily_free_energy:\s*'quota\.label\.daily_free_energy'/);
});

// --- Mode-aware quota badges (quota routing) ---

// Extract the pure mode helpers from quota-badges.tsx without loading React.
const badgesSource = read('components/quota-badges.tsx');
const badgesAst = ts.createSourceFile('quota-badges.tsx', badgesSource, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
const modeHelperNames = [
  'resolveEffectiveRoutingMode',
  'mostRestrictiveRoutingMode',
  'buildEffectiveModeByChannel',
  'groupQuotaChannels',
  'isDLNewChannel',
  'getQuotaSortLabelKey',
  'resolveActiveQuotaCategory',
  'sortQuotaChannels',
  'readStoredBoolean',
  'readStoredSortMode',
  'writeStoredPreference',
  'isOpenaiType',
  'isCommandCodeType',
  'isOllamaType',
  'isMinimaxType',
  'isZenmuxType',
  'getChannelCategory',
  'buildQuotaDisplayItems',
];
const modeHelperNodes = badgesAst.statements.filter((node) => ts.isFunctionDeclaration(node) && modeHelperNames.includes(node.name?.text));
assert.equal(modeHelperNodes.length, modeHelperNames.length, 'helpers must stay in quota-badges.tsx');
// The active-category resolver reads this module constant, so the extracted
// module needs it too.
const helperConstNames = ['WIDE_QUOTA_POPOVER_CHANNEL_COUNT'];
const helperConstNodes = badgesAst.statements.filter(
  (node) =>
    ts.isVariableStatement(node) &&
    node.declarationList.declarations.some((decl) => ts.isIdentifier(decl.name) && helperConstNames.includes(decl.name.text))
);
assert.equal(helperConstNodes.length, 1, 'the wide-popover threshold must stay a module constant');
const modeHelpers = [...helperConstNodes, ...modeHelperNodes]
  .map((node) => `export ${node.getText(badgesAst).replace(/^export\s+/, '')}`)
  .join('\n');

function loadTsModule(sourceText) {
  const { outputText } = ts.transpileModule(sourceText, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2023 },
  });
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`);
}

const {
  resolveEffectiveRoutingMode,
  mostRestrictiveRoutingMode,
  buildEffectiveModeByChannel,
  groupQuotaChannels,
  getQuotaSortLabelKey,
  resolveActiveQuotaCategory,
  sortQuotaChannels,
  readStoredBoolean,
  readStoredSortMode,
  writeStoredPreference,
  getChannelCategory,
  buildQuotaDisplayItems,
} = await loadTsModule(modeHelpers);

test('Codex next-expiry pick ignores reset credits that already expired', async () => {
  // The picker lives inside the Codex render branch, so rebuild it from the
  // exact production source and run it against mixed fixtures.
  let nextExpiringDecl;
  const findNextExpiring = (node) => {
    if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.name.text === 'nextExpiringReset') {
      nextExpiringDecl = node;
    }
    ts.forEachChild(node, findNextExpiring);
  };
  findNextExpiring(badgesAst);
  assert.ok(nextExpiringDecl?.initializer, 'the Codex next-expiry picker must stay in quota-badges.tsx');

  const predicate = badgesAst.statements.find((node) => ts.isFunctionDeclaration(node) && node.name?.text === 'isResetCreditUnexpired');
  assert.ok(predicate, 'the reset-credit expiry predicate must stay a module-level helper');

  const { pickNextExpiringReset } = await loadTsModule(
    [
      `export ${predicate.getText(badgesAst)}`,
      `export const pickNextExpiringReset = (availableResets) => (${nextExpiringDecl.initializer.getText(badgesAst)});`,
    ].join('\n')
  );

  const now = Date.now();
  const hoursFromNow = (hours) => new Date(now + hours * 60 * 60 * 1000).toISOString();

  // The expired credit is first by expiresAt: a naive ascending sort would pick
  // it, render a date in the past, and hide the credit that is actually next.
  const picked = pickNextExpiringReset([
    { id: 'expired', expiresAt: hoursFromNow(-1) },
    { id: 'valid-soon', expiresAt: hoursFromNow(2) },
    { id: 'valid-later', expiresAt: hoursFromNow(10) },
  ]);
  assert.equal(picked?.id, 'valid-soon', 'the next expiry must come from the unexpired credits');
  assert.equal(
    pickNextExpiringReset([{ id: 'expired', expiresAt: hoursFromNow(-1) }]),
    undefined,
    'a list of only expired credits has no next expiry'
  );
  assert.equal(
    pickNextExpiringReset([{ id: 'missing' }, { id: 'invalid', expiresAt: 'not-a-date' }, { id: 'valid', expiresAt: hoursFromNow(1) }])?.id,
    'valid',
    'missing or invalid expiry metadata is still ignored'
  );
});

// --- Codex reset-credit expiry window ---

// The Codex branch offers redemption early when the earliest available credit
// is about to lapse. Extract the pure threshold helper so the 72-hour boundary
// is exercised directly instead of only matching its source text.
const resetCreditExpiryHelperNames = ['isResetCreditExpiringSoon'];
const resetCreditExpiryHelperNodes = badgesAst.statements.filter(
  (node) => ts.isFunctionDeclaration(node) && resetCreditExpiryHelperNames.includes(node.name?.text)
);
assert.equal(resetCreditExpiryHelperNodes.length, 1, 'the Codex reset-credit expiry helper must stay at module scope');
const resetCreditExpiryConstNodes = badgesAst.statements.filter(
  (node) =>
    ts.isVariableStatement(node) &&
    node.declarationList.declarations.some((decl) => ts.isIdentifier(decl.name) && decl.name.text === 'RESET_CREDIT_EXPIRING_SOON_MS')
);
assert.equal(resetCreditExpiryConstNodes.length, 1, 'the Codex reset-credit expiry window must stay a module constant');
const { isResetCreditExpiringSoon, RESET_CREDIT_EXPIRING_SOON_MS } = await loadTsModule(
  [...resetCreditExpiryConstNodes, ...resetCreditExpiryHelperNodes]
    .map((node) => `export ${node.getText(badgesAst).replace(/^export\s+/, '')}`)
    .join('\n')
);

test('Codex reset credits count as expiring soon inside the 72-hour window', () => {
  const now = Date.UTC(2026, 0, 1, 12, 0, 0);
  const hoursFromNow = (hours) => new Date(now + hours * 60 * 60 * 1000).toISOString();

  assert.equal(RESET_CREDIT_EXPIRING_SOON_MS, 72 * 60 * 60 * 1000);
  assert.equal(isResetCreditExpiringSoon(hoursFromNow(1), now), true, 'a credit hours from expiry must qualify');
  assert.equal(isResetCreditExpiringSoon(hoursFromNow(71), now), true, 'a credit inside the window must qualify');
  assert.equal(isResetCreditExpiringSoon(hoursFromNow(72), now), true, 'the threshold is inclusive');
  assert.equal(isResetCreditExpiringSoon(hoursFromNow(73), now), false, 'a credit days away must not qualify');
  // Cached quota data can outlive the credit itself; a lapsed credit must never
  // advertise a redemption (it used to render an enabled button with "0m left").
  assert.equal(isResetCreditExpiringSoon(hoursFromNow(-1), now), false, 'a credit that already expired must not qualify');
  assert.equal(isResetCreditExpiringSoon(new Date(now).toISOString(), now), false, 'a credit expiring exactly now must not qualify');
  assert.equal(isResetCreditExpiringSoon(undefined, now), false, 'missing expiry metadata must not qualify');
  assert.equal(isResetCreditExpiringSoon('not-a-date', now), false, 'invalid expiry metadata must not qualify');
});

test('Codex expiry window and countdown cannot surface a lapsed credit', () => {
  const source = read('components/quota-badges.tsx');

  assert.match(
    source,
    /return expiresAtMs > now && expiresAtMs - now <= RESET_CREDIT_EXPIRING_SOON_MS;/,
    'the expiring-soon check must require a positive remaining interval'
  );
  // The countdown floors to whole minutes, so a still-valid credit less than a
  // minute away is clamped to "1m" instead of rendering "0m".
  assert.match(
    source,
    /const totalMinutes = Math\.max\(1, Math\.floor\(diffMs \/ 60000\)\);/,
    'the remaining-time formatter must never render zero minutes'
  );
});

test('Codex reset button also appears when the earliest reset credit is expiring soon', () => {
  const codexBlock = isolateCodexBlock(read('components/quota-badges.tsx'));

  assert.match(
    codexBlock,
    /const expiringSoonReset =\s*nextExpiringReset && isResetCreditExpiringSoon\(nextExpiringReset\.expiresAt\) \? nextExpiringReset : undefined;/,
    'the Codex branch must derive an expiring-soon credit from the earliest expiry'
  );
  assert.match(
    codexBlock,
    /\(status === 'exhausted' \|\| status === 'warning' \|\| Boolean\(expiringSoonReset\)\) &&/,
    'the reset action must render for exhausted, warning, and expiring-credit channels'
  );
  assert.match(
    codexBlock,
    /t\('quota\.codex\.resetCreditExpiringSoon', \{ time: formatResetCreditRemaining\(expiringSoonReset\.expiresAt\) \}\)/,
    'the hint must explain the expiry in the user locale'
  );
});

test('Codex reset button keeps its warning, exhausted, and disabled behavior', () => {
  const codexBlock = isolateCodexBlock(read('components/quota-badges.tsx'));

  assert.match(codexBlock, /status === 'exhausted' \|\| status === 'warning'/, 'the original status triggers must stay');
  assert.match(codexBlock, /disabled=\{isResetting \|\| !canAttemptReset\}/, 'availability still governs the disabled state');
  assert.match(codexBlock, /title=\{!canAttemptReset \? t\('quota\.codex\.noResetCredits'\) : resetCreditExpiryHint\}/);
});

test('Codex expiring-credit hint is translated in both locales', () => {
  const en = JSON.parse(read('locales/en/system.json'));
  const zh = JSON.parse(read('locales/zh-CN/system.json'));

  for (const [name, locale] of [
    ['en', en],
    ['zh-CN', zh],
  ]) {
    const hint = locale['quota.codex.resetCreditExpiringSoon'];
    assert.equal(typeof hint, 'string', `${name}/system.json must define the expiring-credit hint`);
    assert.match(hint, /\{\{time\}\}/, `${name} hint must interpolate the remaining time`);
  }
});

test('per-channel mode falls back to the global default when the channel defers via INHERIT', () => {
  // parseChannelNode maps channels without settings.quotaRoutingMode to INHERIT.
  assert.match(read('features/system/data/quotas.ts'), /quotaRoutingMode: node\.settings\?\.quotaRoutingMode \?\? 'INHERIT'/);
  assert.equal(resolveEffectiveRoutingMode('INHERIT', 'BACKPRESSURE'), 'BACKPRESSURE');
  assert.equal(resolveEffectiveRoutingMode('INHERIT', 'REMOVE_ON_EXHAUSTED'), 'REMOVE_ON_EXHAUSTED');
  // An explicit channel mode wins over the global default.
  assert.equal(resolveEffectiveRoutingMode('IGNORE_QUOTA', 'BACKPRESSURE'), 'IGNORE_QUOTA');
});

test('without read_settings scope data the mode label degrades gracefully', () => {
  // The scope-gated hook returns undefined data; an INHERIT channel defers to
  // a global default the viewer cannot see, so resolution yields null instead
  // of guessing a mode. Explicit channel modes still resolve.
  assert.equal(resolveEffectiveRoutingMode('INHERIT', undefined), null);
  assert.equal(resolveEffectiveRoutingMode('BACKPRESSURE', undefined), 'BACKPRESSURE');
  // QuotaBadges consumes the hook through optional chaining and QuotaRow
  // omits the badge entirely when no mode resolves — no crash, no label.
  assert.match(badgesSource, /const \{ data: routingSettings \} = useQuotaRoutingSettings\(\)/);
  assert.match(badgesSource, /routingSettings\?\.defaultMode/);
  assert.doesNotMatch(badgesSource, /useQuotaEnforcementSettings|QuotaEnforcementMode|allowedChannelIDs|enforcementEffect/);
  assert.match(badgesSource, /\{modeBadge && \(/);
});

test('effective modes are precomputed correctly for grouped and standalone quota rows', () => {
  const channels = [
    { id: 'account-1', accountKey: 'shared', quotaRoutingMode: 'INHERIT' },
    { id: 'account-2', accountKey: 'shared', quotaRoutingMode: 'REMOVE_ON_EXHAUSTED' },
    { id: 'standalone', quotaRoutingMode: 'INHERIT' },
  ];
  const modes = buildEffectiveModeByChannel(channels, groupQuotaChannels(channels), 'IGNORE_QUOTA');
  assert.equal(modes.get('account-1'), 'REMOVE_ON_EXHAUSTED', 'shared row uses the most restrictive member mode');
  assert.equal(modes.get('standalone'), 'IGNORE_QUOTA', 'standalone row uses the global default');
});

test('deduplicated balances retain the channel and pause state of every hidden member', () => {
  const variants = [
    [{ type: 'zenmux', accountKey: 'account' }, { type: 'zenmux_responses', accountKey: 'account' }, 'BACKPRESSURE'],
    [{ type: 'openai', providerType: 'apertis' }, { type: 'openai_responses', providerType: 'apertis' }, 'IGNORE_QUOTA'],
    [{ type: 'nanogpt' }, { type: 'nanogpt_responses' }, 'IGNORE_QUOTA'],
  ];
  for (const [primary, alias, effectiveMode] of variants) {
    const balance = { status: 'available' };
    const channels = [
      { ...primary, id: 'primary', name: 'Primary', routingPaused: false, quotaRoutingMode: 'IGNORE_QUOTA', quotaStatus: balance },
      { ...alias, id: 'secondary', name: 'Secondary', routingPaused: true, quotaRoutingMode: 'BACKPRESSURE' },
      { ...alias, id: 'tertiary', name: 'Tertiary', routingPaused: false, quotaRoutingMode: 'REMOVE_ON_EXHAUSTED' },
    ];
    const rows = groupQuotaChannels(channels);
    assert.deepEqual(rows.map((row) => row.id), ['primary'], primary.type);
    assert.equal(rows[0].quotaStatus, balance, primary.type);
    assert.deepEqual(rows[0].members.map(({ id, name, routingPaused }) => ({ id, name, routingPaused })), [
      { id: 'secondary', name: 'Secondary', routingPaused: true },
      { id: 'tertiary', name: 'Tertiary', routingPaused: false },
    ], primary.type);
    assert.equal(buildEffectiveModeByChannel(channels, rows).get('primary'), effectiveMode, primary.type);
  }
});

test('shared quota members render individual pause and resume controls only for writers', () => {
  const components = badgesAst.statements.filter(
    (node) => ts.isFunctionDeclaration(node) && ['QuotaPauseButton', 'QuotaChannelMembers'].includes(node.name?.text)
  );
  const { outputText } = ts.transpileModule([
    'const { useState } = React;',
    'function useTranslation() { return { t: (key, params) => ({ "quota.label.pauseRoutingFor": "Pause routing for " + params?.channel, "quota.label.resumeRoutingFor": "Resume routing for " + params?.channel, "quota.status.paused": "Paused" })[key] || key }; }',
    'function useQueryClient() { return {}; }',
    'function Button({ size, variant, ...props }) { return <button {...props} />; }',
    'function Badge({ children }) { return <span>{children}</span>; }',
    'function Pause() { return null; }',
    'function Play() { return null; }',
    ...components.map((node) => node.getText(badgesAst)),
  ].join('\n'), { compilerOptions: { jsx: ts.JsxEmit.React, target: ts.ScriptTarget.ES2023 } });
  const MemberList = new Function('React', outputText + '\nreturn QuotaChannelMembers;')(React);
  const members = groupQuotaChannels([
    { id: '1', type: 'zenmux', accountKey: 'account', name: 'Primary', routingPaused: false },
    { id: '2', type: 'zenmux_responses', accountKey: 'account', name: 'Responses', routingPaused: true },
    { id: '3', type: 'zenmux_video', accountKey: 'account', name: 'Video', routingPaused: false },
  ])[0].members;
  const render = (canWrite) => renderToStaticMarkup(React.createElement(MemberList, { members, canWrite, sharesAccount: true }));
  const writer = render(true);
  assert.match(writer, /aria-label="Resume routing for Responses"/);
  assert.match(writer, /aria-label="Pause routing for Video"/);
  assert.doesNotMatch(writer, /aria-label="(?:Pause routing for Responses|Resume routing for Video|Pause routing for Primary)"/);
  const reader = render(false);
  assert.doesNotMatch(reader, /<button/);
  assert.match(reader, />Responses<\/span><span>Paused<\/span>/);
  assert.match(reader, />Video<\/span><\/li>/);
});

test('sort modes resolve to keys that exist in both locale bundles', () => {
  const locales = ['en', 'zh-CN'].map((locale) => JSON.parse(read(`locales/${locale}/system.json`)));
  const expected = {
    preferred: 'system.providerQuota.sort.channelList',
    alphabetical: 'system.providerQuota.sort.alphabetical',
    created: 'system.providerQuota.sort.created',
  };

  for (const [mode, key] of Object.entries(expected)) {
    assert.equal(getQuotaSortLabelKey(mode), key);
    for (const locale of locales) {
      assert.ok(locale[key], `locale missing ${key}`);
      assert.notEqual(locale[key], key, `${key} must not render as a literal translation key`);
    }
  }

  for (const locale of locales) {
    assert.ok(locale['system.providerQuota.grouped'], 'grouped toggle label must exist in both locales');
  }
});

test('quota grouping and sort preferences persist through browser storage', () => {
  const values = new Map();
  const previous = globalThis.localStorage;
  globalThis.localStorage = {
    getItem: (key) => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, value),
  };
  try {
    // A missing key keeps the grouped default; ungrouped is a persisted choice.
    assert.equal(readStoredBoolean('quota-grouped', true), true);
    writeStoredPreference('quota-grouped', 'false');
    assert.equal(readStoredBoolean('quota-grouped', true), false);
    // A corrupt value falls back instead of silently disabling grouping.
    values.set('quota-grouped', 'yes');
    assert.equal(readStoredBoolean('quota-grouped', true), true);
    // Sort mode round-trips; unknown stored values fall back to preferred.
    writeStoredPreference('quota-sort', 'created');
    assert.equal(readStoredSortMode('quota-sort'), 'created');
    values.set('quota-sort', 'bogus');
    assert.equal(readStoredSortMode('quota-sort'), 'preferred');
    // Blocked storage never throws into the interaction.
    globalThis.localStorage = {
      getItem: () => {
        throw new Error('blocked');
      },
      setItem: () => {
        throw new Error('blocked');
      },
    };
    assert.equal(readStoredBoolean('quota-grouped', true), true);
    assert.equal(readStoredSortMode('quota-sort'), 'preferred');
    writeStoredPreference('quota-sort', 'alphabetical');
  } finally {
    globalThis.localStorage = previous;
  }
});

test('grouped toggle controls pills and section headers and is persisted', () => {
  assert.match(badgesSource, /const \[grouped, setGrouped\] = useState\(\(\) => readStoredBoolean\(QUOTA_GROUPED_STORAGE_KEY, true\)\)/);
  assert.match(badgesSource, /writeStoredPreference\(QUOTA_GROUPED_STORAGE_KEY, String\(grouped\)\)/);
  assert.match(badgesSource, /writeStoredPreference\(QUOTA_SORT_MODE_STORAGE_KEY, sortMode\)/);
  assert.match(badgesSource, /onCheckedChange=\{\(checked\) => setGrouped\(checked === true\)\}/);
  assert.match(
    badgesSource,
    /\{sortedChannels\.length > WIDE_QUOTA_POPOVER_CHANNEL_COUNT && \(\s*\/\/ Same wide-popover gate as the pill strip/
  );
  assert.match(badgesSource, /system\.providerQuota\.grouped/);
  // Off: flat rows without headers, no pills.
  assert.match(badgesSource, /grouped\s*\?\s*buildQuotaDisplayItems/);
  assert.match(badgesSource, /:\s*groupedChannels\.map\(\(channel\) => \(\{ kind: 'row' as const, channel \}\)\)/);
  assert.match(
    badgesSource,
    /resolveActiveQuotaCategory\(grouped, sortedChannels\.length, selectedCategory, categories\)/,
    'The active category must go through the visibility-aware resolver'
  );
  assert.match(badgesSource, /\{grouped && !isLoading && !isError && sortedChannels\.length > WIDE_QUOTA_POPOVER_CHANNEL_COUNT && \(/);
});

test('a hidden category filter can never keep rows out of the list', () => {
  const categories = [{ key: 'codex' }, { key: 'nanogpt' }];

  // Visible controls in the wide grouped popover: the selection applies.
  assert.equal(resolveActiveQuotaCategory(true, 7, 'codex', categories), 'codex');
  // Ungrouped: the pills are gone, so the filter must not narrow anything.
  assert.equal(resolveActiveQuotaCategory(false, 7, 'codex', categories), 'all');
  // Channel count drops to the narrow popover threshold: same reasoning.
  assert.equal(resolveActiveQuotaCategory(true, 4, 'codex', categories), 'all');
  // A selected category that no longer exists also falls back.
  assert.equal(resolveActiveQuotaCategory(true, 7, 'apertis', categories), 'all');
  // No explicit selection stays on all.
  assert.equal(resolveActiveQuotaCategory(true, 7, 'all', categories), 'all');
});

test('account-grouped label uses the most restrictive member mode', () => {
  assert.equal(mostRestrictiveRoutingMode(['BACKPRESSURE', 'REMOVE_ON_EXHAUSTED']), 'BACKPRESSURE');
  assert.equal(mostRestrictiveRoutingMode(['REMOVE_ON_EXHAUSTED', 'IGNORE_QUOTA']), 'REMOVE_ON_EXHAUSTED');
  assert.equal(mostRestrictiveRoutingMode(['IGNORE_QUOTA', null]), 'IGNORE_QUOTA');
  // Unresolvable members are ignored; an all-unresolvable group shows no badge.
  assert.equal(mostRestrictiveRoutingMode([null, null]), null);
  assert.equal(mostRestrictiveRoutingMode([]), null);
});

test('grouped representatives render precomputed effective modes through live quota rows', () => {
  assert.match(badgesSource, /displayItems\.map\(\(item\)/);
  assert.match(badgesSource, /<QuotaRow[\s\S]*?effectiveMode=\{effectiveModeByChannel\.get\(item\.channel\.id\) \?\? null\}/);
  assert.match(badgesSource, /const effectiveModeByChannel = useMemo\([\s\S]*?buildEffectiveModeByChannel\(channels, dedupedChannels/);
  assert.doesNotMatch(badgesSource, /\.filter\(\(c\) => c\.accountKey === channel\.accountKey\)/);
  // Rows read Date.now() for reset countdowns and elapsed markers; structural
  // sharing keeps channel objects identical across unchanged polls, so a
  // memoized row would freeze that text while the popover stays open.
  assert.doesNotMatch(badgesSource, /memo\(QuotaRow\)/, 'QuotaRow must stay unmemoized so clock-derived text advances');
});

test('channels in quota popover are categorized with pill filters and section headers', () => {
  assert.match(badgesSource, /function getChannelCategory\(/, 'getChannelCategory helper must exist');
  // Categories no longer carry a hardcoded priority: the strip is alphabetical.
  assert.doesNotMatch(badgesSource, /order:\s*\d+/, 'categories must not embed hardcoded priority orders');
  assert.match(badgesSource, /catA\.label\.localeCompare\(catB\.label\)/, 'Category groups should sort alphabetically by label');
  assert.match(badgesSource, /a\.name\.localeCompare\(b\.name\)/, 'Channels should be stably sorted by name within categories');
  // Pills live on their own line below the header (only in the wide popover):
  // nothing competes with the title row, and the line scrolls horizontally so
  // it can never wrap into the multi-row strip that ate the popover before.
  assert.match(
    badgesSource,
    /\{grouped && !isLoading && !isError && sortedChannels\.length > WIDE_QUOTA_POPOVER_CHANNEL_COUNT && \(\s*\/\/ Pills as their own single scrollable line/,
    'Pill strip renders on its own line only while grouping is on in the wide popover'
  );
  assert.match(badgesSource, /flex items-center gap-1 overflow-x-auto pb-1\.5/, 'Pill strip is a single scrollable line');
  assert.match(badgesSource, /aria-pressed=\{activeCategory === 'all'\}/, 'All pill exposes pressed state');
  assert.match(badgesSource, /aria-pressed=\{activeCategory === cat\.key\}/, 'Category pills expose pressed state');
  assert.match(badgesSource, /shrink-0[^`]*whitespace-nowrap/, 'Pills must not shrink or wrap mid-label');
  assert.match(badgesSource, /col-span-full[\s\S]*?uppercase/, 'Popover should render section header across full grid width');
  assert.match(badgesSource, /item\.cat\.count/, 'Section header counter must read from the category count');
  assert.match(
    badgesSource,
    /function resolveActiveQuotaCategory\([\s\S]*?categories\.some\(\(c\) => c\.key === selectedCategory\)/,
    'Selection must fall back to all when the category filter is hidden or the category disappears'
  );
  assert.match(badgesSource, /text-foreground truncate font-medium|truncate font-medium/, 'Channel name should be truncated with ellipsis');
  assert.match(
    badgesSource,
    /sortedChannels\.length > WIDE_QUOTA_POPOVER_CHANNEL_COUNT \? 'grid grid-cols-1 gap-x-4 sm:grid-cols-2'/,
    'Dual-column grid should be based on total sorted channels'
  );
});

test('channel categories order alphabetically and sort stably by name within groups', () => {
  const t = (k) => k;
  const sampleChannels = [
    { id: '1', name: 'copilot-beta', type: 'github_copilot' },
    { id: '2', name: 'antigravity-zeta', type: 'antigravity' },
    { id: '3', name: 'copilot-alpha', type: 'github_copilot' },
    { id: '4', name: 'antigravity-alpha', type: 'antigravity' },
    { id: '5', name: 'nano-single', type: 'nanogpt' },
    { id: '6', name: 'claude-x', type: 'claudecode' },
    { id: '7', name: 'codex-y', type: 'codex' },
  ];

  const sorted = sortQuotaChannels(sampleChannels, 'alphabetical', t);

  // Pure label alphabetical order across category groups: 'Antigravity' <
  // 'Claude Code' < 'Codex' < 'GitHub Copilot' < 'NanoGPT' — the fixture
  // intentionally includes pairs the old priority order sorted differently.
  assert.deepEqual(
    sorted.map((c) => c.name),
    ['antigravity-alpha', 'antigravity-zeta', 'claude-x', 'codex-y', 'copilot-alpha', 'copilot-beta', 'nano-single']
  );

  // Shared keys across protocol variants
  assert.equal(getChannelCategory({ type: 'openai' }, t).key, 'openai');
  assert.equal(getChannelCategory({ type: 'openai_responses' }, t).key, 'openai');
  assert.equal(getChannelCategory({ type: 'opencode_go' }, t).key, 'opencode_go');
  assert.equal(getChannelCategory({ type: 'opencode_go_anthropic' }, t).key, 'opencode_go');

  // Active category falls back to all when category disappears
  const activeCategories = [{ key: 'antigravity' }];
  const getActive = (selected) => (selected !== 'all' && activeCategories.some((c) => c.key === selected) ? selected : 'all');
  assert.equal(getActive('codex'), 'all');
  assert.equal(getActive('antigravity'), 'antigravity');
});

// Regression: the pills PR capitalized the raw providerType slug, so the pill
// read "Charm_hyper" while the channel is named "Hyper"; the label now matches
// the channel-naming convention users actually use for this provider.
test('openai-compatible provider categories resolve localized provider names', () => {
  const enSystem = JSON.parse(read('locales/en/system.json'));
  const t = (key) => (key in enSystem ? enSystem[key] : key);

  assert.equal(getChannelCategory({ type: 'openai', providerType: 'charm_hyper' }, t).label, 'Hyper');
  assert.equal(getChannelCategory({ type: 'openai_responses', providerType: 'neuralwatt' }, t).label, 'NeuralWatt');
  assert.equal(getChannelCategory({ type: 'openai', providerType: 'apertis' }, t).label, 'Apertis');
  assert.equal(getChannelCategory({ type: 'openai', providerType: 'dl_new' }, t).label, 'dl.new');
  // Same pillar for zh-CN so both locales keep the provider nouns.
  const zhSystem = JSON.parse(read('locales/zh-CN/system.json'));
  const tZh = (key) => (key in zhSystem ? zhSystem[key] : key);
  assert.equal(getChannelCategory({ type: 'openai', providerType: 'charm_hyper' }, tZh).label, 'Hyper');
  assert.equal(getChannelCategory({ type: 'openai', providerType: 'dl_new' }, tZh).label, 'dl.new');
  // Unknown providerTypes degrade to the raw slug instead of crashing or
  // returning the i18n key itself.
  assert.equal(getChannelCategory({ type: 'openai', providerType: 'future_provider' }, t).label, 'future_provider');
});

// Regression: the pills PR emitted a section header before every category,
// which broke the pre-PR two-per-row packing (a lone channel stranded an empty
// cell beside it) and repeated the channel name in the header.
test('section headers only precede multi-channel categories so rows keep pairing', () => {
  const t = (key) => key;
  const channels = [
    { id: 'c1', name: 'Codex', type: 'codex' },
    { id: 'c2', name: 'Codex2', type: 'codex' },
    { id: 'n1', name: 'NanoGPT', type: 'nanogpt' },
    { id: 'a1', name: 'Apertis', type: 'openai', providerType: 'apertis' },
  ];
  // Categories arrive pre-sorted alphabetically, as QuotaBadges derives them.
  const categoryList = [
    { key: 'apertis', label: 'Apertis', count: 1 },
    { key: 'codex', label: 'Codex', count: 2 },
    { key: 'nanogpt', label: 'NanoGPT', count: 1 },
  ];

  const items = buildQuotaDisplayItems(channels, categoryList, 'all', t);
  assert.deepEqual(
    items.map((item) => item.kind),
    ['row', 'header', 'row', 'row', 'row'],
    'only the 2-channel category gets a header; singles emit just their row'
  );
  assert.equal(items[1].cat.key, 'codex');
  assert.deepEqual(
    items.filter((item) => item.kind === 'row').map((item) => item.channel.name),
    ['Apertis', 'Codex', 'Codex2', 'NanoGPT']
  );

  // An active category filter drops headers entirely for a flat list: the
  // QuotaBadges component pre-filters channels before calling, so the helper
  // maps everything it receives to rows.
  const filtered = buildQuotaDisplayItems(
    channels.filter((channel) => channel.type === 'codex'),
    categoryList,
    'codex',
    t
  );
  assert.deepEqual(
    filtered.map((item) => item.kind),
    ['row', 'row']
  );
  const singleFiltered = buildQuotaDisplayItems(
    channels.filter((channel) => channel.type === 'nanogpt'),
    categoryList,
    'nanogpt',
    t
  );
  assert.deepEqual(
    singleFiltered.map((item) => item.kind),
    ['row']
  );
});

// Creation order = the GraphQL channel id embeds the auto-increment DB id
// (gid://axonhub/Channel/<n>); numeric-aware compare restores the pre-pills-pr
// backend default order without a new API field. Preferred order mirrors the
// operator's channel list (orderingWeight, higher first) as the initial mode.
// The sort control is a labeled dropdown with radio items: three mutually
// exclusive modes are beyond what a hover-only cycling icon can communicate.
test('sort control is a labeled dropdown cycling preferred, alphabetical, creation order', () => {
  const t = (key) => key;
  assert.match(
    badgesSource,
    /sortMode, setSortMode\] = useState<QuotaSortMode>\(\(\) => readStoredSortMode\(QUOTA_SORT_MODE_STORAGE_KEY\)\)/,
    'Sort state restores the stored mode, defaulting to preferred list order'
  );
  // Labeled trigger: current mode text next to the sort glyph, not icon-only.
  assert.match(badgesSource, /<ArrowUpDown className='h-3\.5 w-3\.5' \/>/, 'Trigger shows a sort glyph');
  assert.match(
    badgesSource,
    /<span>\{t\(getQuotaSortLabelKey\(sortMode\)\)\}<\/span>/,
    'Trigger label uses the explicit translation key mapping'
  );
  assert.doesNotMatch(
    badgesSource,
    /t\(`system\.providerQuota\.sort\.\$\{sortMode\}`\)/,
    'No mode may resolve through a missing preferred key'
  );
  assert.match(badgesSource, /aria-label=\{t\('system\.providerQuota\.sort\.label'\)\}/, 'Trigger exposes an accessible name');
  // Radio group semantics: exactly one mode selectable, indicator on the active one.
  assert.match(badgesSource, /<DropdownMenuRadioGroup value=\{sortMode\}/, 'Modes live in a radio group');
  for (const mode of ['preferred', 'alphabetical', 'created']) {
    assert.match(badgesSource, new RegExp(`<DropdownMenuRadioItem value='${mode}'>`), `${mode} mode is a radio item`);
  }
  assert.match(
    badgesSource,
    /<DropdownMenuRadioItem value='preferred'>\{t\('system\.providerQuota\.sort\.channelList'\)\}/,
    'Preferred mode is labeled Channel list order, not the vague Preferred order'
  );
  // The preferred comparator ranks higher orderingWeight first; ties fall back
  // to the backend default (numeric id ASC).
  assert.match(
    badgesSource,
    /b\.orderingWeight - a\.orderingWeight \|\| byCreated\(a, b\)/,
    'Preferred mode sorts by ordering weight desc with the shared creation tiebreak'
  );

  // Exercise the production helper: created mode matches the backend order
  // (numeric ascending on the GUID tail) and preferred mode ranks weight first.
  const byCreation = (ids) =>
    sortQuotaChannels(
      ids.map((id) => ({ id })),
      'created',
      t
    ).map((channel) => channel.id);
  assert.deepEqual(
    byCreation(['gid://axonhub/Channel/9', 'gid://axonhub/Channel/10', 'gid://axonhub/Channel/2']),
    ['gid://axonhub/Channel/2', 'gid://axonhub/Channel/9', 'gid://axonhub/Channel/10'],
    'Numeric compare must not sort ids lexicographically (2 < 10)'
  );
  assert.deepEqual(
    sortQuotaChannels(
      [
        { id: 'gid://axonhub/Channel/7', orderingWeight: 10 },
        { id: 'gid://axonhub/Channel/3', orderingWeight: 50 },
        { id: 'gid://axonhub/Channel/11', orderingWeight: 10 },
      ],
      'preferred',
      t
    ).map((channel) => channel.id),
    ['gid://axonhub/Channel/3', 'gid://axonhub/Channel/7', 'gid://axonhub/Channel/11'],
    'Preferred order ranks higher weight first, ties by numeric id'
  );
});

test('mode badge labels are locale-complete and legacy enforcement keys are gone', () => {
  const enSystem = JSON.parse(read('locales/en/system.json'));
  const zhSystem = JSON.parse(read('locales/zh-CN/system.json'));
  for (const key of ['quota.status.ignore_quota', 'quota.status.remove_on_exhausted', 'quota.status.backpressure', 'quota.status.paused', 'quota.label.pauseRouting']) {
    assert.ok(enSystem[key], `en/system.json missing ${key}`);
    assert.ok(zhSystem[key], `zh-CN/system.json missing ${key}`);
  }
  assert.equal(zhSystem['quota.status.ignore_quota'], '忽略限额');
  assert.equal(zhSystem['quota.status.remove_on_exhausted'], '已摘除');
  assert.equal(zhSystem['quota.status.backpressure'], '限流调度');
  for (const [name, obj] of [
    ['en', enSystem],
    ['zh-CN', zhSystem],
  ]) {
    const legacy = Object.keys(obj).filter(
      (key) =>
        key.startsWith('quota.status.blocked') || key.startsWith('quota.status.deprioritized') || key.startsWith('quota.status.bypassed')
    );
    assert.deepEqual(legacy, [], `${name}/system.json still has legacy quota status keys`);
  }
});
test('Synthetic badge lists the hourly search quota without gating', () => {
  const source = read('components/quota-badges.tsx');
  const start = source.indexOf("{isOpenaiType(channel.type) && channel.providerType === 'synthetic' &&");
  const end = source.indexOf("{isOpenaiType(channel.type) && channel.providerType === 'neuralwatt' &&", start);
  const syntheticBlock = source.slice(start, end);

  assert.match(syntheticBlock, /qd\.search\?\.hourly/);
  assert.match(syntheticBlock, /searchHourly\.requests != null/);
  assert.match(syntheticBlock, /'quota\.label\.search_requests'/);
  assert.match(syntheticBlock, /calcDurationPercent\(3600,/);
  assert.match(syntheticBlock, /formatTimeToReset\(searchHourly\.renewsAt\)/);

  // Provider-reported credits are USD; every other provider keeps the
  // configured display currency.
  assert.match(source, /currency=\{channel\.providerType === 'synthetic' \? 'USD' : undefined\}/);
  assert.match(source, /currency: currency \|\| generalSettings\?\.currencyCode \|\| 'USD'/);
});

// --- Synthetic weekly pool behavior (production code, real data) ---

// The Synthetic weekly pool math lives in module-scope helpers plus expressions
// embedded in the render branch. Extract the exact production source (not a
// re-implementation) so plan-only, legacy-only, and mixed payloads run through
// the actual percentage / reset / regen-tick logic.
const syntheticHelperNames = [
  'isOpenaiType',
  'isCommandCodeType',
  'isOllamaType',
  'isMinimaxType',
  'isZenmuxType',
  'isDLNewChannel',
  'getClineUsagePercent',
  'getApertisPercentage',
  'getChannelPercentage',
];
const syntheticFuncNodes = [];
const collectSyntheticFunctions = (node) => {
  ts.forEachChild(node, (child) => {
    if (ts.isFunctionDeclaration(child) && child.name?.text && syntheticHelperNames.includes(child.name.text)) {
      if (!syntheticFuncNodes.some((n) => n.name.text === child.name.text)) syntheticFuncNodes.push(child);
      return;
    }
    collectSyntheticFunctions(child);
  });
};
collectSyntheticFunctions(badgesAst);
assert.equal(syntheticFuncNodes.length, syntheticHelperNames.length, 'all Synthetic helpers must stay in quota-badges.tsx');

const syntheticConstNames = ['syntheticWeeklyRegenTickPct', 'calcDurationPercent', 'formatTimeToReset'];
const syntheticConstNodes = [];
const collectSyntheticConsts = (node) => {
  ts.forEachChild(node, (child) => {
    if (ts.isVariableStatement(child) && child.declarationList) {
      for (const decl of child.declarationList.declarations) {
        if (ts.isIdentifier(decl.name) && syntheticConstNames.includes(decl.name.text)) {
          if (!syntheticConstNodes.some((n) => n.getText() === child.getText())) syntheticConstNodes.push(child);
          return;
        }
      }
    }
    collectSyntheticConsts(child);
  });
};
collectSyntheticConsts(badgesAst);
assert.equal(syntheticConstNodes.length, syntheticConstNames.length, 'all Synthetic constants must stay in quota-badges.tsx');

// Locate render-branch expressions to rebuild as executable functions.
const findVariableDeclaration = (root, name) => {
  let found;
  const walk = (node) => {
    if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.name.text === name) found = node;
    ts.forEachChild(node, walk);
  };
  walk(root);
  return found;
};
const regenTickDecl = findVariableDeclaration(badgesAst, 'regenTick');
const weeklyNextRegenAtDecl = findVariableDeclaration(badgesAst, 'weeklyNextRegenAt');
assert.ok(regenTickDecl?.initializer, 'regenTick expression must stay in the Synthetic render branch');
assert.ok(weeklyNextRegenAtDecl?.initializer, 'weeklyNextRegenAt expression must stay in the Synthetic render branch');

const syntheticModuleSource = [
  // i18n shim: formatTimeToReset branches and rounds through t(); the shim emits
  // key:params so the branch choice and the rounded percent are asserted for real.
  'const t = (key, params) => (params ? key + ":" + JSON.stringify(params) : key);',
  // getChannelPercentage calls the Mistral summing helper; use the real module.
  read('features/system/data/mistral-quota.ts'),
  ...syntheticFuncNodes.map((node) => `export ${node.getText(badgesAst)}`),
  ...syntheticConstNodes.map((node) => `export ${node.getText(badgesAst)}`),
  `export const getSyntheticWeeklyRegenTick = (planWeekly) => ${regenTickDecl.initializer.getText(badgesAst)};`,
  `export const getSyntheticWeeklyResetAt = (qd) => { const planWeekly = qd.planWeeklyLimit; return ${weeklyNextRegenAtDecl.initializer.getText(badgesAst)}; };`,
].join('\n');

const {
  getChannelPercentage: badgePercent,
  syntheticWeeklyRegenTickPct,
  calcDurationPercent,
  formatTimeToReset: badgeFormatTimeToReset,
  getSyntheticWeeklyRegenTick,
  getSyntheticWeeklyResetAt,
} = await loadTsModule(syntheticModuleSource);

// --- Synthetic weekly badge render path (real component sources) ---

// Extract the exact Synthetic render branch from quota-badges.tsx (between the
// branch marker and the NeuralWatt branch marker), compile that production JSX,
// and render it with React SSR so the observable badge output — percent label,
// bar fill, duration marker, tooltip countdown — is asserted, not the
// disconnected expressions that feed it.
const syntheticBranchStart = badgesSource.indexOf("{isOpenaiType(channel.type) && channel.providerType === 'synthetic' &&");
const syntheticBranchEnd = badgesSource.indexOf(
  "{isOpenaiType(channel.type) && channel.providerType === 'neuralwatt' &&",
  syntheticBranchStart
);
assert.ok(syntheticBranchStart !== -1, 'Synthetic render branch should exist in quota-badges source');
assert.ok(
  syntheticBranchEnd !== -1 && syntheticBranchEnd > syntheticBranchStart,
  'the NeuralWatt branch should follow the Synthetic branch'
);
const syntheticBranchInner = badgesSource.slice(syntheticBranchStart, syntheticBranchEnd).trim();
assert.ok(syntheticBranchInner.startsWith('{isOpenaiType'), 'Synthetic branch extraction must start at the branch condition');
// The outer braces are the JSX expression-container delimiters, not JS block
// braces: drop them so the remaining expression plugs into `return (...)`.
const syntheticBranchExpr = syntheticBranchInner.slice(1, -1);
assert.ok(syntheticBranchExpr.endsWith(')'), 'Synthetic branch must end with the JSX group close');

// t + formatTimeToReset/calcDurationPercent/regen-tick constant come from the
// production source (syntheticConstNodes); the real en locale is embedded so the
// i18next-style translator inside the module interpolates {{param}} placeholders
// into final user-facing countdown text.
const enSystem = JSON.parse(read('locales/en/system.json'));
const syntheticRenderModule = [
  'const enSystem = ' + JSON.stringify(enSystem) + ';',
  'function t(key, params) {',
  '  let out = enSystem[key] ?? key;',
  '  for (const [name, value] of Object.entries(params || {})) out = out.split(`{{${name}}}`).join(String(value));',
  '  return out;',
  '}',
  ...syntheticFuncNodes.map((node) => node.getText(badgesAst)),
  ...syntheticConstNodes.map((node) => node.getText(badgesAst)),
  // Same clamping as the real shared bar, projected into data-* attributes so
  // renderToStaticMarkup output is assertable without a DOM or Radix context.
  // The transpiled branch references the classic `React.createElement` factory;
  // data: module imports share the host realm, so globalThis.React (set below
  // before the import) provides it.
  'function UsageTimeBar({ usagePercent, durationPercent, tooltip }) {',
  '  const clamped = Math.min(Math.max(usagePercent || 0, 0), 100);',
  '  const markerLeft = durationPercent === undefined ? undefined : Math.min(Math.max(durationPercent, 0), 100);',
  '  const attrs = { className: "bar" };',
  '  attrs["data-fill"] = clamped;',
  '  if (markerLeft !== undefined) attrs["data-duration"] = markerLeft;',
  '  return <div {...attrs}>{tooltip}</div>;',
  '}',
  'function Badge({ children }) { return children; }',
  'function SyntheticBadge({ channel }) {',
  '  return (' + syntheticBranchExpr + ');',
  '}',
  'export default SyntheticBadge;',
].join('\n');
const { outputText: syntheticRenderJs } = ts.transpileModule(syntheticRenderModule, {
  compilerOptions: { jsx: ts.JsxEmit.React, module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2023 },
});
globalThis.React = React;
const { default: SyntheticBadge } = await import(`data:text/javascript;base64,${Buffer.from(syntheticRenderJs).toString('base64')}`);

const syntheticChannel = (quotaData) => ({
  type: 'openai',
  providerType: 'synthetic',
  quotaStatus: { quotaData, limits: [], apiKeyQuotas: [] },
});
const REFERENCE_NOW = Date.now();
const DAY = 24 * 3600 * 1000;
const WEEK_AHEAD = new Date(REFERENCE_NOW + 6 * DAY).toISOString();

function renderSyntheticBadge(quotaData) {
  // Pin Date.now so bar fills, duration markers and countdown strings are
  // deterministic for a fixed reset offset.
  const realNow = Date.now;
  Date.now = () => REFERENCE_NOW;
  try {
    return renderToStaticMarkup(React.createElement(SyntheticBadge, { channel: syntheticChannel(quotaData) }));
  } finally {
    Date.now = realNow;
  }
}

function attrOf(html, name) {
  const m = html.match(new RegExp(`${name}="([^"]*)"`));
  return m ? m[1] : null;
}

test('Synthetic weekly badge renders the plan-only pool: percent, bar fill, elapsed marker, regen countdown', () => {
  const html = renderSyntheticBadge({ planWeeklyLimit: { percentRemaining: 30, nextRegenAt: WEEK_AHEAD, nextRegenPercent: 2 } });
  const usedPct = 100 - 30;
  // The weekly item renders with the plan-derived used percentage.
  assert.match(html, /Weekly Token Limit/);
  assert.match(html, /<span class="text-foreground font-medium">70% used<\/span>/);
  assert.equal(attrOf(html, 'data-fill'), String(usedPct));
  // The elapsed marker sits at 1/7 through the week (reset 6 days out of 7).
  assert.ok(attrOf(html, 'data-duration') !== null, 'weekly bar must carry a duration marker from nextRegenAt');
  assert.ok(Math.abs(Number(attrOf(html, 'data-duration')) - (1 / 7) * 100) < 0.01, 'marker must reflect the plan reset time');
  // The tooltip countdown uses the plan tick scaled by /100 (2 -> "2%"), not the
  // plain "Regenerates in" form — a regenerating branch or missing /100 shows up here.
  assert.match(html, /Regenerates 2% in 6d 0h/);
});

test('Synthetic weekly badge renders the legacy-only pool with the built-in regen tick', () => {
  const html = renderSyntheticBadge({ weeklyTokenLimit: { percentRemaining: 55, nextRegenAt: WEEK_AHEAD } });
  assert.match(html, /Weekly Token Limit/);
  assert.match(html, /<span class="text-foreground font-medium">45% used<\/span>/);
  assert.equal(attrOf(html, 'data-fill'), '45');
  // No plan data, so the countdown falls back to the built-in 2% regen tick.
  assert.ok(
    html.includes(`Regenerates ${Math.round(syntheticWeeklyRegenTickPct * 100)}% in 6d 0h`),
    'legacy pool must use the built-in regen tick'
  );
});

test('Synthetic weekly badge falls back to the legacy shape field by field in the rendered countdown', () => {
  const legacyAt = new Date(REFERENCE_NOW + 5 * DAY).toISOString();
  const qd = {
    planWeeklyLimit: { percentRemaining: null, nextRegenAt: WEEK_AHEAD, nextRegenPercent: null },
    weeklyTokenLimit: { percentRemaining: 55, nextRegenAt: legacyAt },
  };
  const html = renderSyntheticBadge(qd);
  // Percent is missing on the plan side, so the rendered percentage comes from the
  // legacy pool — while the plan's nextRegenAt supplies the reset time and the
  // null plan tick falls back to the built-in tick.
  assert.match(html, /<span class="text-foreground font-medium">45% used<\/span>/);
  assert.equal(attrOf(html, 'data-fill'), '45');
  assert.ok(Math.abs(Number(attrOf(html, 'data-duration')) - (1 / 7) * 100) < 0.01, 'marker must reflect the plan reset time');
  assert.match(html, /Regenerates 2% in 6d 0h/);
});

test('Synthetic weekly badge uses the legacy reset time when the plan field is missing', () => {
  const legacyAt = new Date(REFERENCE_NOW + 5 * DAY).toISOString();
  const html = renderSyntheticBadge({
    planWeeklyLimit: { percentRemaining: 50, nextRegenPercent: 3 },
    weeklyTokenLimit: { nextRegenAt: legacyAt },
  });
  // The plan percentage survives (no legacy percent to mix in) ...
  assert.match(html, /<span class="text-foreground font-medium">50% used<\/span>/);
  assert.equal(attrOf(html, 'data-fill'), '50');
  // ... but with the plan's nextRegenAt absent, the displayed countdown and the
  // elapsed marker derive from the legacy reset 5 days out, not the plan one.
  assert.ok(Math.abs(Number(attrOf(html, 'data-duration')) - (2 / 7) * 100) < 0.01, 'marker must fall back to the legacy reset time');
  assert.ok(html.includes('Regenerates 3% in 5d 0h'), 'countdown must use the legacy reset time with the plan tick');
  assert.ok(!html.includes('6d 0h'), 'the plan reset time must not leak into fallback mode');
});

test('Synthetic plan percent of zero is rendered as an explicit exhaustion, not a missing field', () => {
  const html = renderSyntheticBadge({
    planWeeklyLimit: { percentRemaining: 0, nextRegenAt: WEEK_AHEAD, nextRegenPercent: 2 },
    weeklyTokenLimit: { percentRemaining: 90, nextRegenAt: WEEK_AHEAD },
  });
  // The plan's zero beats the legacy 90%; a `??`-safe check that drops 0 would
  // render the legacy pool (10% used) instead.
  assert.match(html, /<span class="text-foreground font-medium">100% used<\/span>/);
  assert.equal(attrOf(html, 'data-fill'), '100');
  assert.match(html, /Regenerates 2% in 6d 0h/);
});

test('Synthetic plan next-regen percent 2 renders as a 2% regen tick', () => {
  const twoHoursOut = new Date(REFERENCE_NOW + 2 * 3600 * 1000).toISOString();
  const planWeekly = { percentRemaining: 50, nextRegenAt: twoHoursOut, nextRegenPercent: 2 };
  const tick = getSyntheticWeeklyRegenTick(planWeekly);
  assert.equal(tick, 0.02);
  const regenLabel = badgeFormatTimeToReset(twoHoursOut, 50, tick);
  assert.match(regenLabel, /^quota\.label\.regenerates_pct_in_time:\{"percent":2,"time":"[^"]+"\}$/);
  // Bars without data still report nothing used.
  assert.equal(badgeFormatTimeToReset(twoHoursOut, 0, tick), 'quota.label.no_usage_yet');
  // The hourly search window resolves elapsed time the same way: half an hour of a
  // one-hour budget is 50%.
  assert.equal(calcDurationPercent(3600, 1800), 50);
});

test('Synthetic badge renders the hourly search row with count, percentage, renewal', () => {
  const renewalsAhead = new Date(REFERENCE_NOW + 30 * 60 * 1000).toISOString();
  const html = renderSyntheticBadge({
    weeklyTokenLimit: { percentRemaining: 100, nextRegenAt: WEEK_AHEAD },
    search: { hourly: { limit: 250, requests: 125, renewsAt: renewalsAhead } },
  });

  assert.match(html, /Search requests/, 'search label must render');
  // Count is observable in the row header and the tooltip.
  assert.match(html, /125\/250/, 'search count must render');
  // 125/250 rounds to 50% used in the header and the tooltip.
  assert.match(html, /<span class="text-foreground font-medium">50% used<\/span>/);
  const fills = [...html.matchAll(/data-fill="([^"]*)"/g)].map((m) => Number(m[1]));
  assert.ok(fills.includes(50), `search bar must carry a 50% fill (fills: ${fills.join(',')})`);
  // The renewal countdown renders in the tooltip (30 min out is 50% of the hour).
  assert.match(html, /Resets in 30m/);
  const durations = [...html.matchAll(/data-duration="([^"]*)"/g)].map((m) => Number(m[1]));
  assert.ok(
    durations.some((v) => Math.abs(v - 50) < 0.01),
    `search bar must carry a 50% elapsed marker (markers: ${durations.join(',')})`
  );
});

test('Synthetic badge omits the hourly search row without usable counter values', () => {
  const renewalsAhead = new Date(REFERENCE_NOW + 1800000).toISOString();
  const base = renderSyntheticBadge({ weeklyTokenLimit: { percentRemaining: 100, nextRegenAt: WEEK_AHEAD } });

  const missingRequests = renderSyntheticBadge({
    weeklyTokenLimit: { percentRemaining: 100, nextRegenAt: WEEK_AHEAD },
    search: { hourly: { limit: 250, renewsAt: renewalsAhead } },
  });
  assert.doesNotMatch(missingRequests, /Search requests/, 'missing requests must omit the search row');
  assert.match(base, /Weekly Token Limit/, 'sanity: the base badge renders the weekly section');

  const zeroLimit = renderSyntheticBadge({
    weeklyTokenLimit: { percentRemaining: 100, nextRegenAt: WEEK_AHEAD },
    search: { hourly: { limit: 0, requests: 125, renewsAt: renewalsAhead } },
  });
  assert.doesNotMatch(zeroLimit, /Search requests/, 'a non-positive limit must omit the search row');
});

test('Synthetic badge percentage prefers the plan pool and falls back to the legacy pool', () => {
  // The consumer-visible battery percentage is 100 - percentRemaining; the
  // plan-only shape must win over the legacy shape.
  const planChannel = syntheticChannel({
    planWeeklyLimit: { percentRemaining: 30, nextRegenAt: WEEK_AHEAD },
    weeklyTokenLimit: { percentRemaining: 90, nextRegenAt: WEEK_AHEAD },
  });
  assert.equal(badgePercent(planChannel), 70, 'planWeeklyLimit must win over weeklyTokenLimit');

  // Without the plan shape, the legacy pool drives the percentage.
  const legacyChannel = syntheticChannel({ weeklyTokenLimit: { percentRemaining: 55, nextRegenAt: WEEK_AHEAD } });
  assert.equal(badgePercent(legacyChannel), 45, 'legacy weeklyTokenLimit must drive the percentage when the plan shape is absent');

  const planOnlyChannel = syntheticChannel({ planWeeklyLimit: { percentRemaining: 30, nextRegenAt: WEEK_AHEAD } });
  assert.equal(badgePercent(planOnlyChannel), 70, 'plan-only shape must drive the percentage');
});

test('dl.new keeps independent balances even when channels use the same API variant', () => {
  const channels = [
    { id: 'first', type: 'openai', providerType: 'dl_new', quotaStatus: { quotaData: { plan: 'basic' } } },
    { id: 'second', type: 'openai', providerType: 'dl_new', quotaStatus: { quotaData: { plan: 'pro' } } },
    { id: 'third', type: 'openai_responses', providerType: 'dl_new', quotaStatus: { quotaData: { plan: 'team' } } },
    { id: 'shared', type: 'openai', providerType: 'apertis', quotaStatus: { quotaData: {} } },
    { id: 'alias', type: 'openai_responses', providerType: 'apertis', quotaStatus: { quotaData: {} } },
  ];
  assert.deepEqual(
    groupQuotaChannels(channels).map(({ id, quotaStatus }) => [id, quotaStatus.quotaData.plan]),
    [['first', 'basic'], ['second', 'pro'], ['third', 'team'], ['shared', undefined]]
  );
});

test('dl.new partial model rows preserve counts and drive the visible percentage', async () => {
  const dlNewChannel = (quotaData) => ({
    type: 'openai',
    providerType: 'dl_new',
    quotaStatus: { quotaData, limits: [], apiKeyQuotas: [] },
  });
  assert.equal(
    badgePercent(
      dlNewChannel({
        models: [
          { percent: 100 },
          { model: 'model-a', percent: 31, counted_used: 310 },
          { model: 'model-b', percent: 85, counted_tokens_per_week: 2000 },
          { model: 'model-c', percent: 0, counted_used: 0, counted_tokens_per_week: 500 },
        ],
      })
    ),
    85,
    'unnamed rows cannot drive the battery, while a named zero percent remains valid'
  );
  assert.equal(badgePercent(dlNewChannel({ models: [{ percent: 100 }, { model: 'outside-plan', counted_used: 42 }] })), undefined);
  assert.equal(badgePercent(dlNewChannel({})), undefined);
  assert.equal(badgePercent(dlNewChannel({ models: [{ model: 'unused', percent: 0 }] })), 0);

  const startMarker = '{isDLNewChannel(channel) && (';
  const start = badgesSource.indexOf(startMarker);
  const end = badgesSource.indexOf('{isZenmuxType(channel.type) && (', start);
  assert.ok(start !== -1 && end > start, 'dl.new popover branch must remain before ZenMux');
  const branchExpr = badgesSource.slice(start, end).trim().slice(1, -1);
  const loadDLNewPopover = async (localeTable) => {
    const dlNewRenderModule = [
      'const table = ' + JSON.stringify(localeTable) + ';',
      'function t(key, params) {',
      '  let out = table[key] ?? key;',
      '  for (const [name, value] of Object.entries(params || {})) out = out.split(`{{${name}}}`).join(String(value));',
      '  return out;',
      '}',
      ...syntheticFuncNodes
        .filter((node) => ['isOpenaiType', 'isDLNewChannel'].includes(node.name.text))
        .map((node) => node.getText(badgesAst)),
      ...syntheticConstNodes
        .filter((node) => /formatTokenCount|formatTimeToReset|getDurationPercent/.test(node.getText(badgesAst)))
        .map((node) => node.getText(badgesAst)),
      ...badgesAst.statements
        .filter((node) => ts.isFunctionDeclaration(node) && ['getDurationPercent', 'formatTokenCount'].includes(node.name?.text))
        .map((node) => node.getText(badgesAst)),
      'function UsageTimeBar({ usagePercent, durationPercent, tooltip }) {',
      '  return <div data-fill={usagePercent} data-duration={durationPercent}>{tooltip}</div>;',
      '}',
      'function Badge({ children }) { return children; }',
      'export default function DLNewPopover({ channel }) {',
      '  return ' + branchExpr + ';',
      '}',
    ].join('\n');
    const { outputText } = ts.transpileModule(dlNewRenderModule, {
      compilerOptions: { jsx: ts.JsxEmit.React, module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2023 },
    });
    const { default: DLNewPopover } = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`);
    return DLNewPopover;
  };
  const zhSystem = JSON.parse(read('locales/zh-CN/system.json'));
  const DLNewPopover = await loadDLNewPopover(enSystem);
  const DLNewPopoverZh = await loadDLNewPopover(zhSystem);
  const renderDLNewPopover = (Component) => {
    const realNow = Date.now;
    Date.now = () => REFERENCE_NOW;
    try {
      return renderToStaticMarkup(
        React.createElement(Component, {
          channel: dlNewChannel({
            plan: 'pro',
            week: { start: new Date(REFERENCE_NOW - DAY / 2).toISOString(), resets_at: WEEK_AHEAD },
            models: [
              { percent: 100 },
              { model: 'model-a', percent: 31, counted_used: 310 },
              { model: 'model-b', state: 'warning', percent: 85, counted_tokens_per_week: 2000 },
              { model: 'model-c', state: 'ok', percent: 0, counted_used: 0, counted_tokens_per_week: 500 },
              { model: 'model-d', counted_used: 42 },
              { model: 'model-e', state: 'used_up', percent: 144, counted_used: 184_400_000, counted_tokens_per_week: 128_200_000 },
            ],
          }),
        })
      );
    } finally {
      Date.now = realNow;
    }
  };
  const html = renderDLNewPopover(DLNewPopover);
  const htmlZh = renderDLNewPopover(DLNewPopoverZh);
  assert.doesNotMatch(html, /0 \/ 310|310 \/ 0|0 \/ 2\.0K|2\.0K \/ 0/);
  assert.doesNotMatch(html, />OK<|quota\.label\.dlnew\.state\.ok/);
  assert.match(html, />Warning</);
  assert.match(html, />Used up</);
  assert.match(html, /310 used/);
  assert.match(html, /2\.0K limit/);
  assert.match(html, /0 \/ 500/);
  assert.match(html, /144% used/, 'usage above 100% stays visible');
  assert.match(html, /184\.4M \/ 128\.2M/);
  assert.match(html, /42 used/);
  assert.equal((html.match(/>N\/A</g) || []).length, 1, 'a row without a percentage shows one unavailable marker');
  assert.match(html, /Resets in 6d 0h/);
  assert.equal((html.match(/Resets in/g) || []).length, 1, 'the weekly reset countdown must not repeat its prefix');
  assert.doesNotMatch(html, /Resets in:/);
  assert.match(htmlZh, /已用 310/);
  assert.match(htmlZh, /上限 2\.0K/);
  assert.match(html, /data-fill="0"/, 'a real zero percent must render a bar');
  assert.doesNotMatch(html, />100</, 'the unnamed 100 percent row must not render');
});

// --- Period quota rows: provider-reported vs log-derived source (production sources) ---

// The period quota rows come from `quotaData._limits`; `periodStart` is the
// marker of a log-derived row because only limits the backend priced from
// usage logs carry one (provider-reported money replaces the estimate). The
// component must pick its tooltip wording per row source, and mark rows when
// a channel mixes both. Extract the exact production function and render it
// SSR against the real en locale, the same way the Synthetic branch tests do.
const enCurrencies = JSON.parse(read('locales/en/currencies.json'));
const periodQuotaFuncNames = ['periodMoneyIsProviderReported', 'PeriodQuotaEstimate'];
const periodQuotaFuncNodes = [...badgesAst.statements].filter(
  (node) => ts.isFunctionDeclaration(node) && periodQuotaFuncNames.includes(node.name?.text)
);
assert.equal(periodQuotaFuncNodes.length, periodQuotaFuncNames.length, 'period quota components must stay in quota-badges.tsx');
const windowLabelKeysDecl = [...badgesAst.statements].find(
  (node) =>
    ts.isVariableStatement(node) &&
    node.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === 'WINDOW_LABEL_KEYS')
);
assert.ok(windowLabelKeysDecl, 'WINDOW_LABEL_KEYS must stay in quota-badges.tsx');

const enPeriodQuota = { ...enSystem, ...enCurrencies };
const periodQuotaRenderModule = [
  'const table = ' + JSON.stringify(enPeriodQuota) + ';',
  'function t(key, params) {',
  '  let out = table[key] ?? key;',
  '  if (key === "currencies.format") {',
  '    out = new Intl.NumberFormat(params?.locale || "en-US", { style: "currency", currency: params?.currency || "USD", minimumFractionDigits: params?.minimumFractionDigits, maximumFractionDigits: params?.maximumFractionDigits }).format(params?.val ?? 0);',
  '  } else {',
  '    for (const [name, value] of Object.entries(params || {})) out = out.split(`{{${name}}}`).join(String(value));',
  '  }',
  '  return out;',
  '}',
  '// Prop-style shims render children as-is, so the tooltip and label strings reach the SSR markup.',
  'function Tooltip({ children }) { return children; }',
  'function TooltipTrigger({ children }) { return children; }',
  'function TooltipContent({ children }) { return children; }',
  'function useTranslation() { return { t, i18n: { language: "en" } }; }',
  'function useGeneralSettings() { return { data: { currencyCode: "EUR" } }; }',
  windowLabelKeysDecl.getText(badgesAst),
  ...periodQuotaFuncNodes.map((node) => node.getText(badgesAst)),
  'function PeriodQuotaRow({ limits, currency }) { return <PeriodQuotaEstimate limits={limits} currency={currency} />; }',
  'export default PeriodQuotaRow;',
].join('\n');
const { outputText: periodQuotaRenderJs } = ts.transpileModule(periodQuotaRenderModule, {
  compilerOptions: { jsx: ts.JsxEmit.React, module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2023 },
});
const { default: PeriodQuotaRow } = await import(`data:text/javascript;base64,${Buffer.from(periodQuotaRenderJs).toString('base64')}`);

const renderPeriodQuota = (limits, currency) =>
  renderToStaticMarkup(React.createElement(PeriodQuotaRow, { limits, currency }))
    // renderToStaticMarkup HTML-escapes text; the hint assertions compare against
    // the plain locale strings.
    .replace(/&#x27;/g, "'")
    .replace(/&amp;/g, '&');

// Log-derived rows look like the windows the backend prices from usage logs
// (a pinned periodStart plus the ratio-aggregated money).
const logLimit = { window: '7d', periodStart: '2026-10-17T00:00:00Z', periodCost: 4.2, periodQuota: 21 };
// Provider-reported rows look like Synthetic's weekly pool: money without any
// window start, because the pool regenerates in ticks rather than resetting.
const providerLimit = { window: 'weekly', periodCost: 0.03, periodQuota: 10.5 };

test('period quota rows from usage logs keep the original log-derived hint', () => {
  const html = renderPeriodQuota([logLimit]);
  const hint = enSystem['quota.label.period_quota_hint'];
  assert.match(html, new RegExp(hint.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')), 'log-only rows must show the log-derived hint');
  assert.ok(!html.includes(enSystem['quota.label.period_quota_hint_provider']), 'log-only rows must not show the provider hint');
  assert.ok(!html.includes('reported by provider'), 'log-only rows must not carry a provider source mark');
  // The money formatting is untouched by the source split (no explicit currency
  // falls back to the configured display currency, the test stand-in being EUR).
  assert.match(html, /€4\.20 used \/ ≈ €21\.00/);
});

test('provider-reported period money shows the provider-reported hint', () => {
  const html = renderPeriodQuota([providerLimit], 'USD');
  const hint = enSystem['quota.label.period_quota_hint_provider'];
  assert.match(html, new RegExp(hint.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')), 'provider-only rows must show the provider-reported hint');
  assert.ok(!html.includes(enSystem['quota.label.period_quota_hint']), 'provider-only rows must not show the generic log-derived hint');
  assert.ok(!html.includes('reported by provider'), 'a single-source channel does not need per-row source marks');
  // Synthetic reported money renders in USD, matching the provider currency.
  assert.match(html, /\$0\.03 used \/ ≈ \$10\.50/);
});

test('mixed period quota rows get the dual-source hint and per-row provider marks', () => {
  const html = renderPeriodQuota([logLimit, providerLimit]);
  const mixedHint = enSystem['quota.label.period_quota_hint_mixed'];
  assert.match(html, new RegExp(mixedHint.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')), 'mixed rows must show the dual-source hint');
  // Both window labels render, but only the provider-reported row carries the
  // source attribution.
  assert.match(html, /Weekly window · reported by provider/);
  assert.match(html, /7d window(?! · reported)/);
  assert.equal((html.match(/reported by provider/g) || []).length, 1, 'exactly the provider-reported row is marked');
});

test('period quota block is absent without priced rows and unpriced limits render nothing', () => {
  assert.equal(renderPeriodQuota([]), '', 'no limits: no block');
  assert.equal(renderPeriodQuota([{ window: 'search_hourly', usageRatio: 0.5 }]), '', 'a limit without period money is not a priced row');
});

test('period quota hint keys are aligned between en and zh-CN locales', () => {
  const zhSystem = JSON.parse(read('locales/zh-CN/system.json'));
  for (const key of [
    'quota.label.period_quota_hint',
    'quota.label.period_quota_hint_provider',
    'quota.label.period_quota_hint_mixed',
    'quota.label.period_quota_provider_source',
  ]) {
    assert.ok(typeof enSystem[key] === 'string' && enSystem[key].length > 0, `en/system.json missing ${key}`);
    assert.ok(typeof zhSystem[key] === 'string' && zhSystem[key].length > 0, `zh-CN/system.json missing ${key}`);
  }
  // The generic key is the log-derived wording again; the provider explanation
  // no longer lives in it.
  assert.match(enSystem['quota.label.period_quota_hint'], /Estimated from the cost AxonHub logged/);
  assert.doesNotMatch(enSystem['quota.label.period_quota_hint'], /reports the window's money/);
  assert.match(zhSystem['quota.label.period_quota_hint'], /AxonHub 记录/);
});

// Compile the production account list, bars and the affected QuotaRow branches.
// Only translations and tooltip portals are replaced, as in the render harnesses
// above; percentages, ownership filtering, reset markers and JSX are production code.
const apiKeyFunctionNames = [
  'CodexCreditBalance',
  'isResetCreditUnexpired',
  'APIKeyQuotaList',
  'MistralQuotaList',
  'MistralKeyDetails',
  'APIKeyQuotaDetails',
  'APIKeyBalanceRows',
  'UsageTimeBar',
  'getDurationPercent',
  'getLimitDurationPercent',
  'quotaWindowLabel',
  'quotaPercentClass',
  'quotaAccountState',
  'quotaWindowCreditAmounts',
  'periodMoneyIsProviderReported',
  'PeriodQuotaEstimate',
];
const apiKeyFunctionNodes = badgesAst.statements.filter(
  (node) => ts.isFunctionDeclaration(node) && apiKeyFunctionNames.includes(node.name?.text)
);
assert.equal(apiKeyFunctionNodes.length, apiKeyFunctionNames.length);
const statusLabelsNode = badgesAst.statements.find(
  (node) =>
    ts.isVariableStatement(node) && node.declarationList.declarations.some((decl) => decl.name.getText(badgesAst) === 'STATUS_LABELS')
);
const quotaDataAst = ts.createSourceFile('quotas.ts', read('features/system/data/quotas.ts'), ts.ScriptTarget.Latest, true);
const quotaParserNodes = quotaDataAst.statements.filter(
  (node) =>
    ts.isFunctionDeclaration(node) &&
    ['formatCodexCreditBalance', 'formatQuotaBalance', 'parseQuotaBalances', 'optionalNumber', 'optionalString'].includes(node.name?.text)
);
assert.equal(quotaParserNodes.length, 5);
const quotaRowNode = badgesAst.statements.find((node) => ts.isFunctionDeclaration(node) && node.name?.text === 'QuotaRow');
const quotaReturn = quotaRowNode.body.statements.find(ts.isReturnStatement).expression;
const quotaJsx = ts.isParenthesizedExpression(quotaReturn) ? quotaReturn.expression : quotaReturn;
const affectedQuotaBranches = quotaJsx.children.filter((node) => {
  if (!ts.isJsxExpression(node) || !node.expression || !ts.isBinaryExpression(node.expression)) return false;
  const condition = node.expression.left.getText(badgesAst);
  return (
    /quota\.apiKeyQuotas\.length > \d/.test(condition) ||
    [
      "channel.type === 'codex'",
      "channel.type === 'opencode_go'",
      "channel.type === 'zhipu'",
      "channel.type === 'deepseek'",
      'isMistralChannelType(channel.type)',
    ].some((provider) => condition.includes(provider))
  );
});
assert.equal(affectedQuotaBranches.length, 7);
const apiKeyRenderModule = [
  'const table = ' + JSON.stringify(enPeriodQuota) + ';',
  'function t(key, params) {',
  // currencies.format is the shared i18next currency formatter; mirror it with Intl.
  '  if (key === "currencies.format") return new Intl.NumberFormat(params.locale, { style: "currency", currency: params.currency, minimumFractionDigits: params.minimumFractionDigits, maximumFractionDigits: params.maximumFractionDigits }).format(params.val);',
  '  let out = table[key] ?? params?.defaultValue ?? key;',
  '  for (const [name, value] of Object.entries(params || {})) out = out.split(`{{${name}}}`).join(String(value));',
  '  return out;',
  '}',
  'const { useState, useId } = React;',
  'function useTranslation() { return { t, i18n: { language: "en" } }; }',
  'function useGeneralSettings() { return { data: { currencyCode: "USD" } }; }',
  'function Button({ disabled, children }) { return <button disabled={disabled}>{children}</button>; }',
  'function Zap() { return null; }',
  'const isResetting = false, handleResetCodexQuota = () => {};',
  read('features/system/data/mistral-quota.ts'),
  'function Tooltip({ children }) { return children; }',
  'function TooltipTrigger({ children }) { return children; }',
  'function TooltipContent({ children }) { return <div data-tooltip="true">{children}</div>; }',
  statusLabelsNode.getText(badgesAst),
  windowLabelKeysDecl.getText(badgesAst),
  syntheticFuncNodes.find((node) => node.name.text === 'isOpenaiType').getText(badgesAst),
  ...syntheticConstNodes
    .filter((node) =>
      node.declarationList.declarations.some((decl) => ['calcDurationPercent', 'formatTimeToReset'].includes(decl.name.getText(badgesAst)))
    )
    .map((node) => node.getText(badgesAst)),
  ...quotaParserNodes.map((node) => node.getText(quotaDataAst)),
  ...apiKeyFunctionNodes.map((node) => node.getText(badgesAst)),
  'export default function QuotaDetails({ channel }) {',
  '  const quota = channel.quotaStatus;',
  '  const status = quota.status;',
  '  return <>' + affectedQuotaBranches.map((node) => node.getText(badgesAst)).join('\n') + '</>;',
  '}',
  'export { APIKeyQuotaDetails, APIKeyBalanceRows, MistralQuotaList, MistralKeyDetails, quotaAccountState };',
].join('\n');
const { outputText: apiKeyRenderJs } = ts.transpileModule(apiKeyRenderModule, {
  compilerOptions: { jsx: ts.JsxEmit.React, module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2023 },
});
const {
  default: QuotaDetails,
  APIKeyQuotaDetails,
  APIKeyBalanceRows,
  MistralQuotaList,
  MistralKeyDetails,
  quotaAccountState,
} = await import(`data:text/javascript;base64,${Buffer.from(apiKeyRenderJs).toString('base64')}`);
const API_KEY_NOW = Date.UTC(2026, 10, 12, 12);
const API_KEY_RESET = new Date(API_KEY_NOW + 2 * 3600 * 1000).toISOString();
const API_KEY_START = new Date(API_KEY_NOW - 2 * 3600 * 1000).toISOString();

function keyAccount(index, overrides = {}) {
  return {
    ref: `opaque-key-ref-${index}`,
    index,
    suffix: 'same',
    disabled: false,
    quotaDisabled: false,
    status: 'available',
    ready: true,
    limits: [],
    balances: [],
    quotaData: {},
    ...overrides,
  };
}

function keyWindow(window, usageRatio, status, nextResetAt = API_KEY_RESET) {
  return {
    type: 'token',
    window,
    usageRatio,
    status: status ?? (usageRatio === 1 ? 'exhausted' : usageRatio >= 0.8 ? 'warning' : 'available'),
    ready: (status ?? (usageRatio === 1 ? 'exhausted' : 'available')) !== 'exhausted',
    periodStart: API_KEY_START,
    nextResetAt,
  };
}

// One window per offset day, so collapsed-meter assertions can distinguish
// which window's reset marker was rendered.
const RESET_5H = new Date(API_KEY_NOW + 3 * 60 * 60 * 1000).toISOString();
const RESET_WEEKLY = new Date(API_KEY_NOW + 4 * 24 * 60 * 60 * 1000).toISOString();
const RESET_MONTHLY = new Date(API_KEY_NOW + 23 * 24 * 60 * 60 * 1000).toISOString();

function perKeyChannel(
  accounts,
  { type = 'opencode_go', providerType = 'opencode_go', status = 'available', limits = [], quotaData = {} } = {}
) {
  return { id: 'fixture-channel', type, providerType, quotaStatus: { status, quotaData, limits, apiKeyQuotas: accounts } };
}

function renderKeyDetails(channel) {
  const realNow = Date.now;
  Date.now = () => API_KEY_NOW;
  try {
    return renderToStaticMarkup(React.createElement(QuotaDetails, { channel }));
  } finally {
    Date.now = realNow;
  }
}

function renderKeyDetailsExpanded(accounts) {
  const realNow = Date.now;
  Date.now = () => API_KEY_NOW;
  try {
    return renderToStaticMarkup(React.createElement(APIKeyQuotaDetails, { accounts, formatTimeToReset: badgeFormatTimeToReset }));
  } finally {
    Date.now = realNow;
  }
}

test('Codex shows extra credits alongside exhausted usage without enabling a quota reset', () => {
  const channel = perKeyChannel([], {
    type: 'codex',
    status: 'exhausted',
    limits: [keyWindow('5h', 1)],
    quotaData: {
      rate_limit: { primary_window: { used_percent: 100 } },
      credits: { has_credits: true, unlimited: false, balance: '12.3456' },
      _resets: { supported: true, resets: [] },
    },
  });
  assert.equal(badgePercent(channel), 100);
  const html = renderKeyDetails(channel);
  assert.match(html, /100% used.*Credit balance.*12\.3456 Credits.*Available resets.*0 remaining/);
  assert.match(html, /<button disabled="">Reset quota now<\/button>/);
  assert.doesNotMatch(html, /\$|USD/);
});

for (const [balance, expected] of [
  [0, '0'],
  ['0.00000', '0'],
  ['-0.0000', '0'],
  ['-0e-12', '0'],
  ['0.0000000000000000123456789', '<0.0001'],
  [0.00009999, '<0.0001'],
  ['0.000099999999999999999999', '<0.0001'],
  ['1e-325', '<0.0001'],
  ['9.999999999999999999e-5', '<0.0001'],
  ['0.0001', '0.0001'],
  ['1.0000E-4', '0.0001'],
  ['100e-6', '0.0001'],
  ['0.000012345E+1', '0.0001'],
  [0.00014, '0.0001'],
  ['12.340000', '12.34'],
  ['12.34565', '12.3457'],
  ['1.234565e1', '12.3457'],
  [9.99999, '10'],
]) {
  test(`Codex displays the balance ${balance} as ${expected} Credits`, () => {
    const html = renderKeyDetails(perKeyChannel([], { type: 'codex', quotaData: { credits: { balance } } }));
    assert.ok(html.includes(`>${expected.replace('<', '&lt;')} Credits<`));
  });
}

test('Codex credit display distinguishes unknown, unlimited and legacy data', () => {
  const render = (quotaData) => renderKeyDetails(perKeyChannel([], { type: 'codex', quotaData }));
  for (const quotaData of [{}, { credits: null }]) {
    assert.doesNotMatch(render(quotaData), /Credit balance/);
  }
  for (const balance of [undefined, null, '', ' ', 'invalid', '1e-', '1e999', Infinity]) {
    const html = render({ credits: { has_credits: false, balance } });
    assert.match(html, /Credit balance.*>Unknown</);
    assert.doesNotMatch(html, /0 Credits/);
  }
  assert.match(render({ credits: { has_credits: true } }), /Available \(balance unknown\)/);
  assert.match(render({ credits: { unlimited: true, balance: '0' } }), /Credit balance.*>Unlimited</);
});

test('Codex balances use the Credits unit in both locales', () => {
  const zhSystem = JSON.parse(read('locales/zh-CN/system.json'));
  assert.equal(enSystem['quota.codex.creditBalance'], 'Credit balance');
  assert.equal(zhSystem['quota.codex.creditBalance'], '积分余额');
  for (const locale of [enSystem, zhSystem]) {
    assert.ok(locale['quota.codex.balanceUnknown']);
    assert.equal(locale['quota.codex.creditBalanceValue'], '{{balance}} Credits');
  }
});

test('the collapsed per-key view shows one capacity meter per window and hides key rows', () => {
  const accounts = [
    keyAccount(1, {
      status: 'exhausted',
      ready: false,
      disabled: true,
      quotaDisabled: true,
      limits: [keyWindow('5h', 1), keyWindow('weekly', 0.21), keyWindow('monthly', 0.31)],
    }),
    keyAccount(2, {
      limits: [
        keyWindow('5h', 0.12, undefined, RESET_5H),
        keyWindow('weekly', 0.3, undefined, RESET_WEEKLY),
        keyWindow('monthly', 0.35, undefined, RESET_MONTHLY),
      ],
    }),
  ];
  const html = renderKeyDetails(perKeyChannel(accounts));

  // A parked key cannot serve, so channel usage comes from the healthy key
  // alone: three meters, one per rate window, and no per-key rows until asked.
  assert.equal((html.match(/cursor-default pb-1\.5/g) || []).length, 3, 'one capacity meter per window in the collapsed view');
  assert.doesNotMatch(html, /Key #/, 'per-key rows mount only when the disclosure opens');
  assert.match(html, /aria-expanded="false"/, 'the disclosure starts closed');
  assert.match(html, /aria-controls="[^"]+-per-key-detail"/, 'the disclosure names the panel it opens');
  assert.match(html, /id="[^"]+-per-key-detail" hidden=""/, 'the named panel exists and is hidden while closed');
  assert.match(html, /Show per-key detail \(2\)/);
  assert.match(html, /1 of 2 accounts usable/, 'an exhausted key is not usable capacity');
  assert.match(html, /1 exhausted/);

  for (const [window, percent] of [
    ['5h window', 12],
    ['Weekly window', 30],
    ['Monthly window', 35],
  ]) {
    const row = `${window}</span><span class="shrink-0 font-normal tabular-nums [^"]*">${percent}%`;
    assert.match(html, new RegExp(row), `usage is the serviceable keys' average for ${window}`);
  }
  assert.doesNotMatch(html, /100%/, 'the parked key cannot set channel usage');
  assert.doesNotMatch(html, /opaque-key-ref-/, 'opaque references are React keys, not visible identifiers');
});

test('a fresh zero-usage key cannot hide the pool average in the collapsed view', () => {
  // Mirrors the field report: one unused account among working ones. Averaging
  // the serviceable keys keeps the meter at the pool's real usage instead of
  // the fresh key's zero.
  const accounts = [
    keyAccount(1, { limits: [keyWindow('5h', 0.03), keyWindow('weekly', 0.14), keyWindow('monthly', 0.57)] }),
    keyAccount(2, { limits: [keyWindow('5h', 0.03), keyWindow('weekly', 0.21), keyWindow('monthly', 0.35)] }),
    keyAccount(3, { limits: [keyWindow('5h', 0.02), keyWindow('weekly', 0.16), keyWindow('monthly', 0.31)] }),
    keyAccount(4, { limits: [keyWindow('5h', 0.03), keyWindow('weekly', 0.13), keyWindow('monthly', 0.29)] }),
    keyAccount(5, { limits: [keyWindow('5h', 0), keyWindow('weekly', 0), keyWindow('monthly', 0)] }),
  ];
  const html = renderKeyDetails(perKeyChannel(accounts));

  assert.match(html, /5 of 5 accounts usable/);
  for (const [window, percent] of [
    ['5h window', 2],
    ['Weekly window', 13],
    ['Monthly window', 30],
  ]) {
    const row = `${window}</span><span class="shrink-0 font-normal tabular-nums [^"]*">${percent}%`;
    assert.match(html, new RegExp(row), `the ${window} meter averages the pool, not the fresh key`);
  }
  assert.doesNotMatch(
    html,
    /window<\/span><span class="shrink-0 font-normal tabular-nums [^"]*">0%/,
    "no window reads the fresh key's zero"
  );
});

test('expanded details show every key with all of its window bars aligned across keys', () => {
  const accounts = [
    keyAccount(1, {
      status: 'exhausted',
      ready: false,
      disabled: true,
      quotaDisabled: true,
      limits: [keyWindow('5h', 1), keyWindow('weekly', 0.21), keyWindow('monthly', 0.31)],
    }),
    keyAccount(2, { limits: [keyWindow('5h', 0.12), keyWindow('weekly', 0.3), keyWindow('monthly', 0.35)] }),
  ];
  const html = renderKeyDetailsExpanded(accounts);

  assert.match(html, /Key #1 · \*\*\*\*same/);
  assert.match(html, /Key #2 · \*\*\*\*same/);
  assert.equal((html.match(/cursor-default pb-1\.5/g) || []).length, 6, 'both keys render every window bar');

  for (const [index, percents] of [
    [0, [100, 21, 31]],
    [1, [12, 30, 35]],
  ]) {
    for (const [windowIndex, window] of ['5h window', 'Weekly window', 'Monthly window'].entries()) {
      const row = `${window}</span><span class="shrink-0 font-normal tabular-nums [^"]*">${percents[windowIndex]}%`;
      assert.match(html, new RegExp(row), `key ${index + 1} shows ${window} with its own percentage`);
    }
  }

  assert.match(html, /style="left:50%"/, 'the real bars keep the elapsed-window marker');
  assert.ok(html.indexOf('Key #1') < html.indexOf('Key #2'), 'keys retain configured order');
});

const translate = (key) => enSystem[key] ?? key;

test('key state separates ownership from the latest observation', () => {
  const parkedExhausted = keyAccount(1, {
    status: 'exhausted',
    ready: false,
    disabled: true,
    quotaDisabled: true,
    limits: [keyWindow('5h', 1)],
  });
  const parkedFailed = keyAccount(2, {
    status: 'exhausted',
    ready: false,
    disabled: true,
    quotaDisabled: true,
    errorCode: 'check_failed',
    limits: [keyWindow('5h', 1)],
  });
  const manualDisabled = keyAccount(3, { disabled: true, limits: [keyWindow('5h', 0.6)] });
  const healthy = keyAccount(4, { limits: [keyWindow('5h', 0.1)] });

  assert.deepEqual(
    quotaAccountState(translate, parkedExhausted),
    {
      label: 'Quota exhausted',
      className: 'text-amber-700 dark:text-amber-500',
    },
    'the parked-and-exhausted key says one thing, not the same thing twice'
  );
  assert.deepEqual(
    quotaAccountState(translate, parkedFailed),
    {
      label: 'Check failed · Quota exhausted',
      className: 'text-red-600 dark:text-red-400',
    },
    'a failed check outranks the parked label and keeps its urgency'
  );
  assert.deepEqual(
    quotaAccountState(translate, manualDisabled),
    {
      label: 'Available · Disabled',
      className: 'text-amber-700 dark:text-amber-500',
    },
    'manual disable keeps the observation and flags ownership'
  );
  assert.deepEqual(quotaAccountState(translate, healthy), {
    label: 'Available',
    className: 'text-muted-foreground',
  });

  const html = renderKeyDetailsExpanded([parkedExhausted, parkedFailed, healthy]);
  assert.match(html, /1 · \*\*\*\*same<\/span><span class="shrink-0 text-\[11px\] text-amber[^"]*">Quota exhausted</);
  assert.match(html, /2 · \*\*\*\*same<\/span><span class="shrink-0 text-\[11px\] text-red[^"]*">Check failed · Quota exhausted</);
  assert.match(html, /4 · \*\*\*\*same<\/span><span class="shrink-0 text-\[11px\] text-muted-foreground">Available</);
});

test('quota-disabled keys stay in the details while only manually disabled keys hide behind the toggle', () => {
  const accounts = [
    keyAccount(1, { disabled: true, quotaDisabled: true, status: 'exhausted', ready: false, limits: [keyWindow('5h', 1)] }),
    keyAccount(2, { disabled: true, limits: [keyWindow('5h', 0.1)] }),
    keyAccount(3, { status: 'warning', limits: [keyWindow('5h', 0.85)] }),
  ];
  const collapsed = renderKeyDetails(perKeyChannel(accounts));

  assert.match(collapsed, /1 of 3 accounts usable/, 'both the parked key and the manual one are out of capacity');
  assert.match(collapsed, /1 exhausted/);
  // Capacity skips parked keys, so only the warning key can set it.
  assert.match(collapsed, /5h window<\/span><span class="shrink-0 font-normal tabular-nums [^"]*">85%/);
  assert.doesNotMatch(collapsed, /Key #/, 'keys stay behind the disclosure');

  const details = renderKeyDetailsExpanded(accounts);
  assert.match(details, /Show disabled \(1\)/, 'only the manually disabled key is counted as hidden');
  assert.match(details, /Key #1 · \*\*\*\*same/);
  assert.match(details, /Quota exhausted/);
  assert.doesNotMatch(details, /Key #2/, 'the manually disabled key starts hidden');
  assert.match(details, /Key #3 · \*\*\*\*same/);
  assert.ok(details.indexOf('Key #1') < details.indexOf('Key #3'), 'visible keys retain configured order');
});

test('unknown and failed per-key accounts show unavailable and error text without a fabricated zero percent', () => {
  const accounts = [
    keyAccount(1, { status: 'unknown', ready: false, limits: [keyWindow('5h', 0, 'unknown')] }),
    keyAccount(2, { status: 'unknown', ready: false, errorCode: 'check_failed' }),
  ];
  const html = renderKeyDetails(perKeyChannel(accounts, { status: 'unknown' }));
  assert.match(html, /0 of 2 accounts usable/);
  assert.equal((html.match(/cursor-default pb-1\.5/g) || []).length, 0, 'unreadable keys invent no capacity meters');

  const details = renderKeyDetailsExpanded(accounts);
  assert.match(details, /Key #1/);
  assert.match(details, />N\/A</);
  assert.match(details, /Key #2/);
  assert.match(details, /Check failed/);
  assert.doesNotMatch(details, /(?:^|[^\d])0%/);
  assert.doesNotMatch(details, /cursor-default pb-1\.5/, 'unavailable observations never get usage bars');
});

test('balance-only accounts keep their money rows and gain no fake bars', () => {
  const deepseek = renderKeyDetails(
    perKeyChannel(
      [
        keyAccount(1, {
          balances: [
            { currency: 'CNY', total: 110, granted: 10, topped_up: 100 },
            { currency: 'USD', total: 5 },
          ],
        }),
        keyAccount(2, { status: 'exhausted', ready: false, balances: [{ currency: 'USD', total: 0 }] }),
        keyAccount(3, { disabled: true, balances: [{ currency: 'USD', total: 1 }] }),
      ],
      { type: 'deepseek', providerType: 'deepseek', quotaData: { _balances: [{ currency: 'USD', total: 999 }] } }
    )
  );
  assert.match(deepseek, /CNY 110\.00/);
  assert.match(deepseek, /USD 5\.00/);
  assert.match(deepseek, /Granted balance/);
  assert.match(deepseek, /Topped-up balance/);
  assert.match(deepseek, /1 of 3 accounts usable/, 'the empty key is not usable capacity');
  assert.match(deepseek, /Show disabled \(1\)/, 'money-only channels can still reveal their hidden key');
  assert.doesNotMatch(deepseek, /999\.00|cursor-default pb-1\.5|\d+%/);
});

test('all supported channel variants use the same per-key details and short keys expose no suffix', () => {
  for (const type of [
    'opencode_go',
    'opencode_go_anthropic',
    'zhipu',
    'zhipu_anthropic',
    'zai',
    'zai_anthropic',
    'deepseek',
    'deepseek_anthropic',
    'openai',
    'openai_responses',
  ]) {
    const providerType = type.startsWith('openai') ? 'deepseek' : type.replace('_anthropic', '');
    const accounts = [keyAccount(1, { suffix: '', limits: [keyWindow('5h', 0.2)] }), keyAccount(2, { limits: [keyWindow('5h', 0.3)] })];
    const collapsed = renderKeyDetails(perKeyChannel(accounts, { type, providerType }));
    assert.match(collapsed, /2 of 2 accounts usable/, type);
    assert.match(collapsed, /Show per-key detail \(2\)/, type);

    const details = renderKeyDetailsExpanded(accounts);
    assert.match(details, />Key #1<\/span>/, type);
    assert.match(details, /Key #2 · \*\*\*\*same/, type);
    assert.doesNotMatch(details, /Key #1 ·/, 'a short key has no suffix to display');
  }
});

test('a single key keeps the native window rows instead of an account summary', () => {
  const limits = [keyWindow('5h', 0.12), keyWindow('weekly', 0.3), keyWindow('monthly', 0.35)];
  const html = renderKeyDetails(perKeyChannel([keyAccount(1, { limits })], { limits }));

  // One key has nothing to compare across, so the channel keeps the per-window
  // bars it always published and gains no summary or disclosure.
  assert.equal((html.match(/cursor-default pb-1\.5/g) || []).length, 3);
  assert.match(html, /5h window/);
  assert.match(html, /12% used/);
  assert.doesNotMatch(html, /accounts usable|Show per-key detail|aria-expanded|Key #/);
});

test('an exhausted key with a roomy window cannot set channel capacity', () => {
  // ignore_quota releases the parked key, so it is enabled but exhausted: its
  // low-usage weekly window must not become the channel's weekly capacity.
  const exhausted = keyAccount(1, { status: 'exhausted', ready: false, limits: [keyWindow('5h', 1), keyWindow('weekly', 0.1)] });
  const healthy = keyAccount(2, { limits: [keyWindow('5h', 0.4), keyWindow('weekly', 0.5)] });
  const html = renderKeyDetails(perKeyChannel([exhausted, healthy]));

  assert.match(html, /5h window<\/span><span class="shrink-0 font-normal tabular-nums [^"]*">40%/);
  assert.match(html, /Weekly window<\/span><span class="shrink-0 font-normal tabular-nums [^"]*">50%/);
  assert.doesNotMatch(html, /tabular-nums[^>]*">10%/, 'the exhausted key does not supply capacity');
});

test('a pool with no current observation reports an unknown battery instead of 0%', () => {
  const unknown = keyAccount(1, { status: 'unknown', ready: false, limits: [keyWindow('5h', 0, 'unknown')] });
  const failed = keyAccount(2, { status: 'unknown', ready: false, errorCode: 'check_failed' });

  assert.equal(badgePercent(perKeyChannel([unknown, failed], { status: 'unknown' })), undefined);
  assert.equal(badgePercent(perKeyChannel([keyAccount(3, { limits: [keyWindow('5h', 0.25)] })])), 25, 'a known key still reports usage');
});

// --- Row battery for unknown observations ---

// Extract the production battery-level helper so the unknown-percentage branch
// is asserted on the real code path, not a re-implementation.
const getBatteryLevelNode = badgesAst.statements.find((node) => ts.isFunctionDeclaration(node) && node.name?.text === 'getBatteryLevel');
assert.ok(getBatteryLevelNode, 'getBatteryLevel must stay in quota-badges.tsx');
const { getBatteryLevel: rowBatteryLevel } = await loadTsModule(
  `export ${getBatteryLevelNode.getText(badgesAst).replace(/^export\s+/, '')}`
);

test('an unknown observation never yields a full battery', () => {
  // The helper's contract is a known percentage: the unknown pool is named by
  // the caller, which renders the trigger's warning state.
  const source = read('components/quota-badges.tsx');
  const rowBody = source.slice(source.indexOf('function QuotaRow({'), source.indexOf('\nfunction ', source.indexOf('function QuotaRow({')));
  assert.match(rowBody, /const batteryUnknown = percentage === undefined;/, 'the row must name the unknown case explicitly');
  assert.match(
    rowBody,
    /batteryUnknown \? 'warning' : getBatteryLevel\(percentage, status\)/,
    'an unknown observation renders the warning level, never a stored-charge battery'
  );
  assert.doesNotMatch(rowBody, /getBatteryLevel\(percentage[^,]*\s*\|\s*undefined/, 'the helper no longer accepts undefined');
  // The known branches keep their contract.
  assert.equal(rowBatteryLevel(0, 'available'), 'full');
  assert.equal(rowBatteryLevel(30, 'available'), 'medium');
  assert.equal(rowBatteryLevel(85, 'available'), 'low');
  assert.equal(rowBatteryLevel(97, 'available'), 'empty');
  assert.equal(rowBatteryLevel(10, 'exhausted'), 'warning');
});

test('per-key details keep the provider-reported credit amounts', () => {
  const account = keyAccount(1, {
    limits: [keyWindow('5h', 0.26), keyWindow('weekly', 0.4)],
    quotaData: { rows: [{ window: 'five_hour', usedPercent: 26, remaining: 74, usage: 100, status: 'available' }] },
  });
  const html = renderKeyDetailsExpanded([account]);

  assert.match(html, /74 \/ 100 left/, 'the credit figures the provider reports stay visible');
});

test('legacy provider snapshots without per-key quotas still render their original details', () => {
  const opencode = renderKeyDetails(
    perKeyChannel([], { limits: [keyWindow('5h', 0.12), keyWindow('weekly', 0.3), keyWindow('monthly', 0.35)] })
  );
  assert.match(opencode, /5h window/);
  assert.match(opencode, /Monthly window/);
  assert.match(opencode, /35% used/);
  assert.equal((opencode.match(/cursor-default pb-1\.5/g) || []).length, 3);
  assert.doesNotMatch(opencode, /Key #/);

  const zhipu = renderKeyDetails(
    perKeyChannel([], {
      type: 'zai',
      providerType: 'zai',
      quotaData: {
        rows: [{ window: 'five_hour', usedPercent: 26, status: 'available', remaining: 74, usage: 100, resetAt: API_KEY_RESET }],
      },
    })
  );
  assert.match(zhipu, /26% used/);
  assert.match(zhipu, /74 \/ 100 left/);
  assert.match(zhipu, /Resets in 2h 0m/);

  const deepseek = renderKeyDetails(
    perKeyChannel([], { type: 'openai_responses', providerType: 'deepseek', quotaData: { _balances: [{ currency: 'USD', total: 8.25 }] } })
  );
  assert.match(deepseek, /USD 8\.25/);
});

test('per-key battery usage ORs enabled accounts and preserves exhaustion and provider fallbacks', () => {
  const exhausted = keyAccount(1, { status: 'exhausted', ready: false, limits: [keyWindow('5h', 1), keyWindow('weekly', 0.2)] });
  const healthy = keyAccount(2, { limits: [keyWindow('5h', 0.12), keyWindow('weekly', 0.3), keyWindow('monthly', 0.35)] });
  assert.equal(badgePercent(perKeyChannel([exhausted, healthy])), 35, 'one exhausted key cannot empty an available channel battery');
  assert.equal(badgePercent(perKeyChannel([exhausted, healthy], { status: 'exhausted' })), 100);
  assert.equal(badgePercent(perKeyChannel([keyAccount(3, { disabled: true, limits: [keyWindow('5h', 0.01)] }), healthy])), 35);
  assert.equal(
    badgePercent(perKeyChannel([keyAccount(3, { status: 'unknown', ready: false, limits: [keyWindow('5h', 0)] }), healthy])),
    35
  );
  assert.equal(badgePercent(perKeyChannel([keyAccount(3, { errorCode: 'check_failed', limits: [keyWindow('5h', 0)] }), healthy])), 35);
  assert.equal(
    badgePercent(
      perKeyChannel([
        keyAccount(1, {
          limits: [
            keyWindow('pay_as_you_go', 1),
            keyWindow('credits', 1),
            keyWindow('5h', 0.2),
            { ...keyWindow('search_hourly', 1), type: 'search' },
          ],
        }),
      ])
    ),
    20
  );
  assert.equal(
    badgePercent(
      perKeyChannel([keyAccount(1, { balances: [{ currency: 'USD', total: 5 }] })], {
        type: 'openai',
        providerType: 'synthetic',
        quotaData: { planWeeklyLimit: { percentRemaining: 30 } },
      })
    ),
    70,
    'accounts without token windows retain the provider fallback'
  );
});

function mistralKey(index, currency, periodCost, periodQuota, quotaData = {}, overrides = {}) {
  return keyAccount(index, {
    quotaData: { currency, plan_type: 'API', plan_name: 'TEAM', ...quotaData },
    limits: [
      {
        type: 'token',
        window: 'monthly',
        usageRatio: 0,
        status: 'available',
        ready: true,
        periodCost,
        periodQuota,
        periodStart: API_KEY_START,
        nextResetAt: API_KEY_RESET,
      },
    ],
    ...overrides,
  });
}

function renderMistralRow(accounts, limits = [], type = 'mistral_vibe') {
  return renderKeyDetails(perKeyChannel(accounts, { type, providerType: 'mistral', limits }));
}

function renderMistralExpanded(accounts, channelType = 'mistral_vibe') {
  const realNow = Date.now;
  Date.now = () => API_KEY_NOW;
  try {
    return renderToStaticMarkup(
      React.createElement(MistralKeyDetails, { channelType, accounts, formatTimeToReset: badgeFormatTimeToReset })
    );
  } finally {
    Date.now = realNow;
  }
}

test('Mistral channel percent sums spend per currency and uses the least-used active currency pool for both mistral_studio and mistral_vibe', () => {
  for (const channelType of ['mistral_studio', 'mistral_vibe']) {
    const channel = (accounts, overrides = {}) => perKeyChannel(accounts, { type: channelType, providerType: 'mistral', ...overrides });
    assert.equal(
      badgePercent(
        channel([
          mistralKey(1, 'USD', 1, 10),
          mistralKey(2, 'USD', 15, 15, {}, { disabled: true, quotaDisabled: true, status: 'exhausted', ready: false }),
          mistralKey(3, 'USD', 50, 50, {}, { disabled: true, quotaDisabled: false }),
        ])
      ),
      64,
      `${channelType}: single currency sums active and quota-parked spend while skipping manually disabled keys`
    );
    assert.equal(
      badgePercent(
        channel([
          mistralKey(1, 'USD', 1, 10),
          mistralKey(2, 'USD', 15, 15, {}, { disabled: true, quotaDisabled: true, status: 'exhausted', ready: false }),
          mistralKey(3, 'USD', 50, 50, {}, { disabled: true, quotaDisabled: false }),
          mistralKey(4, 'EUR', 2, 20),
        ])
      ),
      10,
      `${channelType}: multi-currency channels follow the least-used currency pool that still has a usable key`
    );
    assert.equal(
      badgePercent(
        channel([
          mistralKey(1, 'USD', 15, 15, {}, { disabled: true, quotaDisabled: true, status: 'exhausted', ready: false }),
          mistralKey(2, 'EUR', 2, 20),
        ])
      ),
      10,
      `${channelType}: an exhausted currency pool does not mask a fresh pool in another currency`
    );
    assert.equal(
      badgePercent(
        channel([
          mistralKey(1, 'USD', 15, 15, {}, { disabled: true, quotaDisabled: true, status: 'exhausted', ready: false }),
          keyAccount(2, { status: 'available', ready: true, quotaData: { plan_type: 'mistral_code', codestral_plan: 'F' } }),
        ])
      ),
      0,
      `${channelType}: an exhausted spend pool does not mask a healthy Codestral key`
    );
    assert.equal(
      badgePercent(channel([mistralKey(1, 'USD', 195, 150, { payg: true }, { status: 'warning' })])),
      130,
      `${channelType}: PAYG spend may pass 100%`
    );
    assert.equal(
      badgePercent(channel([keyAccount(1, { status: 'available', ready: true, quotaData: { plan_type: 'mistral_code', codestral_plan: 'F' } })])),
      0,
      `${channelType}: healthy Codestral keys without spend bars report 0% instead of an unknown warning battery`
    );
    assert.equal(
      badgePercent(
        channel([keyAccount(1, { status: 'exhausted', ready: false, quotaData: { plan_type: 'API', plan_name: 'FREE', currency: 'USD' }, limits: [] })], {
          status: 'exhausted',
          ready: false,
        })
      ),
      100,
      `${channelType}: zero-budget exhausted channel reports 100%`
    );
    assert.equal(badgePercent(channel([keyAccount(1, { errorCode: 'check_failed', status: 'unknown' })])), undefined);
  }
});

test('Mistral QuotaRow renders one collapsed pool-labeled bar per currency and suppresses PeriodQuotaEstimate for both mistral_studio and mistral_vibe', () => {
  const pricedLimits = [{ type: 'token', window: 'monthly', periodStart: API_KEY_START, periodCost: 16, periodQuota: 25 }];
  for (const [channelType, expectedPoolLabel] of [
    ['mistral_studio', 'Studio monthly budget'],
    ['mistral_vibe', 'Vibe monthly budget'],
  ]) {
    const html = renderMistralRow(
      [mistralKey(1, 'USD', 1, 10), mistralKey(2, 'USD', 15, 15), mistralKey(3, 'EUR', 2, 20)],
      pricedLimits,
      channelType
    );
    assert.match(html, new RegExp(`${expectedPoolLabel} · USD`));
    assert.match(html, new RegExp(`${expectedPoolLabel} · EUR`));
    assert.match(html, /\$16\.00 \/ \$25\.00/);
    assert.match(html, /€2\.00 \/ €20\.00/);
    assert.match(html, />64%</);
    assert.match(html, />10%</);
    assert.equal((html.match(/role="progressbar"/g) || []).length, 2);
    assert.doesNotMatch(html, /Studio key|Vibe key|Team/, 'per-key captions stay hidden until expanded');
    assert.ok(!html.includes(enSystem['quota.label.period_quota']), `${channelType} rows omit PeriodQuotaEstimate even when limits carry periodQuota`);
  }

  const zeroBudgetStudio = renderMistralRow(
    [
      keyAccount(1, {
        disabled: true,
        quotaDisabled: true,
        status: 'exhausted',
        ready: false,
        quotaData: { plan_type: 'CHAT', plan_name: 'FREE', budget_pool: 'studio', currency: 'USD' },
        limits: [],
      }),
    ],
    [],
    'mistral_studio'
  );
  assert.match(zeroBudgetStudio, /No Studio budget configured/);

  const nonMistral = renderKeyDetails(perKeyChannel([keyAccount(1, { limits: [keyWindow('monthly', 0.5)] })], { limits: pricedLimits }));
  assert.ok(nonMistral.includes(enSystem['quota.label.period_quota']), 'non-Mistral rows still render PeriodQuotaEstimate');
});

test('Mistral PAYG overage shows the true percent but fills the bar at most 100%', () => {
  const html = renderMistralRow([mistralKey(1, 'EUR', 195, 150)]);
  assert.match(html, />130%</);
  assert.match(html, /width:100%/);
  assert.doesNotMatch(html, /width:130%/);
  assert.match(html, /€195\.00 \/ €150\.00/);
});

test('Mistral expanded rows name key origin, budget pool, subscription plan and PAYG, hide manually disabled keys behind toggle, and clarify zero-budget keys', () => {
  const vibeHtml = renderMistralExpanded(
    [
      mistralKey(1, 'EUR', 2, 20, { plan_type: 'API', plan_name: 'EDU', budget_pool: 'vibe', payg: true }),
      mistralKey(2, 'USD', 5, 50, { plan_type: 'CHAT', plan_name: 'INDIVIDUAL', budget_pool: 'vibe' }),
      keyAccount(3, { quotaData: { plan_type: 'mistral_code', codestral_plan: 'E' }, limits: [] }),
      mistralKey(4, 'USD', 8, 10, { plan_type: 'API', plan_name: 'TEAM', budget_pool: 'vibe' }, { disabled: true, quotaDisabled: false }),
    ],
    'mistral_vibe'
  );
  assert.match(vibeHtml, /Key #1/);
  assert.match(vibeHtml, /Studio key · Student · PAYG/);
  assert.match(vibeHtml, /Vibe monthly budget · EUR/);
  assert.match(vibeHtml, /Vibe key · Pro/);
  assert.match(vibeHtml, /Vibe monthly budget · USD/);
  assert.match(vibeHtml, /Codestral · Enterprise/);
  assert.doesNotMatch(vibeHtml, /Key #4/, 'manually disabled key stays hidden until toggled');
  assert.match(vibeHtml, /Show disabled \(1\)/);
  assert.equal((vibeHtml.match(/role="progressbar"/g) || []).length, 2);

  const studioHtml = renderMistralExpanded(
    [
      mistralKey(1, 'USD', 15, 15, { plan_type: 'CHAT', plan_name: 'EDU', budget_pool: 'studio' }, { status: 'exhausted', ready: false }),
      keyAccount(2, {
        status: 'exhausted',
        ready: false,
        quotaData: { plan_type: 'CHAT', plan_name: 'FREE', budget_pool: 'studio', currency: 'USD' },
        limits: [],
      }),
    ],
    'mistral_studio'
  );
  assert.match(studioHtml, /Vibe key · Student/);
  assert.match(studioHtml, /Studio monthly budget · USD/);
  assert.match(studioHtml, /Vibe key · Free/);
  assert.match(studioHtml, /No Studio budget configured/);
  assert.equal((studioHtml.match(/role="progressbar"/g) || []).length, 1);
});

test('recovered or ignore-quota snapshots show available keys without stale ownership labels', () => {
  const channel = perKeyChannel([keyAccount(1, { limits: [keyWindow('5h', 0.1)] }), keyAccount(2, { limits: [keyWindow('5h', 0.2)] })]);
  channel.quotaRoutingMode = 'IGNORE_QUOTA';
  const html = renderKeyDetailsExpanded(channel.quotaStatus.apiKeyQuotas);
  assert.match(html, /Key #1/);
  assert.match(html, /Key #2/);
  assert.match(html, /Available/);
  assert.doesNotMatch(html, /Quota exhausted|Show disabled|>Disabled</);
  assert.equal(badgePercent(channel), 10);
});
