package acpagent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/hollis-labs/libs/agent/acp"
	chat "github.com/hollis-labs/libs/agent/chat"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/provider/fake"
)

// steeredModel's first request waits for release, then lists the working
// directory; its second answers with the trailing user text, so the final
// message shows whether a steer reached it.
func steeredModel(started chan<- struct{}, release <-chan struct{}) *scriptedModel {
	return &scriptedModel{
		before: func(i int) {
			if i == 0 {
				close(started)
				<-release
			}
		},
		reply: func(i int, req llmtypes.ChatRequest) fake.Response {
			if i == 0 {
				return toolUse("call-1", "list_dir", `{"path":"."}`)
			}
			return fake.Text("Done. Last thing you said: " + lastUserText(req))
		},
	}
}

func steeringAgent(t *testing.T, model *scriptedModel) (*Agent, string) {
	t.Helper()
	root := t.TempDir()
	h := newTestHost(t, root)
	h.model = model
	a := New(h)
	a.newID = counter()
	return a, root
}

func userChunks(c *client) []string {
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

func agentText(c *client) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	for _, u := range c.updates {
		if u.Kind == acp.UpdateAgentMessageChunk {
			b.WriteString(u.Content.Text)
		}
	}
	return b.String()
}

func TestSteeringAdvertised(t *testing.T) {
	a, _ := steeringAgent(t, steeredModel(make(chan struct{}), nil))
	_, _, init := recordedConn(t, a, &client{})
	var sup acp.SteeringSupport
	if ok, err := init.Meta.Get(acp.MetaSteering, &sup); !ok || err != nil || !sup.Supported {
		t.Fatalf("initialize _meta = %s; want steering.supported", init.Meta)
	}
	if _, ok := init.AgentCapabilities.Meta[acp.MetaSteering]; ok {
		t.Error("steering under agentCapabilities._meta; Tether reads the top level")
	}
}

// The fixture: initialize advertising steering, a long turn, steering
// answered injected, the turn's final message reflecting the steer, then a
// steer after the turn (promptRequired) and session/load replaying the steer
// once.
func TestSteeringTranscript(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	model := steeredModel(started, release)
	a, root := steeringAgent(t, model)
	c := &client{answer: acp.PermissionAllowOnce}
	conn, rec, _ := recordedConn(t, a, c)
	cwd := t.TempDir()
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var resp acp.PromptResponse
	go func() {
		var err error
		resp, err = conn.Prompt(t.Context(), acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("Look around the project.")}})
		done <- err
	}()
	<-started
	steer, err := conn.Steer(t.Context(), sess.SessionID, []acp.ContentBlock{acp.TextBlock("Also tell me about the tests.")})
	if err != nil || steer.Outcome != acp.SteeringInjected {
		t.Fatalf("steer during the turn = %+v, %v; want injected", steer, err)
	}
	close(release)
	if err := <-done; err != nil || resp.StopReason != acp.StopEndTurn {
		t.Fatalf("prompt = %+v, %v", resp, err)
	}
	if got := agentText(c); got != "Done. Last thing you said: Also tell me about the tests." {
		t.Errorf("final message %q does not reflect the steer", got)
	}
	if got := userChunks(c); !slices.Equal(got, []string{"Also tell me about the tests."}) {
		t.Errorf("user_message_chunk during the turn = %q, want the steer once", got)
	}
	reqs := model.requests()
	if len(reqs) != 2 || !strings.Contains(lastUserText(reqs[1]), "Also tell me about the tests.") {
		t.Fatalf("model requests %d; second's user text %q", len(reqs), lastUserText(reqs[len(reqs)-1]))
	}
	// Idle now: the client sends it as a prompt.
	if steer, err := conn.Steer(t.Context(), sess.SessionID, []acp.ContentBlock{acp.TextBlock("one more")}); err != nil || steer.Outcome != acp.SteeringPromptRequired {
		t.Fatalf("steer when idle = %+v, %v", steer, err)
	}
	// Replay shows the steer once, after the tool call.
	c.mu.Lock()
	c.updates = nil
	c.mu.Unlock()
	if _, err := conn.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: sess.SessionID, Cwd: cwd}); err != nil {
		t.Fatal(err)
	}
	if got := userChunks(c); !slices.Equal(got, []string{"Look around the project.", "Also tell me about the tests."}) {
		t.Errorf("replayed user messages %q", got)
	}
	checkFixture(t, "steering.jsonl", rec.transcript(t, map[string]string{cwd: "<cwd>", root: "<agent>"}))
}

