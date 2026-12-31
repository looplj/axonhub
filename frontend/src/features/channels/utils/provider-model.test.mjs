import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import ts from 'typescript';

const source = readFileSync(join(import.meta.dirname, 'provider-model.ts'), 'utf8');
const transpiled = ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2023 },
}).outputText;
const {
  findProviderModelById,
  normalizeProviderKeyFromChannelType,
  resolveDefaultProviderIdFromChannelType,
  shouldBlockUnmatchedInlineModelSwitch,
} = await import(`data:text/javascript;base64,${Buffer.from(transpiled).toString('base64')}`);

const providersData = {
  providers: {
    openai: {
      models: [
        { id: 'shared-model', cost: { input: 1, output: 2 } },
        { id: 'openai-only', cost: { input: 3 } },
      ],
    },
    google: {
      models: [
        { id: 'shared-model', cost: { input: 4, output: 5 } },
        { id: 'gemini-only', cost: { input: 6 } },
      ],
    },
  },
};

// Online raw catalog shape: both the online IDs (zhipuai / alibaba-cn / doubao)
// and the developer-style IDs (zai / alibaba / bytedance) exist with different prices.
const mixedCatalog = {
  providers: {
    zhipuai: { models: [{ id: 'glm-5.1', cost: { input: 0.89637, output: 3.58548 } }] },
    zai: { models: [{ id: 'glm-5.1', cost: { input: 1.4, output: 4.4 } }] },
    'alibaba-cn': { models: [{ id: 'qwen3.7-max', cost: { input: 1.65, output: 4.951 } }] },
    alibaba: { models: [{ id: 'qwen3.7-max', cost: { input: 2.5, output: 7.5 } }] },
    doubao: { models: [{ id: 'doubao-seed-1.6', cost: { input: 0.1, output: 0.3 } }] },
    bytedance: { models: [{ id: 'doubao-seed-1.6', cost: { input: 0.2, output: 0.6 } }] },
  },
};

// Built-in developer catalog shape: only the filtered/renamed IDs.
const builtinCatalog = {
  providers: {
    zai: { models: [{ id: 'glm-5.1', cost: { input: 1.4, output: 4.4 } }] },
    alibaba: { models: [{ id: 'qwen3.7-max', cost: { input: 2.5, output: 7.5 } }] },
    bytedance: { models: [{ id: 'doubao-seed-1.6', cost: { input: 0.2, output: 0.6 } }] },
  },
};

test('finds a model only in the explicitly selected provider', () => {
  const result = findProviderModelById(providersData, 'shared-model', 'google');

  assert.equal(result?.providerId, 'google');
  assert.equal(result?.model.cost?.input, 4);
});

test('provider lookup is independent of catalog order', () => {
  const reversedProvidersData = {
    providers: Object.fromEntries(Object.entries(providersData.providers).reverse()),
  };

  assert.equal(findProviderModelById(reversedProvidersData, 'shared-model', 'openai')?.model.cost?.input, 1);
  assert.equal(findProviderModelById(reversedProvidersData, 'shared-model', 'google')?.model.cost?.input, 4);
});

test('does not fall back to another provider when the selected provider lacks the model', () => {
  assert.equal(findProviderModelById(providersData, 'openai-only', 'google'), null);
});

test('returns null when no provider is supplied or the provider does not exist', () => {
  assert.equal(findProviderModelById(providersData, 'shared-model'), null);
  assert.equal(findProviderModelById(providersData, 'shared-model', ''), null);
  assert.equal(findProviderModelById(providersData, 'shared-model', 'missing-provider'), null);
});

test('a manually picked provider uses its own price for a model shared by multiple providers', () => {
  assert.equal(findProviderModelById(mixedCatalog, 'qwen3.7-max', 'alibaba-cn')?.model.cost?.input, 1.65);
  assert.equal(findProviderModelById(mixedCatalog, 'qwen3.7-max', 'alibaba')?.model.cost?.input, 2.5);
  assert.equal(findProviderModelById(mixedCatalog, 'glm-5.1', 'zhipuai')?.model.cost?.input, 0.89637);
  assert.equal(findProviderModelById(mixedCatalog, 'glm-5.1', 'zai')?.model.cost?.input, 1.4);
});

test('maps channel families to their preferred online catalog provider ids', () => {
  const mappings = [
    ['anthropic', 'anthropic'],
    ['gemini', 'google'],
    ['gemini_openai', 'google'],
    ['zhipu', 'zhipuai'],
    ['zhipu_anthropic', 'zhipuai'],
    ['zai', 'zai'],
    ['zai_anthropic', 'zai'],
    ['doubao', 'doubao'],
    ['doubao_anthropic', 'doubao'],
    ['bailian', 'alibaba-cn'],
    ['bailian_responses', 'alibaba-cn'],
    ['bailian_anthropic', 'alibaba-cn'],
    ['openai_responses', 'openai'],
    ['deepseek_anthropic', 'deepseek'],
    ['minimax_anthropic', 'minimax'],
    ['longcat_anthropic', 'longcat'],
    ['xiaomi_anthropic', 'xiaomi'],
    ['moonshot_anthropic', 'moonshot'],
    ['xai_responses', 'xai'],
    ['mistral', 'mistral'],
  ];

  for (const [channelType, expectedProviderId] of mappings) {
    assert.equal(normalizeProviderKeyFromChannelType(channelType), expectedProviderId, channelType);
  }
});

