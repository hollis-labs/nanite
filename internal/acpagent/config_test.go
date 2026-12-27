package acpagent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	acp "github.com/hollis-labs/libs/agent/acp"
	"github.com/hollis-labs/nanite/internal/tools"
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
	anthropicKey(t)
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
	if model.Category != "model" || model.Type != "select" || current != "anthropic/claude-test-model" || !slices.Contains(values(model), "anthropic/claude-test-model") {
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
	anthropicKey(t)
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
	if reqs[0].Model != "claude-test-model" || reasoning[0].Enabled || efforts[0] != "" {
		t.Errorf("first turn: model %q reasoning %+v effort %q; want claude-test-model, none", reqs[0].Model, reasoning[0], efforts[0])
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
	anthropicKey(t)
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
	if _, v := option(t, loaded.ConfigOptions, ConfigModel); v != "anthropic/claude-test-model" {
		t.Errorf("model after refused changes = %q", v)
	}
}

// Choices are kept with the conversation: a new process loading or resuming
// the session finds them.
func TestConfigOptionsSurviveCloseAndResume(t *testing.T) {
	anthropicKey(t)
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
	anthropicKey(t)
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

// The built-in anthropic family is offered only where its key is found; a
// providers.yaml provider is always listed.
func TestBuiltinFamilyNeedsItsKey(t *testing.T) {
	t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", "")
	g := newFakeGateway(t)
	list := func() []string {
		h, _ := gatewayAgent(t, g)
		a := New(h)
		a.newID = counter()
		conn, _, _ := recordedConn(t, a, &client{})
		sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		m, _ := option(t, sess.ConfigOptions, ConfigModel)
		return values(m)
	}
	got := list()
	if slices.ContainsFunc(got, func(v string) bool { return strings.HasPrefix(v, "anthropic/") }) {
		t.Errorf("a seat with no Anthropic key offers %q", got)
	}
	for _, want := range []string{"station-claude/anthropic-sonnet", "station/go-gpt", "station-chat/go-glm"} {
		if !slices.Contains(got, want) {
			t.Errorf("named provider model %s missing from %q", want, got)
		}
	}
	anthropicKey(t)
	if got := list(); !slices.Contains(got, "anthropic/claude-opus-5-5") {
		t.Errorf("with an Anthropic key the family is missing: %q", got)
	}

	// Offering models never reads a key: an unreadable key file still
	// counts as present (a read would fail), and a keychain reference is
	// not looked at, so it offers nothing (review 34162).
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(dir, "locked.key")
	if err := os.WriteFile(locked, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o600) })
	t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", "file://"+locked)
	if got := list(); !slices.Contains(got, "anthropic/claude-opus-5-5") {
		t.Errorf("an unreadable key file should count as present without a read: %q", got)
	}
	t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", "keychain://nanite/provider/anthropic")
	if got := list(); slices.ContainsFunc(got, func(v string) bool { return strings.HasPrefix(v, "anthropic/") }) {
		t.Errorf("a keychain reference was consulted: %q", got)
	}

	// The OpenAI family the same way (review 34161).
	t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", "")
	t.Setenv("NANITE_PROVIDER_KEY_REF_OPENAI", "")
	if got := list(); slices.ContainsFunc(got, func(v string) bool { return strings.HasPrefix(v, "openai/") }) {
		t.Errorf("a seat with no OpenAI key offers %q", got)
	}
	t.Setenv("NANITE_PROVIDER_KEY_REF_OPENAI", "file://"+locked)
	if got := list(); !slices.Contains(got, "openai/gpt-6-astra") || !slices.Contains(got, "openai/gpt-5.6") {
		t.Errorf("with an OpenAI key the family is missing: %q", got)
	}
}

