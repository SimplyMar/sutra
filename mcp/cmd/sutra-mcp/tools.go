package main

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// Only these fields cross the MCP boundary. In particular, never proxy Sutra
// JSON, failure messages, heartbeat details or arbitrary application data.
type run struct {
	WorkflowID string `json:"workflow_id"`
	RunID      string `json:"run_id"`
	Type       string `json:"workflow_type"`
	Queue      string `json:"queue"`
	Status     string `json:"status"`
	Blocked    bool   `json:"blocked"`
	Created    string `json:"created_at"`
}
type activity struct {
	WorkflowID string `json:"workflow_id,omitempty"`
	RunID      string `json:"run_id,omitempty"`
	Seq        int    `json:"seq"`
	Name       string `json:"name"`
	Queue      string `json:"queue"`
	State      string `json:"state"`
	Attempt    int    `json:"attempt"`
	Max        int    `json:"max_attempts"`
	Paused     bool   `json:"queue_paused"`
	Next       string `json:"next_attempt_at,omitempty"`
}
type summary struct {
	Run      run `json:"run"`
	Events   int `json:"event_count"`
	Children int `json:"open_children"`
	Blockers []struct {
		Kind  string `json:"kind"`
		State string `json:"state,omitempty"`
		Seq   int    `json:"seq,omitempty"`
		Until string `json:"until,omitempty"`
	} `json:"blockers"`
	Pending   []activity `json:"pending_activities"`
	Truncated bool       `json:"truncated"`
	Guidance  string     `json:"guidance"`
}
type workflowQuery struct {
	WorkflowID string `json:"workflow_id" jsonschema:"Workflow ID without path separators"`
	RunID      string `json:"run_id,omitempty" jsonschema:"Specific execution ID. Defaults to the latest run."`
}

func (c *client) inspect(ctx context.Context, in workflowQuery) (summary, error) {
	var out summary
	if !segment(in.WorkflowID) || len(in.RunID) > 128 {
		return out, errors.New("provide a workflow ID without path separators and an optional run ID")
	}
	q := url.Values{}
	if in.RunID != "" {
		q.Set("run_id", in.RunID)
	}
	if err := c.read(ctx, "/workflows/"+url.PathEscape(in.WorkflowID)+"/summary", q, &out); err != nil {
		return summary{}, err
	}
	if out.Run.WorkflowID != in.WorkflowID || in.RunID != "" && out.Run.RunID != in.RunID {
		return summary{}, errors.New("unexpected workflow identity")
	}
	out.Truncated = len(out.Pending) > 50 || len(out.Blockers) > 50
	out.Pending = out.Pending[:min(50, len(out.Pending))]
	out.Blockers = out.Blockers[:min(50, len(out.Blockers))]
	switch {
	case out.Run.Blocked:
		out.Guidance = "Replay diverged. Compare the deployed workflow code with this run's history before retrying."
	case out.Run.Status == "FAILED":
		out.Guidance = "Inspect the failure privately in the Sutra console. Error messages are withheld."
	case out.Run.Status == "TIMED_OUT":
		out.Guidance = "Compare workflow and execution timeouts with queue wait and activity retry delays."
	case len(out.Pending) > 0:
		out.Guidance = "Check queue_paused, state and next_attempt_at before assuming a worker is down."
	default:
		out.Guidance = "Use the status and blockers to distinguish waiting from completion."
	}
	return out, nil
}

type listQuery struct {
	Queue        string `json:"queue,omitempty"`
	Status       string `json:"status,omitempty" jsonschema:"A run status such as FAILED or RUNNING"`
	WorkflowType string `json:"workflow_type,omitempty" jsonschema:"Single workflow type name (commas are rejected because the API treats them as separators)"`
	IDPrefix     string `json:"id_prefix,omitempty" jsonschema:"Workflow ID prefix to match (at most 256 bytes)"`
	Cursor       string `json:"cursor,omitempty" jsonschema:"Previous next value with identical filters"`
	Limit        int    `json:"limit,omitempty" jsonschema:"1 to 50. Defaults to 20."`
}
type runs struct {
	Runs []run  `json:"runs"`
	Next string `json:"next,omitempty"`
}

func filters(queue string, n int) (url.Values, error) {
	if n == 0 {
		n = 20
	}
	if n < 1 || n > 50 || len(queue) > 256 {
		return nil, errors.New("use a limit of 1 to 50 and a queue of at most 256 bytes")
	}
	q := url.Values{"limit": {strconv.Itoa(n)}}
	if queue != "" {
		q.Set("queue", queue)
	}
	return q, nil
}
func (c *client) list(ctx context.Context, in listQuery) (runs, error) {
	var out runs
	q, err := filters(in.Queue, in.Limit)
	if err != nil {
		return out, err
	}
	if len(in.Cursor) > 1024 || len(in.Status) > 32 {
		return out, errors.New("invalid cursor or status")
	}
	if len(in.WorkflowType) > 256 || strings.Contains(in.WorkflowType, ",") {
		return out, errors.New("workflow_type must be a single type name of at most 256 bytes without commas")
	}
	if len(in.IDPrefix) > 256 {
		return out, errors.New("id_prefix must be at most 256 bytes")
	}
	if in.Cursor != "" {
		q.Set("cursor", in.Cursor)
	}
	if in.Status != "" {
		q.Set("status", in.Status)
	}
	if in.WorkflowType != "" {
		q.Set("type", in.WorkflowType)
	}
	if in.IDPrefix != "" {
		q.Set("id_prefix", in.IDPrefix)
	}
	err = c.read(ctx, "/workflows", q, &out)
	return out, err
}

