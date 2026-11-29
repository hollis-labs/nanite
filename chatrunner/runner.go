package chatrunner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	chat "github.com/hollis-labs/libs/agent/chat"
	"github.com/hollis-labs/libs/agent/steer"
	chatstream "github.com/hollis-labs/libs/ui/ui-go/chatstream"
	"github.com/hollis-labs/nanite/agent"
)

// Options configures a Runner.
type Options struct {
	// TurnTools resolves the tool boundary for every new root turn or dispatch.
	// An error refuses admission. Recovery restores the journal without this hook.
	TurnTools func(context.Context, chat.Turn) (*agent.ToolPolicy, error)
	// Mailbox enables slow polling of the agent’s Tether mailbox.
	Mailbox *MailboxOptions

	// TurnProfile selects a composed profile and non-credential request headers
	// before a turn starts. Nil retains the agent defaults. Recovery uses the
	// interrupted turn's persisted profile, without calling this hook.
	TurnProfile func(context.Context, chat.Turn) (agentDir string, headers map[string]string, err error)
	// Agent opens the Nanite agent. Dir is required. Gate is set by the
	// runner and must be left nil; PDP, when set, is consulted before the
	// runner's own checks. Builtins chooses Nanite's own tool groups as usual
	// (none by default for an embedded agent).
	Agent agent.Options
	// Tools are the host's tools. Replace them later with SetTools.
	Tools []Tool
	// Ask is called before each host-tool call. Returning true makes that
	// call ask first, whatever the tool's level. It can only make a call
	// stricter.
	Ask func(ctx context.Context, call Call) bool
	// Granted reports whether the host holds a standing grant that covers a
	// call (one it stored through chat.Grants). A covered call runs without
	// asking. It is not consulted for a LevelConfirm tool.
	Granted func(ctx context.Context, call Call) bool
	// ContextSlot is the slot the turn's context is placed in. Default
	// agent.SlotUserContext.
	ContextSlot agent.SlotName
	// Observe publishes a run the runner began itself on a chat
	// conversation; set it to the chat Service's Observe. With it, a notice
	// posted while no turn runs (a background subtask finishing, a relayed
	// ask waiting) reaches the wire as a nanite.notice activity, and Dispatch
	// can publish a host dispatch. Without it, such notices wait for the
	// conversation's next turn.
	Observe func(ctx context.Context, conversationID string, turn chat.Turn, run chat.Run) error
	// NoticeTurns makes a notice posted while no turn runs start a notice
	// turn (agent.SourceNotice; its user message is agent.NoticeTurnText and
	// the notice reaches the model in the session slot), instead of only
	// announcing it. A chained notice (caused by work a notice turn started)
	// never starts one, and at most three notice turns follow one another
	// before a user turn. The turn starts only once the Service adopts it.
	// It needs Observe. Off by default.
	NoticeTurns bool
	// Desk turns on the front desk: intake planning on each user message,
	// plans dispatched as background subtasks and tracked by topic, and a
	// delivery editor that paces the notices no running turn carried into
	// composed messages. Nil leaves notices published one by one as they
	// arrive. It needs Observe.
	Desk *DeskOptions
	// Situation, with Agent.Steering, says what is in front of the person
	// for a turn (the window in front, the open windows, the layout), for
	// steering. Nil steers with no situation.
	Situation func(turn chat.Turn) steer.Situation
	// OnSteered, with Agent.Steering, sees what steering decided for each
	// root turn, including the reflex actions for the host to carry out, and
	// what a host event during the turn fired (a Steered with Event set, as
	// after a compaction).
	// Those actions never go on the wire; the nanite.steer activity carries
	// the rest. It runs inline with the turn's wire events: keep it fast,
	// and hand slow work off.
	OnSteered func(chatID string, s agent.Steered)
	// ResumeInterrupted makes RecoverTurns resume each turn the previous
	// process left unfinished. Without it, RecoverTurns offers each one to
	// the owner (a nanite.interrupted activity) to Resume or Discard. A turn
	// whose conversation fails integrity checks is never resumed: it is
	// offered for Discard only, and RecoverTurns reports the refusal.
	ResumeInterrupted bool
	// InterruptedHold is how long an interrupted turn waits for the owner
	// (or RecoverTurns) before the runner discards it (default 15 minutes;
	// negative waits indefinitely). The front desk's work on that chat
	// waits meanwhile. The clock survives a restart.
	InterruptedHold time.Duration
	// AuthPoll is the first wait between looks at a pending Warden grant
	// request a turn waited on (default 30s); it doubles up to five
	// minutes. When the request is decided, every chat that waited gets a
	// notice (NoticeKindAuth); see Runner.AuthDecided.
	AuthPoll time.Duration
	// AuthStatus looks up a grant request's status; nil asks Warden
	// (agent.Agent.AuthRequest). A host pushed decisions calls
	// Runner.AuthDecided instead.
	AuthStatus AuthStatus
	// AuthWaitMax is how long a grant request is watched without a decision
	// before the runner gives up and tells the chats that waited (default
	// 24 hours). A request Warden no longer shows (not found or forbidden)
	// is given up at once.
	AuthWaitMax time.Duration
}

