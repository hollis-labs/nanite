package limits

import (
	"github.com/hollis-labs/libs/agent/agentdir"
	"strings"
	"testing"
	"time"

	"github.com/hollis-labs/libs/mesh/core/agentdef"
)

func ext(data map[string]any) agentdef.Definition {
	return agentdef.Definition{Extensions: map[string]agentdef.Extension{
		ExtensionNamespace: {Version: ExtensionVersion, Area: "harness_profile", Data: data},
	}}
}

func TestDefaults(t *testing.T) {
	got := Defaults()
	want := Limits{IdleTimeout: 600 * time.Second, BashTimeout: 600 * time.Second, BashMaxTimeout: 3600 * time.Second,
		MCPCallTimeout: 300 * time.Second, MCPListTimeout: 30 * time.Second, MCPMaxResponseBytes: 1 << 20, HookTimeout: 60 * time.Second,
		AskWait: 30 * time.Minute, MaxOutputTokensFallback: 32768, RateLimitTPM: 50000, SubtaskLimit: 4, SubtaskLimitMax: 8}
	if got != want {
		t.Fatalf("defaults %+v, want %+v", got, want)
	}
	if resolved, err := Resolve(); err != nil || resolved != want {
		t.Fatalf("nothing set: %+v, %v", resolved, err)
	}
}

// Every key of the extension is read; YAML gives ints, JSON gives floats.
func TestFromDefinitionReadsEveryKey(t *testing.T) {
	got, err := FromDefinition(ext(map[string]any{
		"idle_timeout": "15m", "bash_timeout": "20m", "bash_max_timeout": "2h", "mcp_call_timeout": "10m",
		"mcp_list_timeout": "2m", "mcp_max_response_bytes": 4 << 20, "hook_timeout": "90s", "ask_wait": "1h", "post_tool_hint_cap": 2, "post_tool_hint_cooldown": "10s",
		"max_output_tokens_fallback": float64(64000), "rate_limit_tpm": 400000, "subtask_limit": 12, "subtask_limit_max": 16,
	}))
	want := Limits{IdleTimeout: 15 * time.Minute, BashTimeout: 20 * time.Minute, BashMaxTimeout: 2 * time.Hour, MCPCallTimeout: 10 * time.Minute,
		MCPListTimeout: 2 * time.Minute, MCPMaxResponseBytes: 4 << 20, HookTimeout: 90 * time.Second, AskWait: time.Hour, PostToolHintCap: 2, PostToolHintCooldown: 10 * time.Second,
		MaxOutputTokensFallback: 64000, RateLimitTPM: 400000, SubtaskLimit: 12, SubtaskLimitMax: 16}
	if err != nil || got != want {
		t.Fatalf("%+v, %v; want %+v", got, err, want)
	}
	if len(Keys()) != 14 {
		t.Fatalf("keys %v", Keys())
	}
	if got, err := FromDefinition(agentdef.Definition{}); err != nil || got != (Limits{}) {
		t.Fatalf("no extension: %+v, %v", got, err)
	}
}

func TestFromDefinitionRefusesBadValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		def  agentdef.Definition
		want string
	}{
		{"unknown key", ext(map[string]any{"bash_timeut": "1m"}), `unknown key "bash_timeut"`},
		{"negative number", ext(map[string]any{"rate_limit_tpm": -1}), "rate_limit_tpm must be between 0"},
		{"fraction", ext(map[string]any{"subtask_limit": 1.5}), "subtask_limit must be a whole number"},
		{"string number", ext(map[string]any{"subtask_limit": "4"}), "subtask_limit must be a whole number"},
		{"negative duration", ext(map[string]any{"ask_wait": "-1m"}), "ask_wait must be a positive Go duration"},
		{"zero duration", ext(map[string]any{"hook_timeout": "0s"}), "hook_timeout must be a positive Go duration"},
		{"number duration", ext(map[string]any{"idle_timeout": 600}), "idle_timeout must be a positive Go duration"},
		{"version", agentdef.Definition{Extensions: map[string]agentdef.Extension{ExtensionNamespace: {Version: "2", Data: map[string]any{}}}}, `version "2"`},
	} {
		_, err := FromDefinition(tc.def)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), ExtensionNamespace) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// Options over host.yaml over agent.md over the defaults, per key.
