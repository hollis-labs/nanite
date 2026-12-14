package hookengine

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	hooks "github.com/hollis-labs/libs/harness/core/interception/hooks"
)

// script writes a hook script in a temp dir and returns a Claude settings
// entry running it.
func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { // #nosec G306 -- an executable hook script in the test's temp dir
		t.Fatal(err)
	}
	return p
}

func hook(t *testing.T, event hooks.Event, matcher, body string, onError hooks.OnError, timeout time.Duration) hooks.Hook {
	t.Helper()
	cmd := script(t, body)
	return hooks.Hook{Name: Name(event, matcher, cmd), Event: event, Kind: hooks.KindCommand, Matcher: matcher,
		Command: "/bin/sh", CommandArgs: []string{"-c", cmd}, Timeout: timeout, OnError: onError, AdditionalContextLimit: ContextLimit}
}

func set(t *testing.T, hs ...hooks.Hook) *Set {
	t.Helper()
	s, err := New(hs, t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func preToolUse(command string) hooks.PreToolUseInput {
	return hooks.PreToolUseInput{CommonInput: hooks.CommonInput{Event: hooks.EventPreToolUse, SessionID: "s", Cwd: "/w"},
		ToolName: "Bash", ToolInput: map[string]any{"command": command}, ToolUseID: "c1"}
}

func TestParseClaudeFormat(t *testing.T) {
	raw := `{"permissions":{},"hooks":{
		"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo a","timeout":5,"onError":"closed"},{"type":"command","command":"echo b","onError":"open"}]}],
		"Stop":[{"hooks":[{"type":"command","command":"echo c","onError":"open"}]}],
		"Notification":[{"hooks":[{"type":"command","command":"echo n","onError":"open"}]}]}}`
	hs, unused, err := Parse([]byte(raw), "s.json")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(unused, []string{"Notification"}) {
		t.Fatalf("unused %v", unused)
	}
	if len(hs) != 3 {
		t.Fatalf("hooks %+v", hs)
	}
	a := hs[0]
	if a.Event != hooks.EventPreToolUse || a.Matcher != "Bash" || a.Timeout != 5*time.Second || a.OnError != hooks.OnErrorClosed ||
		a.Command != "/bin/sh" || !reflect.DeepEqual(a.CommandArgs, []string{"-c", "echo a"}) || a.Name != Name(hooks.EventPreToolUse, "Bash", "echo a") {
		t.Fatalf("first %+v", a)
	}
	// No timeout in the entry: zero, for New to fill with hook_timeout.
	if hs[1].Timeout != 0 || hs[1].OnError != hooks.OnErrorOpen {
		t.Fatalf("second %+v", hs[1])
	}
	resolved, err := Resolve([][]hooks.Hook{hs}, nil, nil)
	if err != nil {
		t.Fatalf("a hook with no timeout did not resolve: %v", err)
	}
	for _, tc := range []struct{ configured, want time.Duration }{{0, DefaultTimeout}, {3 * time.Minute, 3 * time.Minute}} {
		s, err := New(resolved, t.TempDir(), tc.configured)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range s.hooks {
			want := tc.want
			if h.Name == a.Name {
				want = 5 * time.Second // its own timeout wins
			}
			if h.Timeout != want {
				t.Errorf("hook_timeout %v: %s has %v, want %v", tc.configured, h.Name, h.Timeout, want)
			}
		}
	}
	if hs[2].Event != hooks.EventStop || !strings.HasPrefix(hs[2].Name, "*#") {
		t.Fatalf("third %+v", hs[2])
	}
	for _, h := range hs {
		if err := withTimeout(h, DefaultTimeout).Validate(); err != nil {
			t.Fatal(err)
		}
	}
	// A settings file without hooks has none.
	if hs, _, err := Parse([]byte(`{"model":"m"}`), "x"); err != nil || hs != nil {
		t.Fatalf("%v %v", hs, err)
	}
}

func TestParseRefusesWhatItCannotRun(t *testing.T) {
	for name, tc := range map[string]struct{ entry, want string }{
		"missing onError": {`{"type":"command","command":"x"}`, `"onError" is required`},
		"bad onError":     {`{"type":"command","command":"x","onError":"maybe"}`, `"onError" is "maybe"`},
		"http":            {`{"type":"http","url":"https://example.invalid","onError":"open"}`, `type "http" is not supported`},
		"prompt":          {`{"type":"prompt","prompt":"p","onError":"open"}`, `type "prompt" is not supported`},
		"mcp_tool":        {`{"type":"mcp_tool","onError":"open"}`, `type "mcp_tool" is not supported`},
		"no type":         {`{"command":"x","onError":"open"}`, `"type" is required`},
		"no command":      {`{"type":"command","onError":"open"}`, `"command" is required`},
		"bad timeout":     {`{"type":"command","command":"x","timeout":0,"onError":"open"}`, `"timeout"`},
	} {
		t.Run(name, func(t *testing.T) {
			raw := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"ok","onError":"open"},` + tc.entry + `]}]}}`
			_, _, err := Parse([]byte(raw), "/p/.nanite/settings.json")
			if err == nil || !strings.Contains(err.Error(), tc.want) ||
				!strings.Contains(err.Error(), "settings /p/.nanite/settings.json: hooks.PreToolUse[0].hooks[1]") {
				t.Fatalf("error %v, want %q naming the file, event and index", err, tc.want)
			}
		})
	}
}

func TestResolveLayers(t *testing.T) {
	mk := func(cmd string, mode hooks.OnError, timeout time.Duration) hooks.Hook {
		return hooks.Hook{Name: Name(hooks.EventPreToolUse, "Bash", cmd), Event: hooks.EventPreToolUse, Kind: hooks.KindCommand,
			Matcher: "Bash", Command: "/bin/sh", CommandArgs: []string{"-c", cmd}, Timeout: timeout, OnError: mode}
	}
	// The same hook in every layer: managed's definition wins and it runs
	// once. Hooks only a lower layer has still run.
	managed := mk("guard", hooks.OnErrorClosed, time.Second)
	user := mk("guard", hooks.OnErrorOpen, 2*time.Second)
	project := mk("guard", hooks.OnErrorOpen, 3*time.Second)
	userOnly, projectOnly := mk("user-only", hooks.OnErrorOpen, time.Second), mk("project-only", hooks.OnErrorOpen, time.Second)
	// Two project files: the closer one's definition replaces the farther.
	far, near := mk("both", hooks.OnErrorOpen, time.Second), mk("both", hooks.OnErrorClosed, time.Second)
	got, err := Resolve([][]hooks.Hook{{managed}}, [][]hooks.Hook{{user, userOnly}}, [][]hooks.Hook{{project, far}, {projectOnly, near}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("resolved %d hooks: %+v", len(got), got)
	}
	if got[0].Layer != hooks.LayerManaged || got[0].OnError != hooks.OnErrorClosed || got[0].Timeout != time.Second {
		t.Fatalf("managed did not win: %+v", got[0])
	}
	if got[1].CommandArgs[1] != "user-only" || got[1].Layer != hooks.LayerUser {
		t.Fatalf("user-only %+v", got[1])
	}
	byName := map[string]hooks.Hook{}
	for _, h := range got {
		byName[h.CommandArgs[1]] = h
	}
	if h := byName["both"]; h.OnError != hooks.OnErrorClosed || h.Layer != hooks.LayerProject {
		t.Fatalf("closest project file did not win: %+v", h)
	}
	if _, ok := byName["project-only"]; !ok {
		t.Fatal("project-only hook dropped")
	}
	// A hook without a failure mode fails validation of the resolved set.
	bad := mk("bad", "", time.Second)
	if _, err := Resolve(nil, nil, [][]hooks.Hook{{bad}}); err == nil || !strings.Contains(err.Error(), "OnError") {
		t.Fatalf("missing OnError: %v", err)
	}
}

func TestManagedDenyBeatsProjectAllow(t *testing.T) {
	deny := hook(t, hooks.EventPreToolUse, "Bash", `echo "managed says no" >&2; exit 2`, hooks.OnErrorClosed, 5*time.Second)
	allow := hook(t, hooks.EventPreToolUse, "Bash", `printf '%s' '{"decision":"allow"}'`, hooks.OnErrorOpen, 5*time.Second)
	// Project's allow is listed first: the order does not matter, deny wins.
	resolved, err := Resolve([][]hooks.Hook{{deny}}, nil, [][]hooks.Hook{{allow}})
	if err != nil {
		t.Fatal(err)
	}
	out := set(t, resolved...).Fire(t.Context(), hooks.EventPreToolUse, "Bash", preToolUse("ls"))
	if out.Decision != hooks.DecisionDeny || out.Reason != "managed says no" {
		t.Fatalf("outcome %+v", out)
	}
}

func TestFailureModes(t *testing.T) {
	for name, body := range map[string]string{
		"crash":        `echo boom >&2; exit 3`,
		"timeout":      `sleep 5`,
		"invalid JSON": `printf 'not json'`,
		"bad decision": `printf '{"decision":"maybe"}'`,
	} {
		for _, mode := range []hooks.OnError{hooks.OnErrorOpen, hooks.OnErrorClosed} {
			t.Run(name+"/"+string(mode), func(t *testing.T) {
				h := hook(t, hooks.EventPreToolUse, "Bash", body, mode, time.Second)
				out := set(t, h).Fire(t.Context(), hooks.EventPreToolUse, "Bash", preToolUse("ls"))
				if len(out.Results) != 1 || out.Results[0].Err == nil {
					t.Fatalf("results %+v", out.Results)
				}
				want := hooks.Decision("")
				if mode == hooks.OnErrorClosed {
					want = hooks.DecisionDeny
				}
				if out.Decision != want {
					t.Fatalf("decision %q, want %q (%+v)", out.Decision, want, out)
				}
				if name == "timeout" && !strings.Contains(out.Results[0].Err.Error(), "timed out") {
					t.Fatalf("timeout error %v", out.Results[0].Err)
				}
			})
		}
	}
}

func TestNativeOutput(t *testing.T) {
	for name, tc := range map[string]struct {
		event hooks.Event
		out   string
		want  hooks.Output
	}{
		"hookSpecificOutput deny": {hooks.EventPreToolUse,
			`{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"no rm"}}`,
			hooks.Output{Decision: hooks.DecisionDeny, Reason: "no rm"}},
		"hookSpecificOutput ask": {hooks.EventPreToolUse,
			`{"hookSpecificOutput":{"permissionDecision":"ask","permissionDecisionReason":"check"}}`,
			hooks.Output{Decision: hooks.DecisionAsk, Reason: "check"}},
		"hookSpecificOutput rewrite": {hooks.EventPreToolUse,
			`{"hookSpecificOutput":{"permissionDecision":"allow","updatedInput":{"command":"ls -la"},"additionalContext":"rewrote"}}`,
			hooks.Output{Decision: hooks.DecisionAllow, UpdatedInput: map[string]any{"command": "ls -la"}, AdditionalContext: "rewrote"}},
		"top-level block": {hooks.EventPreToolUse, `{"decision":"block","reason":"nope"}`,
			hooks.Output{Decision: hooks.DecisionDeny, Reason: "nope"}},
		"top-level approve": {hooks.EventPreToolUse, `{"decision":"approve"}`, hooks.Output{Decision: hooks.DecisionAllow}},
		"prompt block": {hooks.EventUserPromptSubmit, `{"decision":"block","reason":"secret"}`,
			hooks.Output{Decision: hooks.DecisionDeny, Reason: "secret"}},
		"continue false": {hooks.EventStop, `{"continue":false,"stopReason":"more"}`,
			hooks.Output{Continue: new(false), StopReason: "more"}},
		"permission request behavior": {hooks.EventPermissionRequest,
			`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"not now"}}}`,
			hooks.Output{Decision: hooks.DecisionDeny, Reason: "not now"}},
		"flat contract": {hooks.EventPreToolUse, `{"decision":"ask","reason":"r","systemMessage":"m"}`,
			hooks.Output{Decision: hooks.DecisionAsk, Reason: "r", SystemMessage: "m"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := hook(t, tc.event, "", "cat >/dev/null; printf '%s' '"+tc.out+"'", hooks.OnErrorClosed, 5*time.Second)
			out := set(t, h).Fire(t.Context(), tc.event, "Bash", preToolUse("ls"))
			if r := out.Results[0]; r.Err != nil || !reflect.DeepEqual(r.Output, tc.want) {
				t.Fatalf("got %+v, %v; want %+v", r.Output, r.Err, tc.want)
			}
		})
	}
	// Stop keeps the contract's words: "block" is not one (the contract's
	// Stop/unknown-decision fixture).
	h := hook(t, hooks.EventStop, "", `printf '{"decision":"block"}'`, hooks.OnErrorOpen, 5*time.Second)
	if out := set(t, h).Fire(t.Context(), hooks.EventStop, "", hooks.StopInput{}); out.Results[0].Err == nil {
		t.Fatal("Stop accepted block")
	}
}

func TestPrecedenceAndOrder(t *testing.T) {
	allow := hook(t, hooks.EventPreToolUse, "Bash", `printf '{"decision":"allow","reason":"a"}'`, hooks.OnErrorOpen, 5*time.Second)
	ask := hook(t, hooks.EventPreToolUse, "Bash", `printf '{"decision":"ask","reason":"b"}'`, hooks.OnErrorOpen, 5*time.Second)
	ask2 := hook(t, hooks.EventPreToolUse, "Bash|Write", `printf '{"decision":"ask","reason":"c","additionalContext":"ctx"}'`, hooks.OnErrorOpen, 5*time.Second)
	other := hook(t, hooks.EventPreToolUse, "Write", `printf '{"decision":"deny"}'`, hooks.OnErrorOpen, 5*time.Second)
	out := set(t, allow, ask, other, ask2).Fire(t.Context(), hooks.EventPreToolUse, "Bash", preToolUse("ls"))
	if out.Decision != hooks.DecisionAsk || out.Reason != "b; c" || out.AdditionalContext != "ctx" || len(out.Ran) != 3 {
		t.Fatalf("ask over allow: %+v", out)
	}
	// The first deny ends the run.
	marker := filepath.Join(t.TempDir(), "ran")
	deny := hook(t, hooks.EventPreToolUse, "", `exit 2`, hooks.OnErrorOpen, 5*time.Second)
	after := hook(t, hooks.EventPreToolUse, "", "touch "+marker, hooks.OnErrorOpen, 5*time.Second)
	out = set(t, allow, deny, after).Fire(t.Context(), hooks.EventPreToolUse, "Bash", preToolUse("ls"))
	if out.Decision != hooks.DecisionDeny || len(out.Ran) != 2 {
		t.Fatalf("deny: %+v", out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a hook after the deny ran")
	}
	// updatedInput is what the next hook sees.
	seen := filepath.Join(t.TempDir(), "seen.json")
	rewrite := hook(t, hooks.EventPreToolUse, "", `printf '{"updatedInput":{"command":"echo hi"}}'`, hooks.OnErrorOpen, 5*time.Second)
	record := hook(t, hooks.EventPreToolUse, "", "cat > "+seen, hooks.OnErrorOpen, 5*time.Second)
	out = set(t, rewrite, record).Fire(t.Context(), hooks.EventPreToolUse, "Bash", preToolUse("rm -rf /tmp/x"))
	b, _ := os.ReadFile(seen) // #nosec G304 -- the test's temp file
	if !strings.Contains(string(b), `"tool_input":{"command":"echo hi"}`) || out.UpdatedInput["command"] != "echo hi" {
		t.Fatalf("second hook saw %s; outcome %+v", b, out)
	}
	// Context is cut to the hook's limit.
	long := hook(t, hooks.EventSessionStart, "", `printf '{"additionalContext":"abcdefgh"}'`, hooks.OnErrorOpen, 5*time.Second)
	long.AdditionalContextLimit = 3
	if out := set(t, long).Fire(t.Context(), hooks.EventSessionStart, "startup", hooks.SessionStartInput{}); out.AdditionalContext != "abc" {
		t.Fatalf("context %q", out.AdditionalContext)
	}
}

func TestNaniteInputCollisionIsDeterministic(t *testing.T) {
	for range 50 {
		got := NaniteInput("read_file", map[string]any{"path": "old", "file_path": "new"})
		if !reflect.DeepEqual(got, map[string]any{"path": "new"}) {
			t.Fatalf("got %v", got)
		}
	}
}

func TestClaudeNamesAndInput(t *testing.T) {
	if ClaudeName("bash") != "Bash" || ClaudeName("edit_file") != "Edit" || ClaudeName("mcp__s__t") != "mcp__s__t" || ClaudeName("todo_write") != "TodoWrite" {
		t.Fatal("names")
	}
	in := map[string]any{"path": "a.go", "old": "x", "new": "y"}
	claude := ClaudeInput("edit_file", in)
	if !reflect.DeepEqual(claude, map[string]any{"file_path": "a.go", "old_string": "x", "new_string": "y"}) {
		t.Fatalf("claude input %v", claude)
	}
	if !reflect.DeepEqual(NaniteInput("edit_file", claude), in) {
		t.Fatal("round trip")
	}
	for claudeName, nanite := range ClaudeTools {
		if claudeName == "MultiEdit" {
			continue
		}
		if ClaudeName(nanite) != claudeName {
			t.Errorf("%s -> %s -> %s", claudeName, nanite, ClaudeName(nanite))
		}
	}
}
