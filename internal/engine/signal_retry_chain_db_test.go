package engine

import (
	"testing"
	"time"

	"github.com/debrajrout/sutra/internal/store"
	"github.com/debrajrout/sutra/sdk/api"
)

const chainWorkflow = "counter"

func startChain(t *testing.T, e *Engine) {
	t.Helper()
	if _, err := e.StartWorkflow(t.Context(), "tenant", api.StartWorkflowRequest{WorkflowID: chainWorkflow, WorkflowType: "Counter", Queue: "q"}); err != nil {
		t.Fatal(err)
	}
}

func sendSignal(t *testing.T, e *Engine, requestID string) {
	t.Helper()
	if err := e.Signal(t.Context(), "tenant", chainWorkflow, "", api.SignalRequest{Name: "add", RequestID: requestID}); err != nil {
		t.Fatal(err)
	}
}

// readAllAndClose lets the open run receive every waiting signal and then close with last.
func readAllAndClose(t *testing.T, e *Engine, last string) {
	t.Helper()
	ctx := t.Context()
	err := e.DB.InTx(ctx, func(tx *store.Tx) error {
		run, err := tx.LockOpenRun(ctx, "tenant", chainWorkflow)
		if err != nil {
			return err
		}
		signals, err := e.DB.AllSignals(ctx, run.RunID)
		if err != nil {
			return err
		}
		for i, s := range signals {
			if _, _, err := tx.ConsumeSignal(ctx, run.RunID, s.ID, i+1); err != nil {
				return err
			}
		}
		if last == api.StatusContinuedAsNew {
			return e.continueAsNew(ctx, tx, run, nil, 0)
		}
		return e.closeRun(ctx, tx, run, last, nil, nil, closeOpts{})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func wantMailbox(t *testing.T, e *Engine, what string, want int) {
	t.Helper()
	var got int
	if err := e.DB.Pool.QueryRow(t.Context(), `SELECT count(*) FROM signals s JOIN runs r USING (run_id)
		WHERE r.workflow_id = $1 AND r.status = 'RUNNING'`, chainWorkflow).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("%s: the open run has %d signals, want %d", what, got, want)
	}
}

// The reply to a signal can be lost. If the run reads the signal and continues as new
// before the client retries, the retry must not reach the new run as a second signal.
func TestSignalRetryAfterContinueAsNewDB(t *testing.T) {
	e := openScheduleTestEngine(t)
	startChain(t, e)
	sendSignal(t, e, "add-1")
	readAllAndClose(t, e, api.StatusContinuedAsNew)
	sendSignal(t, e, "add-1")
	wantMailbox(t, e, "retry after one continue-as-new", 0)

	readAllAndClose(t, e, api.StatusContinuedAsNew)
	readAllAndClose(t, e, api.StatusContinuedAsNew)
	sendSignal(t, e, "add-1")
	wantMailbox(t, e, "retry three runs later", 0)

	sendSignal(t, e, "add-2")
	sendSignal(t, e, "add-2")
	wantMailbox(t, e, "another request ID", 1)
}

// The check stops at the first run that closed before the window, even if older runs follow.
func TestSignalRetryWindowDB(t *testing.T) {
	e := openScheduleTestEngine(t)
	startChain(t, e)
	sendSignal(t, e, "add-1")
	readAllAndClose(t, e, api.StatusContinuedAsNew)
	closedAgo := func(d time.Duration) {
		t.Helper()
		if _, err := e.DB.Pool.Exec(t.Context(), `UPDATE runs SET closed_at = now() - make_interval(secs => $1)
			WHERE status = 'CONTINUED_AS_NEW'`, d.Seconds()); err != nil {
			t.Fatal(err)
		}
	}
	closedAgo(signalRetryWindow - time.Minute)
	sendSignal(t, e, "add-1")
	wantMailbox(t, e, "retry inside the window", 0)
	closedAgo(signalRetryWindow + time.Minute)
	sendSignal(t, e, "add-1")
	wantMailbox(t, e, "same request ID after the window", 1)
}

// Requests that are not retries must still arrive: a second cancel (every cancel has the
// same request ID), and signals to a new execution that reuses the workflow ID.
func TestSignalsNotHeldBackAfterContinueAsNewDB(t *testing.T) {
	e := openScheduleTestEngine(t)
	startChain(t, e)
	cancel := func() {
		t.Helper()
		if err := e.Cancel(t.Context(), "tenant", chainWorkflow, "", "stop"); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	readAllAndClose(t, e, api.StatusContinuedAsNew)
	cancel()
	wantMailbox(t, e, "cancel after an earlier run read one", 1)

	sendSignal(t, e, "add-1")
	readAllAndClose(t, e, api.StatusCompleted)
	startChain(t, e)
	readAllAndClose(t, e, api.StatusContinuedAsNew)
	sendSignal(t, e, "add-1")
	wantMailbox(t, e, "same request ID in a new execution", 1)
}

// Bulk signals use the operation's ID as the request ID. One operation signals the chain
// once, and a later operation still reaches the run that continued it.
func TestBulkSignalAfterContinueAsNewDB(t *testing.T) {
	e := openScheduleTestEngine(t)
	ctx := t.Context()
	startChain(t, e)
	bulk := func() *store.BulkOp {
		t.Helper()
		var runID string
		if err := e.DB.Pool.QueryRow(ctx, `SELECT run_id::text FROM runs WHERE status = 'RUNNING'`).Scan(&runID); err != nil {
			t.Fatal(err)
		}
		op, _, err := e.CreateBulk(ctx, "tenant", "test", api.CreateBulkOperationRequest{Action: api.BulkActionSignal,
			RunIDs: []string{runID}, Signal: &api.BulkSignal{Name: "add"}, Reason: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.bulkBatch(ctx, op); err != nil {
			t.Fatal(err)
		}
		return op
	}
	first := bulk()
	wantMailbox(t, e, "first bulk signal", 1)
	readAllAndClose(t, e, api.StatusContinuedAsNew)

	err := e.DB.InTx(ctx, func(tx *store.Tx) error {
		run, err := tx.LockOpenRun(ctx, "tenant", chainWorkflow)
		if err != nil {
			return err
		}
		return e.addSignal(ctx, tx, run, "add", nil, 0, "bulk:"+first.ID.String())
	})
	if err != nil {
		t.Fatal(err)
	}
	wantMailbox(t, e, "same bulk operation again", 0)

	bulk()
	wantMailbox(t, e, "second bulk operation", 1)
}
