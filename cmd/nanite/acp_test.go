package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	acp "github.com/hollis-labs/libs/agent/acp"
	"github.com/hollis-labs/libs/agent/acp/acprunner"
	"github.com/hollis-labs/libs/agent/acp/acptest"
	chat "github.com/hollis-labs/libs/agent/chat"
	"github.com/hollis-labs/libs/agent/chat/chattest"
	"github.com/hollis-labs/nanite/internal/provider/providertest"
)

// The conformance turns. The model is the recorded OpenAI fixtures in
// internal/provider/openai/testdata/replay, served by acpGateway.
const (
	acpPermissionPrompt = "acp: write the note"
	acpLongPrompt       = "acp: work until cancelled"
)

var (
	naniteBinOnce sync.Once
	naniteBin     string
	naniteBinErr  error
)

// builtNanite builds cmd/nanite once per test binary: the conformance drives
// the real `nanite acp`, as a client would.
func builtNanite(t *testing.T) string {
	t.Helper()
	naniteBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "nanite-acp-bin-")
		if err != nil {
			naniteBinErr = err
			return
		}
		naniteBin = filepath.Join(dir, "nanite")
		out, err := exec.Command("go", "build", "-o", naniteBin, ".").CombinedOutput() // #nosec G204 -- the test builds its own package.
		if err != nil {
			naniteBinErr = fmt.Errorf("go build: %w\n%s", err, out)
		}
	})
	if naniteBinErr != nil {
		t.Fatal(naniteBinErr)
	}
	return naniteBin
}

// fixture is one response body: a recorded one, or one derived from a
// recording in code (providertest's "derived" fixtures).
func replayFixture(t *testing.T, name string) providertest.Fixture {
	t.Helper()
	return providertest.Load(t, filepath.Join("..", "..", "internal", "provider", "openai", "testdata", "replay", name))
}

