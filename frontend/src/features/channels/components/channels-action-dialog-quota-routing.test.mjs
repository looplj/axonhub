import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import ts from 'typescript';

// Run the dialog's pure quota-routing-mode mapping helpers and the REAL
// mergeChannelSettingsForUpdate without loading React or its providers.
const dialogPath = new URL('./channels-action-dialog.tsx', import.meta.url);
const source = readFileSync(dialogPath, 'utf8');
const ast = ts.createSourceFile('channels-action-dialog.tsx', source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);

const helperNames = ['recallQuotaRoutingMode', 'quotaRoutingModeSettingsPatch', 'codexCreditPolicyPatch'];
const helperNodes = ast.statements.filter((node) => ts.isFunctionDeclaration(node) && helperNames.includes(node.name?.text));
assert.equal(helperNodes.length, helperNames.length, 'mapping helpers must stay in channels-action-dialog.tsx');
const helpers = helperNodes.map((node) => `export ${node.getText(ast).replace(/^export\s+/, '')}`).join('\n');

function loadTsModule(sourceText) {
  const { outputText } = ts.transpileModule(sourceText, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2023 },
  });
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`);
}

const { recallQuotaRoutingMode, quotaRoutingModeSettingsPatch, codexCreditPolicyPatch } = await loadTsModule(helpers);

// Type-only imports are erased, so utils/merge.ts loads standalone.
const mergeSource = readFileSync(new URL('../utils/merge.ts', import.meta.url), 'utf8');
const { mergeChannelSettingsForUpdate } = await loadTsModule(mergeSource);

// Wire payload = JSON round-trip: keys with undefined values drop.
const wire = (settings) => JSON.parse(JSON.stringify(settings));

test('a new or duplicated Codex channel defaults to disabled, even when the source allows credits', () => {
  const source = { codexCreditPolicy: 'ALWAYS' };
  const patch = codexCreditPolicyPatch(undefined, false, true);
  assert.equal(wire(mergeChannelSettingsForUpdate(undefined, patch)).codexCreditPolicy, 'DISABLED');
  assert.equal(wire(mergeChannelSettingsForUpdate(source, patch)).codexCreditPolicy, 'DISABLED');
  assert.equal(codexCreditPolicyPatch('FALLBACK_ONLY', false, true).codexCreditPolicy, 'FALLBACK_ONLY');
  assert.equal(codexCreditPolicyPatch('ALWAYS', false, false).codexCreditPolicy, 'DISABLED');
});

test('an unrelated edit preserves the latest server policy, explicit changes override it', () => {
  const latest = { codexCreditPolicy: 'CONTINUATION_ONLY' };
  const untouched = codexCreditPolicyPatch(undefined, true, true);
  assert.deepEqual(untouched, {});
  assert.equal(wire(mergeChannelSettingsForUpdate(latest, untouched)).codexCreditPolicy, 'CONTINUATION_ONLY');
  for (const policy of ['DISABLED', 'FALLBACK_ONLY', 'CONTINUATION_ONLY', 'ALWAYS']) {
    const patch = codexCreditPolicyPatch(policy, true, true);
    assert.equal(wire(mergeChannelSettingsForUpdate(latest, patch)).codexCreditPolicy, policy);
  }
  assert.equal(codexCreditPolicyPatch(undefined, true, false).codexCreditPolicy, 'DISABLED');
});

test('recall: absent settings display as INHERIT', () => {
  assert.equal(recallQuotaRoutingMode(undefined), 'INHERIT');
  assert.equal(recallQuotaRoutingMode(null), 'INHERIT');
  assert.equal(recallQuotaRoutingMode({}), 'INHERIT');
});

test('recall: edit and duplicate show the stored mode', () => {
  assert.equal(recallQuotaRoutingMode({ quotaRoutingMode: 'BACKPRESSURE' }), 'BACKPRESSURE');
  assert.equal(recallQuotaRoutingMode({ quotaRoutingMode: 'REMOVE_ON_EXHAUSTED' }), 'REMOVE_ON_EXHAUSTED');
});

test('payload mapping: INHERIT selection sends explicit INHERIT (clears server-side)', () => {
  const patch = quotaRoutingModeSettingsPatch('INHERIT');
  assert.deepEqual(patch, { quotaRoutingMode: 'INHERIT' });
  // Create path (existing=null): pick() passes the explicit value through, so
  // the payload carries INHERIT; the backend maps INHERIT to empty storage.
  const merged = wire(mergeChannelSettingsForUpdate(undefined, patch));
  assert.equal(merged.quotaRoutingMode, 'INHERIT');
});

test('payload mapping: BACKPRESSURE survives into the payload', () => {
  const patch = quotaRoutingModeSettingsPatch('BACKPRESSURE');
  assert.deepEqual(patch, { quotaRoutingMode: 'BACKPRESSURE' });
  const merged = wire(mergeChannelSettingsForUpdate(undefined, patch));
  assert.equal(merged.quotaRoutingMode, 'BACKPRESSURE');
});

test('a stale dialog cannot restore IGNORE_QUOTA when the user only edits unrelated fields', () => {
  const opened = { quotaRoutingMode: 'IGNORE_QUOTA', codexCreditPolicy: 'ALWAYS' };
  const latest = { extraModelPrefix: 'prefix-', quotaRoutingMode: 'REMOVE_ON_EXHAUSTED', codexCreditPolicy: 'DISABLED' };
  assert.equal(recallQuotaRoutingMode(opened), 'IGNORE_QUOTA');
  const untouched = { ...quotaRoutingModeSettingsPatch(undefined), ...codexCreditPolicyPatch(undefined, true, true) };
  assert.deepEqual(untouched, {});
  const merged = wire(mergeChannelSettingsForUpdate(latest, { ...untouched, passThroughUserAgent: true }));
  assert.equal(merged.extraModelPrefix, 'prefix-');
  assert.equal(merged.quotaRoutingMode, 'REMOVE_ON_EXHAUSTED');
  assert.equal(merged.codexCreditPolicy, 'DISABLED');
});

test('explicit edits override the latest mode, including clearing the override with INHERIT', () => {
  const latest = { quotaRoutingMode: 'REMOVE_ON_EXHAUSTED' };
  for (const mode of ['INHERIT', 'IGNORE_QUOTA', 'BACKPRESSURE']) {
    const merged = wire(mergeChannelSettingsForUpdate(latest, quotaRoutingModeSettingsPatch(mode)));
    assert.equal(merged.quotaRoutingMode, mode);
  }
});

test('edit sends only the selection while create and duplicate send the displayed mode', () => {
  const [edit, create] = source.split('const nextSettings = mergeChannelSettingsForUpdate(');
  assert.ok(source.includes('quotaRoutingModeChoice ?? recallQuotaRoutingMode(initialRow?.settings)'));
  assert.ok(edit.includes('...quotaRoutingModeSettingsPatch(quotaRoutingModeChoice)'));
  assert.ok(create.includes('...quotaRoutingModeSettingsPatch(quotaRoutingMode)'));
  assert.ok(source.includes('setQuotaRoutingModeChoice(undefined)'));
});

test('inherit option includes the current global mode when available', () => {
  assert.match(source, /quotaRoutingMode\.options\.INHERIT_WITH_MODE/);
  assert.match(source, /quotaRoutingSettings\.defaultMode/);
});
