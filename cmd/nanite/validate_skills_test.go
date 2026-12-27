package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan string)
	go func() {
		var b bytes.Buffer
		_, _ = io.Copy(&b, r)
		done <- b.String()
	}()
	f()
	os.Stderr = old
	_ = w.Close()
	return <-done
}

// nanite validate reports the skipped skills a session in this workspace
// would skip: each skills layer (.agents, .claude, .nanite) of the cwd and
// its ancestors, as workspace.FindProject finds them (review 34233).
func TestValidateReportsWorkspaceSkippedSkills(t *testing.T) {
	sealAuthEnv(t)
	home := os.Getenv("HOME")
	sub := filepath.Join(home, "proj", "sub")
	bad := map[string]string{
		filepath.Join(sub, ".agents", "skills", "bad-agents"):          "---\nname: bad-agents\n",
		filepath.Join(home, "proj", ".nanite", "skills", "bad-parent"): "---\nname: bad-parent\n",
	}
	for dir, text := range bad {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	agent := t.TempDir()
	if err := initAgent(agent); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	errOut := captureStderr(t, func() {
		_ = captureStdout(t, func() {
			if err := runArgs(t.Context(), []string{"validate", agent}); err != nil {
				t.Error(err)
			}
		})
	})
	for _, name := range []string{"bad-agents", "bad-parent"} {
		if !strings.Contains(errOut, filepath.Join(name, "SKILL.md")) {
			t.Errorf("validate does not report %s:\n%s", name, errOut)
		}
	}
}
