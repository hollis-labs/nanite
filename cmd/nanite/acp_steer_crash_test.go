package main

import (
	"bufio"
	"bytes"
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
	"github.com/hollis-labs/nanite/internal/acpagent"
	"github.com/hollis-labs/nanite/internal/crashpoint"
)

// Durable steering across a SIGKILL. A steer the agent answered "injected"
// is in the transcript (fsynced) first; the message that stores it clears it
// in the same record. Whatever the kill point, the input reaches the model
// exactly once and a replay shows it exactly once; a resume or load never
// starts a turn.

const (
	steerHoldPrompt = "d9: hold the model"
	steerTurnB      = "d9: turn B"
)

// holdGateway is an OpenAI-compatible endpoint that keeps every request
// body. A request whose last message is steerHoldPrompt gets the first
// events of text.json, then the rest once release is called (or nothing
// more, until the client goes away); any other request gets text.json.
type holdGateway struct {
	mu       sync.Mutex
	bodies   []string
	released chan struct{}
	once     sync.Once
}

func newHoldGateway(t *testing.T) (*holdGateway, string) {
	t.Helper()
	text := replayFixture(t, "text.json").Response.Body
	events := strings.SplitAfter(text, "\n\n")
	head, rest := strings.Join(events[:2], ""), strings.Join(events[2:], "")
	g := &holdGateway{released: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.bodies = append(g.bodies, string(body))
		g.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		var req struct {
			Messages []json.RawMessage `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		if n := len(req.Messages); n > 0 && bytes.Contains(req.Messages[n-1], []byte(steerHoldPrompt)) {
			_, _ = fmt.Fprint(w, head)
			w.(http.Flusher).Flush()
			select {
			case <-g.released:
				_, _ = fmt.Fprint(w, rest)
			case <-r.Context().Done():
			}
			return
		}
		_, _ = fmt.Fprint(w, text)
	}))
	t.Cleanup(srv.Close)
	return g, srv.URL + "/v1"
}

func (g *holdGateway) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.bodies...)
}

func (g *holdGateway) release() { g.once.Do(func() { close(g.released) }) }

// crashProc is a `nanite acp` the test can SIGKILL, with its stderr lines.
type crashProc struct {
	conn  *acp.ClientConn
	cmd   *exec.Cmd
	proc  *acp.Process
	lines chan string
}

func startCrashProc(t *testing.T, env []string, c acp.ClientHandler) *crashProc {
	t.Helper()
	cmd := exec.Command(testNanite(t), "acp") // #nosec G204 -- this test binary, run as nanite.
	cmd.Env = env
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = pw
	p, err := acp.StartProcess(cmd)
	_ = pw.Close()
	if err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 256)
	go func() {
		s := bufio.NewScanner(pr)
		for s.Scan() {
			_, _ = fmt.Fprintln(os.Stderr, s.Text())
			select {
			case lines <- s.Text():
			default:
			}
		}
		_ = pr.Close()
	}()
	conn := acp.NewClientConn(p, c, acp.ConnOptions{})
	if _, err := conn.Initialize(t.Context(), acp.InitializeRequest{}); err != nil {
		t.Fatal(err)
	}
	cp := &crashProc{conn: conn, cmd: cmd, proc: p, lines: lines}
	t.Cleanup(cp.kill)
	return cp
}

// kill is SIGKILL: no deferred work, no clean turn end.
func (cp *crashProc) kill() {
	if cp.cmd.ProcessState == nil {
		_ = cp.cmd.Process.Kill()
	}
	_ = cp.conn.Close()
	_ = cp.proc.Close()
	_ = cp.proc.Wait()
}

// exit closes the process cleanly: stdin closed, waited for.
func (cp *crashProc) exit() {
	_ = cp.conn.Close()
	_ = cp.proc.Close()
	_ = cp.proc.Wait()
}

func (cp *crashProc) waitLine(t *testing.T, want string) {
	t.Helper()
	timeout := time.After(60 * time.Second)
	for {
		select {
		case line := <-cp.lines:
			if strings.Contains(line, want) {
				return
			}
		case <-timeout:
			t.Fatalf("no %q on stderr", want)
		}
	}
}

// userInput is a replayed user_message_chunk.
type userInput struct {
	Text      string
	Recovered bool
}

func (c *restartClient) userInputs() []userInput {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []userInput
	for _, u := range c.updates {
		if u.Kind != acp.UpdateUserMessageChunk {
			continue
		}
		var recovered bool
		_, _ = u.Meta.Get(acpagent.MetaRecovered, &recovered)
		out = append(out, userInput{u.Content.Text, recovered})
	}
	return out
}

func (c *restartClient) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updates = nil
}

// steerEnv is newACPEnv's environment on gw's URL.
func steerEnv(t *testing.T, url string) (acpEnv, []string) {
	t.Helper()
	e := newACPEnv(t)
	var env []string
	for _, kv := range e.env {
		if strings.HasPrefix(kv, "NANITE_GATEWAY_URL=") {
			kv = "NANITE_GATEWAY_URL=" + url
		}
		env = append(env, kv)
	}
	return e, append(env, "PATH="+os.Getenv("PATH"))
}

// steerHeld starts a session's turn on steerHoldPrompt, waits until its
// model request is held, and steers it with text: the answer must be
// injected.
func steerHeld(t *testing.T, cp *crashProc, gw *holdGateway, cwd, text string) string {
	t.Helper()
	sess, err := cp.conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.conn.Conn().Send(acp.MethodSessionPrompt, acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock(steerHoldPrompt)}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for len(gw.requests()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(gw.requests()) == 0 {
		t.Fatal("the turn never reached the model")
	}
	steer, err := cp.conn.Steer(t.Context(), sess.SessionID, []acp.ContentBlock{acp.TextBlock(text)})
	if err != nil || steer.Outcome != acp.SteeringInjected {
		t.Fatalf("steer = %+v, %v", steer, err)
	}
	return sess.SessionID
}

// load replays the session to c (from empty) and returns the user inputs.
func load(t *testing.T, cp *crashProc, c *restartClient, id, cwd string) []userInput {
	t.Helper()
	c.reset()
	if _, err := cp.conn.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: id, Cwd: cwd}); err != nil {
		t.Fatal(err)
	}
	return c.userInputs()
}

// promptB runs turn B and checks its model request carries text exactly
// once, ahead of turn B's own text.
func promptB(t *testing.T, cp *crashProc, gw *holdGateway, id, text string) {
	t.Helper()
	before := len(gw.requests())
	resp, err := cp.conn.Prompt(t.Context(), acp.PromptRequest{SessionID: id, Prompt: []acp.ContentBlock{acp.TextBlock(steerTurnB)}})
	if err != nil || resp.StopReason != acp.StopEndTurn {
		t.Fatalf("turn B = %+v, %v", resp, err)
	}
	sent := gw.requests()[before:]
	if len(sent) != 1 {
		t.Fatalf("turn B made %d model requests, want 1", len(sent))
	}
	body := sent[0]
	if n := strings.Count(body, text); n != 1 {
		t.Errorf("turn B's model request carries %q %d times, want once:\n%s", text, n, body)
	}
	if i, j := strings.Index(body, text), strings.Index(body, steerTurnB); i < 0 || j < 0 || i > j {
		t.Errorf("the steer is not ahead of turn B's text:\n%s", body)
	}
}

func wantInputs(t *testing.T, what string, got, want []userInput) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s replays %+v, want %+v", what, got, want)
	}
}

// Killed after the steer was acknowledged and before the turn took it: the
// pending record alone holds it. The restart replays it once, recovered;
// the next turn sends it once, ahead of its text, and stores it.
func TestACPSteerKilledBeforeDrain(t *testing.T) {
	gw, url := newHoldGateway(t)
	e, env := steerEnv(t, url)
	const steer = "steer one: after ack, before drain"

	p1 := startCrashProc(t, env, &restartClient{})
	id := steerHeld(t, p1, gw, e.workspace, steer)
	p1.kill()
	sent := len(gw.requests())

	c2 := &restartClient{}
	p2 := startCrashProc(t, env, c2)
	recovered := []userInput{{steerHoldPrompt, false}, {steer, true}}
	wantInputs(t, "load after the kill", load(t, p2, c2, id, e.workspace), recovered)
	if n := len(gw.requests()); n != sent {
		t.Fatalf("loading started a turn: %d model requests, want %d", n, sent)
	}
	promptB(t, p2, gw, id, steer)
	wantInputs(t, "load after turn B", load(t, p2, c2, id, e.workspace), append(recovered, userInput{steerTurnB, false}))
}

// Killed after the turn wrote the message that stores the steer (its record
// fsynced) and before the index committed it and cleared the pending input:
// the restart projects that record again, which does both. The steer is the
// turn's own, not recovered; it is sent once more only as history.
func TestACPSteerKilledAfterFold(t *testing.T) {
	gw, url := newHoldGateway(t)
	e, env := steerEnv(t, url)
	const steer = "steer two: after fold, before clear"

	p1 := startCrashProc(t, append(slices.Clone(env), crashpoint.Env+"="+crashpoint.FoldProjecting), &restartClient{})
	id := steerHeld(t, p1, gw, e.workspace, steer)
	gw.release() // the model answers; the turn stores the steer before its next request
	p1.waitLine(t, "crashpoint "+crashpoint.FoldProjecting)
	p1.kill()
	sent := len(gw.requests())
	for _, body := range gw.requests() {
		if strings.Contains(body, steer) {
			t.Fatalf("a model request before the kill carried the steer: %s", body)
		}
	}

	c2 := &restartClient{}
	p2 := startCrashProc(t, env, c2)
	folded := []userInput{{steerHoldPrompt, false}, {steer, false}}
	wantInputs(t, "load after the kill", load(t, p2, c2, id, e.workspace), folded)
	if n := len(gw.requests()); n != sent {
		t.Fatalf("loading started a turn: %d model requests, want %d", n, sent)
	}
	promptB(t, p2, gw, id, steer)
	wantInputs(t, "load after turn B", load(t, p2, c2, id, e.workspace), append(folded, userInput{steerTurnB, false}))
}

// Killed with a steer pending, then resumed twice across two more processes
// (resume and load in one, a clean exit, load twice in the next) before the
// next turn: no resume or load starts a turn or folds the input, each
// replays it once, and the next turn sends it once.
func TestACPSteerDoubleResume(t *testing.T) {
	gw, url := newHoldGateway(t)
	e, env := steerEnv(t, url)
	const steer = "steer three: resumed twice"

	p1 := startCrashProc(t, env, &restartClient{})
	id := steerHeld(t, p1, gw, e.workspace, steer)
	p1.kill()
	sent := len(gw.requests())
	recovered := []userInput{{steerHoldPrompt, false}, {steer, true}}

	c2 := &restartClient{}
	p2 := startCrashProc(t, env, c2)
	if _, err := p2.conn.ResumeSession(t.Context(), acp.ResumeSessionRequest{SessionID: id, Cwd: e.workspace}); err != nil {
		t.Fatal(err)
	}
	wantInputs(t, "the first process's load", load(t, p2, c2, id, e.workspace), recovered)
	p2.exit()

	c3 := &restartClient{}
	p3 := startCrashProc(t, env, c3)
	if _, err := p3.conn.ResumeSession(t.Context(), acp.ResumeSessionRequest{SessionID: id, Cwd: e.workspace}); err != nil {
		t.Fatal(err)
	}
	wantInputs(t, "the second process's first load", load(t, p3, c3, id, e.workspace), recovered)
	wantInputs(t, "the second process's second load", load(t, p3, c3, id, e.workspace), recovered)
	if n := len(gw.requests()); n != sent {
		t.Fatalf("resuming started a turn: %d model requests, want %d", n, sent)
	}
	promptB(t, p3, gw, id, steer)
	wantInputs(t, "load after turn B", load(t, p3, c3, id, e.workspace), append(recovered, userInput{steerTurnB, false}))
}
