package acpagent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	acp "github.com/hollis-labs/libs/agent/acp"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/provider/fake"
	"github.com/hollis-labs/nanite/internal/tools"
)

// toolBench is tools that record whether they ran: the host tools peek
// (read-only), nuke (destructive) and forbidden (denied by the agent's
// permissions.yaml), and Nanite's own write_file, a file edit, which ran
// when its file is in the session's cwd.
type toolBench struct {
	mu  sync.Mutex
	ran []string
	cwd string
}

func (b *toolBench) tools() []tools.Tool {
	schema := json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)
	tool := func(name string, readOnly, destructive bool) tools.Tool {
		return tools.Tool{Name: name, Description: name + " test tool", InputSchema: schema, ReadOnly: readOnly, Destructive: destructive,
			Handler: func(context.Context, tools.Call) (tools.Result, error) {
				b.mu.Lock()
				b.ran = append(b.ran, name)
				b.mu.Unlock()
				return tools.Result{Text: name + " done"}, nil
			}}
	}
	return []tools.Tool{tool("peek", true, false), tool("nuke", false, true), tool("forbidden", true, false)}
}

func (b *toolBench) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.ran
	b.ran = nil
	entries, _ := os.ReadDir(b.cwd)
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".out" {
			out = append(out, "write_file")
			_ = os.Remove(filepath.Join(b.cwd, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

// newSession opens a session in the bench's cwd.
func (b *toolBench) newSession(t *testing.T, conn *acp.ClientConn) string {
	t.Helper()
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: b.cwd})
	if err != nil {
		t.Fatal(err)
	}
	return sess.SessionID
}

func writeCall(id, file string) llmtypes.StreamEvent {
	return llmtypes.StreamEvent{Type: llmtypes.EventToolUse, ToolUse: &llmtypes.ToolUseBlock{ID: id, Name: "write_file", Input: map[string]any{"path": file, "content": "x"}}}
}

const benchRules = "permissions:\n  rules:\n    - tool: forbidden\n      behavior: deny\n"

// callAll is a model whose first request in each turn calls every bench
// tool at once and whose second answers "done".
func callAll() *scriptedModel {
	return &scriptedModel{reply: func(i int, req llmtypes.ChatRequest) fake.Response {
		if i%2 == 0 {
			var evs []llmtypes.StreamEvent
			for j, name := range []string{"peek", "nuke", "forbidden"} {
				evs = append(evs, llmtypes.StreamEvent{Type: llmtypes.EventToolUse, ToolUse: &llmtypes.ToolUseBlock{ID: fmt.Sprintf("call-%d-%d", i, j), Name: name, Input: map[string]any{"path": "notes.txt"}}})
			}
			evs = append(evs, writeCall(fmt.Sprintf("call-%d-w", i), fmt.Sprintf("turn%d.out", i)))
			return fake.Response{Events: append(evs, llmtypes.StreamEvent{Type: llmtypes.EventDone})}
		}
		return fake.Text("done")
	}}
}

func benchAgent(t *testing.T, model *scriptedModel, bench *toolBench) (*Agent, string) {
	t.Helper()
	root := t.TempDir()
	h := newTestHost(t, root)
	if err := os.WriteFile(filepath.Join(root, "permissions.yaml"), []byte(benchRules), 0o600); err != nil {
		t.Fatal(err)
	}
	h.model, h.tools = model, bench.tools()
	h.builtins = []tools.BuiltinGroup{tools.BuiltinFilesWrite}
	bench.cwd = t.TempDir()
	a := New(h)
	a.newID = counter()
	return a, root
}

func (c *client) askedTitles() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, r := range c.asked {
		out = append(out, strings.TrimPrefix(r.ToolCall.Title, "Run the tool "))
	}
	c.asked = nil
	sort.Strings(out)
	return out
}

func modeUpdates(c *client) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, u := range c.updates {
		if u.Kind == acp.UpdateCurrentMode {
			out = append(out, u.CurrentModeID)
		}
	}
	return out
}

func TestModesListed(t *testing.T) {
	a, _ := benchAgent(t, callAll(), &toolBench{})
	conn, _, _ := recordedConn(t, a, &client{})
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Modes == nil || sess.Modes.CurrentModeID != "default" {
		t.Fatalf("modes %+v", sess.Modes)
	}
	var ids []string
	for _, m := range sess.Modes.AvailableModes {
		ids = append(ids, m.ID)
		if m.Name == "" || m.Description == "" {
			t.Errorf("mode %+v has no name or description", m)
		}
	}
	if !slices.Equal(ids, []string{"default", "accept-edits", "plan", "yolo"}) {
		t.Errorf("availableModes %q", ids)
	}
}

