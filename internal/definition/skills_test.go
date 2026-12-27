package definition

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// skillsFixture is a skills directory with one valid skill, one whose
// description strict YAML rejects (an unquoted ": ", which Claude Code
// accepts) and one that cannot be read as a skill at all.
func skillsFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{
		"valid":            "---\nname: valid\ndescription: A plain skill.\n---\nDo the plain thing.\n",
		"audio-production": "---\nname: audio-production\ndescription: Mixing: levels, EQ and mastering\n---\nMix it.\n",
		"garbage":          "---\nname: garbage\ndescription: never closed\n",
	} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "SKILL.md"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// One bad skill never fails its directory: the valid one loads, the one
// strict YAML rejects loads through the lenient read, and the unreadable one
// is skipped with its file and reason.
func TestListSkillsTolerant(t *testing.T) {
	dir := skillsFixture(t)
	refs, skipped, err := listSkills(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range refs {
		got[r.Name] = r.Description
	}
	if got["valid"] != "A plain skill." || got["audio-production"] != "Mixing: levels, EQ and mastering" || len(got) != 2 {
		t.Errorf("loaded %v", got)
	}
	if len(skipped) != 1 || !strings.HasSuffix(skipped[0].File, filepath.Join("garbage", "SKILL.md")) || !strings.Contains(skipped[0].Reason, "unterminated") {
		t.Errorf("skipped %+v", skipped)
	}
	if check, _ := CheckSkills(dir); len(check) != 1 {
		t.Errorf("CheckSkills %+v", check)
	}
	if refs, skipped, err := listSkills(filepath.Join(dir, "missing")); err != nil || refs != nil || skipped != nil {
		t.Errorf("a missing directory: %v %v %v", refs, skipped, err)
	}
}

// A global skills directory that cannot be read at all (a symlink loop) is
// skipped with a reason, not a failed definition load (review 34232).
func TestGlobalSkillsDirLoopIsSkipped(t *testing.T) {
	root := t.TempDir()
	loop := filepath.Join(root, "skills")
	if err := os.Symlink(loop, loop); err != nil {
		t.Skip("no symlinks here")
	}
	agent := t.TempDir()
	for name, text := range map[string]string{
		"agent.md":  "---\nschema_version: \"2\"\ndefinition_id: def:skills-test\nrevision: \"1\"\nname: skills-test\ndescription: Skills.\nbehavior:\n  purpose: Test.\nrequirements: {}\nharness_profile:\n  permissions:\n    profile: default\ncontinuity:\n  mode: durable\n---\nTest.\n",
		"host.yaml": "kind: embedded\nlifetime: application\napplication_id: skills-test\nruntime:\n  provider: anthropic\n  model: claude-test-model\n",
	} {
		if err := os.WriteFile(filepath.Join(agent, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	def, err := Load(agent, loop)
	if err != nil {
		t.Fatalf("a looping global skills directory failed the load: %v", err)
	}
	if len(def.SkippedSkills) != 1 || def.SkippedSkills[0].File != loop {
		t.Errorf("skipped %+v", def.SkippedSkills)
	}
}

// A SKILL.md that is not a regular file (a FIFO) is skipped without being
// opened, so it cannot block (review 34237).
func TestNonRegularSkillFileIsSkipped(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "fifo"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := mkfifo(filepath.Join(dir, "fifo", "SKILL.md")); err != nil {
		t.Skip("no FIFOs here: " + err.Error())
	}
	refs, skipped, err := listSkills(dir)
	if err != nil || len(refs) != 0 || len(skipped) != 1 || !strings.Contains(skipped[0].Reason, "not a regular file") {
		t.Errorf("refs %v skipped %+v err %v", refs, skipped, err)
	}
}
