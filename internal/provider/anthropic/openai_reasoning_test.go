package anthropic

import (
	"testing"

	llmtypes "github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/provider/openai"
)

func TestOpenAIReasoningPrefixMatchesAdapter(t *testing.T) {
	if openAIReasoningSignaturePrefix != openai.ReasoningSignaturePrefix {
		t.Fatalf("prefix %q differs from openai.ReasoningSignaturePrefix %q", openAIReasoningSignaturePrefix, openai.ReasoningSignaturePrefix)
	}
}

// Reasoning an OpenAI-compatible model wrote is never sent to Anthropic as a
// thinking block: its marker is not a signature Anthropic accepts.
func TestContentBlocks_DropsOpenAIReasoning(t *testing.T) {
	blocks := contentBlocksFromMessage(llmtypes.ChatMessage{Role: "assistant", ContentBlocks: []llmtypes.ContentBlock{
		{Type: "thinking", Text: "glm thought", Signature: openai.ReasoningSignaturePrefix + "field=reasoning_content;model=go-glm"},
		{Type: "thinking", Text: "claude thought", Signature: "EqQBCkYIBxgC"},
		{Type: "text", Text: "answer"},
	}}, false, "")
	if len(blocks) != 2 || blocks[0].OfThinking == nil || blocks[0].OfThinking.Thinking != "claude thought" || blocks[1].OfText == nil {
		t.Fatalf("blocks = %+v", blocks)
	}
}
