package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/events"
	"github.com/hollis-labs/nanite/internal/provider/fake"
)

// gatedModel answers from a script, calling before (when set) ahead of each
// request with its index, and keeps every request.
type gatedModel struct {
	*fake.Provider
	before func(i int)

	mu   sync.Mutex
	reqs []llmtypes.ChatRequest
}

func (g *gatedModel) StreamChat(ctx context.Context, req llmtypes.ChatRequest) (<-chan llmtypes.StreamEvent, error) {
	g.mu.Lock()
	i := len(g.reqs)
	g.reqs = append(g.reqs, req)
	g.mu.Unlock()
	if g.before != nil {
		g.before(i)
	}
	return g.Provider.StreamChat(ctx, req)
}

func (g *gatedModel) requests() []llmtypes.ChatRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.reqs)
}

// runBox hands the run Send returned to the model's goroutine.
type runBox struct {
	ch   chan *Run
	once sync.Once
	r    *Run
}

func newRunBox() *runBox { return &runBox{ch: make(chan *Run, 1)} }

func (b *runBox) set(r *Run) { b.ch <- r }

func (b *runBox) get() *Run {
	b.once.Do(func() { b.r = <-b.ch })
	return b.r
}

// lastUserTexts is the text blocks of a request's trailing user messages.
func lastUserTexts(req llmtypes.ChatRequest) []string {
	var out []string
	for i := len(req.Messages) - 1; i >= 0 && req.Messages[i].Role == "user"; i-- {
		for _, b := range req.Messages[i].ContentBlocks {
			if b.Type == "text" {
				out = append([]string{b.Text}, out...)
			}
		}
	}
	return out
}

func injected(evs []events.Event) []string {
	var out []string
	for _, ev := range evs {
		if in, ok := ev.(events.InputInjected); ok {
			out = append(out, in.Text)
		}
	}
	return out
}

func injectEvents(run *Run) []events.Event {
	var evs []events.Event
	for ev := range run.Events() {
		evs = append(evs, ev)
	}
	return evs
}

func storedUserTexts(t *testing.T, e *Engine, id string) []string {
	t.Helper()
	h, err := e.cfg.Store.History(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range h {
		if m.Role != "user" {
			continue
		}
		for _, b := range m.Blocks {
			if b.Type == "text" && b.Name == "" {
				out = append(out, b.Text)
			}
		}
	}
	return out
}

// Input injected during a tool step goes with the next request, after the
// tool results, and is stored and reported once.
func TestInjectDuringToolStep(t *testing.T) {
	box := newRunBox()
	g := &gatedModel{Provider: fake.New(toolResponse("unknown"), fake.Text("done"))}
	g.before = func(i int) {
		if i == 0 {
			if err := box.get().Inject("also check the tests"); err != nil {
				t.Error(err)
			}
		}
	}
	e, _, id := setupEngine(t, g, "")
	run, err := e.Send(t.Context(), id, Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	box.set(run)
	evs := injectEvents(run)
	result, err := run.Wait()
	if err != nil || result.StopReason != "end_turn" || result.Steps != 2 {
		t.Fatalf("result %+v, %v", result, err)
	}
	reqs := g.requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(reqs))
	}
	if got := lastUserTexts(reqs[1]); !slices.Contains(got, "also check the tests") {
		t.Errorf("second request's trailing user text %q lacks the injection", got)
	}
	if got := injected(evs); !slices.Equal(got, []string{"also check the tests"}) {
		t.Errorf("InputInjected events %q", got)
	}
	if got := storedUserTexts(t, e, id); !slices.Equal(got, []string{"go", "also check the tests"}) {
		t.Errorf("stored user texts %q", got)
	}
	if err := run.Inject("late"); !errors.Is(err, ErrInputClosed) {
		t.Errorf("Inject after the turn = %v, want ErrInputClosed", err)
	}
}

