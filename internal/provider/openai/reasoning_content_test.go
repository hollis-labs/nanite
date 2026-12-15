package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/hollis-labs/libs/llm/core/llmtypes"
)

// sseServer answers every request with the given chunks as an SSE stream.
func sseServer(t *testing.T, chunks ...string) *Client {
	t.Helper()
	return newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range chunks {
			_, _ = io.WriteString(w, "data: "+c+"\n\n")
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
}

func streamAll(t *testing.T, c *Client, req llmtypes.ChatRequest) []llmtypes.StreamEvent {
	t.Helper()
	ch, err := c.StreamChat(context.Background(), req)
	if err != nil {
		t.Fatalf("StreamChat: %v", err)
	}
	var out []llmtypes.StreamEvent
	for ev := range ch {
		if ev.Type == llmtypes.EventError {
			t.Fatalf("error event: %s", ev.Error)
		}
		out = append(out, ev)
	}
	return out
}

func eventTypes(evs []llmtypes.StreamEvent) []llmtypes.EventType {
	out := make([]llmtypes.EventType, 0, len(evs))
	for _, ev := range evs {
		out = append(out, ev.Type)
	}
	return out
}

func toolRequest(model string) llmtypes.ChatRequest {
	return llmtypes.ChatRequest{
		Model:    model,
		Messages: []llmtypes.ChatMessage{{Role: "user", Content: "ls"}},
		Tools:    []llmtypes.ToolDefinition{{Name: "dev_glob", InputSchema: map[string]any{"type": "object"}}},
	}
}

func TestStreamChat_ReasoningContentBecomesOneThinkingBlock(t *testing.T) {
	c := sseServer(t,
		`{"id":"x","object":"chat.completion.chunk","created":1,"model":"glm","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`,
		`{"id":"x","object":"chat.completion.chunk","created":1,"model":"glm","choices":[{"index":0,"delta":{"reasoning_content":"Need to "}}]}`,
		`{"id":"x","object":"chat.completion.chunk","created":1,"model":"glm","choices":[{"index":0,"delta":{"reasoning_content":"list files."}}]}`,
		`{"id":"x","object":"chat.completion.chunk","created":1,"model":"glm","choices":[{"index":0,"delta":{"content":"Listing."}}]}`,
		`{"id":"x","object":"chat.completion.chunk","created":1,"model":"glm","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"dev_glob","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
		`{"id":"x","object":"chat.completion.chunk","created":1,"model":"glm","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12}}`,
	)
	evs := streamAll(t, c, toolRequest("go-glm"))
	want := []llmtypes.EventType{llmtypes.EventThinking, llmtypes.EventDelta, llmtypes.EventToolUse, llmtypes.EventUsage, llmtypes.EventDone}
	if got := eventTypes(evs); !reflect.DeepEqual(got, want) {
		t.Fatalf("event types = %v, want %v", got, want)
	}
	tb := evs[0].ThinkingBlock
	if tb == nil || tb.Thinking != "Need to list files." {
		t.Fatalf("thinking = %+v", tb)
	}
	if tb.Signature != reasoningSignature("reasoning_content", "go-glm") {
		t.Errorf("signature = %q", tb.Signature)
	}
}

func TestStreamChat_ReasoningFieldAndTrailingReasoning(t *testing.T) {
	// OpenRouter-style "reasoning"; a run that ends with tool calls and no
	// text is still reported, before the tool_use events.
	c := sseServer(t,
		`{"id":"x","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"reasoning":"think"}}]}`,
		`{"id":"x","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"reasoning":null,"tool_calls":[{"index":0,"id":"call_1","function":{"name":"dev_glob","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
	)
	evs := streamAll(t, c, toolRequest("router-model"))
	want := []llmtypes.EventType{llmtypes.EventThinking, llmtypes.EventToolUse, llmtypes.EventDone}
	if got := eventTypes(evs); !reflect.DeepEqual(got, want) {
		t.Fatalf("event types = %v, want %v", got, want)
	}
	if tb := evs[0].ThinkingBlock; tb.Thinking != "think" || tb.Signature != reasoningSignature("reasoning", "router-model") {
		t.Errorf("thinking = %+v", tb)
	}
}

func TestStreamChat_BothReasoningFieldsInOneDeltaReadOnce(t *testing.T) {
	c := sseServer(t,
		`{"id":"x","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"reasoning_content":"a","reasoning":"a"}}]}`,
		`{"id":"x","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`,
	)
	evs := streamAll(t, c, toolRequest("m"))
	if evs[0].Type != llmtypes.EventThinking || evs[0].ThinkingBlock.Thinking != "a" {
		t.Fatalf("first event = %+v", evs[0])
	}
}

func TestStreamChat_NoReasoningNoThinkingEvent(t *testing.T) {
	c := sseServer(t,
		`{"id":"x","object":"chat.completion.chunk","created":1,"model":"gpt","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}]}`,
		`{"id":"x","object":"chat.completion.chunk","created":1,"model":"gpt","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
	)
	evs := streamAll(t, c, toolRequest("gpt-4.1"))
	want := []llmtypes.EventType{llmtypes.EventDelta, llmtypes.EventDone}
	if got := eventTypes(evs); !reflect.DeepEqual(got, want) {
		t.Fatalf("event types = %v, want %v", got, want)
	}
}

// requestMessages builds req and returns its messages as JSON objects.
func requestMessages(t *testing.T, req llmtypes.ChatRequest) []map[string]any {
	t.Helper()
	params, err := buildChatParams(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return body.Messages
}

// toolLoop is a user turn, an assistant step that thought and called a tool,
// and the tool's result, as the engine hands them back to the adapter.
func toolLoop(model string, thinking ...llmtypes.ContentBlock) llmtypes.ChatRequest {
	input := map[string]any{"pattern": "*"}
	assistant := append(append([]llmtypes.ContentBlock{}, thinking...),
		llmtypes.ContentBlock{Type: "tool_use", ID: "call_1", Name: "dev_glob", Input: &input})
	return llmtypes.ChatRequest{
		Model: model,
		Messages: []llmtypes.ChatMessage{
			{Role: "user", Content: "ls"},
			{Role: "assistant", ContentBlocks: assistant},
			{Role: "user", ContentBlocks: []llmtypes.ContentBlock{{Type: "tool_result", ToolUseID: "call_1", Content: "a.go"}}},
		},
		Tools: []llmtypes.ToolDefinition{{Name: "dev_glob", InputSchema: map[string]any{"type": "object"}}},
	}
}

func thinkingBlock(text, field, model string) llmtypes.ContentBlock {
	return llmtypes.ContentBlock{Type: "thinking", Text: text, Signature: reasoningSignature(field, model)}
}

func TestBuildChatParams_ReplaysReasoningToTheSameModel(t *testing.T) {
	req := toolLoop("go-deepseek",
		thinkingBlock("first ", "reasoning_content", "go-deepseek"),
		thinkingBlock("second", "reasoning_content", "go-deepseek"))
	msgs := requestMessages(t, req)
	if len(msgs) != 3 {
		t.Fatalf("messages = %v", msgs)
	}
	if got := msgs[1]["reasoning_content"]; got != "first second" {
		t.Errorf("reasoning_content = %v, want concatenated blocks", got)
	}
	if _, ok := msgs[1]["reasoning"]; ok {
		t.Errorf("unexpected reasoning field: %v", msgs[1])
	}
	if msgs[1]["tool_calls"] == nil {
		t.Errorf("tool_calls lost: %v", msgs[1])
	}
}

func TestBuildChatParams_ReplaysInTheFieldItArrivedIn(t *testing.T) {
	msgs := requestMessages(t, toolLoop("router-model", thinkingBlock("why", "reasoning", "router-model")))
	if got := msgs[1]["reasoning"]; got != "why" {
		t.Errorf("reasoning = %v", got)
	}
	if _, ok := msgs[1]["reasoning_content"]; ok {
		t.Errorf("unexpected reasoning_content: %v", msgs[1])
	}
}

func TestBuildChatParams_DoesNotReplayForeignReasoning(t *testing.T) {
	base := requestMessages(t, toolLoop("gpt-4.1"))
	for name, block := range map[string]llmtypes.ContentBlock{
		"other model":       thinkingBlock("x", "reasoning_content", "go-glm"),
		"anthropic signed":  {Type: "thinking", Text: "x", Signature: "EqQBCkYIBxgCKkA"},
		"unsigned summary":  {Type: "thinking", Text: "x"},
		"malformed marker":  {Type: "thinking", Text: "x", Signature: ReasoningSignaturePrefix + "field=bogus;model=gpt-4.1"},
		"empty same-model":  thinkingBlock("", "reasoning_content", "gpt-4.1"),
		"marker sans model": {Type: "thinking", Text: "x", Signature: ReasoningSignaturePrefix + "field=reasoning"},
	} {
		t.Run(name, func(t *testing.T) {
			got := requestMessages(t, toolLoop("gpt-4.1", block))
			if !reflect.DeepEqual(got, base) {
				t.Errorf("request changed:\n got %v\nwant %v", got, base)
			}
		})
	}
}

func TestBuildChatParams_ReasoningOnlyTurnKeepsEmptyContent(t *testing.T) {
	msgs := requestMessages(t, llmtypes.ChatRequest{Model: "m", Messages: []llmtypes.ChatMessage{
		{Role: "user", Content: "hi"},
		{Role: "assistant", ContentBlocks: []llmtypes.ContentBlock{thinkingBlock("hmm", "reasoning_content", "m")}},
		{Role: "user", Content: "go on"},
	}})
	if msgs[1]["content"] != "" || msgs[1]["reasoning_content"] != "hmm" {
		t.Errorf("assistant = %v", msgs[1])
	}
}

// TestReasoningRoundTrip feeds a streamed step back the way the engine does
// and checks the next request carries its reasoning, on the wire.
func TestReasoningRoundTrip(t *testing.T) {
	var second map[string]any
	calls := 0
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "text/event-stream")
		if calls == 1 {
			_, _ = io.WriteString(w, `data: {"id":"x","object":"chat.completion.chunk","created":1,"model":"d","choices":[{"index":0,"delta":{"reasoning_content":"call glob"}}]}`+"\n\n")
			_, _ = io.WriteString(w, `data: {"id":"x","object":"chat.completion.chunk","created":1,"model":"d","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"dev_glob","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n")
		} else {
			second = readJSON(t, r)
			_, _ = io.WriteString(w, `data: {"id":"y","object":"chat.completion.chunk","created":1,"model":"d","choices":[{"index":0,"delta":{"content":"done"},"finish_reason":"stop"}]}`+"\n\n")
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	req := toolRequest("go-deepseek")
	var blocks []llmtypes.ContentBlock
	for _, ev := range streamAll(t, c, req) {
		switch ev.Type { //nolint:exhaustive // Only the blocks the engine keeps.
		case llmtypes.EventThinking:
			blocks = append(blocks, llmtypes.ContentBlock{Type: "thinking", Text: ev.ThinkingBlock.Thinking, Signature: ev.ThinkingBlock.Signature})
		case llmtypes.EventToolUse:
			blocks = append(blocks, llmtypes.ContentBlock{Type: "tool_use", ID: ev.ToolUse.ID, Name: ev.ToolUse.Name, Input: &ev.ToolUse.Input})
		}
	}
	req.Messages = append(req.Messages,
		llmtypes.ChatMessage{Role: "assistant", ContentBlocks: blocks},
		llmtypes.ChatMessage{Role: "user", ContentBlocks: []llmtypes.ContentBlock{{Type: "tool_result", ToolUseID: "call_1", Content: "a.go"}}})
	streamAll(t, c, req)
	msgs, _ := second["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("second request messages = %v", second["messages"])
	}
	if am, _ := msgs[1].(map[string]any); am["reasoning_content"] != "call glob" {
		t.Errorf("assistant message = %v", am)
	}
}

func TestParseReasoningSignature(t *testing.T) {
	field, model, ok := parseReasoningSignature(reasoningSignature("reasoning_content", "a;b=c"))
	if !ok || field != "reasoning_content" || model != "a;b=c" {
		t.Errorf("got %q %q %v", field, model, ok)
	}
	for _, sig := range []string{"", "sig", ReasoningSignaturePrefix, ReasoningSignaturePrefix + "model=x"} {
		if _, _, ok := parseReasoningSignature(sig); ok {
			t.Errorf("%q parsed", sig)
		}
	}
}
