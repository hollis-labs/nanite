package authored

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/hollis-labs/libs/agent/core/toolresult"
	"github.com/hollis-labs/libs/mesh/core/agentdef"
	"github.com/hollis-labs/nanite/internal/limits"
	"github.com/hollis-labs/nanite/internal/slots"
	"github.com/hollis-labs/nanite/internal/tools"
)

// ContextSettings tunes the model's view. It cannot register tools, change
// their schemas, grant permissions, or change the underlying transcript.
type ContextSettings struct {
	ToolOverrides   map[string]ToolOverride `json:"tool_overrides"`
	SlotBudgets     map[slots.Name]int      `json:"slot_budgets"`
	ToolResultBytes int                     `json:"tool_result_bytes"`
	HistoryTurns    int                     `json:"history_turns"`
}

type ToolOverride struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

var aliasPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func LoadContextSettings(def agentdef.Definition) (ContextSettings, error) {
	var out ContextSettings
	ext := def.Extensions[limits.ExtensionNamespace]
	raw, ok := ext.Data["context_settings"]
	if !ok {
		return out, nil
	}
	if ext.Version != limits.ExtensionVersion || raw == nil {
		return out, fmt.Errorf("agent.md context_settings requires a runtime v1 settings object")
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return out, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return out, fmt.Errorf("agent.md context_settings: %w", err)
	}
	if out.HistoryTurns < 0 {
		return out, fmt.Errorf("agent.md context_settings: history_turns must not be negative")
	}
	if out.ToolResultBytes < 0 || out.ToolResultBytes > toolresult.DefaultHardCapBytes {
		return out, fmt.Errorf("agent.md context_settings: tool_result_bytes must be between 0 and %d", toolresult.DefaultHardCapBytes)
	}
	for slot, n := range out.SlotBudgets {
		if !slots.HostWritable(slot) || n <= 0 {
			return out, fmt.Errorf("agent.md context_settings: slot_budgets requires a host-writable slot and positive budget, got %q: %d", slot, n)
		}
	}
	seen := map[string]bool{}
	for name, override := range out.ToolOverrides {
		if strings.TrimSpace(name) == "" || name == "tool_describe" || override == (ToolOverride{}) ||
			(override.Description != "" && strings.TrimSpace(override.Description) == "") {
			return out, fmt.Errorf("agent.md context_settings: invalid tool_overrides entry for %q", name)
		}
		if alias := override.Name; alias != "" {
			_, canonical := out.ToolOverrides[alias]
			if !aliasPattern.MatchString(alias) || canonical || seen[alias] || tools.ReservedAlias(alias) {
				return out, fmt.Errorf("agent.md context_settings: invalid, reserved or duplicate tool alias %q", alias)
			}
			seen[alias] = true
		}
	}
	return out, nil
}
