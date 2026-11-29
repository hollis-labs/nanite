package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/provider/fake"
	"github.com/hollis-labs/nanite/internal/store"
	"github.com/hollis-labs/nanite/internal/subagent"
	"github.com/hollis-labs/nanite/internal/toolpolicy"
	"github.com/hollis-labs/nanite/internal/tools"
)

func TestToolPolicyDispatchAndBackgroundKeepSpawnBoundary(t *testing.T) {
	for _, background := range []bool{false, true} {
		t.Run(map[bool]string{false: "foreground", true: "background"}[background], func(t *testing.T) {
			p := &routedProvider{root: fake.New(fake.Text("root"), fake.Text("loosened")), children: map[string]*fake.Provider{"work": fake.New(toolResponse("forbidden"), returnCall("ok", map[string]any{"answer": "done"}))}}
			e, db, id := setupEngine(t, p, "")
			called := false
			if err := e.cfg.Tools.SetGroup("forbidden", tools.Tool{Name: "forbidden", Description: "forbidden", ReadOnly: true, InputSchema: []byte(`{"type":"object"}`), Handler: func(context.Context, tools.Call) (tools.Result, error) { called = true; return tools.Result{}, nil }}); err != nil {
				t.Fatal(err)
			}
			policy := toolpolicy.Policy{ID: "spawn", Revision: "1", Restricted: true, Allow: []string{"subtask", "background_status"}}
			sendProfile(t, e, id, Input{Text: "root", Tools: &policy})
			start := researchStart("work")
			start.Background = background
			run, err := e.Dispatch(t.Context(), id, []subagent.Request{start})
			if err != nil {
				t.Fatal(err)
			}
			_, result := dispatchWait(t, run)
			if len(result.Dispatched) != 1 || result.Dispatched[0].IsError {
				t.Fatalf("dispatch %+v", result)
			}
			if background {
				select {
				case <-e.Notices():
				case <-time.After(5 * time.Second):
					t.Fatal("background did not finish")
				}
			}
			if called {
				t.Fatal("child widened parent")
			}
			child := childOf(t, db, id)
			raw, v, err := db.LastToolPolicy(t.Context(), child.ID)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := toolpolicy.Decode(raw, v)
			if err != nil || saved.ID != "spawn" || saved.Allows("forbidden") {
				t.Fatalf("child policy %+v %v", saved, err)
			}
			if background {
				job, jobErr := db.Job(t.Context(), id, subtaskJobKind, child.ID)
				if jobErr != nil {
					t.Fatal(jobErr)
				}
				var spawn struct{ ToolPolicy json.RawMessage }
				if err := json.Unmarshal([]byte(job.Spec), &spawn); err != nil {
					t.Fatal(err)
				}
				persisted, err := toolpolicy.Decode(spawn.ToolPolicy, 1)
				if err != nil || persisted.ID != "spawn" || persisted.Allows("forbidden") {
					t.Fatalf("job policy %+v %v", persisted, err)
				}
			}
			sendProfile(t, e, id, Input{Text: "loosen root"})
			p.children["work"] = fake.New(fake.Text("again"))
			fresh, scopeErr := e.TurnContext(t.Context(), Input{Tools: &toolpolicy.Policy{}})
			if scopeErr != nil {
				t.Fatal(scopeErr)
			}
			if err := e.Record(fresh, child.ID, "host exchange", "handled"); err != nil {
				t.Fatal(err)
			}
			childRun, childErr := e.Send(fresh, child.ID, Input{Text: "work", Tools: &toolpolicy.Policy{}})
			if childErr != nil {
				t.Fatal(childErr)
			}
			dispatchWait(t, childRun)
			raw, v, err = db.LastToolPolicy(t.Context(), child.ID)
			if err != nil {
				t.Fatal(err)
			}
			inherited, err := toolpolicy.Decode(raw, v)
			if err != nil || inherited.Allows("forbidden") {
				t.Fatal("owner change widened existing child")
			}
		})
	}
}

func TestToolPolicyDispatchRefusesRestrictedSubtasks(t *testing.T) {
	e, _, id := setupEngine(t, fake.New(fake.Text("done")), "")
	sendProfile(t, e, id, Input{Text: "root", Tools: &toolpolicy.Policy{Restricted: true}})
	if r, err := e.Dispatch(t.Context(), id, []subagent.Request{researchStart("work")}); err == nil || r != nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("dispatch bypass: %v", err)
	}
}

func TestToolPolicyUnadmittedChildRefusesAfterParentLoosens(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain-context", true: "unrestricted-context"}[explicit], func(t *testing.T) {
			e, db, id := setupEngine(t, fake.New(fake.Text("restricted"), fake.Text("loosened")), "")
			sendProfile(t, e, id, Input{Text: "root", Tools: &toolpolicy.Policy{ID: "original", Restricted: true}})
			now := time.Now().UTC()
			child := store.Conversation{ID: store.NewID(now), ParentID: id, Role: "research", Status: "active", CreatedAt: now, UpdatedAt: now}
			if err := db.CreateConversation(t.Context(), child); err != nil {
				t.Fatal(err)
			}
			// Simulate a crash after child creation, before its first journal,
			// followed by the owner loosening the parent's policy.
			sendProfile(t, e, id, Input{Text: "loosen"})
			ctx := t.Context()
			if explicit {
				var err error
				ctx, err = e.TurnContext(ctx, Input{Tools: &toolpolicy.Policy{}})
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := e.Record(ctx, child.ID, "host exchange", "handled"); !errors.Is(err, toolpolicy.ErrUnreadable) {
				t.Fatalf("unadmitted child accepted a host exchange: %v", err)
			}
			run, err := e.Send(ctx, child.ID, Input{Text: "reopen", Tools: &toolpolicy.Policy{}})
			if run != nil {
				run.Cancel()
				_, _ = run.Wait()
			}
			if !errors.Is(err, toolpolicy.ErrUnreadable) || run != nil {
				t.Fatalf("unadmitted child was reopened: %v", err)
			}
		})
	}
}

func TestToolPolicyLegacyChildRemainsUsable(t *testing.T) {
	e, db, id := setupEngine(t, fake.New(fake.Text("continued")), "")
	now := time.Now().UTC()
	child := store.Conversation{ID: store.NewID(now), ParentID: id, Role: "research", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := db.CreateConversation(t.Context(), child); err != nil {
		t.Fatal(err)
	}
	legacy := store.Turn{ID: store.NewID(now), UserMessageID: store.NewID(now), Status: "completed"}
	j, err := db.OpenJournal(t.Context(), child.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{j.StartTurn(legacy, now), j.AppendMessage(store.Message{ID: legacy.UserMessageID, TurnID: legacy.ID, Role: "user", CreatedAt: now, Blocks: []llmtypes.ContentBlock{{Type: "text", Text: "legacy work"}}}, nil), j.FinishTurn(legacy, now), j.Close()} {
		if err != nil {
			t.Fatal(err)
		}
	}
	run, err := e.Send(t.Context(), child.ID, Input{Text: "continue"})
	if err != nil {
		t.Fatal(err)
	}
	dispatchWait(t, run)
}
