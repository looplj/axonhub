import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import ts from 'typescript';
import { loadChannelSchema } from '../data/load-channel-schema.mjs';
import { toVertexServiceAccountInputs } from '../data/vertex-service-account.ts';

// The create/edit dialog must expose every credential field that the channel
// schema requires for `anthropic_gcp`. The schema has required
// credentials.gcp.{region,projectID,jsonData} since the type was registered, and
// the form defaults, the GraphQL read block and the update guard all carry a gcp
// shape, but no control ever let a user select the type or fill those fields — so
// the dialog could only ever produce a payload the schema rejects.
// See https://github.com/looplj/axonhub/issues/871.
const dialogPath = new URL('./channels-action-dialog.tsx', import.meta.url);
const source = readFileSync(dialogPath, 'utf8');
const schemaSource = readFileSync(new URL('../data/schema.ts', import.meta.url), 'utf8');

// Confirm the dialog still parses as TSX, so a syntax slip cannot masquerade as a
// passing wiring assertion.
const ast = ts.createSourceFile('channels-action-dialog.tsx', source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
assert.deepEqual(
  ast.parseDiagnostics.map((d) => ts.flattenDiagnosticMessageText(d.messageText, '\n')),
  [],
  'channels-action-dialog.tsx must parse without diagnostics'
);

const enLocale = JSON.parse(readFileSync(new URL('../../../locales/en/channels.json', import.meta.url), 'utf8'));
const zhLocale = JSON.parse(readFileSync(new URL('../../../locales/zh-CN/channels.json', import.meta.url), 'utf8'));

// Derived from the schema rather than hardcoded, so the invariant keeps holding if
// a required gcp field is ever added. Both the create and the update schema declare
// the same three, so dedupe: the dialog owes one field per distinct path.
const anthropicGcpBlock = schemaSource.slice(schemaSource.indexOf("data.type === 'anthropic_gcp'"));
const requiredGcpFields = [
  ...new Set([...anthropicGcpBlock.matchAll(/path:\s*\[\s*'credentials',\s*'gcp',\s*'(\w+)'\s*\]/g)].map((m) => m[1])),
];

test('schema requires gcp credential fields for anthropic_gcp on create and on update', () => {
  assert.deepEqual(
    [...requiredGcpFields].sort(),
    ['jsonData', 'projectID', 'region'],
    'expected the schema to require exactly region/projectID/jsonData for anthropic_gcp'
  );
  const declarations = [...schemaSource.matchAll(/path:\s*\[\s*'credentials',\s*'gcp',\s*'(\w+)'\s*\]/g)].length;
  assert.equal(declarations, 6, 'both the create and the update schema must require all three gcp fields');
});

test('dialog renders a form field for every gcp credential the schema requires', () => {
  for (const field of requiredGcpFields) {
    const rendered =
      source.includes(`name='credentials.gcp.${field}'`) || source.includes(`name="credentials.gcp.${field}"`);
    assert.ok(rendered, `credentials.gcp.${field} is required by the schema but has no FormField in the dialog`);
  }
});

test('the gcp fields are reachable: a variant control can select anthropic_gcp', () => {
  assert.match(source, /useAnthropicGcp/, 'the dialog needs state for the Anthropic GCP variant');
  const derived = source.slice(source.indexOf('const derivedChannelType'), source.indexOf('const formSchema'));
  assert.match(derived, /'anthropic_gcp'/, 'derivedChannelType must be able to yield anthropic_gcp');
});

test('the variant checkbox is rendered in the anthropic/messages group and labelled in both locales', () => {
  const labelKey = 'channels.dialogs.fields.apiFormat.anthropicGCP.label';
  assert.ok(source.includes(labelKey), `the dialog must render the ${labelKey} checkbox label`);
  for (const [name, locale] of [
    ['en', enLocale],
    ['zh-CN', zhLocale],
  ]) {
    assert.ok(typeof locale[labelKey] === 'string' && locale[labelKey].length > 0, `${name} locale is missing ${labelKey}`);
  }
  const anthropicGroup = source.slice(source.indexOf("selectedProvider === 'anthropic' && ("));
  assert.ok(
    anthropicGroup.indexOf('useAnthropicGcp') < anthropicGroup.indexOf('useKimiCoding'),
    'the GCP checkbox belongs to the anthropic/messages variant group'
  );
});

test('every gcp field label and placeholder key exists in both locales', () => {
  for (const field of requiredGcpFields) {
    for (const suffix of ['label', 'placeholder']) {
      const key = `channels.dialogs.fields.gcp.${field}.${suffix}`;
      assert.ok(source.includes(key), `the dialog must use ${key}`);
      for (const [name, locale] of [
        ['en', enLocale],
        ['zh-CN', zhLocale],
      ]) {
        assert.ok(typeof locale[key] === 'string' && locale[key].length > 0, `${name} locale is missing ${key}`);
      }
    }
  }
});

test('the gcp variant state is restored on both the row change and the reopen reset', () => {
  // Same idiom as the quota-routing test: a mapping that only feeds one of the two
  // reset paths silently keeps a stale variant after the dialog is reopened.
  const restores = source.split("initialRow.type === 'anthropic_gcp'").length - 1;
  assert.ok(restores >= 2, `expected the anthropic_gcp variant to be recalled from the row at least twice, found ${restores}`);
  assert.match(source, /setUseAnthropicGcp\(false\)/, 'the variant must be cleared when the dialog reopens without a row');
  const snapshot = source.slice(source.indexOf('const localSettingsSnapshot'), source.indexOf('const initialLocalSettings'));
  assert.match(snapshot, /\buseAnthropicGcp\b/, 'changing the variant alone must be recognized as an unsaved change');
});

test('the two anthropic vertex/bedrock variants stay mutually exclusive', () => {
  const awsHandler = source.slice(source.indexOf('const handleAnthropicAwsChange'), source.indexOf('const handleAnthropicGcpChange'));
  assert.match(awsHandler, /setUseAnthropicGcp\(false\)/, 'selecting AWS Bedrock must clear the GCP variant');
  const gcpHandler = source.slice(source.indexOf('const handleAnthropicGcpChange'), source.indexOf('const handleKimiCodingChange'));
  assert.match(gcpHandler, /setUseAnthropicAws\(false\)/, 'selecting GCP must clear the AWS Bedrock variant');
});

// Gemini Vertex has its own credential controls and payload fields.
test('Anthropic GCP credential fields are scoped to anthropic_gcp', () => {
  for (const field of requiredGcpFields) {
    const fieldIdx = source.indexOf(`name='credentials.gcp.${field}'`);
    assert.ok(fieldIdx > 0, `credentials.gcp.${field} must have a FormField`);
    // Inspect the actual enclosing JSX condition: the `{ ... && (` gate that wraps
    // the field, not the text between fields (which never contains the gate).
    const gateIdx = source.lastIndexOf('&& (', fieldIdx);
    assert.ok(gateIdx > 0, `credentials.gcp.${field} must sit inside a conditional render`);
    const condition = source.slice(source.lastIndexOf('{', gateIdx) + 1, gateIdx);
    assert.match(
      condition,
      /selectedType === 'anthropic_gcp'/,
      `credentials.gcp.${field} must be gated on selectedType === 'anthropic_gcp'`
    );
  }
});

// greptile P1 on #2644: the anthropic/messages variants were gated on the API
// format alone, so a variant checkbox left over from a previous provider leaked
// across a provider switch whose format list also contains anthropic/messages
// (anthropic -> moonshot keeps the format, so the format-change reset never
// fires) and the dialog submitted e.g. a Moonshot form as an anthropic_gcp
// channel. Each variant must be gated on the provider that owns it.
test('derivedChannelType gates each anthropic/messages variant on its owning provider', () => {
  const derived = source.slice(source.indexOf('const derivedChannelType'), source.indexOf('const formSchema'));
  for (const [provider, flag, type] of [
    ['anthropic', 'useAnthropicAws', 'anthropic_aws'],
    ['anthropic', 'useAnthropicGcp', 'anthropic_gcp'],
    ['moonshot', 'useKimiCoding', 'moonshot_coding'],
  ]) {
    assert.match(
      derived,
      new RegExp(`selectedProvider === '${provider}' && ${flag}\\) return '${type}'`),
      `${flag} must only yield ${type} while the ${provider} provider is selected`
    );
  }
});

test('switching providers clears the variant checkboxes owned by the previous provider', () => {
  const handler = source.slice(source.indexOf('const handleProviderChange'), source.indexOf('const handleApiFormatChange'));
  const leaveAnthropic = handler.slice(handler.indexOf("provider !== 'anthropic'"), handler.indexOf("provider !== 'moonshot'"));
  assert.match(leaveAnthropic, /setUseAnthropicAws\(false\)/, 'leaving anthropic must clear the AWS Bedrock variant');
  assert.match(leaveAnthropic, /setUseAnthropicGcp\(false\)/, 'leaving anthropic must clear the GCP variant');
  const leaveMoonshot = handler.slice(handler.indexOf("provider !== 'moonshot'"));
  assert.match(leaveMoonshot, /setUseKimiCoding\(false\)/, 'leaving moonshot must clear the Kimi coding variant');
});

// Run the actual payload transformations with schema-validated synthetic credentials.
function submitBlock(startMarker, endMarker, resultName, ...args) {
  const start = source.indexOf(startMarker);
  const end = source.indexOf(endMarker, start);
  assert.ok(start >= 0 && end > start, `missing submit block starting at ${startMarker}`);
  const { outputText } = ts.transpileModule(source.slice(start, end), {
    compilerOptions: { target: ts.ScriptTarget.ES2023 },
  });
  return new Function(...args, outputText + `
return ${resultName};`);
}

const prepareCredentials = submitBlock(
  'const valuesForSubmit = isEdit', 'const thirdPartyCredentialError', 'credentials',
  'values', 'isEdit', 'derivedChannelType', 'toVertexServiceAccountInputs'
);
const prepareUpdate = submitBlock(
  'const updateInput = {', 'await updateChannelSettings.mutateAsync', 'updateInput',
  'dataWithModels', 'values', 'currentRow', 'isOAuthChannel', 'keepSavedClaudeOAuth'
);

const syntheticGcp = { region: 'us-east5', projectID: 'sample-project', jsonData: '{"type":"service_account"}' };
const model = 'claude-opus-5-5';
const channel = {
  baseURL: 'https://example.test',
  name: 'Synthetic channel',
  supportedModels: [model],
  defaultTestModel: model,
};

function wireCredentials(credentials) {
  return JSON.parse(JSON.stringify(credentials));
}

test('both Anthropic GCP forms reject whitespace-only credential fields', async () => {
  const { createChannelInputSchema, updateChannelInputSchema } = await loadChannelSchema();
  const formValues = {
    ...channel,
    type: 'anthropic_gcp',
    credentials: { gcp: { region: ' ', projectID: ' ', jsonData: ' ' } },
  };
  for (const schema of [createChannelInputSchema, updateChannelInputSchema]) {
    const result = schema.safeParse(formValues);
    assert.equal(result.success, false);
    assert.deepEqual(result.error.issues.map((issue) => issue.path.slice(-1)[0]).sort(), [...requiredGcpFields].sort());
  }
});

test('Anthropic GCP form credentials reach both create and update without inherited API keys', async () => {
  const { createChannelInputSchema, updateChannelInputSchema } = await loadChannelSchema();
  const formValues = {
    ...channel,
    type: 'anthropic_gcp',
    credentials: { gcp: syntheticGcp, apiKey: 'synthetic-inherited-key', apiKeys: ['synthetic-inherited-key-list'] },
  };
  const createValues = createChannelInputSchema.parse(formValues);
  const createCredentials = prepareCredentials(createValues, false, 'anthropic_gcp', toVertexServiceAccountInputs);
  assert.deepEqual(wireCredentials(createCredentials), { gcp: syntheticGcp });

  const updateValues = updateChannelInputSchema.parse(formValues);
  const updateCredentials = prepareCredentials(updateValues, true, 'anthropic_gcp', toVertexServiceAccountInputs);
  const update = prepareUpdate({ ...updateValues, credentials: updateCredentials }, updateValues, formValues, false, false);
  assert.deepEqual(wireCredentials(update.credentials), { gcp: syntheticGcp });
});

test('editing away from Anthropic GCP sends a credentials replacement even with no remaining keys', async () => {
  const { updateChannelInputSchema } = await loadChannelSchema();
  const originalRow = { type: 'anthropic_gcp', credentials: { gcp: syntheticGcp } };
  const values = updateChannelInputSchema.parse({ type: 'anthropic_aws', credentials: { gcp: syntheticGcp } });
  const credentials = prepareCredentials(values, true, 'anthropic_aws', toVertexServiceAccountInputs);
  const update = prepareUpdate({ ...values, credentials }, values, originalRow, false, false);
  assert.deepEqual(wireCredentials(update.credentials), {});
});

test('an unrelated edit keeps existing credentials when no replacement is supplied', async () => {
  const { updateChannelInputSchema } = await loadChannelSchema();
  const originalRow = { type: 'anthropic_aws', credentials: { gcp: syntheticGcp } };
  const values = updateChannelInputSchema.parse({ type: 'anthropic_aws', name: 'Renamed channel' });
  const credentials = prepareCredentials(values, true, 'anthropic_aws', toVertexServiceAccountInputs);
  const update = prepareUpdate({ ...values, credentials }, values, originalRow, false, false);
  assert.equal(Object.hasOwn(update, 'credentials'), false);
});

test('copying into a Gemini Vertex channel preserves its own credentials and drops Anthropic GCP credentials', async () => {
  const { createChannelInputSchema } = await loadChannelSchema();
  const vertexApiKeys = [{ projectID: 'sample-project', apiKey: 'synthetic-vertex-key', region: 'global' }];
  const values = createChannelInputSchema.parse({
    ...channel,
    type: 'gemini_vertex',
    credentials: { gcp: syntheticGcp, vertexApiKeys },
  });
  const credentials = prepareCredentials(values, false, 'gemini_vertex', toVertexServiceAccountInputs);
  assert.deepEqual(wireCredentials(credentials), { vertexApiKeys, vertexServiceAccounts: [] });
});
