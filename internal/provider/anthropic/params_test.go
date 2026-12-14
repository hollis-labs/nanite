package anthropic

import (
	"encoding/json"
	"strings"
	"testing"

	sdk "github.com/anthropics/anthropic-sdk-go"
	llmcontracts "github.com/hollis-labs/libs/llm/core/llmcontracts"
	llmtypes "github.com/hollis-labs/libs/llm/core/llmtypes"

	ctxpkg "github.com/hollis-labs/libs/agent/core/context"
)

// TestBuildSystemBlocks_NoSlotsNoCache asserts the simple case: a single
// system prompt becomes one TextBlockParam without cache_control when the
// plan has System=false.
func TestBuildSystemBlocks_NoSlotsNoCache(t *testing.T) {
	c := New()
	out := c.buildSystemBlocks(llmtypes.ChatRequest{SystemPrompt: "you are helpful"}, cachePlan{})
	if len(out) != 1 {
		t.Fatalf("len(out)=%d want 1", len(out))
	}
	if out[0].Text != "you are helpful" {
		t.Fatalf("text=%q want 'you are helpful'", out[0].Text)
	}
	// Marshal and confirm no cache_control marker.
	data, _ := json.Marshal(out[0])
	if strings.Contains(string(data), "cache_control") {
		t.Fatalf("did not expect cache_control without plan.System, got: %s", data)
	}
}

func TestBuildSystemBlocks_WithSystemHint(t *testing.T) {
	c := New()
	c.SetCacheHints([]llmcontracts.CacheHint{{Position: "system"}})
	req := llmtypes.ChatRequest{SystemPrompt: "you are helpful"}
	out := c.buildSystemBlocks(req, c.planCacheMarkers(req))
	if len(out) != 1 {
		t.Fatalf("len(out)=%d want 1", len(out))
	}
	data, _ := json.Marshal(out[0])
	if !strings.Contains(string(data), `"cache_control":{`) {
		t.Fatalf("expected cache_control marker, got: %s", data)
	}
	if !strings.Contains(string(data), `"type":"ephemeral"`) {
		t.Fatalf("expected ephemeral type, got: %s", data)
	}
}

func TestBuildSystemBlocks_EmptyReturnsNil(t *testing.T) {
	c := New()
	out := c.buildSystemBlocks(llmtypes.ChatRequest{}, cachePlan{})
	if out != nil {
		t.Fatalf("expected nil for empty system + no slots, got %v", out)
	}
}

func TestBuildSystemBlocks_SlotBlocksUnchangedGetCache(t *testing.T) {
	c := New()
	// Need the "system" hint set so plan.SlotMarkers is populated
	// (slot markers are mutually gated by plan.System per cachePlan).
	c.SetCacheHints([]llmcontracts.CacheHint{{Position: "system"}})
	req := llmtypes.ChatRequest{
		SystemPrompt: "system base",
		SlotBlocks: []llmtypes.SlotBlock{
			// SlotUniversal is in stablePrefixSlotPriority — eligible to mark.
			{Name: ctxpkg.SlotUniversal, Content: "stable content", Changed: false},
			// "volatile" is Changed AND not in priority — breaks the run.
			{Name: "volatile", Content: "volatile content", Changed: true},
		},
	}
	out := c.buildSystemBlocks(req, c.planCacheMarkers(req))
	if len(out) != 3 {
		t.Fatalf("expected 3 blocks (base + 2 slots), got %d", len(out))
	}
	// Layout: [base, universal, volatile].
	// The base block carries cache_control (plan.System=true).
	// The Universal slot (unchanged, priority) gets a slot marker.
	// The volatile slot (Changed=true) does NOT.
	stable, _ := json.Marshal(out[1])
	volatile, _ := json.Marshal(out[2])
	if !strings.Contains(string(stable), "cache_control") {
		t.Fatalf("Universal slot should have cache_control, got: %s", stable)
	}
	if strings.Contains(string(volatile), "cache_control") {
		t.Fatalf("changed slot should NOT have cache_control, got: %s", volatile)
	}
}

