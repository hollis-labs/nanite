package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/hollis-labs/nanite/internal/events"
	"github.com/hollis-labs/nanite/internal/provider/fake"
	"github.com/hollis-labs/nanite/internal/recovery"
)

// toolSteps scripts n tool-calling steps, each with its own call id, then a
// final text reply.
func toolSteps(n int, final string) *fake.Provider {
	responses := make([]fake.Response, 0, n+1)
	for i := range n {
		r := toolResponse("unknown")
		r.Events[0].ToolUse.ID = fmt.Sprintf("call-%d", i)
		responses = append(responses, r)
	}
	return fake.New(append(responses, fake.Text(final))...)
}

func TestStepLimitIsOptIn(t *testing.T) {
	for _, tc := range []struct {
		name, runtime string
		ceiling       int
		steps         int
		stop          string
	}{
		// No max_steps: 120 tool steps and the final reply all run.
		{"no limit by default", "", 0, 121, "end_turn"},
		{"zero is no limit", "runtime:\n  max_steps: 0\n", 0, 121, "end_turn"},
		{"explicit limit", "runtime:\n  max_steps: 3\n", 0, 3, events.StopMaxSteps},
		// The runaway ceiling, lowered for the test, stops an unlimited turn.
		{"runaway ceiling", "", 5, 5, events.StopStepCeiling},
		// An explicit limit replaces the ceiling, even a larger one.
		{"explicit limit above ceiling", "runtime:\n  max_steps: 8\n", 5, 8, events.StopMaxSteps},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, db, id := setupEngine(t, toolSteps(120, "done"), tc.runtime)
			e.stepCeiling = tc.ceiling
			run, err := e.Send(t.Context(), id, Input{Text: "go"})
			if err != nil {
				t.Fatal(err)
			}
			result, err := run.Wait()
			if err != nil || result.Steps != tc.steps || result.StopReason != tc.stop {
				t.Fatalf("result steps %d stop %q, %v; want %d %q", result.Steps, result.StopReason, err, tc.steps, tc.stop)
			}
			if tc.stop == "end_turn" {
				if !strings.Contains(result.Text, "done") {
					t.Fatalf("text %q", result.Text)
				}
				return
			}
			// A limit stop, the ceiling included, journals the closing prompt
			// under its own reason.
			h, err := db.History(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, m := range h {
				for _, b := range m.Blocks {
					found = found || b.Name == recovery.ClosingPromptPrefix+tc.stop
				}
			}
			if !found {
				t.Fatalf("no closing prompt for %s in %+v", tc.stop, h)
			}
			if events.LimitReason(tc.stop) != tc.stop {
				t.Fatalf("%s is not a limit reason", tc.stop)
			}
		})
	}
}

func TestVariantStepBudgetNarrowsLimit(t *testing.T) {
	for _, tc := range []struct {
		name, runtime string
		budget, steps int
	}{
		{"budget below explicit limit", "runtime:\n  max_steps: 5\n", 2, 2},
		{"budget above explicit limit", "runtime:\n  max_steps: 1\n", 3, 1},
		{"budget with no limit", "", 4, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &routedProvider{root: fake.New(subtaskCall("bounded", "child work", false), fake.Text("parent done")),
				children: map[string]*fake.Provider{"child work": toolSteps(20, "never")}}
			e, db, id := setupEngine(t, p, tc.runtime)
			writeVariant(t, e.cfg.Dir, "bounded", fmt.Sprintf("---\nbudgets:\n  steps: %d\n---\nWork.\n", tc.budget))
			run, err := e.Send(t.Context(), id, Input{Text: "go"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := run.Wait(); err != nil {
				t.Fatal(err)
			}
			results := toolResults(t, db, id)
			var out struct {
				Status, Reason string
				Steps          int
			}
			if len(results) != 1 || json.Unmarshal([]byte(results[0].Content), &out) != nil || out.Status != "limit" ||
				out.Reason != events.StopMaxSteps || out.Steps != tc.steps {
				t.Fatalf("result %+v (%+v)", out, results)
			}
		})
	}
}