func TestSteeringUnknownSessionAndEmpty(t *testing.T) {
	a, _ := steeringAgent(t, steeredModel(make(chan struct{}), nil))
	conn, _, _ := recordedConn(t, a, &client{})
	_, err := conn.Steer(t.Context(), "nope", []acp.ContentBlock{acp.TextBlock("x")})
	var e *acp.Error
	if !errors.As(err, &e) || e.Code != acp.CodeResourceNotFound {
		t.Errorf("unknown session = %v, want -32002", err)
	}
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if steer, err := conn.Steer(t.Context(), sess.SessionID, []acp.ContentBlock{acp.TextBlock("idle")}); err != nil || steer.Outcome != acp.SteeringPromptRequired {
		t.Errorf("idle = %+v, %v", steer, err)
	}
}

// A steer racing session/cancel answers injected or promptRequired, never
// fails or hangs; the turn answers cancelled, and injected input is stored
// once. Run with -count=20 -race.
func TestSteeringRacesCancel(t *testing.T) {
	for i := 0; i < 5; i++ {
		started, release := make(chan struct{}), make(chan struct{})
		model := &scriptedModel{
			before: func(i int) {
				if i == 0 {
					close(started)
					<-release
				}
			},
			reply: func(int, llmtypes.ChatRequest) fake.Response { return fake.Response{Stall: true} },
		}
		a, _ := steeringAgent(t, model)
		c := &client{}
		conn, _, _ := recordedConn(t, a, c)
		cwd := t.TempDir()
		sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan acp.PromptResponse, 1)
		go func() {
			resp, _ := conn.Prompt(t.Context(), acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
			done <- resp
		}()
		<-started
		close(release)
		var wg sync.WaitGroup
		var steer acp.SteeringResponse
		var steerErr error
		wg.Go(func() {
			steer, steerErr = conn.Steer(t.Context(), sess.SessionID, []acp.ContentBlock{acp.TextBlock("racing")})
		})
		if err := conn.Cancel(t.Context(), sess.SessionID); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if steerErr != nil || (steer.Outcome != acp.SteeringInjected && steer.Outcome != acp.SteeringPromptRequired) {
			t.Fatalf("steer racing cancel = %+v, %v", steer, steerErr)
		}
		select {
		case resp := <-done:
			if resp.StopReason != acp.StopCancelled {
				t.Fatalf("turn = %+v", resp)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the turn did not end after cancel")
		}
		c.mu.Lock()
		c.updates = nil
		c.mu.Unlock()
		if _, err := conn.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: sess.SessionID, Cwd: cwd}); err != nil {
			t.Fatal(err)
		}
		want := []string{"go"}
		if steer.Outcome == acp.SteeringInjected {
			want = append(want, "racing")
		}
		if got := userChunks(c); !slices.Equal(got, want) {
			t.Fatalf("stored user messages %q, want %q (outcome %s)", got, want, steer.Outcome)
		}
	}
}

// runningTurn waits for session id's turn to start and returns its ACP turn.
func runningTurn(t *testing.T, a *Agent, id string, not acp.Turn) acp.Turn {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		var cur acp.Turn
		if s := a.sessions[id]; s != nil && s.turn != nil {
			cur = s.turn.id
		}
		a.mu.Unlock()
		if !cur.IsZero() && cur != not {
			return cur
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("no running turn")
	return acp.Turn{}
}

// A steer that arrived for turn A but reaches the adapter only after A was
// cancelled and turn B started answers promptRequired, and B never sees it
// (the reviewer's cross-turn case on the adapter side): Nanite gives input
// only to the turn it was for.
func TestSteeringForEndedTurnReachesNoLaterTurn(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	asked := make(chan int, 4)
	model := &scriptedModel{
		before: func(i int) { asked <- i },
		reply: func(i int, req llmtypes.ChatRequest) fake.Response {
			mu.Lock()
			seen = append(seen, lastUserText(req))
			mu.Unlock()
			return fake.Response{Stall: true}
		}}
	a, _ := steeringAgent(t, model)
	loaded := &client{}
	conn, _, _ := recordedConn(t, a, loaded)
	cwd := t.TempDir()
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	prompt := func(text string) chan acp.PromptResponse {
		out := make(chan acp.PromptResponse, 1)
		go func() {
			resp, _ := conn.Prompt(t.Context(), acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
			out <- resp
		}()
		return out
	}
	doneA := prompt("turn A")
	turnA := runningTurn(t, a, sess.SessionID, acp.Turn{})
	<-asked // A is with the model
	if err := conn.Cancel(t.Context(), sess.SessionID); err != nil {
		t.Fatal(err)
	}
	if r := <-doneA; r.StopReason != acp.StopCancelled {
		t.Fatalf("turn A = %+v", r)
	}
	doneB := prompt("turn B")
	turnB := runningTurn(t, a, sess.SessionID, turnA)
	<-asked // B is with the model
	if r, err := a.steerTurn(sess.SessionID, turnA, "for A only"); err != nil || r.Outcome != acp.SteeringPromptRequired {
		t.Fatalf("late steer for A = %+v, %v; want promptRequired", r, err)
	}
	if r, err := a.steerTurn(sess.SessionID, turnB, "for B"); err != nil || r.Outcome != acp.SteeringInjected {
		t.Fatalf("steer for B = %+v, %v", r, err)
	}
	if err := conn.Cancel(t.Context(), sess.SessionID); err != nil {
		t.Fatal(err)
	}
	<-doneB
	loaded.mu.Lock()
	loaded.updates = nil
	loaded.mu.Unlock()
	if _, err := conn.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: sess.SessionID, Cwd: cwd}); err != nil {
		t.Fatal(err)
	}
	got := userChunks(loaded)
	mu.Lock()
	if slices.ContainsFunc(seen, func(s string) bool { return strings.Contains(s, "for A only") }) {
		t.Errorf("the model saw A's steer: %q", seen)
	}
	mu.Unlock()
	if slices.Contains(got, "for A only") || !slices.Equal(got, []string{"turn A", "turn B", "for B"}) {
		t.Errorf("stored user messages %q: A's steer must be nowhere, B's once", got)
	}
}

