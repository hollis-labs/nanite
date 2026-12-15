package store

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/toolpolicy"
)

func TestForkPreservesCompactionAndPolicyAcrossRebuild(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	id := NewID(now)
	if err := s.CreateConversation(ctx, Conversation{ID: id, Role: "chat", Status: "active", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	j, err := s.OpenJournal(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	policy := toolpolicy.Encode(toolpolicy.Policy{ID: "original", Restricted: true, Allow: []string{"read_file"}})
	turn := Turn{ID: NewID(now), UserMessageID: NewID(now), ToolPolicy: policy, ToolPolicyVersion: 1}
	if err := j.StartTurn(turn, now); err != nil {
		t.Fatal(err)
	}
	if err := j.AppendTurnMessage(Message{ID: turn.UserMessageID, TurnID: turn.ID, Role: "user", CreatedAt: now, Blocks: []llmtypes.ContentBlock{{Type: "text", Text: "hello"}}}, nil, turn); err != nil {
		t.Fatal(err)
	}
	if err := j.RecordCompaction(NewID(now), now, Compaction{TurnID: turn.ID, ThroughMessageID: turn.UserMessageID, Summary: "prior context"}); err != nil {
		t.Fatal(err)
	}
	if err := j.AppendMessage(Message{ID: NewID(now), TurnID: turn.ID, Role: "assistant", CreatedAt: now, Blocks: []llmtypes.ContentBlock{{Type: "text", Text: "reply"}}}, &turn.UserMessageID); err != nil {
		t.Fatal(err)
	}
	turn.Status = "completed"
	if err := j.FinishTurn(turn, now); err != nil {
		t.Fatal(err)
	}
	failed := Turn{ID: NewID(now), UserMessageID: NewID(now), Status: "failed"}
	if err := j.StartTurn(failed, now); err != nil {
		t.Fatal(err)
	}
	if err := j.FinishTurn(failed, now); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Fork(ctx, id, failed.ID); err == nil {
		t.Fatal("forked failed turn")
	}
	branch, err := s.Fork(ctx, id, turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if dirs, err := os.ReadDir(s.transcripts); err != nil || len(dirs) != 2 {
		t.Fatalf("published transcripts = %v, %v", dirs, err)
	}
	if err := s.RebuildIndex(ctx); err != nil {
		t.Fatal(err)
	}
	summary, history, _, err := s.ModelHistory(ctx, branch)
	if err != nil || summary != "prior context" || len(history) != 1 || history[0].Blocks[0].Text != "reply" {
		t.Fatalf("rebuilt history = %q %+v, %v", summary, history, err)
	}
	raw, version, err := s.LastToolPolicy(ctx, branch)
	if err != nil || version != 1 || !bytes.Equal(raw, policy) {
		t.Fatalf("policy = %s v%d, %v", raw, version, err)
	}
}
