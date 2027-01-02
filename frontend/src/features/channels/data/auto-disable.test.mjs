import { z } from 'zod';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import ts from 'typescript';

const dataDir = import.meta.dirname;
const srcRoot = join(dataDir, '..', '..', '..');

function read(relativePath) {
  return readFileSync(join(srcRoot, relativePath), 'utf8');
}

const source = read('features/channels/data/auto-disable.ts');
const transpiled = ts.transpileModule(source, {
  compilerOptions: {
    module: ts.ModuleKind.ESNext,
    target: ts.ScriptTarget.ES2023,
  },
}).outputText;
const moduleUrl = `data:text/javascript;base64,${Buffer.from(transpiled).toString('base64')}`;
const {
  RECOMMENDED_GLOBAL_AUTO_DISABLE_RULES,
  availabilityPoliciesPayload,
  buildBulkAutoDisableInput,
  effectiveAutoDisableMode,
  serializeApiKeyAutoDisableRules,
  toApiKeyAutoDisableRuleFormValues,
  toScheduledDisableFormValue,
} = await import(moduleUrl);

test('effectiveAutoDisableMode keeps explicit off even without rules', () => {
  assert.equal(effectiveAutoDisableMode({ apiKeyAutoDisableMode: 'off', apiKeyAutoDisableRules: [] }), 'off');
  assert.equal(effectiveAutoDisableMode({ apiKeyAutoDisableMode: 'off' }), 'off');
});

test('effectiveAutoDisableMode infers custom from legacy rules and inherit from empty policies', () => {
  assert.equal(
    effectiveAutoDisableMode({
      apiKeyAutoDisableRules: [{ times: 1, action: 'permanent_disable', statusCodes: [401] }],
    }),
    'custom'
  );
  assert.equal(effectiveAutoDisableMode({}), 'inherit');
  assert.equal(effectiveAutoDisableMode(null), 'inherit');
  assert.equal(effectiveAutoDisableMode({ apiKeyAutoDisableMode: '' }), 'inherit');
  assert.equal(
    effectiveAutoDisableMode({
      apiKeyAutoDisableMode: '',
      apiKeyAutoDisableRules: [{ times: 1, action: 'permanent_disable', statusCodes: [401] }],
    }),
    'custom'
  );
});

