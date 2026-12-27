package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/hollis-labs/nanite/internal/provider/sampling"
	"github.com/hollis-labs/nanite/internal/provider/toolchoice"
	"strings"

	llmtypes "github.com/hollis-labs/libs/llm/core/llmtypes"
	sdk "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/shared"
)

// buildChatParams maps a nanite ChatRequest into the SDK's
// ChatCompletionNewParams. It handles:
//
//   - Effective system prompt (SystemPrompt + non-empty SlotBlocks joined by
//     blank lines), modeled as the first system-role message when present.
//   - User / assistant messages with plain text content.
//   - Assistant tool_use blocks (rendered as assistant messages with
//     `tool_calls`) and tool_result blocks (rendered as `tool` role
//     messages keyed by ToolUseID).
//   - Reasoning a model streamed (reasoning_content or reasoning), replayed
//     in the same field on that model's assistant messages; see
//     reasoning_content.go.
//   - Tool definitions translated via translateTools.
//   - MaxTokens routed to MaxCompletionTokens or the legacy GPT-3.5 field.
func buildChatParams(req llmtypes.ChatRequest) (sdk.ChatCompletionNewParams, error) {
	msgs := make([]sdk.ChatCompletionMessageParamUnion, 0, 1+len(req.Messages))

	if sys := req.EffectiveSystemPrompt(); sys != "" {
		msgs = append(msgs, sdk.SystemMessage(sys))
	}

	for _, m := range req.Messages {
		converted, err := translateMessage(m, req.Model)
		if err != nil {
			return sdk.ChatCompletionNewParams{}, err
		}
		msgs = append(msgs, converted...)
	}

	params := sdk.ChatCompletionNewParams{
		Model:    req.Model,
		Messages: msgs,
	}
	if req.MaxTokens > 0 {
		if strings.HasPrefix(req.Model, "gpt-3.5") {
			params.MaxTokens = sdk.Int(int64(req.MaxTokens))
		} else {
			params.MaxCompletionTokens = sdk.Int(int64(req.MaxTokens))
		}
	}
	if tools := translateTools(req.Tools); len(tools) > 0 {
		params.Tools = tools
		// Keep the existing non-reasoning Chat Completions path only on
		// models that actually accept none. Other reasoning turns use
		// Responses. The explicit none is sent only where the model's own
		// default would reason and so break the tools (GPT-5.5 and later);
		// a model that defaults to none (GPT-5.1 to 5.4) gets nothing, as
		// effort default sends nothing (review 34235).
		if modelSupportsReasoningNone(req.Model) && !modelDefaultsToReasoningNone(req.Model) {
			params.ReasoningEffort = shared.ReasoningEffortNone
		}
	}
	return params, nil
}

// translateMessage converts a single nanite ChatMessage into one or more SDK
// message params. Most messages map 1:1; assistant messages with a mix of
// text and tool_use blocks become a single assistant message with
// tool_calls; tool_result blocks each become a separate `tool` role message
// (the OpenAI shape — one tool result message per tool call).
//
// model is the request's model: an assistant message carries back only the
// reasoning that model wrote.
func translateMessage(m llmtypes.ChatMessage, model string) ([]sdk.ChatCompletionMessageParamUnion, error) {
	switch m.Role {
	case "user":
		return userMessages(m)
	case "assistant":
		return assistantMessages(m, model)
	case "system":
		// System prompts normally arrive via ChatRequest.SystemPrompt; treat
		// any explicit "system" role messages as additional system messages.
		return []sdk.ChatCompletionMessageParamUnion{sdk.SystemMessage(textOf(m))}, nil
	case "tool":
		// Already-formed tool results may be embedded as ChatMessage{Role:"tool"};
		// nanite typically routes tool_result through ContentBlocks on a user
		// or assistant message instead — that path is handled below.
		return []sdk.ChatCompletionMessageParamUnion{
			sdk.ToolMessage(textOf(m), ""),
		}, nil
	default:
		return nil, fmt.Errorf("openai: unsupported message role %q", m.Role)
	}
}

// userMessages renders a user-role turn. tool_result content blocks attached
// to a user-role message are emitted as separate `tool` role messages
// (matching the Anthropic-shape input nanite emits when feeding tool
// results back through the conversation).
func userMessages(m llmtypes.ChatMessage) ([]sdk.ChatCompletionMessageParamUnion, error) {
	var (
		out         []sdk.ChatCompletionMessageParamUnion
		userText    strings.Builder
		toolResults []sdk.ChatCompletionMessageParamUnion
	)
	if len(m.ContentBlocks) == 0 {
		return []sdk.ChatCompletionMessageParamUnion{sdk.UserMessage(m.Content)}, nil
	}
	for _, b := range m.ContentBlocks {
		switch b.Type {
		case "text", "":
			if b.Text == "" {
				continue
			}
			if userText.Len() > 0 {
				userText.WriteString("\n")
			}
			userText.WriteString(b.Text)
		case "tool_result":
			content := b.Content
			if b.IsError && content == "" {
				content = "tool execution error"
			}
			toolResults = append(toolResults,
				sdk.ToolMessage(content, b.ToolUseID),
			)
		}
	}
	if userText.Len() > 0 {
		out = append(out, sdk.UserMessage(userText.String()))
	} else if m.Content != "" && len(toolResults) == 0 {
		out = append(out, sdk.UserMessage(m.Content))
	}
	out = append(out, toolResults...)
	if len(out) == 0 {
		out = append(out, sdk.UserMessage(""))
	}
	return out, nil
}

