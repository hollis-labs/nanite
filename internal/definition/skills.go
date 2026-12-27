package definition

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/hollis-labs/libs/agent/agentdir"
)

// SkippedSkill is a skill in a skills directory that could not be loaded:
// its SKILL.md and why. A skipped skill never fails the session; the others
// in its directory load.
type SkippedSkill struct {
	File, Reason string
}

// listSkills reads the skills of dir (each a <name>/SKILL.md directory) with
// agentdir.ListSkillsTolerant: one bad skill never fails the rest. A
// frontmatter strict YAML rejects is read leniently for its name and
// description (as Claude Code reads it), and a skill that still cannot be
// read is skipped with the reason. dir may itself be a symlink (a host skills
// directory often is); the skill directories in it may not. A directory that
// does not exist has no skills.
func listSkills(dir string) ([]agentdir.SkillRef, []SkippedSkill, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	refs, skipped, err := agentdir.ListSkillsTolerant(resolved)
	if err != nil {
		return nil, nil, err
	}
	// Report and locate skills under the directory as named, not resolved.
	if resolved != dir {
		for i := range refs {
			refs[i].Dir = rebase(refs[i].Dir, resolved, dir)
			refs[i].File = rebase(refs[i].File, resolved, dir)
		}
	}
	return refs, skippedSkills(skipped, resolved, dir), nil
}

// skippedSkills converts agentdir's skipped skills, rebased from resolved to
// dir.
func skippedSkills(in []agentdir.SkippedSkill, resolved, dir string) []SkippedSkill {
	var out []SkippedSkill
	for _, s := range in {
		out = append(out, SkippedSkill{File: rebase(s.File, resolved, dir), Reason: s.Err.Error()})
	}
	return out
}

func rebase(path, from, to string) string {
	if from == to {
		return path
	}
	if rel, err := filepath.Rel(from, path); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.Join(to, rel)
	}
	return path
}

// LoadAgentDir loads an agent directory as agentdir.Load does, except that
// a bad skill in its skills/ is skipped (Snapshot.SkippedSkills) instead of
// failing the load, as for host skill directories. Every Nanite entry point
// loads an agent directory with it.
func LoadAgentDir(dir string) (agentdir.Snapshot, error) {
	return agentdir.LoadWith(dir, agentdir.LoadOptions{TolerantSkills: true})
}

// CheckSkills reports the skills of dir that would be skipped (for nanite
// validate): what listSkills leaves out, and why.
func CheckSkills(dir string) ([]SkippedSkill, error) {
	_, skipped, err := listSkills(dir)
	return skipped, err
}
