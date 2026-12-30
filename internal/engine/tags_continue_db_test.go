package engine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/debrajrout/sutra/sdk/api"
)

// A workflow that sets its tags and continues as new in the same completion must
// hand the new tags to the next run. The run row is locked for the completion, so
// the tags read before the commands are stale by the time the handover copies them.
func TestTagsSurviveContinueAsNewInOneCompletionDB(t *testing.T) {
	e := openScheduleTestEngine(t)
	e.WorkflowTaskLease = 30 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	first, err := e.StartWorkflow(ctx, "tenant", api.StartWorkflowRequest{WorkflowID: "tagged", WorkflowType: "Tagged", Queue: "q"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := e.TryClaimWorkflowTask(ctx, "tenant", "q", api.PollRequest{WorkerID: "worker-1"})
	if err != nil || task == nil {
		t.Fatalf("claim the first task: task=%v err=%v", task, err)
	}
	if err := e.CompleteWorkflowTask(ctx, "tenant", task.Task.TaskID, api.CompleteWorkflowTaskRequest{
		LeaseToken: task.Task.LeaseToken,
		TaskNumber: task.Task.TaskNumber,
		Commands: []api.Command{
			{Kind: api.CmdSetTags, Tags: map[string]any{"batch": float64(2)}},
			{Kind: api.CmdContinueAsNew},
		},
	}); err != nil {
		t.Fatal(err)
	}
	var stored []byte
	if err := e.DB.Pool.QueryRow(ctx, `SELECT tags FROM runs WHERE continued_from = $1`, first.RunID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var tags map[string]any
	if err := json.Unmarshal(stored, &tags); err != nil {
		t.Fatal(err)
	}
	if batch, ok := tags["batch"].(float64); !ok || batch != 2 {
		t.Fatalf("next run has tags %v, want batch 2", tags)
	}
}
