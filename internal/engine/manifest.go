package engine

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	ctxpkg "github.com/hollis-labs/libs/agent/core/context"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/events"
	"github.com/hollis-labs/nanite/internal/provider/sampling"
	"github.com/hollis-labs/nanite/internal/skills"
)

func (x *execution) initManifest(base events.BasePrompt, provider, model string, catalog skills.Catalog, steering *steered) {
	m := &x.manifest
	*m = events.ContextManifest{Schema: "context-manifest/1", DecisionID: x.run.decisionID, ProfileDigest: x.definition.Snapshot.Digest, BasePromptDigest: base.Digest, Provider: provider, Model: model,
		SkillsLoaded: []string{}, SkillsFetched: []string{}, Tools: []string{}, Requests: []events.RequestEstimate{}}
	// Keep the event detached from the host and profile snapshots. Both
	// sources have already passed sampling validation.
	m.Effort = x.effort
	hints := x.engine.cfg.Sampling
	if hints == nil {
		hints = x.definition.Sampling
	}
	m.RequestedSampling, _ = sampling.Snapshot(hints)
	scrub := x.engine.scrub.Text
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		m.SkillsLoaded = append(m.SkillsLoaded, scrub(name))
	}
	if steering != nil {
		for _, name := range steering.armed {
			m.ReflexesArmed = append(m.ReflexesArmed, scrub(name))
		}
		for _, name := range steering.decision.Fired {
			m.ReflexesFired = append(m.ReflexesFired, scrub(name))
		}
		for _, name := range slices.Sorted(maps.Keys(steering.decision.Situation.Signals)) {
			m.SignalNames = append(m.SignalNames, scrub(name))
		}
	}
}

func (x *execution) recordRequest(ctx context.Context, kind string, req llmtypes.ChatRequest) {
	m := &x.manifest
	// Deferred schemas are only appended. Record each name once and keep a
	// count per request so a long trajectory does not repeat the full catalog.
	if len(req.Tools) > len(m.Tools) {
		for _, spec := range req.Tools[len(m.Tools):] {
			m.Tools = append(m.Tools, x.engine.scrub.Text(spec.Name))
		}
		if raw, err := json.Marshal(req.Tools); err == nil {
			x.advertisedTokens = ctxpkg.DefaultEstimator{}.Estimate(string(raw))
		}
	}
	counts := map[string]int{ctxpkg.SlotConversation: messagesTokens(req.Messages)}
	if kind == "chat" || kind == "closing" {
		if len(req.Tools) > 0 {
			counts["tool_schemas"] = x.advertisedTokens
		}
		if w := x.assembled.Window; w != nil {
			x.lastRequestEstimate = staticTokens(w) + counts[ctxpkg.SlotConversation]
		}
	} else {
		counts[ctxpkg.SlotSystem] = ctxpkg.DefaultEstimator{}.Estimate(req.SystemPrompt)
	}
	for _, block := range req.SlotBlocks {
		counts[block.Name] += ctxpkg.DefaultEstimator{}.Estimate(block.Content)
	}
	est := events.RequestEstimate{ToolCount: len(req.Tools), Kind: kind, Model: x.engine.scrub.Text(req.Model), Attempt: len(m.Requests) + 1, SlotTokens: counts}
	m.Requests = append(m.Requests, est)
	x.run.emit(ctx, func(meta events.EventMeta) events.Event {
		est.SlotTokens = maps.Clone(counts)
		return events.RequestContext{EventMeta: meta, Request: est}
	})
}
