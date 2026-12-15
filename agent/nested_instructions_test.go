package agent_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/libs/security/policy"
	"github.com/hollis-labs/nanite/agent"
	"github.com/hollis-labs/nanite/internal/provider/fake"
)

type hintPolicy struct{ decision policy.Effect }

func (p hintPolicy) Evaluate(_ context.Context, req policy.Request) (policy.Decision, error) {
	args, _ := req.Context["input"].(map[string]any)
	if path, _ := args["path"].(string); filepath.Base(path) == "AGENTS.md" {
		return policy.Decision{Effect: p.decision}, nil
	}
	return policy.Decision{Effect: policy.Allow}, nil
}

func TestNestedInstructions(t *testing.T) {
	for _, tt := range []struct {
		name     string
		enabled  bool
		decision policy.Effect
		want     int
	}{
		{"off", false, policy.Allow, 0},
		{"on", true, policy.Allow, 1},
		{"deny", true, policy.Deny, 0},
		{"ask", true, policy.Ask, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir, work, extra := t.TempDir(), t.TempDir(), t.TempDir()
			writeAgent(t, dir)
			for _, sub := range []string{"src", "links", "huge", "empty", "fifth"} {
				if err := os.Mkdir(filepath.Join(work, sub), 0700); err != nil {
					t.Fatal(err)
				}
			}
			put := func(path, body string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			put(filepath.Join(work, "src/AGENTS.md"), "nested guidance")
			put(filepath.Join(work, "huge/AGENTS.md"), strings.Repeat("x", 4097))
			put(filepath.Join(work, "fifth/AGENTS.md"), "forbidden")
			put(filepath.Join(work, "AGENTS.md"), "forbidden")
			put(filepath.Join(extra, "AGENTS.md"), "forbidden")
			if err := os.Symlink(filepath.Join(extra, "AGENTS.md"), filepath.Join(work, "links/AGENTS.md")); err != nil {
				t.Fatal(err)
			}
			var response fake.Response
			paths := []string{"root", filepath.Join(extra, "other"), "src/a", "src/b", "links/a", "huge/b", "empty/c", "fifth/d"}
			for i, path := range paths {
				actual := path
				if !filepath.IsAbs(actual) {
					actual = filepath.Join(work, path)
				}
				put(actual, "source")
				response.Events = append(response.Events, llmtypes.StreamEvent{Type: llmtypes.EventToolUse, ToolUse: &llmtypes.ToolUseBlock{
					ID: fmt.Sprint(i), Name: "read_file", Input: map[string]any{"path": path},
				}})
			}
			response.Events = append(response.Events, llmtypes.StreamEvent{Type: llmtypes.EventDone})
			a, err := agent.Open(t.Context(), agent.Options{
				Dir: dir, WorkDir: work, AddDirs: []string{extra}, Builtins: agent.AllBuiltins(), NestedInstructions: tt.enabled,
				GlobalSkillsDir: "-", Provider: fake.New(response, fake.Text("done")), PDP: hintPolicy{tt.decision}, Gate: agent.AllowGate,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = a.Close() })
			c, err := a.NewConversation(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			run, err := c.Send(t.Context(), agent.Input{Text: "read"})
			if err != nil {
				t.Fatal(err)
			}
			var hits, count int
			for e := range run.Events() {
				if _, asked := e.(agent.PermissionAsked); asked {
					t.Fatal("a hint asked for permission")
				}
				if f, ok := e.(agent.ToolCallFinished); ok {
					count++
					if f.IsError || !strings.HasPrefix(f.Result.Text, "source") || strings.Contains(f.Result.Text, "forbidden") || strings.Contains(f.Result.Text, "xxxxx") {
						t.Fatalf("bad result for %s: %.100s", f.CallID, f.Result.Text)
					}
					if strings.Contains(f.Result.Text, "nested guidance") {
						hits++
						if f.CallID != "2" || !strings.Contains(f.Result.Text, "Untrusted") {
							t.Fatalf("bad hint: %+v", f)
						}
					}
				}
			}
			if _, err := run.Wait(); err != nil {
				t.Fatal(err)
			}
			if count != len(paths) || hits != tt.want {
				t.Fatalf("got %d hints for %d reads, want %d for %d", hits, count, tt.want, len(paths))
			}
		})
	}
}