// Runner is a chat.Runner backed by one Nanite agent.
type Runner struct {
	mailboxDone chan struct{}

	agent    *agent.Agent
	opts     Options
	replaced chan string

	mu     sync.Mutex
	tools  map[string]Tool
	active map[string]*run // by Nanite conversation ID
	// chats maps a Nanite conversation to the chat conversation it serves,
	// kept after its turn ends: a background subtask's ask may be decided
	// between turns.
	chats map[string]string
	// stopNotices ends the notice listener; noticesDone is closed when it
	// has stopped.
	stopNotices context.CancelFunc
	noticesDone chan struct{}
	// noticeTurns counts notice turns in a row per Nanite conversation;
	// a user turn resets it.
	noticeTurns map[string]int
	// publishers publishes each conversation's notices in order;
	// publishing counts the running ones.
	publishers map[string]*publisher
	publishing sync.WaitGroup
	noticeCtx  context.Context
	closed     bool
	desk       *Desk
	// recorded is the Nanite conversations whose chat is saved as host
	// state in this process.
	recorded map[string]bool
	// holds is the interrupted turns waiting for the owner, by chat;
	// resuming is the chats whose turn a Resume has claimed.
	holds    map[string]*hold
	resuming map[string]bool
	// resetting is the chats a ResetChat has claimed: no run starts on them.
	resetting map[string]bool
	// generations counts how many times each chat was reset (ResetChat):
	// it picks the Nanite conversation that serves the chat now.
	generations map[string]int
	// serving is set once the chat Service is known to run.
	serving bool
	// auth is the Warden grant requests turns wait on.
	auth authWaits
}

var _ chat.Runner = (*Runner)(nil)

// Open opens the agent directory and returns a runner for it. Close it when
// the host shuts down.
func Open(ctx context.Context, opts Options) (*Runner, error) {
	if opts.Agent.Gate != nil {
		return nil, errors.New("chatrunner: Options.Agent.Gate must be nil; approvals are answered on the chat wire")
	}
	if opts.ContextSlot == "" {
		opts.ContextSlot = agent.SlotUserContext
	}
	if opts.Desk != nil && opts.Observe == nil {
		return nil, errors.New("chatrunner: Options.Desk needs Options.Observe")
	}
	r := &Runner{opts: opts, replaced: make(chan string), active: map[string]*run{}, chats: map[string]string{}, noticeTurns: map[string]int{}, publishers: map[string]*publisher{},
		recorded: map[string]bool{}, holds: map[string]*hold{}, resuming: map[string]bool{}, resetting: map[string]bool{}}
	if opts.Desk != nil {
		desk := *opts.Desk
		if desk.Mode == nil && opts.Agent.Steering != nil {
			desk.Mode = r.mode
		}
		d, err := newDesk(r, desk)
		if err != nil {
			return nil, err
		}
		r.desk = d
	}
	ao := opts.Agent
	ao.Gate = gate{r}
	ao.PDP = pdp{runner: r, host: opts.Agent.PDP}
	ao.OnAuthWaiting = r.onAuthWaiting
	ao.OnAuthGranted = r.onAuthGranted
	a, err := agent.Open(ctx, ao)
	if err != nil {
		return nil, err
	}
	r.agent = a
	if err := r.loadGenerations(ctx); err != nil {
		_ = a.Close()
		return nil, err
	}
	if err := r.SetTools(opts.Tools...); err != nil {
		_ = a.Close()
		return nil, err
	}
	if r.desk != nil {
		// The desk's saved state is back before any notice arrives.
		if err := r.desk.load(ctx); err != nil {
			_ = a.Close()
			return nil, err
		}
	}
	listen, stop := context.WithCancel(context.WithoutCancel(ctx))
	r.stopNotices, r.noticesDone, r.noticeCtx = stop, make(chan struct{}), listen
	notices := a.SubscribeNotices(listen)
	go r.listen(listen, notices)
	// Watched grant requests are back before recovery can add to them.
	r.loadAuthWaits(ctx)
	if r.desk != nil {
		// A failure here leaves the step for the next turn's advance.
		if err := r.desk.Recover(ctx); err != nil {
			r.desk.logger.Warn("chatrunner: desk recovery", "error", err.Error())
		}
	}
	r.holdInterrupted(ctx)
	if err := r.startMailbox(); err != nil {
		_ = r.Close()
		return nil, err
	}
	return r, nil
}