// TestBuildSystemBlocks_MarksOnlySlotsInPlan asserts that buildSystemBlocks
// honors plan.SlotMarkers by name — only slots whose name appears in the
// list get markers; other slots (even if unchanged) stay unmarked. This
// is the load-bearing W3 (CW-20260512-0109) contract: marker placement is
// codified in cache_plan.go and consumed by name here.
func TestBuildSystemBlocks_MarksOnlySlotsInPlan(t *testing.T) {
	c := New()
	req := llmtypes.ChatRequest{
		SystemPrompt: "base",
		SlotBlocks: []llmtypes.SlotBlock{
			{Name: "a", Content: "a-chgd", Changed: true},
			{Name: "b", Content: "b-unchgd", Changed: false},
			{Name: ctxpkg.SlotUniversal, Content: "uni", Changed: false},
			{Name: ctxpkg.SlotSystem, Content: "sys", Changed: false},
			{Name: "e", Content: "e-unchgd", Changed: false},
		},
	}
	// Plan explicitly marks Universal + System only.
	plan := cachePlan{SlotMarkers: []string{ctxpkg.SlotUniversal, ctxpkg.SlotSystem}}
	out := c.buildSystemBlocks(req, plan)
	// 1 system + 5 slot blocks = 6.
	if len(out) != 6 {
		t.Fatalf("len(out)=%d want 6", len(out))
	}
	// Layout: [base, a, b, universal, system, e].
	// Markers expected on indices 3 (universal) and 4 (system) only.
	expectMarker := map[int]bool{3: true, 4: true}
	for i := 1; i <= 5; i++ {
		data, _ := json.Marshal(out[i])
		hasMarker := strings.Contains(string(data), "cache_control")
		want := expectMarker[i]
		if hasMarker != want {
			t.Errorf("block %d cache_control=%v want %v: %s", i, hasMarker, want, data)
		}
	}
}

// TestBuildSystemBlocks_NoSlotMarkerWhenPlanEmpty asserts that with
// plan.SlotMarkers empty, no slot gets a marker regardless of Changed.
func TestBuildSystemBlocks_NoSlotMarkerWhenPlanEmpty(t *testing.T) {
	c := New()
	req := llmtypes.ChatRequest{
		SystemPrompt: "base",
		SlotBlocks: []llmtypes.SlotBlock{
			{Name: "a", Content: "a", Changed: false},
			{Name: "b", Content: "b", Changed: false},
		},
	}
	out := c.buildSystemBlocks(req, cachePlan{})
	if len(out) != 3 {
		t.Fatalf("len(out)=%d want 3", len(out))
	}
	for i, blk := range out {
		data, _ := json.Marshal(blk)
		if strings.Contains(string(data), "cache_control") {
			t.Errorf("block %d unexpected cache_control with plan={}: %s", i, data)
		}
	}
}

// TestBuildMessages_HonorsReducedRecentMessageCount asserts that the
// builder uses plan.RecentMessages (the budget-enforced count) rather than
// the raw hint count. Set 3 recent_message hints on the client but pass a
// plan with RecentMessages=1, and only the LAST user message should be
// marked.
func TestBuildMessages_HonorsReducedRecentMessageCount(t *testing.T) {
	c := New()
	c.SetCacheHints([]llmcontracts.CacheHint{
		{Position: "recent_message", Index: 0},
		{Position: "recent_message", Index: 1},
		{Position: "recent_message", Index: 2},
	})
	msgs := []llmtypes.ChatMessage{
		{Role: "user", Content: "first"},
		{Role: "user", Content: "second"},
		{Role: "user", Content: "third"},
	}
	plan := cachePlan{RecentMessages: 1}
	out := c.buildMessages(msgs, plan)
	if len(out) != 3 {
		t.Fatalf("len(out)=%d want 3", len(out))
	}
	first, _ := json.Marshal(out[0])
	second, _ := json.Marshal(out[1])
	third, _ := json.Marshal(out[2])
	if strings.Contains(string(first), "cache_control") {
		t.Errorf("first user msg unexpectedly cached: %s", first)
	}
	if strings.Contains(string(second), "cache_control") {
		t.Errorf("second user msg unexpectedly cached: %s", second)
	}
	if !strings.Contains(string(third), "cache_control") {
		t.Errorf("third user msg missing cache_control: %s", third)
	}
}

