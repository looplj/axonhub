import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import ts from 'typescript';
import { filterChannelTypesByProvider, groupChannelTypesByProvider } from './channel-tabs.ts';

function readProviderMap() {
  const source = readFileSync(new URL('./config_channels.ts', import.meta.url), 'utf8');
  const ast = ts.createSourceFile('config_channels.ts', source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS);
  let providerMap;

  function visit(node) {
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.name.text === 'CHANNEL_TYPE_TO_PROVIDER' &&
      node.initializer &&
      ts.isObjectLiteralExpression(node.initializer)
    ) {
      providerMap = Object.fromEntries(
        node.initializer.properties.map((property) => {
          if (!ts.isPropertyAssignment(property) || !ts.isIdentifier(property.name) || !ts.isStringLiteral(property.initializer)) {
            throw new Error('Unexpected CHANNEL_TYPE_TO_PROVIDER entry');
          }
          return [property.name.text, property.initializer.text];
        })
      );
    }
    ts.forEachChild(node, visit);
  }

  visit(ast);
  assert.ok(providerMap, 'CHANNEL_TYPE_TO_PROVIDER must remain exported from config_channels.ts');
  return providerMap;
}

const providerMap = readProviderMap();
const resolveProvider = (type) => providerMap[type] ?? type;

const typeCounts = [
  { type: 'opencode', count: 2 },
  { type: 'opencode_responses', count: 1 },
  { type: 'opencode_anthropic', count: 1 },
  { type: 'opencode_go', count: 3 },
  { type: 'opencode_go_anthropic', count: 2 },
];

test('OpenCode Console and OpenCode Go stay in separate provider groups and filters', () => {
  assert.equal(resolveProvider('opencode'), 'opencode');
  assert.equal(resolveProvider('opencode_responses'), 'opencode');
  assert.equal(resolveProvider('opencode_anthropic'), 'opencode');
  assert.equal(resolveProvider('opencode_go'), 'opencode_go');
  assert.equal(resolveProvider('opencode_go_anthropic'), 'opencode_go');

  const groups = groupChannelTypesByProvider(typeCounts, resolveProvider);
  assert.deepEqual(
    groups.map(({ provider, types, totalCount }) => ({ provider, types: [...types].sort(), totalCount })),
    [
      { provider: 'opencode_go', types: ['opencode_go', 'opencode_go_anthropic'], totalCount: 5 },
      { provider: 'opencode', types: ['opencode', 'opencode_anthropic', 'opencode_responses'], totalCount: 4 },
    ]
  );

  const opencodeTypes = filterChannelTypesByProvider(typeCounts, 'opencode', resolveProvider).sort();
  assert.deepEqual(opencodeTypes, ['opencode', 'opencode_anthropic', 'opencode_responses']);
  assert.ok(!opencodeTypes.some((type) => type.startsWith('opencode_go')), 'OpenCode Console tab must not include OpenCode Go channels');

  assert.deepEqual(
    filterChannelTypesByProvider(typeCounts, 'opencode_go', resolveProvider).sort(),
    ['opencode_go', 'opencode_go_anthropic']
  );
  assert.deepEqual(filterChannelTypesByProvider(typeCounts, 'all', resolveProvider), []);
});

test('tabs and channel filtering use the provider identity mapping instead of string prefixes', () => {
  const tabs = readFileSync(new URL('../components/channels-type-tabs.tsx', import.meta.url), 'utf8');
  const index = readFileSync(new URL('../index.tsx', import.meta.url), 'utf8');

  assert.match(tabs, /groupChannelTypesByProvider\(typeCounts, \(type\) => getProvider\(type as ChannelType\)\)/);
  assert.doesNotMatch(tabs, /type\.split\('_'\)|startsWith\(/);
  assert.match(index, /filterChannelTypesByProvider\(channelTypeCounts, selectedTypeTab, \(type\) => getProvider\(type as ChannelType\)\)/);
  assert.doesNotMatch(index, /startsWith\(selectedTypeTab\)/);
});
