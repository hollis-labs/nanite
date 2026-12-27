package acpagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/hollis-labs/libs/agent/acp"
	chat "github.com/hollis-labs/libs/agent/chat"
	"github.com/hollis-labs/libs/llm/core/llmcontracts"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/chatrunner"
	"github.com/hollis-labs/nanite/internal/provider/fake"
	"github.com/hollis-labs/nanite/internal/tools"
)

// echoModel answers every request "ok: <the last user text>".
type echoModel struct{}

func (echoModel) StreamChat(ctx context.Context, req llmtypes.ChatRequest) (<-chan llmtypes.StreamEvent, error) {
	text := ""
	if n := len(req.Messages); n > 0 {
		m := req.Messages[n-1]
		text = m.Content
		for _, b := range m.ContentBlocks {
			if b.Type == "text" && b.Name == "" {
				text += b.Text
			}
		}
	}
	return fake.New(fake.Text("ok: "+text)).StreamChat(ctx, req)
}

func (echoModel) Complete(context.Context, llmtypes.ChatRequest) (string, error) { return "ok", nil }

func (echoModel) Capabilities() llmtypes.ProviderCapabilities {
	return llmtypes.ProviderCapabilities{}
}

// testHost is an agent directory whose sessions share one data directory
// (as -C does), on an offline model.
type testHost struct {
	dir   string
	opens atomic.Int32
	model llmcontracts.Provider // echoModel when nil
	tools []tools.Tool          // host tools the agent is offered
	// builtins are Nanite's tool groups it is offered (none when nil: the
	// test profile is embedded).
	builtins []tools.BuiltinGroup
	// realProviders runs the agent's own providers (providers.yaml) instead
	// of model.
	realProviders bool
	// skillDirs are host skill directories (Options.AddSkillDirs).
	skillDirs []string
	// turnProfile is the runner's TurnProfile hook, called while a turn is
	// admitted (before its run exists).
	turnProfile func(context.Context, chat.Turn) (string, map[string]string, error)
}

func newTestHost(t testing.TB, root string) *testHost {
	t.Helper()
	definition := "---\nschema_version: \"2\"\ndefinition_id: def:acp-test\nrevision: \"1\"\nname: acp-test\ndescription: ACP test.\nbehavior:\n  purpose: Test.\nrequirements: {}\nharness_profile:\n  permissions:\n    profile: default\ncontinuity:\n  mode: durable\n---\nTest instructions.\n"
	profile := "kind: embedded\nlifetime: application\napplication_id: acp-test\nruntime:\n  provider: anthropic\n  model: claude-test-model\n"
	for name, text := range map[string]string{"agent.md": definition, "host.yaml": profile} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &testHost{dir: root}
}

func (h *testHost) StateKey(string, string) (string, error) {
	return filepath.Join(h.dir, ".nanite"), nil
}

func (h *testHost) Open(ctx context.Context, id, cwd string, _ []acp.MCPServer, create bool) (*chatrunner.Runner, error) {
	if !create && strings.HasPrefix(id, "missing") {
		return nil, ErrNoSession
	}
	h.opens.Add(1)
	var o chatrunner.Options
	var model llmcontracts.Provider = echoModel{}
	if h.model != nil {
		model = h.model
	}
	o.Agent.Dir, o.Agent.WorkDir, o.Agent.Provider, o.Agent.GlobalSkillsDir = h.dir, cwd, model, "-"
	o.Agent.Builtins = h.builtins
	o.TurnProfile = h.turnProfile
	o.Agent.AddSkillDirs = h.skillDirs
	if h.realProviders {
		o.Agent.Provider = nil
	}
	r, err := chatrunner.Open(ctx, o)
	if err != nil || len(h.tools) == 0 {
		return r, err
	}
	if err := r.Agent().Tools().SetGroup("test", h.tools...); err != nil {
		_ = r.Close()
		return nil, err
	}
	return r, nil
}

func counter() func() string {
	var n atomic.Int32
	return func() string { return fmt.Sprintf("s%d", n.Add(1)) }
}

// serve connects a client to a over a pipe; stop closes the connection and
// waits for a to release its state.
func serve(t *testing.T, a *Agent, c *client) (conn *acp.ClientConn, stop func()) {
	t.Helper()
	conn, stop, _ = serveOpts(t, a, c, acp.ConnOptions{})
	return conn, stop
}

// serveWith is serve with the client's ConnOptions, returning the
// initialize answer.
func serveWith(t *testing.T, a *Agent, c *client, opts acp.ConnOptions) (*acp.ClientConn, acp.InitializeResponse) {
	t.Helper()
	conn, _, init := serveOpts(t, a, c, opts)
	return conn, init
}

