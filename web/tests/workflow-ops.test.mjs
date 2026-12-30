import test from 'node:test';
import assert from 'node:assert/strict';
import { backfillProgress, defaultBackfillRange, offsetLabel, tzOffsetMs, utcToZonedInput, zonedToUtc } from '../src/feature/schedules/backfill.ts';
import { deadlineKind, deadlineNear, eventChips } from '../src/feature/workflows/diagnostics.ts';
import { isPayloadView, payloadRefresh, runListRefresh, sameRun } from '../src/feature/workflows/status.ts';

test('a list of runs refreshes while the page\'s run or a listed run is open', () => {
  assert.equal(runListRefresh(true, undefined, 5000), 5000);
  assert.equal(runListRefresh(true, [], 5000), 5000);
  assert.equal(runListRefresh(true, [{ status: 'COMPLETED' }], 5000), 5000);
  assert.equal(runListRefresh(false, [{ status: 'COMPLETED' }, { status: 'RUNNING' }], 5000), 5000);
  assert.equal(runListRefresh(false, [{ status: 'QUEUED' }], 5000), 5000);
  assert.equal(runListRefresh(false, [{ status: 'COMPLETED' }, { status: 'CONTINUED_AS_NEW' }], 5000), false);
  assert.equal(runListRefresh(false, [], 5000), false);
  assert.equal(runListRefresh(false, undefined, 5000), false);
});

test('only the payload tabs load a payload, and an input never refreshes', () => {
  assert.deepEqual(['timeline', 'input', 'result', 'state', 'signals', 'summary'].filter(isPayloadView), ['input', 'result', 'state']);
  assert.equal(payloadRefresh('input', 'RUNNING', 5000), false);
  assert.equal(payloadRefresh('result', 'RUNNING', 5000), 5000);
  assert.equal(payloadRefresh('state', 'QUEUED', 5000), 5000);
  assert.equal(payloadRefresh('state', 'COMPLETED', 5000), false);
  assert.equal(payloadRefresh('result', undefined, 5000), false);
});

test('a loaded run stays on the page only for its own run ID', () => {
  const run = { run_id: 'a' };
  assert.equal(sameRun(run, 'a'), run);
  assert.equal(sameRun(run, 'b'), undefined);
  assert.equal(sameRun(run, undefined), undefined);
  assert.equal(sameRun(undefined, undefined), undefined);
});

test('wall-clock times convert to and from UTC in the schedule timezone', () => {
  assert.equal(tzOffsetMs('Asia/Kolkata', Date.UTC(2026, 10, 26)), 5.5 * 3600_000);
  assert.equal(zonedToUtc('2026-11-26T09:00', 'Asia/Kolkata'), Date.UTC(2026, 10, 26, 3, 30));
  assert.equal(zonedToUtc('2026-11-26T09:00', 'UTC'), Date.UTC(2026, 10, 26, 9, 0));
  // New York in summer (EDT, -4) and winter (EST, -5).
  assert.equal(zonedToUtc('2026-07-01T12:00', 'America/New_York'), Date.UTC(2026, 6, 1, 16, 0));
  assert.equal(zonedToUtc('2026-12-01T12:00', 'America/New_York'), Date.UTC(2026, 11, 1, 17, 0));
  assert.equal(utcToZonedInput(Date.UTC(2026, 10, 26, 3, 30), 'Asia/Kolkata'), '2026-11-26T09:00');
  assert.equal(zonedToUtc('not a date', 'UTC'), null);
  assert.equal(offsetLabel('Asia/Kolkata', Date.UTC(2026, 10, 26)), 'UTC+05:30');
  assert.equal(offsetLabel('America/New_York', Date.UTC(2026, 11, 1)), 'UTC-05:00');
});

test('backfill times around daylight saving changes', () => {
  // Skipped times land just after the gap, on both sides of UTC.
  assert.equal(zonedToUtc('2026-03-08T02:30', 'America/New_York'), Date.UTC(2026, 2, 8, 7, 30));
  assert.equal(zonedToUtc('2026-03-29T02:30', 'Europe/Berlin'), Date.UTC(2026, 2, 29, 1, 30));
  // The minutes next to each gap.
  assert.equal(zonedToUtc('2026-03-08T01:59', 'America/New_York'), Date.UTC(2026, 2, 8, 6, 59));
  assert.equal(zonedToUtc('2026-03-08T03:00', 'America/New_York'), Date.UTC(2026, 2, 8, 7, 0));
  assert.equal(zonedToUtc('2026-03-29T01:59', 'Europe/Berlin'), Date.UTC(2026, 2, 29, 0, 59));
  assert.equal(zonedToUtc('2026-03-29T03:00', 'Europe/Berlin'), Date.UTC(2026, 2, 29, 1, 0));
  // Repeated autumn hours: the first one in New York, the second in Berlin.
  assert.equal(zonedToUtc('2026-11-01T01:30', 'America/New_York'), Date.UTC(2026, 10, 1, 5, 30));
  assert.equal(zonedToUtc('2026-10-25T02:30', 'Europe/Berlin'), Date.UTC(2026, 9, 25, 1, 30));
});

test('default backfill range is the last 30 whole minutes', () => {
  const r = defaultBackfillRange(Date.UTC(2026, 10, 26, 10, 45, 37), 'UTC');
  assert.deepEqual(r, { start: '2026-11-26T10:15', end: '2026-11-26T10:45' });
  assert.equal(backfillProgress({ total: 30, started: 12, skipped: 3 }), 0.5);
  assert.equal(backfillProgress({ total: 0, started: 0, skipped: 0 }), 1);
});

test('deadlines say which timeout applies and when they are close', () => {
  const created = '2026-11-26T10:00:00Z';
  assert.equal(deadlineKind({}), null);
  assert.equal(deadlineKind({ deadline: '2026-11-26T11:00:00Z' }), 'run');
  assert.equal(deadlineKind({ deadline: '2026-11-26T11:00:00Z', execution_deadline: '2026-11-26T11:00:00Z' }), 'execution');
  assert.equal(deadlineKind({ deadline: '2026-11-26T11:00:00Z', execution_deadline: '2026-11-26T15:00:00Z' }), 'run');
  const now = Date.parse('2026-11-26T10:30:00Z');
  assert.equal(deadlineNear({ created_at: created, deadline: '2026-11-26T12:00:00Z' }, now), false);
  assert.equal(deadlineNear({ created_at: created, deadline: '2026-11-26T10:40:00Z' }, now), true);
  assert.equal(deadlineNear({ created_at: created, deadline: '2026-11-26T10:20:00Z' }, now), true);
  const chips = eventChips({ id: 1, number: 9, at: '2026-11-26T11:00:01Z', type: 'WorkflowTimedOut', details: { deadline: '2026-11-26T11:00:00Z', late_ms: 1200 } });
  assert.equal(chips.find((c) => c.label === 'closed after').value, '1s');
});
