// Package limits holds the timeouts and caps an agent runs with, their
// defaults, and the definition extension that sets them from agent.md.
//
// Every limit resolves the same way: an embedder's agent.Options value wins,
// then host.yaml's runtime key (where libs agent/agentdir has one), then
// agent.md's runtime extension (ExtensionNamespace), then the default here.
// A zero value at any layer means "not set here".
package limits

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hollis-labs/libs/agent/agentdir"
	"github.com/hollis-labs/libs/mesh/core/agentdef"
)

// Defaults.
const (
	// DefaultIdleTimeout is how long a model stream may send nothing before
	// its turn fails as stalled. Nanite 0.21 and earlier used 90 seconds.
	DefaultIdleTimeout = 600 * time.Second
	// DefaultBashTimeout is a bash or background_start command's timeout
	// when the call gives none. Nanite 0.21 and earlier used 120 seconds.
	DefaultBashTimeout = 600 * time.Second
	// DefaultBashMaxTimeout is the most timeout_seconds a bash call may ask
	// for. Nanite 0.21 and earlier fixed it at 600 seconds.
	DefaultBashMaxTimeout = 3600 * time.Second
	// DefaultMCPCallTimeout bounds one MCP tool call. Nanite 0.21 and earlier used 60 seconds.
	DefaultMCPCallTimeout = 300 * time.Second
	// DefaultMCPListTimeout bounds listing one MCP server's tools (which
	// includes starting a stdio server on first use).
	DefaultMCPListTimeout = 30 * time.Second
	// DefaultMCPMaxResponseBytes caps one MCP response.
	DefaultMCPMaxResponseBytes = 1 << 20
	// DefaultHookTimeout is a hook's timeout when its entry gives none:
	// Claude Code's default for command hooks.
	DefaultHookTimeout = 60 * time.Second
	// DefaultAskWait bounds how long a subtask's relayed ask waits, in total,
	// for its root conversation to have a running turn.
	DefaultAskWait = 30 * time.Minute
	// DefaultMaxOutputTokensFallback is the output limit the Anthropic
	// adapter sends when neither runtime.max_output_tokens nor its own
	// knowledge of the model gives one. Nanite 0.21 and earlier used 16,384.
	DefaultMaxOutputTokensFallback = 32768
	// DefaultRateLimitTPM seeds the Anthropic adapter's input-token rate
	// tracker before the first response reports the real limit.
	DefaultRateLimitTPM = 50000
	// DefaultSubtaskLimit is how many subtasks of each kind (leads, others)
	// run at once across the agent.
	DefaultSubtaskLimit = 4
	// DefaultSubtaskLimitMax is the most subtask_limit may be.
	DefaultSubtaskLimitMax = 8
)

// ExtensionNamespace names the agent.md extension that carries these keys:
//
//	extensions:
//	  dev.hollis-labs.nanite/runtime:
//	    version: "1"
//	    area: harness_profile
//	    data:
//	      bash_timeout: 15m
//	      mcp_call_timeout: 10m
const ExtensionNamespace = "dev.hollis-labs.nanite/runtime"

// ExtensionVersion is the extension version Nanite reads.
const ExtensionVersion = "1"

// Limits are the timeouts and caps an agent runs with. A zero field is
// unset: the next layer, and finally the default, applies.
type Limits struct {
	PostToolHintCap         int
	PostToolHintCooldown    time.Duration
	IdleTimeout             time.Duration
	BashTimeout             time.Duration
	BashMaxTimeout          time.Duration
	MCPCallTimeout          time.Duration
	MCPListTimeout          time.Duration
	MCPMaxResponseBytes     int
	HookTimeout             time.Duration
	AskWait                 time.Duration
	MaxOutputTokensFallback int
	RateLimitTPM            int
	SubtaskLimit            int
	SubtaskLimitMax         int
}

// Defaults returns every limit at its default.
func Defaults() Limits {
	return Limits{
		IdleTimeout: DefaultIdleTimeout, BashTimeout: DefaultBashTimeout, BashMaxTimeout: DefaultBashMaxTimeout,
		MCPCallTimeout: DefaultMCPCallTimeout, MCPListTimeout: DefaultMCPListTimeout, MCPMaxResponseBytes: DefaultMCPMaxResponseBytes,
		HookTimeout: DefaultHookTimeout, AskWait: DefaultAskWait, MaxOutputTokensFallback: DefaultMaxOutputTokensFallback,
		RateLimitTPM: DefaultRateLimitTPM, SubtaskLimit: DefaultSubtaskLimit, SubtaskLimitMax: DefaultSubtaskLimitMax,
	}
}

