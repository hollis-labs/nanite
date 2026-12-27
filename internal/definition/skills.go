package definition

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/hollis-labs/libs/agent/agentdir"
	"gopkg.in/yaml.v3"
)

// SkippedSkill is a skill in a skills directory that could not be loaded:
// its SKILL.md and why. A skipped skill never fails the session; the others
// in its directory load.
type SkippedSkill struct {
	File, Reason string
}

// maxSkillBytes bounds one SKILL.md, as the agent directory loader does.
const maxSkillBytes = 1 << 20

// listSkills reads the skills of dir (each a <name>/SKILL.md directory) one
// at a time, as agentdir.ListSkills does, except that one bad skill never
// fails the rest: a frontmatter strict YAML rejects is read leniently for
// its name and description (as Claude Code reads it: each top-level line
// split at its first ": "), and a skill that still cannot be read is skipped
// with the reason. A directory that does not exist has no skills.
func listSkills(dir string) ([]agentdir.SkillRef, []SkippedSkill, error) {
	info, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("skills directory %s is not a directory", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var refs []agentdir.SkillRef
	var skipped []SkippedSkill
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		file := filepath.Join(path, "SKILL.md")
		if entry.Type()&os.ModeSymlink != 0 {
			skipped = append(skipped, SkippedSkill{File: file, Reason: "the skill directory is a symlink"})
			continue
		}
		if !entry.IsDir() {
			continue
		}
		raw, err := readSkillFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			skipped = append(skipped, SkippedSkill{File: file, Reason: err.Error()})
			continue
		}
		meta, body, err := parseSkillFrontmatter(raw)
		if err != nil {
			skipped = append(skipped, SkippedSkill{File: file, Reason: err.Error()})
			continue
		}
		name, _ := meta["name"].(string)
		if strings.TrimSpace(name) == "" {
			name = entry.Name()
		}
		desc, _ := meta["description"].(string)
		refs = append(refs, agentdir.SkillRef{Name: name, Description: desc, Dir: path, File: file, Body: body})
	}
	return refs, skipped, nil
}

func readSkillFile(file string) ([]byte, error) {
	// The type first, without opening: opening a FIFO or a device could
	// block the session (review 34237).
	li, err := os.Lstat(file)
	if err != nil {
		return nil, err
	}
	if !li.Mode().IsRegular() {
		return nil, fmt.Errorf("SKILL.md is not a regular file")
	}
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0) // #nosec G304 -- a SKILL.md in a skills directory the host named.
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("SKILL.md is not a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSkillBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxSkillBytes {
		return nil, fmt.Errorf("SKILL.md is larger than %d bytes", maxSkillBytes)
	}
	return raw, nil
}

// parseSkillFrontmatter splits SKILL.md into its frontmatter and body.
// Frontmatter strict YAML rejects is read leniently instead.
func parseSkillFrontmatter(raw []byte) (map[string]any, string, error) {
	text := string(raw)
	first, rest, ok := strings.Cut(text, "\n")
	if !ok || strings.TrimSuffix(first, "\r") != "---" {
		return nil, text, nil
	}
	remaining := rest
	for remaining != "" {
		line, next, _ := strings.Cut(remaining, "\n")
		if strings.TrimSuffix(line, "\r") == "---" {
			front := rest[:len(rest)-len(remaining)]
			var meta map[string]any
			if err := yaml.Unmarshal([]byte(front), &meta); err != nil {
				meta = lenientFrontmatter(front)
				if meta == nil {
					return nil, "", fmt.Errorf("frontmatter: %w", err)
				}
			}
			return meta, next, nil
		}
		remaining = next
	}
	return nil, "", fmt.Errorf("unterminated skill frontmatter")
}

// lenientFrontmatter reads name and description from frontmatter strict YAML
// rejects (an unquoted ": " in a description, say), each top-level line
// split at its first ": ". Nil when it has neither.
func lenientFrontmatter(front string) map[string]any {
	meta := map[string]any{}
	for _, line := range strings.Split(front, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
			continue
		}
		key, value, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		switch key {
		case "name", "description":
			value = strings.TrimSpace(value)
			if len(value) >= 2 && (value[0] == '"' && value[len(value)-1] == '"' || value[0] == '\'' && value[len(value)-1] == '\'') {
				value = value[1 : len(value)-1]
			}
			meta[key] = value
		}
	}
	if len(meta) == 0 {
		return nil
	}
	return meta
}

// CheckSkills reports the skills of dir that would be skipped (for nanite
// validate): what listSkills leaves out, and why.
func CheckSkills(dir string) ([]SkippedSkill, error) {
	_, skipped, err := listSkills(dir)
	return skipped, err
}
