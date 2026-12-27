package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A conversation steered with Nanite 0.23.0 to 0.23.5 resumes and replays
// once (K1). Those versions stored a steer as a plain user message inside
// the running turn, with no pending record and no input ids, which the
// integrity check reported unsafe, so the next prompt (which closes the
// interrupted turn after a check) was refused. Process 1 runs a steered
// turn with this version and is killed after the steer is stored, while
// the next model request is out; the transcript is then rewritten to the
// 0.23.0 format (the pending record and nanite_inputs removed) and indexed
// afresh. Process 2 replays the steer once, runs the next prompt, which
// sends it once as history, and replays everything once.
func TestACPLegacySteerResumes(t *testing.T) {
	gw, url := newHoldGateway(t)
	const steer = "legacy steer: hang the next request"
	gw.hang = "hang the next request"
	e, env := steerEnv(t, url)

	p1 := startCrashProc(t, env, &restartClient{})
	id := steerHeld(t, p1, gw, e.workspace, steer)
	gw.release()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if n := len(gw.requests()); n >= 2 && strings.Contains(gw.requests()[n-1], steer) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := len(gw.requests()); n < 2 {
		t.Fatalf("the steer was never sent: %d requests", n)
	}
	p1.kill()
	toLegacyFormat(t, e.home)

	c2 := &restartClient{}
	p2 := startCrashProc(t, env, c2)
	inputs := []userInput{{steerHoldPrompt, false}, {steer, false}}
	wantInputs(t, "load of the 0.23.0-format conversation", load(t, p2, c2, id, e.workspace), inputs)
	promptB(t, p2, gw, id, steer)
	wantInputs(t, "load after turn B", load(t, p2, c2, id, e.workspace), append(inputs, userInput{steerTurnB, false}))
}

// toLegacyFormat rewrites every transcript under home as 0.23.0 to 0.23.5
// wrote it (no nanite.input.pending records, no nanite_inputs) and removes
// the index, which the next open rebuilds from the transcripts.
func toLegacyFormat(t *testing.T, home string) {
	t.Helper()
	var rewrote, dbs int
	err := filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasPrefix(d.Name(), "nanite.db") {
			dbs++
			return os.Remove(path)
		}
		if filepath.Ext(path) != ".jsonl" || !strings.Contains(path, string(filepath.Separator)+"transcripts"+string(filepath.Separator)) {
			return nil
		}
		raw, err := os.ReadFile(path) // #nosec G304 -- the test's own temporary Nanite home.
		if err != nil {
			return err
		}
		var out bytes.Buffer
		for _, line := range bytes.Split(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n")) {
			var rec map[string]any
			if err := json.Unmarshal(line, &rec); err != nil {
				return err
			}
			if rec["subtype"] == "nanite.input.pending" {
				rewrote++
				continue
			}
			if msg, ok := rec["message"].(map[string]any); ok {
				if _, ok := msg["nanite_inputs"]; ok {
					delete(msg, "nanite_inputs")
					rewrote++
				}
			}
			enc, err := json.Marshal(rec)
			if err != nil {
				return err
			}
			out.Write(enc)
			out.WriteByte('\n')
		}
		return os.WriteFile(path, out.Bytes(), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if rewrote != 2 || dbs == 0 {
		t.Fatalf("rewrote %d records (want the pending record and the steer's ids) and removed %d index files", rewrote, dbs)
	}

}
