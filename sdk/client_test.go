package sutra

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/debrajrout/sutra/sdk/api"
)

func TestNewClientURL(t *testing.T) {
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"localhost:7233", false},
		{"127.0.0.1:7233", false},
		{"sutra.internal", false},
		{"ftp://host", false},
		{"http://", false},
		{"http://:7233", false},
		{"http://localhost:7233", true},
		{"http://localhost:7233/", true},
		{"https://host/base", true},
	} {
		_, err := NewClient(ClientOptions{URL: tc.url})
		if tc.ok && err != nil {
			t.Errorf("NewClient(%q): %v", tc.url, err)
		}
		if !tc.ok && (err == nil || !strings.Contains(err.Error(), "http://localhost:7233")) {
			t.Errorf("NewClient(%q) error = %v, want one with an example URL", tc.url, err)
		}
	}
}

func TestNewClientURLError(t *testing.T) {
	_, err := NewClient(ClientOptions{URL: "user:secret@localhost:7233"})
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("error = %v, want one without the password", err)
	}
}

func TestNewClientURLRequestPath(t *testing.T) {
	for _, base := range []string{"", "/", "/base", "/base/"} {
		var got string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got == "" {
				got = r.URL.Path
			}
			_, _ = w.Write([]byte("{}"))
		}))
		c, err := NewClient(ClientOptions{URL: srv.URL + base})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Describe(context.Background(), "order-1", ""); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		if want := strings.TrimSuffix(base, "/") + "/api/v1/namespaces/default/workflows/order-1"; got != want {
			t.Errorf("base %q: first request path = %q, want %q", base, got, want)
		}
	}
}

func TestGetFollowsContinuedRun(t *testing.T) {
	continued := func(id, from string) api.Run {
		return api.Run{RunID: id, ContinuedFrom: from, Status: api.StatusContinuedAsNew}
	}
	completed := func(id, from string) api.Run {
		return api.Run{RunID: id, ContinuedFrom: from, Status: api.StatusCompleted, Result: json.RawMessage(`"` + id + `"`)}
	}
	timedOut := api.Run{RunID: "B", ContinuedFrom: "A", Status: api.StatusTimedOut, Error: &api.Error{Type: "Timeout"}}

	for _, tc := range []struct {
		name string
		runs []api.Run // newest first, as the server lists them
		open string    // this run is RUNNING the first time Get asks for it
		want string    // the result and the last RunID
		err  string
	}{
		{"unrelated newer run", []api.Run{completed("C", ""), completed("B", "A"), continued("A", "")}, "", "B", ""},
		{"unrelated newer chain", []api.Run{completed("D", "C"), continued("C", ""), completed("B", "A"), continued("A", "")}, "", "B", ""},
		{"three runs", []api.Run{completed("C", "B"), continued("B", "A"), continued("A", "")}, "", "C", ""},
		{"last run still open", []api.Run{completed("B", "A"), continued("A", "")}, "B", "B", ""},
		{"next run missing", []api.Run{completed("C", ""), continued("A", "")}, "", "", "does not list the next run"},
		{"next run failed", []api.Run{completed("C", ""), timedOut, continued("A", "")}, "", "", "TIMED_OUT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			open := tc.open
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/runs") {
					list := api.ListRunsResponse{}
					for _, run := range tc.runs {
						run.Result = nil // the server leaves results out of the list
						list.Runs = append(list.Runs, run)
					}
					_ = json.NewEncoder(w).Encode(list)
					return
				}
				run := tc.runs[0]
				for _, candidate := range tc.runs {
					if candidate.RunID == r.URL.Query().Get("run_id") {
						run = candidate
					}
				}
				if run.RunID == open {
					open = ""
					run.Status, run.Result = api.StatusRunning, nil
				}
				_ = json.NewEncoder(w).Encode(run)
			}))
			defer srv.Close()
			c, err := NewClient(ClientOptions{URL: srv.URL})
			if err != nil {
				t.Fatal(err)
			}

			run := &WorkflowRun{ID: "order-1", RunID: "A", c: c}
			var got string
			err = run.Get(context.Background(), &got)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) || got != "" {
					t.Fatalf("Get = %q, %v, want error %q", got, err, tc.err)
				}
				var failed *WorkflowFailedError
				if errors.As(err, &failed) != (tc.err == api.StatusTimedOut) {
					t.Fatalf("unexpected error type %T", err)
				}
				return
			}
			if err != nil || got != tc.want || run.RunID != tc.want {
				t.Fatalf("Get = %q, %v with RunID %q, want %q", got, err, run.RunID, tc.want)
			}
		})
	}
}

func TestTriggerScheduleRetriesReuseRequestID(t *testing.T) {
	var ids []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			RequestID string `json:"request_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		mu.Lock()
		defer mu.Unlock()
		ids = append(ids, req.RequestID)
		if len(ids) == 1 {
			http.Error(w, "reply lost", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"workflow_id":"test"}`))
	}))
	defer srv.Close()
	c, err := NewClient(ClientOptions{URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got, err := c.TriggerSchedule(context.Background(), "reports"); err != nil || got != "test" {
			t.Fatalf("trigger = %q %v", got, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ids) != 3 || ids[0] == "" || ids[0] != ids[1] || ids[0] == ids[2] {
		t.Fatalf("request IDs = %q; want one ID across retries, fresh on next call", ids)
	}
}
