package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	hooks "github.com/hollis-labs/libs/harness/core/interception/hooks"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/hookengine"
	"github.com/hollis-labs/nanite/internal/provider/fake"
)

// hookSet is a set of command hooks, one per event, each a script in a temp
// dir, failing closed.
func hookSet(t *testing.T, scripts map[hooks.Event]string) *hookengine.Set {
	t.Helper()
	var hs []hooks.Hook
	for event, body := range scripts {
		p := filepath.Join(t.TempDir(), "hook.sh")
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { // #nosec G306 -- an executable hook script in the test's temp dir
			t.Fatal(err)
		}
		hs = append(hs, hooks.Hook{Name: hookengine.Name(event, "", p), Event: event, Kind: hooks.KindCommand, Command: "/bin/sh",
			CommandArgs: []string{"-c", p}, Timeout: 10 * time.Second, OnError: hooks.OnErrorClosed, AdditionalContextLimit: hookengine.ContextLimit})
	}
	s, err := hookengine.New(hs, t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestHooksSubagentStartAndStop(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	p := &routedProvider{
		root: fake.New(subtaskCall("worker", "child work", false), fake.Text("parent done")),
		// The child ends a step without calling return_result; its
		// SubagentStop hook sends it back once, and it returns.
		children: map[string]*fake.Provider{"child work": fake.New(fake.Text("thinking"), returnCall("ok", "child done"))},
	}
	e, db, id := setupEngine(t, p, "")
	e.cfg.Hooks = hookSet(t, map[hooks.Event]string{
		hooks.EventSubagentStart: `cat >> ` + seen + `; echo >> ` + seen + `; printf '{"additionalContext":"SUB-CTX"}'`,
		hooks.EventSubagentStop:  `in=$(cat); echo "$in" >> ` + seen + `; case "$in" in *'"stop_hook_active":true'*) ;; *) printf '{"continue":false,"stopReason":"RETURN-IT"}' ;; esac`,
	})
	run, err := e.Send(t.Context(), id, Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}
	child := childOf(t, db, id)
	p.mu.Lock()
	reqs, _ := json.Marshal(p.requests["child work"])
	p.mu.Unlock()
	if !strings.Contains(string(reqs), "SUB-CTX") || !strings.Contains(string(reqs), "RETURN-IT") {
		t.Fatalf("the child was not given the hooks' context: %s", reqs)
	}
	b, _ := os.ReadFile(seen) // #nosec G304 -- the test's temp file
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"hook_event_name":"SubagentStart"`) || !strings.Contains(lines[0], `"agent_id":"`+child.ID+`"`) ||
		!strings.Contains(lines[0], `"agent_type":"worker"`) || !strings.Contains(lines[0], `"session_id":"`+id+`"`) ||
		!strings.Contains(lines[1], `"hook_event_name":"SubagentStop"`) || !strings.Contains(lines[1], `"last_assistant_message":"thinking"`) {
		t.Fatalf("hook inputs:\n%s", b)
	}
}

// summaryWatch records the summary requests.
type summaryWatch struct {
	*watchedProvider
	mu        sync.Mutex
	summaries []llmtypes.ChatRequest
}

func (p *summaryWatch) Complete(ctx context.Context, req llmtypes.ChatRequest) (string, error) {
	p.mu.Lock()
	p.summaries = append(p.summaries, req)
	p.mu.Unlock()
	return p.watchedProvider.Complete(ctx, req)
}

func TestHooksAroundCompaction(t *testing.T) {
	p := &summaryWatch{watchedProvider: overflowThen(fake.Text("after compaction"))}
	e, db, id := setupEngine(t, p, "")
	seedLongHistory(t, db, id)
	e.cfg.Hooks = hookSet(t, map[hooks.Event]string{
		hooks.EventPreCompact:  `case "$(cat)" in *'"trigger":"auto"'*) printf '{"additionalContext":"PRE-CTX"}' ;; esac`,
		hooks.EventPostCompact: `printf '{"additionalContext":"POST-CTX"}'`,
	})
	run, err := e.Send(t.Context(), id, Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(compactionEvents(t, run), "; "); got != "started; done shrank=true" {
		t.Fatalf("compaction events: %q", got)
	}
	summaries, _ := json.Marshal(p.summaries)
	if !strings.Contains(string(summaries), "PRE-CTX") {
		t.Fatalf("the summary prompt lacks the PreCompact context: %s", summaries)
	}
	last, _ := json.Marshal(p.requests[len(p.requests)-1].Messages)
	if !strings.Contains(string(last), "POST-CTX") {
		t.Fatalf("the request after compaction lacks the PostCompact context: %s", last)
	}
}

func TestHooksSessionEndOnClose(t *testing.T) {
	ended := filepath.Join(t.TempDir(), "ended")
	e, _, id := setupEngine(t, fake.New(fake.Text("hi")), "")
	e.cfg.Hooks = hookSet(t, map[hooks.Event]string{
		hooks.EventSessionStart: `cat >/dev/null`,
		hooks.EventSessionEnd:   `cat > ` + ended,
	})
	run, err := e.Send(t.Context(), id, Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ended); err == nil {
		t.Fatal("SessionEnd before Close")
	}
	e.Close()
	b, err := os.ReadFile(ended) // #nosec G304 -- the test's temp file
	if err != nil || !strings.Contains(string(b), `"session_id":"`+id+`"`) || !strings.Contains(string(b), `"hook_event_name":"SessionEnd"`) {
		t.Fatalf("SessionEnd input %s %v", b, err)
	}
}
