import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import ts from 'typescript';

const read = (path) => readFileSync(new URL(path, import.meta.url), 'utf8');
const channels = read('../data/channels.ts');
const hook = channels.slice(channels.indexOf('const channelSettingsUpdateQueues'), channels.indexOf('export interface SaveChannelEndpointsInput'));

// Run the actual submit handler and mutation queue with an in-memory server.
function openDialog(name) {
  const dialog = read(`./channels-${name}-dialog.tsx`);
  const code = [
    hook,
    ...(dialog.match(/^function (?:normalize|parseOptionalPositiveInt)\b[\s\S]*?^}/gm) ?? []),
    dialog.match(/^  const \w+ = useUpdateChannelSettings\(\);/m)[0],
    dialog.match(/^  const onSubmit = async [\s\S]*?^  };/m)[0],
  ].join('\n');
  const { outputText } = ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2023 },
  });

  const currentRow = { id: 'chan', settings: { codexCreditPolicy: 'ALWAYS', rateLimit: { rpm: 1 } } };
  let stored = currentRow.settings;
  const patches = [];
  const stubs = {
    currentRow,
    useQueryClient: () => ({}),
    useTranslation: () => ({}),
    useErrorHandler: () => ({}),
    useMutation: ({ mutationFn }) => ({ mutateAsync: mutationFn }),
    fetchLatestChannel: () => assert.fail('settings-only edits must not trigger a read/replace'),
    updateChannelSettingsRequest: async (_, patch) => {
      await Promise.resolve();
      patches.push(JSON.parse(JSON.stringify(patch)));
      stored = { ...stored, ...patch };
    },
    t: (key) => key,
    toast: { success() {}, error: assert.fail },
    onOpenChange() {},
    ProxyType: { URL: 'url' },
    hasSystemScope: () => false,
    newMapping: { from: '', to: '' },
    queryClient: { setQueryData() {} },
    validateOverrideOperations: () => null,
    isValidBodyOp: () => true,
    isValidHeaderOp: () => true,
  };
  const { onSubmit, useUpdateChannelSettings } = new Function(
    'exports', ...Object.keys(stubs), `${outputText}\nreturn { onSubmit, useUpdateChannelSettings };`
  )({}, ...Object.values(stubs));

  return async (values) => {
    const disable = useUpdateChannelSettings().mutateAsync({ id: currentRow.id, patch: { codexCreditPolicy: 'DISABLED' } });
    await Promise.all([disable, onSubmit(values)]);
    assert.equal(stored.codexCreditPolicy, 'DISABLED');
    return patches.slice(1);
  };
}

for (const [dialog, values, expected] of [
  ['proxy', { type: 'disabled' }, { proxy: { type: 'disabled' } }],
  ['rate-limit', { rpm: 10 }, { rateLimit: { rpm: 10, tpm: null, maxConcurrent: null, queueSize: null, queueTimeoutMs: null } }],
  ['rate-limit', { rpm: '' }, { rateLimit: { rpm: null, tpm: null, maxConcurrent: null, queueSize: null, queueTimeoutMs: null } }],
  ['model-mapping', { modelMappings: [], hideMappedModels: false }, { modelMappings: [], hideMappedModels: false, autoTrimedModelPrefixes: [] }],
  ['override', {}, { headerOverrideOperations: [], bodyOverrideOperations: [] }],
  ['transform-options', {}, { transformOptions: { reasoningEffortMapping: [], maxImages: null, imagePruneBatchSize: null } }],
]) {
  test(`stale ${dialog} dialog submits only ${JSON.stringify(values)} after a concurrent credit disable`, async () => {
    const edits = await openDialog(dialog)(values);
    assert.deepEqual(edits, [expected]);
  });
}