// acpGateway is an OpenAI-compatible endpoint that answers from the recorded
// fixtures, by the request's last message:
//
//   - a tool result: text.json (recorded: "pong");
//   - acpPermissionPrompt: tool_use.json derived to call write_file
//     (path note.txt), which the default permission mode asks about;
//   - acpLongPrompt: text.json derived to stop after its first delta and hold
//     the stream open until the client goes away (the turn is cancelled);
//   - anything else: text.json.
func acpGateway(t *testing.T) (url, keyRef string) {
	t.Helper()
	text := replayFixture(t, "text.json").Response.Body
	tool := replayFixture(t, "tool_use.json").Response.Body
	// derived: tool lookup → write_file; arguments {"key":…} → {"path":"note.txt","content":…}.
	tool = strings.Replace(tool, `"name":"lookup"`, `"name":"write_file"`, 1)
	tool = strings.Replace(tool, `{"arguments":"key"}`, `{"arguments":"path\":\"note.txt\",\"content"}`, 1)
	if !strings.Contains(tool, "write_file") || !strings.Contains(tool, "note.txt") {
		t.Fatal("tool_use.json no longer has the shape the derived fixture edits")
	}
	// derived: text.json cut after its first content delta.
	events := strings.SplitAfter(text, "\n\n")
	cut := -1
	for i, ev := range events {
		if strings.Contains(ev, `"content":"pong"`) {
			cut = i + 1
			break
		}
	}
	if cut < 0 {
		t.Fatal("text.json no longer has the delta the derived fixture keeps")
	}
	held := strings.Join(events[:cut], "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []json.RawMessage `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var last struct {
			Role string `json:"role"`
		}
		var lastRaw []byte
		if n := len(req.Messages); n > 0 {
			lastRaw = req.Messages[n-1]
			_ = json.Unmarshal(lastRaw, &last)
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		switch {
		case last.Role == "user" && bytes.Contains(lastRaw, []byte(acpPermissionPrompt)):
			_, _ = fmt.Fprint(w, tool)
		case last.Role == "user" && bytes.Contains(lastRaw, []byte(acpLongPrompt)):
			_, _ = fmt.Fprint(w, held)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			_, _ = fmt.Fprint(w, text)
		}
	}))
	t.Cleanup(srv.Close)
	key := filepath.Join(t.TempDir(), "mock-key")
	if err := os.WriteFile(key, []byte("unit-test-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(key)
	if err != nil {
		t.Fatal(err)
	}
	return srv.URL + "/v1", "file://" + resolved
}

// acpEnv is a sealed environment for `nanite acp`: its own HOME, config and
// Nanite home (whose host.yaml selects the fixture model), and the gateway.
type acpEnv struct {
	env       []string
	workspace string // a session cwd that is not an agent directory
	home      string
}

func newACPEnv(t *testing.T) acpEnv {
	t.Helper()
	root := t.TempDir()
	user := filepath.Join(root, "user")
	home := filepath.Join(user, ".nanite")
	ws := filepath.Join(user, "work")
	for _, d := range []string{home, ws, filepath.Join(root, "config")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "host.yaml"), []byte("kind: stable\nlifetime: on-demand\nseat_id: nanite\nruntime:\n  provider: openai\n  model: test-model\npermissions:\n  mode: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	url, ref := acpGateway(t)
	ws, _ = filepath.EvalSymlinks(ws)
	return acpEnv{
		workspace: ws, home: home,
		env: []string{"HOME=" + user, "XDG_CONFIG_HOME=" + filepath.Join(root, "config"), "NANITE_HOME=" + home,
			"NANITE_GATEWAY_URL=" + url, "NANITE_GATEWAY_KEY_REF=" + ref, "NANITE_CONFIG=", "NANITE_OTEL_DISABLED=1"},
	}
}

// TestACPClientConformance drives `nanite acp` in workspace mode with the
// libs ACP client and the chatstream ACP decoder: a new session with cwd and
// mcpServers, a turn with one permission request, cancel, a killed process,
// session/load and session/resume with replay.
func TestACPClientConformance(t *testing.T) {
	e := newACPEnv(t)
	acptest.RunClientConformance(t, acptest.Target{
		Command:          []string{builtNanite(t), "acp"},
		Env:              e.env,
		Cwd:              e.workspace,
		PermissionPrompt: acpPermissionPrompt,
		LongPrompt:       acpLongPrompt,
	})
	// The allowed write ran in the session's cwd.
	if b, err := os.ReadFile(filepath.Join(e.workspace, "note.txt")); err != nil || string(b) != "capital-of-france" {
		t.Errorf("note.txt = %q, %v", b, err)
	}
	// Workspace mode keeps the session where the CLI's --session-id would.
	if entries, _ := os.ReadDir(filepath.Join(e.home, "projects")); len(entries) != 1 {
		t.Errorf("projects/ holds %d workspaces, want 1", len(entries))
	}
}

// TestACPClientConformanceAgentDir is the same run with -C: every session runs
// that agent directory, in the session's cwd.
func TestACPClientConformanceAgentDir(t *testing.T) {
	e := newACPEnv(t)
	dir := t.TempDir()
	if err := initAgent(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "host.yaml"), []byte("kind: stable\nlifetime: on-demand\nseat_id: local-agent\nruntime:\n  provider: openai\n  model: test-model\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	acptest.RunClientConformance(t, acptest.Target{
		Command:          []string{builtNanite(t), "acp", "-C", dir},
		Env:              e.env,
		Cwd:              e.workspace,
		PermissionPrompt: acpPermissionPrompt,
		LongPrompt:       acpLongPrompt,
	})
	if _, err := os.Stat(filepath.Join(dir, ".nanite", "nanite.db")); err != nil {
		t.Errorf("the agent directory's store: %v", err)
	}
}

// TestACPRunnerConformance runs agent/chat's runner conformance through
// acprunner against `nanite acp`.
func TestACPRunnerConformance(t *testing.T) {
	bin := builtNanite(t)
	chattest.RunnerConformance(t, chattest.RunnerHarness{
		New: func(t *testing.T) chat.Runner {
			e := newACPEnv(t)
			var mu sync.Mutex
			var procs []*acp.Process
			r := acprunner.New(acprunner.Config{
				Cwd:        e.workspace,
				ClientInfo: &acp.Implementation{Name: "nanite-acp-test", Version: "0"},
				Start: func(context.Context) (acp.Transport, error) {
					cmd := exec.Command(bin, "acp") // #nosec G204 -- the binary this test built.
					cmd.Env = append(os.Environ(), e.env...)
					cmd.Stderr = os.Stderr
					p, err := acp.StartProcess(cmd)
					if err != nil {
						return nil, err
					}
					mu.Lock()
					procs = append(procs, p)
					mu.Unlock()
					return p, nil
				},
			})
			t.Cleanup(func() {
				_ = r.Close()
				mu.Lock()
				defer mu.Unlock()
				for _, p := range procs {
					_ = p.Close()
					_ = p.Wait()
				}
			})
			return r
		},
		LongText:     acpLongPrompt,
		ApprovalText: acpPermissionPrompt,
	})
}

// acpHookClient records the permission requests `nanite acp` sends and
// rejects them.
type acpHookClient struct {
	mu    sync.Mutex
	asked []acp.RequestPermissionRequest
}

func (c *acpHookClient) SessionUpdate(context.Context, acp.SessionNotification) {}

func (c *acpHookClient) RequestPermission(_ context.Context, req acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	c.mu.Lock()
	c.asked = append(c.asked, req)
	c.mu.Unlock()
	return acp.Selected("reject_once"), nil
}

// TestACPHookAskIsAPermissionRequest: the project's settings allow Write, so
// the rules would run the model's write_file unasked; a PreToolUse hook asks
// instead, and the ask reaches the ACP client as session/request_permission.
// The client rejects it and the file is not written. Without the hook the
// same turn writes the file unasked.
func TestACPHookAskIsAPermissionRequest(t *testing.T) {
	bin := builtNanite(t)
	for _, withHook := range []bool{true, false} {
		t.Run(fmt.Sprintf("hook=%v", withHook), func(t *testing.T) {
			e := newACPEnv(t)
			settings := map[string]any{"permissions": map[string]any{"allow": []string{"Write"}}}
			if withHook {
				hook := filepath.Join(t.TempDir(), "ask.sh")
				if err := os.WriteFile(hook, []byte("#!/bin/sh\nprintf '%s' '{\"hookSpecificOutput\":{\"hookEventName\":\"PreToolUse\",\"permissionDecision\":\"ask\",\"permissionDecisionReason\":\"a person should see this write\"}}'\n"), 0o700); err != nil { // #nosec G306 -- an executable hook script in the test's temp dir
					t.Fatal(err)
				}
				settings["hooks"] = map[string]any{"PreToolUse": []any{map[string]any{"matcher": "Write",
					"hooks": []any{map[string]any{"type": "command", "command": hook, "onError": "closed"}}}}}
			}
			b, _ := json.Marshal(settings)
			if err := os.MkdirAll(filepath.Join(e.workspace, ".nanite"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(e.workspace, ".nanite", "settings.json"), b, 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(bin, "acp") // #nosec G204 -- the binary this test built.
			cmd.Env = append(os.Environ(), e.env...)
			cmd.Dir = e.workspace
			cmd.Stderr = os.Stderr
			p, err := acp.StartProcess(cmd)
			if err != nil {
				t.Fatal(err)
			}
			client := &acpHookClient{}
			conn := acp.NewClientConn(p, client, acp.ConnOptions{})
			t.Cleanup(func() { _ = conn.Close(); _ = p.Close(); _ = p.Wait() })
			ctx := t.Context()
			if _, err := conn.Initialize(ctx, acp.InitializeRequest{ClientInfo: &acp.Implementation{Name: "hook-test", Version: "0"}}); err != nil {
				t.Fatal(err)
			}
			s, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: e.workspace, MCPServers: []acp.MCPServer{}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Prompt(ctx, acp.PromptRequest{SessionID: s.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock(acpPermissionPrompt)}}); err != nil {
				t.Fatal(err)
			}
			client.mu.Lock()
			asked := len(client.asked)
			client.mu.Unlock()
			_, statErr := os.Stat(filepath.Join(e.workspace, "note.txt"))
			if withHook && (asked != 1 || statErr == nil) {
				t.Fatalf("with the hook: %d permission requests, note.txt written = %v", asked, statErr == nil)
			}
			if !withHook && (asked != 0 || statErr != nil) {
				t.Fatalf("without the hook: %d permission requests, note.txt: %v", asked, statErr)
			}
		})
	}
}
