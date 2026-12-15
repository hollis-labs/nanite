package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	core "github.com/hollis-labs/libs/core/store"
	"github.com/hollis-labs/nanite/internal/integrity"
	"github.com/hollis-labs/nanite/internal/toolpolicy"
	"github.com/hollis-labs/nanite/internal/transcript"
)

// Fork copies a completed prefix of a quiescent, validated root chat.
// Stage outside transcripts so even a crash halfway through copying cannot
// introduce an interrupted turn that may be resumed as new work.
func (s *Store) Fork(ctx context.Context, source, through string) (string, error) {
	entries, err := transcript.Replay(s.transcripts, source, transcript.Cursor{})
	if err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(filepath.Dir(s.transcripts), ".fork-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	now := time.Now().UTC()
	id := NewID(now)
	writer, err := transcript.Open(stage, id, transcript.Options{})
	if err != nil {
		return "", err
	}
	j := Journal{writer: writer, conversation: id}
	if err := errors.Join(j.copyPrefix(ctx, entries, through, now), j.Close()); err != nil {
		return "", err
	}
	fork, err := transcript.Replay(stage, id, transcript.Cursor{})
	if err != nil {
		return "", err
	}
	if report := integrity.Validate(integrity.Input{ConversationID: id, Entries: fork}); !report.Safe() {
		return "", errors.New("nanite: fork failed transcript validation")
	}
	// Publish the complete transcript just before committing the projection.
	// Open-time replay recovers a crash between the rename and commit.
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx core.Tx) error {
		for _, entry := range fork {
			if err := projectEntry(ctx, tx, id, entry); err != nil {
				return err
			}
		}
		return os.Rename(filepath.Join(stage, id), filepath.Join(s.transcripts, id))
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// Only model-visible history and compactions cross the boundary. Keep
// admitted tool policies, never grants, credentials, usage or host state.
func (j *Journal) copyPrefix(ctx context.Context, entries []transcript.Entry, through string, now time.Time) error {
	c := Conversation{ID: j.conversation, Role: "chat", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := j.sideband("nanite.conversation", c.ID, now, c); err != nil {
		return err
	}
	ids := make(map[string]string)
	var parent *string
	var active string
	var turn Turn
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		var r struct {
			transcript.MessageRecord
			Subtype string
			Payload json.RawMessage
		}
		if err := json.Unmarshal(entry.Record, &r); err != nil {
			return err
		}
		switch r.Subtype {
		case "nanite.turn.start":
			var original Turn
			if err := json.Unmarshal(r.Payload, &original); err != nil {
				return err
			}
			if _, err := toolpolicy.Decode(original.ToolPolicy, original.ToolPolicyVersion); err != nil {
				return err
			}
			active = original.ID
			turn = Turn{ID: NewID(now), UserMessageID: NewID(now), ToolPolicy: original.ToolPolicy, ToolPolicyVersion: original.ToolPolicyVersion}
			ids[original.UserMessageID] = turn.UserMessageID
			if err := j.StartTurn(turn, now); err != nil {
				return err
			}
		case "nanite.turn.finish":
			var original Turn
			if err := json.Unmarshal(r.Payload, &original); err != nil {
				return err
			}
			if active == "" || original.ID != active || original.Status != "completed" {
				return errors.New("nanite: fork requires a prefix of completed turns")
			}
			turn.Status, turn.StopReason = original.Status, original.StopReason
			if err := j.FinishTurn(turn, now); err != nil {
				return err
			}
			if active == through {
				return nil
			}
			active = ""
		case "nanite.compaction":
			var comp Compaction
			if err := json.Unmarshal(r.Payload, &comp); err != nil {
				return err
			}
			if comp.ThroughMessageID == "" || comp.Summary == "" {
				continue
			}
			comp.TurnID, comp.ThroughMessageID = turn.ID, ids[comp.ThroughMessageID]
			if comp.ThroughMessageID == "" {
				return errors.New("nanite: missing compaction boundary in fork")
			}
			if err := j.RecordCompaction(NewID(now), now, comp); err != nil {
				return err
			}
		case "":
			if r.Type != "user" && r.Type != "assistant" {
				continue
			}
			var body messageBody
			if err := json.Unmarshal(r.Message, &body); err != nil {
				return err
			}
			if active == "" || body.NaniteTurnID != active {
				return errors.New("nanite: unexpected turn in fork")
			}
			if _, err := toolpolicy.Decode(body.ToolPolicy, body.ToolPolicyVersion); err != nil {
				return err
			}
			body.NaniteTurnID = turn.ID
			if ids[r.UUID] == "" {
				ids[r.UUID] = NewID(now)
			}
			// Preserve provider-specific content blocks without interpreting them.
			b, err := json.Marshal(body)
			if err != nil {
				return err
			}
			m := transcript.MessageRecord{Type: r.Type, UUID: ids[r.UUID], ParentUUID: parent, SessionID: c.ID, Timestamp: r.Timestamp, Message: b}
			data, err := transcript.EncodeMessage(m)
			if err != nil {
				return err
			}
			if _, err := j.writer.Append(data); err != nil {
				return err
			}
			parent = &m.UUID
		}
	}
	return fmt.Errorf("nanite: no completed turn %q in this conversation", through)
}
