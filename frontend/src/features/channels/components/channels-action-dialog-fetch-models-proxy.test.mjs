import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

// Regression coverage: model discovery in the channel dialog must send the
// proxy currently configured in the form instead of relying on the saved
// channel's proxy. The dialog has no React component-test setup, so the real
// proxy configuration factory and the real fetchModels.mutateAsync payload are
// extracted from the TSX source and executed directly.
const source = readFileSync(new URL('./channels-action-dialog.tsx', import.meta.url), 'utf8');

function findMatchingDelimiter(text, startIndex, open, close) {
  let depth = 0;
  let quote = null;
  for (let i = startIndex; i < text.length; i++) {
    const char = text[i];
    if (quote) {
      if (char === '\\') {
        i++;
        continue;
      }
      if (char === quote) quote = null;
      continue;
    }
    if (char === "'" || char === '"' || char === '`') {
      quote = char;
      continue;
    }
    if (char === open) depth++;
    if (char === close) {
      depth--;
      if (depth === 0) return i;
    }
  }
  throw new Error(`unterminated ${open}${close} block`);
}

function extractObjectLiteral(text, startIndex) {
  const open = text.indexOf('{', startIndex);
  assert.notEqual(open, -1, 'expected an object literal');
  const close = findMatchingDelimiter(text, open, '{', '}');
  return text.slice(open, close + 1);
}

