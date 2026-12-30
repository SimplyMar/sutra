package sutra

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/debrajrout/sutra/sdk/api"
)

// The shared SDK tests: test/sdk-conformance/README.md explains the files and the workflows.
const conformanceDir = "../test/sdk-conformance"

type conformanceCase struct {
	About    string `json:"about"`
	Workflow string `json:"workflow"`
	Tasks    []struct {
		About    string          `json:"about"`
		Receive  json.RawMessage `json:"receive"`
		Complete map[string]any  `json:"complete"`
		Fail     map[string]any  `json:"fail"`
	} `json:"tasks"`
	Difference string `json:"difference"` // only in wrong/
}

var conformanceWorkflows = map[string]workflowDef{
	"Greet": def(func(ctx Context, name string) (string, error) {
		return ExecuteActivity[string](ctx, "Greet", name, ActivityOptions{}).Get(ctx)
	}),
	"Race": def(func(ctx Context, _ any) ([]string, error) {
		var results []string
		for _, name := range []string{"A", "B"} {
			f := ExecuteActivity[string](ctx, name, nil, ActivityOptions{})
			Go(ctx, func(ctx Context) {
				v, _ := f.Get(ctx)
				results = append(results, v)
			})
		}
		Await(ctx, func() bool { return len(results) == 2 })
		return results, nil
	}),
	"Branches": def(func(ctx Context, _ any) (string, error) {
		finished := 0
		for _, names := range [][]string{{"A1", "A2"}, {"B1", "B2"}} {
			Go(ctx, func(ctx Context) {
				for _, name := range names {
					ExecuteActivity[string](ctx, name, nil, ActivityOptions{}).Get(ctx) //nolint:errcheck
				}
				finished++
			})
		}
		Await(ctx, func() bool { return finished == 2 })
		return "done", nil
	}),
	"Nap": def(func(ctx Context, _ any) (string, error) {
		if err := Sleep(ctx, 90*time.Second); err != nil {
			return "", err
		}
		return ExecuteActivity[string](ctx, "Wake", nil, ActivityOptions{}).Get(ctx)
	}),
	"Approval": def(func(ctx Context, _ any) (string, error) {
		decision := "expired"
		timer := NewTimer(ctx, time.Hour)
		NewSelector(ctx).
			AddReceive(GetSignalChannel(ctx, "approve"), func(ch SignalChannel) { ch.Receive(ctx, &decision) }).
			AddFuture(timer, func() {}).
			Select(ctx)
		return ExecuteActivity[string](ctx, "Record", decision, ActivityOptions{}).Get(ctx)
	}),
	"CancelTimer": def(func(ctx Context, _ any) (string, error) {
		scoped, cancel := WithCancel(ctx)
		NewTimer(scoped, 2*time.Second)
		GetSignalChannel(ctx, "stop").Receive(ctx, nil)
		cancel()
		GetSignalChannel(ctx, "end").Receive(ctx, nil)
		return "done", nil
	}),
	"EarlyCancelTimer": def(func(ctx Context, _ any) (string, error) {
		scoped, cancel := WithCancel(ctx)
		NewTimer(scoped, 2*time.Second)
		cancel()
		GetSignalChannel(ctx, "stop").Receive(ctx, nil)
		GetSignalChannel(ctx, "end").Receive(ctx, nil)
		return "done", nil
	}),
	"VersionAroundWait": def(func(ctx Context, _ any) ([2]int, error) {
		before := GetVersion(ctx, "before", DefaultVersion, 1)
		GetSignalChannel(ctx, "go").Receive(ctx, nil)
		after := GetVersion(ctx, "after", DefaultVersion, 2)
		return [2]int{before, after}, nil
	}),
	"Collect": def(func(ctx Context, _ any) ([]any, error) {
		if err := Sleep(ctx, 90*time.Second); err != nil {
			return nil, err
		}
		items := make([]any, 3)
		for i := range items {
			GetSignalChannel(ctx, "item").Receive(ctx, &items[i])
		}
		return items, nil
	}),
	"Pick": def(func(ctx Context, _ any) (int, error) {
		n, err := Run(ctx, "pick", func() (int, error) { return 7, nil })
		if err != nil {
			return 0, err
		}
		_, err = ExecuteActivity[string](ctx, "Use", n, ActivityOptions{}).Get(ctx)
		return n, err
	}),
}

func TestConformance(t *testing.T) {
	for name, c := range conformanceCases(t, "cases") {
		t.Run(name, func(t *testing.T) {
			for i, difference := range runConformance(t, c) {
				if difference != "" {
					t.Errorf("task %d (%s): %s", i+1, c.Tasks[i].About, difference)
				}
			}
		})
	}
}

