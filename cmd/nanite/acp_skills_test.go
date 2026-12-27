package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/hollis-labs/libs/agent/acp"
)

// lockedBuffer is a bytes.Buffer safe for the process's stderr writer and
// the test's reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// The fleet's entry point (review G8): `nanite acp`, session/new in a
// workspace whose .claude/skills holds the unquoted-colon skill Cerberus hit
// and an unreadable one. session/new builds the model options, which load
// the definition with the workspace's skill directories; on 0.23.0 that
// load failed with -32603 "skills in …/.claude/skills: …/SKILL.md: yaml …".
// It must answer, and standard error must name the skipped skill.
func TestACPSessionNewWithBadWorkspaceSkills(t *testing.T) {
	e := newACPEnv(t)
	checkSessionNewSkipsBadSkills(t, e, filepath.Join(e.workspace, ".claude", "skills"))
}

// The agent's own skills/ (review L1): in workspace mode the agent directory
// is the Nanite home, whose skills/ agent.New loaded strictly
// (agentdir.Load), so one malformed SKILL.md failed session/new with
// -32603 "load agent: …". It is now listed as tolerantly as a host skills
// directory.
func TestACPSessionNewWithBadAgentHomeSkills(t *testing.T) {
	e := newACPEnv(t)
	checkSessionNewSkipsBadSkills(t, e, filepath.Join(e.home, "skills"))
}

// checkSessionNewSkipsBadSkills puts, in skills, the unquoted-colon skill
// Cerberus hit, an unreadable one and a valid one, then runs `nanite acp`'s
// session/new: it must answer, and standard error must name the skipped
// skill and not the colon one, which loads.
func checkSessionNewSkipsBadSkills(t *testing.T, e acpEnv, skills string) {
	t.Helper()
	for name, text := range map[string]string{
		"audio-production": "---\nname: audio-production\ndescription: Mixing: levels, EQ and mastering\n---\nMix it.\n",
		"garbage":          "---\nname: garbage\n",
		"valid":            "---\nname: valid\ndescription: A plain skill.\n---\nDo it.\n",
	} {
		if err := os.MkdirAll(filepath.Join(skills, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(skills, name, "SKILL.md"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(testNanite(t), "acp") // #nosec G204 -- this test binary, run as nanite.
	cmd.Env = append(append([]string(nil), e.env...), "PATH="+os.Getenv("PATH"))
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	p, err := acp.StartProcess(cmd)
	if err != nil {
		t.Fatal(err)
	}
	conn := acp.NewClientConn(p, &restartClient{}, acp.ConnOptions{})
	defer func() {
		_ = conn.Close()
		_ = p.Close()
		_ = p.Wait()
	}()
	if _, err := conn.Initialize(t.Context(), acp.InitializeRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: e.workspace}); err != nil {
		t.Fatalf("session/new with bad skills in %s: %v", skills, err)
	}
	want := filepath.Join("garbage", "SKILL.md")
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(stderr.String(), want) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if out := stderr.String(); !strings.Contains(out, "skill skipped") || !strings.Contains(out, want) {
		t.Errorf("stderr does not warn about the skipped skill:\n%s", out)
	}
	if strings.Contains(stderr.String(), filepath.Join("audio-production", "SKILL.md")) {
		t.Errorf("the unquoted-colon skill was skipped; it must load:\n%s", stderr.String())
	}
}