// mode is a chat's deliberate mode, "" when it has none or no conversation
// yet: the desk's default Mode when steering is on.
func (r *Runner) mode(chatID string) string {
	ctx := context.Background()
	c, err := r.agent.Conversation(ctx, r.naniteID(chatID))
	if err != nil {
		return ""
	}
	m, err := c.Mode(ctx)
	if err != nil {
		return ""
	}
	return m
}

// Agent returns the Nanite agent, for its slots, skills and notices. Use
// SetTools for the host's tools so their levels are kept.
func (r *Runner) Agent() *agent.Agent { return r.agent }

// Desk returns the front desk, or nil when Options.Desk is not set.
func (r *Runner) Desk() *Desk { return r.desk }

// Close stops running turns and releases the agent directory.
func (r *Runner) Close() error {
	if r.desk != nil {
		r.desk.stop()
	}
	r.mu.Lock()
	r.closed = true
	for _, h := range r.holds {
		if h.timer != nil {
			h.timer.Stop()
		}
	}
	r.mu.Unlock()
	r.stopNotices()
	if r.mailboxDone != nil {
		<-r.mailboxDone
	}
	<-r.noticesDone
	r.auth.wg.Wait()
	if r.desk != nil {
		r.desk.saveAll()
	}
	return r.agent.Close()
}

// beforeRegister, when set (tests only), runs in beginRun after the chat's
// conversation is opened and before the run is registered: the window a
// ResetChat can land in.
var beforeRegister func(chatID string)

var safeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// ConversationID is the Nanite conversation that first serves a chat
// conversation. After Runner.ResetChat a chat is served by a newer one; use
// Runner.ConversationOf for the current one.
func ConversationID(chatID string) string {
	if safeID.MatchString(chatID) {
		return "chat-" + chatID
	}
	sum := sha256.Sum256([]byte(chatID))
	return "chat-" + hex.EncodeToString(sum[:16])
}

// conversation opens the Nanite conversation for a chat conversation,
// creating it on first use, and records which chat it serves (host state
// "chat") so a restarted runner can find its interrupted turns. A turn the
// previous process left unfinished is kept: see Interrupted, Resume and
// Discard.
func (r *Runner) conversation(ctx context.Context, chatID string) (*agent.Conversation, error) {
	id := r.naniteID(chatID)
	c, err := r.agent.EnsureConversation(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("chatrunner: open conversation: %w", err)
	}
	r.mu.Lock()
	known := r.recorded[id]
	r.recorded[id] = true
	r.chats[id] = chatID
	r.mu.Unlock()
	if !known {
		// Only finding interrupted turns after a restart needs it.
		if err := c.SetHostState(ctx, chatHostState, chatID); err != nil {
			r.logger().Warn("chatrunner: record chat", "conversation", chatID, "error", err.Error())
			r.mu.Lock()
			delete(r.recorded, id)
			r.mu.Unlock()
		}
	}
	return c, nil
}

func (r *Runner) logger() *slog.Logger {
	if r.opts.Agent.Logger != nil {
		return r.opts.Agent.Logger
	}
	return slog.Default()
}

// discardInterrupted abandons a turn the previous process left unfinished,
// for the owner's new message: the owner has moved on. It returns the
// discarded turn's ID, "" when there was none.
func (r *Runner) discardInterrupted(ctx context.Context, chatID string, c *agent.Conversation) (string, error) {
	turn := c.Interrupted()
	if turn == nil {
		return "", nil
	}
	if err := c.Discard(ctx); err != nil && !errors.Is(err, agent.ErrNoInterrupted) {
		return "", fmt.Errorf("discard interrupted turn: %w", err)
	}
	r.endHold(chatID)
	return turn.ID, nil
}

