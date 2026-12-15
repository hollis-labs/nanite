package engine

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hollis-labs/nanite/internal/events"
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
