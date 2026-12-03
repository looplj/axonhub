// 职责: 验证渠道禁用密钥删除后的详情缓存失效，以及渠道行级弹窗按会话拉取最新快照与失败关闭行为。
// 关联文件:
//   frontend/src/features/channels/components/channels-dialogs.tsx
//   frontend/src/features/channels/data/channels.ts

import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import ts from 'typescript';
import { z } from 'zod';

const compilerOptions = { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX, target: ts.ScriptTarget.ES2023 };
const transpile = (path) => ts.transpileModule(readFileSync(new URL(path, import.meta.url), 'utf8'), { compilerOptions }).outputText;
const channelsDataCode = transpile('../data/channels.ts');
const channelsDialogsCode = transpile('./channels-dialogs.tsx');

function loadModule(code, modules) {
  const exports = {};
  const stub = new Proxy({}, { get: (_, key) => key });
  new Function('require', 'exports', code)((name) => modules[name] ?? stub, exports);
  return exports;
}

function flattenNodes(tree) {
  if (Array.isArray(tree)) return tree.flatMap(flattenNodes);
  if (!tree || typeof tree !== 'object') return [];
  return [tree, ...flattenNodes(tree.props?.children)];
}

test('useChannelDetails isolates dialogSession snapshots and useDeleteDisabledChannelAPIKeys invalidates channel detail cache', () => {
  const invalidatedKeys = [];
  const toasts = [];
  let capturedMutation = null;

  const dataExports = loadModule(channelsDataCode, {
    react: { useEffect() {} },
    zod: { z },
    '@tanstack/react-query': {
      keepPreviousData: Symbol('keepPreviousData'),
      useQueryClient: () => ({ invalidateQueries: ({ queryKey }) => invalidatedKeys.push(queryKey) }),
      useQuery: (options) => options,
      useMutation: (options) => ((capturedMutation = options), options),
    },
    '@/gql/graphql': { graphqlRequest: async () => ({}) },
    '@/gql/pagination': { pageInfoSchema: z.object({ hasNextPage: z.boolean(), endCursor: z.string().nullable().optional() }) },
    'react-i18next': { useTranslation: () => ({ t: (key) => key }) },
    sonner: { toast: { success: (msg) => toasts.push(msg), error() {} } },
    '@/stores/projectStore': { useSelectedProjectId: () => 'proj-1' },
    '@/hooks/use-error-handler': { useErrorHandler: () => ({ handleError() {} }) },
    '../utils/merge': { mergeChannelSettingsForUpdate: (v) => v },
    './channel-query-error': { shouldNotifyChannelQueryError: () => false },
    './schema': {},
  });

  const sharedQuery = dataExports.useChannelDetails('ch-1');
  assert.deepEqual(sharedQuery.queryKey, ['channel', 'ch-1']);
  assert.equal(sharedQuery.staleTime, 0);
  assert.equal(sharedQuery.gcTime, undefined);

  const sessionQuery = dataExports.useChannelDetails('ch-1', { enabled: true, dialogSession: 2 });
  assert.deepEqual(sessionQuery.queryKey, ['channel', 'dialogSnapshot', 'ch-1', 2]);
  assert.equal(sessionQuery.staleTime, Infinity);
  assert.equal(sessionQuery.gcTime, 0);

  dataExports.useDeleteDisabledChannelAPIKeys();
  capturedMutation.onSuccess({ success: true }, { channelID: 'ch-1', keys: ['sk-deleted'] });
  assert.deepEqual(invalidatedKeys, [['channel', 'ch-1'], ['channelDisabledAPIKeys', 'ch-1'], ['channels'], ['provider-quotas']]);
  assert.deepEqual(toasts, ['channels.messages.deleteDisabledAPIKeysSuccess']);
});

