import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import ts from 'typescript';

const source = readFileSync(join(import.meta.dirname, 'default-exchange-rate.ts'), 'utf8');
const transpiled = ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2023 },
}).outputText;
const { resolveDefaultExchangeRate } = await import(`data:text/javascript;base64,${Buffer.from(transpiled).toString('base64')}`);

test('USD system currency does not convert model-library prices', () => {
  assert.equal(resolveDefaultExchangeRate(null, 'USD'), 1);
});

test('unknown or unloaded currency has no default rate', () => {
  assert.equal(resolveDefaultExchangeRate(null, undefined), null);
  assert.equal(resolveDefaultExchangeRate(null, ''), null);
  assert.equal(resolveDefaultExchangeRate(6.9, undefined), 6.9);
});

test('other known currencies do not convert prices', () => {
  assert.equal(resolveDefaultExchangeRate(null, 'EUR'), 1);
});

test('CNY system currency keeps the USD to CNY fallback', () => {
  assert.equal(resolveDefaultExchangeRate(null, 'CNY'), 7.14);
});

test('a valid saved default wins over the currency fallback', () => {
  assert.equal(resolveDefaultExchangeRate(6.9, 'USD'), 6.9);
});

test('invalid saved defaults fall back by currency', () => {
  for (const bad of [0, -1, Number.NaN, '7', undefined]) {
    assert.equal(resolveDefaultExchangeRate(bad, 'CNY'), 7.14);
    assert.equal(resolveDefaultExchangeRate(bad, 'USD'), 1);
  }
});
