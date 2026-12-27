// Package acpagent serves Nanite as an ACP agent (the Agent Client Protocol's
// agent role), on github.com/hollis-labs/libs/agent/acp.
//
// Each ACP session is one chat conversation of a chatrunner.Runner, so a turn
// runs exactly as it does for the Surface chat host: the runner's translation
// of Nanite's events into chatstream events, its approvals and its interrupted
// turns. This package turns those chatstream events into ACP session/update
// notifications and session/request_permission calls (see encode.go), and
// replays a session's transcript on session/load and on session/resume with
// replayFrom (see replay.go).
//
// The session id is a ULID the agent mints on session/new. It names the
// session's state the way the CLI's --session-id does (Host decides where that
// is), and the chat conversation, whose Nanite conversation is
// chatrunner.ConversationID(sessionID).
package acpagent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	acp "github.com/hollis-labs/libs/agent/acp"
	chat "github.com/hollis-labs/libs/agent/chat"
	"github.com/hollis-labs/nanite/chatrunner"
	"github.com/hollis-labs/nanite/internal/store"
)

// ErrNoSession is what Host.Open returns when a session to load or resume has
// no state.
var ErrNoSession = errors.New("acpagent: no such session")

// Host is where sessions live: the CLI's workspace mode or an agent
// directory.
type Host interface {
	// StateKey names the state a session uses. Sessions with the same key
	// share an agent data directory, which one process opens once: only one
	// of them has its runner open at a time.
	StateKey(id, cwd string) (string, error)
	// Open opens the runner for a session, with the client's cwd and MCP
	// servers. With create false the session must already exist; Open then
	// returns ErrNoSession (wrapped or not) when it has no state.
	Open(ctx context.Context, id, cwd string, servers []acp.MCPServer, create bool) (*chatrunner.Runner, error)
}

// Agent is the acp.Agent. It also serves session/load, session/resume (with
// replay), session/close, session/set_config_option (model and effort),
// session/set_mode (the permission mode) and steering (_session/steering).
type Agent struct {
	host  Host
	newID func() string // the session ids; tests replace store.NewID

	mu       sync.Mutex
	sessions map[string]*session
	holders  map[string]*session // by state key: the session whose runner is open
	runs     int
}

// session is one ACP session's state in this process.
type session struct {
	id, cwd, key string
	servers      []acp.MCPServer
	runner       *chatrunner.Runner // nil when another session holds its key
	busy         bool               // a turn or a replay is using runner
	turn         *turn              // the running turn, nil between turns
}

// turn is a running prompt, for steering: input that arrives before its run
// has started is held and given to the run when it starts.
type turn struct {
	id   acp.Turn // the ACP turn this prompt is
	mu   sync.Mutex
	run  chatrunner.Injector
	held []string
	done bool
}

// inject gives text to the turn and reports whether it took it.
func (t *turn) inject(text string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case t.done:
		return false
	case t.run == nil:
		t.held = append(t.held, text)
		return true
	}
	return t.run.Inject(text) == nil
}

// start gives the turn its run and the run what was held. The run has not
// asked the model anything yet, so it takes all of it.
func (t *turn) start(run chatrunner.Injector) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.run = run
	var errs []error
	for _, text := range t.held {
		errs = append(errs, run.Inject(text))
	}
	t.held = nil
	return errors.Join(errs...)
}

func (t *turn) end() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.done = true
}

var (
	_ acp.Agent              = (*Agent)(nil)
	_ acp.SessionLoader      = (*Agent)(nil)
	_ acp.SessionResumer     = (*Agent)(nil)
	_ acp.SessionCloser      = (*Agent)(nil)
	_ acp.Steerer            = (*Agent)(nil)
	_ acp.ConfigOptionSetter = (*Agent)(nil)
	_ acp.ModeSetter         = (*Agent)(nil)
)

// New returns an Agent over host.
func New(host Host) *Agent {
	return &Agent{host: host, newID: func() string { return store.NewID(time.Now().UTC()) },
		sessions: map[string]*session{}, holders: map[string]*session{}}
}

// Options are the ServerOptions `nanite acp` serves with: HTTP and SSE MCP
// servers (Nanite's .mcp.json takes both), and replay on session/resume
// advertised (acp.MetaResumeReplay), so a v1 client may ask for it.
func Options(version string) acp.ServerOptions {
	return acp.ServerOptions{
		Info:            &acp.Implementation{Name: "nanite", Title: "Nanite", Version: version},
		MCPCapabilities: acp.MCPCapabilities{HTTP: true, SSE: true},
		ResumeReplay:    true,
	}
}

