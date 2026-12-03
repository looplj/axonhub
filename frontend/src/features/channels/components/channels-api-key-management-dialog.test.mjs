import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import ts from 'typescript';

// Execute the shipped component with controlled hooks and mutation boundaries. The
// returned JSX tree retains its real event handlers and status/count computations.
const { outputText } = ts.transpileModule(
  readFileSync(new URL('./channels-api-key-management-dialog.tsx', import.meta.url), 'utf8'),
  { compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX, target: ts.ScriptTarget.ES2023 } }
);

function manager(type = 'gemini_vertex', { apiKeys, disabledAPIKeys = [] } = {}) {
  const ref = 'vertex-sa:synthetic-account';
  const state = [];
  let cursor = 0;
  let initialized = false;
  let disabled = false;
  const effects = [];
  const updates = [];
  const deleteDisabledCalls = [];
  const errors = [];
  let latestCredentials;
  let latestDisabledAPIKeys = structuredClone(disabledAPIKeys);
  let fetches = 0;
  const updateServerCredentials = (patch) => {
    latestCredentials = { ...latestCredentials, ...patch };
  };
  const mutation = (mutateAsync = async () => {}) => ({ mutateAsync, isPending: false });
  const hooks = {
    useState(initial) {
      const slot = cursor++;
      if (!(slot in state)) state[slot] = initial;
      return [state[slot], (next) => { state[slot] = typeof next === 'function' ? next(state[slot]) : next; }];
    },
    useMemo: (compute) => compute(),
    useRef: (current) => ({ current }),
    useEffect: (effect) => { if (!initialized) effects.push(effect); },
  };
  const data = {
    fetchLatestChannel: async () => {
      fetches++;
      return { ...currentRow, credentials: structuredClone(latestCredentials), disabledAPIKeys: structuredClone(latestDisabledAPIKeys) };
    },
    useChannelDisabledAPIKeys: () => ({
      data: disabled ? [...currentRow.disabledAPIKeys, { key: ref }] : currentRow.disabledAPIKeys,
      isLoading: false,
    }),
    useDisableChannelAPIKey: () => mutation(async () => { disabled = true; }),
    useEnableChannelAPIKey: () => mutation(async () => { disabled = false; }),
    useTestChannelAPIKey: () => mutation(async () => ({ keyPrefix: 'synthetic', success: true, latency: 1, disabled })),
    useUpdateChannel: () => mutation(async (update) => {
      updates.push(update);
      updateServerCredentials(structuredClone(update.input.credentials));
    }),
    useDeleteDisabledChannelAPIKeys: () => mutation(async (deletion) => {
      deleteDisabledCalls.push(deletion);
    }),
  };
  const currentRow = {
    id: 'channel-synthetic', type, name: 'synthetic',
    disabledAPIKeys,
    credentials: type === 'gemini_vertex'
      ? { apiKeys: [{ key: 'synthetic-key' }], vertexServiceAccounts: [{ credentialRef: ref, jsonData: '{}', projectID: 'synthetic' }] }
      : { apiKeys: apiKeys ?? [{ key: 'first-key', name: '主账号' }, { key: 'second-key', name: '备用账号' }] },
  };
  latestCredentials = structuredClone(currentRow.credentials);
  const modules = {
    react: hooks,
    'react/jsx-runtime': { jsx: (type, props) => ({ type, props }), jsxs: (type, props) => ({ type, props }) },
    'react-i18next': { useTranslation: () => ({ t: (key) => key }) },
    '@/hooks/use-error-handler': { useErrorHandler: () => ({ handleError: (error) => errors.push(error.message) }) },
    '../context/channels-context': { useChannels: () => ({ currentRow, setOpen() {} }) },
    '../data/channels': data,
    '../data/vertex-service-account': {
      getVertexServiceAccountIdentity: () => ({ clientEmail: 'synthetic@example.invalid' }),
      maskVertexCredentialRef: () => 'masked',
      toVertexServiceAccountInputs: (accounts) => accounts.map(({ credentialRef, ...input }) => input),
    },
  };
  const exports = {};
  new Function('require', 'exports', outputText)((name) => modules[name] ?? new Proxy({}, { get: (_, key) => key }), exports);
  function render() {
    cursor = 0;
    let tree = exports.ChannelsAPIKeyManagementDialog({ currentRow, open: true, onOpenChange() {} });
    if (!initialized) {
      initialized = true;
      effects.forEach((effect) => effect());
      cursor = 0;
      tree = exports.ChannelsAPIKeyManagementDialog({ currentRow, open: true, onOpenChange() {} });
    }
    return tree;
  }
  return {
    render,
    updates,
    deleteDisabledCalls,
    errors,
    isServerDisabled: () => disabled,
    getCredentialFetchCount: () => fetches,
    updateServerCredentials,
    setServerDisabledAPIKeys: (keys) => { latestDisabledAPIKeys = keys; },
  };
}

function nodes(tree) {
  if (Array.isArray(tree)) return tree.flatMap(nodes);
  if (!tree || typeof tree !== 'object') return [];
  return [tree, ...nodes(tree.props?.children)];
}

