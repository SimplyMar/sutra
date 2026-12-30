import type { BadgeVariant } from "../../components/ui/badge";
import type { RunStatus, StepStatus } from "../../types/sutra.types";

export const STATUS_LABEL: Record<RunStatus, string> = {
  RUNNING: "Running",
  QUEUED: "Queued",
  COMPLETED: "Completed",
  FAILED: "Failed",
  CANCELED: "Canceled",
  TERMINATED: "Terminated",
  TIMED_OUT: "Timed out",
  CONTINUED_AS_NEW: "Continued as new",
};

/**
 * How often a list of runs refreshes: while the run on the page is open, new runs can appear in the list.
 * After that it goes on only for a run in the list that is still open, such as a child that outlives its parent.
 */
export function runListRefresh(live: boolean, runs: { status: RunStatus }[] | undefined, every: number): number | false {
  return live || runs?.some((r) => isOpen(r.status)) ? every : false;
}

/** The tabs that load one payload of the run, named like the API's `view` values. */
export const PAYLOAD_VIEWS = ["input", "result", "state"] as const;
export type PayloadView = (typeof PAYLOAD_VIEWS)[number];

export function isPayloadView(view: string): view is PayloadView {
  return (PAYLOAD_VIEWS as readonly string[]).includes(view);
}

/** How often a payload refreshes: the input never changes, the result and state can until the run closes. */
export function payloadRefresh(view: PayloadView, status: RunStatus | undefined, every: number): number | false {
  return view !== "input" && isOpen(status) ? every : false;
}

/**
 * The run to keep on the page while the same run loads under its own ID, for example after a tab adds
 * `run_id` to the address. Another run is never shown in its place.
 */
export function sameRun<T extends { run_id: string }>(previous: T | undefined, runId: string | undefined): T | undefined {
  return previous?.run_id === runId ? previous : undefined;
}

/**
 * RUNNING blue, QUEUED gray, COMPLETED green, FAILED red, CANCELED/TERMINATED amber,
 * TIMED_OUT red outline with a clock (failed-like, but told apart by shape and icon),
 * CONTINUED_AS_NEW purple.
 */
export const STATUS_VARIANT: Record<RunStatus, BadgeVariant> = {
  RUNNING: "info",
  QUEUED: "slate",
  COMPLETED: "success",
  FAILED: "destructive",
  CANCELED: "warning",
  TERMINATED: "warning",
  TIMED_OUT: "timedout",
  CONTINUED_AS_NEW: "violet",
};

/** The text colour class of each status, for dots, beads and bars. */
export const STATUS_TEXT: Record<RunStatus, string> = {
  RUNNING: "text-info",
  QUEUED: "text-slate",
  COMPLETED: "text-success",
  FAILED: "text-destructive",
  CANCELED: "text-warning",
  TERMINATED: "text-warning",
  TIMED_OUT: "text-destructive",
  CONTINUED_AS_NEW: "text-violet",
};

export function isOpen(status?: string): boolean {
  return status === "RUNNING" || status === "QUEUED";
}

export const STEP_VARIANT: Record<StepStatus, BadgeVariant> = {
  SCHEDULED: "slate",
  STARTED: "info",
  COMPLETED: "success",
  FAILED: "destructive",
  CANCELED: "warning",
};

export const STEP_LABEL: Record<StepStatus, string> = {
  SCHEDULED: "Scheduled",
  STARTED: "Started",
  COMPLETED: "Completed",
  FAILED: "Failed",
  CANCELED: "Canceled",
};

/** Links to a workflow detail page (optionally a specific run). */
export function workflowLink(workflowId: string, runId?: string): string {
  const base = `/console/workflows/${encodeURIComponent(workflowId)}`;
  return runId ? `${base}?run_id=${encodeURIComponent(runId)}` : base;
}
