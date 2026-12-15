package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hollis-labs/libs/agent/steer"
	"github.com/hollis-labs/libs/agent/trace"
	hooks "github.com/hollis-labs/libs/harness/core/interception/hooks"
	"github.com/hollis-labs/nanite/internal/events"
	"github.com/hollis-labs/nanite/internal/permission"
	"github.com/hollis-labs/nanite/internal/provider/fake"
	"github.com/hollis-labs/nanite/internal/skills"
	"github.com/hollis-labs/nanite/internal/slots"
)

type routeSource struct{ info slots.TurnInfo }

func (*routeSource) Name() string { return "route" }
func (s *routeSource) Slots(_ context.Context, info slots.TurnInfo) ([]slots.Update, error) {
	s.info = info
	return nil, nil
}

func TestContextManifestMatchesEventsAndTrace(t *testing.T) {
	fetch := toolResponse("skill_get")
	fetch.Events[0].ToolUse.Input = map[string]any{"name": "demo"}
	e, _, id := setupEngine(t, fake.New(fetch, fake.Text("done")), "runtime:\n  model: sample-model\n")
	source := &routeSource{}
	e.cfg.SlotSources = []slots.Source{source}
	e.cfg.Gate = permission.AllowGate
	e.cfg.DecisionID = "session"
	e.cfg.TraceDir = t.TempDir()
	var sunk events.ContextManifest
	e.cfg.TraceSink = func(ctx context.Context, _ trace.Turn) { sunk, _ = TraceManifest(ctx) }
	seen := filepath.Join(t.TempDir(), "hook-input")
	e.cfg.Hooks = hookSet(t, map[hooks.Event]string{hooks.EventPostToolUse: `cat >/dev/null; printf "%s %s" "$NANITE_HOOK_PROVIDER" "$NANITE_HOOK_MODEL" > ` + seen + `; printf '{"additionalContext":"try another approach"}'`})
	if err := e.cfg.Skills.SetGroup("fixture", skills.Skill{Name: "demo", Description: "A test", Body: "PRIVATE-BODY"}); err != nil {
		t.Fatal(err)
	}
	run, err := e.Send(t.Context(), id, Input{Text: "PRIVATE-TEXT", DecisionID: "turn"})
	if err != nil {
		t.Fatal(err)
	}
	var got events.ContextManifest
	var attempts []events.RequestEstimate
	for ev := range run.Events() {
		if m := reflect.ValueOf(ev).FieldByName("EventMeta").Interface().(events.EventMeta); m.DecisionID != "turn" {
			t.Errorf("%T missing decision: %+v", ev, m)
		}
		switch v := ev.(type) {
		case events.RequestContext:
			attempts = append(attempts, v.Request)
		case events.ContextRecorded:
			got = v.Manifest
		}
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}
	if got.Schema != "context-manifest/1" || got.ProfileDigest == "" || got.BasePromptDigest != e.BasePrompt().Digest || got.DecisionID != "turn" || got.Model != "sample-model" || got.Provider == "" || source.info.Provider != got.Provider || source.info.Model != got.Model {
		t.Fatalf("route or attribution: %+v, %+v", got, source.info)
	}
	if !slices.Equal(got.SkillsLoaded, []string{"demo"}) || !slices.Equal(got.SkillsFetched, got.SkillsLoaded) || !slices.Contains(got.Tools, "skill_get") || got.HintsAdded != 1 {
		t.Fatalf("catalog: %+v", got)
	}
	if !reflect.DeepEqual(attempts, got.Requests) || len(attempts) != 2 || attempts[1].Attempt != 2 || attempts[0].SlotTokens["universal"] == 0 || attempts[0].SlotTokens["tool_schemas"] == 0 || attempts[1].SlotTokens["conversation"] <= attempts[0].SlotTokens["conversation"] {
		t.Fatalf("requests: %+v", attempts)
	}
	raw, err := os.ReadFile(seen) // #nosec G304 -- fixture in the private test directory.
	if err != nil || string(raw) != got.Provider+" "+got.Model {
		t.Fatalf("hook route %q, %v", raw, err)
	}
	paths, err := filepath.Glob(filepath.Join(e.cfg.TraceDir, "*.jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatal(paths, err)
	}
	raw, err = os.ReadFile(paths[0]) // #nosec G304 -- generated trace in the private test directory.
	var record struct {
		Manifest events.ContextManifest `json:"context_manifest"`
	}
	if err != nil || json.Unmarshal(raw, &record) != nil || !reflect.DeepEqual(got, sunk) || !reflect.DeepEqual(got, record.Manifest) || strings.Contains(string(raw), "PRIVATE-") {
		t.Fatalf("trace mismatch: %s, %v", raw, err)
	}
}

func TestHintCapAndCooldown(t *testing.T) {
	for _, cfg := range []Config{{PostToolHintCap: 1}, {PostToolHintCooldown: time.Hour}} {
		x := &execution{engine: &Engine{cfg: cfg}}
		if !x.allowPostToolHint() || x.allowPostToolHint() || x.manifest.HintsSuppressed != 1 || x.manifest.HintsAdded != 1 {
			t.Fatalf("hint limits: %+v", x.manifest)
		}
	}
}

func TestManifestRecordsReflexNamesAndDropsSignalValues(t *testing.T) {
	e, _, id := setupEngine(t, fake.New(fake.Text("done")), "")
	rx := steer.Reflex{Name: "check", Enabled: true, TriggerKind: steer.TriggerText, Trigger: json.RawMessage(`{"pattern":"."}`), ActionKind: steer.ActionRemind, Action: json.RawMessage(`{"body":"check once"}`)}
	steeringFor(t, e, []steer.Reflex{rx}, nil)
	var m events.ContextManifest
	e.cfg.DecisionID = "default-id"
	e.cfg.TraceSink = func(ctx context.Context, _ trace.Turn) { m, _ = TraceManifest(ctx) }
	steerRun(t, e, id, "test", &steer.Situation{Signals: map[string]string{"editor.active": "PRIVATE-VALUE"}})
	raw, err := json.Marshal(m)
	if err != nil || m.DecisionID != "default-id" || !slices.Equal(m.ReflexesArmed, []string{"check"}) || !slices.Equal(m.ReflexesFired, m.ReflexesArmed) || !slices.Equal(m.SignalNames, []string{"editor.active"}) || strings.Contains(string(raw), "PRIVATE-VALUE") {
		t.Fatalf("manifest %s, %v", raw, err)
	}
}