// Close closes every open runner.
func (a *Agent) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	var errs []error
	for _, s := range a.sessions {
		if s.runner != nil {
			errs = append(errs, s.runner.Close())
			s.runner = nil
		}
	}
	clear(a.holders)
	return errors.Join(errs...)
}

// NewSession implements acp.Agent: a new ULID, its state created, its
// conversation created so a later load finds it even before a turn.
func (a *Agent) NewSession(ctx context.Context, req acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	id := a.newID()
	s, err := a.attach(ctx, id, req.Cwd, req.MCPServers, true)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	r, release, err := a.acquire(ctx, s)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	defer release()
	c, err := r.Agent().EnsureConversation(ctx, r.ConversationOf(id))
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	st, err := stateOf(ctx, c)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	return acp.NewSessionResponse{SessionID: id, ConfigOptions: st.config, Modes: st.modes}, nil
}

// LoadSession implements acp.SessionLoader: the session's transcript is
// replayed before the answer.
func (a *Agent) LoadSession(ctx context.Context, as *acp.Session, req acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	st, err := a.reattach(ctx, as, req.SessionID, req.Cwd, req.MCPServers, true)
	return acp.LoadSessionResponse{ConfigOptions: st.config, Modes: st.modes}, err
}

// ResumeSession implements acp.SessionResumer: the transcript is replayed only
// when the client asked with replayFrom (the server passes it on only when
// replay is advertised or the connection is v2).
func (a *Agent) ResumeSession(ctx context.Context, as *acp.Session, req acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	st, err := a.reattach(ctx, as, req.SessionID, req.Cwd, req.MCPServers, req.ReplayFrom != nil)
	return acp.ResumeSessionResponse{ConfigOptions: st.config, Modes: st.modes}, err
}

func (a *Agent) reattach(ctx context.Context, as *acp.Session, id, cwd string, servers []acp.MCPServer, replay bool) (sessionState, error) {
	s, err := a.attach(ctx, id, cwd, servers, false)
	if err != nil {
		return sessionState{}, err
	}
	r, release, err := a.acquire(ctx, s)
	if err != nil {
		return sessionState{}, err
	}
	defer release()
	c, err := r.Agent().Conversation(ctx, r.ConversationOf(id))
	if errors.Is(err, store.ErrNoConversation) {
		return sessionState{}, acp.ErrUnknownSession(id)
	}
	if err != nil {
		return sessionState{}, err
	}
	st, err := stateOf(ctx, c)
	if err != nil || !replay {
		return st, err
	}
	history, err := c.History(ctx)
	if err != nil {
		return sessionState{}, err
	}
	return st, replayHistory(ctx, as, history)
}

// CloseSession implements acp.SessionCloser: the session's runner is closed.
func (a *Agent) CloseSession(_ context.Context, as *acp.Session) error {
	a.mu.Lock()
	s := a.sessions[as.ID()]
	delete(a.sessions, as.ID())
	var r *chatrunner.Runner
	if s != nil && !s.busy {
		r = a.dropLocked(s)
	}
	a.mu.Unlock()
	if r != nil {
		return r.Close()
	}
	return nil
}

// attach records a session for id. With create false its state must exist.
// A session already attached in this process is reattached with the new cwd
// and servers: its runner reopens on next use if they changed.
func (a *Agent) attach(ctx context.Context, id, cwd string, servers []acp.MCPServer, create bool) (*session, error) {
	key, err := a.host.StateKey(id, cwd)
	if err != nil {
		return nil, acp.ErrInvalidParams(err.Error())
	}
	a.mu.Lock()
	old := a.sessions[id]
	if old != nil && old.busy {
		a.mu.Unlock()
		return nil, acp.NewError(acp.CodeInvalidRequest, "session "+id+" is busy")
	}
	var stale *chatrunner.Runner
	if old != nil {
		stale = a.dropLocked(old)
	}
	s := &session{id: id, cwd: cwd, key: key, servers: servers}
	a.sessions[id] = s
	a.mu.Unlock()
	if stale != nil {
		_ = stale.Close()
	}
	if _, err := a.open(ctx, s, create); err != nil {
		a.mu.Lock()
		if a.sessions[id] == s {
			delete(a.sessions, id)
		}
		a.mu.Unlock()
		if errors.Is(err, ErrNoSession) {
			return nil, acp.ErrUnknownSession(id)
		}
		return nil, err
	}
	return s, nil
}