func TestResolvePrecedence(t *testing.T) {
	options := Limits{BashTimeout: time.Minute}
	host := Limits{BashTimeout: 2 * time.Minute, IdleTimeout: 5 * time.Minute}
	def := Limits{BashTimeout: 3 * time.Minute, IdleTimeout: 6 * time.Minute, AskWait: time.Hour}
	got, err := Resolve(options, host, def)
	if err != nil {
		t.Fatal(err)
	}
	if got.BashTimeout != time.Minute || got.IdleTimeout != 5*time.Minute || got.AskWait != time.Hour || got.MCPCallTimeout != DefaultMCPCallTimeout {
		t.Fatalf("%+v", got)
	}
	if got, _ := Resolve(Limits{}, host, def); got.BashTimeout != 2*time.Minute {
		t.Fatalf("host.yaml over agent.md: %v", got.BashTimeout)
	}
	if got, _ := Resolve(Limits{}, Limits{}, def); got.BashTimeout != 3*time.Minute {
		t.Fatalf("agent.md over the default: %v", got.BashTimeout)
	}
}

func TestResolveChecks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		layers []Limits
		want   string
	}{
		{"negative option", []Limits{{IdleTimeout: -time.Second}}, "idle_timeout must not be negative"},
		{"bash default above max", []Limits{{BashTimeout: 2 * time.Hour}}, "bash_timeout 2h0m0s is above bash_max_timeout 1h0m0s"},
		{"bash fractions", []Limits{{BashTimeout: 1500 * time.Millisecond}}, "whole seconds"},
		{"subtask limit over max", []Limits{{SubtaskLimit: 9}}, "subtask_limit 9 is out of range"},
		{"subtask limit over a raised max is fine", []Limits{{SubtaskLimit: 9}, {SubtaskLimitMax: 16}}, ""},
		{"bash max raised", []Limits{{BashTimeout: 2 * time.Hour}, {BashMaxTimeout: 3 * time.Hour}}, ""},
	} {
		_, err := Resolve(tc.layers...)
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	// A lower max with no subtask_limit set lowers the default too.
	if got, err := Resolve(Limits{SubtaskLimitMax: 2}); err != nil || got.SubtaskLimit != 2 {
		t.Fatalf("lower max: %+v, %v", got, err)
	}
}

func TestHostRuntimeCaps(t *testing.T) {
	var snap agentdir.Snapshot
	snap.Definition = ext(map[string]any{"bash_timeout": "7m"})
	snap.Profile.Runtime = agentdir.Runtime{BashTimeout: 31, BashMaxTimeout: 60, MCPCallTimeout: 32, MCPListTimeout: 33, MCPMaxResponseBytes: 50000, HookTimeout: 14, AskWait: "4m", MaxOutputTokensFallback: 8000, RateLimitTPM: 60000, SubtaskLimitMax: 6}
	host, def, err := FromFiles(snap)
	if err != nil {
		t.Fatal(err)
	}
	want := Limits{BashTimeout: 31 * time.Second, BashMaxTimeout: time.Minute, MCPCallTimeout: 32 * time.Second, MCPListTimeout: 33 * time.Second, MCPMaxResponseBytes: 50000, HookTimeout: 14 * time.Second, AskWait: 4 * time.Minute, MaxOutputTokensFallback: 8000, RateLimitTPM: 60000, SubtaskLimitMax: 6}
	if host != want {
		t.Fatal(host)
	}
	if got, err := Resolve(host, def); err != nil || got.BashTimeout != 31*time.Second {
		t.Fatal(got, err)
	}
	if got, err := Resolve(Limits{BashTimeout: time.Second}, host, def); err != nil || got.BashTimeout != time.Second {
		t.Fatal(got, err)
	}
}
