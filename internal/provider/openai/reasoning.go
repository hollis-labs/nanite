package openai

import (
	"context"
	"github.com/hollis-labs/nanite/internal/provider/sampling"
	"strings"

	llmcontracts "github.com/hollis-labs/libs/llm/core/llmcontracts"
	llmtypes "github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/openai/openai-go/v3/shared"
)

// These compatibility rules cover known OpenAI families, not future major
// versions. Replace them with model capabilities when CW-20260912-0108 lands.
func isAstra(model string) bool {
	return model == "gpt-6-astra" || strings.HasPrefix(model, "gpt-6-astra-")
}

func modelSupportsReasoning(model string) bool {
	if strings.Contains(model, "-chat") {
		return false
	}
	for _, family := range []string{"gpt-5", "o1", "o3", "o4"} {
		if model == family || strings.HasPrefix(model, family+"-") || strings.HasPrefix(model, family+".") {
			return true
		}
	}
	return isAstra(model)
}

// modelDefaultsToReasoningNone reports whether a model already defaults to
// no reasoning (GPT-5.1 to GPT-5.4), so a tool turn needs no explicit
// reasoning_effort: none. GPT-5.5 and later default to medium, which Chat
// Completions refuses with tools, so they get the explicit none.
func modelDefaultsToReasoningNone(model string) bool {
	for _, family := range []string{"gpt-5.1", "gpt-5.2", "gpt-5.3", "gpt-5.4"} {
		if model == family || strings.HasPrefix(model, family+"-") {
			return true
		}
	}
	return false
}

func modelSupportsReasoningNone(model string) bool {
	if !modelSupportsReasoning(model) {
		return false
	}
	for _, family := range []string{"gpt-5.1", "gpt-5.2", "gpt-5.3", "gpt-5.4", "gpt-5.5", "gpt-5.6"} {
		if model == family || strings.HasPrefix(model, family+"-") {
			return true
		}
	}
	return false
}

// useResponses selects the wire endpoint from the request's reasoning needs
// and the capabilities of its model family.
func useResponses(ctx context.Context, req llmtypes.ChatRequest) bool {
	if isAstra(req.Model) {
		return true
	}
	cfg := llmcontracts.ReasoningConfigFromContext(ctx)
	return modelSupportsReasoning(req.Model) &&
		((cfg.Enabled && cfg.BudgetTokens > 0) || (len(req.Tools) > 0 && !modelSupportsReasoningNone(req.Model)))
}

// responseReasoning is the Responses API reasoning setting for a turn: the
// effort the conversation chose (sampling.WithEffort: low, medium, high),
// else the tier of a reasoning budget (Nanite's 8k/20k hints are Anthropic
// token budgets: medium and high). With neither, nothing is sent and the
// model reasons as it does by default: an effort of default sends no
// reasoning setting on any wire.
func responseReasoning(ctx context.Context) shared.ReasoningParam {
	switch sampling.EffortFrom(ctx) {
	case "low":
		return shared.ReasoningParam{Effort: shared.ReasoningEffortLow, Summary: shared.ReasoningSummaryAuto}
	case "medium":
		return shared.ReasoningParam{Effort: shared.ReasoningEffortMedium, Summary: shared.ReasoningSummaryAuto}
	case "high":
		return shared.ReasoningParam{Effort: shared.ReasoningEffortHigh, Summary: shared.ReasoningSummaryAuto}
	}
	cfg := llmcontracts.ReasoningConfigFromContext(ctx)
	if !cfg.Enabled || cfg.BudgetTokens <= 0 {
		return shared.ReasoningParam{}
	}
	effort := shared.ReasoningEffortMedium
	if cfg.BudgetTokens >= 20000 {
		effort = shared.ReasoningEffortHigh
	}
	return shared.ReasoningParam{Effort: effort, Summary: shared.ReasoningSummaryAuto}
}
