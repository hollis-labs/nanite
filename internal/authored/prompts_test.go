package authored

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hollis-labs/libs/agent/agentdir"
	"github.com/hollis-labs/libs/mesh/core/agentdef"
	"github.com/hollis-labs/nanite/internal/limits"
)

func TestBasePromptsRefuseInvalidRulesAndFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "prompts"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.md"), []byte("hidden"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "prompts/small.md"), []byte("valid prompt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../secret.md", filepath.Join(dir, "prompts/link.md")); err != nil {
		t.Fatal(err)
	}
	snap := agentdir.Snapshot{Directory: dir}
	for _, data := range []any{
		nil,
		[]any{},
		[]any{map[string]any{"file": "secret.md"}},
		[]any{map[string]any{"file": "prompts/../secret.md"}},
		[]any{map[string]any{"file": "prompts/link.md"}},
		[]any{map[string]any{"file": "prompts/missing.md"}},
		[]any{map[string]any{"file": "prompts/small.md", "model": "["}},
		[]any{map[string]any{"file": "prompts/small.md", "unknown_field": "anything"}},
	} {
		snap.Definition.Extensions = map[string]agentdef.Extension{limits.ExtensionNamespace: {Version: "1", Data: map[string]any{"base_prompts": data}}}
		if _, err := LoadBasePrompts(snap); err == nil {
			t.Errorf("accepted %+v", data)
		}
	}
}
