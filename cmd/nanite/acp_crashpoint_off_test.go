//go:build !crashpoint

package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hollis-labs/nanite/internal/crashpoint"
)

// A build without the crashpoint tag (every release build) has no crash
// points: with NANITE_TEST_CRASHPOINT naming one, the process does not
// pause there. The steered turn stores its steer and ends as usual (CH1).
func TestCrashpointIgnoredByDefaultBuild(t *testing.T) {
	if crashpoint.Enabled {
		t.Fatal("a default build has crash points")
	}
	gw, url := newHoldGateway(t)
	e, env := steerEnv(t, url)
	const steer = "steer: no pause in a default build"
	c := &restartClient{}
	p := startCrashProc(t, append(slices.Clone(env), crashpoint.Env+"="+crashpoint.FoldProjecting), c)
	id := steerHeld(t, p, gw, e.workspace, steer)
	gw.release()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if n := len(gw.requests()); n >= 2 && strings.Contains(gw.requests()[n-1], steer) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case line := <-p.lines:
		if strings.Contains(line, "crashpoint") {
			t.Fatalf("a default build paused: %s", line)
		}
	default:
	}
	requests := gw.requests()
	if n := len(requests); n < 2 || !strings.Contains(requests[n-1], steer) {
		t.Fatalf("the turn did not send the steer after the fold (it paused?): %d requests", n)
	}
	p.exit()
	c2 := &restartClient{}
	p2 := startCrashProc(t, env, c2)
	got := load(t, p2, c2, id, e.workspace)
	want := []userInput{{steerHoldPrompt, false}, {steer, false}}
	if !slices.Equal(got, want) {
		t.Errorf("replay %+v, want %+v", got, want)
	}

}