function findTopLevelProperty(objectSource, propertyName) {
  assert.equal(objectSource[0], '{', 'expected an object literal');
  let depth = 0;
  let quote = null;
  for (let i = 0; i < objectSource.length; i++) {
    const char = objectSource[i];
    if (quote) {
      if (char === '\\') {
        i++;
        continue;
      }
      if (char === quote) quote = null;
      continue;
    }
    if (char === "'" || char === '"' || char === '`') {
      quote = char;
      continue;
    }
    if (char === '{' || char === '[' || char === '(') {
      depth++;
      continue;
    }
    if (char === '}' || char === ']' || char === ')') {
      depth--;
      continue;
    }
    if (depth !== 1 || !objectSource.startsWith(propertyName, i)) continue;
    const previous = objectSource[i - 1];
    if (i !== 1 && !/[\s,{]/.test(previous)) continue;
    let valueStart = i + propertyName.length;
    while (/\s/.test(objectSource[valueStart] ?? '')) valueStart++;
    if (objectSource[valueStart] !== ':') continue;
    return valueStart + 1;
  }
  return null;
}

const handlerStart = source.indexOf('const handleFetchModels = useCallback');
const handlerEnd = source.indexOf('const handleSyncNow = useCallback', handlerStart);
assert.ok(handlerStart >= 0 && handlerEnd > handlerStart, 'the model fetch handler must exist');
const fetchHandler = source.slice(handlerStart, handlerEnd);

const mutateCallStart = fetchHandler.indexOf('fetchModels.mutateAsync({');
assert.notEqual(mutateCallStart, -1, 'the handler must fetch via the mutation');
const mutateInputSource = extractObjectLiteral(fetchHandler, fetchHandler.indexOf('{', mutateCallStart));

const proxyValueStart = findTopLevelProperty(mutateInputSource, 'proxy');
assert.notEqual(proxyValueStart, null, 'fetchModels.mutateAsync must send a proxy property');
let proxyValueIndex = proxyValueStart;
while (/\s/.test(mutateInputSource[proxyValueIndex] ?? '')) proxyValueIndex++;
assert.equal(
  mutateInputSource[proxyValueIndex],
  '{',
  'the proxy payload must be an unconditional object literal, not a claudeOAuth conditional'
);
const proxyPayloadSource = extractObjectLiteral(mutateInputSource, proxyValueIndex);

const memoStart = source.indexOf('const proxyConfig: ProxyConfig | undefined = useMemo(() => {');
assert.notEqual(memoStart, -1, 'the form proxy configuration must stay a useMemo value');
const factoryStart = source.indexOf('() => {', memoStart);
const factoryOpen = source.indexOf('{', factoryStart);
const factoryClose = findMatchingDelimiter(source, factoryOpen, '{', '}');
const proxyConfigFactorySource = source.slice(factoryStart, factoryClose + 1);

function evaluateProxyConfig({ proxyType, proxyUrl, proxyUsername = '', proxyPassword = '' }) {
  const build = new Function(
    'ProxyType',
    'proxyType',
    'proxyUrl',
    'proxyUsername',
    'proxyPassword',
    `return (${proxyConfigFactorySource});`
  );
  return build({ DISABLED: 'disabled', ENVIRONMENT: 'environment', URL: 'url' }, proxyType, proxyUrl, proxyUsername, proxyPassword)();
}

const evaluateProxyPayload = new Function('proxyType', 'proxyConfig', 'currentRow', `return (${proxyPayloadSource});`);

test('拉取模型 sends the current form proxy for every channel type, not only Claude OAuth', () => {
  assert.doesNotMatch(proxyPayloadSource, /claudeOAuth/, 'the proxy payload must not be gated on Claude OAuth');
  assert.match(proxyPayloadSource, /type:\s*proxyType/, 'the proxy payload must always include the ProxyType');
  assert.match(proxyPayloadSource, /\.\.\.proxyConfig/, 'the proxy payload must spread the form proxy configuration');
  assert.match(
    fetchHandler,
    /proxy:\s*\{\s*type:\s*proxyType,\s*\.\.\.proxyConfig,/,
    'handleFetchModels must send the form proxy unconditionally'
  );
});

test('URL proxy sends its type, address, credentials and the saved connection-reuse setting', () => {
  const proxyConfig = evaluateProxyConfig({
    proxyType: 'url',
    proxyUrl: 'http://proxy.example.test:8080',
    proxyUsername: 'demo-user',
    proxyPassword: 'demo-pass',
  });
  assert.deepEqual(proxyConfig, {
    type: 'url',
    url: 'http://proxy.example.test:8080',
    username: 'demo-user',
    password: 'demo-pass',
  });

  const payload = evaluateProxyPayload('url', proxyConfig, { settings: { proxy: { disableConnectionReuse: true } } });
  assert.deepEqual(payload, {
    type: 'url',
    url: 'http://proxy.example.test:8080',
    username: 'demo-user',
    password: 'demo-pass',
    disableConnectionReuse: true,
  });
});

test('disabled and environment modes keep their type and never reuse the saved proxy address', () => {
  for (const proxyType of ['disabled', 'environment']) {
    const proxyConfig = evaluateProxyConfig({
      proxyType,
      proxyUrl: 'http://saved-proxy.example.test:8080',
      proxyUsername: 'saved-user',
      proxyPassword: 'saved-pass',
    });
    assert.equal(proxyConfig, undefined, `${proxyType} must not build a URL proxy configuration`);

    const payload = evaluateProxyPayload(proxyType, proxyConfig, {
      settings: {
        proxy: {
          type: 'url',
          url: 'http://saved-proxy.example.test:8080',
          username: 'saved-user',
          password: 'saved-pass',
          disableConnectionReuse: false,
        },
      },
    });
    assert.equal(payload.type, proxyType);
    assert.equal(payload.url, undefined);
    assert.equal(payload.username, undefined);
    assert.equal(payload.password, undefined);
    assert.equal(payload.disableConnectionReuse, false);
  }
});

test('a new channel sends the URL proxy without a saved connection-reuse flag', () => {
  const proxyConfig = evaluateProxyConfig({ proxyType: 'url', proxyUrl: 'http://proxy.example.test:8080' });
  const payload = evaluateProxyPayload('url', proxyConfig, undefined);
  assert.deepEqual(payload, {
    type: 'url',
    url: 'http://proxy.example.test:8080',
    disableConnectionReuse: undefined,
  });
});
