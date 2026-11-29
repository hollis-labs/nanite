package chatrunner

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	chat "github.com/hollis-labs/libs/agent/chat"
	"github.com/hollis-labs/nanite/agent"
)

func TestToolPolicyHookRefusesEveryRootEntry(t *testing.T) {
	refused := errors.New("policy unavailable")
	for _, path := range []string{"user", "auto", "errand", "notice", "mailbox", "dispatch", "desk-dispatch", "record"} {
		t.Run(path, func(t *testing.T) {
			calls := 0
			acknowledged := false
			r := openRunner(t, func(o *Options) {
				o.TurnTools = func(context.Context, chat.Turn) (*agent.ToolPolicy, error) { calls++; return nil, refused }
				o.Observe = func(context.Context, string, chat.Turn, chat.Run) error {
					t.Error("refused turn published")
					return nil
				}
			})
			turn := chat.Turn{ConversationID: "test", Text: "hello"}
			var got error
			switch path {
			case "user", "auto", "errand":
				if path == "auto" {
					turn.Meta = json.RawMessage(`{"auto":true}`)
				}
				if path == "errand" {
					turn.Meta = json.RawMessage(`{"errand":"mail"}`)
				}
				_, got = r.Start(t.Context(), turn)
			case "notice":
				n := &noticeTurn{runner: r, turn: turn}
				for _, err := range n.Events() {
					got = err
				}
			case "mailbox":
				m := &mailRun{runner: r, turn: turn, done: make(chan struct{}), before: func() error { acknowledged = true; return nil }}
				for _, err := range m.Events() {
					got = err
				}
			case "dispatch":
				_, got = r.Dispatch(t.Context(), turn.ConversationID, nil)
			case "desk-dispatch":
				_, got = r.hostDispatch(t.Context(), turn.ConversationID, nil)
			case "record":
				got = r.Record(t.Context(), turn, "answer")
			}
			if !errors.Is(got, refused) || calls != 1 || acknowledged {
				t.Fatalf("err=%v calls=%d mail acknowledged=%v", got, calls, acknowledged)
			}
			cs, err := r.agent.Conversations(t.Context())
			if err != nil || len(cs) != 0 {
				t.Fatalf("refused admission created work: %v %v", cs, err)
			}
		})
	}
}
