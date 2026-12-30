/**
 * Pure helpers for the Usage page: action groups, date ranges and axis maths.
 * No React and no path aliases, so the node tests can import this file.
 */
import type { UsageDay, UsageMetric } from "../../types/sutra.types";

export interface ActionGroup {
  key: string;
  label: string;
  metrics: UsageMetric[];
  /** CSS colour of the series (a --chart-N slot, in fixed order). */
  color: string;
}

/** The stacked series of the daily actions chart, in slot order. */
export const ACTION_GROUPS: ActionGroup[] = [
  { key: "workflows", label: "Workflows", metrics: ["workflows_started", "child_workflows_started", "continue_as_new"], color: "var(--chart-1)" },
  { key: "activity_attempts", label: "Activity attempts", metrics: ["activity_attempts"], color: "var(--chart-2)" },
  { key: "heartbeats", label: "Heartbeats", metrics: ["activity_heartbeats"], color: "var(--chart-3)" },
  { key: "signals", label: "Signals", metrics: ["signals"], color: "var(--chart-4)" },
  { key: "timers", label: "Timers", metrics: ["timers"], color: "var(--chart-5)" },
  { key: "local_steps", label: "Local steps", metrics: ["local_steps"], color: "var(--chart-6)" },
];

/** One value per ACTION_GROUPS entry for a day's metrics. */
export function groupValues(metrics: Partial<Record<string, number>>): number[] {
  // Like the server (api.ActionWeight) and Temporal Cloud: a child workflow start is 2 actions.
  return ACTION_GROUPS.map((g) => g.metrics.reduce((sum, m) => sum + (metrics[m] ?? 0) * (m === "child_workflows_started" ? 2 : 1), 0));
}

export const METRIC_INFO: Record<UsageMetric, { label: string; description: string; bytes?: boolean; mbHours?: boolean }> = {
  workflows_started: { label: "Workflows started", description: "Started by a client or a schedule." },
  child_workflows_started: { label: "Child workflows started", description: "Started by a parent workflow." },
  continue_as_new: { label: "Continue-as-new", description: "Runs that continued as a fresh run." },
  activity_attempts: { label: "Activity attempts", description: "Every attempt handed to a worker, retries included." },
  activity_heartbeats: { label: "Activity heartbeats", description: "Heartbeats sent by running activities." },
  signals: { label: "Signals", description: "Signals sent to workflows." },
  timers: { label: "Timers", description: "Timers started by workflow code." },
  local_steps: { label: "Local steps", description: "Local steps recorded in the history." },
  workflow_tasks: { label: "Workflow tasks", description: "Times workflow code ran. Engine work, not an action." },
  events: { label: "History events", description: "Events written to run histories." },
  payload_bytes_offloaded: { label: "Payload bytes offloaded", description: "Large payloads moved to object storage.", bytes: true },
  storage_active_byte_hours: { label: "Active storage", description: "Storage of open runs over time, in MB-hours.", mbHours: true },
  storage_retained_byte_hours: { label: "Retained storage", description: "Storage of closed runs kept for retention, over time, in MB-hours.", mbHours: true },
};

/** Byte-hours as MB-hours, e.g. "19.21 MB-h". */
export function formatMBHours(byteHours: number): string {
  const mb = byteHours / 1048576;
  return `${mb.toLocaleString(undefined, { maximumFractionDigits: mb < 10 ? 2 : 1 })} MB-h`;
}

const pad = (n: number) => String(n).padStart(2, "0");
/** YYYY-MM-DD in UTC. */
export function isoDay(d: Date): string {
  return `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}`;
}

/** This month so far (UTC): the 1st up to today. */
export function thisMonth(now = new Date()): { from: string; to: string } {
  return { from: isoDay(new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), 1))), to: isoDay(now) };
}

/** The whole previous calendar month (UTC). */
export function previousMonth(now = new Date()): { from: string; to: string } {
  const first = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth() - 1, 1));
  const last = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), 0));
  return { from: isoDay(first), to: isoDay(last) };
}

