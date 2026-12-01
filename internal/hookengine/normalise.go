package hookengine

import (
	"bytes"
	"encoding/json"
	"fmt"

	hooks "github.com/hollis-labs/libs/harness/core/interception/hooks"
)

// native is what a hook may print on exit 0: the contract's flat Output and
// Claude Code's own shape, which nests the PreToolUse answer and
// PermissionRequest's under hookSpecificOutput and says "block" and
// "approve".
type native struct {
	Decision          string         `json:"decision"`
	Reason            string         `json:"reason"`
	AdditionalContext string         `json:"additionalContext"`
	UpdatedInput      map[string]any `json:"updatedInput"`
	SystemMessage     string         `json:"systemMessage"`
	Continue          *bool          `json:"continue"`
	StopReason        string         `json:"stopReason"`

	HookSpecificOutput *struct {
		PermissionDecision       string         `json:"permissionDecision"`
		PermissionDecisionReason string         `json:"permissionDecisionReason"`
		UpdatedInput             map[string]any `json:"updatedInput"`
		AdditionalContext        string         `json:"additionalContext"`
		// Decision is PermissionRequest's {"behavior": "allow"|"deny", "message": ...}.
		Decision json.RawMessage `json:"decision"`
	} `json:"hookSpecificOutput"`
}

// claudeWords are Claude's top-level decision words, per event: "block" and
// "approve" for PreToolUse (its older form), "block" for UserPromptSubmit
// and PostToolUse. Stop and SubagentStop keep the contract's words only: the
// contract's fixtures refuse "block" there.
var claudeWords = map[hooks.Event]map[string]hooks.Decision{
	hooks.EventPreToolUse:       {"block": hooks.DecisionDeny, "approve": hooks.DecisionAllow},
	hooks.EventUserPromptSubmit: {"block": hooks.DecisionDeny},
	hooks.EventPostToolUse:      {"block": hooks.DecisionDeny},
}

// normalise decodes a hook's stdout (exit 0, already trimmed and not empty)
// into the contract's Output. A field of hookSpecificOutput wins over the
// top-level one, as in Claude. An unknown decision word is an error, as in
// cmdhook.
func normalise(event hooks.Event, name string, raw []byte) (hooks.Output, error) {
	var n native
	if err := json.Unmarshal(raw, &n); err != nil {
		return hooks.Output{}, fmt.Errorf("hookengine: hook %q printed invalid output: %w", name, err)
	}
	out := hooks.Output{
		Decision: hooks.Decision(n.Decision), Reason: n.Reason, AdditionalContext: n.AdditionalContext,
		UpdatedInput: n.UpdatedInput, SystemMessage: n.SystemMessage, Continue: n.Continue, StopReason: n.StopReason,
	}
	if d, ok := claudeWords[event][n.Decision]; ok {
		out.Decision = d
	}
	if s := n.HookSpecificOutput; s != nil {
		if s.PermissionDecision != "" {
			out.Decision = hooks.Decision(s.PermissionDecision)
			if s.PermissionDecisionReason != "" {
				out.Reason = s.PermissionDecisionReason
			}
		}
		if s.UpdatedInput != nil {
			out.UpdatedInput = s.UpdatedInput
		}
		if s.AdditionalContext != "" {
			out.AdditionalContext = s.AdditionalContext
		}
		if d := bytes.TrimSpace(s.Decision); len(d) > 0 && string(d) != "null" {
			var b struct {
				Behavior     string         `json:"behavior"`
				Message      string         `json:"message"`
				UpdatedInput map[string]any `json:"updatedInput"`
			}
			if err := json.Unmarshal(d, &b); err != nil {
				return hooks.Output{}, fmt.Errorf("hookengine: hook %q printed invalid output: hookSpecificOutput.decision: %w", name, err)
			}
			out.Decision = hooks.Decision(b.Behavior)
			if b.Message != "" {
				out.Reason = b.Message
			}
			if b.UpdatedInput != nil {
				out.UpdatedInput = b.UpdatedInput
			}
		}
	}
	if err := out.Validate(); err != nil {
		return hooks.Output{}, fmt.Errorf("hookengine: hook %q: %w", name, err)
	}
	return out, nil
}
