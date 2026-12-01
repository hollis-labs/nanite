package acpagent

import (
	"context"
	"encoding/json"

	acp "github.com/hollis-labs/libs/agent/acp"
	"github.com/hollis-labs/nanite/internal/store"
)

// replayHistory sends a session's transcript as session/update, in order:
//
//	user text block (not a named context block)  user_message_chunk
//	assistant text block                          agent_message_chunk
//	assistant thinking block                      agent_thought_chunk
//	assistant tool_use block                      tool_call (pending, rawInput the input)
//	tool_result block                             tool_call_update (completed or failed)
//
// Named text blocks are context the engine put in front of the user's text
// (the turn's context slot); they were never the user's words.
func replayHistory(ctx context.Context, s *acp.Session, history []store.Message) error {
	for _, m := range history {
		for _, b := range m.Blocks {
			var u acp.SessionUpdate
			switch {
			case b.Type == "text" && m.Role == "user" && b.Name == "" && b.Text != "":
				u = acp.UserText(b.Text)
			case b.Type == "text" && m.Role == "assistant" && b.Text != "":
				u = acp.AgentText(b.Text)
			case b.Type == "thinking" && b.Text != "":
				u = acp.AgentThought(b.Text)
			case b.Type == "tool_use" && b.ID != "":
				input := json.RawMessage(`{}`)
				if b.Input != nil {
					if raw, err := json.Marshal(*b.Input); err == nil {
						input = raw
					}
				}
				u = acp.StartToolCall(acp.ToolCallUpdate{ToolCallID: b.ID, Title: b.Name, Kind: toolKind(b.Name), Status: acp.ToolPending, RawInput: input})
			case b.Type == "tool_result" && b.ToolUseID != "":
				u = acp.UpdateToolCallFields(toolResult(b.ToolUseID, b.Content, b.IsError, nil))
			default:
				continue
			}
			if err := s.Update(ctx, u); err != nil {
				return err
			}
		}
	}
	return nil
}