// A model switch the effort does not suit resets the effort to default in
// the same answer, never fails, and sends one config_option_update with
// both options. An effort the current model does not take is -32602.
func TestModelSwitchResetsEffort(t *testing.T) {
	g := newFakeGateway(t)
	h, _ := gatewayAgent(t, g)
	a := New(h)
	a.newID = counter()
	c := &client{}
	conn, _, _ := recordedConn(t, a, c)
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, "station/go-gpt"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigEffort, "high"); err != nil {
		t.Fatalf("effort high on a Responses model: %v", err)
	}
	c.mu.Lock()
	c.updates = nil
	c.mu.Unlock()
	resp, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, "station-chat/go-glm")
	if err != nil {
		t.Fatalf("the switch failed on effort: %v", err)
	}
	if _, v := option(t, resp.ConfigOptions, ConfigModel); v != "station-chat/go-glm" {
		t.Errorf("model %q", v)
	}
	eff, v := option(t, resp.ConfigOptions, ConfigEffort)
	if v != "default" || !slices.Equal(values(eff), []string{"default"}) {
		t.Errorf("effort after the switch = %q of %q, want default only", v, values(eff))
	}
	ups := configUpdates(c)
	if len(ups) != 1 || len(ups[0]) != 2 {
		t.Fatalf("config_option_update %+v, want one with both options", ups)
	}
	if _, v := option(t, ups[0], ConfigEffort); v != "default" {
		t.Errorf("update's effort %q", v)
	}
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigEffort, "high"); !isInvalidParams(err) {
		t.Errorf("effort high on Chat Completions: %v, want -32602", err)
	}
}

// set_mode and set_config_option racing each other both stick: the
// engine changes choices one at a time.
func TestChoicesNoLostUpdate(t *testing.T) {
	anthropicKey(t)
	a, _ := steeringAgent(t, echoScript())
	conn, _, _ := recordedConn(t, a, &client{})
	cwd := t.TempDir()
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		mode := []string{"plan", "yolo"}[i%2]
		model := []string{"anthropic/claude-opus-5-5", "anthropic/claude-haiku-5-5"}[i%2]
		var wg sync.WaitGroup
		wg.Go(func() {
			if err := conn.SetMode(t.Context(), sess.SessionID, mode); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, model); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		loaded, err := conn.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: sess.SessionID, Cwd: cwd})
		if err != nil {
			t.Fatal(err)
		}
		if _, v := option(t, loaded.ConfigOptions, ConfigModel); v != model || loaded.Modes.CurrentModeID != mode {
			t.Fatalf("round %d: model %q mode %q, want %q %q", i, v, loaded.Modes.CurrentModeID, model, mode)
		}
	}
}

// The reviewer's repro of the 0072 lost update, in both orders:
// session/set_mode(plan) and session/set_config_option(effort=low) sent back
// to back without waiting; after close and resume the session is in plan
// mode with effort low. Run with -race -count=50.
func TestModeAndEffortPipelinedBothOrders(t *testing.T) {
	for _, modeFirst := range []bool{true, false} {
		name := "effort first"
		if modeFirst {
			name = "mode first"
		}
		t.Run(name, func(t *testing.T) {
			a, _ := steeringAgent(t, echoScript())
			conn, _, _ := recordedConn(t, a, &client{})
			cwd := t.TempDir()
			sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
			if err != nil {
				t.Fatal(err)
			}
			for round := 0; round < 8; round++ {
				if err := conn.SetMode(t.Context(), sess.SessionID, "default"); err != nil {
					t.Fatal(err)
				}
				if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigEffort, "default"); err != nil {
					t.Fatal(err)
				}
				mode := func() (*acp.Pending, error) {
					return conn.Conn().Send(acp.MethodSessionSetMode, acp.SetModeRequest{SessionID: sess.SessionID, ModeID: "plan"})
				}
				effort := func() (*acp.Pending, error) {
					return conn.Conn().Send(acp.MethodSessionSetConfig, acp.SetConfigOptionRequest{SessionID: sess.SessionID, ConfigID: ConfigEffort, Value: json.RawMessage(`"low"`)})
				}
				first, second := mode, effort
				if !modeFirst {
					first, second = effort, mode
				}
				p1, err := first()
				if err != nil {
					t.Fatal(err)
				}
				p2, err := second()
				if err != nil {
					t.Fatal(err)
				}
				var r1, r2 json.RawMessage
				if err := p1.Wait(t.Context(), &r1); err != nil {
					t.Fatal(err)
				}
				if err := p2.Wait(t.Context(), &r2); err != nil {
					t.Fatal(err)
				}
				if err := conn.CloseSession(t.Context(), sess.SessionID); err != nil {
					t.Fatal(err)
				}
				resumed, err := conn.ResumeSession(t.Context(), acp.ResumeSessionRequest{SessionID: sess.SessionID, Cwd: cwd})
				if err != nil {
					t.Fatal(err)
				}
				if _, v := option(t, resumed.ConfigOptions, ConfigEffort); resumed.Modes.CurrentModeID != "plan" || v != "low" {
					t.Fatalf("round %d: mode %q effort %q after resume, want plan and low", round, resumed.Modes.CurrentModeID, v)
				}
			}
		})
	}
}

