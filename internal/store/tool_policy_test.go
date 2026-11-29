package store

import (
	"bytes"
	"testing"
	"time"

	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/toolpolicy"
)

func TestToolPolicySurvivesReopenAndProjectionRebuild(t *testing.T) {
	root := t.TempDir()
	s, err := Open(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	id := NewID(now)
	if err := s.CreateConversation(t.Context(), Conversation{ID: id, Role: "chat", Status: "active", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	policy := toolpolicy.Encode(toolpolicy.Policy{ID: "original", Restricted: true, Allow: []string{"read_file"}})
	turn := Turn{ID: NewID(now), UserMessageID: NewID(now), ToolPolicy: policy, ToolPolicyVersion: 1}
	j, err := s.OpenJournal(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.StartTurn(turn, now); err != nil {
		t.Fatal(err)
	}
	if err := j.AppendTurnMessage(Message{ID: turn.UserMessageID, TurnID: turn.ID, Role: "user", CreatedAt: now, Blocks: []llmtypes.ContentBlock{{Type: "text", Text: "continue"}}}, nil, turn); err != nil {
		t.Fatal(err)
	}
	if err := j.InterruptTurn(turn.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.RebuildIndex(t.Context()); err != nil {
		t.Fatal(err)
	}
	held, err := s.Interrupted(t.Context(), id)
	if err != nil || held == nil || held.ToolPolicyVersion != 1 || !bytes.Equal(policy, held.ToolPolicy) {
		t.Fatalf("snapshot after replay: %+v %v", held, err)
	}
}
