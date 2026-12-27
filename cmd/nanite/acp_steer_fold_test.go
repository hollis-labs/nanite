//go:build crashpoint

package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/hollis-labs/nanite/internal/crashpoint"
)

// Killed after the turn wrote the message that stores the steer (its record
// fsynced) and before the index committed it and cleared the pending input:
// the restart projects that record again, which does both. The steer is the
// turn's own, not recovered; it is sent once more only as history.
func TestACPSteerKilledAfterFold(t *testing.T) {
	gw, url := newHoldGateway(t)
	e, env := steerEnv(t, url)
	const steer = "steer two: after fold, before clear"

	p1 := startCrashProc(t, append(slices.Clone(env), crashpoint.Env+"="+crashpoint.FoldProjecting), &restartClient{})
	id := steerHeld(t, p1, gw, e.workspace, steer)
	gw.release() // the model answers; the turn stores the steer before its next request
	p1.waitLine(t, "crashpoint "+crashpoint.FoldProjecting)
	p1.kill()
	sent := len(gw.requests())
	for _, body := range gw.requests() {
		if strings.Contains(body, steer) {
			t.Fatalf("a model request before the kill carried the steer: %s", body)
		}
	}

	c2 := &restartClient{}
	p2 := startCrashProc(t, env, c2)
	folded := []userInput{{steerHoldPrompt, false}, {steer, false}}
	wantInputs(t, "load after the kill", load(t, p2, c2, id, e.workspace), folded)
	if n := len(gw.requests()); n != sent {
		t.Fatalf("loading started a turn: %d model requests, want %d", n, sent)
	}
	promptB(t, p2, gw, id, steer)
	wantInputs(t, "load after turn B", load(t, p2, c2, id, e.workspace), append(folded, userInput{steerTurnB, false}))
}
