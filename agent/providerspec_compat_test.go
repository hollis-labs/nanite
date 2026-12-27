package agent_test

import (
	"testing"

	"github.com/hollis-labs/nanite/agent"
)

// ProviderSpec.Models is a []string, as before 0.23.5, so an embedder's
// literal still compiles; effort hints are ModelEfforts (review J4).
func TestProviderSpecModelsCompat(t *testing.T) {
	spec := agent.ProviderSpec{Name: "gw", Wire: "anthropic", BaseURL: "https://gw.example.test",
		Models: []string{"existing-alias", "thinker"}, ModelEfforts: map[string]string{"thinker": agent.EffortHintAdaptive}}
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	if spec.EffortFor("thinker") != agent.EffortHintAdaptive || spec.EffortFor("existing-alias") != "" {
		t.Errorf("EffortFor %q %q", spec.EffortFor("thinker"), spec.EffortFor("existing-alias"))
	}
	spec.ModelEfforts["unlisted"] = agent.EffortHintNone
	if err := spec.Validate(); err == nil {
		t.Error("an effort for a model Models does not list was accepted")
	}
}
