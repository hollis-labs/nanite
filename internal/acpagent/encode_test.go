package acpagent

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	acp "github.com/hollis-labs/libs/agent/acp"
	chat "github.com/hollis-labs/libs/agent/chat"
	"github.com/hollis-labs/libs/agent/chat/chattest"
	chatstream "github.com/hollis-labs/libs/ui/ui-go/chatstream"
)

// scriptAgent runs each prompt as a chattest.Scripted turn through the
// encoder, so the mapping is checked without a model.
type scriptAgent struct{ runner *chattest.Scripted }

func (scriptAgent) NewSession(context.Context, acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	return acp.NewSessionResponse{SessionID: "s1"}, nil
}

func (a scriptAgent) Prompt(ctx context.Context, s *acp.Session, req acp.PromptRequest) (acp.PromptResponse, error) {
	run, err := a.runner.Start(ctx, chat.Turn{ConversationID: s.ID(), Text: promptText(req.Prompt)})
	if err != nil {
		return acp.PromptResponse{}, err
	}
	defer context.AfterFunc(ctx, run.Cancel)()
	return newEncoder(s, run).turn(ctx)
}

// client records what the agent sends and answers permission requests with
// the first option of kind answer.
type client struct {
	answer acp.PermissionOptionKind

	mu      sync.Mutex
	updates []acp.SessionUpdate
	asked   []acp.RequestPermissionRequest
}

func (c *client) SessionUpdate(_ context.Context, n acp.SessionNotification) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updates = append(c.updates, n.Update)
}

func (c *client) RequestPermission(_ context.Context, req acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	c.mu.Lock()
	c.asked = append(c.asked, req)
	c.mu.Unlock()
	for _, o := range req.Options {
		if o.Kind == c.answer {
			return acp.Selected(o.OptionID), nil
		}
	}
	return acp.Cancelled(), nil
}

func (c *client) kinds() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, u := range c.updates {
		k := u.Kind
		if u.Kind == acp.UpdateToolCall || u.Kind == acp.UpdateToolCallUpdate {
			k += ":" + u.ToolCall.ToolCallID + ":" + u.ToolCall.Status
		}
		out = append(out, k)
	}
	return out
}

