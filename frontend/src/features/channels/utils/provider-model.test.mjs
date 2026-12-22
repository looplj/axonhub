import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import ts from 'typescript';

const source = readFileSync(join(import.meta.dirname, 'provider-model.ts'), 'utf8');
const transpiled = ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2023 },
}).outputText;
const { findProviderModelById, normalizeProviderKeyFromChannelType } = await import(
  `data:text/javascript;base64,${Buffer.from(transpiled).toString('base64')}`
);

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

test('maps verified channel families to catalog provider ids', () => {
  const mappings = [
    ['gemini', 'google'],
    ['gemini_openai', 'google'],
    ['gemini_vertex', 'google'],
    ['zhipu', 'zai'],
    ['zhipu_anthropic', 'zai'],
    ['zai', 'zai'],
    ['zai_anthropic', 'zai'],
    ['doubao', 'bytedance'],
    ['doubao_anthropic', 'bytedance'],
    ['bailian', 'alibaba'],
    ['bailian_responses', 'alibaba'],
    ['bailian_anthropic', 'alibaba'],
    ['openai_responses', 'openai'],
    ['anthropic_gcp', 'anthropic'],
    ['deepseek_anthropic', 'deepseek'],
    ['minimax_anthropic', 'minimax'],
    ['longcat_anthropic', 'longcat'],
    ['xiaomi_anthropic', 'xiaomi'],
    ['moonshot_coding', 'moonshot'],
    ['xai_subscription', 'xai'],
    ['mistral_studio', 'mistral'],
    ['mistral_vibe', 'mistral'],
  ];

  for (const [channelType, expectedProviderId] of mappings) {
    assert.equal(normalizeProviderKeyFromChannelType(channelType), expectedProviderId, channelType);
  }
});

test('returns an empty provider for unknown and aggregator channels', () => {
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
  ]) {
    assert.equal(normalizeProviderKeyFromChannelType(channelType), '', String(channelType));
  }
});
