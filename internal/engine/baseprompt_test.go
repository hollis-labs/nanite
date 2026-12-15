package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	ctxpkg "github.com/hollis-labs/libs/agent/core/context"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/authored"
	"github.com/hollis-labs/nanite/internal/definition"
	"github.com/hollis-labs/nanite/internal/events"
	"github.com/hollis-labs/nanite/internal/provider/fake"
	"github.com/hollis-labs/nanite/internal/slots"
)

func TestResolveBase(t *testing.T) {
	builtin := resolveBase(nil, "ignored")
	if builtin.text != basePrompt || builtin.budget != universalBudget || builtin.info.Source != BasePromptBuiltin ||
		builtin.info.Tokens != (ctxpkg.DefaultEstimator{}).Estimate(basePrompt) || len(builtin.info.Digest) != 12 {
		t.Fatalf("unset base prompt = %+v", builtin)
	}
	short := "Be brief."
	replaced := resolveBase(&short, "")
	if replaced.text != short || replaced.budget != universalBudget || replaced.info.Source != BasePromptReplaced ||
		replaced.info.Digest == builtin.info.Digest {
		t.Fatalf("replaced base prompt = %+v", replaced)
	}
	if again := resolveBase(&short, "variant-a"); again.info.Digest != replaced.info.Digest || again.info.Source != "variant-a" {
		t.Fatalf("same text, labeled = %+v, want digest %s", again.info, replaced.info.Digest)
	}
	empty := ""
	if none := resolveBase(&empty, "none"); none.text != "" || none.info.Tokens != 0 || none.info.Source != "none" || none.info.Digest == "" {
		t.Fatalf("empty base prompt = %+v", none)
	}
	// A replacement over the built-in budget gets a budget of its own size.
	large := strings.Repeat("x", 4*universalBudget*3)
	big := resolveBase(&large, "big")
	if big.budget < big.info.Tokens || big.budget <= universalBudget {
		t.Fatalf("large base prompt: budget %d for %d tokens", big.budget, big.info.Tokens)
	}
}

// A replacement reaches every conversation of the agent: the root's turns
// and a subtask's, which share the engine.
func TestBasePromptReplacementReachesSubtasks(t *testing.T) {
	p := &routedProvider{root: fake.New(subtaskCall("worker", "look around", false), fake.Text("parent done")),
		children: map[string]*fake.Provider{"look around": fake.New(fake.Text("found it"))}}
	e, _, id := setupEngine(t, p, "")
	text := "Replacement base prompt."
	e.base = resolveBase(&text, "eval-variant")
	run, err := e.Send(t.Context(), id, Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	var reported []events.BasePrompt
	for ev := range run.Events() {
		if s, ok := ev.(events.SlotsAssembled); ok {
			reported = append(reported, s.BasePrompt)
		}
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}
	if len(reported) == 0 || reported[0] != e.BasePrompt() || reported[0].Source != "eval-variant" {
		t.Fatalf("SlotsAssembled base prompts = %+v, want %+v", reported, e.BasePrompt())
	}
	for _, name := range []string{"", "look around"} {
		reqs := p.requests[name]
		if len(reqs) == 0 {
			t.Fatalf("no requests for %q", name)
		}
		for _, req := range reqs {
			if first := req.SlotBlocks[0]; first.Name != string(slots.Universal) || first.Content != text {
				t.Fatalf("%q request opens with %s %.60q, want the replacement", name, first.Name, first.Content)
			}
			if containsBuiltin(req.SlotBlocks) {
				t.Fatalf("%q request still carries the built-in base prompt", name)
			}
		}
	}
}

func containsBuiltin(blocks []llmtypes.SlotBlock) bool {
	for _, b := range blocks {
		if strings.Contains(b.Content, basePrompt[:80]) {
			return true
		}
	}
	return false
}

func TestBasePromptTracksModelAndVariant(t *testing.T) {
	p := &routedProvider{root: fake.New(subtaskCall("worker", "look around", false), fake.Text("parent done"), fake.Text("again"), fake.Text("profile")),
		children: map[string]*fake.Provider{"look around": fake.New(fake.Text("found it"))}}
	e, _, id := setupEngine(t, p, "runtime:\n  model: glm-5\n")
	write := func(dir, file, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	agent := strings.Replace(fixtureAgent, "continuity:", `extensions:
  dev.hollis-labs.nanite/runtime:
    version: "1"
    area: harness_profile
    data:
      base_prompts:
        - variant: worker
          file: prompts/child.md
        - model: "glm-*"
          file: prompts/small.md
continuity:`, 1)
	large := strings.Repeat("Carefully check results. ", 300)
	write(e.cfg.Dir, "agent.md", agent)
	write(e.cfg.Dir, "prompts/small.md", large)
	write(e.cfg.Dir, "prompts/child.md", "Child prompt")
	send := func(profile string, want BasePromptInfo) {
		t.Helper()
		run, err := e.Send(t.Context(), id, Input{Text: "go", AgentDir: profile})
		if err != nil {
			t.Fatal(err)
		}
		var reported []BasePromptInfo
		for ev := range run.Events() {
			if s, ok := ev.(events.SlotsAssembled); ok {
				reported = append(reported, s.BasePrompt)
			}
		}
		if _, err := run.Wait(); err != nil {
			t.Fatal(err)
		}
		if len(reported) == 0 || reported[0] != want {
			t.Fatalf("got %+v, want %+v", reported, want)
		}
	}
	send("", resolveBase(&large, "file prompts/small.md").info)
	write(e.cfg.Dir, "host.yaml", "kind: embedded\nlifetime: application\napplication_id: fixture\nruntime:\n  model: other\n")
	send("", resolveBase(nil, "").info)
	profile := t.TempDir()
	write(profile, "agent.md", strings.Replace(agent, "glm-*", "*", 1))
	write(profile, "prompts/small.md", "Profile prompt")
	write(profile, "prompts/child.md", "Profile child")
	profileText := "Profile prompt"
	send(profile, resolveBase(&profileText, "file prompts/small.md").info)
	for name, want := range map[string][]string{"": {large, large, basePrompt, profileText}, "look around": {"Child prompt"}} {
		reqs := p.requests[name]
		if len(reqs) != len(want) {
			t.Fatalf("got %d requests for %q", len(reqs), name)
		}
		for i, req := range reqs {
			if got := req.SlotBlocks[0]; got.Name != string(slots.Universal) || got.Content != want[i] {
				t.Errorf("%q request %d starts with %s %.50q", name, i, got.Name, got.Content)
			}
		}
	}
}

func TestExplicitBaseOverridesAuthored(t *testing.T) {
	host := ""
	e := &Engine{cfg: Config{BasePrompt: &host}, base: resolveBase(&host, "host")}
	d := definition.Definition{BasePrompts: []authored.BasePrompt{{Text: "authored"}}}
	if b := e.turnBase(d, "worker"); b.info.Source != "host" || b.text != "" {
		t.Fatalf("base: %+v", b)
	}
}