func TestBuildTools_EmptyReturnsNil(t *testing.T) {
	c := New()
	out := c.buildTools(nil, cachePlan{})
	if out != nil {
		t.Fatalf("expected nil for empty tools, got %v", out)
	}
}

func TestBuildTools_NoCacheHint(t *testing.T) {
	c := New()
	tools := []llmtypes.ToolDefinition{
		{Name: "t1", Description: "first", InputSchema: map[string]any{"type": "object"}},
		{Name: "t2", Description: "second", InputSchema: map[string]any{"type": "object"}},
	}
	out := c.buildTools(tools, cachePlan{})
	if len(out) != 2 {
		t.Fatalf("len(out)=%d want 2", len(out))
	}
	for i, ut := range out {
		data, _ := json.Marshal(ut)
		if strings.Contains(string(data), "cache_control") {
			t.Fatalf("tool %d unexpected cache_control: %s", i, data)
		}
	}
}

func TestBuildTools_WithCacheHintMarksLast(t *testing.T) {
	c := New()
	c.SetCacheHints([]llmcontracts.CacheHint{{Position: "tools"}})
	tools := []llmtypes.ToolDefinition{
		{Name: "t1", Description: "first", InputSchema: map[string]any{"type": "object"}},
		{Name: "t2", Description: "second", InputSchema: map[string]any{"type": "object"}},
	}
	out := c.buildTools(tools, c.planCacheMarkers(llmtypes.ChatRequest{}))
	if len(out) != 2 {
		t.Fatalf("len(out)=%d want 2", len(out))
	}
	first, _ := json.Marshal(out[0])
	last, _ := json.Marshal(out[1])
	if strings.Contains(string(first), "cache_control") {
		t.Fatalf("first tool should NOT have cache_control: %s", first)
	}
	if !strings.Contains(string(last), "cache_control") {
		t.Fatalf("last tool should have cache_control: %s", last)
	}
}

func TestBuildTools_StrictPassThrough(t *testing.T) {
	c := New()
	strictTrue := true
	tools := []llmtypes.ToolDefinition{
		{Name: "t1", Description: "always validated", InputSchema: map[string]any{}, Strict: &strictTrue},
		{Name: "t2", Description: "default mode", InputSchema: map[string]any{}},
	}
	out := c.buildTools(tools, cachePlan{})
	first, _ := json.Marshal(out[0])
	second, _ := json.Marshal(out[1])
	if !strings.Contains(string(first), `"strict":true`) {
		t.Fatalf("strict=true tool missing strict marker: %s", first)
	}
	if strings.Contains(string(second), `"strict"`) {
		t.Fatalf("default-strict tool should not emit strict key: %s", second)
	}
}

func TestBuildMessages_RecentMessageCacheCount(t *testing.T) {
	c := New()
	c.SetCacheHints([]llmcontracts.CacheHint{
		{Position: "recent_message", Index: 0},
		{Position: "recent_message", Index: 1},
	})
	msgs := []llmtypes.ChatMessage{
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: "answer1"},
		{Role: "user", Content: "second"},
		{Role: "assistant", Content: "answer2"},
		{Role: "user", Content: "third"},
	}
	out := c.buildMessages(msgs, c.planCacheMarkers(llmtypes.ChatRequest{}))
	if len(out) != 5 {
		t.Fatalf("len(out)=%d want 5", len(out))
	}
	// Only the last 2 user messages (indices 2 + 4) should have cache_control.
	idxThird, _ := json.Marshal(out[4])
	idxSecond, _ := json.Marshal(out[2])
	idxFirst, _ := json.Marshal(out[0])
	if !strings.Contains(string(idxThird), "cache_control") {
		t.Fatalf("third user msg missing cache_control: %s", idxThird)
	}
	if !strings.Contains(string(idxSecond), "cache_control") {
		t.Fatalf("second user msg missing cache_control: %s", idxSecond)
	}
	if strings.Contains(string(idxFirst), "cache_control") {
		t.Fatalf("first user msg should NOT have cache_control: %s", idxFirst)
	}
}