function accountRow(tree) {
  return nodes(tree).find((node) => node.type === 'TableRow' && node.props.children?.[0]?.props.className === 'font-medium');
}

async function toggle(manager, label) {
  const row = accountRow(manager.render());
  const button = nodes(row).find((node) => node.props?.['aria-label'] === `channels.dialogs.keyManagement.${label}`);
  assert.ok(button, `${label} action must be visible`);
  const popover = nodes(row).find((node) => node.type === 'Popover' && nodes(node).includes(button));
  popover.props.onOpenChange(true);
  const confirmation = nodes(accountRow(manager.render())).find(
    (node) => node.type === 'Popover' && node.props.open
  );
  await nodes(confirmation).find((node) => node.type === 'Button' && node.props.children === 'common.buttons.confirm').props.onClick();
}

async function importKeys(view, text) {
  nodes(view.render()).find((node) => node.type === 'Textarea').props.onChange({ target: { value: text } });
  const importButton = nodes(view.render()).find((node) =>
    node.type === 'Button' && Array.isArray(node.props.children) && node.props.children.includes('channels.dialogs.keyManagement.importButton')
  );
  await importButton.props.onClick();
}

async function deleteNamedKey(view, name) {
  const row = nodes(view.render()).find((node) =>
    node.type === 'TableRow' && nodes(node).some((child) => child.props?.children === name)
  );
  const deletion = nodes(row).find((node) =>
    node.type === 'Popover' && nodes(node).some((child) => child.props?.children === 'channels.dialogs.keyManagement.confirmDelete')
  );
  deletion.props.onOpenChange(true);
  const confirmation = nodes(view.render()).find((node) => node.type === 'Popover' && node.props.open);
  await nodes(confirmation).find((node) => node.type === 'Button' && node.props.children === 'common.buttons.confirm').props.onClick();
}

test('a tested disabled JSON credential becomes enabled after successful recovery', async () => {
  const view = manager();
  await toggle(view, 'disable');
  const testButton = nodes(accountRow(view.render())).find(
    (node) => node.props?.['aria-label'] === 'channels.dialogs.keyManagement.test'
  );
  await testButton.props.onClick();
  await toggle(view, 'enable');

  assert.equal(view.isServerDisabled(), false);
  const row = accountRow(view.render());
  assert.ok(nodes(row).some((node) => node.props?.['aria-label'] === 'channels.dialogs.keyManagement.disable'));
  assert.equal(nodes(row).some((node) => node.props?.children === 'channels.dialogs.keyManagement.disabled'), false);
});

test('key management renders key names and preserves latest server names on import and delete', async () => {
  const view = manager('openai');
  assert.ok(nodes(view.render()).some((node) => node.type === 'span' && node.props.children === '主账号'));

  const gcp = { projectID: 'synthetic', region: 'global', jsonData: '{}' };
  view.updateServerCredentials({
    apiKeys: [{ key: 'first-key', name: 'Server renamed' }, { key: 'second-key', name: '备用账号' }],
    gcp,
  });
  await importKeys(view, 'new-key\nfirst-key');
  assert.deepEqual(view.updates[0].input.credentials.apiKeys, [
    { key: 'first-key', name: 'Server renamed' },
    { key: 'second-key', name: '备用账号' },
    { key: 'new-key' },
  ]);
  assert.deepEqual(view.updates[0].input.credentials.gcp, gcp);

  view.setServerDisabledAPIKeys([{ key: 'second-key', expiresAt: '2000-01-01T00:00:00Z' }]);
  await deleteNamedKey(view, 'Server renamed');
  assert.deepEqual(view.updates[1].input.credentials.apiKeys, [
    { key: 'second-key', name: '备用账号' },
    { key: 'new-key' },
  ]);
  assert.deepEqual(view.errors, []);
});

test('deletion validates fresh enabled credentials across the whole batch before mutating', async () => {
  const view = manager('openai', {
    apiKeys: [{ key: 'first-key', name: '主账号' }, { key: 'second-key' }, { key: 'spare-key' }],
    disabledAPIKeys: [{ key: 'second-key' }],
  });
  const tree = view.render();
  view.setServerDisabledAPIKeys([{ key: 'second-key' }, { key: 'spare-key' }]);

  const checkboxes = nodes(tree).filter((node) => node.type === 'Checkbox' && !node.props['aria-label']);
  checkboxes[1].props.onCheckedChange(true);
  checkboxes[0].props.onCheckedChange(true);
  const deletion = nodes(view.render()).find((node) =>
    node.type === 'Popover' && nodes(node).some((child) => child.props?.children === 'channels.dialogs.keyManagement.confirmDeleteSelected')
  );
  deletion.props.onOpenChange(true);
  const confirmation = nodes(view.render()).find((node) => node.type === 'Popover' && node.props.open);
  await nodes(confirmation).find((node) => node.type === 'Button' && node.props.children === 'common.buttons.confirm').props.onClick();

  assert.equal(view.getCredentialFetchCount(), 1);
  assert.deepEqual(view.deleteDisabledCalls, []);
  assert.deepEqual(view.updates, []);
  assert.deepEqual(view.errors, ['channels.dialogs.fields.apiKey.mustKeepOne']);
});
