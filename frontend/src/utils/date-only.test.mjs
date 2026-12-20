import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import test from 'node:test';
import { parseCalendarDate } from './date-only.ts';

test('parses calendar dates at local midnight', () => {
  assert.deepEqual(parseCalendarDate('2026-03-01'), new Date(2026, 2, 1));
});

test('parses year-month values at the first local day', () => {
  assert.deepEqual(parseCalendarDate('2026-03'), new Date(2026, 2, 1));
});

test('preserves timestamp parsing', () => {
  const value = '2026-03-01T00:00:00.000Z';

  assert.equal(parseCalendarDate(value).toISOString(), value);
});

test('preserves years below 0100', () => {
  const date = parseCalendarDate('0099-12-31');
  const leapDay = parseCalendarDate('0000-02-29');

  assert.equal(date.getFullYear(), 99);
  assert.equal(date.getMonth(), 11);
  assert.equal(date.getDate(), 31);
  assert.equal(leapDay.getFullYear(), 0);
  assert.equal(leapDay.getMonth(), 1);
  assert.equal(leapDay.getDate(), 29);
});

test('keeps the selected day in non-UTC timezones', () => {
  const parserUrl = new URL('./date-only.ts', import.meta.url).href;

  for (const timezone of ['America/New_York', 'Asia/Shanghai']) {
    const result = spawnSync(
      process.execPath,
      [
        '--input-type=module',
        '--eval',
        `import assert from 'node:assert/strict'; import { parseCalendarDate } from ${JSON.stringify(parserUrl)}; assert.deepEqual(parseCalendarDate('2026-03-01'), new Date(2026, 2, 1));`,
      ],
      { env: { ...process.env, TZ: timezone }, encoding: 'utf8' }
    );

    assert.equal(result.status, 0, `${timezone}: ${result.stderr}`);
  }
});
