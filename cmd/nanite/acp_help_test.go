package main

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
)

// captureStdout runs f with os.Stdout redirected and returns what it wrote.
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		var b bytes.Buffer
		_, _ = io.Copy(&b, r)
		done <- b.String()
	}()
	f()
	os.Stdout = old
	_ = w.Close()
	return <-done
}

// nanite --help lists acp with the other commands (Cerberus read the list
// and concluded acp was missing), and acp --help still prints its usage.
func TestHelpListsACP(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	out := captureStdout(t, func() {
		if err := runArgs(t.Context(), []string{"--help"}); err != nil {
			t.Error(err)
		}
	})
	commands, _, _ := strings.Cut(out, "Flags:")
	if !strings.Contains(commands, "\n  acp ") {
		t.Errorf("acp is not under Available Commands:\n%s", out)
	}
	usage := captureStdout(t, func() {
		if err := runArgs(t.Context(), []string{"acp", "--help"}); err != nil {
			t.Error(err)
		}
	})
	if !strings.HasPrefix(usage, "usage: nanite acp [-C <agent-directory>]") {
		t.Errorf("acp --help = %q", usage)
	}
	if !configIndependent([]string{"acp"}) {
		t.Error("acp needs the CLI configuration")
	}
}
