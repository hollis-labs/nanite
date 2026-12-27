package engine

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	hooks "github.com/hollis-labs/libs/harness/core/interception/hooks"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/hookengine"
	"github.com/hollis-labs/nanite/internal/permission"
	"github.com/hollis-labs/nanite/internal/selftools"
	"github.com/hollis-labs/nanite/internal/tools"
)

// Hooks: where each event fires (docs/hooks.md).
//
//   - SessionStart: a root conversation's first turn in this engine, before
//     the prompt; its context is added to that turn's message.
//   - UserPromptSubmit: every root turn a person or the host starts (not a
//     notice or a resumed turn), before the prompt is stored or sent; a deny
//     refuses the turn, context is added to the message.
//   - SubagentStart: a subtask's first turn; context is added after its goal.
//   - PreToolUse: each model tool call that passed validation, before the
//     permission check (tools.go).
//   - PermissionRequest: a call about to be put to the approval gate.
//   - PostToolUse: after the tool ran, before the result is stored; context
//     is appended to the result the model sees.
//   - PreCompact / PostCompact: around each compaction pass.
//   - Stop / SubagentStop: when the model ends a step without tool calls.
//   - SessionEnd: Engine.Close, for each session SessionStart opened.

// ErrHookBlocked reports a turn a hook refused: a UserPromptSubmit deny, or
// a session or subagent start hook that failed closed.
var ErrHookBlocked = errors.New("blocked by hook")

// hookLog collects the hooks a turn ran, for its trace record.
type hookLog struct {
	mu  sync.Mutex
	ran []string
}

func (l *hookLog) add(ran []string) {
	if l == nil || len(ran) == 0 {
		return
	}
	l.mu.Lock()
	l.ran = append(l.ran, ran...)
	l.mu.Unlock()
}

// list is the trace's hooks_run: nil when no hooks are configured, else the
// hooks that ran ([] for none).
func (e *Engine) hooksRun(l *hookLog) []string {
	if !e.cfg.Hooks.Configured() {
		return nil
	}
	out := []string{}
	if l != nil {
		l.mu.Lock()
		out = append(out, l.ran...)
		l.mu.Unlock()
	}
	return out
}

// hookInput is the common part of every event's input. The session is the
// root conversation.
func (x *execution) hookInput(event hooks.Event) hooks.CommonInput {
	return hooks.CommonInput{Event: event, SessionID: x.root.ID, Cwd: x.engine.cfg.Hooks.Cwd(), PermissionMode: hookengine.PermissionMode(x.permissionMode())}
}

// fireHook runs event's hooks and records them in the turn's trace.
func (x *execution) fireHook(ctx context.Context, event hooks.Event, subject string, input any) hookengine.Outcome {
	out := x.engine.cfg.Hooks.FireForModel(ctx, event, subject, input, x.manifest.Provider, x.manifest.Model)
	x.hooks.add(out.Ran)
	for _, m := range out.SystemMessages {
		x.engine.cfg.Logger.InfoContext(ctx, "nanite: hook message", "event", string(event), "message", x.engine.scrub.Text(m))
	}
	return out
}

// failedClosed is the reason of a hook in out that failed closed, if any.
func failedClosed(out hookengine.Outcome) (string, bool) {
	for _, r := range out.Results {
		if r.Err != nil && r.Hook.OnError == hooks.OnErrorClosed {
			return out.Reason, true
		}
	}
	return "", false
}

// startHooks fires the hooks that come before a new turn's message is
// stored: SessionStart and UserPromptSubmit for a root turn, SubagentStart
// for a subtask's first. It returns the context they add to the message.
func (x *execution) startHooks(ctx context.Context, text string, hasHistory bool) (string, error) {
	var notes []string
	if x.depth == 0 {
		if x.engine.openHookSession(x.info.ID, x.permissionMode()) {
			source := "startup"
			if hasHistory {
				source = "resume"
			}
			out := x.fireHook(ctx, hooks.EventSessionStart, source, hooks.SessionStartInput{CommonInput: x.hookInput(hooks.EventSessionStart), Source: source})
			if reason, ok := failedClosed(out); ok {
				return "", errors.Join(ErrHookBlocked, errors.New("SessionStart: "+reason))
			}
			notes = append(notes, out.AdditionalContext)
		}
		if x.source != SourceNotice {
			out := x.fireHook(ctx, hooks.EventUserPromptSubmit, "", hooks.UserPromptSubmitInput{CommonInput: x.hookInput(hooks.EventUserPromptSubmit), Prompt: text})
			if out.Decision == hooks.DecisionDeny {
				return "", errors.Join(ErrHookBlocked, errors.New("UserPromptSubmit: "+firstNonEmpty(out.Reason, "the prompt was refused")))
			}
			notes = append(notes, out.AdditionalContext)
		}
	} else if !hasHistory {
		out := x.fireHook(ctx, hooks.EventSubagentStart, x.variant.Name, hooks.SubagentStartInput{CommonInput: x.hookInput(hooks.EventSubagentStart), AgentID: x.info.ID, AgentType: x.variant.Name})
		if reason, ok := failedClosed(out); ok {
			return "", errors.Join(ErrHookBlocked, errors.New("SubagentStart: "+reason))
		}
		notes = append(notes, out.AdditionalContext)
	}
	return hookNote(strings.Join(notes, "\n")), nil
}

