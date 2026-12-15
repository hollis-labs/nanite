package engine

import (
	"os"
	"path/filepath"
	"testing"

	hooks "github.com/hollis-labs/libs/harness/core/interception/hooks"
	"github.com/hollis-labs/nanite/internal/provider/fake"
)

func TestNestedInstructionsRespectsPreToolUse(t *testing.T) {
	e, db, id := setupEngine(t, fake.New(callWith("read_file", map[string]any{"path": "pkg/file"}), fake.Text("done")), "")
	work := t.TempDir()
	e.cfg.WorkspaceRoots = []string{work}
	e.cfg.NestedInstructions = true
	if err := os.Mkdir(filepath.Join(work, "pkg"), 0700); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{"pkg/file": "source", "pkg/AGENTS.md": "blocked hint"} {
		if err := os.WriteFile(filepath.Join(work, path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e.cfg.Hooks = hookSet(t, map[hooks.Event]string{
		hooks.EventPreToolUse: `case "$(cat)" in *AGENTS.md*) printf '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny"}}';; esac`,
	})
	run, err := e.Send(t.Context(), id, Input{Text: "read"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}
	history, err := db.History(t.Context(), id)
	if err != nil || len(history) != 4 || history[2].Blocks[0].Content != "source" {
		t.Fatalf("read result = %+v, %v", history, err)
	}
}
