package hookengine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"

	hooks "github.com/hollis-labs/libs/harness/core/interception/hooks"
	"github.com/hollis-labs/libs/harness/core/interception/hooks/cmdhook"
)

// Set is an agent's resolved hooks. A nil Set has none.
type Set struct {
	hooks []hooks.Hook
	cwd   string
	// Logger hears of each hook that failed; Scrub redacts what is logged.
	Logger *slog.Logger
	Scrub  func(string) string
}

// New is the set of resolved hooks (see Resolve), which must all be valid
// command hooks. cwd is the directory hooks run in and report as cwd. A hook
// with no timeout (zero) gets defaultTimeout, or DefaultTimeout when that is
// not positive.
func New(resolved []hooks.Hook, cwd string, defaultTimeout time.Duration) (*Set, error) {
	if defaultTimeout <= 0 {
		defaultTimeout = DefaultTimeout
	}
	resolved = append([]hooks.Hook(nil), resolved...)
	for i := range resolved {
		resolved[i] = withTimeout(resolved[i], defaultTimeout)
		h := resolved[i]
		if err := h.Validate(); err != nil {
			return nil, err
		}
		if h.Kind != hooks.KindCommand {
			return nil, fmt.Errorf("hooks: hook %s: kind %q is not supported; Nanite runs only command hooks", h.Name, h.Kind)
		}
		if h.Async {
			return nil, fmt.Errorf("hooks: hook %s: async hooks are not supported", h.Name)
		}
	}
	return &Set{hooks: resolved, cwd: cwd}, nil
}

// Configured reports whether the set has any hook: the hook layer runs, and
// a turn's trace lists the hooks it ran (none is []).
func (s *Set) Configured() bool { return s != nil && len(s.hooks) > 0 }

// Has reports whether any hook listens for event.
func (s *Set) Has(event hooks.Event) bool {
	if s == nil {
		return false
	}
	for _, h := range s.hooks {
		if h.Event == event {
			return true
		}
	}
	return false
}

// Cwd is the directory hooks run in.
func (s *Set) Cwd() string {
	if s == nil {
		return ""
	}
	return s.cwd
}

// Result is one hook's run: its output, or the error the runner reported
// (before the failure mode was applied).
type Result struct {
	Hook   hooks.Hook
	Output hooks.Output
	Err    error
}

// Outcome is every matching hook's answer to one event, folded together.
type Outcome struct {
	// Decision is the strongest decision given: deny over ask over allow.
	// Empty when no hook decided.
	Decision hooks.Decision
	// Reason is the reason given with that decision; several hooks'
	// reasons at the same strength are joined.
	Reason string
	// AdditionalContext joins each hook's context, each cut to its limit.
	AdditionalContext string
	// UpdatedInput is the last replacement input given (PreToolUse only).
	UpdatedInput map[string]any
	// Stop is set when a hook answered continue: false; StopReason says why.
	Stop       bool
	StopReason string
	// SystemMessages are the hooks' messages for the person, in order.
	SystemMessages []string
	// Ran names the hooks that ran, as "event/name", in order.
	Ran []string
	// Results are the hooks' own answers, in order.
	Results []Result
}

// rank orders decisions: deny over ask over allow over none.
func rank(d hooks.Decision) int {
	switch d {
	case hooks.DecisionDeny:
		return 3
	case hooks.DecisionAsk:
		return 2
	case hooks.DecisionAllow:
		return 1
	}
	return 0
}

// subjectEvents match their matcher against a subject: the tool name for
// the tool events, else what Claude matches for that event (the source of a
// session start, the reason it ended, the compaction trigger, the subagent
// type). Other events ignore the matcher, as in Claude.
var subjectEvents = map[hooks.Event]bool{
	hooks.EventPreToolUse: true, hooks.EventPostToolUse: true, hooks.EventPermissionRequest: true,
	hooks.EventSessionStart: true, hooks.EventSessionEnd: true, hooks.EventPreCompact: true, hooks.EventPostCompact: true,
	hooks.EventSubagentStart: true, hooks.EventSubagentStop: true,
}

// Fire runs every hook for event whose matcher matches subject, in the order
// they were configured, one at a time, with input (one of the contract's
// *Input values) as JSON on stdin.
//
// A hook that fails (any exit other than 0 or 2, a timeout, output that is
// not a valid answer) is ignored when it fails open; one that fails closed
// counts as a deny. The first deny ends the run: later hooks are not run. On
// PreToolUse a hook's updatedInput is what the next hook sees.
func (s *Set) Fire(ctx context.Context, event hooks.Event, subject string, input any) Outcome {
	return s.FireForModel(ctx, event, subject, input, "", "")
}

