package acpagent

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	acp "github.com/hollis-labs/libs/agent/acp"
)

func option(t *testing.T, opts []acp.ConfigOption, id string) (acp.ConfigOption, string) {
	t.Helper()
	for _, o := range opts {
		if o.ID == id {
			var v string
			if err := json.Unmarshal(o.CurrentValue, &v); err != nil {
				t.Fatalf("%s currentValue %s: %v", id, o.CurrentValue, err)
			}
			return o, v
		}
	}
	t.Fatalf("no config option %q in %+v", id, opts)
	return acp.ConfigOption{}, ""
}

func values(o acp.ConfigOption) []string {
	var out []string
	for _, v := range o.Options {
		out = append(out, v.Value)
	}
	return out
}

func isInvalidParams(err error) bool {
	var e *acp.Error
	return errors.As(err, &e) && e.Code == acp.CodeInvalidParams
}

func configUpdates(c *client) [][]acp.ConfigOption {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out [][]acp.ConfigOption
	for _, u := range c.updates {
		if u.Kind == acp.UpdateConfigOptions {
			out = append(out, u.ConfigOptions)
		}
	}
	return out
}

func TestConfigOptionsListed(t *testing.T) {
	a, _ := steeringAgent(t, echoScript())
	conn, _, _ := recordedConn(t, a, &client{})
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if len(sess.ConfigOptions) != 2 {
		t.Fatalf("configOptions %+v, want model and effort", sess.ConfigOptions)
	}
	model, current := option(t, sess.ConfigOptions, ConfigModel)
	if model.Category != "model" || model.Type != "select" || current != "anthropic/test-model" || !slices.Contains(values(model), "anthropic/test-model") {
		t.Errorf("model option %+v (current %q)", model, current)
	}
	effort, current := option(t, sess.ConfigOptions, ConfigEffort)
	if effort.Category != "thought_level" || effort.Type != "select" || current != "default" || !slices.Equal(values(effort), []string{"default", "low", "medium", "high"}) {
		t.Errorf("effort option %+v (current %q)", effort, current)
	}
}

// A change answers with every option, is announced with
// config_option_update, and reaches the next request: the model it names
// and the reasoning budget of the effort.
func TestConfigOptionsApplyToNextTurn(t *testing.T) {
	model := echoScript()
	a, _ := steeringAgent(t, model)
	c := &client{}
	conn, _, _ := recordedConn(t, a, c)
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	say(t, conn, sess.SessionID, "before")
	resp, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigEffort, "high")
	if err != nil {
		t.Fatal(err)
	}
	if _, v := option(t, resp.ConfigOptions, ConfigEffort); v != "high" || len(resp.ConfigOptions) != 2 {
		t.Fatalf("answer %+v", resp.ConfigOptions)
	}
	if resp, err = conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, "claude-opus-5-5"); err != nil {
		t.Fatal(err)
	}
	// A bare model resolves to its one provider and is answered qualified.
	if _, v := option(t, resp.ConfigOptions, ConfigModel); v != "anthropic/claude-opus-5-5" {
		t.Fatalf("model after set = %q", v)
	}
	if ups := configUpdates(c); len(ups) != 2 {
		t.Errorf("config_option_update sent %d times, want 2", len(ups))
	}
	say(t, conn, sess.SessionID, "after")
	reqs, reasoning, efforts := model.requests(), model.reasonings(), model.effortsSeen()
	if len(reqs) != 2 {
		t.Fatalf("%d requests", len(reqs))
	}
	// No choice: no effort and no budget are sent, as before.
	if reqs[0].Model != "test-model" || reasoning[0].Enabled || efforts[0] != "" {
		t.Errorf("first turn: model %q reasoning %+v effort %q; want test-model, none", reqs[0].Model, reasoning[0], efforts[0])
	}
	if reqs[1].Model != "claude-opus-5-5" || efforts[1] != "high" || !reasoning[1].Enabled || reasoning[1].BudgetTokens != 20_000 {
		t.Errorf("after the change: model %q effort %q reasoning %+v; want claude-opus-5-5, high, a 20000 budget", reqs[1].Model, efforts[1], reasoning[1])
	}
	// Medium carries the 8k budget, low none; default sends no effort.
	for _, tc := range []struct {
		value, effort string
		budget        int
	}{{"medium", "medium", 8_000}, {"low", "low", 0}, {"default", "", 0}} {
		resp, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigEffort, tc.value)
		if err != nil {
			t.Fatal(err)
		}
		if _, v := option(t, resp.ConfigOptions, ConfigEffort); v != tc.value {
			t.Errorf("set %s: current %q", tc.value, v)
		}
		say(t, conn, sess.SessionID, tc.value)
		r, e := model.reasonings(), model.effortsSeen()
		if got := r[len(r)-1]; got.BudgetTokens != tc.budget || got.Enabled != (tc.budget > 0) || e[len(e)-1] != tc.effort {
			t.Errorf("effort %s: reasoning %+v effort %q", tc.value, got, e[len(e)-1])
		}
	}
}

