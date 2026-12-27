package authored

import (
	"slices"
	"strings"
	"testing"
)

// models entries are names or {id, effort}; effort hints are adaptive,
// budget or none, on a provider or a model; anything else is refused.
func TestProvidersEffortHints(t *testing.T) {
	ok := `providers:
  station-claude:
    wire: anthropic
    base_url: https://gw.example.test/api/llm-gateway
    effort: budget
    models: [{id: anthropic-opus, effort: adaptive}, {id: anthropic-sonnet, effort: adaptive}, go-haiku, {id: plain}]
use:
  chat: {provider: station-claude, model: anthropic-sonnet}
`
	p, err := ParseProviders([]byte(ok))
	if err != nil {
		t.Fatal(err)
	}
	spec := p.Named["station-claude"]
	if !slices.Equal(spec.Models, []string{"anthropic-opus", "anthropic-sonnet", "go-haiku", "plain"}) {
		t.Errorf("Models %q", spec.Models)
	}
	for model, want := range map[string]string{"anthropic-opus": "adaptive", "anthropic-sonnet": "adaptive", "go-haiku": "budget", "plain": "budget"} {
		if got := spec.EffortFor(model); got != want {
			t.Errorf("EffortFor(%s) = %q, want %q", model, got, want)
		}
	}
	for _, bad := range []string{
		strings.Replace(ok, "effort: budget", "effort: turbo", 1),
		strings.Replace(ok, "{id: anthropic-opus, effort: adaptive}", "{id: anthropic-opus, effort: max}", 1),
		strings.Replace(ok, "{id: plain}", "{id: plain, speed: fast}", 1),
		// An effort given but empty or null is refused, not read as no
		// hint (review J3).
		strings.Replace(ok, "effort: budget", `effort: ""`, 1),
		strings.Replace(ok, "effort: budget", "effort: null", 1),
		strings.Replace(ok, "effort: budget", "effort:", 1),
		strings.Replace(ok, "{id: plain}", `{id: plain, effort: ""}`, 1),
		strings.Replace(ok, "{id: plain}", "{id: plain, effort: null}", 1),
		strings.Replace(ok, "{id: plain}", "{id: plain, effort: ~}", 1),
		// Unknown provider keys are still refused.
		strings.Replace(ok, "    effort: budget", "    effort: budget\n    efort: none", 1),
		// adaptive and budget are Anthropic thinking (review J1).
		strings.Replace(ok, "wire: anthropic", "wire: openai-chat", 1),
		strings.Replace(ok, "wire: anthropic", "wire: openai-responses", 1),
	} {
		if _, err := ParseProviders([]byte(bad)); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

// none applies to every wire: it only says the model takes no effort.
func TestProvidersEffortNoneOnAnyWire(t *testing.T) {
	for _, wire := range []string{"openai-chat", "openai-responses", "openai", "anthropic"} {
		doc := "providers:\n  p:\n    wire: " + wire + "\n    base_url: https://gw.example.test/v1\n    effort: none\n    models: [m, {id: n, effort: none}]\n"
		if _, err := ParseProviders([]byte(doc)); err != nil {
			t.Errorf("%s: %v", wire, err)
		}
	}
}
