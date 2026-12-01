package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Conduit (hollis-skunkworks/conduit) gates shell calls with `conduit hook
// claude`, a Claude Code PreToolUse hook. These fixtures hold, per case, the
// PreToolUse JSON Nanite sent (captured from this test) and Conduit's reply to
// exactly those bytes, recorded from conduit at 0bd97bd (main after PR #2,
// whose gateway code is unchanged since 7c938944), run offline:
//
//	HOME=/tmp/p5c/home /tmp/p5c/bin/conduit hook claude < <case>.input.json
//
// The recorded input is Nanite's JSON with cwd set to /tmp/p5c/work (the
// test's own cwd is a checkout path). The test checks that Nanite still sends
// the same JSON (the fields that vary per run, session_id and cwd, aside) and
// that it applies each reply: allow with no opinion leaves the call to
// Nanite's rules, deny stops it with Conduit's reason, and a rewrite runs
// Conduit's replacement command instead, with Conduit's note to the model.
//
// The deny case is `shred /dev/sdz`: Nanite's shell denylist (v2) allows it and
// Conduit's floor denies it (deny-device-write). A command both refuse, such as
// `curl ... | sh`, would be stopped before PreToolUse and never reach the hook.
//
// NANITE_CONDUIT_CAPTURE=<dir> writes the JSON Nanite sends to
// <dir>/<case>.input.json, to record new replies from; the hook then blocks
// every call, so no command runs.

type conduitCase struct {
	Command string          `json:"command"`
	Input   json.RawMessage `json:"input"`
	Reply   string          `json:"reply"`
	Exit    int             `json:"exit"`
}

var conduitRunID = regexp.MustCompile(`"(session_id|cwd)":"[^"]*"`)

func TestConduitHookReplies(t *testing.T) {
	for _, name := range []string{"allow", "deny", "rewrite"} {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "conduit", name+".json")) // #nosec G304 -- the test's fixtures
			if err != nil {
				t.Fatal(err)
			}
			var c conduitCase
			if err := json.Unmarshal(raw, &c); err != nil {
				t.Fatal(err)
			}
			work := t.TempDir()
			// The rewrite names conduit's binary; a stub stands in for it and
			// records what it was asked to run.
			stub := filepath.Join(work, "conduit-stub")
			ran := filepath.Join(work, "stub-args")
			if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+ran+"\n"), 0o700); err != nil { // #nosec G306 -- an executable hook script in the test's temp dir
				t.Fatal(err)
			}
			reply := strings.ReplaceAll(c.Reply, "/tmp/p5c/bin/conduit", stub)
			replyFile := filepath.Join(t.TempDir(), "reply")
			if err := os.WriteFile(replyFile, []byte(reply), 0o600); err != nil {
				t.Fatal(err)
			}
			captured := filepath.Join(t.TempDir(), "input.json")
			hook := hookScript(t, "cat > "+captured+"\ncat "+replyFile+"\nexit "+strconv.Itoa(c.Exit))
			capture := os.Getenv("NANITE_CONDUIT_CAPTURE")
			if capture != "" {
				// Capturing: the hook blocks every call, so nothing runs.
				hook = hookScript(t, "cat > "+captured+"\nexit 2")
			}
			args, _ := json.Marshal(map[string]string{"command": c.Command})
			dir, run := hookAgent(t, step{tool: "bash", args: string(args)}, step{text: "done"})
			// The rules allow Bash, so Conduit's answer is what decides.
			if out, err := runRoot(t, dir, "", "-p", "go", "--add-dir", work, "--settings", hookSettings(hook, "closed", `{"allow":["Bash"]}`)); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			sent, err := os.ReadFile(captured) // #nosec G304 -- the test's temp file
			if err != nil {
				t.Fatal(err)
			}
			if capture != "" {
				if err := os.WriteFile(filepath.Join(capture, name+".input.json"), sent, 0o600); err != nil { // #nosec G703 -- a directory the developer names to capture into
					t.Fatal(err)
				}
				return
			}
			norm := func(b []byte) string { return conduitRunID.ReplaceAllString(string(bytes.TrimSpace(b)), `"$1":"*"`) }
			if norm(sent) != norm(c.Input) {
				t.Fatalf("Nanite's PreToolUse JSON changed:\n sent %s\n  was %s", sent, c.Input)
			}
			bodies := run.all()
			switch name {
			case "allow":
				// No opinion: the rules allow it, and it runs.
				if strings.Contains(bodies, "denied by hook") || strings.Contains(bodies, "permission denied") || !strings.Contains(bodies, `hi\n`) {
					t.Fatalf("allow: %s", bodies)
				}
			case "deny":
				if !strings.Contains(bodies, "denied by hook: conduit:") {
					t.Fatalf("deny: %s", bodies)
				}
			case "rewrite":
				b, err := os.ReadFile(ran) // #nosec G304 -- the test's temp file
				if err != nil {
					t.Fatalf("the rewritten command did not run: %v\n%s", err, bodies)
				}
				if got := string(b); !strings.HasPrefix(got, "run\n--gateway\n--via\nclaude-code\n") || !strings.HasSuffix(got, c.Command+"\n") {
					t.Fatalf("the stub ran with %q", got)
				}
				if !strings.Contains(bodies, "conduit: elevated tier, runs confined in the workspace sandbox") {
					t.Fatalf("Conduit's additionalContext did not reach the model: %s", bodies)
				}
			}
		})
	}
}
