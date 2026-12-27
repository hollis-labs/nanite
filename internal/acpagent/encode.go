package acpagent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	acp "github.com/hollis-labs/libs/agent/acp"
	chat "github.com/hollis-labs/libs/agent/chat"
	chatstream "github.com/hollis-labs/libs/ui/ui-go/chatstream"
	"github.com/hollis-labs/nanite/chatrunner"
)

// encoder turns one chat run's chatstream events into ACP:
//
//	part.delta of a text part              agent_message_chunk
//	part.delta of a reasoning part         agent_thought_chunk
//	text or reasoning part that arrived whole (part.end final)  the same chunk, once
//	part.end of a tool_call part           tool_call (status pending, rawInput the input)
//	part.end of a tool_result part         tool_call_update (completed or failed, the result text)
//	approval.request                       session/request_permission; the answer goes to Run.Answer
//	run.finish                             the stop reason (stopReasonOf)
//	run.abort                              cancelled (Server answers it)
//	run.error                              a JSON-RPC error for session/prompt
//	activity nanite.input (steering)       user_message_chunk with the input
//
// Activities, usage, steps and messages have no ACP update in v1 and are not
// sent (activities and usage belong to the T1 extensions).
type encoder struct {
	s   *acp.Session
	run chat.Run

	parts map[string]*part // open parts by part id
	asks  sync.WaitGroup   // approvals being asked
}

type part struct {
	kind     chatstream.PartKind
	streamed bool
	name     string // tool_call: the tool
	callID   string // tool_call, tool_result
	isError  bool   // tool_result
}

func newEncoder(s *acp.Session, run chat.Run) *encoder {
	return &encoder{s: s, run: run, parts: map[string]*part{}}
}

// turn sends the run's events until its terminal event and returns the
// prompt's answer. ctx ends when the client cancels the turn; the run is then
// cancelled (Prompt arranges it) and its events still read to the end.
func (e *encoder) turn(ctx context.Context) (acp.PromptResponse, error) {
	// Updates go out on a context the turn's cancel does not end: what the
	// run reports while it winds down still reaches the client, in order.
	out := context.WithoutCancel(ctx)
	defer e.asks.Wait()
	for ev, err := range e.run.Events() {
		if err != nil {
			return acp.PromptResponse{}, err
		}
		switch ev.Verb {
		case chatstream.VerbRunFinish:
			return acp.PromptResponse{StopReason: stopReasonOf(chatstream.FinishReason(ev.Reason))}, nil
		case chatstream.VerbRunAbort:
			return acp.PromptResponse{StopReason: acp.StopCancelled}, nil
		case chatstream.VerbRunError:
			msg := ev.Message
			if msg == "" {
				msg = "the turn failed"
			}
			if ev.Code != "" {
				msg = ev.Code + ": " + msg
			}
			return acp.PromptResponse{}, acp.NewError(acp.CodeInternalError, msg)
		case chatstream.VerbApprovalRequest:
			// Asked beside the loop: a run may take the answer only once it
			// has handed this event over.
			e.asks.Go(func() { e.approve(ctx, ev) })
		default:
			if err := e.event(out, ev); err != nil {
				return acp.PromptResponse{}, err
			}
		}
	}
	return acp.PromptResponse{}, errors.New("acpagent: the run ended without a terminal event")
}

func (e *encoder) event(ctx context.Context, ev chatstream.Event) error {
	switch ev.Verb {
	case chatstream.VerbPartStart:
		p := &part{kind: ev.PartKind(), name: metaString(ev.Meta, chatstream.MetaName), callID: metaString(ev.Meta, chatstream.MetaCallID)}
		if p.kind == chatstream.PartToolResult {
			_ = json.Unmarshal(ev.Meta[chatstream.MetaIsError], &p.isError)
		}
		if p.callID == "" && p.kind == chatstream.PartToolCall {
			p.callID = ev.PartID
		}
		e.parts[ev.PartID] = p
	case chatstream.VerbPartDelta:
		p := e.parts[ev.PartID]
		if p == nil || ev.Text == "" {
			return nil
		}
		p.streamed = true
		return e.chunk(ctx, p.kind, ev.Text)
	case chatstream.VerbPartEnd:
		p := e.parts[ev.PartID]
		delete(e.parts, ev.PartID)
		if p == nil {
			return nil
		}
		switch p.kind {
		case chatstream.PartText, chatstream.PartReasoning:
			if !p.streamed {
				return e.chunk(ctx, p.kind, finalText(ev.Final))
			}
		case chatstream.PartToolCall:
			input := ev.Final
			if len(input) == 0 {
				input = json.RawMessage(`{}`)
			}
			return e.s.Update(ctx, acp.StartToolCall(acp.ToolCallUpdate{
				ToolCallID: p.callID, Title: p.name, Kind: toolKind(p.name), Status: acp.ToolPending, RawInput: input,
			}))
		case chatstream.PartToolResult:
			return e.s.Update(ctx, acp.UpdateToolCallFields(toolResult(p.callID, finalText(ev.Final), p.isError, ev.Final)))
		default:
			// Sources, files, refusals and data have no v1 update.
		}
	case chatstream.VerbActivity:
		if ev.Kind != chatrunner.ActivityInput {
			return nil // other activities have no v1 update
		}
		// Steering input the turn took: shown as the user's, once.
		var in struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(ev.Value, &in) // a malformed activity has no text and is not sent
		if in.Text == "" {
			return nil
		}
		return e.s.Update(ctx, acp.UserText(in.Text))
	default:
		// Steps, messages and usage have no v1 update.
	}
	return nil
}

