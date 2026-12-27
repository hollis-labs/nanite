package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/agent"
	"github.com/hollis-labs/nanite/internal/provider/fake"
)

const steerResumeText = "steer: fold me on resume"

// recordingProvider is a fake provider that keeps each request.
type recordingProvider struct {
	*fake.Provider
	mu   sync.Mutex
	reqs []llmtypes.ChatRequest
}

func (p *recordingProvider) StreamChat(ctx context.Context, req llmtypes.ChatRequest) (<-chan llmtypes.StreamEvent, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	return p.Provider.StreamChat(ctx, req)
}

// A steer the turn accepted is pending when the process is SIGKILLed in a
// tool call; Conversation.Resume, continuing that same turn (same ID),
// folds it exactly once into the model request and the history, and
// nothing is left pending (review D9b, 34297).
func TestResumeFoldsTheInterruptedTurnsSteer(t *testing.T) {
	const env = "NANITE_STEER_RESUME_FIXTURE_DIR"
	if dir := os.Getenv(env); dir != "" {
		steerDuringTool(t, dir)
		return
	}
	dir := t.TempDir()
	for name, body := range map[string]string{
		"agent.md":  "---\nschema_version: \"2\"\ndefinition_id: def:steer-resume\nrevision: \"1\"\nname: steer-resume\ndescription: Fixture.\nbehavior:\n  purpose: Test.\nrequirements: {}\nharness_profile:\n  permissions:\n    profile: default\ncontinuity:\n  mode: ephemeral\n---\nFixture.\n",
		"host.yaml": "kind: embedded\nlifetime: application\napplication_id: steer-resume\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestResumeFoldsTheInterruptedTurnsSteer$") // #nosec G204 G702 -- the current test binary with fixed flags.
	cmd.Env = append(os.Environ(), env+"="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	for {
		if _, err := os.Stat(filepath.Join(dir, "steered")); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("the child never steered its turn")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	var exited *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exited) {
		t.Fatalf("kill wait: %v", err)
	}

	model := &recordingProvider{Provider: fake.New(fake.Text("resumed"))}
	a, err := agent.Open(ctx, agent.Options{Dir: dir, Provider: model, GlobalSkillsDir: "-"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	c, err := a.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	interrupted := c.Interrupted()
	if interrupted == nil {
		t.Fatal("no interrupted turn")
	}
	if pending, err := c.PendingInput(ctx); err != nil || len(pending) != 1 || pending[0].TurnID != interrupted.ID {
		t.Fatalf("before resume, pending %+v, %v; want the steer, bound to the interrupted turn", pending, err)
	}
	run, err := c.Resume(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Wait(); err != nil || run.ID() != interrupted.ID {
		t.Fatalf("resume: %v (run %s, turn %s)", err, run.ID(), interrupted.ID)
	}
	model.mu.Lock()
	reqs := model.reqs
	model.mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("%d model requests, want 1", len(reqs))
	}
	raw, _ := json.Marshal(reqs[0].Messages)
	if n := strings.Count(string(raw), steerResumeText); n != 1 {
		t.Errorf("the resumed request carries the steer %d times, want once: %s", n, raw)
	}
	if pending, _ := c.PendingInput(ctx); len(pending) != 0 {
		t.Errorf("still pending after resume: %+v", pending)
	}
	history, err := c.History(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var folded int
	for _, m := range history {
		for _, b := range m.Blocks {
			if b.Text == steerResumeText {
				folded++
				if b.Name != agent.RecoveredInputBlock {
					t.Errorf("the folded steer is not marked recovered: %+v", b)
				}
			}
		}
	}
	if folded != 1 {
		t.Errorf("history holds the steer %d times, want once", folded)
	}
}

// steerDuringTool runs a turn whose tool blocks, injects a steer while it
// does, and marks dir/steered once Inject returned (the steer is durable).
func steerDuringTool(t *testing.T, dir string) {
	t.Helper()
	response := fake.Response{Events: []llmtypes.StreamEvent{
		{Type: llmtypes.EventToolUse, ToolUse: &llmtypes.ToolUseBlock{ID: "call-steer", Name: "blocking_tool"}},
		{Type: llmtypes.EventDone},
	}}
	a, err := agent.Open(t.Context(), agent.Options{Dir: dir, Provider: fake.New(response), GlobalSkillsDir: "-"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	inTool := make(chan struct{})
	if err := a.Tools().SetGroup("fixture", agent.Tool{Name: "blocking_tool", InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(ctx context.Context, _ agent.ToolCall) (agent.ToolResult, error) {
			close(inTool)
			<-ctx.Done()
			return agent.ToolResult{}, ctx.Err()
		},
	}); err != nil {
		t.Fatal(err)
	}
	c, err := a.NewConversation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	run, err := c.Send(t.Context(), agent.Input{Text: "use the tool"})
	if err != nil {
		t.Fatal(err)
	}
	<-inTool
	if err := run.Inject(steerResumeText); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "steered"), nil, 0o600); err != nil { // #nosec G703 -- the test's temporary directory.
		t.Fatal(err)
	}
	_, _ = run.Wait()
}