func TestBuildMessages_ToolUseAndResultRoundtrip(t *testing.T) {
	c := New()
	input := map[string]any{"query": "weather"}
	msgs := []llmtypes.ChatMessage{
		{
			Role: "assistant",
			ContentBlocks: []llmtypes.ContentBlock{
				{Type: "text", Text: "let me check"},
				{Type: "tool_use", ID: "tu_1", Name: "weather", Input: &input},
			},
		},
		{
			Role: "user",
			ContentBlocks: []llmtypes.ContentBlock{
				{Type: "tool_result", ToolUseID: "tu_1", Content: "sunny, 72F"},
			},
		},
	}
	out := c.buildMessages(msgs, cachePlan{})
	if len(out) != 2 {
		t.Fatalf("len(out)=%d want 2", len(out))
	}
	// Verify tool_use round-trips correctly.
	data, _ := json.Marshal(out[0])
	if !strings.Contains(string(data), `"type":"tool_use"`) ||
		!strings.Contains(string(data), `"id":"tu_1"`) ||
		!strings.Contains(string(data), `"name":"weather"`) {
		t.Fatalf("tool_use roundtrip failed: %s", data)
	}
	// Verify tool_result round-trips correctly.
	data, _ = json.Marshal(out[1])
	if !strings.Contains(string(data), `"type":"tool_result"`) ||
		!strings.Contains(string(data), `"tool_use_id":"tu_1"`) ||
		!strings.Contains(string(data), "sunny, 72F") {
		t.Fatalf("tool_result roundtrip failed: %s", data)
	}
}

func TestBuildMessages_ThinkingBlocksRequireSignature(t *testing.T) {
	c := New()
	msgs := []llmtypes.ChatMessage{
		{
			Role: "assistant",
			ContentBlocks: []llmtypes.ContentBlock{
				{Type: "thinking", Text: "reasoning text", Signature: "sig123"},
				{Type: "thinking", Text: "no signature"},
				{Type: "text", Text: "answer"},
			},
		},
	}
	out := c.buildMessages(msgs, cachePlan{})
	if len(out) != 1 {
		t.Fatalf("len(out)=%d want 1", len(out))
	}
	// Marshal and check thinking with signature is included; bare thinking is dropped.
	data, _ := json.Marshal(out[0])
	if !strings.Contains(string(data), "reasoning text") {
		t.Fatalf("expected signed thinking block: %s", data)
	}
	if strings.Contains(string(data), "no signature") {
		t.Fatalf("unsigned thinking block should be dropped: %s", data)
	}
}

func TestBuildMessageParams_Reasoning(t *testing.T) {
	c := New()
	c.SetAPIKey("test-key")
	cfg := llmcontracts.ReasoningConfig{
		Enabled:      true,
		BudgetTokens: 4096,
		BetasHeader:  InterleavedThinkingBetaHeader,
	}
	params := c.buildMessageParams(
		llmtypes.ChatRequest{
			Messages: []llmtypes.ChatMessage{{Role: "user", Content: "hi"}},
		},
		"claude-sonnet-4-5-20250930",
		true, // interleavedThinking
		cfg,
	)
	data, _ := json.Marshal(params)
	if !strings.Contains(string(data), `"thinking":{`) {
		t.Fatalf("expected thinking config, got: %s", data)
	}
	if !strings.Contains(string(data), `"budget_tokens":4096`) {
		t.Fatalf("expected budget_tokens=4096, got: %s", data)
	}
}

func TestComputeCacheablePrefixBytes_NoMarkerReturnsZero(t *testing.T) {
	hints := []llmcontracts.CacheHint{{Position: "system"}}
	got := computeCacheablePrefixBytes([]byte(`{"hello":"world"}`), hints)
	if got != 0 {
		t.Fatalf("expected 0 without marker, got %d", got)
	}
}

func TestComputeCacheablePrefixBytes_NoHintsReturnsZero(t *testing.T) {
	got := computeCacheablePrefixBytes([]byte(`{"cache_control":{"type":"ephemeral"}}`), nil)
	if got != 0 {
		t.Fatalf("expected 0 without hints, got %d", got)
	}
}