// Input injected while the model gives its final answer keeps the turn
// going for one more request instead of being left for the next turn.
func TestInjectDuringFinalAnswer(t *testing.T) {
	box := newRunBox()
	g := &gatedModel{Provider: fake.New(fake.Text("first answer"), fake.Text("second answer"))}
	g.before = func(i int) {
		if i == 0 {
			_ = box.get().Inject("one more thing")
		}
	}
	e, _, id := setupEngine(t, g, "")
	run, err := e.Send(t.Context(), id, Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	box.set(run)
	evs := injectEvents(run)
	result, err := run.Wait()
	if err != nil || result.StopReason != "end_turn" || !strings.Contains(result.Text, "second answer") {
		t.Fatalf("result %+v, %v", result, err)
	}
	reqs := g.requests()
	if len(reqs) != 2 || !slices.Contains(lastUserTexts(reqs[1]), "one more thing") {
		t.Fatalf("requests %d, last user %q", len(reqs), lastUserTexts(reqs[len(reqs)-1]))
	}
	if got := injected(evs); len(got) != 1 {
		t.Errorf("InputInjected events %q", got)
	}
}

// Several injections before one request become one message with a block
// each, in order.
func TestInjectSeveralInOrder(t *testing.T) {
	box := newRunBox()
	g := &gatedModel{Provider: fake.New(toolResponse("unknown"), fake.Text("done"))}
	g.before = func(i int) {
		if i == 0 {
			_ = box.get().Inject("a")
			_ = box.get().Inject("b")
		}
	}
	e, _, id := setupEngine(t, g, "")
	run, err := e.Send(t.Context(), id, Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	box.set(run)
	evs := injectEvents(run)
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}
	if got := injected(evs); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("InputInjected %q", got)
	}
	if got := storedUserTexts(t, e, id); !slices.Equal(got, []string{"go", "a", "b"}) {
		t.Errorf("stored %q", got)
	}
	if err := run.Inject("  "); err == nil || errors.Is(err, ErrInputClosed) {
		t.Errorf("blank input = %v, want an input error", err)
	}
}

// A cancel closes the input; what was queued is stored once at the end, and
// later input is refused.
func TestInjectThenCancel(t *testing.T) {
	box := newRunBox()
	stalled := make(chan struct{})
	g := &gatedModel{Provider: fake.New(fake.Response{Stall: true})}
	g.before = func(i int) {
		if i == 0 {
			close(stalled)
		}
	}
	e, _, id := setupEngine(t, g, "")
	run, err := e.Send(t.Context(), id, Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	box.set(run)
	<-stalled
	if err := run.Inject("queued"); err != nil {
		t.Fatal(err)
	}
	run.Cancel()
	evs := injectEvents(run)
	_, _ = run.Wait()
	if err := run.Inject("after"); !errors.Is(err, ErrInputClosed) {
		t.Errorf("Inject after cancel = %v", err)
	}
	if got := storedUserTexts(t, e, id); !slices.Equal(got, []string{"go", "queued"}) {
		t.Errorf("stored %q", got)
	}
	if got := injected(evs); !slices.Equal(got, []string{"queued"}) {
		t.Errorf("InputInjected %q", got)
	}
}

// A turn that stops at its step limit still keeps input it accepted.
func TestInjectLeftAtStepLimit(t *testing.T) {
	box := newRunBox()
	g := &gatedModel{Provider: fake.New(toolResponse("unknown"), fake.Text("closing"))}
	g.before = func(i int) {
		if i == 0 {
			_ = box.get().Inject("never asked")
		}
	}
	e, _, id := setupEngine(t, g, "runtime:\n  max_steps: 1\n")
	run, err := e.Send(t.Context(), id, Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	box.set(run)
	evs := injectEvents(run)
	if result, err := run.Wait(); err != nil || result.StopReason != events.StopMaxSteps {
		t.Fatalf("result %+v, %v", result, err)
	}
	if got := storedUserTexts(t, e, id); !slices.Contains(got, "never asked") {
		t.Errorf("stored %q", got)
	}
	if got := injected(evs); len(got) != 1 {
		t.Errorf("InputInjected %q", got)
	}
}