// null or an empty string is -32602, changes nothing and sends no
// config_option_update; it is not read as "clear" (review 34167).
func TestConfigOptionNullOrEmptyRefused(t *testing.T) {
	anthropicKey(t)
	a, _ := steeringAgent(t, echoScript())
	c := &client{}
	conn, _, _ := recordedConn(t, a, c)
	cwd := t.TempDir()
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigModel, "anthropic/claude-opus-5-5"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.SetConfigOption(t.Context(), sess.SessionID, ConfigEffort, "high"); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.updates = nil
	c.mu.Unlock()
	for _, tc := range []struct {
		id  string
		raw string
	}{{ConfigEffort, `null`}, {ConfigEffort, `""`}, {ConfigModel, `""`}, {ConfigModel, `null`}} {
		var resp acp.SetConfigOptionResponse
		err := conn.Conn().Call(t.Context(), acp.MethodSessionSetConfig, acp.SetConfigOptionRequest{SessionID: sess.SessionID, ConfigID: tc.id, Value: json.RawMessage(tc.raw)}, &resp)
		if !isInvalidParams(err) {
			t.Errorf("%s = %s: %v, want -32602", tc.id, tc.raw, err)
		}
	}
	if ups := configUpdates(c); len(ups) != 0 {
		t.Errorf("refused values sent config_option_update: %+v", ups)
	}
	loaded, err := conn.LoadSession(t.Context(), acp.LoadSessionRequest{SessionID: sess.SessionID, Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	_, model := option(t, loaded.ConfigOptions, ConfigModel)
	_, effort := option(t, loaded.ConfigOptions, ConfigEffort)
	if model != "anthropic/claude-opus-5-5" || effort != "high" {
		t.Errorf("after refused values: model %q effort %q", model, effort)
	}
}

// A host skills directory with a skill strict YAML rejects and one that
// cannot be read never fails session/new or a turn (fleet bug: one SKILL.md
// failed every session/new with -32603).
func TestHostSkillsNeverFailASession(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"valid":            "---\nname: valid\ndescription: A plain skill.\n---\nDo it.\n",
		"audio-production": "---\nname: audio-production\ndescription: Mixing: levels, EQ and mastering\n---\nMix it.\n",
		"garbage":          "---\nname: garbage\n",
	} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "SKILL.md"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	model := echoScript()
	a, _ := steeringAgent(t, model)
	a.host.(*testHost).skillDirs = []string{dir}
	a.host.(*testHost).builtins = []tools.BuiltinGroup{tools.BuiltinSkills}
	conn, _, _ := recordedConn(t, a, &client{})
	sess, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir()})
	if err != nil {
		t.Fatalf("session/new with a bad host skill: %v", err)
	}
	say(t, conn, sess.SessionID, "hello")
	req := model.requests()[0]
	var system strings.Builder
	for _, b := range req.SlotBlocks {
		system.WriteString(b.Content)
	}
	for _, want := range []string{"audio-production", "valid"} {
		if !strings.Contains(system.String(), want) {
			t.Errorf("skill %s not offered to the model", want)
		}
	}
}
