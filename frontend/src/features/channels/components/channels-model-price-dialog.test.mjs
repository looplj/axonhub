import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

// The dialog has no React component-test harness in this repo, so the handlers
// and JSX wiring are pinned against the real source while the decision helpers
// live in provider-model.ts and are covered by provider-model.test.mjs.
const source = readFileSync(new URL('./channels-model-price-dialog.tsx', import.meta.url), 'utf8');

function between(startMarker, endMarker) {
  const start = source.indexOf(startMarker);
  assert.notEqual(start, -1, `missing ${startMarker}`);
  const end = source.indexOf(endMarker, start + startMarker.length);
  assert.notEqual(end, -1, `missing ${endMarker}`);
  return source.slice(start, end);
}

test('default provider uses the catalog-aware resolver and ignores unmatched channel ids', () => {
  assert.match(source, /resolveDefaultProviderIdFromChannelType\(currentRow\?\.type, providersData\)/);
  assert.doesNotMatch(source, /normalizeProviderKeyFromChannelType/);
});

test('switching an existing model to one absent from the selected provider is blocked with a toast', () => {
  const handler = between('const onModelSelected = useCallback(', 'const addItem = useCallback(');

  assert.match(handler, /const currentModelId = getValues\(`prices\.\$\{priceIndex\}\.modelId`\);/);
  assert.match(handler, /const found = findProviderModelById\(providersData, modelId, selectedProviderId\);/);
  assert.match(handler, /if \(!found\) \{/);
  assert.match(handler, /if \(!shouldBlockUnmatchedInlineModelSwitch\(currentModelId\)\) return true;/);
  assert.match(handler, /toast\.error\(t\('price\.apply\.modelNotInProvider', \{ modelId \}\)\);/);
  assert.match(handler, /return false;/);
  assert.doesNotMatch(handler, /if \(!found\) return true;/, 'a catalog miss must not commit the new model silently');
});

test('the model select only commits when onModelSelected allows it', () => {
  assert.match(source, /if \(onModelSelected\(priceIndex, value\)\) field\.onChange\(value\);/);
});

test('new and duplicated cards can keep manually entered or copied prices', () => {
  const addPrice = between('const addPrice = useCallback(', 'const removePrice = useCallback(');
  assert.match(addPrice, /append\(\{\s*modelId: '',/);

  const duplicatePrice = between('const duplicatePrice = useCallback(', 'return (');
  assert.match(duplicatePrice, /append\(\{\s*modelId: '',\s*price: structuredClone\(priceData\),/);
});

test('bulk fill requires a manually selected provider before checking the exchange rate', () => {
  const bulk = between("if (!providersData) return;\n                        if (!selectedProviderId)", 'if (applied || added)');

  assert.match(
    bulk,
    /if \(!selectedProviderId\) \{\s*toast\.error\(t\('price\.apply\.providerRequired'\)\);\s*return;\s*\}\s*const rate = requireExchangeRate\(\);/s
  );
  assert.match(bulk, /findProviderModelById\(providersData, modelId, selectedProviderId\)/);
  assert.doesNotMatch(bulk, /findProviderModelById\(providersData, modelId, providersData\)/);
});

test('the unused ProvidersData import stays removed', () => {
  assert.doesNotMatch(source, /type ProvidersData/);
  assert.doesNotMatch(source, /\bProvidersData\b/);
});

test('the inline-switch warning is translated in both locales', () => {
  for (const locale of ['en', 'zh-CN']) {
    const messages = JSON.parse(readFileSync(new URL(`../../../locales/${locale}/base.json`, import.meta.url), 'utf8'));
    assert.match(messages['price.apply.modelNotInProvider'] ?? '', /\{\{modelId\}\}/, `${locale} modelNotInProvider missing`);
  }
});

test('items, cache-write variants and schedule overrides load and save the tier basis', () => {
  const load = between('function mapPriceToForm(', 'function mapServerPricesToFormData(');
  assert.equal(load.match(/tierBasis: (item|v)\.pricing\.tierBasis,/g)?.length, 3);

  const save = between('const onSubmit = useCallback(', 'const addPrice = useCallback(');
  assert.equal(save.match(/tierBasis: toTierBasisInput\((item|v)\.pricing\),/g)?.length, 3);

  const form = between('const createPriceFormSchema =', '.superRefine(');
  assert.equal(form.match(/tierBasis: tierBasisSchema/g)?.length, 3);
});
