package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/events"
	"github.com/hollis-labs/nanite/internal/provider/fake"
	"github.com/hollis-labs/nanite/internal/provider/sampling"
)

type sampleProvider struct {
	*fake.Provider
	got sampling.Settings
}

func (p *sampleProvider) StreamChat(ctx context.Context, req llmtypes.ChatRequest) (<-chan llmtypes.StreamEvent, error) {
	p.got = sampling.From(ctx)
	return p.Provider.StreamChat(ctx, req)
}

func TestSamplingManifestMatchesRequestedHints(t *testing.T) {
	for _, host := range []bool{false, true} {
		p := &sampleProvider{Provider: fake.New(fake.Text("ok"))}
		e, _, id := setupEngine(t, p, "")
		data := strings.Replace(fixtureAgent, "continuity:", `extensions:
  dev.hollis-labs.nanite/runtime:
    version: "1"
    area: harness_profile
    data:
      sampling:
        temperature: 0
        seed: 123
        preserve_glm_thinking: true
continuity:`, 1)
		if err := os.WriteFile(filepath.Join(e.cfg.Dir, "agent.md"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		wantSeed := int64(123)
		if host {
			wantSeed = 456
			e.cfg.Sampling = &sampling.Settings{Seed: &wantSeed, Temperature: new(float64)}
		}
		run, err := e.Send(t.Context(), id, Input{Text: "go"})
		if err != nil {
			t.Fatal(err)
		}
		var reported *sampling.Settings
		for ev := range run.Events() {
			if m, ok := ev.(events.ContextRecorded); ok {
				reported = m.Manifest.RequestedSampling
			}
		}
		if _, err := run.Wait(); err != nil {
			t.Fatal(err)
		}
		for _, s := range []*sampling.Settings{reported, &p.got} {
			if s == nil || s.Temperature == nil || *s.Temperature != 0 || s.Seed == nil || *s.Seed != wantSeed || s.PreserveGLMThinking == host {
				t.Fatalf("host %v: sampling %+v", host, s)
			}
		}
		if host && reported.Seed == e.cfg.Sampling.Seed {
			t.Error("event aliases host memory")
		}
	}
}