// hookNote labels context hooks added, for the model.
func hookNote(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	return "Context from hooks:\n" + text
}

// stopHooks fires Stop (SubagentStop in a subtask) as the model ends a step
// without tool calls. A hook answering continue: false with a stopReason
// keeps the turn going: the reason is added as a user message and the model
// is asked again. It reports whether to go on.
func (x *execution) stopHooks(ctx context.Context, last string) (bool, error) {
	event := hooks.EventStop
	var out hookengine.Outcome
	if x.depth == 0 {
		if !x.engine.cfg.Hooks.Has(event) {
			return false, nil
		}
		out = x.fireHook(ctx, event, "", hooks.StopInput{CommonInput: x.hookInput(event), StopHookActive: x.stopHookActive, LastAssistantMessage: last})
	} else {
		event = hooks.EventSubagentStop
		if !x.engine.cfg.Hooks.Has(event) {
			return false, nil
		}
		out = x.fireHook(ctx, event, x.variant.Name, hooks.SubagentStopInput{CommonInput: x.hookInput(event), AgentID: x.info.ID, AgentType: x.variant.Name,
			StopHookActive: x.stopHookActive, LastAssistantMessage: last})
	}
	if !out.Stop || strings.TrimSpace(out.StopReason) == "" {
		return false, nil
	}
	x.stopHookActive = true
	text := "A " + string(event) + " hook asks you to continue: " + x.engine.scrub.Text(out.StopReason)
	if err := x.message("user", []llmtypes.ContentBlock{{Type: "text", Text: text}}); err != nil {
		return false, err
	}
	return true, nil
}

