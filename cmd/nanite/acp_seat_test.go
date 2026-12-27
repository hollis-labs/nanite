package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/hollis-labs/libs/agent/acp"
)

// seatClient records agent text.
type seatClient struct {
	mu   sync.Mutex
	text strings.Builder
}

func (c *seatClient) SessionUpdate(_ context.Context, n acp.SessionNotification) {
	if n.Update.Kind == acp.UpdateAgentMessageChunk {
		c.mu.Lock()
		c.text.WriteString(n.Update.Content.Text)
		c.mu.Unlock()
	}
}

func (c *seatClient) RequestPermission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.Selected("reject_once"), nil
}

// seatPrompt starts `nanite acp` with exactly env (nothing inherited) and
// sends one prompt in a new session in cwd.
func seatPrompt(t *testing.T, env []string, cwd, text string) (acp.PromptResponse, string, error) {
	t.Helper()
	cmd := exec.Command(testNanite(t), "acp") // #nosec G204 -- this test binary, run as nanite.
	cmd.Env = env
	cmd.Stderr = os.Stderr
	p, err := acp.StartProcess(cmd)
	if err != nil {
		t.Fatal(err)
	}
	c := &seatClient{}
	conn := acp.NewClientConn(p, c, acp.ConnOptions{})
	defer func() {
		_ = conn.Close()
		_ = p.Close()
		_ = p.Wait()
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	if _, err := conn.Initialize(ctx, acp.InitializeRequest{}); err != nil {
		t.Fatal(err)
	}
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := conn.Prompt(ctx, acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
	c.mu.Lock()
	defer c.mu.Unlock()
	return resp, c.text.String(), err
}

// A Tether seat gives Nanite a private HOME and XDG_CONFIG_HOME, so no
// configuration file and no keychain entry can name the key. The key
// reference in the environment alone (NANITE_PROVIDER_KEY_REF_<PROVIDER>)
// answers a prompt; without it, the error names the environment options.
func TestACPSeatEnvOnlyCredentials(t *testing.T) {
	e := newACPEnv(t)
	var ref string
	var env []string
	for _, kv := range e.env {
		if v, ok := strings.CutPrefix(kv, "NANITE_GATEWAY_KEY_REF="); ok {
			ref = v
			continue
		}
		env = append(env, kv)
	}
	if ref == "" {
		t.Fatal("newACPEnv has no key reference")
	}
	env = append(env, "PATH="+os.Getenv("PATH"))
	if entries, _ := os.ReadDir(filepath.Join(filepath.Dir(e.home), "..", "config")); len(entries) != 0 {
		t.Fatalf("the seat's XDG_CONFIG_HOME is not empty: %v", entries)
	}

	resp, text, err := seatPrompt(t, append(env, "NANITE_PROVIDER_KEY_REF_OPENAI="+ref), e.workspace, "hello")
	if err != nil || resp.StopReason != acp.StopEndTurn || !strings.Contains(text, "pong") {
		t.Fatalf("env-only prompt = %+v %q, %v", resp, text, err)
	}

	_, _, err = seatPrompt(t, env, e.workspace, "hello")
	if err == nil {
		t.Fatal("a prompt with no key answered")
	}
	for _, want := range []string{"NANITE_PROVIDER_KEY_REF_OPENAI", "NANITE_GATEWAY_KEY_REF", "NANITE_PROVIDER_KEY_ENV=1"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("no-key error does not name %s: %v", want, err)
		}
	}
}
