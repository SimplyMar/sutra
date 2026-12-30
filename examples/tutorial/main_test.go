package main

import (
	"encoding/json"
	"testing"

	sutra "github.com/debrajrout/sutra/sdk"
	"github.com/debrajrout/sutra/sdk/api"
)

func TestCancelWhileWaitingForApproval(t *testing.T) {
	// Reduced from a local run canceled in the console after Charge completed.
	input := json.RawMessage(`{"id":"example","amount":499}`)
	history := api.HistoryDocument{
		Format: api.HistoryFormat, Version: api.HistoryFormatVersion, Inputs: true,
		Run: api.Run{WorkflowType: "OrderWorkflow", Input: input, TaskCount: 4,
			Versions: map[string]int{"fraud-check": 1}, Status: api.StatusCanceled},
		Steps: []api.Step{
			{Seq: 1, Kind: api.KindActivity, Name: "CheckFraud", Status: api.StepCompleted,
				Input: input, Output: json.RawMessage(`"ok"`), ScheduledTask: 1, SeenTask: 2},
			{Seq: 2, Kind: api.KindActivity, Name: "Charge", Status: api.StepCompleted,
				Input: input, Output: json.RawMessage(`"receipt-example"`), ScheduledTask: 2, SeenTask: 3},
			{Seq: 3, Kind: api.KindTimer, Name: "timer", Status: api.StepCanceled, ScheduledTask: 3, CancelTask: 4},
		},
		Signals: []api.Signal{{ID: 1, Name: api.CancelSignal, SeenTask: 4}},
	}
	r := sutra.NewReplayer()
	sutra.RegisterWorkflow(r, "OrderWorkflow", OrderWorkflow)
	if err := r.ReplayHistory(&history); err != nil {
		t.Fatal(err)
	}
}