// openHookSession marks a root conversation's session open, reporting
// whether this is its first turn here (so SessionStart fires).
func (e *Engine) openHookSession(id, mode string) bool {
	if !e.cfg.Hooks.Has(hooks.EventSessionStart) && !e.cfg.Hooks.Has(hooks.EventSessionEnd) {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.hookSessions[id]; ok {
		return false
	}
	if e.hookSessions == nil {
		e.hookSessions = map[string]string{}
	}
	e.hookSessions[id] = mode
	return true
}

// endHookSessions fires SessionEnd for every session this engine started.
func (e *Engine) endHookSessions() {
	e.mu.Lock()
	sessions := e.hookSessions
	e.hookSessions = nil
	e.mu.Unlock()
	if !e.cfg.Hooks.Has(hooks.EventSessionEnd) {
		return
	}
	ids := make([]string, 0, len(sessions))
	for id := range sessions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		in := hooks.SessionEndInput{CommonInput: hooks.CommonInput{Event: hooks.EventSessionEnd, SessionID: id, Cwd: e.cfg.Hooks.Cwd(),
			PermissionMode: hookengine.PermissionMode(sessions[id])}, Reason: "other"}
		_ = e.panics.Call("SessionEnd hook", func() error {
			e.cfg.Hooks.Fire(context.Background(), hooks.EventSessionEnd, "other", in)
			return nil
		})
	}
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// preToolUse fires PreToolUse for a call, with the tool's Claude name and
// input. Its UpdatedInput is in Claude's field names.
func (x *execution) preToolUse(ctx context.Context, call llmtypes.ToolUseBlock) hookengine.Outcome {
	if !x.engine.cfg.Hooks.Has(hooks.EventPreToolUse) {
		return hookengine.Outcome{}
	}
	name := hookengine.ClaudeName(call.Name)
	return x.fireHook(ctx, hooks.EventPreToolUse, name, hooks.PreToolUseInput{CommonInput: x.hookInput(hooks.EventPreToolUse),
		ToolName: name, ToolInput: hookengine.ClaudeInput(call.Name, call.Input), ToolUseID: call.ID})
}

// rewriteCall replaces a call's input with a hook's updatedInput, checked
// as the model's own input is. msg is set, and the call refused, when the
// new input is not valid for the tool.
func (x *execution) rewriteCall(ctx context.Context, t tools.Tool, call llmtypes.ToolUseBlock, updated map[string]any) (llmtypes.ToolUseBlock, json.RawMessage, string) {
	input := hookengine.NaniteInput(t.Name, updated)
	raw, err := json.Marshal(input)
	if err == nil {
		err = x.validators[t.Name].Validate(ctx, input)
	}
	if err == nil && (t.Name == "bash" || t.Name == "background_start") {
		_, err = selftools.ParseBash(raw, x.engine.bashLimits())
	}
	if err != nil {
		return call, raw, "denied: a hook replaced the input with one that is not valid for " + t.Name + ": " + x.engine.scrub.Text(err.Error())
	}
	x.engine.cfg.Logger.InfoContext(ctx, "nanite: a PreToolUse hook replaced a tool call's input", "tool", x.engine.scrub.Text(t.Name), "call", call.ID)
	call.Input = input
	return call, raw, ""
}

// permissionHooks fires PermissionRequest for a call about to be put to
// the approval gate. A deny refuses the call; an allow approves it, once,
// unless the ask came from a PreToolUse hook (which only a person or the
// host's gate may answer). answered reports that the gate is not asked.
func (x *execution) permissionHooks(ctx context.Context, t tools.Tool, call llmtypes.ToolUseBlock, reason string, hookAsk bool) (permission.PermissionDecision, bool) {
	if !x.engine.cfg.Hooks.Has(hooks.EventPermissionRequest) {
		return permission.PermissionDecision{}, false
	}
	name := hookengine.ClaudeName(t.Name)
	out := x.fireHook(ctx, hooks.EventPermissionRequest, name, hooks.PermissionRequestInput{CommonInput: x.hookInput(hooks.EventPermissionRequest),
		ToolName: name, ToolInput: hookengine.ClaudeInput(t.Name, call.Input), ToolUseID: call.ID, Reason: reason})
	switch out.Decision {
	case hooks.DecisionDeny:
		return permission.PermissionDecision{Reason: "denied by PermissionRequest hook: " + firstNonEmpty(out.Reason, "no reason given")}, true
	case hooks.DecisionAllow:
		if !hookAsk {
			return permission.PermissionDecision{Allow: true, Scope: permission.ScopeOnce, Reason: "allowed by PermissionRequest hook: " + firstNonEmpty(out.Reason, "no reason given")}, true
		}
	case hooks.DecisionAsk:
		// The gate is asked, as with no answer.
	}
	return permission.PermissionDecision{}, false
}

// postToolUse fires PostToolUse after a tool ran and returns what the hooks
// add to the result the model sees: their context, and the reason of a
// block (Claude's way of telling the model about the result).
func (x *execution) postToolUse(ctx context.Context, call llmtypes.ToolUseBlock, raw json.RawMessage, result string) string {
	if !x.engine.cfg.Hooks.Has(hooks.EventPostToolUse) {
		return ""
	}
	var input map[string]any
	_ = json.Unmarshal(raw, &input)
	name := hookengine.ClaudeName(call.Name)
	out := x.fireHook(ctx, hooks.EventPostToolUse, name, hooks.PostToolUseInput{CommonInput: x.hookInput(hooks.EventPostToolUse),
		ToolName: name, ToolInput: hookengine.ClaudeInput(call.Name, input), ToolResult: result, ToolUseID: call.ID})
	notes := out.AdditionalContext
	if notes != "" && !x.allowPostToolHint() {
		notes = ""
	}
	if out.Decision == hooks.DecisionDeny && out.Reason != "" {
		notes = strings.TrimPrefix(notes+"\n"+out.Reason, "\n")
	}
	return x.engine.scrub.Text(hookNote(notes))
}

// preCompact fires PreCompact; its context is added to the summary prompt.
func (x *execution) preCompact(ctx context.Context) string {
	if !x.engine.cfg.Hooks.Has(hooks.EventPreCompact) {
		return ""
	}
	out := x.fireHook(ctx, hooks.EventPreCompact, "auto", hooks.PreCompactInput{CommonInput: x.hookInput(hooks.EventPreCompact), Trigger: "auto"})
	return out.AdditionalContext
}

// postCompact fires PostCompact. Its context is added to the summary the
// turn goes on with, for the rest of the turn; without a summary it has
// nowhere to go and is logged.
func (x *execution) postCompact(ctx context.Context, summarized bool) {
	if !x.engine.cfg.Hooks.Has(hooks.EventPostCompact) {
		return
	}
	out := x.fireHook(ctx, hooks.EventPostCompact, "auto", hooks.PostCompactInput{CommonInput: x.hookInput(hooks.EventPostCompact), Trigger: "auto"})
	note := hookNote(out.AdditionalContext)
	if note == "" {
		return
	}
	if !summarized || len(x.messages) == 0 || x.messages[0].Content == "" {
		x.engine.cfg.Logger.InfoContext(ctx, "nanite: PostCompact hook context not used: the pass made no summary")
		return
	}
	x.messages[0].Content += "\n\n" + x.engine.scrub.Text(note)
}

// Several read-only tool calls may finish concurrently. Limit their extra
// context as a group, leaving the hook's actual decision and reason intact.
func (x *execution) allowPostToolHint() bool {
	x.hintMu.Lock()
	defer x.hintMu.Unlock()
	cfg := &x.engine.cfg
	if (cfg.PostToolHintCap > 0 && x.manifest.HintsAdded >= cfg.PostToolHintCap) ||
		(!x.lastHint.IsZero() && time.Since(x.lastHint) < cfg.PostToolHintCooldown) {
		x.manifest.HintsSuppressed++
		return false
	}
	x.lastHint = time.Now()
	x.manifest.HintsAdded++
	return true
}

// permissionMode is the mode the next tool decision uses: the root
// conversation's current choice, or the turn's authored mode.
func (x *execution) permissionMode() string {
	if x.modes != nil {
		return x.modes.Mode()
	}
	return x.mode
}
