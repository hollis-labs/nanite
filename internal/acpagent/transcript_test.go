package acpagent

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	acp "github.com/hollis-labs/libs/agent/acp"
	"github.com/hollis-labs/libs/llm/core/llmcontracts"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/provider/fake"
	"github.com/hollis-labs/nanite/internal/provider/sampling"
)

var updateFixtures = flag.Bool("update-fixtures", false, "rewrite the recorded ACP transcripts in testdata")

// scriptedModel answers request i with reply(i, req), calling before(i)
// first when set, and keeps the model and effort each request carried.
type scriptedModel struct {
	reply  func(i int, req llmtypes.ChatRequest) fake.Response
	before func(i int)

	mu        sync.Mutex
	reqs      []llmtypes.ChatRequest
	reasoning []llmcontracts.ReasoningConfig // what each request's context asked for
	efforts   []string                       // and its effort (sampling.EffortFrom)
}

func (m *scriptedModel) StreamChat(ctx context.Context, req llmtypes.ChatRequest) (<-chan llmtypes.StreamEvent, error) {
	m.mu.Lock()
	i := len(m.reqs)
	m.reqs = append(m.reqs, req)
	m.reasoning = append(m.reasoning, llmcontracts.ReasoningConfigFromContext(ctx))
	m.efforts = append(m.efforts, sampling.EffortFrom(ctx))
	m.mu.Unlock()
	if m.before != nil {
		m.before(i)
	}
	return fake.New(m.reply(i, req)).StreamChat(ctx, req)
}

func (*scriptedModel) Complete(context.Context, llmtypes.ChatRequest) (string, error) {
	return "ok", nil
}

func (*scriptedModel) Capabilities() llmtypes.ProviderCapabilities {
	return llmtypes.ProviderCapabilities{}
}

func (m *scriptedModel) requests() []llmtypes.ChatRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]llmtypes.ChatRequest(nil), m.reqs...)
}

// lastUserText is the text of the request's trailing user messages.
func lastUserText(req llmtypes.ChatRequest) string {
	var parts []string
	for i := len(req.Messages) - 1; i >= 0 && req.Messages[i].Role == "user"; i-- {
		var text []string
		for _, b := range req.Messages[i].ContentBlocks {
			if b.Type == "text" && b.Name == "" {
				text = append(text, b.Text)
			}
		}
		if req.Messages[i].Content != "" {
			text = append(text, req.Messages[i].Content)
		}
		parts = append([]string{strings.Join(text, " ")}, parts...)
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func toolUse(id, name, input string) fake.Response {
	var args map[string]any
	_ = json.Unmarshal([]byte(input), &args)
	return fake.Response{Events: []llmtypes.StreamEvent{
		{Type: llmtypes.EventToolUse, ToolUse: &llmtypes.ToolUseBlock{ID: id, Name: name, Input: args}},
		{Type: llmtypes.EventDone},
	}}
}

// recorder keeps a connection's frames as the client saw them, in wire
// order, for a transcript fixture.
type recorder struct {
	mu     sync.Mutex
	frames []string
}

func (r *recorder) observe(dir acp.Direction, frame []byte) {
	arrow := "client->agent"
	if dir == acp.Inbound {
		arrow = "agent->client"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.frames = append(r.frames, arrow+" "+string(frame))
}

// transcript is the recorded frames, one per line, each as "<direction>
// <frame>" with the frame's keys sorted and the temp paths replaced.
func (r *recorder) transcript(t *testing.T, paths map[string]string) []byte {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out bytes.Buffer
	for _, line := range r.frames {
		dir, frame, _ := strings.Cut(line, " ")
		for path, name := range paths {
			quoted, _ := json.Marshal(path)
			frame = strings.ReplaceAll(frame, strings.Trim(string(quoted), `"`), name)
		}
		var v any
		if err := json.Unmarshal([]byte(frame), &v); err != nil {
			t.Fatalf("frame %q: %v", frame, err)
		}
		sorted, _ := json.Marshal(v)
		out.WriteString(dir + " " + string(sorted) + "\n")
	}
	return out.Bytes()
}

// checkFixture compares got with testdata/name, or rewrites it with
// -update-fixtures.
func checkFixture(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *updateFixtures {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path) // #nosec G304 -- a fixture under testdata named by the test.
	if err != nil {
		t.Fatalf("%v (record it with go test ./internal/acpagent -run %s -update-fixtures)", err, t.Name())
	}
	if !bytes.Equal(got, want) {
		t.Errorf("transcript differs from %s; review with -update-fixtures and git diff.\ngot:\n%s", path, got)
	}
}

// recordedConn is serve with a recorder on the client's connection.
func recordedConn(t *testing.T, a *Agent, c *client) (*acp.ClientConn, *recorder, acp.InitializeResponse) {
	t.Helper()
	rec := &recorder{}
	conn, init := serveWith(t, a, c, acp.ConnOptions{Observe: rec.observe})
	return conn, rec, init
}

func (m *scriptedModel) reasonings() []llmcontracts.ReasoningConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]llmcontracts.ReasoningConfig(nil), m.reasoning...)
}

// echoScript answers every request "ok: <last user text>".
func echoScript() *scriptedModel {
	return &scriptedModel{reply: func(_ int, req llmtypes.ChatRequest) fake.Response { return fake.Text("ok: " + lastUserText(req)) }}
}

func (m *scriptedModel) effortsSeen() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.efforts...)
}

// anthropicKey gives the built-in anthropic provider a fixture key by
// reference (NANITE_PROVIDER_KEY_REF_ANTHROPIC), so its model family is
// offered.
func anthropicKey(t *testing.T) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "anthropic.key")
	if err := os.WriteFile(path, []byte("fixture-anthropic-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", "file://"+path)
}