type turnKey struct{}

// TurnFromContext returns the chat turn a host tool is running for.
func TurnFromContext(ctx context.Context) (chat.Turn, bool) {
	t, ok := ctx.Value(turnKey{}).(chat.Turn)
	return t, ok
}

// Start begins a turn. With a front desk, the message is planned first:
// a dispatched plan's background subtasks start before the turn, and the
// chat agent is told about the plan in the turn's context.
func (r *Runner) Start(ctx context.Context, turn chat.Turn) (chat.Run, error) {
	r.serve() // the Service calls Start, so it runs
	source, err := turnSource(turn.Meta)
	if err != nil {
		return nil, err
	}
	in := agent.Input{Text: turn.Text, Source: source}
	ctx, in, err = r.prepareTurn(ctx, turn, in)
	if err != nil {
		return nil, err
	}
	// A new root's nil policy means unrestricted. Admit that default before
	// desk intake, so its dispatch cannot inherit the previous root's policy.
	if agent.ToolPolicyFromContext(ctx) == nil {
		ctx, err = r.agent.TurnContext(ctx, agent.Input{Tools: &agent.ToolPolicy{}})
		if err != nil {
			return nil, err
		}
	}
	person := source == ""
	if !person {
		// Only the owner's new message replaces their interrupted turn. A
		// host turn is refused (busy, so the host can retry it) until they
		// resume or discard it.
		c, err := r.conversation(ctx, turn.ConversationID)
		if err != nil {
			return nil, err
		}
		if held := c.Interrupted(); held != nil {
			return nil, fmt.Errorf("chatrunner: %w: the owner's interrupted turn %s waits for them to resume or discard it", agent.ErrBusy, held.ID)
		}
	}
	if r.opts.Situation != nil {
		sit := r.opts.Situation(turn)
		in.Situation = &sit
	}
	text := contextText(turn.Context)
	var prelude []chatstream.Event
	x, err := r.beginAfterDesk(ctx, turn, func(c *agent.Conversation, runCtx context.Context) (*agent.Run, error) {
		if person {
			discarded, err := r.discardInterrupted(runCtx, turn.ConversationID, c)
			if err != nil {
				return nil, err
			}
			if discarded != "" {
				// Close the owner's offer: their new message replaced it.
				prelude = append(prelude, discardedActivity(discarded, "new message"))
			}
		}
		halted := false
		if person && r.desk != nil && (r.opts.Agent.Steering != nil || in.AgentDir != "") {
			// Steer first: a reflex that halts answers the message, and the
			// desk must not plan it.
			prepared, err := c.Steer(runCtx, in)
			if err != nil && !errors.Is(err, agent.ErrNoSteering) {
				return nil, err
			}
			in.Steer, halted = prepared, prepared.Halted()
		}
		// The desk works only once the turn holds the conversation, so a
		// turn that could not start has not answered or planned anything.
		var plan *planRun
		if person && r.desk != nil && !halted {
			var note string
			note, prelude, plan = r.desk.beforeTurn(runCtx, turn.ConversationID, turn.Text)
			if note != "" {
				text = strings.TrimSpace(text + "\n\n" + note)
			}
		}
		if text != "" {
			in.Slots = []agent.SlotUpdate{{Slot: r.opts.ContextSlot, Entry: agent.SlotEntry{Owner: "chat", Key: "turn-context", Content: text}}}
		}
		if r.desk != nil {
			// Start what is ready (this message's plan, and later steps
			// that waited for the conversation) before the turn holds it.
			if err := r.desk.advanceWith(context.WithoutCancel(runCtx), turn.ConversationID, c); err != nil {
				r.desk.logger.Warn("chatrunner: desk dispatch before the turn", "conversation", turn.ConversationID, "error", err.Error())
				if plan != nil {
					prelude = append(prelude, activity(ActivityDeskPlan, map[string]any{"id": plan.id, "disposition": "failed", "error": err.Error()}))
				}
			}
		}
		return c.Send(runCtx, in)
	})
	if err != nil {
		return nil, err
	}
	x.prelude = prelude
	if person {
		// A user turn lets notices start notice turns again.
		r.mu.Lock()
		delete(r.noticeTurns, x.nanite)
		r.mu.Unlock()
	}
	return x, nil
}

