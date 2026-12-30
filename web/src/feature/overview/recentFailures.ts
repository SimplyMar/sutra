/** The Overview card and its full search cover the same outcomes, newest close first. */
export const RECENT_FAILURES = { status: "FAILED,TIMED_OUT", order: "closed_desc", limit: 5 } as const;

export const RECENT_FAILURES_LINK = `/console/workflows?${new URLSearchParams({
  status: RECENT_FAILURES.status,
  order: RECENT_FAILURES.order,
})}`;