// The same across a close and resume: a steer for turn A, delivered after
// A ended (cancelled, or finished) and the session was closed, resumed and
// runs turn B, answers promptRequired, and B never sees it (re-review of
// libs b6b35f43: turns restarted their numbering on resume).
func TestSteeringForTurnBeforeResumeReachesNoLaterTurn(t *testing.T) {
	for _, cancelA := range []bool{true, false} {
		name := "A finished"
		if cancelA {
			name = "A cancelled"
		}
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var seen []string
			asked := make(chan int, 4)
			model := &scriptedModel{
				before: func(i int) { asked <- i },
				reply: func(i int, req llmtypes.ChatRequest) fake.Response {
					mu.Lock()
					seen = append(seen, lastUserText(req))
					mu.Unlock()
					if i == 0 && !cancelA {
						return fake.Text("A done")
					}
					return fake.Response{Stall: true}
				}}
			a, _ := steeringAgent(t, model)
			loaded := &client{}
			conn, _, _ := recordedConn(t, a, loaded)
			cwd := t.TempDir()
			sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
			if err != nil {
				t.Fatal(err)
			}
			prompt := func(text string) chan acp.PromptResponse {
				out := make(chan acp.PromptResponse, 1)
				go func() {
					resp, _ := conn.Prompt(t.Context(), acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
					out <- resp
				}()
				return out
			}
			doneA := prompt("turn A")
			turnA := runningTurn(t, a, sess.SessionID, acp.Turn{})
			<-asked
			if cancelA {
				if err := conn.Cancel(t.Context(), sess.SessionID); err != nil {
					t.Fatal(err)
				}
			}
			<-doneA
			if err := conn.CloseSession(t.Context(), sess.SessionID); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.ResumeSession(t.Context(), acp.ResumeSessionRequest{SessionID: sess.SessionID, Cwd: cwd}); err != nil {
				t.Fatal(err)
			}
			doneB := prompt("turn B")
			turnB := runningTurn(t, a, sess.SessionID, turnA)
			<-asked
			if turnB == turnA {
				t.Fatalf("the resumed session's turn equals A's: %v", turnB)
			}
			if r, err := a.steerTurn(sess.SessionID, turnA, "for A only"); err != nil || r.Outcome != acp.SteeringPromptRequired {
				t.Fatalf("late steer for A = %+v, %v; want promptRequired", r, err)
			}
			if r, err := a.steerTurn(sess.SessionID, turnB, "for B"); err != nil || r.Outcome != acp.SteeringInjected {
				t.Fatalf("steer for B = %+v, %v", r, err)
			}
			if err := conn.Cancel(t.Context(), sess.SessionID); err != nil {
				t.Fatal(err)
			}
			<-doneB
			loaded.mu.Lock()
			loaded.updates = nil
			loaded.mu.Unlock()
			if _, err := conn.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: sess.SessionID, Cwd: cwd}); err != nil {
				t.Fatal(err)
			}
			got := userChunks(loaded)
			if slices.Contains(got, "for A only") || !slices.Equal(got, []string{"turn A", "turn B", "for B"}) {
				t.Errorf("stored user messages %q: A's steer must be nowhere, B's once", got)
			}
			mu.Lock()
			defer mu.Unlock()
			if slices.ContainsFunc(seen, func(s string) bool { return strings.Contains(s, "for A only") }) {
				t.Errorf("the model saw A's steer: %q", seen)
			}
		})
	}
}

