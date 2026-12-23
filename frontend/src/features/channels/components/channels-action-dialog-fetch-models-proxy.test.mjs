import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { buildFetchModelsProxy } from './channels-fetch-models-proxy.ts';

// Regression coverage: model discovery in the channel dialog must send the
// proxy currently configured in the form for new/duplicate dialogs, and omit
// the proxy for edit dialogs (which have no proxy editor) so the backend reads
// the latest saved channel proxy instead of a stale dialog snapshot.
const source = readFileSync(new URL('./channels-action-dialog.tsx', import.meta.url), 'utf8');

const handlerStart = source.indexOf('const handleFetchModels = useCallback');
const handlerEnd = source.indexOf('const handleSyncNow = useCallback', handlerStart);
assert.ok(handlerStart >= 0 && handlerEnd > handlerStart, 'the model fetch handler must exist');
const fetchHandler = source.slice(handlerStart, handlerEnd);

test('新建 URL 渠道发送当前表单代理，包括地址与凭据', () => {
  const payload = buildFetchModelsProxy({
    isEdit: false,
    proxyType: 'url',
    proxyConfig: {
      type: 'url',
      url: 'http://proxy.example.test:8080',
      username: 'demo-user',
      password: 'demo-pass',
    },
  });
  assert.deepEqual(payload, {
    type: 'url',
    url: 'http://proxy.example.test:8080',
    username: 'demo-user',
    password: 'demo-pass',
  });
});

test('新建 disabled / environment 只发送代理类型，不携带地址和凭据', () => {
  for (const proxyType of ['disabled', 'environment']) {
    const payload = buildFetchModelsProxy({ isEdit: false, proxyType });
    assert.deepEqual(payload, { type: proxyType });
  }
});

test('复制渠道（isEdit=false）发送当前表单代理而不是源渠道快照', () => {
  const payload = buildFetchModelsProxy({
    isEdit: false,
    proxyType: 'url',
    proxyConfig: { type: 'url', url: 'http://edited-proxy.example.test:8080' },
  });
  assert.deepEqual(payload, { type: 'url', url: 'http://edited-proxy.example.test:8080' });
});

test('编辑态省略 proxy，避免用打开弹窗时的快照覆盖最新保存配置', () => {
  const scenarios = [
    { proxyType: 'url', proxyConfig: { type: 'url', url: 'http://stale-proxy.example.test:8080' } },
    { proxyType: 'environment', proxyConfig: undefined },
    { proxyType: 'disabled', proxyConfig: undefined },
  ];
  for (const scenario of scenarios) {
    const payload = buildFetchModelsProxy({ isEdit: true, ...scenario });
    assert.equal(payload, undefined, `${scenario.proxyType} must not override the saved proxy in edit mode`);
  }
});

test('handleFetchModels uses the pure proxy builder and keeps the Claude OAuth special cases', () => {
  const mutateCallStart = fetchHandler.indexOf('fetchModels.mutateAsync({');
  assert.notEqual(mutateCallStart, -1, 'the handler must fetch via the mutation');
  const mutateInput = fetchHandler.slice(mutateCallStart);
  assert.match(
    mutateInput,
    /proxy:\s*buildFetchModelsProxy\(\{\s*isEdit,\s*proxyType,\s*proxyConfig\s*\}\)/,
    'the proxy payload must come from buildFetchModelsProxy so edit mode omits it'
  );
  assert.doesNotMatch(fetchHandler, /proxy:\s*claudeOAuth/, 'the proxy payload must not be gated on Claude OAuth');
  assert.doesNotMatch(fetchHandler, /disableConnectionReuse/, 'the fetch payload must not replay a saved connection-reuse snapshot');
  assert.match(fetchHandler, /const claudeOAuth = channelType === 'claudecode' && authMode === 'official';/);
  assert.match(fetchHandler, /const sameSavedClaudeOAuth = claudeOAuth && keepSavedClaudeOAuth && baseURL === currentRow\?\.baseURL;/);
  assert.ok(
    fetchHandler.includes('apiKey: sameSavedClaudeOAuth ? undefined : firstApiKey || undefined,'),
    'Claude OAuth saved-credential semantics must stay intact'
  );
});

test('URL 模式空地址在请求前被 trim 校验拦截', () => {
  assert.ok(fetchHandler.includes("toast.error(t('channels.dialogs.proxy.fields.url.required'))"));
  assert.match(fetchHandler, /!isEdit && proxyType === ProxyType\.URL && !proxyUrl\.trim\(\)/);
  assert.ok(
    fetchHandler.indexOf('proxyUrl.trim()') < fetchHandler.indexOf('fetchModels.mutateAsync('),
    'the empty URL check must run before the mutation'
  );
  assert.match(source, /const trimmedProxyUrl = proxyUrl\.trim\(\);/);
  assert.match(source, /url: trimmedProxyUrl,/);
});