// Every file in wrong/ has one mistake. A runner that misses it would also miss a broken SDK.
func TestConformanceRunnerFindsMistakes(t *testing.T) {
	for name, c := range conformanceCases(t, "wrong") {
		t.Run(name, func(t *testing.T) {
			if got := runConformance(t, c)[0]; !strings.HasPrefix(got, c.Difference+": ") {
				t.Errorf("%s\nwant a difference at %s, got %q", c.About, c.Difference, got)
			}
		})
	}
}

// Within a case, each task must follow from the one before it.
func TestConformanceCasesAreConsistent(t *testing.T) {
	for name, c := range conformanceCases(t, "cases") {
		t.Run(name, func(t *testing.T) {
			var s *sim
			for i, task := range c.Tasks {
				var got api.WorkflowTask
				if err := json.Unmarshal(task.Receive, &got); err != nil {
					t.Fatal(err)
				}
				if got.Run.WorkflowType != c.Workflow || got.Run.TaskCount != got.TaskNumber-1 {
					t.Fatalf("task %d: wrong workflow type or task count", i+1)
				}
				if s != nil {
					if got.TaskNumber != s.doc.Run.TaskCount+1 {
						t.Fatalf("task %d has number %d after %d", i+1, got.TaskNumber, s.doc.Run.TaskCount)
					}
					if err := follows(s.doc, got); err != nil {
						t.Fatalf("task %d does not follow from the task before it: %v", i+1, err)
					}
				}
				if task.Complete == nil {
					continue
				}
				s = &sim{t: t, doc: api.HistoryDocument{Run: got.Run, Steps: got.Steps, Signals: got.Signals}}
				b, _ := json.Marshal(task.Complete)
				var sent api.CompleteWorkflowTaskRequest
				if err := json.Unmarshal(b, &sent); err != nil {
					t.Fatal(err)
				}
				s.apply(&sent, got.TaskNumber)
			}
		})
	}
}

// A replay fixture must preserve the round in which an earlier task canceled a step.
func TestConformanceCancelRoundConsistency(t *testing.T) {
	step := api.Step{Seq: 1, Kind: api.KindTimer, Name: "timer", Status: api.StepCanceled, ScheduledTask: 1, CancelTask: 2}
	saved := api.HistoryDocument{Steps: []api.Step{step}}
	for _, round := range []int{2, 0, 1} {
		got := step
		got.CancelTask = round
		err := follows(saved, api.WorkflowTask{Steps: []api.Step{got}})
		if (err == nil) != (round == step.CancelTask) {
			t.Errorf("cancel round %d: want acceptance only for %d, got %v", round, step.CancelTask, err)
		}
	}
}

// follows checks that got has what the server saved, plus new results and signals.
func follows(saved api.HistoryDocument, got api.WorkflowTask) error {
	if len(got.Steps) != len(saved.Steps) {
		return fmt.Errorf("%d steps, want %d", len(got.Steps), len(saved.Steps))
	}
	for i, was := range saved.Steps {
		is := got.Steps[i]
		if is.Seq != was.Seq || is.Kind != was.Kind || is.Name != was.Name || is.SignalID != was.SignalID ||
			is.ScheduledTask != was.ScheduledTask || is.SeenTask != was.SeenTask || is.CancelTask != was.CancelTask ||
			api.StepClosed(was.Status) && (is.Status != was.Status || !bytes.Equal(is.Output, was.Output)) {
			return fmt.Errorf("step %d is %+v, want %+v", was.Seq, is, was)
		}
	}
	for _, was := range saved.Signals {
		if !slices.ContainsFunc(got.Signals, func(is api.Signal) bool {
			return is.ID == was.ID && is.Name == was.Name && is.SeenTask == was.SeenTask && is.ConsumedSeq == was.ConsumedSeq &&
				(is.ConsumedSeq != 0) == (is.Payload == nil)
		}) {
			return fmt.Errorf("signal %d is missing or changed", was.ID)
		}
	}
	return nil
}

func conformanceCases(t *testing.T, dir string) map[string]conformanceCase {
	t.Helper()
	if _, err := os.Stat("../go.mod"); os.IsNotExist(err) {
		t.Skip("the shared cases are only in the Sutra repository, not in the SDK module")
	}
	files, err := filepath.Glob(filepath.Join(conformanceDir, dir, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no files in %s/%s (%v)", conformanceDir, dir, err)
	}
	cases := map[string]conformanceCase{}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var c conformanceCase
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber() // signal IDs do not fit in a float64
		d.DisallowUnknownFields()
		if err := d.Decode(&c); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if conformanceWorkflows[c.Workflow].run == nil || len(c.Tasks) == 0 {
			t.Fatalf("%s: unknown workflow %q, or no tasks", file, c.Workflow)
		}
		for i, task := range c.Tasks {
			if (task.Complete == nil) == (task.Fail == nil) {
				t.Fatalf("%s: task %d needs either complete or fail", file, i+1)
			}
		}
		cases[strings.TrimSuffix(filepath.Base(file), ".json")] = c
	}
	return cases
}

