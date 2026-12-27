package acpagent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	acp "github.com/hollis-labs/libs/agent/acp"
)

// gatewayCall is one request the fake gateway took: the API path and the
// model it named.
type gatewayCall struct{ Path, Model string }

// fakeGateway answers the three wires an LLM gateway serves under one root,
// as the fleet gateway does (https://…/api/llm-gateway): Anthropic Messages
// at <root>/v1/messages, OpenAI Chat Completions at <root>/v1/chat/completions
// and Responses at <root>/v1/responses. Each reply names the wire and model.
type fakeGateway struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls []gatewayCall
	all   []gatewayCall // every call, for the fixture
	// noSession counts calls without X-Station-Session, which the fleet
	// gateway needs (go-glm requires it).
	noSession int
	// bodies are the request bodies, by call, and betas their anthropic-beta
	// headers ("" for none).
	bodies []map[string]any
	betas  []string
}

func newFakeGateway(t *testing.T) *fakeGateway {
	t.Helper()
	g := &fakeGateway{}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGateway) root() string { return g.srv.URL + "/api/llm-gateway" }

func (g *fakeGateway) taken() []gatewayCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.calls
	g.calls = nil
	return out
}

func sseEvent(w http.ResponseWriter, event, data string) {
	if event != "" {
		_, _ = fmt.Fprintf(w, "event: %s\n", event)
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
}

func (g *fakeGateway) serve(w http.ResponseWriter, r *http.Request) {
	var raw map[string]any
	_ = json.NewDecoder(r.Body).Decode(&raw)
	var body struct{ Model string }
	body.Model, _ = raw["model"].(string)
	g.mu.Lock()
	g.bodies = append(g.bodies, raw)
	g.betas = append(g.betas, r.Header.Get("anthropic-beta"))
	g.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/llm-gateway")
	g.mu.Lock()
	g.calls = append(g.calls, gatewayCall{Path: path, Model: body.Model})
	if r.Header.Get("X-Station-Session") == "" {
		g.noSession++
	}
	g.all = append(g.all, gatewayCall{Path: path, Model: body.Model})
	g.mu.Unlock()
	model, _ := json.Marshal(body.Model)
	w.Header().Set("Content-Type", "text/event-stream")
	switch path {
	case "/v1/messages":
		text, _ := json.Marshal("anthropic wire, " + body.Model)
		sseEvent(w, "message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":`+string(model)+`,"content":[],"stop_reason":null,"usage":{"input_tokens":5,"output_tokens":0}}}`)
		sseEvent(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		sseEvent(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":`+string(text)+`}}`)
		sseEvent(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
		sseEvent(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`)
		sseEvent(w, "message_stop", `{"type":"message_stop"}`)
	case "/v1/chat/completions":
		if body.Model == "go-gpt" {
			// As the fleet gateway answers an alias on a wire it is not on.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":{"message":"model go-gpt is not available on this endpoint","type":"invalid_request_error","code":"model_not_available"}}`)
			return
		}
		text, _ := json.Marshal("openai-chat wire, " + body.Model)
		sseEvent(w, "", `{"id":"c1","object":"chat.completion.chunk","created":1,"model":`+string(model)+`,"choices":[{"index":0,"delta":{"role":"assistant","content":`+string(text)+`},"finish_reason":null}]}`)
		sseEvent(w, "", `{"id":"c1","object":"chat.completion.chunk","created":1,"model":`+string(model)+`,"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`)
		sseEvent(w, "", `[DONE]`)
	case "/v1/responses":
		reply := "openai-responses wire, " + body.Model
		text, _ := json.Marshal(reply)
		sseEvent(w, "response.output_text.delta", `{"type":"response.output_text.delta","delta":`+string(text)+`}`)
		sseEvent(w, "response.completed", `{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":`+string(text)+`}]}],"usage":{"input_tokens":5,"output_tokens":3}}}`)
	default:
		http.Error(w, `{"error":{"message":"no such route"}}`, http.StatusNotFound)
	}
}

