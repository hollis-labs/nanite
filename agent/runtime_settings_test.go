package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hollis-labs/libs/agent/agentdir"

	"github.com/hollis-labs/nanite/internal/limits"
)

// host.yaml's compaction keys apply unless an Option sets them.
func TestRuntimeSettingsOptionWinsOverHostYAML(t *testing.T) {
	file := agentdir.Runtime{CompactAt: 110_000, CompactKeepTokens: 22_000, CompactPrompt: "from host.yaml", CompactInputTokens: 80_000}
	want := runtimeConfig{compactAt: 110_000, keepTokens: 22_000, inputTokens: 80_000, prompt: "from host.yaml"}
	if got := runtimeSettings(Options{}, file); got != want {
		t.Fatalf("from host.yaml: %+v, want %+v", got, want)
	}
	got := runtimeSettings(Options{CompactAt: 50_000, CompactKeepTokens: 9_000, CompactionPrompt: "from options", CompactionInputTokens: 40_000}, file)
	want = runtimeConfig{compactAt: 50_000, keepTokens: 9_000, inputTokens: 40_000, prompt: "from options"}
	if got != want {
		t.Fatalf("options: %+v, want %+v", got, want)
	}
	if got := runtimeSettings(Options{}, agentdir.Runtime{}); got != (runtimeConfig{}) {
		t.Fatalf("neither: %+v", got)
	}
}

const limitsAgent = `---
schema_version: "2"
definition_id: def:limits-test
revision: "1"
name: limits-test
description: Limits fixture.
behavior:
  purpose: Test the configurable limits.
requirements: {}
harness_profile:
  permissions:
    profile: default
continuity:
  mode: ephemeral
extensions:
  dev.hollis-labs.nanite/runtime:
    version: "1"
    area: harness_profile
    data:
      idle_timeout: 20m
      bash_timeout: 15m
      bash_max_timeout: 2h
      mcp_call_timeout: 10m
      hook_timeout: 2m
      ask_wait: 1h
      max_output_tokens_fallback: 64000
      rate_limit_tpm: 400000
      subtask_limit: 6
      subtask_limit_max: 12
---
Test instructions.
`

func limitsDir(t *testing.T, agentMD, runtime string) string {
	t.Helper()
	dir := t.TempDir()
	for name, raw := range map[string]string{"agent.md": agentMD, "host.yaml": "kind: embedded\nlifetime: application\napplication_id: test\n" + runtime} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Each limit resolves Options > host.yaml > agent.md > default.
func TestLimitsPrecedence(t *testing.T) {
	snap, err := agentdir.Load(limitsDir(t, limitsAgent, "runtime:\n  idle_timeout: 5m\n  subtask_limit: 3\n"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := resolveLimits(Options{BashTimeout: 30 * time.Minute, RateLimitTPM: 1000}, snap)
	if err != nil {
		t.Fatal(err)
	}
	want := limits.Limits{
		IdleTimeout:    5 * time.Minute,  // host.yaml over agent.md
		BashTimeout:    30 * time.Minute, // Options over agent.md
		BashMaxTimeout: 2 * time.Hour, MCPCallTimeout: 10 * time.Minute, HookTimeout: 2 * time.Minute, AskWait: time.Hour,
		MaxOutputTokensFallback: 64000, RateLimitTPM: 1000, SubtaskLimit: 3, SubtaskLimitMax: 12,
		MCPListTimeout: limits.DefaultMCPListTimeout, MCPMaxResponseBytes: limits.DefaultMCPMaxResponseBytes, // defaults
	}
	if got != want {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	// Nothing set anywhere: the defaults.
	plain := strings.Replace(limitsAgent, limitsAgent[strings.Index(limitsAgent, "extensions:"):strings.Index(limitsAgent, "---\nTest")], "", 1)
	snap, err = agentdir.Load(limitsDir(t, plain, ""))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := resolveLimits(Options{}, snap); err != nil || got != limits.Defaults() {
		t.Fatalf("defaults: %+v, %v", got, err)
	}
}

func TestOpenRefusesBadLimits(t *testing.T) {
	for _, tc := range []struct {
		name    string
		agentMD string
		opts    Options
		want    string
	}{
		{"unknown key", strings.Replace(limitsAgent, "rate_limit_tpm:", "rate_limit_tmp:", 1), Options{}, `unknown key "rate_limit_tmp"`},
		{"negative option", limitsAgent, Options{MCPCallTimeout: -time.Second}, "MCPCallTimeout must not be negative"},
		{"bash default above max", limitsAgent, Options{BashMaxTimeout: time.Minute}, "above bash_max_timeout"},
	} {
		opts := tc.opts
		opts.Dir = limitsDir(t, tc.agentMD, "")
		a, err := Open(t.Context(), opts)
		if err == nil {
			_ = a.Close()
			t.Errorf("%s: opened", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
