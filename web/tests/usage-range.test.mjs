import test from 'node:test';
import assert from 'node:assert/strict';
import { isValidRange, readUsageRange, usageRangeParams } from '../src/feature/usage/usage.ts';

const now = new Date('2026-12-15T12:00:00Z');
const read = (query) => readUsageRange(new URLSearchParams(query), now);

test('a link without a known period shows this month', () => {
  const thisMonth = { period: 'this', from: '2026-12-01', to: '2026-12-15' };
  for (const query of ['', 'period=this', 'period=yearly', 'other=1']) assert.deepEqual(read(query), thisMonth, query);
  assert.deepEqual(usageRangeParams(thisMonth), {});
});

test('the previous month and a custom range survive a round trip through the link', () => {
  const previous = read('period=previous');
  assert.deepEqual(previous, { period: 'previous', from: '2026-11-01', to: '2026-11-30' });
  assert.deepEqual(read(usageRangeParams(previous)), previous);

  const custom = read('from=2026-11-01&to=2026-11-15');
  assert.deepEqual(custom, { period: 'custom', from: '2026-11-01', to: '2026-11-15' });
  assert.equal(isValidRange(custom), true);
  assert.deepEqual(read(usageRangeParams(custom)), custom);
});

test('a missing or unreal date is left empty and is not a valid range', () => {
  const cases = {
    'from=2026-11-01': ['2026-11-01', ''],
    'to=2026-11-15': ['', '2026-11-15'],
    'from=&to=': ['', ''],
    'from=2026-02-30&to=2026-03-05': ['', '2026-03-05'],
    'from=2026-11-01&to=2026-13-01': ['2026-11-01', ''],
    'from=yesterday&to=2026-11-15': ['', '2026-11-15'],
    'from=2026-11-1&to=2026-11-15': ['', '2026-11-15'],
  };
  for (const [query, [from, to]] of Object.entries(cases)) {
    const range = read(query);
    assert.deepEqual(range, { period: 'custom', from, to }, query);
    assert.equal(isValidRange(range), false, query);
  }
});

test('an end before the start and a range that is too long are not valid', () => {
  assert.equal(isValidRange(read('from=2026-11-15&to=2026-11-01')), false);
  assert.equal(isValidRange(read('from=2025-01-01&to=2026-01-02')), true);
  assert.equal(isValidRange(read('from=2025-01-01&to=2026-01-03')), false);
  assert.equal(isValidRange(read('from=2026-11-01&to=2026-11-01')), true);
});