// gatewayAgent is an agent directory whose providers.yaml names one
// provider per wire on the gateway, as a fleet seat's does, with the chat
// use on the Responses provider.
func gatewayAgent(t *testing.T, g *fakeGateway) (*testHost, string) {
	t.Helper()
	root := t.TempDir()
	h := newTestHost(t, root)
	h.realProviders = true
	keyDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(keyDir, "gateway.key")
	if err := os.WriteFile(key, []byte("fixture-gateway-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	providers := fmt.Sprintf(`providers:
  station-claude:
    wire: anthropic
    base_url: %[1]s
    key_ref: file://%[2]s
    models: [anthropic-sonnet, anthropic-opus, go-haiku]
  station:
    wire: openai-responses
    base_url: %[1]s/v1
    key_ref: file://%[2]s
    models: [go-gpt, dup]
  station-chat:
    wire: openai-chat
    base_url: %[1]s/v1
    key_ref: file://%[2]s
    models: [go-glm, go-deepseek, go-deepseek-pro, openai-mini, gemini-flash, dup]
use:
  chat: {provider: station-claude, model: anthropic-sonnet}
`, g.root(), key)
	if err := os.WriteFile(filepath.Join(root, "providers.yaml"), []byte(providers), 0o600); err != nil { // #nosec G703 -- the test's temporary agent directory.
		t.Fatal(err)
	}
	return h, root
}

// The model option lists every provider's models as "<provider>/<model>",
// and a choice routes the next turn through its provider: its wire, its
// base_url and its key. The choice survives close and resume in a new
// process. A bare model resolves to the one provider that offers it; one two
// providers offer is -32602.
func TestGatewayModelsRouteByProvider(t *testing.T) {
	g := newFakeGateway(t)
	h, root := gatewayAgent(t, g)
	a := New(h)
	a.newID = counter()
	c := &client{}
	conn, rec, _ := recordedConn(t, a, c)
	cwd := t.TempDir()
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	model, current := option(t, sess.ConfigOptions, ConfigModel)
	if current != "station-claude/anthropic-sonnet" {
		t.Errorf("current model %q", current)
	}
	for _, want := range []string{"station/go-gpt", "station-chat/go-glm", "station-chat/gemini-flash", "station-claude/anthropic-opus", "station-claude/go-haiku"} {
		if !slices.Contains(values(model), want) {
			t.Errorf("model options %q lack %s", values(model), want)
		}
	}
	for _, o := range model.Options {
		if o.Value == "station-chat/go-glm" && o.Name != "go-glm (station-chat, openai-chat)" {
			t.Errorf("option name %q", o.Name)
		}
	}
	turn := func(text string) string {
		t.Helper()
		c.mu.Lock()
		c.updates = nil
		c.mu.Unlock()
		say(t, conn, sess.SessionID, text)
		return agentText(c)
	}
	steps := []struct {
		set, reply string
		call       gatewayCall
	}{
		{"", "anthropic wire, anthropic-sonnet", gatewayCall{"/v1/messages", "anthropic-sonnet"}},
		{"station-chat/go-glm", "openai-chat wire, go-glm", gatewayCall{"/v1/chat/completions", "go-glm"}},
		{"go-gpt", "openai-responses wire, go-gpt", gatewayCall{"/v1/responses", "go-gpt"}},
		{"station-claude/anthropic-opus", "anthropic wire, anthropic-opus", gatewayCall{"/v1/messages", "anthropic-opus"}},
		{"station-claude/go-haiku", "anthropic wire, go-haiku", gatewayCall{"/v1/messages", "go-haiku"}},
	}
	for _, st := range steps {
		if st.set != "" {
			resp, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, st.set)
			if err != nil {
				t.Fatalf("set %s: %v", st.set, err)
			}
			_, v := option(t, resp.ConfigOptions, ConfigModel)
			if !strings.Contains(v, "/") || !strings.HasSuffix(v, "/"+st.call.Model) {
				t.Errorf("set %s: current %q, want it provider-qualified", st.set, v)
			}
		}
		if got := turn("which wire?"); got != st.reply {
			t.Errorf("after set %q: reply %q, want %q", st.set, got, st.reply)
		}
		if calls := g.taken(); len(calls) != 1 || calls[0] != st.call {
			t.Errorf("after set %q: gateway calls %+v, want %+v", st.set, calls, st.call)
		}
	}
	g.mu.Lock()
	if g.noSession != 0 {
		t.Errorf("%d gateway calls without X-Station-Session", g.noSession)
	}
	g.mu.Unlock()
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, "dup"); !isInvalidParams(err) || !strings.Contains(err.Error(), "ambiguous") {
		t.Errorf("ambiguous bare model: %v", err)
	}
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, "station/go-glm"); !isInvalidParams(err) {
		t.Errorf("a model on the wrong provider: %v", err)
	}
	checkFixture(t, "gateway-models.jsonl", rec.transcript(t, map[string]string{cwd: "<cwd>", root: "<agent>", g.root(): "<gateway>"}))
	// The requests the gateway took, in order: the wire each choice used.
	g.mu.Lock()
	var requests strings.Builder
	for _, call := range g.all {
		line, _ := json.Marshal(map[string]string{"path": "<gateway>" + call.Path, "model": call.Model})
		requests.Write(append(line, '\n'))
	}
	g.mu.Unlock()
	checkFixture(t, "gateway-requests.jsonl", []byte(requests.String()))

	// A new process over the same state: the provider-qualified choice stays.
	if err := conn.CloseSession(t.Context(), sess.SessionID); err != nil {
		t.Fatal(err)
	}
	b := New(h)
	c2 := &client{}
	conn2, _ := serve(t, b, c2)
	resumed, err := conn2.ResumeSession(t.Context(), acp.ResumeSessionRequest{SessionID: sess.SessionID, Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if _, v := option(t, resumed.ConfigOptions, ConfigModel); v != "station-claude/go-haiku" {
		t.Errorf("resumed model %q", v)
	}
	say(t, conn2, sess.SessionID, "and now?")
	if calls := g.taken(); len(calls) != 1 || calls[0] != (gatewayCall{"/v1/messages", "go-haiku"}) {
		t.Errorf("after resume: gateway calls %+v", calls)
	}
}

// A gateway's refusal that comes from the provider's configuration says what
// to check: an alias on the wrong wire (model_not_available), and an
// Anthropic-wire base_url ending in /v1 (404 on /v1/v1/messages).
func TestGatewayMisconfigurationHints(t *testing.T) {
	g := newFakeGateway(t)
	h, root := gatewayAgent(t, g)
	raw, err := os.ReadFile(filepath.Join(root, "providers.yaml")) // #nosec G304 -- the test's temporary agent directory.
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(strings.SplitN(strings.SplitN(string(raw), "key_ref: ", 2)[1], "\n", 2)[0])
	extra := fmt.Sprintf(`  wrong-wire:
    wire: openai-chat
    base_url: %[1]s/v1
    key_ref: %[2]s
    models: [go-gpt]
  msg-with-v1:
    wire: anthropic
    base_url: %[1]s/v1
    key_ref: %[2]s
    models: [anthropic-sonnet]
`, g.root(), key)
	providers := strings.Replace(string(raw), "use:\n", extra+"use:\n", 1)
	if err := os.WriteFile(filepath.Join(root, "providers.yaml"), []byte(providers), 0o600); err != nil { // #nosec G703 -- the test's temporary agent directory.
		t.Fatal(err)
	}
	a := New(h)
	a.newID = counter()
	conn, _, _ := recordedConn(t, a, &client{})
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		model, path string
		hint        []string
	}{
		{"wrong-wire/go-gpt", "/v1/chat/completions", []string{"model_not_available", "wire openai-chat", "wire-specific"}},
		{"msg-with-v1/anthropic-sonnet", "/v1/v1/messages", []string{"404", "has no /v1"}},
	} {
		if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, tc.model); err != nil {
			t.Fatal(err)
		}
		_, err := conn.Prompt(t.Context(), acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("hi")}})
		if err == nil {
			t.Fatalf("%s: the turn answered", tc.model)
		}
		for _, want := range tc.hint {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error does not say %q: %v", tc.model, want, err)
			}
		}
		if strings.Contains(err.Error(), "fixture-gateway-key") {
			t.Fatal("error shows the key")
		}
		if calls := g.taken(); len(calls) == 0 || calls[0].Path != tc.path {
			t.Errorf("%s: gateway calls %+v", tc.model, calls)
		}
	}
}

// A home as the fleet plants it, with no models lists: only the use.chat
// model is offered, so a seat that should offer every alias needs the lists.
func TestGatewayHomeWithoutModelsLists(t *testing.T) {
	g := newFakeGateway(t)
	h, root := gatewayAgent(t, g)
	raw, err := os.ReadFile(filepath.Join(root, "providers.yaml")) // #nosec G304 -- the test's temporary agent directory.
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "models:") {
			kept = append(kept, line)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "providers.yaml"), []byte(strings.Join(kept, "\n")), 0o600); err != nil { // #nosec G703 -- the test's temporary agent directory.
		t.Fatal(err)
	}
	t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", "")
	a := New(h)
	a.newID = counter()
	conn, _, _ := recordedConn(t, a, &client{})
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	m, current := option(t, sess.ConfigOptions, ConfigModel)
	if got := values(m); current != "station-claude/anthropic-sonnet" || !slices.Equal(got, []string{"station-claude/anthropic-sonnet"}) {
		t.Errorf("planted home offers %q (current %q)", got, current)
	}
}

// reasoningFields are the request fields that carry an effort or thinking
// setting on the three wires.
var reasoningFields = []string{"reasoning", "reasoning_effort", "thinking", "output_config"}

// Effort default sends no reasoning, effort or thinking setting on any wire,
// in the recorded request, including after a chosen effort is cleared
// (review 34173).
func TestEffortDefaultSendsNoReasoning(t *testing.T) {
	g := newFakeGateway(t)
	h, _ := gatewayAgent(t, g)
	a := New(h)
	a.newID = counter()
	conn, _, _ := recordedConn(t, a, &client{})
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	last := func() map[string]any {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.bodies[len(g.bodies)-1]
	}
	for _, model := range []string{"station-claude/anthropic-sonnet", "station-chat/go-glm", "station/go-gpt"} {
		if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, model); err != nil {
			t.Fatal(err)
		}
		say(t, conn, sess.SessionID, "hello")
		for _, f := range reasoningFields {
			if v, found := last()[f]; found {
				t.Errorf("%s at effort default sends %s: %v", model, f, v)
			}
		}
	}
	// A chosen effort is sent, and clearing it sends none again.
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigEffort, "high"); err != nil {
		t.Fatal(err)
	}
	say(t, conn, sess.SessionID, "think hard")
	if r, _ := last()["reasoning"].(map[string]any); r["effort"] != "high" {
		t.Errorf("effort high on Responses sends reasoning %v", last()["reasoning"])
	}
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigEffort, "default"); err != nil {
		t.Fatal(err)
	}
	say(t, conn, sess.SessionID, "and now")
	for _, f := range reasoningFields {
		if v, found := last()[f]; found {
			t.Errorf("after clearing the effort, %s is sent: %v", f, v)
		}
	}
}

// providers.yaml effort hints decide which efforts a gateway alias takes
// and how they are sent (D1): adaptive sends thinking adaptive with
// output_config.effort, budget a thinking budget, and none (or no hint on
// an alias whose name says nothing) offers only default.
func TestGatewayEffortHints(t *testing.T) {
	g := newFakeGateway(t)
	h, root := gatewayAgent(t, g)
	raw, err := os.ReadFile(filepath.Join(root, "providers.yaml")) // #nosec G304 -- the test's temporary agent directory.
	if err != nil {
		t.Fatal(err)
	}
	providers := strings.Replace(string(raw), "    models: [anthropic-sonnet, anthropic-opus, go-haiku]",
		"    models: [{id: anthropic-sonnet, effort: adaptive}, {id: anthropic-opus, effort: adaptive}, {id: go-haiku, effort: budget}, {id: anthropic-none, effort: none}, anthropic-plain]", 1)
	if providers == string(raw) {
		t.Fatal("fixture shape changed")
	}
	if err := os.WriteFile(filepath.Join(root, "providers.yaml"), []byte(providers), 0o600); err != nil { // #nosec G703 -- the test's temporary agent directory.
		t.Fatal(err)
	}
	a := New(h)
	a.newID = counter()
	conn, _, _ := recordedConn(t, a, &client{})
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	efforts := func(model string) []string {
		t.Helper()
		resp, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, model)
		if err != nil {
			t.Fatal(err)
		}
		o, _ := option(t, resp.ConfigOptions, ConfigEffort)
		return values(o)
	}
	last := func() map[string]any {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.bodies[len(g.bodies)-1]
	}
	all := []string{"default", "low", "medium", "high"}
	for model, want := range map[string][]string{
		"station-claude/anthropic-none":  {"default"},
		"station-claude/anthropic-plain": {"default"},
		"station-claude/go-haiku":        all,
		"station-claude/anthropic-opus":  all,
	} {
		if got := efforts(model); !slices.Equal(got, want) {
			t.Errorf("%s efforts %q, want %q", model, got, want)
		}
	}
	// anthropic-opus (adaptive) at high: adaptive thinking and the level.
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, "station-claude/anthropic-opus"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigEffort, "high"); err != nil {
		t.Fatal(err)
	}
	say(t, conn, sess.SessionID, "think")
	body := last()
	if th, _ := body["thinking"].(map[string]any); th["type"] != "adaptive" {
		t.Errorf("adaptive hint sends thinking %v", body["thinking"])
	}
	if oc, _ := body["output_config"].(map[string]any); oc["effort"] != "high" {
		t.Errorf("adaptive hint sends output_config %v", body["output_config"])
	}
	// go-haiku (budget) at high: a thinking budget, no output_config.
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, "station-claude/go-haiku"); err != nil {
		t.Fatal(err)
	}
	say(t, conn, sess.SessionID, "think")
	body = last()
	if th, _ := body["thinking"].(map[string]any); th["type"] != "enabled" || th["budget_tokens"] == nil {
		t.Errorf("budget hint sends thinking %v", body["thinking"])
	}
	if _, found := body["output_config"]; found {
		t.Errorf("budget hint sends output_config %v", body["output_config"])
	}
}

// rewriteProviders replaces from with to in root's providers.yaml.
func rewriteProviders(t *testing.T, root, from, to string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "providers.yaml")) // #nosec G304 -- the test's temporary agent directory.
	if err != nil {
		t.Fatal(err)
	}
	providers := strings.Replace(string(raw), from, to, 1)
	if providers == string(raw) {
		t.Fatal("fixture shape changed")
	}
	if err := os.WriteFile(filepath.Join(root, "providers.yaml"), []byte(providers), 0o600); err != nil { // #nosec G703 -- the test's temporary agent directory.
		t.Fatal(err)
	}
}

// An adaptive or budget hint is Anthropic thinking: on another wire it
// would offer efforts no request carries (review J1, 34269), so the agent
// directory is refused, naming the wire.
func TestGatewayEffortHintOffWire(t *testing.T) {
	for _, hint := range []string{"adaptive", "budget"} {
		t.Run(hint, func(t *testing.T) {
			g := newFakeGateway(t)
			h, root := gatewayAgent(t, g)
			rewriteProviders(t, root, "    models: [go-glm, go-deepseek,", "    models: [{id: go-glm, effort: "+hint+"}, go-deepseek,")
			a := New(h)
			a.newID = counter()
			conn, _, _ := recordedConn(t, a, &client{})
			_, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir()})
			if err == nil || !strings.Contains(err.Error(), "anthropic wire only, not openai-chat") {
				t.Fatalf("session/new with %s on openai-chat: %v", hint, err)
			}
		})
	}
}

// A gateway that takes no anthropic-beta header still gets a thinking
// budget (review J2, 34270): the budget is the Messages API's own parameter;
// only interleaving needs the beta. Every offered effort above default
// changes the recorded request, for a budget hint and for an older Claude
// model alike, and no request carries the beta header.
func TestGatewayBudgetWithoutBeta(t *testing.T) {
	g := newFakeGateway(t)
	h, root := gatewayAgent(t, g)
	rewriteProviders(t, root, "    models: [anthropic-sonnet, anthropic-opus, go-haiku]",
		"    disable_anthropic_beta: true\n    models: [anthropic-sonnet, {id: go-haiku, effort: budget}, claude-sonnet-4-5]")
	a := New(h)
	a.newID = counter()
	conn, _, _ := recordedConn(t, a, &client{})
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"station-claude/go-haiku", "station-claude/claude-sonnet-4-5"} {
		resp, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, model)
		if err != nil {
			t.Fatal(err)
		}
		o, _ := option(t, resp.ConfigOptions, ConfigEffort)
		if got := values(o); !slices.Equal(got, []string{"default", "low", "medium", "high"}) {
			t.Fatalf("%s efforts %q", model, got)
		}
		budgets := map[string]any{}
		for _, effort := range []string{"medium", "high"} {
			if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigEffort, effort); err != nil {
				t.Fatal(err)
			}
			say(t, conn, sess.SessionID, "think")
			g.mu.Lock()
			body, beta := g.bodies[len(g.bodies)-1], g.betas[len(g.betas)-1]
			g.mu.Unlock()
			th, _ := body["thinking"].(map[string]any)
			if th["type"] != "enabled" || th["budget_tokens"] == nil {
				t.Errorf("%s at %s sends thinking %v", model, effort, body["thinking"])
			}
			budgets[effort] = th["budget_tokens"]
			if beta != "" {
				t.Errorf("%s at %s sent anthropic-beta %q to a gateway that disables it", model, effort, beta)
			}
		}
		if budgets["medium"] == budgets["high"] {
			t.Errorf("%s: medium and high send the same budget %v", model, budgets["medium"])
		}
	}
}