test('channelPoliciesSchema coerces empty apiKeyAutoDisableMode to null before enum checks', () => {
  const schemaSource = read('features/channels/data/schema.ts');
  assert.match(schemaSource, /export function coerceApiKeyAutoDisableMode/);
  assert.match(schemaSource, /apiKeyAutoDisableMode:\s*z\.preprocess\(coerceApiKeyAutoDisableMode/);
  assert.match(schemaSource, /value === '' \? null : value/);

  const modeSchema = z.preprocess((value) => (value === '' ? null : value), z.enum(['inherit', 'custom', 'off']).optional().nullable());
  assert.equal(modeSchema.parse(''), null);
  assert.equal(modeSchema.parse(null), null);
  assert.equal(modeSchema.parse('inherit'), 'inherit');
  assert.throws(() => modeSchema.parse('nope'));
});

test('effectiveAutoDisableMode treats empty custom as inherit', () => {
  assert.equal(effectiveAutoDisableMode({ apiKeyAutoDisableMode: 'custom', apiKeyAutoDisableRules: [] }), 'inherit');
  assert.equal(
    effectiveAutoDisableMode({
      apiKeyAutoDisableMode: 'custom',
      apiKeyAutoDisableRules: [{ times: 2, action: 'temporary_disable', statusCodes: [429], disableDurationMinutes: 30 }],
    }),
    'custom'
  );
});

test('availabilityPoliciesPayload clears rules on inherit and keeps them on off', () => {
  const rules = toApiKeyAutoDisableRuleFormValues([{ statusCodes: [401], times: 3, action: 'permanent_disable' }]);

  const inherited = availabilityPoliciesPayload({ stream: 'unlimited', mode: 'inherit', rules });
  assert.equal(inherited.apiKeyAutoDisableMode, 'inherit');
  assert.equal(inherited.apiKeyAutoDisableRules, null);
  assert.equal(inherited.emptiedCustom, false);

  const off = availabilityPoliciesPayload({ stream: 'unlimited', mode: 'off', rules });
  assert.equal(off.apiKeyAutoDisableMode, 'off');
  assert.deepEqual(off.apiKeyAutoDisableRules, [
    {
      statusCodes: [401],
      keywordPatterns: [],
      times: 3,
      action: 'permanent_disable',
      disableDurationMinutes: null,
      followRetryAfter: false,
      maxRetryAfterHours: null,
      disableUntilCron: null,
      disableUntilTimezone: null,
    },
  ]);
});

test('availabilityPoliciesPayload downgrades empty custom to inherit', () => {
  const payload = availabilityPoliciesPayload({ mode: 'custom', rules: [] });
  assert.equal(payload.emptiedCustom, true);
  assert.equal(payload.apiKeyAutoDisableMode, 'inherit');
  assert.equal(payload.apiKeyAutoDisableRules, null);
});

test('recommended global rules are 401x3 permanent and 429x3 temporary 30 minutes', () => {
  assert.deepEqual(RECOMMENDED_GLOBAL_AUTO_DISABLE_RULES, [
    { statusCodes: [401], times: 3, action: 'permanent_disable' },
    { statusCodes: [429], times: 3, action: 'temporary_disable', disableDurationMinutes: 30 },
  ]);
});

test('serialize strips schedule fields that do not belong to the selected action', () => {
  const serialized = serializeApiKeyAutoDisableRules([
    {
      statusCodes: [429],
      keywordPatterns: [' quota ', ''],
      times: 2,
      action: 'temporary_disable',
      disableDurationMinutes: 15,
      disableUntilCron: '0 0 * * *',
      disableUntilTimezone: 'Asia/Shanghai',
    },
  ]);

  assert.deepEqual(serialized, [
    {
      statusCodes: [429],
      keywordPatterns: ['quota'],
      times: 2,
      action: 'temporary_disable',
      disableDurationMinutes: 15,
      followRetryAfter: false,
      maxRetryAfterHours: null,
      disableUntilCron: null,
      disableUntilTimezone: null,
    },
  ]);
});

test('channel and retry-policy GraphQL selections load the new auto-disable fields', () => {
  const channelsData = read('features/channels/data/channels.ts');
  const systemData = read('features/system/data/system.ts');
  const retrySettings = read('features/system/components/retry-settings.tsx');
  const availabilityDialog = read('features/channels/components/channels-availability-dialog.tsx');

  const policySelections = channelsData.match(/policies\s*\{[\s\S]*?\}/g) ?? [];
  assert.ok(policySelections.length >= 5, 'channel queries should select policies in list/detail/create/update paths');
  for (const selection of policySelections) {
    assert.match(selection, /apiKeyAutoDisableMode/, 'channel policies selection should include mode');
    assert.match(selection, /apiKeyAutoDisableRules/, 'channel policies selection should include rules');
  }

  assert.match(systemData, /autoDisableChannel \{\s*enabled\s*rules \{/, 'retryPolicy query should request rules, not statuses');
  assert.doesNotMatch(systemData, /autoDisableChannel \{\s*enabled\s*statuses/, 'retryPolicy query must not request removed statuses');
  assert.match(retrySettings, /RECOMMENDED_GLOBAL_AUTO_DISABLE_RULES/, 'retry settings should insert the shared recommended rules');
  assert.match(retrySettings, /allowDelete=\{false\}/, 'global editor must not offer credential deletion');
  assert.match(availabilityDialog, /availabilityPoliciesPayload/, 'availability save must use the shared payload helper');
  assert.match(availabilityDialog, /off\.savedRulesHint/, 'off mode must show saved rules as inactive');
});

test('auto-disable mode and recommended-rule copy exist in both locales', () => {
  const enChannels = JSON.parse(read('locales/en/channels.json'));
  const zhChannels = JSON.parse(read('locales/zh-CN/channels.json'));
  const enSystem = JSON.parse(read('locales/en/system.json'));
  const zhSystem = JSON.parse(read('locales/zh-CN/system.json'));

  for (const key of [
    'channels.dialogs.availability.modes.inherit',
    'channels.dialogs.availability.modes.custom',
    'channels.dialogs.availability.modes.off',
    'channels.dialogs.availability.off.savedRulesHint',
    'channels.dialogs.availability.custom.emptyPrompt',
  ]) {
    assert.ok(enChannels[key], `${key} missing in en`);
    assert.ok(zhChannels[key], `${key} missing in zh-CN`);
  }

  assert.ok(enSystem['system.retry.autoDisableChannel.recommendedRules']);
  assert.ok(zhSystem['system.retry.autoDisableChannel.recommendedRules']);
  assert.doesNotMatch(JSON.stringify(enSystem), /autoDisableChannel\.statuses\.(label|add|empty)/);
});

test('bulk write_rules payload refuses empty rules and inherit/off omit rules', () => {
  const channelIDs = ['gid://axonhub/Channel/1'];
  const empty = buildBulkAutoDisableInput({ channelIDs, action: 'write_rules', rules: [] });
  assert.equal(empty.ok, false);
  if (!empty.ok) {
    assert.equal(empty.error, 'empty_rules');
  }

  const written = buildBulkAutoDisableInput({
    channelIDs,
    action: 'write_rules',
    rules: toApiKeyAutoDisableRuleFormValues([{ statusCodes: [401], times: 3, action: 'permanent_disable' }]),
  });
  assert.equal(written.ok, true);
  if (written.ok) {
    assert.equal(written.input.action, 'write_rules');
    assert.equal(written.input.rules?.length, 1);
  }

  const inherited = buildBulkAutoDisableInput({
    channelIDs,
    action: 'inherit',
    rules: toApiKeyAutoDisableRuleFormValues([{ statusCodes: [401], times: 3, action: 'permanent_disable' }]),
  });
  assert.equal(inherited.ok, true);
  if (inherited.ok) {
    assert.equal(inherited.input.action, 'inherit');
    assert.equal(inherited.input.rules, undefined);
  }

  const off = buildBulkAutoDisableInput({ channelIDs, action: 'off', rules: [] });
  assert.equal(off.ok, true);
  if (off.ok) {
    assert.equal(off.input.action, 'off');
    assert.equal(off.input.rules, undefined);
  }
});

test('bulk auto-disable mutation and dialog guard empty write_rules', () => {
  const channelsData = read('features/channels/data/channels.ts');
  const schema = read('features/channels/data/schema.ts');
  const dialog = read('features/channels/components/channels-bulk-auto-disable-dialog.tsx');
  const summaryQuery = channelsData.match(/const ALL_CHANNEL_SUMMARYS_QUERY = `[\s\S]*?`;/)?.[0] ?? '';
  const copyQuery = channelsData.match(/const CHANNEL_AUTO_DISABLE_COPY_SOURCES_QUERY = `[\s\S]*?`;/)?.[0] ?? '';
  const mutation = channelsData.match(/const BULK_UPDATE_CHANNEL_AUTO_DISABLE_MUTATION = `[\s\S]*?`;/)?.[0] ?? '';
  const payloadSchema = schema.match(/export const bulkUpdateChannelAutoDisablePayloadSchema[\s\S]*?;/)?.[0] ?? '';

  assert.match(channelsData, /mutation BulkUpdateChannelAutoDisable/);
  assert.match(channelsData, /bulkUpdateChannelAutoDisable/);
  assert.match(channelsData, /write_rules/);
  assert.match(channelsData, /query ChannelAutoDisableCopySources/);
  assert.match(copyQuery, /policies/);
  assert.doesNotMatch(summaryQuery, /policies/, 'ordering summary query must stay slim; copy-from uses a dedicated query');
  assert.match(mutation, /channels \{\s*id\s*name\s*policies \{/);
  assert.match(payloadSchema, /channelAutoDisableCopySourceSchema/);
  assert.doesNotMatch(payloadSchema, /channelSchema/);
  assert.match(dialog, /buildBulkAutoDisableInput/);
  assert.match(dialog, /emptyRules/);
  assert.doesNotMatch(dialog, /availabilityPoliciesPayload/);
});

test('bulk auto-disable i18n keys exist in both locales', () => {
  const enChannels = JSON.parse(read('locales/en/channels.json'));
  const zhChannels = JSON.parse(read('locales/zh-CN/channels.json'));

  for (const key of [
    'channels.bulkAutoDisable.button',
    'channels.bulkAutoDisable.title',
    'channels.bulkAutoDisable.description',
    'channels.bulkAutoDisable.actions.writeRules',
    'channels.bulkAutoDisable.actions.inherit',
    'channels.bulkAutoDisable.actions.off',
    'channels.bulkAutoDisable.copyFrom',
    'channels.bulkAutoDisable.copyEmpty',
    'channels.bulkAutoDisable.overwriteWarning',
    'channels.bulkAutoDisable.emptyRules',
    'channels.bulkAutoDisable.success',
  ]) {
    assert.ok(enChannels[key], `${key} missing in en`);
    assert.ok(zhChannels[key], `${key} missing in zh-CN`);
  }
});

test('toScheduledDisableFormValue defaults empty schedules and maps API values', () => {
  assert.deepEqual(toScheduledDisableFormValue(null), {
    disableCron: '',
    disableTimezone: 'UTC',
    reenableMode: 'none',
    reenableCron: '',
    reenableTimezone: 'UTC',
  });
  assert.deepEqual(toScheduledDisableFormValue({ disableCron: '0 22 * * *' }), {
    disableCron: '0 22 * * *',
    disableTimezone: 'UTC',
    reenableMode: 'none',
    reenableCron: '',
    reenableTimezone: 'UTC',
  });
  assert.deepEqual(
    toScheduledDisableFormValue({
      disableCron: '0 22 * * *',
      disableTimezone: 'Asia/Shanghai',
      reenableMode: 'cron',
      reenableCron: '0 2 * * *',
      reenableTimezone: '',
    }),
    {
      disableCron: '0 22 * * *',
      disableTimezone: 'Asia/Shanghai',
      reenableMode: 'cron',
      reenableCron: '0 2 * * *',
      reenableTimezone: 'UTC',
    }
  );
  // Opposite mode ignores the stored cron fields.
  assert.deepEqual(
    toScheduledDisableFormValue({
      disableCron: '0 22 * * *',
      reenableMode: 'opposite',
      reenableCron: '0 2 * * *',
      reenableTimezone: 'Asia/Shanghai',
    }),
    {
      disableCron: '0 22 * * *',
      disableTimezone: 'UTC',
      reenableMode: 'opposite',
      reenableCron: '',
      reenableTimezone: 'UTC',
    }
  );
});

test('availabilityPoliciesPayload drops blank scheduled disables and trims the rest', () => {
  const blank = availabilityPoliciesPayload({
    mode: 'inherit',
    rules: [],
    scheduledDisable: {
      disableCron: '   ',
      disableTimezone: 'UTC',
      reenableMode: 'none',
      reenableCron: '',
      reenableTimezone: 'UTC',
    },
  });
  assert.equal(blank.scheduledDisable, null);

  const filled = availabilityPoliciesPayload({
    mode: 'inherit',
    rules: [],
    scheduledDisable: {
      disableCron: ' 0 */6 * * * ',
      disableTimezone: '  Asia/Tokyo ',
      reenableMode: 'none',
      reenableCron: ' ',
      reenableTimezone: '',
    },
  });
  assert.deepEqual(filled.scheduledDisable, {
    disableCron: '0 */6 * * *',
    disableTimezone: 'Asia/Tokyo',
    reenableMode: null,
    reenableCron: null,
    reenableTimezone: null,
  });

  const cron = availabilityPoliciesPayload({
    mode: 'inherit',
    rules: [],
    scheduledDisable: {
      disableCron: '0 22 * * *',
      disableTimezone: 'UTC',
      reenableMode: 'cron',
      reenableCron: ' 0 6 * * * ',
      reenableTimezone: 'Europe/Amsterdam',
    },
  });
  assert.deepEqual(cron.scheduledDisable, {
    disableCron: '0 22 * * *',
    disableTimezone: 'UTC',
    reenableMode: 'cron',
    reenableCron: '0 6 * * *',
    reenableTimezone: 'Europe/Amsterdam',
  });

  const opposite = availabilityPoliciesPayload({
    mode: 'inherit',
    rules: [],
    scheduledDisable: {
      disableCron: '0 1-3,6-9 * * 1-5',
      disableTimezone: 'UTC',
      reenableMode: 'opposite',
      reenableCron: '',
      reenableTimezone: 'UTC',
    },
  });
  assert.deepEqual(opposite.scheduledDisable, {
    disableCron: '0 1-3,6-9 * * 1-5',
    disableTimezone: 'UTC',
    reenableMode: 'opposite',
    reenableCron: null,
    reenableTimezone: null,
  });
  // Unrelated to the rules payload.
  assert.equal(filled.apiKeyAutoDisableMode, 'inherit');
  assert.equal(filled.apiKeyAutoDisableRules, null);
});

test('channelPoliciesSchema exposes scheduledDisable and every channel query selects it', () => {
  const schemaSource = read('features/channels/data/schema.ts');
  const policiesBlock = schemaSource.match(/channelPoliciesSchema = z\.object\(\{[\s\S]*?\}\);/)?.[0] ?? '';
  assert.match(policiesBlock, /scheduledDisable:/);

  const channelsSource = read('features/channels/data/channels.ts');
  const ruleFieldCount = (channelsSource.match(/apiKeyAutoDisableMode/g) ?? []).length;
  const scheduledFieldCount = (channelsSource.match(/scheduledDisable \{/g) ?? []).length;
  assert.equal(scheduledFieldCount, ruleFieldCount, 'every policies block must select scheduledDisable');
  assert.ok(ruleFieldCount > 0);
});

test('scheduled-disable i18n keys exist in both locales', () => {
  const enChannels = JSON.parse(read('locales/en/channels.json'));
  const zhChannels = JSON.parse(read('locales/zh-CN/channels.json'));
  for (const key of [
    'channels.dialogs.availability.scheduled.title',
    'channels.dialogs.availability.scheduled.disableCron.label',
    'channels.dialogs.availability.scheduled.disableCron.placeholder',
    'channels.dialogs.availability.scheduled.disableCron.hint',
    'channels.dialogs.availability.scheduled.reenable.label',
    'channels.dialogs.availability.scheduled.reenable.placeholder',
    'channels.dialogs.availability.scheduled.reenableNone',
    'channels.dialogs.availability.scheduled.reenableOpposite',
    'channels.dialogs.availability.scheduled.reenableOppositeHint',
    'channels.dialogs.availability.scheduled.reenable.hint',
  ]) {
    assert.ok(enChannels[key], `${key} missing in en`);
    assert.ok(zhChannels[key], `${key} missing in zh-CN`);
  }
});

test('followRetryAfter round-trips on temporary_disable and strips on other actions', () => {
  const formValues = toApiKeyAutoDisableRuleFormValues([
    {
      statusCodes: [429],
      times: 3,
      action: 'temporary_disable',
      disableDurationMinutes: 30,
      followRetryAfter: true,
      maxRetryAfterHours: 12,
    },
    {
      statusCodes: [401],
      times: 3,
      action: 'permanent_disable',
      followRetryAfter: true,
      maxRetryAfterHours: 6,
    },
  ]);

  assert.equal(formValues[0].followRetryAfter, true);
  assert.equal(formValues[0].maxRetryAfterHours, 12);
  assert.equal(formValues[1].followRetryAfter, false);
  assert.equal(formValues[1].maxRetryAfterHours, null);

  const serialized = serializeApiKeyAutoDisableRules(formValues);
  assert.equal(serialized[0].followRetryAfter, true);
  assert.equal(serialized[0].maxRetryAfterHours, 12);
  assert.equal(serialized[1].followRetryAfter, false);
  assert.equal(serialized[1].maxRetryAfterHours, null);
});

test('GraphQL queries select followRetryAfter, maxRetryAfterHours, and cooldownUntil', () => {
  const channelsSource = read('features/channels/data/channels.ts');
  const systemSource = read('features/system/data/system.ts');

  const ruleBlocks = channelsSource.match(/apiKeyAutoDisableRules\s*\{[\s\S]*?\}/g) ?? [];
  assert.ok(ruleBlocks.length >= 5);
  for (const block of ruleBlocks) {
    assert.match(block, /followRetryAfter/);
    assert.match(block, /maxRetryAfterHours/);
  }
  assert.match(channelsSource, /cooldownUntil/);
  assert.match(systemSource, /followRetryAfter/);
  assert.match(systemSource, /maxRetryAfterHours/);
});

test('follow-retry-after and soft-cooldown i18n keys exist in both locales', () => {
  const enChannels = JSON.parse(read('locales/en/channels.json'));
  const zhChannels = JSON.parse(read('locales/zh-CN/channels.json'));
  const enSystem = JSON.parse(read('locales/en/system.json'));
  const zhSystem = JSON.parse(read('locales/zh-CN/system.json'));

  for (const key of [
    'channels.columns.cooldownBadge',
    'channels.columns.cooldownTooltip.title',
    'channels.columns.cooldownTooltip.description',
    'channels.dialogs.availability.softCooldownNote',
    'channels.dialogs.apiKeyRules.fields.durationSource',
    'channels.dialogs.apiKeyRules.fields.followRetryAfterHelp',
    'channels.dialogs.apiKeyRules.fields.maxRetryAfterHours',
    'channels.dialogs.apiKeyRules.fields.maxRetryAfterHoursHelp',
    'channels.dialogs.apiKeyRules.fields.hoursUnit',
    'channels.dialogs.apiKeyRules.fields.fallbackDuration',
    'channels.dialogs.apiKeyRules.fields.fallbackDurationHelp',
    'channels.dialogs.apiKeyRules.fields.followRetryAfterNotice',
    'channels.dialogs.apiKeyRules.durationModes.fixed',
    'channels.dialogs.apiKeyRules.durationModes.followUpstream',
    'channels.dialogs.apiKeyRules.preview.followUpstream',
  ]) {
    assert.ok(enChannels[key], `${key} missing in en/channels.json`);
    assert.ok(zhChannels[key], `${key} missing in zh-CN/channels.json`);
  }

  assert.ok(enSystem['system.retry.autoDisableChannel.softCooldownNote']);
  assert.ok(zhSystem['system.retry.autoDisableChannel.softCooldownNote']);
});