/** Days between two YYYY-MM-DD dates, inclusive. */
export function daySpan(from: string, to: string): number {
  return Math.round((Date.parse(`${to}T00:00:00Z`) - Date.parse(`${from}T00:00:00Z`)) / 86_400_000) + 1;
}

export type UsagePeriod = "this" | "previous" | "custom";

export interface UsageRange {
  period: UsagePeriod;
  /** YYYY-MM-DD in UTC, or "" when a custom link has no usable date there. */
  from: string;
  to: string;
}

/** Whether a string is a real calendar date written as YYYY-MM-DD. */
function isDay(value: string): boolean {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value)) return false;
  const time = Date.parse(`${value}T00:00:00Z`);
  // Some engines roll 2026-02-30 over to March instead of rejecting it.
  return !Number.isNaN(time) && new Date(time).toISOString().startsWith(value);
}

/**
 * The period in a Usage page link: `?period=previous`, or `?from=...&to=...` for a custom range.
 * Anything else is this month. A missing or unreal date becomes "", so the page can ask for it.
 */
export function readUsageRange(params: URLSearchParams, now = new Date()): UsageRange {
  if (params.has("from") || params.has("to")) {
    const day = (key: string) => {
      const value = params.get(key) ?? "";
      return isDay(value) ? value : "";
    };
    return { period: "custom", from: day("from"), to: day("to") };
  }
  if (params.get("period") === "previous") return { period: "previous", ...previousMonth(now) };
  return { period: "this", ...thisMonth(now) };
}

/** The link parameters for a period; none for this month, the default. */
export function usageRangeParams({ period, from, to }: UsageRange): Record<string, string> {
  if (period === "custom") return { from, to };
  return period === "previous" ? { period } : {};
}

/** Whether both dates are set, in order and at most 366 days apart. */
export function isValidRange({ from, to }: { from: string; to: string }): boolean {
  return !!from && !!to && to >= from && daySpan(from, to) <= 367;
}

/** Change in percent, or null when the previous value is 0. */
export function percentChange(current: number, previous: number): number | null {
  if (!previous) return null;
  return ((current - previous) / previous) * 100;
}

/** A round axis maximum and step for values up to `max`, about `count` gridlines. */
export function niceScale(max: number, count = 4): { max: number; step: number } {
  if (max <= 0) return { max: count, step: 1 };
  const raw = max / count;
  const mag = 10 ** Math.floor(Math.log10(raw));
  const norm = raw / mag;
  const step = (norm <= 1 ? 1 : norm <= 2 ? 2 : norm <= 2.5 ? 2.5 : norm <= 5 ? 5 : 10) * mag;
  const niceStep = Math.max(1, Math.ceil(step));
  return { max: Math.ceil(max / niceStep) * niceStep, step: niceStep };
}

/** Compact counts for axis labels: 950, 1.2k, 3.4M. */
export function compactNumber(n: number): string {
  if (n < 1000) return String(Math.round(n));
  if (n < 1_000_000) {
    const thousands = +(n / 1000).toFixed(n < 10_000 ? 1 : 0);
    return thousands >= 1000 ? "1M" : `${thousands}k`;
  }
  return `${+(n / 1_000_000).toFixed(n < 10_000_000 ? 1 : 0)}M`;
}

/** Fills missing days with zeros so the chart has one bar per day. */
export function fillDays(days: UsageDay[], from: string, to: string): UsageDay[] {
  const byDay = new Map(days.map((d) => [d.day, d]));
  const out: UsageDay[] = [];
  const n = daySpan(from, to);
  for (let i = 0; i < n && i < 400; i++) {
    const day = isoDay(new Date(Date.parse(`${from}T00:00:00Z`) + i * 86_400_000));
    out.push(byDay.get(day) ?? { day, metrics: {}, actions: 0 });
  }
  return out;
}
