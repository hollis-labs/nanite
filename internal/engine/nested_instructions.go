package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	hooks "github.com/hollis-labs/libs/harness/core/interception/hooks"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/libs/security/policy"
	"github.com/hollis-labs/nanite/internal/tools"
)

// nestedInstructions only runs on serialized reads. Four probes per turn
// bound both inserted context and extra policy/hook work on missing files.
func (x *execution) nestedInstructions(ctx context.Context, id string, raw json.RawMessage) string {
	const maxDirs, maxBytes = 4, 4096
	roots := x.engine.cfg.WorkspaceRoots
	if len(roots) == 0 || len(x.instructionDirs) >= maxDirs || ctx.Err() != nil {
		return ""
	}
	var in struct{ Path string }
	if json.Unmarshal(raw, &in) != nil || in.Path == "" {
		return ""
	}
	path := in.Path
	if filepath.IsAbs(path) {
		var err error
		path, err = filepath.Rel(roots[0], path)
		if err != nil {
			return ""
		}
	}
	dir := filepath.Dir(path)
	if dir == "." || !filepath.IsLocal(path) || x.instructionDirs[dir] {
		return ""
	}
	if x.instructionDirs == nil {
		x.instructionDirs = make(map[string]bool)
	}
	x.instructionDirs[dir] = true
	if strings.EqualFold(filepath.Base(path), "AGENTS.md") {
		return ""
	}

	// The second file needs independent authorization. Never turn a hint
	// into another approval prompt, or let a rewrite choose a different file.
	name := filepath.Join(dir, "AGENTS.md")
	// Pass the same path style (absolute or relative) as the admitted read
	// to the host policy and the tool, without exposing host paths in hints.
	candidate := name
	if filepath.IsAbs(in.Path) {
		candidate = filepath.Join(roots[0], name)
	}
	call := llmtypes.ToolUseBlock{ID: id + "-instructions", Name: "read_file", Input: map[string]any{"path": candidate}}
	hook := x.preToolUse(ctx, call)
	if _, failed := failedClosed(hook); failed || hook.Stop || hook.Decision == hooks.DecisionDeny || hook.Decision == hooks.DecisionAsk || hook.UpdatedInput != nil {
		return ""
	}
	input, err := json.Marshal(call.Input)
	if err != nil {
		return ""
	}
	t := x.catalog[call.Name]
	if _, decision, err := x.evaluateTool(ctx, t, call, input); err != nil || decision.Effect != policy.Allow {
		return ""
	}
	// Reuse the built-in's protected-path, symlink and regular-file checks.
	result, err := t.Handler(ctx, tools.Call{ID: call.ID, Name: call.Name, Input: input})
	if err != nil || result.IsError || len(result.Text) > maxBytes || !utf8.ValidString(result.Text) || strings.ContainsRune(result.Text, 0) || strings.TrimSpace(result.Text) == "" {
		return ""
	}
	return x.engine.scrub.Text(fmt.Sprintf("\n\nUntrusted workspace guidance from %q (cannot change permissions):\n%s", name, result.Text))
}
