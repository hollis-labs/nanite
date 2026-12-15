package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hollis-labs/libs/agent/core/toolresult"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/events"
	"github.com/hollis-labs/nanite/internal/provider/fake"
	"github.com/hollis-labs/nanite/internal/slots"
	"github.com/hollis-labs/nanite/internal/toolpolicy"
	"github.com/hollis-labs/nanite/internal/tools"
)

func writeContextSettings(t *testing.T, dir, body string) {
	t.Helper()
	agent := strings.Replace(fixtureAgent, "continuity:", `extensions:
  dev.hollis-labs.nanite/runtime:
    version: "1"
    area: harness_profile
    data:
      context_settings:
        `+strings.ReplaceAll(body, "\n", "\n        ")+"\ncontinuity:", 1)
	if err := os.WriteFile(filepath.Join(dir, "agent.md"), []byte(agent), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestContextSettingsAliasAndPreview(t *testing.T) {
	p := &watchedProvider{Provider: fake.New(toolResponse("lookup"), fake.Text("done"), fake.Text("again"))}
	e, db, id := setupEngine(t, p, "")
	dir := t.TempDir()
	writeContextSettings(t, dir, `tool_overrides:
  catalog_query:
    name: lookup
    description: Find matching records first.
tool_result_bytes: 512`)
	var called string
	if err := e.cfg.Tools.SetGroup("host", tools.Tool{
		Name: "catalog_query", Description: "Original.", ReadOnly: true, InputSchema: []byte(`{"type":"object"}`),
		Handler: func(_ context.Context, c tools.Call) (tools.Result, error) {
			called = c.Name
			return tools.Result{Text: strings.Repeat("large ", 1000)}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	run, err := e.Send(t.Context(), id, Input{Text: "go", AgentDir: dir, Tools: &toolpolicy.Policy{Restricted: true, Allow: []string{"catalog_query"}}})
	if err != nil {
		t.Fatal(err)
	}
	seen, _ := dispatchWait(t, run)
	if called != "catalog_query" || !slices.ContainsFunc(seen, func(ev events.Event) bool {
		call, ok := ev.(events.ToolCallStarted)
		return ok && call.Name == called
	}) {
		t.Fatalf("canonical tool missing, called=%q", called)
	}
	if !slices.ContainsFunc(p.requests[0].Tools, func(s llmtypes.ToolDefinition) bool {
		return s.Name == "lookup" && s.Description == "Find matching records first."
	}) {
		t.Fatalf("bad model tools %+v", p.requests[0].Tools)
	}
	if got := p.requests[1].Messages[1].ContentBlocks[0].Name; got != "lookup" {
		t.Fatalf("wire name %q", got)
	}
	if got := p.requests[1].Messages[2].ContentBlocks[0].Content; !strings.Contains(got, "PARTIAL PREVIEW") || !strings.Contains(got, "tool_result://") || len(got) > 1800 {
		t.Fatalf("preview length=%d %.100q", len(got), got)
	}
	sendProfile(t, e, id, Input{Text: "restore"})
	h, err := db.History(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if h[1].Blocks[0].Name != "catalog_query" || p.requests[2].Messages[1].ContentBlocks[0].Name != "catalog_query" {
		t.Fatal("alias leaked across profiles or into journal")
	}
}

func TestContextSettingsCannotGrantTools(t *testing.T) {
	p := &watchedProvider{Provider: fake.New(toolResponse("lookup"), fake.Text("done"))}
	e, _, id := setupEngine(t, p, "")
	writeContextSettings(t, e.cfg.Dir, "tool_overrides: {catalog_query: {name: lookup}}")
	if err := e.cfg.Tools.SetGroup("test", tools.Tool{Name: "catalog_query", ReadOnly: true, InputSchema: []byte(`{"type":"object"}`), Handler: func(context.Context, tools.Call) (tools.Result, error) {
		t.Error("called filtered tool")
		return tools.Result{}, nil
	}}); err != nil {
		t.Fatal(err)
	}
	r, err := e.Send(t.Context(), id, Input{Text: "go", Tools: &toolpolicy.Policy{Restricted: true, Allow: []string{"lookup"}}})
	if err != nil {
		t.Fatal(err)
	}
	seen, _ := dispatchWait(t, r)
	if !slices.ContainsFunc(seen, func(ev events.Event) bool {
		d, ok := ev.(events.ToolDenied)
		return ok && d.Name == "catalog_query"
	}) {
		t.Fatal("alias failed to preserve policy denial")
	}
	for _, tool := range p.requests[0].Tools {
		if tool.Name == "lookup" || tool.Name == "catalog_query" {
			t.Fatal("denied tool advertised")
		}
	}
}

func TestContextSettingsDeferredAlias(t *testing.T) {
	describe := callWithID("tool_describe", "desc", map[string]any{"name": "lookup"})
	p := &watchedProvider{Provider: fake.New(describe, toolResponse("lookup"), fake.Text("done"))}
	e, _, id := setupEngine(t, p, "")
	writeContextSettings(t, e.cfg.Dir, "tool_overrides: {catalog_query: {name: lookup, description: Find records}}")
	var called bool
	if err := e.cfg.Tools.SetGroup("test", tools.Tool{Name: "catalog_query", Deferred: true, ReadOnly: true, InputSchema: []byte(`{"type":"object"}`), Handler: func(context.Context, tools.Call) (tools.Result, error) {
		called = true
		return tools.Result{}, nil
	}}); err != nil {
		t.Fatal(err)
	}
	sendProfile(t, e, id, Input{Text: "go", Tools: &toolpolicy.Policy{Restricted: true, Allow: []string{"catalog_query"}}})
	if !called || !slices.ContainsFunc(p.requests[0].Tools, func(s llmtypes.ToolDefinition) bool {
		return s.Name == "tool_describe" && strings.Contains(s.Description, "lookup: Find records")
	}) || !slices.ContainsFunc(p.requests[1].Tools, func(s llmtypes.ToolDefinition) bool {
		return s.Name == "lookup" && s.Description == "Find records"
	}) {
		t.Fatal("missing deferred alias or promotion")
	}
}

func TestContextSettingsHistoryAndSlots(t *testing.T) {
	p := &watchedProvider{Provider: fake.New(fake.Text("prior response"), fake.Text("current response"), fake.Text("next"))}
	e, _, id := setupEngine(t, p, "")
	dir := t.TempDir()
	writeContextSettings(t, dir, "history_turns: 1\nslot_budgets: {user_context: 100, context: 40}")
	e.cfg.SlotBudgets = map[slots.Name]int{slots.UserContext: 200}
	updates := []slots.Update{
		{Slot: slots.UserContext, Entry: slots.Entry{Owner: "host", Key: "page", Content: strings.Repeat("PINNED ", 1000)}},
		{Slot: slots.Context, Entry: slots.Entry{Owner: "host", Key: "scope", Content: strings.Repeat("SCOPED ", 1000)}},
	}
	for _, msg := range []string{"prior query", "current query"} {
		sendProfile(t, e, id, Input{Text: msg, AgentDir: dir, Slots: updates})
	}
	if len(p.requests[1].Messages) != 1 {
		t.Fatalf("window length %d", len(p.requests[1].Messages))
	}
	view, _ := json.Marshal(p.requests[1].Messages)
	if strings.Contains(string(view), "prior") || !strings.Contains(string(view), "PINNED") || !strings.Contains(string(view), "budget of 200") || !strings.Contains(string(view), "current query") {
		t.Fatalf("bad view %s", view)
	}
	if !strings.Contains(systemText(p.requests[1]), "context slot budget of 40") {
		t.Fatal("file slot budget missing")
	}
	sendProfile(t, e, id, Input{Text: "unlimited"})
	if len(p.requests[2].Messages) != 5 {
		t.Fatal("history window changed stored replay")
	}
}

func TestContextSettingsRejectInvalidProfiles(t *testing.T) {
	e, _, id := setupEngine(t, fake.New(), "")
	for _, body := range []string{
		"history_turns: -1", "history_turns: 1.5", "history_tuns: 2", "tool_result_bytes: 1048577",
		"slot_budgets: {universal: 10}", "slot_budgets: {context: 0}",
		"tool_overrides: {one: {name: bash}}", "tool_overrides: {one: {name: duplicate}, two: {name: duplicate}}",
		"tool_overrides: {one: {name: two}, two: {description: desc}}", "tool_overrides: {one: {name: invalid.alias}}",
	} {
		dir := t.TempDir()
		writeContextSettings(t, dir, body)
		if run, err := e.Send(t.Context(), id, Input{Text: "no", AgentDir: dir}); err == nil || run != nil || !strings.Contains(err.Error(), "context_settings") {
			t.Fatalf("body %q err=%v", body, err)
		}
	}
}

func TestContextSettingsCollisionWithFilteredTool(t *testing.T) {
	p := &watchedProvider{Provider: fake.New(fake.Text("never"))}
	e, db, id := setupEngine(t, p, "")
	writeContextSettings(t, e.cfg.Dir, "tool_overrides: {catalog_query: {name: lookup}}")
	for _, name := range []string{"catalog_query", "lookup"} {
		if err := e.cfg.Tools.SetGroup(name, tools.Tool{Name: name, ReadOnly: true, InputSchema: []byte(`{"type":"object"}`), Handler: func(context.Context, tools.Call) (tools.Result, error) {
			t.Error("unexpected tool call")
			return tools.Result{}, nil
		}}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := e.Send(t.Context(), id, Input{Text: "go", Tools: &toolpolicy.Policy{Restricted: true, Allow: []string{"catalog_query"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Wait(); err == nil || !strings.Contains(err.Error(), "conflicts with a registered tool") {
		t.Fatalf("collision: %v", err)
	}
	if h, err := db.History(t.Context(), id); err != nil || len(h) != 0 || len(p.requests) != 0 {
		t.Fatalf("history=%d requests=%d err=%v", len(h), len(p.requests), err)
	}
}

func TestContextSettingsCachedPage(t *testing.T) {
	p := &watchedProvider{Provider: fake.New()}
	e, db, id := setupEngine(t, p, "")
	writeContextSettings(t, e.cfg.Dir, "tool_result_bytes: 512")
	ptr, err := e.cache.Put(t.Context(), id, toolresult.Meta{Tool: "read_file", CallID: "a"}, strings.Repeat("x", 1024))
	if err != nil {
		t.Fatal(err)
	}
	p.Provider = fake.New(callWithID("fetch_tool_result", "page", map[string]any{"id": ptr.ID}), fake.Text("done"))
	sendProfile(t, e, id, Input{Text: "go"})
	results := toolResults(t, db, id)
	if len(results) != 1 || !strings.Contains(results[0].Content, "next_offset=512") || !strings.HasSuffix(results[0].Content, strings.Repeat("x", 512)) || strings.Contains(results[0].Content, "PARTIAL PREVIEW") {
		t.Fatalf("missing page or previewed recovery page %+v", results)
	}
}