// FireForModel passes the selected route in the command environment,
// preserving the exact Claude-compatible JSON consumed by policy hooks.
func (s *Set) FireForModel(ctx context.Context, event hooks.Event, subject string, input any, provider, model string) Outcome {
	var out Outcome
	if s == nil {
		return out
	}
	for _, h := range s.hooks {
		if h.Event != event || (subjectEvents[event] && !hooks.MatchesTool(h.Matcher, subject)) {
			continue
		}
		res, err := s.run(ctx, h, input, provider, model)
		out.Ran = append(out.Ran, string(event)+"/"+h.Name)
		out.Results = append(out.Results, Result{Hook: h, Output: res, Err: err})
		if err != nil {
			s.warn(ctx, h, err)
			if h.OnError != hooks.OnErrorClosed {
				continue
			}
			res = hooks.Output{Decision: hooks.DecisionDeny, Reason: s.scrub(fmt.Sprintf("hook %s failed and fails closed: %v", h.Name, err))}
		}
		out.merge(h, res)
		if res.Decision == hooks.DecisionDeny {
			break
		}
		if p, ok := input.(hooks.PreToolUseInput); ok && res.UpdatedInput != nil {
			p.ToolInput = res.UpdatedInput
			input = p
		}
	}
	return out
}

func (o *Outcome) merge(h hooks.Hook, res hooks.Output) {
	switch r := rank(res.Decision); {
	case r > rank(o.Decision):
		o.Decision, o.Reason = res.Decision, res.Reason
	case r > 0 && r == rank(o.Decision) && res.Reason != "":
		o.Reason = strings.TrimPrefix(o.Reason+"; "+res.Reason, "; ")
	}
	if c := hooks.TruncateContext(res.AdditionalContext, h.AdditionalContextLimit); c != "" {
		o.AdditionalContext = strings.TrimPrefix(o.AdditionalContext+"\n"+c, "\n")
	}
	if res.UpdatedInput != nil {
		o.UpdatedInput = res.UpdatedInput
	}
	if res.Continue != nil && !*res.Continue {
		o.Stop = true
		if res.StopReason != "" {
			o.StopReason = strings.TrimPrefix(o.StopReason+"; "+res.StopReason, "; ")
		}
	}
	if res.SystemMessage != "" {
		o.SystemMessages = append(o.SystemMessages, res.SystemMessage)
	}
}

// run runs one hook with cmdhook.Runner, then reads its stdout with the
// normaliser, which also takes Claude's native answers (cmdhook decodes the
// flat contract shape only). Exit codes, timeouts and exit 2 are cmdhook's.
func (s *Set) run(ctx context.Context, h hooks.Hook, input any, provider, model string) (hooks.Output, error) {
	var cmd *exec.Cmd
	runner := cmdhook.Runner{Start: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		cmd = exec.CommandContext(ctx, name, args...) // #nosec G204 -- a hook the person configured, run as they asked.
		cmd.Env = append(os.Environ(), "NANITE_HOOK_MODEL="+model, "NANITE_HOOK_PROVIDER="+provider)
		if s.cwd != "" {
			cmd.Dir = s.cwd
			cmd.Env = append(cmd.Env, "NANITE_PROJECT_DIR="+s.cwd, "CLAUDE_PROJECT_DIR="+s.cwd)
		}
		return cmd
	}}
	out, err := runner.Run(ctx, h, input)
	if cmd == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 0 ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return out, err
	}
	stdout, ok := cmd.Stdout.(*bytes.Buffer)
	if !ok {
		return out, err
	}
	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return hooks.Output{}, nil
	}
	return normalise(h.Event, h.Name, raw)
}

func (s *Set) warn(ctx context.Context, h hooks.Hook, err error) {
	if s.Logger == nil {
		return
	}
	s.Logger.WarnContext(ctx, "nanite: hook failed", "event", string(h.Event), "hook", h.Name, "on_error", string(h.OnError), "error", s.scrub(err.Error()))
}

func (s *Set) scrub(v string) string {
	if s.Scrub == nil {
		return v
	}
	return s.Scrub(v)
}
