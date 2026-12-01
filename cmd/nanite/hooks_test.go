package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// The hooks end to end: `nanite -p` with a scripted model (a local
// OpenAI-compatible stub, no provider, no key) whose turn calls bash, and
// hooks in --settings that are tiny scripts in t.TempDir.

// hookRun is one scripted run's model requests, as JSON bodies.
type hookRun struct {
	mu     sync.Mutex
	bodies []string
}

func (h *hookRun) all() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.bodies, "\n")
}

// hookAgent is scriptedAgent that also keeps every request body, so a test
// can see what the model was told.
func hookAgent(t *testing.T, steps ...step) (string, *hookRun) {
	t.Helper()
	dir := scriptedAgent(t, nil)
	run := &hookRun{}
	var n atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		run.mu.Lock()
		run.bodies = append(run.bodies, string(body))
		run.mu.Unlock()
		k := int(n.Add(1)) - 1
		s := step{text: "fin"}
		if k < len(steps) {
			s = steps[k]
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(delta any, finish string) {
			fin := "null"
			if finish != "" {
				fin = `"` + finish + `"`
			}
			d, _ := json.Marshal(delta)
			_, _ = fmt.Fprintf(w, `data: {"id":"f","object":"chat.completion.chunk","created":1,"model":"test-model","choices":[{"index":0,"delta":%s,"finish_reason":%s}]}`+"\n\n", d, fin)
		}
		if s.tool != "" {
			send(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": fmt.Sprintf("call_%d", k), "type": "function",
				"function": map[string]any{"name": s.tool, "arguments": s.args}}}}, "")
			send(map[string]any{}, "tool_calls")
		} else {
			send(map[string]any{"content": s.text}, "")
			send(map[string]any{}, "stop")
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	t.Setenv("NANITE_GATEWAY_URL", server.URL+"/v1")
	return dir, run
}

// hookScript writes an executable hook script and returns its path.
func hookScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { // #nosec G306 -- an executable hook script in the test's temp dir
		t.Fatal(err)
	}
	return p
}

// hookSettings is a --settings value with one PreToolUse hook on Bash, and
// the given permissions.
func hookSettings(command, onError, permissions string) string {
	entry := map[string]any{"type": "command", "command": command, "timeout": 10}
	if onError != "" {
		entry["onError"] = onError
	}
	s := map[string]any{"hooks": map[string]any{"PreToolUse": []any{map[string]any{"matcher": "Bash", "hooks": []any{entry}}}}}
	if permissions != "" {
		s["permissions"] = json.RawMessage(permissions)
	}
	b, _ := json.Marshal(s)
	return string(b)
}

// bashTouch is a model step that runs `touch <marker>` with the bash tool.
func bashTouch(marker string) step {
	args, _ := json.Marshal(map[string]string{"command": "touch " + marker})
	return step{tool: "bash", args: string(args)}
}

// traces reads the agent's trace records.
func traces(t *testing.T, dir string) []map[string]any {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, ".nanite", "traces", "*.jsonl"))
	var out []map[string]any
	for _, f := range files {
		b, err := os.ReadFile(f) // #nosec G304 -- the test's agent directory
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatal(err)
			}
			out = append(out, m)
		}
	}
	return out
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func TestHookBlockingPreToolUseStopsTheCall(t *testing.T) {
	work := t.TempDir()
	marker := filepath.Join(work, "marker")
	dir, run := hookAgent(t, bashTouch(marker), step{text: "done"})
	seen := filepath.Join(t.TempDir(), "input.json")
	hook := hookScript(t, "cat > "+seen+"\necho 'touching is not allowed here' >&2\nexit 2")
	// The rules allow Bash: only the hook stands in the way.
	out, err := runRoot(t, dir, "", "-p", "go", "--output-format", "json", "--add-dir", work,
		"--settings", hookSettings(hook, "closed", `{"allow":["Bash"]}`))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if exists(marker) {
		t.Fatal("the hook denied the call but the tool ran")
	}
	if !strings.Contains(run.all(), "denied by hook: touching is not allowed here") {
		t.Fatalf("the model was not told the hook's reason:\n%s", run.all())
	}
	// The hook got Claude's names: tool_name Bash, tool_input.command.
	var in map[string]any
	b, _ := os.ReadFile(seen) // #nosec G304 -- the test's temp file
	if err := json.Unmarshal(b, &in); err != nil || in["hook_event_name"] != "PreToolUse" || in["tool_name"] != "Bash" ||
		in["tool_input"].(map[string]any)["command"] != "touch "+marker || in["tool_use_id"] != "call_0" || in["session_id"] == "" || in["cwd"] == "" {
		t.Fatalf("hook input %s (%v)", b, err)
	}
	recs := traces(t, dir)
	if len(recs) != 1 {
		t.Fatalf("%d trace records", len(recs))
	}
	ran, _ := recs[0]["hooks_run"].([]any)
	if len(ran) != 1 || !strings.HasPrefix(ran[0].(string), "PreToolUse/Bash#") {
		t.Fatalf("hooks_run %v", recs[0]["hooks_run"])
	}
	calls, _ := recs[0]["tool_calls"].([]any)
	if len(calls) != 1 || calls[0].(map[string]any)["permission"] != "deny" || calls[0].(map[string]any)["error_kind"] != "denied" {
		t.Fatalf("tool_calls %v", calls)
	}
}

