package events

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/hollis-labs/libs/harness/core/adapters/runtimeevents"
	"github.com/hollis-labs/nanite/internal/permission"
)

type recordSink []runtimeevents.Event

func (s *recordSink) Write(_ context.Context, event runtimeevents.Event) error {
	*s = append(*s, event)
	return nil
}

func TestRuntimeTurnLifecycle(t *testing.T) {
	ctx := t.Context()
	NewRuntime(nil, nil).Observe(ctx, "ignored", "ignored", RunStarted{})
	var sink recordSink
	runtime := NewRuntime(&sink, slog.Default())
	for _, item := range []Event{
		RunStarted{}, TextDelta{Text: "hello"}, Thinking{Text: "think"}, ToolCallStarted{Name: "lookup", CallID: "one"},
		PermissionAsked{Request: permission.PermissionRequest{ID: "request"}}, PermissionResolved{ID: "request"},
		ToolCallFinished{CallID: "one", IsError: true}, SubagentStarted{ID: "child"}, SubagentFinished{ID: "child"}, RunFinished{},
	} {
		runtime.Observe(ctx, "conversation", "first", item)
	}
	runtime.Observe(ctx, "conversation", "second", RunStarted{})
	runtime.Observe(ctx, "conversation", "second", RunFailed{Err: errors.New("stopped")})
	var got []runtimeevents.EventKind
	for _, event := range sink {
		got = append(got, event.Kind)
	}
	want := []runtimeevents.EventKind{
		runtimeevents.KindSessionReady, runtimeevents.KindSessionProcessing, runtimeevents.KindTurnStarted,
		runtimeevents.KindAgentDelta, runtimeevents.KindAgentDelta, runtimeevents.KindAgentToolUse,
		runtimeevents.KindAgentPermissionRequested, runtimeevents.KindAgentPermissionResolved, runtimeevents.KindAgentPermissionDenied,
		runtimeevents.KindAgentToolResult, runtimeevents.KindAgentSubagentSpawn, runtimeevents.KindAgentSubagentStop,
		runtimeevents.KindTurnCompleted, runtimeevents.KindSessionIdle,
		runtimeevents.KindSessionProcessing, runtimeevents.KindTurnStarted, runtimeevents.KindTurnFailed, runtimeevents.KindSessionIdle,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("kinds = %v, want %v", got, want)
	}
}

func TestTracingSpansClose(t *testing.T) {
	ctx, endTurn := TurnSpan(t.Context())
	defer endTurn()
	_, endModel := ModelSpan(ctx, "fixture")
	endModel()
	_, endTool := ToolSpan(ctx, "fixture")
	endTool()
}

func TestRuntimeIntegrityEvent(t *testing.T) {
	var sink recordSink
	NewRuntime(&sink, slog.Default()).Observe(t.Context(), "conversation", "", IntegrityChecked{
		Conversation: "conversation", Stage: "resume", Disposition: "blocked", Severity: "unsafe",
		Codes: map[string]int{"orphan_tool_result": 2, "interrupted_turn": 1},
	})
	if len(sink) != 1 || sink[0].Kind != runtimeevents.KindAgentDelta {
		t.Fatalf("events %+v", sink)
	}
	var p struct {
		Phase, Stage, Disposition, Severity string
		Codes                               map[string]int
		Text                                *string
	}
	if err := json.Unmarshal(sink[0].Payload, &p); err != nil {
		t.Fatal(err)
	}
	if p.Phase != "integrity" || p.Stage != "resume" || p.Disposition != "blocked" || p.Severity != "unsafe" ||
		p.Codes["orphan_tool_result"] != 2 || p.Codes["interrupted_turn"] != 1 || p.Text != nil {
		t.Fatalf("payload %s", sink[0].Payload)
	}
}

func TestRuntimeBasePromptEvent(t *testing.T) {
	var sink recordSink
	runtime := NewRuntime(&sink, slog.Default())
	builtin := BasePrompt{Source: "builtin", Digest: "0123456789ab", Tokens: 600}
	replaced := BasePrompt{Source: "file variant.md", Digest: "ba9876543210", Tokens: 40}
	// Once per session, then again only when it changes.
	for _, base := range []BasePrompt{builtin, builtin, replaced} {
		runtime.Observe(t.Context(), "conversation", "turn", SlotsAssembled{BasePrompt: base})
	}
	if len(sink) != 2 {
		t.Fatalf("events %+v", sink)
	}
	for i, want := range []BasePrompt{builtin, replaced} {
		var p struct {
			Phase, Source, Digest string
			Tokens                int
		}
		if err := json.Unmarshal(sink[i].Payload, &p); err != nil {
			t.Fatal(err)
		}
		if sink[i].Kind != runtimeevents.KindAgentDelta || p.Phase != "base_prompt" || p.Source != want.Source || p.Digest != want.Digest || p.Tokens != want.Tokens {
			t.Fatalf("event %d: %s %s", i, sink[i].Kind, sink[i].Payload)
		}
	}
}