// Over returns base with every field l sets (non-zero) replacing base's.
func (l Limits) Over(base Limits) Limits {
	dur := func(top, under time.Duration) time.Duration {
		if top != 0 {
			return top
		}
		return under
	}
	num := func(top, under int) int {
		if top != 0 {
			return top
		}
		return under
	}
	return Limits{
		PostToolHintCap:         num(l.PostToolHintCap, base.PostToolHintCap),
		PostToolHintCooldown:    dur(l.PostToolHintCooldown, base.PostToolHintCooldown),
		IdleTimeout:             dur(l.IdleTimeout, base.IdleTimeout),
		BashTimeout:             dur(l.BashTimeout, base.BashTimeout),
		BashMaxTimeout:          dur(l.BashMaxTimeout, base.BashMaxTimeout),
		MCPCallTimeout:          dur(l.MCPCallTimeout, base.MCPCallTimeout),
		MCPListTimeout:          dur(l.MCPListTimeout, base.MCPListTimeout),
		MCPMaxResponseBytes:     num(l.MCPMaxResponseBytes, base.MCPMaxResponseBytes),
		HookTimeout:             dur(l.HookTimeout, base.HookTimeout),
		AskWait:                 dur(l.AskWait, base.AskWait),
		MaxOutputTokensFallback: num(l.MaxOutputTokensFallback, base.MaxOutputTokensFallback),
		RateLimitTPM:            num(l.RateLimitTPM, base.RateLimitTPM),
		SubtaskLimit:            num(l.SubtaskLimit, base.SubtaskLimit),
		SubtaskLimitMax:         num(l.SubtaskLimitMax, base.SubtaskLimitMax),
	}
}

// Resolve applies the layers, highest first, over the defaults, after
// checking each for negative values, and checks the result. When no layer
// sets subtask_limit, it is the default capped at subtask_limit_max.
func Resolve(layers ...Limits) (Limits, error) {
	out := Limits{}
	for _, l := range layers {
		if err := l.CheckSet(); err != nil {
			return Limits{}, err
		}
		out = out.Over(l)
	}
	limitSet := out.SubtaskLimit != 0
	out = out.Over(Defaults())
	if !limitSet {
		out.SubtaskLimit = min(out.SubtaskLimit, out.SubtaskLimitMax)
	}
	if err := out.CheckResolved(); err != nil {
		return Limits{}, err
	}
	return out, nil
}

// CheckSet refuses negative values in one layer; zero is unset.
func (l Limits) CheckSet() error {
	var errs []error
	for _, d := range []struct {
		key string
		v   time.Duration
	}{{"idle_timeout", l.IdleTimeout}, {"bash_timeout", l.BashTimeout}, {"bash_max_timeout", l.BashMaxTimeout},
		{"mcp_call_timeout", l.MCPCallTimeout}, {"mcp_list_timeout", l.MCPListTimeout}, {"post_tool_hint_cooldown", l.PostToolHintCooldown}, {"hook_timeout", l.HookTimeout}, {"ask_wait", l.AskWait}} {
		if d.v < 0 {
			errs = append(errs, fmt.Errorf("%s must not be negative", d.key))
		}
	}
	for _, n := range []struct {
		key string
		v   int
	}{{"mcp_max_response_bytes", l.MCPMaxResponseBytes}, {"max_output_tokens_fallback", l.MaxOutputTokensFallback},
		{"post_tool_hint_cap", l.PostToolHintCap}, {"rate_limit_tpm", l.RateLimitTPM}, {"subtask_limit", l.SubtaskLimit}, {"subtask_limit_max", l.SubtaskLimitMax}} {
		if n.v < 0 {
			errs = append(errs, fmt.Errorf("%s must not be negative", n.key))
		}
	}
	return errors.Join(errs...)
}

// CheckResolved refuses a resolved set whose values contradict each other.
func (l Limits) CheckResolved() error {
	var errs []error
	if l.BashTimeout > l.BashMaxTimeout {
		errs = append(errs, fmt.Errorf("bash_timeout %s is above bash_max_timeout %s", l.BashTimeout, l.BashMaxTimeout))
	}
	if l.BashTimeout%time.Second != 0 || l.BashMaxTimeout%time.Second != 0 {
		errs = append(errs, fmt.Errorf("bash_timeout and bash_max_timeout must be whole seconds"))
	}
	if l.SubtaskLimit > l.SubtaskLimitMax {
		errs = append(errs, fmt.Errorf("subtask_limit %d is out of range: it must be between 0 (the default, %d) and subtask_limit_max (%d)", l.SubtaskLimit, DefaultSubtaskLimit, l.SubtaskLimitMax))
	}
	return errors.Join(errs...)
}

// keys are the extension's keys, in the order the docs give them.
var keys = []string{"idle_timeout", "bash_timeout", "bash_max_timeout", "mcp_call_timeout", "mcp_list_timeout", "mcp_max_response_bytes",
	"hook_timeout", "post_tool_hint_cap", "post_tool_hint_cooldown", "ask_wait", "max_output_tokens_fallback", "rate_limit_tpm", "subtask_limit", "subtask_limit_max"}

// Keys lists the extension's keys.
func Keys() []string { return slices.Clone(keys) }