function createDialogsHarness() {
  const states = [];
  const effectEntries = [];
  const timeouts = [];
  const errors = [];
  const queryCalls = [];
  let open = null;
  let currentRow = null;
  let resolveQuery = () => ({ data: undefined, isError: false, error: null });
  let cursor = 0;
  let effectCursor = 0;
  let dirtied = false;
  let pendingEffects = [];

  const setOpen = (next) => { open = open === next ? null : next; };
  const setCurrentRow = (next) => { currentRow = typeof next === 'function' ? next(currentRow) : next; };
  const sameDeps = (a, b) => Array.isArray(a) && Array.isArray(b) && a.length === b.length && a.every((v, i) => Object.is(v, b[i]));

  const dialogsExports = loadModule(channelsDialogsCode, {
    react: {
      useState(initial) {
        const slot = cursor++;
        if (!(slot in states)) states[slot] = typeof initial === 'function' ? initial() : initial;
        return [states[slot], (next) => {
          const val = typeof next === 'function' ? next(states[slot]) : next;
          if (!Object.is(states[slot], val)) { states[slot] = val; dirtied = true; }
        }];
      },
      useEffect(effect, deps) {
        const slot = effectCursor++;
        if (!effectEntries[slot] || !sameDeps(effectEntries[slot].deps, deps)) {
          pendingEffects.push({ slot, effect, deps });
        }
      },
    },
    'react/jsx-runtime': {
      Fragment: 'Fragment',
      jsx: (type, props, key) => ({ type, props, key }),
      jsxs: (type, props, key) => ({ type, props, key }),
    },
    '@/hooks/use-error-handler': { useErrorHandler: () => ({ handleError: (err) => errors.push(err) }) },
    '../context/channels-context': { useChannels: () => ({ open, setOpen, currentRow, setCurrentRow, selectedChannels: [] }) },
    '../data/channels': {
      useChannelDetails: (channelID, options) => {
        const result = resolveQuery(channelID, options);
        queryCalls.push({ channelID, options, result });
        return result;
      },
    },
  });

  const renderPass = () => {
    let tree;
    for (let guard = 0; ; guard++) {
      assert.ok(guard < 10, 'render loop exceeded limit');
      dirtied = false; cursor = 0; effectCursor = 0; pendingEffects = [];
      tree = dialogsExports.ChannelsDialogs();
      if (!dirtied) return tree;
    }
  };

  function render() {
    const origSet = globalThis.setTimeout, origClear = globalThis.clearTimeout;
    globalThis.setTimeout = (fn, ms) => { const t = { fn, ms, cleared: false }; timeouts.push(t); return t; };
    globalThis.clearTimeout = (t) => { if (t) t.cleared = true; };
    try {
      let tree = renderPass();
      for (let guard = 0; pendingEffects.length > 0; guard++) {
        assert.ok(guard < 10, 'effect loop exceeded limit');
        const batch = pendingEffects, prevOpen = open, prevRow = currentRow;
        pendingEffects = []; dirtied = false;
        for (const { slot, effect, deps } of batch) {
          effectEntries[slot]?.cleanup?.();
          effectEntries[slot] = { deps, cleanup: effect() };
        }
        if (dirtied || !Object.is(prevOpen, open) || !Object.is(prevRow, currentRow)) tree = renderPass();
      }
      return tree;
    } finally {
      globalThis.setTimeout = origSet; globalThis.clearTimeout = origClear;
    }
  }

  return {
    render,
    flushTimeouts: () => timeouts.forEach((t) => { if (!t.cleared) { t.cleared = true; t.fn(); } }),
    getOpen: () => open,
    getCurrentRow: () => currentRow,
    setContext: (patch) => { if ('open' in patch) open = patch.open; if ('currentRow' in patch) currentRow = patch.currentRow; },
    setQuery: (fn) => { resolveQuery = fn; },
    errors,
    queryCalls,
  };
}

