package engine

import (
	"errors"
	"testing"
)

func TestReasoningForEffort(t *testing.T) {
	for _, tc := range []struct {
		effort    string
		maxTokens int
		budget    int
	}{
		{EffortLow, 0, 0},
		{"", 0, 0},
		{EffortMedium, 0, 8_000},
		{EffortHigh, 0, 20_000},
		{EffortHigh, 32_768, 20_000},
		// Anthropic needs the budget below max_tokens.
		{EffortHigh, 16_000, 8_000},
		{EffortMedium, 8_000, 4_000},
		// Too small an output limit for any budget: no reasoning.
		{EffortHigh, 1_500, 0},
	} {
		cfg, ok := reasoning(tc.effort, tc.maxTokens)
		if cfg.BudgetTokens != tc.budget || ok != (tc.budget > 0) || cfg.Enabled != ok {
			t.Errorf("reasoning(%q, %d) = %+v, %v; want budget %d", tc.effort, tc.maxTokens, cfg, ok, tc.budget)
		}
		if ok && cfg.BetasHeader == "" {
			t.Errorf("reasoning(%q) has no beta header; Anthropic sends thinking only with it", tc.effort)
		}
	}
}

func TestSetChoicesValidates(t *testing.T) {
	e, _, id := setupEngine(t, toolSteps(0, "ok"), "")
	if err := e.SetChoices(t.Context(), id, Choices{Effort: "max"}); !errors.Is(err, ErrInvalidChoice) {
		t.Errorf("effort max: %v", err)
	}
	if err := e.SetChoices(t.Context(), id, Choices{PermissionMode: "turbo"}); !errors.Is(err, ErrInvalidChoice) {
		t.Errorf("mode turbo: %v", err)
	}
	if err := e.SetChoices(t.Context(), id, Choices{Model: "no-such-model"}); !errors.Is(err, ErrInvalidChoice) {
		t.Errorf("unknown model: %v", err)
	}
	st, err := e.Choices(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if st.Chosen != (Choices{}) || st.Effort != "" || st.Mode != ModeDefault || len(st.Modes) != 4 {
		t.Errorf("state after refused choices: %+v", st)
	}
	if err := e.SetChoices(t.Context(), id, Choices{Model: st.Model, Effort: EffortHigh}); err != nil {
		t.Fatal(err)
	}
	if st, _ = e.Choices(t.Context(), id); st.Effort != EffortHigh || st.Chosen.Model == "" {
		t.Errorf("state %+v", st)
	}
	if err := e.SetChoices(t.Context(), "missing", Choices{}); err == nil {
		t.Error("choices for a missing conversation accepted")
	}
}