type pendingQuery struct {
	Queue string `json:"queue,omitempty"`
	State string `json:"state,omitempty" jsonschema:"SCHEDULED, STARTED, RETRY_WAIT or CANCEL_REQUESTED"`
	Limit int    `json:"limit,omitempty" jsonschema:"1 to 50. Defaults to 20."`
}
type pending struct {
	Activities []activity `json:"pending_activities"`
}

func (c *client) pending(ctx context.Context, in pendingQuery) (pending, error) {
	var out pending
	q, err := filters(in.Queue, in.Limit)
	if err != nil {
		return out, err
	}
	switch in.State {
	case "":
	case "SCHEDULED", "STARTED", "RETRY_WAIT", "CANCEL_REQUESTED":
		q.Set("state", in.State)
	default:
		return out, errors.New("invalid pending activity state")
	}
	err = c.read(ctx, "/pending-activities", q, &out)
	return out, err
}

type page struct {
	Offset int `json:"offset,omitempty" jsonschema:"Zero-based row offset. Use next_offset if returned."`
}

func window[T any](rows []T, offset int) ([]T, int, error) {
	if offset < 0 {
		return nil, 0, errors.New("offset must be nonnegative")
	}
	if offset >= len(rows) {
		return []T{}, 0, nil
	}
	if len(rows)-offset > 50 {
		return rows[offset : offset+50], offset + 50, nil
	}
	return rows[offset:], 0, nil
}

type queue struct {
	Name          string  `json:"name"`
	Paused        bool    `json:"paused"`
	WorkflowReady int     `json:"workflow_ready"`
	ActivityReady int     `json:"activity_ready"`
	Running       int     `json:"activity_running"`
	Oldest        float64 `json:"oldest_ready_seconds"`
}
type stats struct {
	Blocked int     `json:"blocked"`
	Queues  []queue `json:"queues"`
	Next    int     `json:"next_offset,omitempty"`
}

func (c *client) stats(ctx context.Context, in page) (stats, error) {
	var out stats
	if err := c.read(ctx, "/stats", nil, &out); err != nil {
		return stats{}, err
	}
	var err error
	out.Queues, out.Next, err = window(out.Queues, in.Offset)
	return out, err
}

type schedule struct {
	ID           string `json:"id"`
	Cron         string `json:"cron,omitempty"`
	Interval     string `json:"interval,omitempty"`
	Timezone     string `json:"timezone"`
	Overlap      string `json:"overlap"`
	Paused       bool   `json:"paused"`
	WorkflowType string `json:"workflow_type"`
	Queue        string `json:"queue"`
	NextFire     string `json:"next_fire_at,omitempty"`
	LastFire     string `json:"last_fire_at,omitempty"`
	Fires        int64  `json:"fires_total"`
	Skipped      int64  `json:"skipped_total"`
}
type schedules struct {
	Schedules []schedule `json:"schedules"`
	Next      int        `json:"next_offset,omitempty"`
}

func (c *client) schedules(ctx context.Context, in page) (schedules, error) {
	// The API nests the timing and the workflow. The action also holds the input
	// and tags, so only the two fields needed here are decoded.
	var body struct {
		Schedules []struct {
			schedule
			Spec struct {
				Cron     string `json:"cron"`
				Interval string `json:"interval"`
				Timezone string `json:"timezone"`
			} `json:"spec"`
			Action struct {
				WorkflowType string `json:"workflow_type"`
				Queue        string `json:"queue"`
			} `json:"action"`
		} `json:"schedules"`
	}
	if err := c.read(ctx, "/schedules", nil, &body); err != nil {
		return schedules{}, err
	}
	rows, next, err := window(body.Schedules, in.Offset)
	if err != nil {
		return schedules{}, err
	}
	out := schedules{Schedules: make([]schedule, len(rows)), Next: next}
	for i, row := range rows {
		s := row.schedule
		s.Cron, s.Interval, s.Timezone = row.Spec.Cron, row.Spec.Interval, row.Spec.Timezone
		if s.Timezone == "" {
			s.Timezone = "UTC"
		}
		s.WorkflowType, s.Queue = row.Action.WorkflowType, row.Action.Queue
		out.Schedules[i] = s
	}
	return out, nil
}

type count struct {
	Queue  string `json:"queue"`
	Type   string `json:"workflow_type"`
	Status string `json:"status"`
	Count  int    `json:"count"`
}
type counts struct {
	Counts []count `json:"counts"`
	Next   int     `json:"next_offset,omitempty"`
}

func (c *client) counts(ctx context.Context, in page) (counts, error) {
	var out counts
	if err := c.read(ctx, "/metadata", nil, &out); err != nil {
		return counts{}, err
	}
	var err error
	out.Counts, out.Next, err = window(out.Counts, in.Offset)
	return out, err
}