func TestComputeCacheablePrefixBytes_FindsLastMarker(t *testing.T) {
	payload := []byte(`{"x":1,"cache_control":{"type":"ephemeral"},"y":2,"cache_control":{"type":"ephemeral"},"z":3}`)
	hints := []llmcontracts.CacheHint{{Position: "system"}}
	got := computeCacheablePrefixBytes(payload, hints)
	if got <= 0 {
		t.Fatalf("expected positive offset, got %d", got)
	}
	// The last marker should be near the end of the payload.
	if got < len(payload)/2 {
		t.Fatalf("expected last marker (>= half), got %d", got)
	}
}

func TestExtractSchemaProperties_HandlesMap(t *testing.T) {
	props := map[string]any{"foo": map[string]any{"type": "string"}}
	schema := map[string]any{"type": "object", "properties": props}
	got := extractSchemaProperties(schema)
	if got == nil {
		t.Fatal("expected non-nil properties")
	}
}

func TestExtractSchemaRequired_StringSlice(t *testing.T) {
	schema := map[string]any{"required": []string{"a", "b"}}
	got := extractSchemaRequired(schema)
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("got %v", got)
	}
}

func TestExtractSchemaRequired_AnySlice(t *testing.T) {
	schema := map[string]any{"required": []any{"x", "y", 42}}
	got := extractSchemaRequired(schema)
	// 42 is not a string, so should be filtered out.
	if len(got) != 2 || got[0] != "x" || got[1] != "y" {
		t.Fatalf("got %v", got)
	}
}

func TestResolveModel(t *testing.T) {
	// Explicit model is preserved.
	got, err := resolveModel(llmtypes.ChatRequest{Model: "explicit"})
	if err != nil {
		t.Fatalf("explicit model errored: %v", err)
	}
	if got != "explicit" {
		t.Fatalf("explicit model not preserved: %q", got)
	}

	// CW-20260526-0003: empty model now errors rather than silently
	// defaulting. Upstream callers must resolve via the store.
	if _, err := resolveModel(llmtypes.ChatRequest{}); err == nil {
		t.Fatalf("expected ErrModelRequired for empty model, got nil")
	}
}

func TestResolveMaxTokens_FallsBack(t *testing.T) {
	c := New()
	if got := c.resolveMaxTokens(llmtypes.ChatRequest{MaxTokens: 100}); got != 100 {
		t.Fatalf("explicit max_tokens not preserved: %d", got)
	}
	if got := c.resolveMaxTokens(llmtypes.ChatRequest{Model: "claude-sonnet-5-5"}); got != DefaultMaxTokens || DefaultMaxTokens != 32768 {
		t.Fatalf("expected default max tokens 32768, got %d", got)
	}
	// A model known to allow less gets its own limit.
	for model, want := range map[string]int64{"claude-opus-4-1-20250805": 32000, "claude-opus-4-20250514": 32000, "claude-3-5-haiku-20241022": 8192,
		"claude-3-haiku-20240307": 4096, "claude-opus-4-5": 32768, "claude-sonnet-4-5": 32768} {
		if got := c.resolveMaxTokens(llmtypes.ChatRequest{Model: model}); got != want {
			t.Errorf("%s: %d, want %d", model, got, want)
		}
	}
	// max_output_tokens_fallback replaces the default, still lowered for a
	// model known to allow less.
	c.SetMaxTokensFallback(64000)
	if got := c.resolveMaxTokens(llmtypes.ChatRequest{Model: "claude-sonnet-5-5"}); got != 64000 {
		t.Fatalf("configured fallback: %d", got)
	}
	if got := c.resolveMaxTokens(llmtypes.ChatRequest{Model: "claude-3-5-sonnet-20241022"}); got != 8192 {
		t.Fatalf("configured fallback for an older model: %d", got)
	}
}

func TestSetRateLimitTPMReseedsTheTracker(t *testing.T) {
	c := New()
	before := c.RateTracker
	c.SetRateLimitTPM(0)
	if c.RateTracker != before {
		t.Fatal("zero replaced the tracker")
	}
	c.SetRateLimitTPM(400_000)
	if c.RateTracker == before || c.RateTracker == nil {
		t.Fatal("the tracker was not reseeded")
	}
}