func serveOpts(t *testing.T, a *Agent, c *client, opts acp.ConnOptions) (conn *acp.ClientConn, stop func(), init acp.InitializeResponse) {
	t.Helper()
	toAgent, fromClient := io.Pipe()
	toClient, fromAgent := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = acp.NewServer(a, Options("test")).Serve(context.Background(), acp.NewStdioTransport(toAgent, fromAgent))
		_ = a.Close()
	}()
	conn = acp.NewClientConn(acp.NewStdioTransport(toClient, fromClient), c, opts)
	stop = func() {
		_ = conn.Close()
		_ = fromClient.Close()
		<-done
	}
	t.Cleanup(stop)
	init, err := conn.Initialize(t.Context(), acp.InitializeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return conn, stop, init
}

func say(t *testing.T, conn *acp.ClientConn, id, text string) {
	t.Helper()
	resp, err := conn.Prompt(t.Context(), acp.PromptRequest{SessionID: id, Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
	if err != nil || resp.StopReason != acp.StopEndTurn {
		t.Fatalf("prompt %q in %s: %+v, %v", text, id, resp, err)
	}
}

// Two sessions of one agent directory take turns with its data directory:
// each reopens its runner when the other had it, and each keeps its own
// transcript, replayed on load.
func TestSessionsShareTheAgentState(t *testing.T) {
	h := newTestHost(t, t.TempDir())
	a := New(h)
	a.newID = counter()
	conn, stop := serve(t, a, &client{})
	cwd := t.TempDir()
	for _, id := range []string{"s1", "s2"} {
		resp, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
		if err != nil || resp.SessionID != id {
			t.Fatalf("session/new = %+v, %v", resp, err)
		}
	}
	say(t, conn, "s1", "one")
	say(t, conn, "s2", "two")
	say(t, conn, "s1", "three")
	if n := h.opens.Load(); n != 5 {
		t.Errorf("runners opened %d times, want 5 (new s1, new s2, then s1, s2, s1 as they alternate)", n)
	}

	stop()
	c2 := &client{}
	conn2, _ := serve(t, New(h), c2)
	if _, err := conn2.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: "s1", Cwd: cwd}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, u := range c2.updates {
		got = append(got, u.Kind+":"+u.Content.Text)
	}
	want := []string{"user_message_chunk:one", "agent_message_chunk:ok: one", "user_message_chunk:three", "agent_message_chunk:ok: three"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("replay of s1:\n got %v\nwant %v", got, want)
	}
}

func TestUnknownSession(t *testing.T) {
	a := New(newTestHost(t, t.TempDir()))
	conn, _ := serve(t, a, &client{})
	_, err := conn.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: "missing-1", Cwd: "/"})
	var e *acp.Error
	if !errors.As(err, &e) || e.Code != acp.CodeResourceNotFound {
		t.Fatalf("load of a missing session = %v", err)
	}
	// The state exists but has no such conversation.
	_, err = conn.ResumeSession(t.Context(), acp.ResumeSessionRequest{SessionID: "never-made", Cwd: "/"})
	if !errors.As(err, &e) || e.Code != acp.CodeResourceNotFound {
		t.Fatalf("resume of a session that was never made = %v", err)
	}
}

