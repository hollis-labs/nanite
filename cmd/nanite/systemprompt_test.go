package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hollis-labs/nanite/agent"
)

// putFile writes body to path (writeFile) and returns path.
func putFile(t *testing.T, path, body string) string {
	t.Helper()
	writeFile(t, path, body)
	return path
}

// The base prompt resolves --system-prompt[-file] over the nearest settings file's systemPrompt
// or systemPromptFile, over the built-in one (nil).
func TestSystemPromptPrecedence(t *testing.T) {
	root := t.TempDir()
	home := putFile(t, filepath.Join(root, "home", "settings.json"), `{"systemPrompt":"from home"}`)
	writeFile(t, filepath.Join(root, "project", ".nanite", "prompts", "base.md"), "from project file")
	project := putFile(t, filepath.Join(root, "project", ".nanite", "settings.json"), `{"systemPromptFile":"prompts/base.md"}`)
	flagFile := putFile(t, filepath.Join(root, "flag.md"), "from flag file")
	plain := putFile(t, filepath.Join(root, "plain.json"), `{"model":"m"}`)

	for _, tt := range []struct {
		name         string
		settings     []string
		flags        claudeFlags
		promptGiven  bool
		want, source string
		builtin      bool
	}{
		{name: "nothing set", settings: []string{plain}, builtin: true},
		{name: "home settings", settings: []string{home}, want: "from home", source: "settings " + home},
		{name: "nearer settings file wins", settings: []string{home, project},
			want: "from project file", source: "file " + filepath.Join(root, "project", ".nanite", "prompts", "base.md")},
		{name: "nearer file without the key keeps it", settings: []string{project, plain},
			want: "from project file", source: "file " + filepath.Join(root, "project", ".nanite", "prompts", "base.md")},
		{name: "flag file over settings", settings: []string{home, project}, flags: claudeFlags{systemPromptFile: flagFile},
			want: "from flag file", source: "file " + flagFile},
		{name: "flag text over settings", settings: []string{project}, flags: claudeFlags{systemPrompt: "from flag"}, promptGiven: true,
			want: "from flag", source: "--system-prompt"},
		{name: "empty flag means none", settings: []string{home}, promptGiven: true, source: "--system-prompt"},
		{name: "inline --settings", flags: claudeFlags{settings: `{"systemPrompt":""}`}, source: "settings (inline)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := tt.flags
			f.changed = func(name string) bool { return name == "system-prompt" && tt.promptGiven }
			var o agent.Options
			if _, _, err := f.apply(nil, t.TempDir(), io.Discard, &o, projectConfig{settings: tt.settings}); err != nil {
				t.Fatal(err)
			}
			if tt.builtin {
				if o.BasePrompt != nil {
					t.Fatalf("base prompt = %q, want the built-in one", *o.BasePrompt)
				}
				return
			}
			if o.BasePrompt == nil || *o.BasePrompt != tt.want || o.BasePromptSource != tt.source {
				t.Fatalf("base prompt = %v (%q), want %q (%q)", o.BasePrompt, o.BasePromptSource, tt.want, tt.source)
			}
		})
	}
}

func TestSystemPromptRefusals(t *testing.T) {
	root := t.TempDir()
	both := putFile(t, filepath.Join(root, "both.json"), `{"systemPrompt":"a","systemPromptFile":"b.md"}`)
	for name, tt := range map[string]struct {
		flags       claudeFlags
		settings    []string
		promptGiven bool
	}{
		"both flags":         {flags: claudeFlags{systemPromptFile: filepath.Join(root, "x.md")}, promptGiven: true},
		"both settings keys": {settings: []string{both}},
		"missing file":       {flags: claudeFlags{systemPromptFile: filepath.Join(root, "missing.md")}},
	} {
		t.Run(name, func(t *testing.T) {
			f := tt.flags
			f.changed = func(name string) bool { return name == "system-prompt" && tt.promptGiven }
			var o agent.Options
			if _, _, err := f.apply(nil, t.TempDir(), io.Discard, &o, projectConfig{settings: tt.settings}); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

// A -p run with --system-prompt-file sends the file as the base prompt and records which one
// in the event log.
func TestSystemPromptFileRun(t *testing.T) {
	dir := scriptedAgent(t, nil, step{text: "ok"})
	text := "You are a test base prompt."
	file := putFile(t, filepath.Join(t.TempDir(), "base.md"), text)
	events := filepath.Join(t.TempDir(), "events.jsonl")
	if _, err := runRoot(t, dir, "", "-p", "go", "--system-prompt-file", file, "--events", events); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(text))
	f, err := os.Open(events) // #nosec G304 -- the test's own temp file
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		var ev struct {
			Payload struct {
				Phase, Source, Digest string
			} `json:"payload"`
		}
		if json.Unmarshal(scanner.Bytes(), &ev) != nil || ev.Payload.Phase != "base_prompt" {
			continue
		}
		if ev.Payload.Source != "file "+file || ev.Payload.Digest != hex.EncodeToString(sum[:])[:12] {
			t.Fatalf("base_prompt event %s", scanner.Text())
		}
		return
	}
	raw, _ := os.ReadFile(events) // #nosec G304 -- the test's own temp file
	t.Fatalf("no base_prompt event in\n%s", strings.TrimSpace(string(raw)))
}