// assistantMessages renders an assistant turn that may contain text +
// tool_use blocks plus any tool_result blocks (the latter become standalone
// tool messages). Reasoning the model streamed for this turn goes back on the
// assistant message in the field it arrived in.
func assistantMessages(m llmtypes.ChatMessage, model string) ([]sdk.ChatCompletionMessageParamUnion, error) {
	if len(m.ContentBlocks) == 0 {
		return []sdk.ChatCompletionMessageParamUnion{sdk.AssistantMessage(m.Content)}, nil
	}

	var (
		assistantText strings.Builder
		toolCalls     []sdk.ChatCompletionMessageToolCallUnionParam
		toolResults   []sdk.ChatCompletionMessageParamUnion
		thinking      []thinkingText
	)
	for _, b := range m.ContentBlocks {
		switch b.Type {
		case "text", "":
			if b.Text == "" {
				continue
			}
			if assistantText.Len() > 0 {
				assistantText.WriteString("\n")
			}
			assistantText.WriteString(b.Text)
		case "thinking":
			// Only reasoning this adapter read from a Chat Completions
			// stream is replayed (replayReasoning); Anthropic's signed
			// thinking and Responses summaries have no Chat Completions form.
			thinking = append(thinking, thinkingText{text: b.Text, signature: b.Signature})
		case "tool_use":
			args := ""
			if b.Input != nil {
				raw, err := json.Marshal(*b.Input)
				if err != nil {
					return nil, fmt.Errorf("openai: marshal tool_use input: %w", err)
				}
				args = string(raw)
			}
			toolCalls = append(toolCalls, sdk.ChatCompletionMessageToolCallUnionParam{OfFunction: &sdk.ChatCompletionMessageFunctionToolCallParam{
				ID: b.ID,
				Function: sdk.ChatCompletionMessageFunctionToolCallFunctionParam{
					Name:      b.Name,
					Arguments: args,
				},
			}})
		case "tool_result":
			content := b.Content
			if b.IsError && content == "" {
				content = "tool execution error"
			}
			toolResults = append(toolResults,
				sdk.ToolMessage(content, b.ToolUseID),
			)
		}
	}

	reasoningField, reasoning := replayReasoning(thinking, model)
	out := make([]sdk.ChatCompletionMessageParamUnion, 0, 1+len(toolResults))
	if assistantText.Len() > 0 || len(toolCalls) > 0 || reasoning != "" {
		am := sdk.ChatCompletionAssistantMessageParam{}
		if reasoning != "" {
			am.SetExtraFields(map[string]any{reasoningField: reasoning})
		}
		if assistantText.Len() > 0 || len(toolCalls) == 0 {
			// A reasoning-only turn still sends content "", as before.
			am.Content.OfString = sdk.String(assistantText.String())
		}
		if len(toolCalls) > 0 {
			am.ToolCalls = toolCalls
		}
		out = append(out, sdk.ChatCompletionMessageParamUnion{OfAssistant: &am})
	}
	out = append(out, toolResults...)
	if len(out) == 0 {
		out = append(out, sdk.AssistantMessage(""))
	}
	return out, nil
}

// textOf returns ChatMessage.Content unless the message carries
// ContentBlocks, in which case the text-typed blocks are concatenated.
func textOf(m llmtypes.ChatMessage) string {
	if len(m.ContentBlocks) == 0 {
		return m.Content
	}
	var b strings.Builder
	for _, blk := range m.ContentBlocks {
		if blk.Type == "text" || blk.Type == "" {
			if blk.Text == "" {
				continue
			}
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(blk.Text)
		}
	}
	if b.Len() == 0 {
		return m.Content
	}
	return b.String()
}

func buildChatParamsForContext(ctx context.Context, req llmtypes.ChatRequest) (sdk.ChatCompletionNewParams, error) {
	params, err := buildChatParams(req)
	if err != nil {
		return params, err
	}
	hints := sampling.From(ctx)
	if !modelSupportsReasoning(req.Model) || params.ReasoningEffort == shared.ReasoningEffortNone {
		if hints.Temperature != nil {
			params.Temperature = sdk.Float(*hints.Temperature)
		}
		if hints.Seed != nil && !strings.HasPrefix(modelLeaf(req.Model), "glm-") {
			params.Seed = sdk.Int(*hints.Seed)
		}
	}
	if hints.PreserveGLMThinking && supportsPreservedThinking(req.Model) {
		params.SetExtraFields(map[string]any{"thinking": map[string]bool{"clear_thinking": false}})
	}
	if toolchoice.IsNone(ctx) {
		params.ToolChoice.OfAuto = sdk.String("none")
	}
	return params, err
}
