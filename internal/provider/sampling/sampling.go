// Package sampling carries optional model generation controls per turn.
// llmtypes.ChatRequest has no sampling fields. Like reasoning controls,
// these travel with the request context so concurrent turns stay isolated.
package sampling

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"

	"github.com/hollis-labs/libs/mesh/core/agentdef"
	"github.com/hollis-labs/nanite/internal/limits"
)

// Settings are optional provider hints. Nil omits a field, including
// when zero is a valid value. Support depends on the adapter and model.
type Settings struct {
	Temperature         *float64 `json:"temperature,omitempty"`
	Seed                *int64   `json:"seed,omitempty"`
	PreserveGLMThinking bool     `json:"preserve_glm_thinking,omitempty"`
}

// Snapshot validates and copies host-owned pointers before sharing them.
func Snapshot(s *Settings) (*Settings, error) {
	if s == nil {
		return nil, nil
	}
	c := *s
	if s.Temperature != nil {
		v := *s.Temperature
		if math.IsNaN(v) || v < 0 || v > 2 {
			return nil, fmt.Errorf("sampling temperature must be between 0 and 2")
		}
		c.Temperature = &v
	}
	if s.Seed != nil {
		v := *s.Seed
		c.Seed = &v
	}
	return &c, nil
}

// FromDefinition loads a profile's generation hints.
func FromDefinition(def agentdef.Definition) (*Settings, error) {
	ext := def.Extensions[limits.ExtensionNamespace]
	raw, ok := ext.Data["sampling"]
	if !ok {
		return nil, nil
	}
	if ext.Version != limits.ExtensionVersion || raw == nil {
		return nil, fmt.Errorf("agent.md sampling requires a runtime v1 settings object")
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var s Settings
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("agent.md sampling: %w", err)
	}
	return Snapshot(&s)
}

type contextKey struct{}

// With attaches the selected settings, including a reset for a child turn.
func With(ctx context.Context, s *Settings) context.Context {
	if s == nil {
		return context.WithValue(ctx, contextKey{}, Settings{})
	}
	return context.WithValue(ctx, contextKey{}, *s)
}

// From returns the selected hints or the zero value if unset.
func From(ctx context.Context) Settings {
	s, _ := ctx.Value(contextKey{}).(Settings)
	return s
}
