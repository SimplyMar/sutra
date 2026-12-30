package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/debrajrout/sutra/internal/auth"
	"github.com/debrajrout/sutra/internal/engine"
	"github.com/debrajrout/sutra/internal/store"
	sutra "github.com/debrajrout/sutra/sdk"
	sutraapi "github.com/debrajrout/sutra/sdk/api"
)

func TestManualTriggerReceiptDB(t *testing.T) {
	base := os.Getenv("SUTRA_TEST_DB")
	if base == "" {
		t.Skip("SUTRA_TEST_DB not set")
	}
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	const name = "sutra_test_api_manual_trigger"
	for _, q := range []string{"DROP DATABASE IF EXISTS " + name + " WITH (FORCE)", "CREATE DATABASE " + name} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(ctx, base+" dbname="+name, 10, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	e := &engine.Engine{DB: db, Log: slog.New(slog.DiscardHandler)}
	mux := http.NewServeMux()
	(&Handler{Auth: &auth.Checker{Off: true}, Engine: e, Log: e.Log}).Routes(mux)
	server := httptest.NewServer(mux)
	defer server.Close()
	s := sutraapi.Schedule{ID: "reports", Spec: sutraapi.ScheduleSpec{Interval: sutraapi.Duration(time.Hour)}, Action: sutraapi.ScheduleAction{WorkflowType: "Report", Queue: "old"}}
	if _, err := e.PutSchedule(ctx, "default", s, true); err != nil {
		t.Fatal(err)
	}
	type receipt struct {
		WID string `json:"workflow_id"`
		RID string `json:"run_id"`
	}
	trigger := func(body string) (receipt, int, error) {
		var out receipt
		resp, err := server.Client().Post(server.URL+"/api/v1/namespaces/default/schedules/reports/trigger", "application/json", strings.NewReader(body))
		if err != nil {
			return out, 0, err
		}
		defer resp.Body.Close()
		if resp.StatusCode == 200 {
			err = json.NewDecoder(resp.Body).Decode(&out)
		}
		return out, resp.StatusCode, err
	}
	mustTrigger := func(body string) receipt {
		t.Helper()
		got, status, err := trigger(body)
		if err != nil || status != 200 || got.WID == "" || got.RID == "" {
			t.Fatalf("trigger %q: %v %d %v", body, got, status, err)
		}
		return got
	}
	progress := func() *store.ScheduleRow {
		t.Helper()
		p, err := db.GetSchedule(ctx, "default", s.ID)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	body := `{"request_id":"first"}`
	// Concurrent first attempts with the same request ID must start only one run.
	var wg sync.WaitGroup
	results := make(chan receipt, 6)
	for range 6 {
		wg.Go(func() {
			got, status, err := trigger(body)
			if err != nil || status != 200 {
				t.Errorf("concurrent trigger got %+v (%d %v)", got, status, err)
			}
			results <- got
		})
	}
	wg.Wait()
	close(results)
	first := <-results
	for got := range results {
		if got != first {
			t.Fatalf("duplicate trigger got %+v, want %+v", got, first)
		}
	}
	if !strings.HasPrefix(first.WID, "reports-manual-") || len(strings.TrimPrefix(first.WID, "reports-manual-")) < 16 {
		t.Fatalf("unexpected workflow ID: %s", first.WID)
	}
	if n := progress().FiresTotal; n != 1 {
		t.Fatalf("fires = %d, want 1", n)
	}
	s.Action.Queue = "new"
	if _, err := e.PutSchedule(ctx, "default", s, false); err != nil {
		t.Fatal(err)
	}
	before := progress()
	if got := mustTrigger(body); got != first {
		t.Fatalf("edited replay %+v, want %+v", got, first)
	}
	after := progress()
	if after.FiresTotal != before.FiresTotal || !after.LastFireAt.Equal(*before.LastFireAt) || *after.LastWID != *before.LastWID || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("replay changed schedule progress")
	}
	newRun := mustTrigger(`{"request_id":"next"}`)
	if newRun == first || progress().FiresTotal != 2 {
		t.Fatal("new request must start a new run")
	}
	if r, err := db.GetRun(ctx, uuid.MustParse(newRun.RID)); err != nil || r.Queue != "new" {
		t.Fatalf("new run: %v %v", r, err)
	}
	if r, err := db.GetRun(ctx, uuid.MustParse(first.RID)); err != nil || r.Queue != "old" {
		t.Fatalf("first run: %v %v", r, err)
	}
	// Archive the original run using the same storage operation as the archiver.
	if err := e.Terminate(ctx, "default", first.WID, first.RID, "test archive"); err != nil {
		t.Fatal(err)
	}
	r, err := db.GetRun(ctx, uuid.MustParse(first.RID))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InTx(ctx, func(tx *store.Tx) error { return tx.DeleteArchivedRun(ctx, r, "test/archive") }); err != nil {
		t.Fatal(err)
	}
	if got := mustTrigger(body); got != first || progress().FiresTotal != 2 {
		t.Fatalf("archived replay %+v, want %+v", got, first)
	}
	// Error must be a 400 and must not start a run.
	for _, invalid := range []string{`{"request_id":"\u0000"}`, fmt.Sprintf(`{"request_id":"%s"}`, strings.Repeat("a", 513)), `{"request_id":123}`} {
		if _, status, err := trigger(invalid); err != nil || status != 400 {
			t.Fatalf("invalid body %q: %d %v", invalid, status, err)
		}
	}
	old1, old2 := mustTrigger(""), mustTrigger("{}")
	if old1 == old2 || progress().FiresTotal != 4 {
		t.Fatal("legacy requests must still each fire")
	}
	// Lose the first successful HTTP reply *after* the real handler commits.
	// The public Go SDK must retry the same trigger, not start a second run.
	var replies []receipt
	var mu sync.Mutex
	drop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Errorf("trigger returned %d: %s", rec.Code, rec.Body)
			w.WriteHeader(rec.Code)
			return
		}
		var got receipt
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Error(err)
		}
		mu.Lock()
		defer mu.Unlock()
		replies = append(replies, got)
		if len(replies) == 1 {
			http.Error(w, "reply lost after commit", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(rec.Body.Bytes())
	}))
	defer drop.Close()
	client, err := sutra.NewClient(sutra.ClientOptions{URL: drop.URL})
	if err != nil {
		t.Fatal(err)
	}
	wid, err := client.TriggerSchedule(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(replies) != 2 || replies[0] != replies[1] || replies[0].WID != wid {
		t.Errorf("SDK retries = %+v, got workflow %q", replies, wid)
	}
	mu.Unlock()
	if progress().FiresTotal != 5 {
		t.Fatal("one SDK invocation must count exactly once")
	}

	var count int
	if err := db.Pool.QueryRow(ctx, "SELECT count(*) FROM runs WHERE schedule_id=$1", s.ID).Scan(&count); err != nil || count != 4 {
		t.Fatalf("live runs %d, err %v", count, err)
	}
}
