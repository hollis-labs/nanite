package openai

import (
	"encoding/json"
	"strings"

	sdk "github.com/openai/openai-go/v3"
)

// Chat Completions reasoning text.
//
// OpenAI-compatible servers for reasoning models (DeepSeek, GLM, vLLM, many
// gateways) stream the model's reasoning beside its answer in a non-standard
// delta field: reasoning_content (DeepSeek, Z.ai) or reasoning (OpenRouter,
// newer vLLM). The adapter reports it as an EventThinking block, the shape
// the Anthropic and Responses paths use, so it reaches events and transcripts.
//
// The same servers ask for the reasoning back on later requests: DeepSeek's
// thinking mode requires every earlier assistant message's reasoning_content
// on a request that carries tools and answers 400 without it; Z.ai's
// interleaved and preserved thinking want the complete, unmodified
// reasoning_content returned with tool results. The block is therefore
// signed with a marker naming the field it arrived in and the model that
// wrote it. The engine keeps signed thinking blocks in the conversation, and
// buildChatParams replays a block only to the same model, in the same field,
// so a model that never streamed reasoning, or a different model later in
// the conversation, gets a request byte-for-byte as before.

// reasoningFields are the delta fields read as reasoning, in order of
// preference when a server sends both in one delta.
var reasoningFields = []string{"reasoning_content", "reasoning"}

// ReasoningSignaturePrefix begins the Signature of a thinking block holding
// Chat Completions reasoning. It is not an Anthropic signature: the
// Anthropic adapter drops blocks carrying it rather than send them.
const ReasoningSignaturePrefix = "openai-chat-reasoning;"

// reasoningSignature marks reasoning text that arrived in field from model.
func reasoningSignature(field, model string) string {
	return ReasoningSignaturePrefix + "field=" + field + ";model=" + model
}

// parseReasoningSignature reads a reasoningSignature back.
func parseReasoningSignature(sig string) (field, model string, ok bool) {
	rest, ok := strings.CutPrefix(sig, ReasoningSignaturePrefix)
	if !ok {
		return "", "", false
	}
	rest, ok = strings.CutPrefix(rest, "field=")
	if !ok {
		return "", "", false
	}
	field, model, ok = strings.Cut(rest, ";model=")
	if !ok || !isReasoningField(field) {
		return "", "", false
	}
	return field, model, true
}

func isReasoningField(field string) bool {
	for _, f := range reasoningFields {
		if f == field {
			return true
		}
	}
	return false
}

// deltaReasoning returns the reasoning text in a streamed delta and the
// field it came in. A field that is absent, null or not a string is skipped.
func deltaReasoning(delta sdk.ChatCompletionChunkChoiceDelta) (field, text string) {
	for _, name := range reasoningFields {
		f, ok := delta.JSON.ExtraFields[name]
		if !ok {
			continue
		}
		var s string
		if raw := f.Raw(); raw == "" || json.Unmarshal([]byte(raw), &s) != nil || s == "" {
			continue
		}
		return name, s
	}
	return "", ""
}

// replayReasoning is the reasoning to send back on an assistant message to
// model: the text of its thinking blocks that model wrote, joined in order,
// and the field to send it in. Blocks from another model or another adapter
// (Anthropic thinking, Responses summaries) are left out.
func replayReasoning(blocks []thinkingText, model string) (field, text string) {
	var b strings.Builder
	for _, blk := range blocks {
		f, m, ok := parseReasoningSignature(blk.signature)
		if !ok || m != model || blk.text == "" {
			continue
		}
		if field == "" {
			field = f
		} else if f != field {
			continue
		}
		b.WriteString(blk.text)
	}
	if b.Len() == 0 {
		return "", ""
	}
	return field, b.String()
}

type thinkingText struct{ text, signature string }

// modelLeaf strips the provider namespace for adapter compatibility checks.
func modelLeaf(model string) string {
	return strings.ToLower(model[strings.LastIndexByte(model, '/')+1:])
}

// GLM 5.4+ already preserves thinking by default. Only opt in on known
// earlier Chat Completions model names, including provider-prefixed IDs.
func supportsPreservedThinking(model string) bool {
	switch modelLeaf(model) {
	case "glm-4.7", "glm-4.7-flash", "glm-5", "glm-5.1", "glm-5.2", "glm-5.3", "glm-5.3-flash":
		return true
	}
	return false
}
