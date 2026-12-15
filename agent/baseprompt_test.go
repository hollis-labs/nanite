package agent

import (
	"strings"
	"testing"

	"github.com/hollis-labs/nanite/internal/provider/fake"
)

// Options.BasePrompt: nil keeps the built-in base prompt; set, it replaces
// it (empty for none), and a larger one gets a Universal budget to fit.
func TestBasePromptOption(t *testing.T) {
	large := strings.Repeat("A replacement base prompt sentence. ", 500)
	for _, tt := range []struct {
		name         string
		opts         Options
		source       string
		minBudget    int
		zeroTokens   bool
		builtinTexts bool
	}{
		{name: "unset", source: "builtin", builtinTexts: true},
		{name: "replaced", opts: Options{BasePrompt: BasePromptText("Be brief."), BasePromptSource: "variant-a"}, source: "variant-a"},
		{name: "empty", opts: Options{BasePrompt: BasePromptText("")}, source: "replaced", zeroTokens: true},
		{name: "large", opts: Options{BasePrompt: &large}, source: "replaced", minBudget: len(large) / 4},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts := tt.opts
			opts.Dir = agentDirOfKind(t, "kind: embedded\nlifetime: application\napplication_id: base-prompt-test\n")
			opts.GlobalSkillsDir, opts.Provider = "-", fake.New()
			a, err := Open(t.Context(), opts)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = a.Close() }()
			info := a.BasePrompt()
			if info.Source != tt.source || len(info.Digest) != 12 || (info.Tokens == 0) != tt.zeroTokens {
				t.Fatalf("BasePrompt() = %+v", info)
			}
			if tt.builtinTexts && a.SlotBudget(SlotUniversal) != 1000 {
				t.Fatalf("built-in Universal budget = %d, want 1000", a.SlotBudget(SlotUniversal))
			}
			if got := a.SlotBudget(SlotUniversal); got < tt.minBudget || got < info.Tokens {
				t.Fatalf("Universal budget %d for %d tokens", got, info.Tokens)
			}
		})
	}
	if !strings.HasPrefix(DefaultBasePrompt, "These principles apply to every agent.") {
		t.Fatal("DefaultBasePrompt is not the built-in base prompt")
	}
}