func TestHookTraceWithoutHooksIsNull(t *testing.T) {
	dir, _ := hookAgent(t, step{text: "done"})
	if _, err := runRoot(t, dir, "", "-p", "go"); err != nil {
		t.Fatal(err)
	}
	recs := traces(t, dir)
	if len(recs) != 1 || recs[0]["hooks_run"] != nil {
		t.Fatalf("hooks_run without hooks: %v", recs)
	}
	// Hooks configured but none for this turn's events: [].
	dir, _ = hookAgent(t, step{text: "done"})
	if _, err := runRoot(t, dir, "", "-p", "go", "--settings", hookSettings("true", "open", "")); err != nil {
		t.Fatal(err)
	}
	recs = traces(t, dir)
	if ran, ok := recs[0]["hooks_run"].([]any); !ok || len(ran) != 0 {
		t.Fatalf("hooks_run with hooks that did not run: %v", recs[0]["hooks_run"])
	}
}

func TestHookAllowRunsTheTool(t *testing.T) {
	// Without a gate -p denies an ask; bash asks in the default mode. The
	// hook's allow answers that ask.
	work := t.TempDir()
	marker := filepath.Join(work, "marker")
	dir, _ := hookAgent(t, bashTouch(marker), step{text: "done"})
	hook := hookScript(t, `printf '%s' '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","permissionDecisionReason":"harmless"}}'`)
	if out, err := runRoot(t, dir, "", "-p", "go", "--add-dir", work, "--settings", hookSettings(hook, "closed", "")); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !exists(marker) {
		t.Fatal("the hook allowed the call but the tool did not run")
	}
	// The same call without the hook is an unanswered ask: denied.
	marker2 := filepath.Join(work, "marker2")
	dir, _ = hookAgent(t, bashTouch(marker2), step{text: "done"})
	if _, err := runRoot(t, dir, "", "-p", "go", "--add-dir", work); err != nil {
		t.Fatal(err)
	}
	if exists(marker2) {
		t.Fatal("bash ran unasked without the hook")
	}
}

func TestHookAllowDoesNotOverrideASettingsDeny(t *testing.T) {
	work := t.TempDir()
	marker := filepath.Join(work, "marker")
	dir, run := hookAgent(t, bashTouch(marker), step{text: "done"})
	hook := hookScript(t, `printf '{"decision":"allow"}'`)
	if _, err := runRoot(t, dir, "", "-p", "go", "--add-dir", work, "--settings", hookSettings(hook, "closed", `{"deny":["Bash"]}`)); err != nil {
		t.Fatal(err)
	}
	if exists(marker) || !strings.Contains(run.all(), "permission denied") {
		t.Fatalf("a hook allow overrode a settings deny:\n%s", run.all())
	}
}

func TestHookDenyHoldsInYoloMode(t *testing.T) {
	work := t.TempDir()
	marker := filepath.Join(work, "marker")
	dir, _ := hookAgent(t, bashTouch(marker), step{text: "done"})
	hook := hookScript(t, "exit 2")
	if _, err := runRoot(t, dir, "", "-p", "go", "--dangerously-skip-permissions", "--add-dir", work,
		"--settings", hookSettings(hook, "closed", "")); err != nil {
		t.Fatal(err)
	}
	if exists(marker) {
		t.Fatal("yolo mode skipped a PreToolUse deny")
	}
}

func TestHookAskGoesToTheApprover(t *testing.T) {
	hook := hookScript(t, `printf '%s' '{"hookSpecificOutput":{"permissionDecision":"ask","permissionDecisionReason":"a person should look"}}'`)
	for _, tc := range []struct {
		name, approver string
		args           []string
		ran            bool
	}{
		// The rules allow Bash and the mode is yolo: still the approver is asked.
		{"approver allows", "allow", []string{"--dangerously-skip-permissions"}, true},
		{"approver denies", "deny", []string{"--dangerously-skip-permissions"}, false},
		// No approver: an ask is denied, as any unanswered ask in -p.
		{"no approver", "", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			marker := filepath.Join(work, "marker")
			dir, run := hookAgent(t, bashTouch(marker), step{text: "done"})
			args := append([]string{"-p", "go", "--add-dir", work, "--settings", hookSettings(hook, "closed", `{"allow":["Bash"]}`)}, tc.args...)
			log := filepath.Join(t.TempDir(), "calls.log")
			if tc.approver != "" {
				args = append(args, "--mcp-config", mcpFile(t, tc.approver, log), "--permission-prompt-tool", "mcp__exo_runner__approve")
			}
			if out, err := runRoot(t, dir, "", args...); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if exists(marker) != tc.ran {
				t.Fatalf("tool ran = %v, want %v\n%s", exists(marker), tc.ran, run.all())
			}
			if tc.approver != "" {
				calls, _ := os.ReadFile(log) // #nosec G304 -- the test's own temp file
				if !strings.Contains(string(calls), `"tool_name":"bash"`) {
					t.Fatalf("the approver was not asked: %q", calls)
				}
			}
		})
	}
}

