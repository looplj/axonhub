import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { formatRequestBodySize } from './format-request-body-size.ts';

test('formats request body sizes with B, KB, and MB boundaries', () => {
  assert.equal(formatRequestBodySize(1), '1 B');
  assert.equal(formatRequestBodySize(1023), '1023 B');
  assert.equal(formatRequestBodySize(1024), '1.0 KB');
  assert.equal(formatRequestBodySize(12595), '12.3 KB');
  assert.equal(formatRequestBodySize(1024 * 1024), '1.00 MB');
  assert.equal(formatRequestBodySize(2569011), '2.45 MB');
});

test('renders missing or empty body sizes as a dash', () => {
  assert.equal(formatRequestBodySize(null), '-');
  assert.equal(formatRequestBodySize(undefined), '-');
  assert.equal(formatRequestBodySize(0), '-');
  assert.equal(formatRequestBodySize(Number.NaN), '-');
});

test('request body size column is hidden by default and only queried when enabled', () => {
  const columnsSource = readFileSync(new URL('../components/requests-columns.tsx', import.meta.url), 'utf8');
  const tableSource = readFileSync(new URL('../components/requests-table.tsx', import.meta.url), 'utf8');
  const requestsSource = readFileSync(new URL('../data/requests.ts', import.meta.url), 'utf8');

  assert.match(columnsSource, /DEFAULT_HIDDEN_COLUMN_IDS\s*=\s*\[[^\]]*'requestBodySize'/);
  assert.match(columnsSource, /id:\s*'requestBodySize'/);
  assert.match(tableSource, /DEFAULT_HIDDEN_COLUMN_IDS\.map\(\(id\) => \[id, false\]\)/);
  assert.match(
    requestsSource,
    /includeRequestBodySize\s*\?\s*`[\s\S]*requestBodySizes[\s\S]*requestBodySize[\s\S]*`\s*:\s*''/
  );
});
