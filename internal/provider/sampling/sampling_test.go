package sampling

import (
	"math"
	"testing"

	"github.com/hollis-labs/libs/mesh/core/agentdef"
	"github.com/hollis-labs/nanite/internal/limits"
)

func TestSamplingDefinition(t *testing.T) {
	load := func(data any) (*Settings, error) {
		return FromDefinition(agentdef.Definition{Extensions: map[string]agentdef.Extension{
			limits.ExtensionNamespace: {Version: "1", Data: map[string]any{"sampling": data}},
		}})
	}
	s, err := load(map[string]any{"temperature": 0, "seed": 0, "preserve_glm_thinking": true})
	if err != nil || s.Temperature == nil || *s.Temperature != 0 || s.Seed == nil || *s.Seed != 0 || !s.PreserveGLMThinking {
		t.Fatalf("zero hints lost: %+v, %v", s, err)
	}
	copied, err := Snapshot(s)
	if err != nil {
		t.Fatal(err)
	}
	*s.Temperature = 1
	*s.Seed = 23
	if *copied.Temperature != 0 || *copied.Seed != 0 {
		t.Fatal("host mutation leaked into settings")
	}
	ctx := With(t.Context(), s)
	if *From(ctx).Seed != 23 || From(With(ctx, nil)).Seed != nil {
		t.Fatal("context inheritance")
	}
	for _, test := range []any{nil, 42, map[string]any{"temperature": -1}, map[string]any{"temperature": 2.5}, map[string]any{"seed": 1.5}, map[string]any{"unknown": true}} {
		if _, err := load(test); err == nil {
			t.Errorf("accepted %v", test)
		}
	}
	*s.Temperature = math.NaN()
	if _, err := Snapshot(s); err == nil {
		t.Error("accepted NaN")
	}
}
