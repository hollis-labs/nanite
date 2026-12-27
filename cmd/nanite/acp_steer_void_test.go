//go:build crashpoint

package main

import (
	"slices"
	"strings"
	"testing"

	acp "github.com/hollis-labs/libs/agent/acp"
	"github.com/hollis-labs/nanite/internal/crashpoint"
)

// A steer whose record is fsynced but whose index projection then fails is
// answered promptRequired, and its record is voided, so it is never pending
// (review D9a, 34296): after a SIGKILL and a resume nothing is recovered,
// and the client's resend of it as a prompt reaches the model once.
func TestACPSteerProjectionFailureIsVoided(t *testing.T) {
	gw, url := newHoldGateway(t)
	e, env := steerEnv(t, url)
	const steer = "steer: its record failed to commit"

	p1 := startCrashProc(t, append(slices.Clone(env), crashpoint.Env+"="+crashpoint.PendingProjectionFails), &restartClient{})
	sess, err := p1.conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: e.workspace})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p1.conn.Conn().Send(acp.MethodSessionPrompt, acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock(steerHoldPrompt)}}); err != nil {
		t.Fatal(err)
	}
	waitRequests(t, gw, 1)
	resp, err := p1.conn.Steer(t.Context(), sess.SessionID, []acp.ContentBlock{acp.TextBlock(steer)})
	if err != nil || resp.Outcome != acp.SteeringPromptRequired {
		t.Fatalf("steer with its projection failing = %+v, %v; want promptRequired", resp, err)
	}
	p1.waitLine(t, "crashpoint "+crashpoint.PendingProjectionFails)
	p1.kill()

	c2 := &restartClient{}
	p2 := startCrashProc(t, env, c2)
	wantInputs(t, "load after the kill", load(t, p2, c2, sess.SessionID, e.workspace), []userInput{{steerHoldPrompt, false}})
	// The client sends the refused steer as a prompt, as promptRequired asks.
	before := len(gw.requests())
	if r, err := p2.conn.Prompt(t.Context(), acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock(steer)}}); err != nil || r.StopReason != acp.StopEndTurn {
		t.Fatalf("resend = %+v, %v", r, err)
	}
	sent := gw.requests()[before:]
	if len(sent) != 1 || strings.Count(sent[0], steer) != 1 {
		t.Fatalf("the resend's model requests %d, carrying the steer %d times; want 1 and once", len(sent), strings.Count(strings.Join(sent, ""), steer))
	}
	wantInputs(t, "load after the resend", load(t, p2, c2, sess.SessionID, e.workspace), []userInput{{steerHoldPrompt, false}, {steer, false}})
}
