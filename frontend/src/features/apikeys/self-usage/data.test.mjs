import { z } from 'zod';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import ts from 'typescript';

const srcRoot = join(import.meta.dirname, '..', '..', '..');
globalThis.__apiKeyUsageZod = z;
const source = readFileSync(join(srcRoot, 'features/apikeys/self-usage/data.ts'), 'utf8')
  .replace("import { z } from 'zod';", 'const z = globalThis.__apiKeyUsageZod;')
  .replace("import { appPath } from '@/lib/app-path';", "const appPath = (path) => '/base' + path;");
const transpiled = ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2023 },
}).outputText;
const moduleUrl = `data:text/javascript;base64,${Buffer.from(transpiled).toString('base64')}`;
const { APIKeyUsageRequestError, fetchAPIKeyUsage, fromDateTimeLocalValue, toDateTimeLocalValue, usageRangeForPreset } = await import(
  moduleUrl
);

const now = new Date('2026-12-13T18:42:54.123Z');

test('24-hour preset returns 24 UTC hour buckets', () => {
  const range = usageRangeForPreset('24h', now);
  assert.equal(range.startTime, '2026-12-12T19:00:00.000Z');
  assert.equal(range.endTime, now.toISOString());
  assert.equal(range.bucket, 'hour');
});

test('7- and 30-day presets include the current UTC day', () => {
  assert.deepEqual(usageRangeForPreset('7d', now), {
    startTime: '2026-12-07T00:00:00.000Z',
    endTime: now.toISOString(),
    bucket: 'day',
  });
  assert.equal(usageRangeForPreset('30d', now).startTime, '2026-11-14T00:00:00.000Z');
});

test('custom local date controls round-trip at minute precision', () => {
  const timestamp = '2026-12-13T18:42:54.123Z';
  const localValue = toDateTimeLocalValue(timestamp);
  assert.equal(localValue.length, 16);
  assert.equal(fromDateTimeLocalValue(localValue), '2026-12-13T18:42:00.000Z');
  assert.throws(() => fromDateTimeLocalValue(''), /Invalid date/);
  assert.throws(() => fromDateTimeLocalValue('not-a-date'), /Invalid date/);
});

test('usage fetch sends only the Bearer credential and chart parameters', async () => {
  const calls = [];
  const responseBody = {
    request_count: 2,
    total_tokens: 300,
    total_cost: 1.25,
    bucket: 'hour',
    buckets: [
      { start_time: '2026-12-13T18:00:00Z', end_time: '2026-12-13T18:42:54.123Z', request_count: 2, total_tokens: 300, total_cost: 1.25 },
    ],
  };
  const fetcher = async (url, options) => {
    calls.push({ url, options });
    return new Response(JSON.stringify(responseBody), { status: 200, headers: { 'Content-Type': 'application/json' } });
  };
  const range = usageRangeForPreset('24h', now);
  const controller = new AbortController();

  const result = await fetchAPIKeyUsage('ah-secret-value', range, controller.signal, fetcher);

  assert.deepEqual(result, responseBody);
  assert.equal(calls.length, 1);
  const { url, options } = calls[0];
  const parsed = new URL(url, 'https://example.test');
  assert.equal(parsed.pathname, '/base/v1/usage');
  assert.equal(parsed.searchParams.get('start_time'), range.startTime);
  assert.equal(parsed.searchParams.get('end_time'), range.endTime);
  assert.equal(parsed.searchParams.get('bucket'), 'hour');
  assert.equal(url.includes('ah-secret-value'), false);
  assert.equal(options.headers.Authorization, 'Bearer ah-secret-value');
  assert.equal(options.headers['X-Project-ID'], undefined);
  assert.equal(options.credentials, 'omit');
  assert.equal(options.cache, 'no-store');
  assert.equal(options.signal, controller.signal);
  assert.equal(options.body, undefined);
});

test('a 401 remains a local request error with HTTP status', async () => {
  const fetcher = async () =>
    new Response(JSON.stringify({ error: { message: 'Invalid API key' } }), {
      status: 401,
      headers: { 'Content-Type': 'application/json' },
    });

  await assert.rejects(
    fetchAPIKeyUsage('bad-key', usageRangeForPreset('24h', now), undefined, fetcher),
    (error) => error instanceof APIKeyUsageRequestError && error.status === 401 && error.message === 'Invalid API key'
  );
});

test('numeric response fields are required', async () => {
  const fetcher = async () =>
    new Response(JSON.stringify({ request_count: 1, total_tokens: 10, total_cost: '0.25' }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    });

  await assert.rejects(fetchAPIKeyUsage('key', usageRangeForPreset('24h', now), undefined, fetcher), /invalid_type|expected|number/i);
});
