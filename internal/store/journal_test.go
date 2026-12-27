package store

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	core "github.com/hollis-labs/libs/core/store"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
)

func TestReplayIntoFreshProjection(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UTC()
	c := Conversation{ID: NewID(now), Role: "chat", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := s.CreateConversation(ctx, c); err != nil {
		t.Fatal(err)
	}
	journal, err := s.OpenJournal(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	turn := Turn{ID: NewID(now), UserMessageID: NewID(now)}
	if err := journal.StartTurn(turn, now); err != nil {
		t.Fatal(err)
	}
	if err := journal.AppendMessage(Message{ID: turn.UserMessageID, TurnID: turn.ID, Role: "user", CreatedAt: now,
		Blocks: []llmtypes.ContentBlock{{Type: "text", Text: "hello"}}}, nil); err != nil {
		t.Fatal(err)
	}
	turn.Status = "completed"
	if err := journal.FinishTurn(turn, now); err != nil {
		t.Fatal(err)
	}
	unfinished := Turn{ID: NewID(now), UserMessageID: NewID(now)}
	if err := journal.StartTurn(unfinished, now); err != nil {
		t.Fatal(err)
	}
	if err := journal.InterruptTurn(unfinished.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(root, "transcripts", c.ID)); err != nil || !info.IsDir() {
		t.Fatalf("conversation ID directory missing: %v", err)
	}
	db, err := core.Open(ctx, core.Config{Driver: core.DriverSQLite, SQLite: core.SQLiteConfig{Path: filepath.Join(root, "other.db")}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rebuilt, err := Open(ctx, root, db)
	if err != nil {
		t.Fatal(err)
	}
	var status string
	if err := db.Reader().QueryRowContext(ctx, "SELECT status FROM turns WHERE id=?", unfinished.ID).Scan(&status); err != nil || status != "interrupted" {
		t.Fatalf("replayed status = %q, error = %v", status, err)
	}
	history, err := rebuilt.History(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || len(history[0].Blocks) != 1 || history[0].Blocks[0].Text != "hello" {
		t.Fatalf("history: %+v", history)
	}
	if err := rebuilt.replay(ctx); err != nil {
		t.Fatal(err)
	}
	history, err = rebuilt.History(ctx, c.ID)
	if err != nil || len(history) != 1 {
		t.Fatalf("repeated replay: %v %v", history, err)
	}
}

// Pending input is a transcript record: the message listing it clears it,
// and every projection of the transcript (live, a fresh index, a rebuild)
// agrees which inputs are pending.
func TestPendingInputFoldsOnce(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UTC()
	c := Conversation{ID: NewID(now), Role: "chat", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := s.CreateConversation(ctx, c); err != nil {
		t.Fatal(err)
	}
	journal, err := s.OpenJournal(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	turn := Turn{ID: NewID(now), UserMessageID: NewID(now)}
	if err := journal.StartTurn(turn, now); err != nil {
		t.Fatal(err)
	}
	if err := journal.AppendMessage(Message{ID: turn.UserMessageID, TurnID: turn.ID, Role: "user", CreatedAt: now,
		Blocks: []llmtypes.ContentBlock{{Type: "text", Text: "hello"}}}, nil); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"in-1", "in-2", "in-3"} {
		if err := journal.RecordInput(PendingInput{ID: id, TurnID: turn.ID, Text: "steer " + id, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	pendingIDs := func(s *Store) []string {
		t.Helper()
		pending, err := s.PendingInputs(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, in := range pending {
			if in.TurnID != turn.ID || in.Text != "steer "+in.ID {
				t.Errorf("pending %+v", in)
			}
			ids = append(ids, in.ID)
		}
		return ids
	}
	if got := pendingIDs(s); !slices.Equal(got, []string{"in-1", "in-2", "in-3"}) {
		t.Fatalf("pending %q", got)
	}
	if err := journal.AppendMessage(Message{ID: NewID(now), TurnID: turn.ID, Role: "user", CreatedAt: now, Inputs: []string{"in-1", "in-2"},
		Blocks: []llmtypes.ContentBlock{{Type: "text", Text: "steer in-1"}, {Type: "text", Text: "steer in-2"}}}, &turn.UserMessageID); err != nil {
		t.Fatal(err)
	}
	if got := pendingIDs(s); !slices.Equal(got, []string{"in-3"}) {
		t.Fatalf("pending after the fold %q", got)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := core.Open(ctx, core.Config{Driver: core.DriverSQLite, SQLite: core.SQLiteConfig{Path: filepath.Join(root, "other.db")}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fresh, err := Open(ctx, root, db)
	if err != nil {
		t.Fatal(err)
	}
	if got := pendingIDs(fresh); !slices.Equal(got, []string{"in-3"}) {
		t.Fatalf("a fresh index's pending %q", got)
	}
	if err := fresh.RebuildIndex(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pendingIDs(fresh); !slices.Equal(got, []string{"in-3"}) {
		t.Fatalf("a rebuilt index's pending %q", got)
	}
}