// pipe connects a ClientConn to a Server serving agent, in memory.
func pipe(t *testing.T, agent acp.Agent, c *client) *acp.ClientConn {
	t.Helper()
	toAgent, fromClient := io.Pipe()
	toClient, fromAgent := io.Pipe()
	srv := acp.NewServer(agent, Options("test"))
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(context.Background(), acp.NewStdioTransport(toAgent, fromAgent))
	}()
	conn := acp.NewClientConn(acp.NewStdioTransport(toClient, fromClient), c, acp.ConnOptions{})
	t.Cleanup(func() {
		_ = conn.Close()
		_ = fromClient.Close()
		<-done
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := conn.Initialize(ctx, acp.InitializeRequest{ClientInfo: &acp.Implementation{Name: "test", Version: "0"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: "/"}); err != nil {
		t.Fatal(err)
	}
	return conn
}

func prompt(t *testing.T, conn *acp.ClientConn, text string) (acp.PromptResponse, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return conn.Prompt(ctx, acp.PromptRequest{SessionID: "s1", Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
}

func TestEncoderMapping(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		answer     acp.PermissionOptionKind
		stop       acp.StopReason
		kinds      []string
		asked      int
		errs       bool
	}{
		{name: "text", text: "hi there", stop: acp.StopEndTurn,
			kinds: []string{"agent_message_chunk", "agent_message_chunk", "agent_message_chunk", "agent_message_chunk"}},
		{name: "reasoning", text: "reasoning", stop: acp.StopEndTurn,
			kinds: []string{"agent_thought_chunk", "agent_thought_chunk", "agent_message_chunk", "agent_message_chunk"}},
		{name: "tool", text: "tool", stop: acp.StopEndTurn,
			kinds: []string{"agent_message_chunk", "agent_message_chunk", "tool_call:c1:pending", "tool_call_update:c1:completed", "agent_message_chunk", "agent_message_chunk"}},
		{name: "allowed", text: "approval", answer: acp.PermissionAllowOnce, stop: acp.StopEndTurn, asked: 1,
			kinds: []string{"tool_call:c1:pending", "tool_call_update:c1:completed", "agent_message_chunk", "agent_message_chunk"}},
		{name: "allowed for the session", text: "approval", answer: acp.PermissionAllowAlways, stop: acp.StopEndTurn, asked: 1,
			kinds: []string{"tool_call:c1:pending", "tool_call_update:c1:completed", "agent_message_chunk", "agent_message_chunk"}},
		{name: "rejected", text: "approval", answer: acp.PermissionRejectOnce, stop: acp.StopEndTurn, asked: 1,
			kinds: []string{"tool_call:c1:pending", "tool_call_update:c1:failed", "agent_message_chunk", "agent_message_chunk"}},
		{name: "length", text: "length", stop: acp.StopMaxTokens,
			kinds: []string{"agent_message_chunk", "agent_message_chunk"}},
		{name: "error", text: "error", errs: true,
			kinds: []string{"agent_message_chunk", "agent_message_chunk"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &client{answer: tc.answer}
			conn := pipe(t, scriptAgent{chattest.NewScripted()}, c)
			resp, err := prompt(t, conn, tc.text)
			if tc.errs != (err != nil) {
				t.Fatalf("prompt error = %v", err)
			}
			if resp.StopReason != tc.stop {
				t.Errorf("stop reason = %q, want %q", resp.StopReason, tc.stop)
			}
			if got := c.kinds(); !slices.Equal(got, tc.kinds) {
				t.Errorf("updates:\n got %v\nwant %v", got, tc.kinds)
			}
			if len(c.asked) != tc.asked {
				t.Fatalf("asked %d times, want %d", len(c.asked), tc.asked)
			}
			if tc.asked > 0 {
				req := c.asked[0]
				if req.ToolCall.ToolCallID != "c1" || req.ToolCall.Title != "Write notes.txt" || len(req.Options) != 3 {
					t.Errorf("permission request = %+v", req)
				}
			}
		})
	}
}

// A runner that marks an approval as not standing (a subtask's relayed ask)
// gets allow once and reject only.
func TestEncoderOffersNoStandingGrant(t *testing.T) {
	c := &client{answer: acp.PermissionAllowAlways}
	conn := pipe(t, scriptAgent{chattest.NewScripted()}, c)
	if _, err := prompt(t, conn, "confirm"); err != nil {
		t.Fatal(err)
	}
	if len(c.asked) != 1 {
		t.Fatalf("asked %d times", len(c.asked))
	}
	for _, o := range c.asked[0].Options {
		if o.Kind == acp.PermissionAllowAlways {
			t.Fatalf("offered %+v for a call that asks every time", o)
		}
	}
	// The client found no allow_always and cancelled: the call is denied.
	if got := c.kinds(); !slices.Contains(got, "tool_call_update:c1:failed") {
		t.Errorf("updates %v", got)
	}
}

func TestEncoderCancel(t *testing.T) {
	c := &client{}
	conn := pipe(t, scriptAgent{chattest.NewScripted()}, c)
	go func() {
		for {
			c.mu.Lock()
			n := len(c.updates)
			c.mu.Unlock()
			if n > 0 {
				_ = conn.Cancel(context.Background(), "s1")
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	resp, err := prompt(t, conn, "hold")
	if err != nil || resp.StopReason != acp.StopCancelled {
		t.Fatalf("held turn = %+v, %v", resp, err)
	}
}

func TestDecisionOf(t *testing.T) {
	opts := permissionOptions(true)
	for _, tc := range []struct {
		outcome acp.PermissionOutcome
		want    chat.Decision
	}{
		{acp.Selected("allow_once").Outcome, chat.Decision{Allow: true, Scope: chat.ScopeOnce}},
		{acp.Selected("allow_session").Outcome, chat.Decision{Allow: true, Scope: chat.ScopeConversation}},
		{acp.Selected("reject_once").Outcome, chat.Decision{Scope: chat.ScopeOnce}},
		{acp.Selected("not-offered").Outcome, chat.Decision{Scope: chat.ScopeOnce}},
		{acp.Cancelled().Outcome, chat.Decision{Scope: chat.ScopeOnce}},
	} {
		if got := decisionOf(tc.outcome, opts); got != tc.want {
			t.Errorf("decisionOf(%+v) = %+v, want %+v", tc.outcome, got, tc.want)
		}
	}
}

func TestStopReasonOf(t *testing.T) {
	for r, want := range map[chatstream.FinishReason]acp.StopReason{
		chatstream.FinishStop: acp.StopEndTurn, chatstream.FinishToolCalls: acp.StopEndTurn,
		chatstream.FinishLength: acp.StopMaxTokens, chatstream.FinishContextExceeded: acp.StopMaxTokens,
		chatstream.FinishTurnLimit: acp.StopMaxTurnRequests, chatstream.FinishRefusal: acp.StopRefusal,
		chatstream.FinishContentFilter: acp.StopRefusal, chatstream.FinishCancelled: acp.StopCancelled,
	} {
		if got := stopReasonOf(r); got != want {
			t.Errorf("stopReasonOf(%s) = %s, want %s", r, got, want)
		}
	}
}

func TestPromptText(t *testing.T) {
	var blocks []acp.ContentBlock
	if err := json.Unmarshal([]byte(`[{"type":"text","text":"read this"},{"type":"resource_link","name":"spec","uri":"file:///w/spec.md"},{"type":"image","data":"x","mimeType":"image/png"}]`), &blocks); err != nil {
		t.Fatal(err)
	}
	if got := promptText(blocks); got != "read this\nspec file:///w/spec.md" {
		t.Errorf("promptText = %q", got)
	}
}
