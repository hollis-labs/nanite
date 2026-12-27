package authored

import (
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
	for model, want := range map[string]string{"anthropic-opus": "adaptive", "anthropic-sonnet": "adaptive", "go-haiku": "budget", "plain": "budget"} {
		if got := spec.EffortFor(model); got != want {
			t.Errorf("EffortFor(%s) = %q, want %q", model, got, want)
		}
	}
	for _, bad := range []string{
		strings.Replace(ok, "effort: budget", "effort: turbo", 1),
		strings.Replace(ok, "{id: anthropic-opus, effort: adaptive}", "{id: anthropic-opus, effort: max}", 1),
		strings.Replace(ok, "{id: plain}", "{id: plain, speed: fast}", 1),
	} {
		if _, err := ParseProviders([]byte(bad)); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}
