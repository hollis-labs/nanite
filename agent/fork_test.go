package agent_test

import (
	"reflect"
	"testing"

	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/agent"
	"github.com/hollis-labs/nanite/internal/provider/fake"
)

func TestForkCopiesOnlyCompletedPrefix(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	writeAgent(t, dir)
	p := fake.New(fake.Response{Events: []llmtypes.StreamEvent{
		{Type: llmtypes.EventToolUse, ToolUse: &llmtypes.ToolUseBlock{ID: "check", Name: "todo_list", Input: map[string]any{}}},
		{Type: llmtypes.EventDone},
	}}, fake.Text("checked"), fake.Text("new answer"))
	a, err := agent.Open(ctx, agent.Options{Dir: dir, Provider: p, GlobalSkillsDir: "-", Builtins: agent.AllBuiltins()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	c, err := a.NewConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Record(ctx, "question", "answer"); err != nil {
		t.Fatal(err)
	}
	send := func(c *agent.Conversation, query string) {
		t.Helper()
		run, err := c.Send(ctx, agent.Input{Text: query})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	send(c, "check")
	if err := c.Record(ctx, "follow-up", "excluded"); err != nil {
		t.Fatal(err)
	}
	before, err := c.History(ctx)
	if err != nil || len(before) != 8 || before[4].Role != "tool" {
		t.Fatalf("source history = %+v, %v", before, err)
	}
	for _, id := range []string{"", before[4].ID, "unknown"} {
		if _, err := c.Fork(ctx, id); err == nil {
			t.Fatalf("invalid boundary %q accepted", id)
		}
	}
	if chats, err := a.Conversations(ctx); err != nil || len(chats) != 1 {
		t.Fatalf("failed fork published a chat: %+v, %v", chats, err)
	}
	branch, err := c.Fork(ctx, before[4].TurnID)
	if err != nil {
		t.Fatal(err)
	}
	if branch.ID() == c.ID() {
		t.Fatal("source ID reused")
	}
	history, err := branch.History(ctx)
	if err != nil || len(history) != 6 {
		t.Fatalf("branch history = %+v, %v", history, err)
	}
	for i, m := range history {
		orig := before[i]
		if m.ID == orig.ID || m.TurnID == orig.TurnID || m.Role != orig.Role || !reflect.DeepEqual(m.Blocks, orig.Blocks) {
			t.Fatalf("unexpected copy at %d: %+v vs %+v", i, m, orig)
		}
	}
	send(branch, "try again")
	if err := branch.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := c.History(ctx)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("source changed: %+v, %v", after, err)
	}
}
