package permission

import (
	"log/slog"
	"testing"

	"github.com/hollis-labs/libs/security/policy"
)

func TestBashPermissionModes(t *testing.T) {
	for _, tc := range []struct {
		mode, rules string
		want        policy.Effect
	}{
		{"default", "", policy.Ask},
		{"accept-edits", "", policy.Ask},
		{"plan", "", policy.Deny},
		{"yolo", "", policy.Allow},
		{"default", "permissions:\n  rules:\n    - tool: bash\n      pattern: printf *\n      behavior: allow\n", policy.Allow},
	} {
		local, err := Rules(tc.mode, []byte(tc.rules))
		if err != nil {
			t.Fatal(err)
		}
		req := PermissionRequest{ID: "one", ConversationID: "test", Tool: "bash", Destructive: true}
		d, err := Evaluate(t.Context(), slog.Default(), nil, local, "urn:nanite:agent:test", "chat", req, map[string]any{"command": "printf test"}, nil)
		if err != nil || d.Effect != tc.want {
			t.Fatalf("mode %s decision = %+v, %v", tc.mode, d, err)
		}
	}
}

func TestToolPermissionModeMatrix(t *testing.T) {
	for _, mode := range []struct {
		name               string
		read, edit, danger policy.Effect
	}{
		{"default", policy.Allow, policy.Ask, policy.Ask},
		{"accept-edits", policy.Allow, policy.Allow, policy.Ask},
		{"plan", policy.Allow, policy.Deny, policy.Deny},
		{"yolo", policy.Allow, policy.Allow, policy.Allow},
	} {
		for _, tool := range []struct {
			name                  string
			readonly, destructive bool
			expected              policy.Effect
		}{
			{"read_file", true, false, mode.read},
			{"write_file", false, false, mode.edit},
			{"edit_file", false, false, mode.edit},
			{"bash", false, true, mode.danger},
		} {
			t.Run(mode.name+"/"+tool.name, func(t *testing.T) {
				local, err := Rules(mode.name, nil)
				if err != nil {
					t.Fatal(err)
				}
				req := PermissionRequest{ID: "one", ConversationID: "test", Tool: tool.name, ReadOnly: tool.readonly, Destructive: tool.destructive}
				got, err := Evaluate(t.Context(), slog.Default(), nil, local, "urn:nanite:agent:test", "chat", req, nil, nil)
				if err != nil || got.Effect != tool.expected {
					t.Fatalf("decision = %+v, %v; want %s", got, err, tool.expected)
				}
			})
		}
	}
}

func TestCommandPatterns(t *testing.T) {
	const src = `permissions:
  rules:
    - {tool: bash, pattern: "git log:*", behavior: allow}
    - {tool: bash, pattern: "echo *", behavior: allow}
    - {tool: bash, pattern: "git push * --force*", behavior: deny}
    - {tool: bash, pattern: "fetch * | run*", behavior: deny}
    - {tool: bash, pattern: "echo private*", behavior: ask}
    - {tool: bash, pattern: "go test ./...", behavior: allow}
    - {tool: read_file, pattern: "private/**", behavior: deny}
    - {tool: mcp__fixture__*, behavior: deny}
`
	for _, mode := range []string{"default", "plan", "yolo", "accept-edits"} {
		p, err := Rules(mode, []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		if p.Mode() != mode {
			t.Fatal(p.Mode())
		}
		verify := func(tool, cmd string, want policy.Effect) {
			t.Helper()
			req := PermissionRequest{ID: "test", ConversationID: "test", Tool: tool, ReadOnly: tool != "bash", Destructive: tool == "bash"}
			got, err := Evaluate(t.Context(), slog.Default(), nil, p, "urn:nanite:agent:test", "chat", req, map[string]any{"command": cmd, "path": "private/file"}, nil)
			if err != nil || got.Effect != want {
				t.Errorf("%s %s %q: %v %v, want %s", mode, tool, cmd, got, err, want)
			}
		}
		for _, cmd := range []string{"git push origin --force-with-lease", "echo ok && git push origin --force", "fetch file | run", "echo $(git push origin --force)", "echo ok; fetch file | run"} {
			verify("bash", cmd, policy.Deny)
		}
		verify("read_file", "", policy.Deny)
		verify("mcp__fixture__read", "", policy.Deny)
		for _, cmd := range []string{"git log", "git log --oneline", "git\tlog /tmp/path", "echo", "echo hi", "go test ./..."} {
			want := policy.Allow
			if mode == "plan" {
				want = policy.Deny
			}
			verify("bash", cmd, want)
		}
		for _, cmd := range []string{"unrelated git log", "git logout", "echo private", "git log && other", "echo $(other)", "echo hi > file", "go test ./... extra", "go test /xyz"} {
			want := policy.Ask
			if mode == "yolo" {
				want = policy.Allow
			}
			if mode == "plan" {
				want = policy.Deny
			}
			verify("bash", cmd, want)
		}
	}
}
