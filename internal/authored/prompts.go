package authored

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/hollis-labs/libs/agent/agentdir"
	"github.com/hollis-labs/nanite/internal/limits"
)

// BasePrompt is one validated, snapshotted rule from agent.md. Rules are
// evaluated in authored order after selecting the actual model for a turn.
type BasePrompt struct {
	Model   string `json:"model"`
	Variant string `json:"variant"`
	File    string `json:"file"`
	Text    string `json:"-"`
}

// Matches accepts model names or globs, plus an optional subtask variant.
func (p BasePrompt) Matches(model, variant string) bool {
	if p.Variant != "" && p.Variant != variant {
		return false
	}
	match, _ := path.Match(p.Model, model)
	return p.Model == "" || match
}

// LoadBasePrompts validates every rule, including inactive ones. Restrict
// prompt files to prompts/*.md so a rule cannot expose host configuration.
func LoadBasePrompts(snap agentdir.Snapshot) ([]BasePrompt, error) {
	ext := snap.Definition.Extensions[limits.ExtensionNamespace]
	data, ok := ext.Data["base_prompts"]
	if !ok {
		return nil, nil
	}
	if ext.Version != limits.ExtensionVersion {
		return nil, fmt.Errorf("agent.md base_prompts: unsupported extension version %q", ext.Version)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("agent.md base_prompts: %w", err)
	}
	var rules []BasePrompt
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rules); err != nil {
		return nil, fmt.Errorf("agent.md base_prompts: %w", err)
	}
	if len(rules) == 0 {
		return nil, fmt.Errorf("agent.md base_prompts: expected at least one rule")
	}
	root, err := os.OpenRoot(snap.Directory)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	dir, err := root.Lstat("prompts")
	if err != nil {
		return nil, fmt.Errorf("agent.md base_prompts: %w", err)
	}
	if !dir.IsDir() {
		return nil, fmt.Errorf("agent.md base_prompts: prompts must be a real directory")
	}
	files := map[string]string{}
	for i := range rules {
		r := &rules[i]
		if _, err := path.Match(r.Model, ""); err != nil {
			return nil, fmt.Errorf("agent.md base_prompts[%d]: invalid model pattern %q", i, r.Model)
		}
		if r.File != "prompts/"+path.Base(r.File) || strings.Contains(r.File, "\\") || path.Ext(r.File) != ".md" {
			return nil, fmt.Errorf("agent.md base_prompts[%d]: expected file prompts/<name>.md", i)
		}
		if text, ok := files[r.File]; ok {
			r.Text = text
			continue
		}
		info, err := root.Lstat(r.File)
		if err != nil {
			return nil, fmt.Errorf("agent.md base_prompts[%d]: %w", i, err)
		}
		body, err := readPackageFile(root, r.File, info, 1<<20)
		if err != nil {
			return nil, fmt.Errorf("agent.md base_prompts[%d]: %w", i, err)
		}
		r.Text = string(body)
		files[r.File] = r.Text
	}
	return rules, nil
}
