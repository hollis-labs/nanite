package anthropic

import (
	"context"
	"strconv"
	"strings"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/hollis-labs/nanite/internal/provider/sampling"
)

// adaptiveEffort is the output_config.effort a request sends: the turn's
// effort (sampling.WithEffort) when the model thinks adaptively, "" otherwise
// (no effort chosen, or an older model, which uses the budget in
// llmcontracts.ReasoningConfig instead).
func adaptiveEffort(ctx context.Context, model string) string {
	e := sampling.EffortFrom(ctx)
	if e == "" {
		return ""
	}
	// A providers.yaml effort hint says how the model takes it when its
	// name does not (a gateway alias such as anthropic-opus).
	switch sampling.EffortModeFrom(ctx) {
	case "adaptive":
		return e
	case "budget", "none":
		return ""
	}
	if modelSupportsAdaptiveThinking(model) {
		return e
	}
	return ""
}

// applyEffort asks an adaptive-thinking model for effort: thinking
// {type: adaptive} and output_config.effort. These models reject a thinking
// budget (budget_tokens) with a 400 and need no beta header.
func applyEffort(params *sdk.MessageNewParams, effort string) {
	if effort == "" {
		return
	}
	params.Thinking = sdk.ThinkingConfigParamUnion{OfAdaptive: &sdk.ThinkingConfigAdaptiveParam{}}
	params.OutputConfig.Effort = sdk.OutputConfigEffort(effort)
	params.Temperature = sdk.MessageNewParams{}.Temperature
}

// modelSupportsAdaptiveThinking reports whether a Claude model ID thinks
// adaptively and takes output_config.effort: major 5 and later (Opus, Sonnet,
// Haiku, Fable, Mythos), and 4.6 and later in the 4 family. Haiku 4.5, the
// 4.0 to 4.5 models, 3.x and non-Claude IDs take a thinking budget.
func modelSupportsAdaptiveThinking(model string) bool {
	parts := strings.Split(strings.ToLower(model), "-")
	if len(parts) < 3 || parts[0] != "claude" || !allLetters(parts[1]) {
		return false
	}
	major, err := strconv.Atoi(parts[2])
	if err != nil {
		return false
	}
	switch {
	case major >= 5:
		return true
	case major == 4 && len(parts) > 3 && len(parts[3]) <= 2:
		minor, err := strconv.Atoi(parts[3])
		return err == nil && minor >= 6
	}
	return false
}