func TestBuildMessageParams_EndToEnd_SlotsAndToolsPreserveRecentMessages(t *testing.T) {
	c := New()
	req := llmtypes.ChatRequest{
		Model: "claude-sonnet-4-20250514",
		SlotBlocks: []llmtypes.SlotBlock{
			{Name: ctxpkg.SlotUniversal, Content: "universal rules", Changed: false},
			{Name: ctxpkg.SlotSystem, Content: "system persona", Changed: false},
		},
		Tools: []llmtypes.ToolDefinition{
			{Name: "dev_read", Description: "read file"},
		},
		Messages: []llmtypes.ChatMessage{
			{Role: "user", Content: "hello"},
			{Role: "assistant", Content: "calling tool"},
			{Role: "user", Content: "tool result output"},
		},
		CacheHints: llmcontracts.DefaultCacheStrategy(),
	}

	params := c.buildMessageParams(req, "claude-sonnet-4-20250514", false, llmcontracts.ReasoningConfig{})
	data, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("failed to marshal params: %v", err)
	}
	markerCount := strings.Count(string(data), `"cache_control":{`)
	if markerCount != 4 { // Universal (1) + Tools (1) + 2 user messages (2) = 4
		t.Fatalf("expected exactly 4 cache markers on wire, got %d: %s", markerCount, data)
	}

	// Verify Universal has cache_control
	universalData, _ := json.Marshal(params.System[0])
	if !strings.Contains(string(universalData), "cache_control") {
		t.Fatalf("Universal slot missing cache_control: %s", universalData)
	}

	// Verify Tool has cache_control
	toolData, _ := json.Marshal(params.Tools[0])
	if !strings.Contains(string(toolData), "cache_control") {
		t.Fatalf("Tool missing cache_control: %s", toolData)
	}

	// Verify last user message has cache_control
	lastMsgData, _ := json.Marshal(params.Messages[2])
	if !strings.Contains(string(lastMsgData), "cache_control") {
		t.Fatalf("last message missing cache_control: %s", lastMsgData)
	}
}

// TestBuildSystemBlocks_MarkerCountMatchesPlannedBudget is the regression for
// the 400 "A maximum of 4 blocks with cache_control may be provided. Found 5".
//
// planCacheMarkersWithHints budgets staticCount as len(plan.SlotMarkers),
// falling back to 1 only when that is empty — i.e. the prefix block and the
// slot markers are alternatives, never both. buildSystemBlocks used to mark
// the prefix whenever plan.System was set, so a request carrying a non-empty
// extraSystemPrefix alongside two slot markers put three markers on the wire
// where the planner had counted two. Add tools and one recent message and the
// request is refused outright.
//
// The shape below is the real one: a dynamic per-turn prefix, both stable
// prefix slots unchanged, and the system hint active.
func TestBuildSystemBlocks_MarkerCountMatchesPlannedBudget(t *testing.T) {
	c := New()
	req := llmtypes.ChatRequest{
		SystemPrompt: "per-turn prefix that changes every turn",
		SlotBlocks: []llmtypes.SlotBlock{
			{Name: ctxpkg.SlotUniversal, Content: "universal", Changed: false},
			{Name: ctxpkg.SlotSystem, Content: "system", Changed: false},
		},
	}
	plan := planCacheMarkersWithHints(req, []llmcontracts.CacheHint{{Position: "system"}})
	if len(plan.SlotMarkers) != 2 {
		t.Fatalf("precondition: SlotMarkers=%v want both stable slots", plan.SlotMarkers)
	}

	got := 0
	for _, b := range c.buildSystemBlocks(req, plan) {
		data, _ := json.Marshal(b)
		if strings.Contains(string(data), `"cache_control":{`) {
			got++
		}
	}

	// What the planner budgeted for this section.
	want := len(plan.SlotMarkers)
	if want == 0 && plan.System {
		want = 1
	}
	if got != want {
		t.Errorf("cache_control markers on the wire = %d, planner budgeted %d — "+
			"the builder must not spend markers the planner did not count", got, want)
	}
}

