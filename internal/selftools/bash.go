package selftools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/hollis-labs/nanite/internal/limits"
	"github.com/hollis-labs/nanite/internal/shell"
	"github.com/hollis-labs/nanite/internal/tools"
)

type BashInput struct {
	Command        string `json:"command"`
	TimeoutSeconds *int   `json:"timeout_seconds"`
}

// BashLimits are the bash tool's timeouts: Default when a call gives no
// timeout_seconds, and the most it may ask for. Both are whole seconds.
type BashLimits struct{ Default, Max time.Duration }

// OrDefaults fills zero fields with limits.DefaultBashTimeout and
// limits.DefaultBashMaxTimeout.
func (l BashLimits) OrDefaults() BashLimits {
	if l.Default <= 0 {
		l.Default = limits.DefaultBashTimeout
	}
	if l.Max <= 0 {
		l.Max = limits.DefaultBashMaxTimeout
	}
	return l
}

func (l BashLimits) seconds() (def, most int) {
	l = l.OrDefaults()
	return int(l.Default / time.Second), int(l.Max / time.Second)
}

// ParseBash checks shell arguments and the hard denylist before authorization.
func ParseBash(raw json.RawMessage, lim BashLimits) (BashInput, error) {
	var input BashInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return BashInput{}, fmt.Errorf("invalid bash arguments: %w", err)
	}
	if strings.TrimSpace(input.Command) == "" {
		return BashInput{}, fmt.Errorf("bash command required")
	}
	if blocked, reason := shell.CheckDenylist(input.Command); blocked {
		return BashInput{}, fmt.Errorf("%s", reason)
	}
	if _, most := lim.seconds(); input.TimeoutSeconds != nil && (*input.TimeoutSeconds < 1 || *input.TimeoutSeconds > most) {
		return BashInput{}, fmt.Errorf("timeout_seconds must be between 1 and %d", most)
	}
	return input, nil
}

// BashSchema is the input schema of bash and background_start under lim.
func BashSchema(lim BashLimits) json.RawMessage {
	def, most := lim.seconds()
	return json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{"command":{"type":"string"},"timeout_seconds":{"type":"integer","minimum":1,"maximum":%d,"default":%d}},"required":["command"],"additionalProperties":false}`, most, def))
}

func (input BashInput) ShellCommand(dir string, env map[string]string, lim BashLimits) shell.Command {
	seconds, _ := lim.seconds()
	if input.TimeoutSeconds != nil {
		seconds = *input.TimeoutSeconds
	}
	return shell.Command{Script: input.Command, Dir: dir, Env: env, Timeout: time.Duration(seconds) * time.Second}
}

func Bash(runner shell.Runner, dir string, env map[string]string, lim BashLimits) tools.Tool {
	return tools.Tool{Name: "bash", Description: "Run a Bash command from the workspace root with the current user's privileges.",
		InputSchema: BashSchema(lim),
		Destructive: true,
		Handler: func(ctx context.Context, call tools.Call) (tools.Result, error) {
			input, err := ParseBash(call.Input, lim)
			if err != nil {
				return tools.Result{}, err
			}
			result, err := runner.Run(ctx, input.ShellCommand(dir, env, lim))
			text := result.Output
			if err != nil {
				return tools.Result{Text: fmt.Sprintf("%s\nBash: %v", text, err), IsError: true}, nil
			}
			if result.ExitCode != 0 {
				return tools.Result{Text: fmt.Sprintf("%s\nBash exited with status %d", text, result.ExitCode), IsError: true}, nil
			}
			return tools.Result{Text: text}, nil
		},
	}
}