// runConformance replays each task on its own, as if the worker had just started, and
// returns the first difference for each one ("" when it matches).
func runConformance(t *testing.T, c conformanceCase) []string {
	t.Helper()
	differences := make([]string, len(c.Tasks))
	for i, want := range c.Tasks {
		var task api.WorkflowTask
		if err := json.Unmarshal(want.Receive, &task); err != nil {
			t.Fatal(err)
		}
		sent, failure := replay(conformanceWorkflows[c.Workflow], &task)
		switch {
		case failure != nil && want.Fail == nil:
			differences[i] = fmt.Sprintf("fail: the worker failed the task: %s: %s", failure.Type, failure.Message)
		case failure == nil && want.Fail != nil:
			differences[i] = fmt.Sprintf("fail: want %v, but the worker completed the task", want.Fail["type"])
		case failure != nil:
			differences[i] = firstDifference("fail.type", want.Fail["type"], failure.Type)
		default:
			differences[i] = compareCompletion(want.Complete, asJSON(t, sent))
		}
	}
	return differences
}

// asJSON turns a request into the JSON values that go over the network.
func asJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func compareCompletion(want, got map[string]any) string {
	wantCommands, _ := want["commands"].([]any)
	gotCommands, _ := got["commands"].([]any)
	for i := range max(len(wantCommands), len(gotCommands)) {
		path := fmt.Sprintf("commands[%d]", i)
		if i >= len(wantCommands) {
			return fmt.Sprintf("%s: not expected: %s", path, text(gotCommands[i]))
		}
		if i >= len(gotCommands) {
			return fmt.Sprintf("%s: missing: %s", path, text(wantCommands[i]))
		}
		w, g := wantCommands[i].(map[string]any), gotCommands[i].(map[string]any)
		if g["kind"] == api.CmdConsumeSignal {
			delete(g, "name") // optional: the server takes it from the signal
		}
		if d := compareFields(path, w, g); d != "" {
			return d
		}
	}
	for _, field := range []string{"seen_steps", "seen_signals"} {
		if w, g := sorted(want[field]), sorted(got[field]); !slices.Equal(w, g) {
			return fmt.Sprintf("%s: want %v, got %v", field, w, g)
		}
	}
	return ""
}

// compareFields compares a command, or an object inside it such as its activity options.
func compareFields(path string, want, got map[string]any) string {
	names := map[string]bool{"kind": true}
	for name := range want {
		names[name] = true
	}
	for name := range got {
		names[name] = true
	}
	order := make([]string, 0, len(names))
	for name := range names {
		order = append(order, name)
	}
	// "kind" first: it says more than any other field when the commands are out of order.
	slices.SortFunc(order, func(a, b string) int {
		if (a == "kind") != (b == "kind") {
			if a == "kind" {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	for _, name := range order {
		w, g, at := want[name], got[name], path+"."+name
		switch name {
		case "input", "output": // the user's data: only null means "no value"
			if d := firstDifference(at, w, g); d != "" {
				return d
			}
			continue
		case "duration":
			if wd, gd := length(w), length(g); wd != gd {
				return fmt.Sprintf("%s: want %s, got %s", at, wd, gd)
			}
			continue
		}
		if empty(w) && empty(g) {
			continue
		}
		wo, wok := w.(map[string]any)
		gObj, gok := g.(map[string]any)
		if wok && gok {
			if d := compareFields(at, wo, gObj); d != "" {
				return d
			}
		} else if d := firstDifference(at, w, g); d != "" {
			return d
		}
	}
	return ""
}

func firstDifference(path string, want, got any) string {
	if w, ok := want.([]any); ok {
		if g, ok := got.([]any); ok && len(w) == len(g) {
			for i := range w {
				if d := firstDifference(fmt.Sprintf("%s[%d]", path, i), w[i], g[i]); d != "" {
					return d
				}
			}
			return ""
		}
	}
	if reflect.DeepEqual(want, got) {
		return ""
	}
	return fmt.Sprintf("%s: want %s, got %s", path, text(want), text(got))
}

func empty(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case bool:
		return !v
	case json.Number:
		return v == "0"
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

func length(v any) time.Duration {
	s, _ := v.(string)
	d, _ := time.ParseDuration(s)
	return d
}

func sorted(v any) []string {
	list, _ := v.([]any)
	out := make([]string, len(list))
	for i, x := range list {
		out[i] = fmt.Sprint(x)
	}
	slices.Sort(out)
	return out
}

func text(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
