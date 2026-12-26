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
const { DEFAULT_STATUSES, ALL_STATUSES, hasArchivedStatus, withArchivedStatus } = await import(moduleUrl);

test('exports default and all statuses in display order', () => {
  assert.deepEqual(DEFAULT_STATUSES, ['enabled', 'disabled']);
  assert.deepEqual(ALL_STATUSES, ['enabled', 'disabled', 'archived']);
});

test('returns the canonical empty selection for the default pair', () => {
  assert.deepEqual(withArchivedStatus([], false), []);
  assert.deepEqual(withArchivedStatus(['disabled', 'enabled'], false), []);
});

test('includes all statuses when archived is requested', () => {
  assert.deepEqual(withArchivedStatus([], true), ['enabled', 'disabled', 'archived']);
  assert.deepEqual(withArchivedStatus(['enabled', 'disabled'], true), ['enabled', 'disabled', 'archived']);
});

test('preserves archived-only selection', () => {
  assert.deepEqual(withArchivedStatus(['archived'], true), ['archived']);
  assert.deepEqual(hasArchivedStatus(['archived']), true);
});

test('preserves mixed enabled and archived selection', () => {
  assert.deepEqual(withArchivedStatus(['enabled', 'archived'], true), ['enabled', 'archived']);
  assert.deepEqual(withArchivedStatus(['disabled', 'archived'], true), ['disabled', 'archived']);
});

test('deduplicates valid statuses and ignores invalid statuses', () => {
  assert.deepEqual(withArchivedStatus(['archived', 'enabled', 'archived', 'invalid', 'enabled'], true), ['enabled', 'archived']);
  assert.deepEqual(withArchivedStatus(['disabled', 'enabled', 'disabled'], true), ['enabled', 'disabled', 'archived']);
});

test('checkbox adds archived to an empty default selection', () => {
  assert.deepEqual(withArchivedStatus([], true), ['enabled', 'disabled', 'archived']);
});

test('checkbox preserves an archived-only selection', () => {
  assert.deepEqual(withArchivedStatus(['archived'], true), ['archived']);
});

test('checkbox removes archived from an archived-only selection', () => {
  assert.deepEqual(withArchivedStatus(['archived'], false), []);
});

test('checkbox removes archived from a mixed selection', () => {
  assert.deepEqual(withArchivedStatus(['enabled', 'archived'], false), ['enabled']);
});

test('checkbox removes archived from all statuses and restores the default', () => {
  assert.deepEqual(withArchivedStatus(['enabled', 'disabled', 'archived'], false), []);
});

test('detects archived only when that status is selected', () => {
  assert.equal(hasArchivedStatus(['enabled', 'disabled']), false);
  assert.equal(hasArchivedStatus(['enabled', 'archived']), true);
});
