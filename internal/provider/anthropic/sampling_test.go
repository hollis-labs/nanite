package anthropic

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hollis-labs/libs/llm/core/llmcontracts"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/provider/sampling"
)

func TestSamplingWire(t *testing.T) {
	c := New()
	for _, tc := range []struct {
		model          string
		temp           float64
		thinking, want bool
	}{
		{"claude-3-5-haiku-20241022", 0, false, true},
		{"claude-sonnet-4-6", 0, false, true},
		{"claude-sonnet-4-6", 0, true, false},
		{"claude-sonnet-4-6", 1.5, false, false},
		{"claude-opus-4-7", 0, false, false},
		{"claude-haiku-5-5", 0, false, false},
	} {
		ctx := sampling.With(t.Context(), &sampling.Settings{Temperature: &tc.temp, Seed: new(int64)})
		p := c.buildRequestParams(ctx, llmtypes.ChatRequest{Model: tc.model}, tc.model, tc.thinking, llmcontracts.ReasoningConfig{})
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), `"temperature"`) != tc.want || strings.Contains(string(b), `"seed"`) {
			t.Errorf("%+v got %s", tc, b)
		}
	}
}