// A steer that arrives while its turn is still being admitted (before the
// turn's run exists) answers promptRequired, never injected: when the
// admission then fails, nothing acknowledged is lost, and the client sends
// it as a prompt instead (review 34175).
func TestSteeringDuringAdmissionIsPromptRequired(t *testing.T) {
	admitting, refuse := make(chan struct{}), make(chan struct{})
	a, root := steeringAgent(t, echoScript())
	_ = root
	h := a.host.(*testHost)
	var once sync.Once
	h.turnProfile = func(context.Context, chat.Turn) (string, map[string]string, error) {
		first := false
		once.Do(func() { first = true })
		if !first {
			return "", nil, nil
		}
		close(admitting)
		<-refuse
		return "", nil, errors.New("admission refused for the test")
	}
	c := &client{}
	conn, _, _ := recordedConn(t, a, c)
	cwd := t.TempDir()
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := conn.Prompt(t.Context(), acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("turn A")}})
		done <- err
	}()
	<-admitting
	steer, err := conn.Steer(t.Context(), sess.SessionID, []acp.ContentBlock{acp.TextBlock("during admission")})
	if err != nil || steer.Outcome != acp.SteeringPromptRequired {
		t.Fatalf("steer during admission = %+v, %v; want promptRequired", steer, err)
	}
	close(refuse)
	if err := <-done; err == nil {
		t.Fatal("the refused turn answered")
	}
	// The client resends it as a prompt, which runs.
	say(t, conn, sess.SessionID, "during admission")
	c.mu.Lock()
	c.updates = nil
	c.mu.Unlock()
	if _, err := conn.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: sess.SessionID, Cwd: cwd}); err != nil {
		t.Fatal(err)
	}
	if got := userChunks(c); !slices.Equal(got, []string{"during admission"}) {
		t.Errorf("replayed user messages %q, want the resent prompt once", got)
	}
}

// A steer that arrives just as its turn ends is either injected, and then
// shown exactly once in the live stream and in replay, or answered
// promptRequired and shown nowhere; it is never acknowledged and lost (D8,
// with agent/chat v0.4.1 keeping a taken steer in the stream). Many rounds
// vary where in the turn's end it lands.
func TestSteeringNearTurnEnd(t *testing.T) {
	outcomes := map[string]int{}
	for i := 0; i < 30; i++ {
		started, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		model := echoScript()
		model.before = func(int) {
			once.Do(func() {
				close(started)
				<-release
			})
		}
		a, _ := steeringAgent(t, model)
		c := &client{}
		conn, _, _ := recordedConn(t, a, c)
		cwd := t.TempDir()
		sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
		if err != nil {
			t.Fatal(err)
		}
		const steerText = "near the end"
		done := make(chan error, 1)
		go func() {
			_, err := conn.Prompt(t.Context(), acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("quick")}})
			done <- err
		}()
		// The model is answering: release its final answer and steer at
		// once, a little later each round, so the steer lands around the
		// turn's end.
		<-started
		close(release)
		time.Sleep(time.Duration(i) * 400 * time.Microsecond)
		steer, err := conn.Steer(t.Context(), sess.SessionID, []acp.ContentBlock{acp.TextBlock(steerText)})
		if err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		outcomes[steer.Outcome]++
		count := func() int {
			n := 0
			for _, u := range userChunks(c) {
				if u == steerText {
					n++
				}
			}
			return n
		}
		live := count()
		c.mu.Lock()
		c.updates = nil
		c.mu.Unlock()
		if _, err := conn.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: sess.SessionID, Cwd: cwd}); err != nil {
			t.Fatal(err)
		}
		replayed := count()
		switch steer.Outcome {
		case acp.SteeringInjected:
			if live != 1 || replayed != 1 {
				t.Fatalf("round %d: injected steer shown %d times live and %d in replay, want 1 and 1", i, live, replayed)
			}
		case acp.SteeringPromptRequired:
			if live != 0 || replayed != 0 {
				t.Fatalf("round %d: promptRequired steer shown %d live, %d replay", i, live, replayed)
			}
		}
	}
	t.Logf("outcomes over 30 rounds: %v", outcomes)
}