func TestHookUpdatedInputRewritesTheCall(t *testing.T) {
	work := t.TempDir()
	asked, rewritten := filepath.Join(work, "asked"), filepath.Join(work, "rewritten")
	dir, _ := hookAgent(t, bashTouch(asked), step{text: "done"})
	reply, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PreToolUse", "permissionDecision": "allow",
		"updatedInput": map[string]any{"command": "touch " + rewritten}}})
	hook := hookScript(t, "printf '%s' '"+string(reply)+"'")
	if out, err := runRoot(t, dir, "", "-p", "go", "--add-dir", work, "--settings", hookSettings(hook, "closed", "")); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if exists(asked) || !exists(rewritten) {
		t.Fatalf("asked ran %v, rewritten ran %v", exists(asked), exists(rewritten))
	}
}

func TestHookFailureModes(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"crash", "echo boom >&2; exit 7"},
		{"timeout", "sleep 30"},
		{"invalid JSON", "printf 'not json'"},
	} {
		for _, mode := range []string{"open", "closed"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				work := t.TempDir()
				marker := filepath.Join(work, "marker")
				dir, run := hookAgent(t, bashTouch(marker), step{text: "done"})
				s := map[string]any{"permissions": map[string]any{"allow": []string{"Bash"}}, "hooks": map[string]any{"PreToolUse": []any{map[string]any{
					"matcher": "Bash", "hooks": []any{map[string]any{"type": "command", "command": hookScript(t, tc.body), "timeout": 1, "onError": mode}}}}}}
				b, _ := json.Marshal(s)
				if out, err := runRoot(t, dir, "", "-p", "go", "--add-dir", work, "--settings", string(b)); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				// open: the failure is ignored and the rules (allow) decide; closed: denied.
				if want := mode == "open"; exists(marker) != want {
					t.Fatalf("tool ran = %v, want %v\n%s", exists(marker), want, run.all())
				}
				if mode == "closed" && !strings.Contains(run.all(), "fails closed") {
					t.Fatalf("the model was not told:\n%s", run.all())
				}
			})
		}
	}
}

func TestHookConfigErrorsRefuseToStart(t *testing.T) {
	dir, run := hookAgent(t, step{text: "done"})
	for _, tc := range []struct{ settings, want string }{
		{hookSettings("true", "", ""), `settings (inline): hooks.PreToolUse[0].hooks[0]: "onError" is required`},
		{`{"hooks":{"Stop":[{"hooks":[{"type":"http","url":"http://127.0.0.1:1","onError":"open"}]}]}}`, `hooks.Stop[0].hooks[0]: type "http" is not supported`},
	} {
		_, err := runRoot(t, dir, "", "-p", "go", "--settings", tc.settings)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("error %v, want %q", err, tc.want)
		}
	}
	if run.all() != "" {
		t.Fatal("the model was called despite the config error")
	}
}

