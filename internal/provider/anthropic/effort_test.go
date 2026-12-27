package anthropic

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hollis-labs/libs/llm/core/llmcontracts"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/provider/sampling"
)

func TestModelSupportsAdaptiveThinking(t *testing.T) {
	for model, want := range map[string]bool{
		"claude-opus-5-5": true, "claude-sonnet-5-5": true, "claude-haiku-5-5": true, "claude-fable-5-2": true,
		"claude-opus-5": true, "claude-opus-4-8": true, "claude-opus-4-7": true, "claude-sonnet-4-6": true,
		"claude-opus-4-6-20260205": true, "CLAUDE-SONNET-5-5": true,
		"claude-haiku-4-5": false, "claude-sonnet-4-5-20250929": false, "claude-opus-4-20250514": false,
		"claude-opus-4-1": false, "claude-3-5-sonnet-20241022": false, "gpt-5": false, "test-model": false,
	} {
		if got := modelSupportsAdaptiveThinking(model); got != want {
			t.Errorf("modelSupportsAdaptiveThinking(%q) = %v, want %v", model, got, want)
		}
	}
}

// An adaptive model gets thinking {type: adaptive} and output_config.effort,
// never a budget (a 400 on Claude 5); an older model keeps the budget; no
// effort sends neither.
func TestEffortRequestShape(t *testing.T) {
	c := &Client{}
	budget := llmcontracts.ReasoningConfig{Enabled: true, BudgetTokens: 8_000, BetasHeader: InterleavedThinkingBetaHeader}
	for _, tc := range []struct {
		name, model, effort string
		reasoning           llmcontracts.ReasoningConfig
		want, notWant       []string
	}{
		{"claude 5 with effort", "claude-haiku-5-5", "medium", budget,
			[]string{`"thinking":{"type":"adaptive"}`, `"output_config":{"effort":"medium"}`}, []string{"budget_tokens"}},
		{"claude 5 low", "claude-sonnet-5-5", "low", llmcontracts.ReasoningConfig{},
			[]string{`"output_config":{"effort":"low"}`, `"type":"adaptive"`}, []string{"budget_tokens"}},
		{"claude 5 no effort", "claude-sonnet-5-5", "", llmcontracts.ReasoningConfig{},
			nil, []string{"thinking", "output_config"}},
		{"older claude takes a budget", "claude-sonnet-4-5", "medium", budget,
			[]string{`"budget_tokens":8000`}, []string{"output_config", "adaptive"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := llmcontracts.WithReasoningConfig(t.Context(), tc.reasoning)
			if tc.effort != "" {
				ctx = sampling.WithEffort(ctx, tc.effort)
			}
			effort := adaptiveEffort(ctx, tc.model)
			interleaved := effort == "" && c.interleavedThinking(tc.reasoning, tc.model)
			raw, err := json.Marshal(c.buildRequestParams(ctx, llmtypes.ChatRequest{Model: tc.model}, tc.model, interleaved, tc.reasoning))
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range tc.want {
				if !strings.Contains(string(raw), w) {
					t.Errorf("request lacks %s: %s", w, raw)
				}
			}
			for _, w := range tc.notWant {
				if strings.Contains(string(raw), w) {
					t.Errorf("request has %s: %s", w, raw)
				}
			}
			if effort != "" && interleaved {
				t.Error("an adaptive request sent the interleaved-thinking beta")
			}
		})
	}
}