// Per mode: which tools run, which ask (session/request_permission) and
// which are refused. The deny rule holds in every mode, yolo included.
func TestModesDecideTools(t *testing.T) {
	for _, tc := range []struct {
		mode       string
		asked, ran []string
	}{
		{"default", []string{"nuke", "write_file"}, []string{"nuke", "peek", "write_file"}},
		{"accept-edits", []string{"nuke"}, []string{"nuke", "peek", "write_file"}},
		{"plan", nil, []string{"peek"}},
		{"yolo", nil, []string{"nuke", "peek", "write_file"}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			bench := &toolBench{}
			a, _ := benchAgent(t, callAll(), bench)
			c := &client{answer: acp.PermissionAllowOnce}
			conn, _, _ := recordedConn(t, a, c)
			sess := struct{ SessionID string }{bench.newSession(t, conn)}
			if tc.mode != "default" {
				if err := conn.SetMode(t.Context(), sess.SessionID, tc.mode); err != nil {
					t.Fatal(err)
				}
				if got := modeUpdates(c); !slices.Equal(got, []string{tc.mode}) {
					t.Errorf("current_mode_update %q", got)
				}
			}
			say(t, conn, sess.SessionID, "use every tool")
			if got := c.askedTitles(); !slices.Equal(got, tc.asked) {
				t.Errorf("asked about %q, want %q", got, tc.asked)
			}
			if got := bench.take(); !slices.Equal(got, tc.ran) {
				t.Errorf("tools that ran %q, want %q", got, tc.ran)
			}
		})
	}
}

func TestSetModeInvalidAndKept(t *testing.T) {
	a, _ := benchAgent(t, callAll(), &toolBench{})
	c := &client{}
	conn, _, _ := recordedConn(t, a, c)
	cwd := t.TempDir()
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.SetMode(t.Context(), sess.SessionID, "turbo"); !isInvalidParams(err) {
		t.Errorf("unknown mode: %v, want -32602", err)
	}
	if err := conn.SetMode(t.Context(), "nope", "plan"); err == nil {
		t.Error("unknown session accepted")
	}
	if err := conn.SetMode(t.Context(), sess.SessionID, "plan"); err != nil {
		t.Fatal(err)
	}
	loaded, err := conn.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: sess.SessionID, Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Modes == nil || loaded.Modes.CurrentModeID != "plan" {
		t.Errorf("loaded modes %+v", loaded.Modes)
	}
}

// A mode set during a turn decides the turn's next tool call.
func TestModeChangeDuringTurn(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	model := &scriptedModel{
		before: func(i int) {
			if i == 1 {
				close(started)
				<-release
			}
		},
		reply: func(i int, req llmtypes.ChatRequest) fake.Response {
			switch i {
			case 0:
				return fake.Response{Events: []llmtypes.StreamEvent{writeCall("call-a", "a.out"), {Type: llmtypes.EventDone}}}
			case 1:
				return fake.Response{Events: []llmtypes.StreamEvent{writeCall("call-b", "b.out"), {Type: llmtypes.EventDone}}}
			}
			return fake.Text("done")
		},
	}
	bench := &toolBench{}
	a, _ := benchAgent(t, model, bench)
	c := &client{answer: acp.PermissionAllowOnce}
	conn, _, _ := recordedConn(t, a, c)
	sess := struct{ SessionID string }{bench.newSession(t, conn)}
	if err := conn.SetMode(t.Context(), sess.SessionID, "yolo"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := conn.Prompt(t.Context(), acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("edit twice")}})
		done <- err
	}()
	<-started // the first edit has run under yolo
	if err := conn.SetMode(t.Context(), sess.SessionID, "plan"); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := bench.take(); !slices.Equal(got, []string{"write_file"}) {
		t.Errorf("edits that ran %q; the second should be refused in plan mode", got)
	}
	if got := c.askedTitles(); len(got) != 0 {
		t.Errorf("asked %q", got)
	}
}

// The fixture: session/new listing the modes, set_mode plan with its
// current_mode_update, a prompt whose write is refused and whose read runs,
// and session/load showing the mode.
func TestModesTranscript(t *testing.T) {
	model := &scriptedModel{reply: func(i int, req llmtypes.ChatRequest) fake.Response {
		if i == 0 {
			return fake.Response{Events: []llmtypes.StreamEvent{
				{Type: llmtypes.EventToolUse, ToolUse: &llmtypes.ToolUseBlock{ID: "call-1", Name: "peek", Input: map[string]any{"path": "notes.txt"}}},
				writeCall("call-2", "notes.out"),
				{Type: llmtypes.EventDone},
			}}
		}
		return fake.Text("Read it; the edit was refused in plan mode.")
	}}
	bench := &toolBench{}
	a, root := benchAgent(t, model, bench)
	conn, rec, _ := recordedConn(t, a, &client{answer: acp.PermissionAllowOnce})
	cwd := bench.cwd
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.SetMode(t.Context(), sess.SessionID, "plan"); err != nil {
		t.Fatal(err)
	}
	say(t, conn, sess.SessionID, "Read notes.txt, then edit it.")
	if got := bench.take(); !slices.Equal(got, []string{"peek"}) {
		t.Fatalf("ran %q", got)
	}
	if _, err := conn.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: sess.SessionID, Cwd: cwd}); err != nil {
		t.Fatal(err)
	}
	checkFixture(t, "modes.jsonl", rec.transcript(t, map[string]string{cwd: "<cwd>", root: "<agent>"}))
}
