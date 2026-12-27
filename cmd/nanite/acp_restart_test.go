package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/hollis-labs/libs/agent/acp"
)

// recordingGateway is acpGateway's OpenAI-compatible endpoint that keeps
// every request body: acpLongPrompt holds its stream open until the client
// goes away; anything else answers text.json.
type recordingGateway struct {
	mu     sync.Mutex
	bodies []string
}

func (g *recordingGateway) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.bodies...)
}

func newRecordingGateway(t *testing.T) (*recordingGateway, string) {
	t.Helper()
	text := replayFixture(t, "text.json").Response.Body
	events := strings.SplitAfter(text, "\n\n")
	held := strings.Join(events[:2], "")
	g := &recordingGateway{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.bodies = append(g.bodies, string(body))
		g.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		if bytes.Contains(body, []byte(acpLongPrompt)) && !bytes.Contains(body, []byte("turn B")) {
			_, _ = fmt.Fprint(w, held)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		_, _ = fmt.Fprint(w, text)
	}))
	t.Cleanup(srv.Close)
	return g, srv.URL + "/v1"
}

type restartClient struct {
	mu      sync.Mutex
	updates []acp.SessionUpdate
}

func (c *restartClient) SessionUpdate(_ context.Context, n acp.SessionNotification) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updates = append(c.updates, n.Update)
}

func (c *restartClient) RequestPermission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.Selected("reject_once"), nil
}

func (c *restartClient) userTexts() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, u := range c.updates {
		if u.Kind == acp.UpdateUserMessageChunk {
			out = append(out, u.Content.Text)
		}
	}
	return out
}

func startACP(t *testing.T, env []string, c acp.ClientHandler) (*acp.ClientConn, *acp.Process) {
	t.Helper()
	cmd := exec.Command(testNanite(t), "acp") // #nosec G204 -- this test binary, run as nanite.
	cmd.Env = env
	cmd.Stderr = os.Stderr
	p, err := acp.StartProcess(cmd)
	if err != nil {
		t.Fatal(err)
	}
	conn := acp.NewClientConn(p, c, acp.ConnOptions{})
	if _, err := conn.Initialize(t.Context(), acp.InitializeRequest{}); err != nil {
		t.Fatal(err)
	}
	return conn, p
}

// Turn identity across a restart, with a real second process: process 1
// runs turn A and accepts a steer for it that is still pending when the
// process exits; process 2 resumes the session and runs turn B. Nothing of
// A reaches B's model request, and replay shows each input at most once
// (B's exactly once). Turn identities are in-memory only (never written to
// the transcript, conversation state or a replay cursor), so process 2
// cannot compare one with process 1's.
func TestACPRestartThenResume(t *testing.T) {
	e := newACPEnv(t)
	gw, url := newRecordingGateway(t)
	var env []string
	for _, kv := range e.env {
		if strings.HasPrefix(kv, "NANITE_GATEWAY_URL=") {
			kv = "NANITE_GATEWAY_URL=" + url
		}
		env = append(env, kv)
	}
	env = append(env, "PATH="+os.Getenv("PATH"))

	// Process 1: turn A held at the model, a steer accepted, then exit.
	c1 := &restartClient{}
	conn1, p1 := startACP(t, env, c1)
	sess, err := conn1.NewSession(t.Context(), acp.NewSessionRequest{Cwd: e.workspace})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn1.Conn().Send(acp.MethodSessionPrompt, acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock(acpLongPrompt)}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for len(gw.requests()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	steer, err := conn1.Steer(t.Context(), sess.SessionID, []acp.ContentBlock{acp.TextBlock("for A only")})
	if err != nil || steer.Outcome != acp.SteeringInjected {
		t.Fatalf("steer during A = %+v, %v", steer, err)
	}
	_ = conn1.Close()
	_ = p1.Close()
	_ = p1.Wait()
	sentA := len(gw.requests())

	// Process 2: resume the session and run turn B.
	c2 := &restartClient{}
	conn2, p2 := startACP(t, env, c2)
	defer func() {
		_ = conn2.Close()
		_ = p2.Close()
		_ = p2.Wait()
	}()
	if _, err := conn2.ResumeSession(t.Context(), acp.ResumeSessionRequest{SessionID: sess.SessionID, Cwd: e.workspace}); err != nil {
		t.Fatal(err)
	}
	resp, err := conn2.Prompt(t.Context(), acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("turn B")}})
	if err != nil || resp.StopReason != acp.StopEndTurn {
		t.Fatalf("turn B = %+v, %v", resp, err)
	}
	for _, body := range gw.requests()[sentA:] {
		var req struct {
			Messages []json.RawMessage `json:"messages"`
		}
		_ = json.Unmarshal([]byte(body), &req)
		if n := len(req.Messages); n > 0 && strings.Contains(string(req.Messages[n-1]), "for A only") {
			t.Errorf("A's steer is B's input: %s", req.Messages[n-1])
		}
	}
	if steer, err := conn2.Steer(t.Context(), sess.SessionID, []acp.ContentBlock{acp.TextBlock("late")}); err != nil || steer.Outcome != acp.SteeringPromptRequired {
		t.Errorf("steer after B = %+v, %v", steer, err)
	}

	// Replay: each input at most once, B's exactly once.
	if _, err := conn2.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: sess.SessionID, Cwd: e.workspace}); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, text := range c2.userTexts() {
		counts[text]++
	}
	for text, n := range counts {
		if n > 1 {
			t.Errorf("replay shows %q %d times", text, n)
		}
	}
	// A clean exit ends turn A, which stores the steer it accepted; so
	// replay is A's prompt, A's steer, B's prompt, once each and in order.
	if got, want := c2.userTexts(), []string{acpLongPrompt, "for A only", "turn B"}; !slices.Equal(got, want) {
		t.Errorf("replayed user inputs %q, want %q", got, want)
	}
}