// TestBuildMessages_DropsContentlessMessages is the regression for 400
// "messages.3.content: Field required".
//
// An assistant turn whose whole reply was a ```nanite-envelope fence has the
// fence lifted out for rendering, which leaves Content empty and no
// ContentBlocks. That message renders correctly — the card is the point — and
// then makes the NEXT request invalid, so the error lands a turn after the
// message that caused it.
func TestBuildMessages_DropsContentlessMessages(t *testing.T) {
	c := New()
	msgs := []llmtypes.ChatMessage{
		{Role: "user", Content: "what are my balances?"},
		{Role: "assistant", Content: "here they are"},
		{Role: "user", Content: "I would like to take some time off"},
		{Role: "assistant", Content: ""}, // reply was a card, nothing else
		{Role: "user", Content: "I'd like to request vacation"},
	}
	out := c.buildMessages(msgs, cachePlan{})

	if len(out) != 4 {
		t.Fatalf("len(out)=%d want 4 — the content-less assistant turn should be dropped", len(out))
	}
	for i, m := range out {
		if len(m.Content) == 0 {
			t.Errorf("message %d has no content; Anthropic rejects the whole request for this", i)
		}
	}
}

// CW-20260929-0012 #1: the model's real output limit replaces the flat cap.

// Non-streaming requests must stay under the SDK's ten-minute rule, so an unset
// value is capped at 16,384 even when the model and the fallback allow more.
func TestNonStreamingRequest_CapsUnsetMaxTokens(t *testing.T) {
	c := New()
	if got := c.nonStreamingRequest(llmtypes.ChatRequest{Model: "claude-opus-5"}).MaxTokens; got != nonStreamingMaxTokens {
		t.Errorf("unset: got %d, want %d", got, nonStreamingMaxTokens)
	}
	if got := c.nonStreamingRequest(llmtypes.ChatRequest{Model: "claude-opus-5", MaxTokens: 50}).MaxTokens; got != 50 {
		t.Errorf("explicit: got %d, want 50", got)
	}
	if got := c.nonStreamingRequest(llmtypes.ChatRequest{Model: "no-such-model-xyz"}).MaxTokens; got != nonStreamingMaxTokens {
		t.Errorf("unknown: got %d", got)
	}
	c.SetMaxTokensFallback(4000)
	if got := c.nonStreamingRequest(llmtypes.ChatRequest{Model: "claude-opus-5"}).MaxTokens; got != 4000 {
		t.Errorf("a lower fallback: got %d", got)
	}
}

// The value reaches the wire params for the streaming path.

