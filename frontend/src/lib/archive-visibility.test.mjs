import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import ts from 'typescript';

const source = readFileSync(join(import.meta.dirname, 'archive-visibility.ts'), 'utf8');
const transpiled = ts.transpileModule(source, {
  compilerOptions: {
    module: ts.ModuleKind.ESNext,
    target: ts.ScriptTarget.ES2023,
  },
}).outputText;
const moduleUrl = `data:text/javascript;base64,${Buffer.from(transpiled).toString('base64')}`;
const { DEFAULT_STATUSES, ALL_STATUSES, toggleStatusSelection } = await import(moduleUrl);

test('exports default and all statuses in display order', () => {
  assert.deepEqual(DEFAULT_STATUSES, ['enabled', 'disabled']);
  assert.deepEqual(ALL_STATUSES, ['enabled', 'disabled', 'archived']);
});

test('returns the canonical empty selection for the default pair', () => {
  assert.deepEqual(toggleStatusSelection([], 'enabled'), ['disabled']);
  assert.deepEqual(toggleStatusSelection([], 'disabled'), ['enabled']);
  assert.deepEqual(toggleStatusSelection(['disabled', 'enabled'], 'enabled'), ['disabled']);
  assert.deepEqual(toggleStatusSelection(['enabled', 'disabled', 'archived'], 'archived'), []);
});

test('adds archived to the default pair from an empty selection', () => {
  assert.deepEqual(toggleStatusSelection([], 'archived'), ['enabled', 'disabled', 'archived']);
});

test('preserves archived-only selection when toggling other statuses', () => {
  assert.deepEqual(toggleStatusSelection(['archived'], 'enabled'), ['enabled', 'archived']);
  assert.deepEqual(toggleStatusSelection(['archived'], 'disabled'), ['disabled', 'archived']);
  assert.deepEqual(toggleStatusSelection(['archived'], 'archived'), []);
});

test('preserves mixed enabled and archived selection', () => {
  assert.deepEqual(toggleStatusSelection(['enabled', 'archived'], 'disabled'), ['enabled', 'disabled', 'archived']);
  assert.deepEqual(toggleStatusSelection(['enabled', 'archived'], 'archived'), ['enabled']);
  assert.deepEqual(toggleStatusSelection(['disabled', 'archived'], 'archived'), ['disabled']);
});

test('toggles a single enabled status off and on', () => {
  assert.deepEqual(toggleStatusSelection(['enabled'], 'enabled'), []);
  assert.deepEqual(toggleStatusSelection([], 'enabled'), ['disabled']);
});

test('deduplicates valid statuses and ignores invalid statuses', () => {
  assert.deepEqual(toggleStatusSelection(['archived', 'enabled', 'archived', 'invalid', 'enabled'], 'disabled'), ['enabled', 'disabled', 'archived']);
  assert.deepEqual(toggleStatusSelection(['disabled', 'enabled', 'disabled'], 'archived'), ['enabled', 'disabled', 'archived']);
});
