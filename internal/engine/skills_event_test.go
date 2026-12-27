package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hollis-labs/nanite/internal/events"
	"github.com/hollis-labs/nanite/internal/provider/fake"
)

// A host skill that does not load is a SkillSkipped event of the turn
// (and so in the runtime event log), not only a log line (review 34234).
func TestSkippedSkillIsAnEvent(t *testing.T) {
	e, _, id := setupEngine(t, fake.New(fake.Text("ok")), "")
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bad"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad", "SKILL.md"), []byte("---\nname: bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.cfg.Overrides.SkillDirs = []string{dir}
	run, err := e.Send(t.Context(), id, Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	var skipped []events.SkillSkipped
	for ev := range run.Events() {
		if s, ok := ev.(events.SkillSkipped); ok {
			skipped = append(skipped, s)
		}
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 1 || skipped[0].File != filepath.Join(dir, "bad", "SKILL.md") || skipped[0].Reason == "" {
		t.Errorf("SkillSkipped events %+v", skipped)
	}
}
