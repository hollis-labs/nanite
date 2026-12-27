package engine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hollis-labs/nanite/internal/events"
	"github.com/hollis-labs/nanite/internal/store"
)

// Run streams the events and tracks the outcome of an active turn.
type Run struct {
	decisionID string
	observe    func(context.Context, events.Event)
	id         string
	events     chan events.Event
	done       chan struct{}
	cancel     context.CancelFunc
	mu         sync.Mutex
	questionMu sync.Mutex
	questions  map[string]*pendingQuestion
	seq        uint64
	// closing is set once the terminal event is made; emit drops anything
	// after it, so the terminal event is always the last one reported.
	closing    bool
	result     events.Result
	err        error
	finishOnce sync.Once
	// steps is the turn's step count so far, for a subtask's progress.
	steps atomic.Int64

	// input is what Inject queued for the turn to take before its next model
	// request, each durable (inputLog) before Inject returned; inputClosed is
	// set once the turn takes no more. inputReady closes once the turn can
	// record input (openInput) or takes no more.
	inputMu     sync.Mutex
	input       []queuedInput
	inputClosed bool
	inputLog    func(queuedInput) error
	inputReady  chan struct{}
	readyClosed bool
}

// queuedInput is one Inject: its pending input id, recorded before Inject
// returned, and its text.
type queuedInput struct {
	id, text string
}

// ErrInputClosed is Inject's error once the turn takes no more input.
var ErrInputClosed = errors.New("engine: the turn takes no more input")

// Inject adds text to the running turn, as steering: the turn stores it as a
// user message and sends it with its next model request. When the model has
// just finished answering, the turn goes on with one more request instead of
// ending, so input Inject accepted is always given to the model unless the
// turn stops first (a step or budget limit, a failure or a cancel); input
// left then is still stored, once, at the end of the turn. Inject returns
// ErrInputClosed once the turn is ending, has ended or was cancelled: send the
// text as a new turn instead. Each call is one InputInjected event when the
// turn takes it.
//
// Accepted input is durable before Inject returns: one fsynced pending-input
// record in the conversation's transcript. The message that stores it clears
// it in the same record, so a crash at any point leaves it either stored or
// pending, never both; pending input is folded into the conversation's next
// turn (ahead of its text). Inject waits for the turn to open its transcript.
func (r *Run) Inject(text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("engine: empty input")
	}
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	for !r.inputClosed && r.inputLog == nil {
		ready := r.readyChan()
		r.inputMu.Unlock()
		<-ready
		r.inputMu.Lock()
	}
	if r.inputClosed {
		return ErrInputClosed
	}
	in := queuedInput{id: store.NewID(time.Now().UTC()), text: text}
	if err := r.inputLog(in); err != nil {
		return err
	}
	r.input = append(r.input, in)
	return nil
}

// readyChan is inputReady, made on first use. The caller holds inputMu.
func (r *Run) readyChan() chan struct{} {
	if r.inputReady == nil {
		r.inputReady = make(chan struct{})
	}
	return r.inputReady
}

// markReady wakes Injects waiting for the turn. The caller holds inputMu.
func (r *Run) markReady() {
	if !r.readyClosed {
		close(r.readyChan())
		r.readyClosed = true
	}
}

// openInput lets Inject accept input, recording each with log first.
func (r *Run) openInput(log func(queuedInput) error) {
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	r.inputLog = log
	r.markReady()
}

// takeInput returns the queued input and empties the queue.
func (r *Run) takeInput() []queuedInput {
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	in := r.input
	r.input = nil
	return in
}

// endInput closes the queue unless input is waiting; it reports whether it
// closed it. The turn calls it when it would end, so it ends only with
// nothing queued.
func (r *Run) endInput() bool {
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	if len(r.input) > 0 {
		return false
	}
	r.inputClosed = true
	r.markReady()
	return true
}

// closeInput closes the queue and returns what was left in it.
func (r *Run) closeInput() []queuedInput {
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	r.inputClosed = true
	r.markReady()
	in := r.input
	r.input = nil
	return in
}

// sealInput closes the queue and keeps what is in it, for the turn to store:
// the turn was cancelled.
func (r *Run) sealInput() {
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	r.inputClosed = true
	r.markReady()
}

// ID returns the turn identifier shared by its events.
func (r *Run) ID() string { return r.id }

// Events returns the ordered event stream, which closes when the run finishes.
func (r *Run) Events() <-chan events.Event { return r.events }

// Wait returns the final result and error. It drains unread events and
// submits a null answer to questions it encounters. Consume Events first
// when you need to observe events or answer questions.
func (r *Run) Wait() (events.Result, error) {
	for {
		select {
		case <-r.done:
			return r.result, r.err
		case event, open := <-r.events:
			if !open {
				<-r.done
				return r.result, r.err
			}
			if question, ok := event.(events.Question); ok {
				// A caller waiting without consuming events has no way to answer.
				_ = r.Answer(question.ID, events.Answer{Value: []byte("null")})
			}

		}
	}
}

// Cancel requests cancellation of the active turn.
func (r *Run) Cancel() { r.cancel() }

func (r *Run) emit(ctx context.Context, event func(events.EventMeta) events.Event) {
	_ = r.send(ctx, event, true)
}

// forward emits an event that another run already reported to the runtime
// sink, such as a depth-2 subtask's lifecycle passed up by its lead: the
// host's stream gets it, telemetry does not count it twice.
func (r *Run) forward(ctx context.Context, event func(events.EventMeta) events.Event) {
	_ = r.send(ctx, event, false)
}

// post emits an event and reports whether the run took it: false once the
// run is closing or ctx ended first.
func (r *Run) post(ctx context.Context, event func(events.EventMeta) events.Event) bool {
	return r.send(ctx, event, true)
}

func (r *Run) send(ctx context.Context, event func(events.EventMeta) events.Event, observe bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closing {
		return false
	}
	// Reserve one buffer position for the terminal event even on cancellation.
	for len(r.events) >= cap(r.events)-1 {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(5 * time.Millisecond):
		}
	}
	if ctx.Err() != nil {
		return false
	}
	r.seq++
	value := event(events.EventMeta{RunID: r.id, Seq: r.seq, DecisionID: r.decisionID})
	if observe {
		r.report(ctx, value)
	}
	r.events <- value
	return true
}

func (r *Run) report(ctx context.Context, event events.Event) {
	if r.observe != nil {
		r.observe(ctx, event)
	}
}

func (r *Run) terminal(result events.Result, err error) events.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closing = true
	r.seq++
	meta := events.EventMeta{RunID: r.id, Seq: r.seq, DecisionID: r.decisionID}
	if err != nil {
		return events.RunFailed{EventMeta: meta, Err: err}
	}
	return events.RunFinished{EventMeta: meta, Result: result}
}

// finish ends the run once; a later call, from the turn goroutine's panic
// handler, does nothing.
func (r *Run) finish(result events.Result, err error, event events.Event) {
	r.closeInput()
	r.finishOnce.Do(func() {
		// A run can finish without terminal() (the panic path); mark it closing
		// here too, so a late emit is dropped instead of sending on a closed
		// channel.
		r.mu.Lock()
		r.closing = true
		r.mu.Unlock()
		r.result, r.err = result, err
		r.events <- event
		close(r.events)
		close(r.done)
	})
}