// FromFiles returns the limits an agent directory sets: host.yaml's runtime
// keys (timeouts in seconds except idle_timeout and ask_wait)
// and agent.md's runtime extension, as layers for Resolve, highest first.
func FromFiles(snap agentdir.Snapshot) (host, def Limits, err error) {
	if def, err = FromDefinition(snap.Definition); err != nil {
		return Limits{}, Limits{}, err
	}
	idle, err := snap.Profile.Runtime.IdleTimeoutDuration()
	if err != nil {
		return Limits{}, Limits{}, fmt.Errorf("host.yaml runtime: %w", err)
	}
	r := snap.Profile.Runtime
	if err := r.ValidateCaps(); err != nil {
		return Limits{}, Limits{}, fmt.Errorf("host.yaml runtime: %w", err)
	}
	wait, err := r.AskWaitDuration()
	if err != nil {
		return Limits{}, Limits{}, fmt.Errorf("host.yaml runtime: %w", err)
	}
	host = Limits{IdleTimeout: idle, AskWait: wait, SubtaskLimit: r.SubtaskLimit, SubtaskLimitMax: r.SubtaskLimitMax,
		BashTimeout: time.Duration(r.BashTimeout) * time.Second, BashMaxTimeout: time.Duration(r.BashMaxTimeout) * time.Second,
		MCPCallTimeout: time.Duration(r.MCPCallTimeout) * time.Second, MCPListTimeout: time.Duration(r.MCPListTimeout) * time.Second,
		HookTimeout: time.Duration(r.HookTimeout) * time.Second, MCPMaxResponseBytes: r.MCPMaxResponseBytes,
		RateLimitTPM: r.RateLimitTPM, MaxOutputTokensFallback: r.MaxOutputTokensFallback}
	if err := host.CheckSet(); err != nil {
		return Limits{}, Limits{}, fmt.Errorf("host.yaml runtime: %w", err)
	}
	return host, def, nil
}

// FromDefinition reads the runtime extension of agent.md; a definition
// without it sets nothing. Unknown keys, a wrong version and negative or
// malformed values are errors.
func FromDefinition(def agentdef.Definition) (Limits, error) {
	ext, ok := def.Extensions[ExtensionNamespace]
	if !ok {
		return Limits{}, nil
	}
	fail := func(err error) (Limits, error) {
		return Limits{}, fmt.Errorf("agent.md extensions[%s]: %w", ExtensionNamespace, err)
	}
	if ext.Version != ExtensionVersion {
		return fail(fmt.Errorf("version %q is not supported; use %q", ext.Version, ExtensionVersion))
	}
	var out Limits
	var errs []error
	duration := func(key string, dst *time.Duration) {
		raw, ok := ext.Data[key]
		if !ok {
			return
		}
		s, isString := raw.(string)
		d, err := time.ParseDuration(strings.TrimSpace(s))
		if !isString || err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("%s must be a positive Go duration such as \"90s\" or \"10m\"", key))
			return
		}
		*dst = d
	}
	integer := func(key string, dst *int) {
		raw, ok := ext.Data[key]
		if !ok {
			return
		}
		var n int64
		switch v := raw.(type) {
		case int:
			n = int64(v)
		case int64:
			n = v
		case uint64:
			n = int64(min(v, 1<<53)) // #nosec G115 -- Clamped below int64's range.
		case float64:
			if v != float64(int64(v)) {
				errs = append(errs, fmt.Errorf("%s must be a whole number", key))
				return
			}
			n = int64(v)
		case json.Number:
			var err error
			if n, err = v.Int64(); err != nil {
				errs = append(errs, fmt.Errorf("%s must be a whole number", key))
				return
			}
		default:
			errs = append(errs, fmt.Errorf("%s must be a whole number", key))
			return
		}
		if n < 0 || n > 1<<31-1 {
			errs = append(errs, fmt.Errorf("%s must be between 0 and %d", key, 1<<31-1))
			return
		}
		*dst = int(n)
	}
	for key := range ext.Data {
		// Authored runtime controls are validated when loading the definition.
		if key != "base_prompts" && key != "sampling" && key != "context_settings" && !slices.Contains(keys, key) {
			errs = append(errs, fmt.Errorf("unknown key %q (known: %s, base_prompts, sampling, context_settings)", key, strings.Join(keys, ", ")))
		}
	}
	duration("idle_timeout", &out.IdleTimeout)
	duration("bash_timeout", &out.BashTimeout)
	duration("bash_max_timeout", &out.BashMaxTimeout)
	duration("mcp_call_timeout", &out.MCPCallTimeout)
	duration("mcp_list_timeout", &out.MCPListTimeout)
	integer("mcp_max_response_bytes", &out.MCPMaxResponseBytes)
	duration("hook_timeout", &out.HookTimeout)
	integer("post_tool_hint_cap", &out.PostToolHintCap)
	duration("post_tool_hint_cooldown", &out.PostToolHintCooldown)
	duration("ask_wait", &out.AskWait)
	integer("max_output_tokens_fallback", &out.MaxOutputTokensFallback)
	integer("rate_limit_tpm", &out.RateLimitTPM)
	integer("subtask_limit", &out.SubtaskLimit)
	integer("subtask_limit_max", &out.SubtaskLimitMax)
	if len(errs) > 0 {
		slices.SortFunc(errs, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
		return fail(errors.Join(errs...))
	}
	return out, nil
}