func (e *encoder) chunk(ctx context.Context, kind chatstream.PartKind, text string) error {
	switch {
	case text == "":
		return nil
	case kind == chatstream.PartText:
		return e.s.Update(ctx, acp.AgentText(text))
	case kind == chatstream.PartReasoning:
		return e.s.Update(ctx, acp.AgentThought(text))
	}
	return nil
}

// approve asks the client about an approval.request and gives the run the
// answer. A client that cancels the turn, or cannot be asked, denies the call.
func (e *encoder) approve(ctx context.Context, ev chatstream.Event) {
	var d struct {
		Description string          `json:"description"`
		Standing    *bool           `json:"standing"`
		Tool        string          `json:"tool"`
		Input       json.RawMessage `json:"input"`
	}
	_ = json.Unmarshal(ev.Descriptor, &d)
	title := d.Description
	if title == "" {
		title = d.Tool
	}
	call := acp.ToolCallUpdate{ToolCallID: ev.CallID, Title: title, Kind: toolKind(d.Tool), Status: acp.ToolPending, RawInput: d.Input}
	options := permissionOptions(d.Standing == nil || *d.Standing)
	decision := chat.Decision{Allow: false, Scope: chat.ScopeOnce}
	if outcome, err := e.s.RequestPermission(ctx, call, options); err == nil {
		decision = decisionOf(outcome, options)
	}
	// The run refuses an answer once it has ended the wait itself (a
	// cancelled turn); nothing is left to tell it then.
	_ = e.run.Answer(context.WithoutCancel(ctx), ev.ApprovalID, decision)
}

// permissionOptions are the choices offered for an approval: allow once,
// allow for the rest of the session (Nanite's conversation grant) when the
// runner allows a standing answer, and reject.
func permissionOptions(standing bool) []acp.PermissionOption {
	opts := []acp.PermissionOption{{OptionID: "allow_once", Name: "Allow once", Kind: acp.PermissionAllowOnce}}
	if standing {
		opts = append(opts, acp.PermissionOption{OptionID: "allow_session", Name: "Allow for this session", Kind: acp.PermissionAllowAlways})
	}
	return append(opts, acp.PermissionOption{OptionID: "reject_once", Name: "Reject", Kind: acp.PermissionRejectOnce})
}

// decisionOf maps the client's choice onto the runner's approval: allow_once
// is this call, allow_always the conversation (the session), anything else a
// denial.
func decisionOf(o acp.PermissionOutcome, options []acp.PermissionOption) chat.Decision {
	if o.Outcome != acp.OutcomeSelected {
		return chat.Decision{Scope: chat.ScopeOnce}
	}
	for _, opt := range options {
		if opt.OptionID != o.OptionID {
			continue
		}
		switch opt.Kind {
		case acp.PermissionAllowOnce:
			return chat.Decision{Allow: true, Scope: chat.ScopeOnce}
		case acp.PermissionAllowAlways:
			return chat.Decision{Allow: true, Scope: chat.ScopeConversation}
		default:
			return chat.Decision{Scope: chat.ScopeOnce}
		}
	}
	return chat.Decision{Scope: chat.ScopeOnce}
}

// stopReasonOf maps a run's finish reason onto ACP's stop reasons.
func stopReasonOf(r chatstream.FinishReason) acp.StopReason {
	switch r {
	case chatstream.FinishLength, chatstream.FinishContextExceeded:
		return acp.StopMaxTokens
	case chatstream.FinishTurnLimit:
		return acp.StopMaxTurnRequests
	case chatstream.FinishRefusal, chatstream.FinishContentFilter:
		return acp.StopRefusal
	case chatstream.FinishCancelled:
		return acp.StopCancelled
	default:
		return acp.StopEndTurn
	}
}

// toolKind is the ACP tool kind of a Nanite tool.
func toolKind(name string) string {
	switch name {
	case "read_file", "list_dir":
		return "read"
	case "write_file", "edit_file":
		return "edit"
	case "bash":
		return "execute"
	case "search_files", "find_files", "search_history":
		return "search"
	case "web_fetch", "fetch":
		return "fetch"
	}
	return "other"
}

func toolResult(callID, text string, isError bool, raw json.RawMessage) acp.ToolCallUpdate {
	u := acp.ToolCallUpdate{ToolCallID: callID, Status: acp.ToolCompleted, RawOutput: raw}
	if isError {
		u.Status = acp.ToolFailed
	}
	if text != "" {
		u.Content = []acp.ToolCallContent{acp.TextToolContent(text)}
	}
	return u
}

// finalText is the text of a part's final: a JSON string, or an object's
// "text".
func finalText(final json.RawMessage) string {
	var s string
	if json.Unmarshal(final, &s) == nil {
		return s
	}
	var o struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(final, &o)
	return o.Text
}

func metaString(meta map[string]json.RawMessage, key string) string {
	var s string
	_ = json.Unmarshal(meta[key], &s)
	return s
}

// promptText is the turn's text: the prompt's text blocks, and a line for
// each resource_link (the baseline content every ACP agent accepts).
func promptText(blocks []acp.ContentBlock) string {
	var b strings.Builder
	for _, c := range blocks {
		switch c.Type {
		case "text":
			b.WriteString(c.Text)
		case "resource_link":
			var l struct {
				Name string `json:"name"`
				URI  string `json:"uri"`
			}
			if json.Unmarshal(c.Raw, &l) == nil && l.URI != "" {
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.WriteString(strings.TrimSpace(l.Name + " " + l.URI))
			}
		}
	}
	return b.String()
}
