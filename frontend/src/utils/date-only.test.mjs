import assert from 'node:assert/strict';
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