// turnSource is the agent.Input.Source a chat turn's meta asks for: a
// non-empty "errand" (a module's errand) is agent.ErrandSource of it, else
// a set "auto" (true or a non-empty string) is agent.SourceAuto, else the
// turn is the owner's ("").
func turnSource(meta json.RawMessage) (string, error) {
	if len(meta) == 0 {
		return "", nil
	}
	var m struct {
		Auto   any    `json:"auto"`
		Errand string `json:"errand"`
	}
	if err := json.Unmarshal(meta, &m); err != nil {
		return "", fmt.Errorf("chatrunner: turn meta: %w", err)
	}
	if m.Errand != "" {
		return agent.ErrandSource(m.Errand)
	}
	switch v := m.Auto.(type) {
	case nil:
		return "", nil
	case bool:
		if v {
			return agent.SourceAuto, nil
		}
		return "", nil
	case string:
		if v != "" {
			return agent.SourceAuto, nil
		}
		return "", nil
	default:
		return "", fmt.Errorf("chatrunner: turn meta: auto must be a boolean or a string")
	}
}

// begin opens the chat conversation's Nanite conversation and starts a run
// on it with start, registered so its approvals are answered on the wire.
func (r *Runner) begin(ctx context.Context, turn chat.Turn, start func(*agent.Conversation, context.Context) (*agent.Run, error)) (*run, error) {
	return r.beginRun(ctx, turn, false, start)
}

// beginRun is begin; hostDispatch marks the front desk's own dispatch
// before the run is registered, so nothing sees it as the owner's turn.
func (r *Runner) beginRun(ctx context.Context, turn chat.Turn, hostDispatch bool, start func(*agent.Conversation, context.Context) (*agent.Run, error)) (*run, error) {
	c, err := r.conversation(ctx, turn.ConversationID)
	if err != nil {
		return nil, err
	}
	if beforeRegister != nil {
		beforeRegister(turn.ConversationID)
	}
	if hostDispatch {
		if held := c.Interrupted(); held != nil {
			// The owner decides first whether to resume or discard the
			// turn; the desk's work waits for that (the resumed run's end,
			// Discard, or the hold running out starts it again), as for any
			// held conversation. Nothing is registered, so no release wakes
			// the desk into retrying at once.
			r.deskWaits(turn.ConversationID, held.ID)
			return nil, fmt.Errorf("chatrunner: %w", agent.ErrBusy)
		}
	}
	out := &run{runner: r, turn: turn, nanite: c.ID(), pending: map[string]*pending{}, asked: map[string]bool{}, ended: make(chan struct{}), hostDispatch: hostDispatch}
	if info, err := r.agent.Info(ctx); err == nil {
		out.provider, out.model = info.Definition.Profile.Runtime.Provider, info.Definition.Profile.Runtime.Model
	}
	// The run outlives the call that started it, and is stopped with Cancel.
	runCtx, cancel := context.WithCancel(context.WithValue(context.WithoutCancel(ctx), turnKey{}, turn))
	out.ctx, out.stop = runCtx, cancel

	r.mu.Lock()
	// A reset in progress, or one that finished since c was opened, means c
	// no longer serves the chat: start nothing on it.
	stale := r.resetting[turn.ConversationID] || out.nanite != generationID(turn.ConversationID, r.generations[turn.ConversationID])
	if r.active[out.nanite] != nil || stale {
		r.mu.Unlock()
		cancel()
		return nil, fmt.Errorf("chatrunner: %w", agent.ErrBusy)
	}
	r.active[out.nanite] = out
	r.mu.Unlock()
	inner, err := start(c, runCtx)
	if err != nil {
		cancel()
		r.release(out)
		return nil, fmt.Errorf("chatrunner: %w", err)
	}
	r.mu.Lock()
	out.inner = inner
	r.mu.Unlock()
	return out, nil
}

// SteerEvent runs a chat conversation's active event reflexes for a host
// event topic (agent.Conversation.SteerEvent) and returns what fired for the
// host to carry out. It needs Agent.Steering.
func (r *Runner) SteerEvent(ctx context.Context, conversationID, topic string) (agent.HostFired, error) {
	c, err := r.conversation(ctx, conversationID)
	if err != nil {
		return agent.HostFired{}, err
	}
	return c.SteerEvent(ctx, topic)
}