test('returns an empty provider for unknown, aggregator, and region/cloud/subscription variants', () => {
  for (const channelType of [
    '',
    null,
    undefined,
    'unknown_provider',
    'openrouter',
    'vercel',
    'aihubmix',
    'zenmux_gemini',
    'volcengine',
    'volcengine_anthropic',
    'github_copilot',
    'qiniu',
    'codex',
    'anthropic_gcp',
    'gemini_vertex',
    'xai_subscription',
    'moonshot_coding',
    'mistral_studio',
    'mistral_vibe',
  ]) {
    assert.equal(normalizeProviderKeyFromChannelType(channelType), '', String(channelType));
  }
});

test('default provider resolution picks the online catalog id without mixing up sibling providers', () => {
  assert.equal(resolveDefaultProviderIdFromChannelType('zhipu', mixedCatalog), 'zhipuai');
  assert.equal(resolveDefaultProviderIdFromChannelType('zhipu_anthropic', mixedCatalog), 'zhipuai');
  assert.equal(resolveDefaultProviderIdFromChannelType('zai', mixedCatalog), 'zai');
  assert.equal(resolveDefaultProviderIdFromChannelType('zai_anthropic', mixedCatalog), 'zai');

  const zhipuProvider = resolveDefaultProviderIdFromChannelType('zhipu', mixedCatalog);
  assert.equal(findProviderModelById(mixedCatalog, 'glm-5.1', zhipuProvider)?.model.cost?.input, 0.89637);
  const zaiProvider = resolveDefaultProviderIdFromChannelType('zai', mixedCatalog);
  assert.equal(findProviderModelById(mixedCatalog, 'glm-5.1', zaiProvider)?.model.cost?.input, 1.4);

  assert.equal(resolveDefaultProviderIdFromChannelType('bailian', mixedCatalog), 'alibaba-cn');
  assert.equal(resolveDefaultProviderIdFromChannelType('bailian_responses', mixedCatalog), 'alibaba-cn');
  assert.equal(resolveDefaultProviderIdFromChannelType('bailian_anthropic', mixedCatalog), 'alibaba-cn');
  const bailianProvider = resolveDefaultProviderIdFromChannelType('bailian', mixedCatalog);
  assert.equal(findProviderModelById(mixedCatalog, 'qwen3.7-max', bailianProvider)?.model.cost?.input, 1.65);

  assert.equal(resolveDefaultProviderIdFromChannelType('doubao', mixedCatalog), 'doubao');
  assert.equal(resolveDefaultProviderIdFromChannelType('doubao_anthropic', mixedCatalog), 'doubao');
});

test('default provider resolution supports online doubao and builtin bytedance catalog shapes', () => {
  const onlineOnly = { providers: { doubao: mixedCatalog.providers.doubao } };
  const builtinOnly = { providers: { bytedance: mixedCatalog.providers.bytedance } };

  assert.equal(resolveDefaultProviderIdFromChannelType('doubao', onlineOnly), 'doubao');
  assert.equal(resolveDefaultProviderIdFromChannelType('doubao_anthropic', onlineOnly), 'doubao');
  assert.equal(resolveDefaultProviderIdFromChannelType('doubao', builtinOnly), 'bytedance');
  assert.equal(resolveDefaultProviderIdFromChannelType('doubao_anthropic', builtinOnly), 'bytedance');
});

test('default provider resolution falls back to builtin developer ids only when the online id is absent', () => {
  assert.equal(resolveDefaultProviderIdFromChannelType('zhipu', builtinCatalog), 'zai');
  assert.equal(resolveDefaultProviderIdFromChannelType('zhipu_anthropic', builtinCatalog), 'zai');
  assert.equal(resolveDefaultProviderIdFromChannelType('bailian', builtinCatalog), 'alibaba');
  assert.equal(resolveDefaultProviderIdFromChannelType('bailian_anthropic', builtinCatalog), 'alibaba');
  assert.equal(resolveDefaultProviderIdFromChannelType('doubao', builtinCatalog), 'bytedance');
});

test('default provider resolution leaves the provider empty when the catalog cannot confirm it', () => {
  assert.equal(resolveDefaultProviderIdFromChannelType('zhipu', { providers: { openai: { models: [] } } }), '');
  assert.equal(resolveDefaultProviderIdFromChannelType('bailian', { providers: { zhipuai: { models: [] } } }), '');
  assert.equal(resolveDefaultProviderIdFromChannelType('doubao', { providers: { openai: { models: [] } } }), '');
  assert.equal(resolveDefaultProviderIdFromChannelType('anthropic_gcp', mixedCatalog), '');
  assert.equal(resolveDefaultProviderIdFromChannelType('xai_subscription', mixedCatalog), '');
  assert.equal(resolveDefaultProviderIdFromChannelType('unknown_provider', mixedCatalog), '');
  assert.equal(resolveDefaultProviderIdFromChannelType('zhipu', null), '');
  assert.equal(resolveDefaultProviderIdFromChannelType('zhipu', undefined), '');
});

test('blocks inline model switches from an existing model when the target misses the provider catalog', () => {
  assert.equal(shouldBlockUnmatchedInlineModelSwitch('qwen3.7-max'), true);
  assert.equal(shouldBlockUnmatchedInlineModelSwitch(' glm-5.1 '), true);
});

test('allows inline model switches on empty or duplicated cards to keep manual or copied prices', () => {
  assert.equal(shouldBlockUnmatchedInlineModelSwitch(''), false);
  assert.equal(shouldBlockUnmatchedInlineModelSwitch('   '), false);
  assert.equal(shouldBlockUnmatchedInlineModelSwitch(null), false);
  assert.equal(shouldBlockUnmatchedInlineModelSwitch(undefined), false);
});