// FuzzInbound feeds `nanite acp`'s inbound path (the libs Server, this
// package's Agent and a real chatrunner on an offline model) arbitrary
// frames, one per line. Session ids are s1, s2, ... so the seeds reach every
// method. It must not panic, must stop once its input ends, must write only
// well-formed frames, and must answer no request more often than it was sent.
func FuzzInbound(f *testing.F) {
	init := `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}`
	newSession := `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/","mcpServers":[{"name":"m","command":"m","args":[],"env":[]}]}}`
	for _, seed := range []string{
		init,
		init + "\n" + newSession,
		init + "\n" + newSession + "\n" + `{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s1","prompt":[{"type":"text","text":"hi"}]}}`,
		init + "\n" + newSession + "\n" + `{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s1","prompt":[{"type":"text","text":"hi"}]}}` + "\n" + `{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"s1"}}`,
		init + "\n" + newSession + "\n" + `{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"s1","cwd":"/","mcpServers":[]}}`,
		init + "\n" + newSession + "\n" + `{"jsonrpc":"2.0","id":2,"method":"session/resume","params":{"sessionId":"s1","cwd":"/","replayFrom":{"type":"start"}}}`,
		init + "\n" + newSession + "\n" + `{"jsonrpc":"2.0","id":2,"method":"session/close","params":{"sessionId":"s1"}}` + "\n" + `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"s1","prompt":[]}}`,
		init + "\n" + `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"relative","mcpServers":[{"name":"x","type":"http","url":"ftp://x"}]}}`,
		init + "\n" + `{"jsonrpc":"2.0","id":1,"method":"session/load","params":{"sessionId":"../../etc","cwd":"/","mcpServers":[]}}`,
		`{"jsonrpc":"2.0","id":"a","method":"session/prompt","params":null}`,
		`{"jsonrpc":"2.0","id":1,"result":{}}` + "\n" + `[]` + "\n" + `{` + "\n" + `{"jsonrpc":"1.0"}`,
		init + "\n" + `{"jsonrpc":"2.0","id":1,"method":"_nanite/unknown","params":{}}`,
	} {
		f.Add([]byte(seed))
	}
	root := f.TempDir()
	var n atomic.Int64
	f.Fuzz(func(t *testing.T, input []byte) {
		dir := filepath.Join(root, fmt.Sprint(n.Add(1)))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.RemoveAll(dir) }()
		a := New(newTestHost(t, dir))
		a.newID = counter()
		out := runSequential(t, a, input)
		if err := a.Close(); err != nil {
			t.Logf("close: %v", err)
		}
		// A client may reuse an id, and a malformed request is still
		// answered (with an error): count every line with an id and a method.
		asked := map[string]int{}
		in := bufio.NewScanner(bytes.NewReader(input))
		in.Buffer(nil, acp.MaxFrameBytes+1)
		for in.Scan() {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method *string         `json:"method"`
			}
			var id bytes.Buffer
			if json.Unmarshal(in.Bytes(), &req) == nil && req.Method != nil && json.Compact(&id, req.ID) == nil {
				asked[id.String()]++
			}
		}
		answered := map[string]int{}
		sc := bufio.NewScanner(bytes.NewReader(out))
		sc.Buffer(nil, acp.MaxFrameBytes+1)
		for sc.Scan() {
			fr, err := acp.DecodeFrame(sc.Bytes())
			if err != nil {
				t.Fatalf("wrote a malformed frame %q: %v", sc.Bytes(), err)
			}
			var id bytes.Buffer
			if fr.Kind != acp.FrameResponse || fr.ID.IsZero() || json.Compact(&id, []byte(fr.ID.String())) != nil || id.String() == "null" {
				continue
			}
			answered[id.String()]++
			if answered[id.String()] > asked[id.String()] {
				t.Fatalf("answered request %s %d times; it was sent %d times", id.String(), answered[id.String()], asked[id.String()])
			}
		}
	})
}

// idKey is a JSON-RPC id as a map key.
func idKey(raw []byte) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}

// runSequential serves a and sends it input one line at a time, as a client
// does: after a well-formed request it waits for the answer (a bounded wait)
// before the next line. It returns everything a wrote once the input has
// ended and Serve has returned.
func runSequential(t *testing.T, a *Agent, input []byte) []byte {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- acp.NewServer(a, Options("fuzz")).Serve(context.Background(), acp.NewStdioTransport(inR, outW))
		_ = outW.Close()
	}()
	var mu sync.Mutex
	var out bytes.Buffer
	answers := map[string]int{}
	changed := make(chan struct{}, 1)
	read := make(chan struct{})
	go func() {
		defer close(read)
		sc := bufio.NewScanner(outR)
		sc.Buffer(nil, acp.MaxFrameBytes+1)
		for sc.Scan() {
			mu.Lock()
			out.Write(sc.Bytes())
			out.WriteByte('\n')
			if fr, err := acp.DecodeFrame(sc.Bytes()); err == nil && fr.Kind == acp.FrameResponse {
				answers[idKey([]byte(fr.ID.String()))]++
			}
			mu.Unlock()
			select {
			case changed <- struct{}{}:
			default:
			}
		}
		_, _ = io.Copy(io.Discard, outR)
	}()
	sent := map[string]int{}
lines:
	for _, line := range bytes.Split(input, []byte("\n")) {
		wrote := make(chan error, 1)
		go func() {
			_, err := inW.Write(append(bytes.Clone(line), '\n'))
			wrote <- err
		}()
		select {
		case err := <-wrote:
			if err != nil {
				break lines // Serve stopped reading: the rest cannot be sent
			}
		case <-done:
			t.Fatal("Serve returned before its input ended")
		case <-time.After(20 * time.Second):
			t.Fatal("Serve stopped reading")
		}
		fr, err := acp.DecodeFrame(line)
		if err != nil || fr.Kind != acp.FrameRequest {
			continue
		}
		key := idKey([]byte(fr.ID.String()))
		sent[key]++
		deadline := time.After(5 * time.Second)
	wait:
		for {
			mu.Lock()
			n := answers[key]
			mu.Unlock()
			if n >= sent[key] {
				break
			}
			select {
			case <-changed:
			case <-deadline:
				break wait
			}
		}
	}
	_ = inW.Close()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Serve did not return after its input ended")
	}
	<-read
	mu.Lock()
	defer mu.Unlock()
	return bytes.Clone(out.Bytes())
}