test('ChannelsDialogs waits for per-session snapshot, preserves close animation, and remounts with fresh credentials on switch or rapid reopen', () => {
  const h = createDialogsHarness();
  const listRow = { id: 'ch-1', name: 'OpenAI Pool', type: 'openai' };
  const v1 = { id: 'ch-1', name: 'OpenAI Pool', type: 'openai', credentials: { apiKeys: [{ key: 'sk-keep', name: '主账号' }, { key: 'sk-del', name: '待删' }] } };
  const v2 = { id: 'ch-1', name: 'OpenAI Pool', type: 'openai', credentials: { apiKeys: [{ key: 'sk-keep', name: '主账号' }] } };
  const v3 = { ...v2, settings: { modelMappings: [{ from: 'gpt-4o', to: 'gpt-4o-mini' }] } };

  h.setContext({ currentRow: listRow, open: 'keyManagement' });
  h.setQuery((_id, opts) => {
    assert.equal(opts.enabled, true);
    assert.equal(opts.dialogSession, 1);
    return { data: undefined, isError: false, error: null };
  });
  assert.equal(flattenNodes(h.render()).find((n) => n.type === 'ChannelsAPIKeyManagementDialog'), undefined);

  h.setQuery((_id, opts) => ({ data: opts.dialogSession === 1 ? v1 : undefined, isError: false, error: null }));
  const keyOpen = flattenNodes(h.render()).find((n) => n.type === 'ChannelsAPIKeyManagementDialog');
  assert.equal(keyOpen.key, 'channel-key-management-ch-1-1');
  assert.equal(keyOpen.props.open, true);
  assert.equal(keyOpen.props.currentRow, v1);
  assert.equal(h.getCurrentRow(), v1);

  h.setContext({ open: null });
  const keyClosing = flattenNodes(h.render()).find((n) => n.type === 'ChannelsAPIKeyManagementDialog');
  assert.equal(keyClosing.key, 'channel-key-management-ch-1-1');
  assert.equal(keyClosing.props.open, false);
  assert.equal(keyClosing.props.currentRow, v1);

  h.setContext({ currentRow: listRow, open: 'edit' });
  h.setQuery((_id, opts) => {
    assert.equal(opts.dialogSession, 2);
    return { data: undefined, isError: false, error: null };
  });
  assert.equal(flattenNodes(h.render()).filter((n) => n.type === 'ChannelsActionDialog' && n.key !== 'channel-add').length, 0);

  h.setQuery((_id, opts) => ({ data: opts.dialogSession === 2 ? v2 : undefined, isError: false, error: null }));
  const editDialog = flattenNodes(h.render()).find((n) => n.type === 'ChannelsActionDialog' && n.props.open === true);
  assert.equal(editDialog.key, 'channel-edit-ch-1-2');
  assert.deepEqual(editDialog.props.currentRow.credentials.apiKeys, [{ key: 'sk-keep', name: '主账号' }]);

  editDialog.props.onOpenModelMapping();
  assert.equal(h.getOpen(), 'modelMapping');
  h.setQuery((_id, opts) => ({ data: opts.dialogSession === 3 ? v3 : undefined, isError: false, error: null }));
  const mappingDialog = flattenNodes(h.render()).find((n) => n.type === 'ChannelsModelMappingDialog');
  assert.equal(mappingDialog.key, 'channel-model-mapping-ch-1-3');
  assert.equal(mappingDialog.props.currentRow, v3);

  h.setContext({ open: null });
  h.render();
  h.flushTimeouts();
  assert.equal(flattenNodes(h.render()).find((n) => n.type === 'ChannelsModelMappingDialog'), undefined);
  assert.equal(h.getCurrentRow(), null);
});

test('ChannelsDialogs fails closed on detail error for edit, allows partial fallback for delete, and skips fetch for global dialogs', () => {
  const h = createDialogsHarness();
  const partialRow = { id: 'ch-broken', name: 'Broken Channel', status: 'disabled', type: 'openai' };
  const err = new Error('network timeout');

  h.setContext({ currentRow: partialRow, open: 'edit' });
  h.setQuery(() => ({ data: undefined, isError: true, error: err }));
  assert.equal(flattenNodes(h.render()).filter((n) => n.type === 'ChannelsActionDialog' && n.key !== 'channel-add').length, 0);
  assert.deepEqual(h.errors, [err]);
  assert.equal(h.getOpen(), null);
  assert.equal(h.getCurrentRow(), null);

  h.errors.length = 0;
  h.setContext({ currentRow: partialRow, open: 'delete' });
  const deleteDialog = flattenNodes(h.render()).find((n) => n.type === 'ChannelsDeleteDialog');
  assert.equal(deleteDialog.props.open, true);
  assert.equal(deleteDialog.props.currentRow, partialRow);
  assert.equal(h.errors.length, 0);

  h.queryCalls.length = 0;
  h.setContext({ open: 'add' });
  h.render();
  assert.ok(h.queryCalls.every((c) => c.options.enabled === false));
  h.flushTimeouts();
  h.render();
  assert.equal(h.getCurrentRow(), null);
});
