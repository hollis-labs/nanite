package hookengine

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	hooks "github.com/hollis-labs/libs/harness/core/interception/hooks"
	"github.com/hollis-labs/libs/harness/core/interception/hooks/cmdhook"
	"github.com/hollis-labs/libs/harness/core/interception/hooks/conformance"
)

// TestConformance runs every contract fixture (all eleven events) through
// Nanite's dispatch path, Set.Fire: matching, cmdhook.Runner, the native
// output normaliser and the failure mode. Each case's hook must give the
// fixture's output or failure, and the folded outcome must be what that
// output means (a failure fails closed: a deny).
func TestConformance(t *testing.T) {
	cases, err := conformance.Load(nil, conformance.Root)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[hooks.Event]bool{}
	for _, c := range cases {
		seen[c.Event] = true
		t.Run(c.Dir, func(t *testing.T) {
			h := c.Hook
			h.Command = filepath.Join(t.TempDir(), "hook.sh")
			if err := os.WriteFile(h.Command, c.Script, 0o700); err != nil { // #nosec G306 -- an executable hook script in the test's temp dir
				t.Fatal(err)
			}
			set, err := New([]hooks.Hook{h}, t.TempDir(), 0)
			if err != nil {
				t.Fatal(err)
			}
			subject := ""
			if c.Event.UsesToolMatcher() {
				subject = "Bash"
			}
			out := set.Fire(t.Context(), c.Event, subject, c.Input)
			if len(out.Results) != 1 || len(out.Ran) != 1 || out.Ran[0] != string(c.Event)+"/"+h.Name {
				t.Fatalf("ran %v", out.Ran)
			}
			got, gotErr := out.Results[0].Output, out.Results[0].Err
			checkCase(t, c, got, gotErr)
			// The fold: a failure fails closed; else the hook's decision.
			want := got.Decision
			if gotErr != nil {
				want = hooks.DecisionDeny
			}
			if out.Decision != want {
				t.Errorf("outcome decision %q, want %q", out.Decision, want)
			}
		})
	}
	if len(seen) != len(hooks.Events()) {
		t.Fatalf("fixtures cover %d events, want %d", len(seen), len(hooks.Events()))
	}
}

// checkCase is conformance.Run's check, which is not exported.
func checkCase(t *testing.T, c conformance.Case, got hooks.Output, err error) {
	t.Helper()
	if c.Want.ErrSubstr != "" {
		if err == nil {
			t.Fatalf("want error containing %q, got nil (output %+v)", c.Want.ErrSubstr, got)
		}
		if !strings.Contains(err.Error(), c.Want.ErrSubstr) {
			t.Errorf("error %q does not contain %q", err, c.Want.ErrSubstr)
		}
	}
	switch c.Want.ExitCode {
	case 0:
		if c.Want.Output == nil {
			if err == nil {
				t.Errorf("want failure, got output %+v", got)
			}
			return
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !reflect.DeepEqual(got, *c.Want.Output) {
			t.Errorf("output = %+v, want %+v", got, *c.Want.Output)
		}
	case cmdhook.BlockExitCode:
		if err != nil {
			t.Fatalf("exit 2 is a block, not a failure; got error: %v", err)
		}
		if got.Decision != hooks.DecisionDeny {
			t.Errorf("exit 2 must yield decision deny, got %q", got.Decision)
		}
		if c.Want.Output != nil && !reflect.DeepEqual(got, *c.Want.Output) {
			t.Errorf("output = %+v, want %+v", got, *c.Want.Output)
		}
	default:
		if err == nil {
			t.Fatalf("want failure with exit code %d, got output %+v", c.Want.ExitCode, got)
		}
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != c.Want.ExitCode {
			t.Errorf("error %v does not wrap exit code %d", err, c.Want.ExitCode)
		}
	}
}