func inputSchemaOf(t *testing.T, tool sdk.ToolUnionParam) map[string]any {
	t.Helper()
	data, err := json.Marshal(tool)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		InputSchema map[string]any `json:"input_schema"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	return got.InputSchema
}

// A tool whose schema has no "properties" key must still reach the API as an
// object with properties, keep its other keywords, and not carry top-level
// anyOf/oneOf/allOf, which the API refuses. The branches' properties are
// folded in, none required.
func TestBuildTools_SchemaWithoutPropertiesIsKept(t *testing.T) {
	c := New()
	schema := map[string]any{
		"type":                 "object",
		"description":          "pick one shape",
		"additionalProperties": false,
		"anyOf": []any{
			map[string]any{"properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []any{"id"}},
			map[string]any{"properties": map[string]any{"name": map[string]any{"type": "string"}}, "required": []any{"name"}},
		},
	}
	out := c.buildTools([]llmtypes.ToolDefinition{{Name: "lookup", InputSchema: schema}}, cachePlan{})
	in := inputSchemaOf(t, out[0])
	if in["type"] != "object" {
		t.Fatalf("type = %v, want object: %v", in["type"], in)
	}
	props, ok := in["properties"].(map[string]any)
	if !ok || len(props) != 2 || props["id"] == nil || props["name"] == nil {
		t.Fatalf("properties = %v, want id and name folded in", in["properties"])
	}
	if _, ok := in["required"]; ok {
		t.Fatalf("required = %v, want none from branches", in["required"])
	}
	for _, k := range []string{"additionalProperties", "description"} {
		if _, ok := in[k]; !ok {
			t.Fatalf("input_schema lost %q: %v", k, in)
		}
	}
	if _, ok := schema["properties"]; ok {
		t.Fatal("the tool's own schema was modified")
	}
}

func TestBuildTools_TopLevelCombinatorsAreNotSent(t *testing.T) {
	c := New()
	for _, k := range []string{"anyOf", "oneOf", "allOf"} {
		schema := map[string]any{
			"type":       "object",
			"properties": map[string]any{"q": map[string]any{"type": "string"}},
			k:            []any{map[string]any{"properties": map[string]any{"q": map[string]any{"type": "integer"}, "n": map[string]any{"type": "integer"}}}},
		}
		in := inputSchemaOf(t, c.buildTools([]llmtypes.ToolDefinition{{Name: "t", InputSchema: schema}}, cachePlan{})[0])
		if _, ok := in[k]; ok {
			t.Fatalf("%s reached the wire: %v", k, in)
		}
		props := in["properties"].(map[string]any)
		if q := props["q"].(map[string]any); q["type"] != "string" {
			t.Fatalf("%s: declared property overridden by branch: %v", k, q)
		}
		if props["n"] == nil {
			t.Fatalf("%s: branch property not folded in: %v", k, props)
		}
		if len(schema["properties"].(map[string]any)) != 1 {
			t.Fatalf("%s: the tool's own properties map was modified", k)
		}
	}
}

func TestBuildTools_EmptySchemaGetsObjectWithProperties(t *testing.T) {
	c := New()
	for _, schema := range []map[string]any{nil, {}, {"type": "object"}} {
		in := inputSchemaOf(t, c.buildTools([]llmtypes.ToolDefinition{{Name: "ping", InputSchema: schema}}, cachePlan{})[0])
		props, ok := in["properties"].(map[string]any)
		if in["type"] != "object" || !ok || len(props) != 0 || len(in) != 2 {
			t.Fatalf("schema %v: got %v", schema, in)
		}
	}
}

func TestBuildTools_SchemaWithPropertiesKeepsOtherKeywords(t *testing.T) {
	c := New()
	schema := map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"q": map[string]any{"$ref": "#/$defs/query"}},
		"required":             []any{"q"},
		"$defs":                map[string]any{"query": map[string]any{"type": "string"}},
		"additionalProperties": false,
	}
	in := inputSchemaOf(t, c.buildTools([]llmtypes.ToolDefinition{{Name: "search", InputSchema: schema}}, cachePlan{})[0])
	if _, ok := in["$defs"].(map[string]any)["query"]; !ok {
		t.Fatalf("$defs lost: %v", in)
	}
	if in["additionalProperties"] != false {
		t.Fatalf("additionalProperties lost: %v", in)
	}
	if req, _ := in["required"].([]any); len(req) != 1 || req[0] != "q" {
		t.Fatalf("required = %v", in["required"])
	}
	if ref := in["properties"].(map[string]any)["q"].(map[string]any)["$ref"]; ref != "#/$defs/query" {
		t.Fatalf("$ref lost: %v", in)
	}
}

func TestBuildTools_AllOfRequiredStaysRequiredAndFoldIsStable(t *testing.T) {
	c := New()
	schema := map[string]any{
		"required": []any{"a"},
		"allOf":    []any{map[string]any{"properties": map[string]any{"b": map[string]any{"type": "string"}}, "required": []any{"b", "a"}}},
		"anyOf":    []any{map[string]any{"properties": map[string]any{"c": map[string]any{"type": "string"}}, "required": []any{"c"}}},
		"oneOf":    []any{map[string]any{"properties": map[string]any{"b": map[string]any{"type": "integer"}}}},
	}
	tools := []llmtypes.ToolDefinition{{Name: "t", InputSchema: schema}}
	first, _ := json.Marshal(c.buildTools(tools, cachePlan{})[0])
	for range 50 {
		again, _ := json.Marshal(c.buildTools(tools, cachePlan{})[0])
		if string(again) != string(first) {
			t.Fatalf("tool JSON not stable:\n%s\n%s", first, again)
		}
	}
	in := inputSchemaOf(t, c.buildTools(tools, cachePlan{})[0])
	req, _ := in["required"].([]any)
	if len(req) != 2 || req[0] != "a" || req[1] != "b" {
		t.Fatalf("required = %v, want [a b]", in["required"])
	}
	if b := in["properties"].(map[string]any)["b"].(map[string]any); b["type"] != "string" {
		t.Fatalf("allOf definition of b should win over oneOf: %v", b)
	}
}
