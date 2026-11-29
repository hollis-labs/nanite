package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/events"
	"github.com/hollis-labs/nanite/internal/provider/fake"
	"github.com/hollis-labs/nanite/internal/store"
	"github.com/hollis-labs/nanite/internal/toolpolicy"
	"github.com/hollis-labs/nanite/internal/tools"
)

func TestToolPolicyFiltersOffersAndDeniesHallucinations(t *testing.T) {
	p := &watchedProvider{Provider: fake.New(toolResponse("secret"), fake.Text("done"))}
	e, db, id := setupEngine(t, p, "")
	called := false
	if err := e.cfg.Tools.SetGroup("host", tools.Tool{Name: "secret", Description: "secret", InputSchema: []byte(`{"type":"object"}`), ReadOnly: true, Handler: func(context.Context, tools.Call) (tools.Result, error) { called = true; return tools.Result{}, nil }}); err != nil {
		t.Fatal(err)
	}
	policy := toolpolicy.Policy{ID: "ctx-test", Revision: "19", Restricted: true}
	run, err := e.Send(t.Context(), id, Input{Text: "try", Tools: &policy})
	if err != nil {
		t.Fatal(err)
	}
	seen, _ := dispatchWait(t, run)
	if called {
		t.Fatal("forbidden handler ran")
	}
	for _, spec := range p.requests[0].Tools {
		if spec.Name != "ask_user" {
			t.Fatalf("non-floor tool offered: %s", spec.Name)
		}
	}
	if !slices.ContainsFunc(seen, func(ev events.Event) bool {
		d, ok := ev.(events.ToolDenied)
		return ok && d.Name == "secret" && d.PolicyID == "ctx-test" && d.Revision == "19"
	}) {
		t.Fatal("missing ToolDenied")
	}
	history, err := db.History(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range history {
		for _, b := range m.Blocks {
			if strings.Contains(b.Content, "not available in context ctx-test") {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("missing denied tool result")
	}
	raw, version, err := db.LastToolPolicy(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := toolpolicy.Decode(raw, version)
	if err != nil || saved.ID != policy.ID || saved.Allows("secret") {
		t.Fatalf("stored policy %+v %v", saved, err)
	}
}

func TestToolPolicyRecoveryExactAndFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		raw     []byte
		version int
		fail    bool
	}{{"restricted", toolpolicy.Encode(toolpolicy.Policy{ID: "original", Restricted: true}), 1, false}, {"legacy", nil, 0, false}, {"missing", nil, 1, true}, {"corrupt", []byte(`{}`), 1, true}, {"future", toolpolicy.Encode(toolpolicy.Policy{}), 2, true}} {
		t.Run(tc.name, func(t *testing.T) {
			p := &watchedProvider{Provider: fake.New(fake.Text("resumed"))}
			e, db, id := setupEngine(t, p, "")
			now := time.Now().UTC()
			turn := store.Turn{ID: store.NewID(now), UserMessageID: store.NewID(now), ToolPolicy: tc.raw, ToolPolicyVersion: tc.version}
			j, err := db.OpenJournal(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			for _, err := range []error{j.StartTurn(turn, now), j.AppendMessage(store.Message{ID: turn.UserMessageID, TurnID: turn.ID, Role: "user", CreatedAt: now, Blocks: []llmtypes.ContentBlock{{Type: "text", Text: "continue"}}}, nil), j.InterruptTurn(turn.ID, now), j.Close()} {
				if err != nil {
					t.Fatal(err)
				}
			}
			ctx, err := e.TurnContext(t.Context(), Input{Tools: &toolpolicy.Policy{ID: "caller", Restricted: true, Allow: []string{"read_file"}}})
			if err != nil {
				t.Fatal(err)
			}
			run, err := e.Resume(ctx, id)
			if tc.fail {
				if !errors.Is(err, toolpolicy.ErrUnreadable) || run != nil {
					t.Fatalf("did not fail closed: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			dispatchWait(t, run)
			hasRead := slices.ContainsFunc(p.requests[0].Tools, func(s llmtypes.ToolDefinition) bool { return s.Name == "read_file" })
			if hasRead != (tc.name == "legacy") {
				t.Fatalf("resume inherited caller policy or lost original: %v", p.requests[0].Tools)
			}
		})
	}
}

func TestToolPolicyCopiesAndIntersectsContext(t *testing.T) {
	p := toolpolicy.Policy{ID: "parent", Restricted: true, Allow: []string{"read"}}
	in := Input{Tools: &p}
	ctx, err := prepareToolPolicy(t.Context(), &in)
	if err != nil {
		t.Fatal(err)
	}
	p.Allow[0] = "write"
	child := Input{Tools: &toolpolicy.Policy{ID: "child", Restricted: true, Allow: []string{"write"}, Floor: []string{"write"}}}
	ctx, err = prepareToolPolicy(ctx, &child)
	if err != nil {
		t.Fatal(err)
	}
	if policyFrom(ctx).Allows("write") || policyFrom(ctx).Allows("read") {
		t.Fatal("child widened inherited snapshot")
	}
}

func TestToolPolicyDeferredDiscovery(t *testing.T) {
	describe := fake.Response{Events: []llmtypes.StreamEvent{{Type: llmtypes.EventToolUse, ToolUse: &llmtypes.ToolUseBlock{ID: "d", Name: "tool_describe", Input: map[string]any{"name": "blocked"}}}, {Type: llmtypes.EventDone}}}
	p := &watchedProvider{Provider: fake.New(describe, fake.Text("done"))}
	e, db, id := setupEngine(t, p, "")
	for _, name := range []string{"allowed", "blocked"} {
		if err := e.cfg.Tools.SetGroup(name, tools.Tool{Name: name, Deferred: true, Description: name + " private description", ReadOnly: true, InputSchema: []byte(`{"type":"object"}`), Handler: func(context.Context, tools.Call) (tools.Result, error) {
			t.Error("discovery executed tool")
			return tools.Result{}, nil
		}}); err != nil {
			t.Fatal(err)
		}
	}
	sendProfile(t, e, id, Input{Text: "describe", Tools: &toolpolicy.Policy{Restricted: true, Allow: []string{"allowed"}}})
	found := false
	for _, spec := range p.requests[0].Tools {
		if spec.Name == "tool_describe" {
			found = true
			if strings.Contains(spec.Description, "blocked") || !strings.Contains(spec.Description, "allowed") {
				t.Fatal("discovery leaked names")
			}
		}
	}
	if !found {
		t.Fatal("missing synthetic floor")
	}
	h, err := db.History(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	unavailable := false
	for _, m := range h {
		for _, b := range m.Blocks {
			unavailable = unavailable || strings.Contains(b.Content, "Deferred tool unavailable: blocked")
		}
	}
	if !unavailable {
		t.Fatal("describe did not refuse forbidden name")
	}
}

// Two concurrent roots must keep their admitted snapshots even while a caller
// mutates its input and replaces the global host-tool group.
type policyBarrierProvider struct {
	*fake.Provider
	requests chan llmtypes.ChatRequest
	release  chan struct{}
}

func (p *policyBarrierProvider) StreamChat(ctx context.Context, req llmtypes.ChatRequest) (<-chan llmtypes.StreamEvent, error) {
	p.requests <- req
	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return p.Provider.StreamChat(ctx, req)
}
func TestToolPolicyConcurrentSnapshotsAndToolReplacement(t *testing.T) {
	p := &policyBarrierProvider{Provider: fake.New(fake.Text("done"), fake.Text("done")), requests: make(chan llmtypes.ChatRequest, 2), release: make(chan struct{})}
	e, db, id := setupEngine(t, p, "")
	for _, name := range []string{"alpha", "beta"} {
		if err := e.cfg.Tools.SetGroup(name, tools.Tool{Name: name, ReadOnly: true, InputSchema: []byte(`{"type":"object"}`), Handler: func(context.Context, tools.Call) (tools.Result, error) { return tools.Result{}, nil }}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	other := store.NewID(now)
	if err := db.CreateConversation(t.Context(), store.Conversation{ID: other, Role: "chat", Status: "active", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	a := toolpolicy.Policy{Restricted: true, Allow: []string{"alpha"}}
	b := toolpolicy.Policy{Restricted: true, Allow: []string{"beta"}}
	first, err := e.Send(t.Context(), id, Input{Text: "one", Tools: &a})
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.Send(t.Context(), other, Input{Text: "two", Tools: &b})
	if err != nil {
		t.Fatal(err)
	}
	one, two := <-p.requests, <-p.requests
	a.Allow[0] = "beta"
	b.Allow[0] = "alpha"
	if err := e.cfg.Tools.SetGroup("alpha"); err != nil {
		t.Fatal(err)
	}
	close(p.release)
	dispatchWait(t, first)
	dispatchWait(t, second)
	allowed := func(req llmtypes.ChatRequest) string {
		var out string
		for _, s := range req.Tools {
			if s.Name != "ask_user" {
				out += s.Name
			}
		}
		return out
	}
	names := []string{allowed(one), allowed(two)}
	slices.Sort(names)
	if !slices.Equal(names, []string{"alpha", "beta"}) {
		t.Fatalf("concurrent policies leaked: %v", names)
	}
}
