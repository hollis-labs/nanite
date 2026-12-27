package events

import "github.com/hollis-labs/nanite/internal/provider/sampling"

// ContextManifest identifies a turn's inputs without recording prompt text,
// skill bodies, tool arguments or host signal values.
type ContextManifest struct {
	RequestedSampling *sampling.Settings `json:"requested_sampling,omitempty"`
	HintsAdded        int                `json:"hints_added"`
	HintsSuppressed   int                `json:"hints_suppressed"`
	Schema            string             `json:"schema"`
	DecisionID        string             `json:"decision_id,omitempty"`
	ProfileDigest     string             `json:"profile_digest"`
	BasePromptDigest  string             `json:"base_prompt_digest"`
	Provider          string             `json:"provider"`
	Model             string             `json:"model"`
	// Effort is the reasoning effort the turn ran with (low, medium, high).
	Effort        string            `json:"effort,omitempty"`
	SkillsLoaded  []string          `json:"skills_loaded"`
	SkillsFetched []string          `json:"skills_fetched"`
	Tools         []string          `json:"tools"`
	ReflexesArmed []string          `json:"reflexes_armed"`
	ReflexesFired []string          `json:"reflexes_fired"`
	SignalNames   []string          `json:"signal_names"`
	Requests      []RequestEstimate `json:"requests"`
}

// RequestEstimate counts system blocks, tool schemas and conversation once
// each. These are estimates at the adapter boundary, before provider formatting.
type RequestEstimate struct {
	// ToolCount selects a prefix of ContextManifest.Tools. Deferred schemas append in order.
	ToolCount  int            `json:"tool_count"`
	Kind       string         `json:"kind"`
	Model      string         `json:"model"`
	Attempt    int            `json:"attempt"`
	SlotTokens map[string]int `json:"slot_tokens"`
}

// RequestContext precedes one model request, including a retry.
type RequestContext struct {
	EventMeta
	Request RequestEstimate
}

// ContextRecorded is the final manifest for a turn that assembled context.
type ContextRecorded struct {
	EventMeta
	Manifest ContextManifest
}