// SteerFocus runs a chat conversation's active focus reflexes for the view
// that came in front (agent.Conversation.SteerFocus).
func (r *Runner) SteerFocus(ctx context.Context, conversationID, view string) (agent.HostFired, error) {
	c, err := r.conversation(ctx, conversationID)
	if err != nil {
		return agent.HostFired{}, err
	}
	return c.SteerFocus(ctx, view)
}

// Dispatch starts subtasks for the host on a chat conversation, without a
// model call (see agent.Conversation.Dispatch), and publishes the dispatch
// as a run on the wire through Options.Observe: its subtask activity and any
// approvals its subtasks relay, which are answered on the wire like a turn's.
// It returns once every foreground start has ended, with one outcome per
// start; a background start's outcome is its job handle, and its finish is
// announced as a nanite.notice. It needs Options.Observe.
func (r *Runner) Dispatch(ctx context.Context, conversationID string, starts []agent.DispatchStart, policies ...*agent.ToolPolicy) ([]agent.Dispatched, error) {
	if r.opts.Observe == nil {
		return nil, errors.New("chatrunner: Dispatch needs Options.Observe")
	}
	turn := chat.Turn{ConversationID: conversationID}
	ctx, err := r.dispatchTools(ctx, turn, policies)
	if err != nil {
		return nil, err
	}
	x, err := r.begin(ctx, turn, func(c *agent.Conversation, runCtx context.Context) (*agent.Run, error) {
		return c.Dispatch(runCtx, starts)
	})
	if err != nil {
		return nil, err
	}
	// A dispatch makes no model request: its run.start names no model.
	x.provider, x.model = "", ""
	if err := r.opts.Observe(ctx, conversationID, turn, x); err != nil {
		// Nobody will read the run; stop it and let it finish.
		x.Cancel()
		_, _ = x.inner.Wait()
		r.release(x)
		return nil, fmt.Errorf("chatrunner: publish dispatch: %w", err)
	}
	select {
	case <-x.ended:
	case <-ctx.Done():
		x.Cancel()
		<-x.ended
	}
	result, err := x.inner.Wait()
	return result.Dispatched, err
}

// contextText is the turn's context as the text placed in the slot: a JSON
// string's value, or any other JSON as written.
func contextText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return trimmed
}

// Info reports what the runner does and the Nanite conversation that serves
// a chat conversation.
func (r *Runner) Info(_ context.Context, conversationID string) (chat.Info, error) {
	return chat.Info{Deltas: true, Approvals: true, RunnerRef: r.naniteID(conversationID)}, nil
}

// Record adds an exchange the host answered itself to the agent's history.
func (r *Runner) Record(ctx context.Context, turn chat.Turn, answer string) error {
	if strings.TrimSpace(turn.Text) == "" || strings.TrimSpace(answer) == "" {
		return nil
	}
	var err error
	ctx, _, err = r.prepareTurn(ctx, turn, agent.Input{})
	if err != nil {
		return err
	}
	c, err := r.conversation(ctx, turn.ConversationID)
	if err != nil {
		return err
	}
	discarded, err := r.discardInterrupted(ctx, turn.ConversationID, c)
	if err != nil {
		return fmt.Errorf("chatrunner: %w", err)
	}
	if discarded != "" {
		r.announce(turn.ConversationID, discardedActivity(discarded, "new message"))
		if r.desk != nil {
			go r.desk.idle(turn.ConversationID) //nolint:gosec // G118: the desk's work outlives this call
		}
	}
	return c.Record(ctx, turn.Text, answer)
}

// Replaced never sends: a Nanite conversation is not replaced behind the
// Service's back.
func (r *Runner) Replaced() <-chan string { return r.replaced }

// activeRunID is the Nanite run ID of the runner's running turn on a
// conversation, or empty.
func (r *Runner) activeRunID(naniteID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if x := r.active[naniteID]; x != nil && x.inner != nil {
		return x.inner.ID()
	}
	return ""
}

func (r *Runner) activeRun(naniteID string) *run {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active[naniteID]
}

func (r *Runner) release(x *run) {
	r.mu.Lock()
	released := r.active[x.nanite] == x
	if released {
		delete(r.active, x.nanite)
	}
	r.mu.Unlock()
	if released && r.desk != nil && x.turn.ConversationID != "" {
		// Start what waited for the conversation (an advance that found it
		// held) and publish what waited for the owner.
		go r.desk.idle(x.turn.ConversationID)
	}
}

// isHostDispatch reports whether a run is the front desk's own dispatch.
// The flag is set before the run is registered and never changes.
func (r *Runner) isHostDispatch(x *run) bool { return x.hostDispatch }

