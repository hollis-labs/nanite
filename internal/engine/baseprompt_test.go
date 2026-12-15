package engine

import (
	"strings"
	"testing"

	ctxpkg "github.com/hollis-labs/libs/agent/core/context"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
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
		t.Fatalf("same text, labelled = %+v, want digest %s", again.info, replaced.info.Digest)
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