func TestConfigOptionsInvalid(t *testing.T) {
	a, _ := steeringAgent(t, echoScript())
	c := &client{}
	conn, _, _ := recordedConn(t, a, c)
	cwd := t.TempDir()
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id    string
		value any
	}{
		{"temperature", "hot"},
		{ConfigEffort, "extreme"},
		{ConfigModel, "not-a-model"},
		{ConfigEffort, true},
	} {
		if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, tc.id, tc.value); !isInvalidParams(err) {
			t.Errorf("set %s=%v: %v, want -32602", tc.id, tc.value, err)
		}
	}
	if _, err := conn.SetConfigOption(t.Context(), "nope", ConfigEffort, "high"); err == nil {
		t.Error("unknown session accepted")
	}
	if ups := configUpdates(c); len(ups) != 0 {
		t.Errorf("a refused change sent config_option_update: %+v", ups)
	}
	loaded, err := conn.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: sess.SessionID, Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if _, v := option(t, loaded.ConfigOptions, ConfigEffort); v != "default" {
		t.Errorf("effort after refused changes = %q", v)
	}
	if _, v := option(t, loaded.ConfigOptions, ConfigModel); v != "anthropic/test-model" {
		t.Errorf("model after refused changes = %q", v)
	}
}

// Choices are kept with the conversation: a new process loading or resuming
// the session finds them.
func TestConfigOptionsSurviveCloseAndResume(t *testing.T) {
	root := t.TempDir()
	cwd := t.TempDir()
	model := echoScript()
	h := newTestHost(t, root)
	h.model = model
	a := New(h)
	a.newID = counter()
	conn, stop := serve(t, a, &client{})
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, "anthropic/claude-sonnet-5-5"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigEffort, "medium"); err != nil {
		t.Fatal(err)
	}
	if err := conn.CloseSession(t.Context(), sess.SessionID); err != nil {
		t.Fatal(err)
	}
	stop()

	// A new process over the same state.
	b := New(h)
	conn2, _ := serve(t, b, &client{})
	resumed, err := conn2.ResumeSession(t.Context(), acp.ResumeSessionRequest{SessionID: sess.SessionID, Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if _, v := option(t, resumed.ConfigOptions, ConfigModel); v != "anthropic/claude-sonnet-5-5" {
		t.Errorf("resumed model %q", v)
	}
	if _, v := option(t, resumed.ConfigOptions, ConfigEffort); v != "medium" {
		t.Errorf("resumed effort %q", v)
	}
	say(t, conn2, sess.SessionID, "after resume")
	reqs, reasoning := model.requests(), model.reasonings()
	if last := reqs[len(reqs)-1]; last.Model != "claude-sonnet-5-5" || reasoning[len(reasoning)-1].BudgetTokens != 8_000 || model.effortsSeen()[len(reqs)-1] != "medium" {
		t.Errorf("turn after resume: model %q reasoning %+v", last.Model, reasoning[len(reasoning)-1])
	}
	loaded, err := conn2.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: sess.SessionID, Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if _, v := option(t, loaded.ConfigOptions, ConfigModel); v != "anthropic/claude-sonnet-5-5" {
		t.Errorf("loaded model %q", v)
	}
}

// The fixture: session/new listing the options, set_config_option for
// effort and model with their config_option_update, a refused value, and a
// prompt after the change.
func TestConfigOptionsTranscript(t *testing.T) {
	model := echoScript()
	a, root := steeringAgent(t, model)
	conn, rec, _ := recordedConn(t, a, &client{})
	cwd := t.TempDir()
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigEffort, "high"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, "claude-opus-5-5"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigEffort, "extreme"); !isInvalidParams(err) {
		t.Fatalf("invalid effort: %v", err)
	}
	say(t, conn, sess.SessionID, "Which model are you?")
	if r := model.requests(); r[0].Model != "claude-opus-5-5" {
		t.Fatalf("request model %q", r[0].Model)
	}
	checkFixture(t, "config-options.jsonl", rec.transcript(t, map[string]string{cwd: "<cwd>", root: "<agent>"}))
}