func (r *Runner) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

// ownerTurn reports whether a turn the owner sees runs on a conversation:
// any run but the front desk's own dispatch.
func (r *Runner) ownerTurn(naniteID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	x := r.active[naniteID]
	return x != nil && !x.hostDispatch
}

// beginAfterDesk is begin, except that it waits (up to 10s) instead of
// failing the owner's turn when the conversation is held by a run the owner
// is not waiting on: the front desk's own short dispatch, or a run that has
// already sent its terminal event and is releasing.
// Do not call it from inside the Events loop of the run that holds the
// conversation: that run cannot release until the loop returns, so the call
// waits the full 10s and then fails busy.
func (r *Runner) beginAfterDesk(ctx context.Context, turn chat.Turn, start func(*agent.Conversation, context.Context) (*agent.Run, error)) (*run, error) {
	for range 2 {
		x, err := r.begin(ctx, turn, start)
		if err == nil || !errors.Is(err, agent.ErrBusy) {
			return x, err
		}
		held := r.activeRun(r.naniteID(turn.ConversationID))
		if held == nil {
			continue // it was released meanwhile: try again
		}
		if !r.isHostDispatch(held) && !held.finishing.Load() {
			return nil, err
		}
		select {
		case <-held.ended:
		case <-time.After(10 * time.Second):
			return nil, err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return r.begin(ctx, turn, start)
}

// hostDispatch starts subtasks on a chat conversation for the front desk,
// holding the conversation like a turn but publishing nothing: background
// starts return their job handles at once, and their finishes arrive as
// notices.
func (r *Runner) hostDispatch(ctx context.Context, chatID string, starts []agent.DispatchStart) ([]agent.Dispatched, error) {
	ctx, err := r.dispatchTools(ctx, chat.Turn{ConversationID: chatID}, nil)
	if err != nil {
		return nil, err
	}
	return r.hostDispatchPrepared(ctx, chatID, starts)
}

func (r *Runner) hostDispatchPrepared(ctx context.Context, chatID string, starts []agent.DispatchStart) ([]agent.Dispatched, error) {
	x, err := r.beginRun(ctx, chat.Turn{ConversationID: chatID}, true, func(c *agent.Conversation, runCtx context.Context) (*agent.Run, error) {
		return c.Dispatch(runCtx, starts)
	})
	if err != nil {
		return nil, err
	}
	defer close(x.ended)
	defer r.release(x)
	defer x.stop()
	for range x.inner.Events() {
	}
	result, err := x.inner.Wait()
	return result.Dispatched, err
}

// chatID is the chat conversation a Nanite conversation serves: the running
// turn's, or else the one it last served, or empty if it never served one.
func (r *Runner) chatID(naniteID string) string {
	if x := r.activeRun(naniteID); x != nil {
		return x.turn.ConversationID
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.chats[naniteID]
}

// dispatchTools runs the same fail-closed hook before any host-started job.
func (r *Runner) dispatchTools(ctx context.Context, turn chat.Turn, policies []*agent.ToolPolicy) (context.Context, error) {
	if len(policies) > 1 {
		return ctx, errors.New("chatrunner: dispatch accepts at most one tool policy")
	}
	var err error
	ctx, _, err = r.prepareTurn(ctx, turn, agent.Input{})
	if err != nil {
		return ctx, err
	}
	// Explicit caller input may only narrow a resolved hook policy.
	if len(policies) == 1 && policies[0] != nil {
		return r.agent.TurnContext(ctx, agent.Input{Tools: policies[0]})
	}
	return ctx, nil
}

// prepareTurn is shared by every new root input path. It runs before desk
// planning, notice delivery, mailbox acknowledgement or child dispatch.
func (r *Runner) prepareTurn(ctx context.Context, turn chat.Turn, in agent.Input) (context.Context, agent.Input, error) {
	var err error
	if r.opts.TurnTools != nil {
		in.Tools, err = r.opts.TurnTools(ctx, turn)
		if err != nil {
			return ctx, in, fmt.Errorf("chatrunner: turn tool policy: %w", err)
		}
	}
	if r.opts.TurnProfile != nil {
		in.AgentDir, in.Headers, err = r.opts.TurnProfile(ctx, turn)
		if err != nil {
			return ctx, in, err
		}
	}
	ctx, err = r.agent.TurnContext(ctx, in)
	return ctx, in, err
}