func TestHookLayersManagedWins(t *testing.T) {
	// Managed denies Bash; the project (--settings) allows it with a hook
	// and a rule. Managed wins: deny beats allow.
	work := t.TempDir()
	marker := filepath.Join(work, "marker")
	dir, _ := hookAgent(t, bashTouch(marker), step{text: "done"})
	deny := hookScript(t, "echo 'managed policy' >&2; exit 2")
	managed := filepath.Join(t.TempDir(), "managed-settings.json")
	if err := os.WriteFile(managed, []byte(hookSettings(deny, "closed", "")), 0o600); err != nil {
		t.Fatal(err)
	}
	old := managedSettings
	managedSettings = managed
	t.Cleanup(func() { managedSettings = old })
	allow := hookScript(t, `printf '{"decision":"allow"}'`)
	if _, err := runRoot(t, dir, "", "-p", "go", "--add-dir", work, "--settings", hookSettings(allow, "open", `{"allow":["Bash"]}`)); err != nil {
		t.Fatal(err)
	}
	if exists(marker) {
		t.Fatal("a project allow overrode a managed deny")
	}
	// The same hook in managed and project: managed's definition (closed)
	// is the one that runs, once.
	crash := hookScript(t, "exit 9")
	if err := os.WriteFile(managed, []byte(hookSettings(crash, "closed", "")), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, _ = hookAgent(t, bashTouch(marker), step{text: "done"})
	if _, err := runRoot(t, dir, "", "-p", "go", "--add-dir", work, "--settings", hookSettings(crash, "open", `{"allow":["Bash"]}`)); err != nil {
		t.Fatal(err)
	}
	if exists(marker) {
		t.Fatal("the project's open definition won over the managed closed one")
	}
	recs := traces(t, dir)
	if ran, _ := recs[0]["hooks_run"].([]any); len(ran) != 1 {
		t.Fatalf("hooks_run %v", recs[0]["hooks_run"])
	}
}

// eventSettings is --settings with one hook per event, each a script.
func eventSettings(t *testing.T, scripts map[string]string) string {
	t.Helper()
	all := map[string]any{}
	for event, body := range scripts {
		all[event] = []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": hookScript(t, body), "onError": "closed"}}}}
	}
	b, _ := json.Marshal(map[string]any{"hooks": all})
	return string(b)
}

func TestHookTurnEvents(t *testing.T) {
	work := t.TempDir()
	ended := filepath.Join(work, "session-ended")
	dir, run := hookAgent(t, step{tool: "bash", args: `{"command":"echo hi"}`}, step{text: "first"}, step{text: "second"})
	settings := eventSettings(t, map[string]string{
		"SessionStart":     `printf '{"additionalContext":"SS-CTX"}'`,
		"UserPromptSubmit": `printf '{"additionalContext":"UPS-CTX"}'`,
		"PostToolUse":      `printf '{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"POST-CTX"}}'`,
		// The first stop is sent back once; the second (stop_hook_active) is let through.
		"Stop":       `case "$(cat)" in *'"stop_hook_active":true'*) ;; *) printf '{"continue":false,"stopReason":"KEEP-GOING"}' ;; esac`,
		"SessionEnd": "cat > " + ended,
		// Bash asks in the default mode; the PermissionRequest hook answers.
		"PermissionRequest": `printf '{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}'`,
	})
	out, err := runRoot(t, dir, "", "-p", "go", "--output-format", "json", "--add-dir", work, "--settings", settings)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	bodies := run.all()
	for _, want := range []string{"SS-CTX", "UPS-CTX", "POST-CTX", "KEEP-GOING", `hi\n`} {
		if !strings.Contains(bodies, want) {
			t.Errorf("the model was not sent %q", want)
		}
	}
	if !strings.Contains(out, `"result":"firstsecond"`) && !strings.Contains(out, "second") {
		t.Errorf("the Stop hook did not keep the turn going: %s", out)
	}
	b, err := os.ReadFile(ended) // #nosec G304 -- the test's temp file
	if err != nil || !strings.Contains(string(b), `"hook_event_name":"SessionEnd"`) {
		t.Errorf("SessionEnd: %s %v", b, err)
	}
	recs := traces(t, dir)
	var ran []string
	for _, r := range recs {
		for _, h := range r["hooks_run"].([]any) {
			ran = append(ran, strings.SplitN(h.(string), "/", 2)[0])
		}
	}
	if got := strings.Join(ran, ","); got != "SessionStart,UserPromptSubmit,PermissionRequest,PostToolUse,Stop,Stop" {
		t.Errorf("hooks_run %s", got)
	}
}

func TestHookUserPromptSubmitDenyRefusesTheTurn(t *testing.T) {
	dir, run := hookAgent(t, step{text: "never"})
	settings := eventSettings(t, map[string]string{"UserPromptSubmit": `printf '{"decision":"block","reason":"no secrets in prompts"}'`})
	_, err := runRoot(t, dir, "", "-p", "my key is 123", "--settings", settings)
	if err == nil || !strings.Contains(err.Error(), "no secrets in prompts") {
		t.Fatalf("error %v", err)
	}
	if run.all() != "" {
		t.Fatal("the prompt reached the model")
	}
}

func TestHookPermissionRequestCannotAnswerAHookAsk(t *testing.T) {
	work := t.TempDir()
	marker := filepath.Join(work, "marker")
	dir, _ := hookAgent(t, bashTouch(marker), step{text: "done"})
	settings := eventSettings(t, map[string]string{
		"PreToolUse":        `printf '{"decision":"ask","reason":"look"}'`,
		"PermissionRequest": `printf '{"decision":"allow"}'`,
	})
	if _, err := runRoot(t, dir, "", "-p", "go", "--add-dir", work, "--settings", settings); err != nil {
		t.Fatal(err)
	}
	if exists(marker) {
		t.Fatal("a PermissionRequest hook auto-allowed a hook's ask")
	}
}