// dropLocked forgets s's runner and returns it for closing; a.mu is held.
func (a *Agent) dropLocked(s *session) *chatrunner.Runner {
	r := s.runner
	s.runner = nil
	if a.holders[s.key] == s {
		delete(a.holders, s.key)
	}
	return r
}

// open opens s's runner unless it is open, first closing the runner of an
// idle session that holds the same state. It fails while that session is
// busy.
func (a *Agent) open(ctx context.Context, s *session, create bool) (*chatrunner.Runner, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s.runner != nil {
		return s.runner, nil
	}
	if h := a.holders[s.key]; h != nil && h != s {
		if h.busy {
			return nil, acp.NewError(acp.CodeInvalidRequest, fmt.Sprintf("session %s of the same agent state has a turn in progress", h.id))
		}
		if err := a.dropLocked(h).Close(); err != nil {
			return nil, err
		}
	}
	r, err := a.host.Open(ctx, s.id, s.cwd, s.servers, create)
	if err != nil {
		return nil, err
	}
	s.runner = r
	a.holders[s.key] = s
	return r, nil
}

// acquire opens s's runner and marks s busy until release.
func (a *Agent) acquire(ctx context.Context, s *session) (*chatrunner.Runner, func(), error) {
	r, err := a.open(ctx, s, true)
	if err != nil {
		return nil, nil, err
	}
	a.mu.Lock()
	s.busy = true
	a.mu.Unlock()
	return r, func() {
		a.mu.Lock()
		s.busy = false
		a.mu.Unlock()
	}, nil
}

func (a *Agent) session(id string) (*session, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.sessions[id]
	if s == nil {
		return nil, acp.ErrUnknownSession(id)
	}
	return s, nil
}

// Prompt implements acp.Agent: one chat turn on the session's runner, its
// events sent as session/update, its approvals asked with
// session/request_permission.
func (a *Agent) Prompt(ctx context.Context, as *acp.Session, req acp.PromptRequest) (acp.PromptResponse, error) {
	s, err := a.session(as.ID())
	if err != nil {
		return acp.PromptResponse{}, err
	}
	r, release, err := a.acquire(ctx, s)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	defer release()
	t := &turn{}
	t.id, _ = acp.TurnOf(ctx)
	a.mu.Lock()
	a.runs++
	runID := fmt.Sprintf("acp-%s-%d", s.id, a.runs)
	s.turn = t
	a.mu.Unlock()
	defer func() {
		t.end()
		a.mu.Lock()
		if s.turn == t {
			s.turn = nil
		}
		a.mu.Unlock()
	}()
	// The run is cancelled with Cancel, so that it ends with its own
	// terminal event; Server answers "cancelled" whatever this returns.
	run, err := r.Start(context.WithoutCancel(ctx), chat.Turn{ConversationID: s.id, RunID: runID, Text: promptText(req.Prompt)})
	if err != nil {
		return acp.PromptResponse{}, err
	}
	if in, ok := run.(chatrunner.Injector); ok {
		if err := t.start(in); err != nil {
			// The run ended before it could take what was held.
			slog.Warn("acpagent: steering input held for the turn was not taken", "session", s.id, "error", err.Error())
		}
	} else {
		t.end()
	}
	stop := context.AfterFunc(ctx, run.Cancel)
	defer stop()
	return newEncoder(as, run).turn(ctx)
}

// Steer implements acp.Steerer: the input joins the session's running turn
// if it is the turn the steer arrived for, which sends it with its next
// model request (chatrunner.Injector). A steer for a turn that has ended,
// or one that is ending, answers promptRequired, so the client sends the
// input as a prompt; it never reaches a later turn.
func (a *Agent) Steer(_ context.Context, as *acp.Session, target acp.Turn, req acp.SteeringRequest) (acp.SteeringResponse, error) {
	text := promptText(req.Prompt)
	if strings.TrimSpace(text) == "" {
		return acp.SteeringResponse{}, acp.ErrInvalidParams("the steering prompt has no text")
	}
	return a.steerTurn(as.ID(), target, text)
}

// steerTurn gives text to session id's running turn if it is target.
func (a *Agent) steerTurn(id string, target acp.Turn, text string) (acp.SteeringResponse, error) {
	s, err := a.session(id)
	if err != nil {
		return acp.SteeringResponse{}, err
	}
	a.mu.Lock()
	t := s.turn
	a.mu.Unlock()
	if t == nil || target.IsZero() || t.id != target || !t.inject(text) {
		return acp.SteeringResponse{Outcome: acp.SteeringPromptRequired}, nil
	}
	return acp.SteeringResponse{Outcome: acp.SteeringInjected}, nil
}
