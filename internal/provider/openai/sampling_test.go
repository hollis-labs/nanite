package openai

import (
	"encoding/json"
	"testing"

	"github.com/hollis-labs/nanite/internal/provider/sampling"
)

func TestSamplingWire(t *testing.T) {
	hints := &sampling.Settings{Temperature: new(float64), Seed: new(int64), PreserveGLMThinking: true}
	for _, tc := range []struct {
		model           string
		resp            bool
		settings        *sampling.Settings
		temp, seed, glm bool
	}{
		{"gpt-4o", false, nil, false, false, false},
		{"gpt-4o", false, hints, true, true, false},
		{"gpt-4o", true, hints, true, false, false},
		{"o3", true, hints, false, false, false},
		{"o3", false, hints, false, false, false},
		{"glm-5.3", false, nil, false, false, false},
		{"glm-5.3", false, hints, true, false, true},
		{"z-ai/GLM-4.7", false, hints, true, false, true},
		{"glm-5.4", false, hints, true, false, false},
		{"glm-4.6", false, hints, true, false, false},
	} {
		ctx := sampling.With(t.Context(), tc.settings)
		req := toolReq(tc.model)
		var p any
		var err error
		if tc.resp {
			p, err = buildResponseParams(ctx, req)
		} else {
			p, err = buildChatParamsForContext(ctx, req)
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b, &fields); err != nil {
			t.Fatal(err)
		}
		for key, want := range map[string]bool{"temperature": tc.temp, "seed": tc.seed, "thinking": tc.glm} {
			raw, present := fields[key]
			value := "0"
			if key == "thinking" {
				value = `{"clear_thinking":false}`
			}
			if present != want || (present && string(raw) != value) {
				t.Errorf("%+v: %s = %s", tc, key, raw)
			}
		}
	}
}
