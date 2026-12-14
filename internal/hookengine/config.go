package hookengine

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	hooks "github.com/hollis-labs/libs/harness/core/interception/hooks"

	"github.com/hollis-labs/nanite/internal/limits"
)

// DefaultTimeout is a hook's timeout when its entry gives none and the agent
// sets no hook_timeout: Claude Code's default for command hooks.
const DefaultTimeout = limits.DefaultHookTimeout

// ContextLimit bounds each hook's additionalContext, in bytes (Claude Code
// caps hook output injected into the context at 10,000 characters).
const ContextLimit = 10000

// claudeEntry is one hook in Claude Code's settings:
//
//	{"hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "...", "timeout": 30}]}]}}
//
// onError is Nanite's key (Claude ignores keys it does not know): the
// contract requires every hook to say whether a failure lets the action
// through (open) or blocks it (closed), and gives no default.
type claudeEntry struct {
	Type    string   `json:"type"`
	Command string   `json:"command"`
	Timeout *float64 `json:"timeout"`
	OnError *string  `json:"onError"`
}

type claudeGroup struct {
	Matcher string            `json:"matcher"`
	Hooks   []json.RawMessage `json:"hooks"`
}

// Parse reads the hooks key of one settings file in Claude Code's format.
// source names the file in errors. A settings file without hooks gives none.
// unused lists event names Nanite does not fire (Claude Code has more), so
// the caller can say so; any other problem with an entry is an error naming
// source, event and index, and no hook of the file is used.
func Parse(raw []byte, source string) (out []hooks.Hook, unused []string, err error) {
	var top struct {
		Hooks json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, nil, fmt.Errorf("settings %s: %w", source, err)
	}
	if len(bytes.TrimSpace(top.Hooks)) == 0 || string(bytes.TrimSpace(top.Hooks)) == "null" {
		return nil, nil, nil
	}
	var events map[string][]claudeGroup
	if err := json.Unmarshal(top.Hooks, &events); err != nil {
		return nil, nil, fmt.Errorf("settings %s: hooks: %w", source, err)
	}
	names := make([]string, 0, len(events))
	for name := range events {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		event := hooks.Event(name)
		if !event.Valid() {
			unused = append(unused, name)
			continue
		}
		for g, group := range events[name] {
			for i, rawEntry := range group.Hooks {
				where := fmt.Sprintf("settings %s: hooks.%s[%d].hooks[%d]", source, name, g, i)
				var e claudeEntry
				if err := json.Unmarshal(rawEntry, &e); err != nil {
					return nil, nil, fmt.Errorf("%s: %w", where, err)
				}
				h, err := fromClaude(event, group.Matcher, e)
				if err != nil {
					return nil, nil, fmt.Errorf("%s: %w", where, err)
				}
				out = append(out, h)
			}
		}
	}
	return out, unused, nil
}

// fromClaude maps one Claude entry to a contract hook.
func fromClaude(event hooks.Event, matcher string, e claudeEntry) (hooks.Hook, error) {
	if e.Type != string(hooks.KindCommand) {
		if e.Type == "" {
			return hooks.Hook{}, fmt.Errorf(`"type" is required; Nanite runs only "command" hooks`)
		}
		return hooks.Hook{}, fmt.Errorf("type %q is not supported; Nanite runs only \"command\" hooks", e.Type)
	}
	if strings.TrimSpace(e.Command) == "" {
		return hooks.Hook{}, fmt.Errorf(`"command" is required`)
	}
	onError, err := failureMode(e.OnError)
	if err != nil {
		return hooks.Hook{}, err
	}
	// No timeout leaves zero: New fills it with the agent's hook_timeout.
	var timeout time.Duration
	if e.Timeout != nil {
		secs := *e.Timeout
		if secs <= 0 || math.IsNaN(secs) || secs > 24*3600 {
			return hooks.Hook{}, fmt.Errorf(`"timeout" must be a positive number of seconds, at most a day`)
		}
		timeout = time.Duration(secs * float64(time.Second))
	}
	return hooks.Hook{
		Name:                   Name(event, matcher, e.Command),
		Event:                  event,
		Kind:                   hooks.KindCommand,
		Matcher:                matcher,
		Command:                "/bin/sh",
		CommandArgs:            []string{"-c", e.Command},
		Timeout:                timeout,
		AdditionalContextLimit: ContextLimit,
		OnError:                onError,
	}, nil
}

// failureMode is a hook entry's onError. It is the one place the mapping
// lives: Claude's format has no such field and the contract has no default,
// so an entry without it is refused rather than run in a guessed mode.
func failureMode(v *string) (hooks.OnError, error) {
	if v == nil {
		return "", fmt.Errorf(`"onError" is required ("open" or "closed"): Claude's format has no failure mode and Nanite does not assume one`)
	}
	mode := hooks.OnError(*v)
	if !mode.Valid() {
		return "", fmt.Errorf(`"onError" is %q; want "open" or "closed"`, *v)
	}
	return mode, nil
}

// Name is a Claude-format hook's name, which Claude's config does not have:
// its matcher ("*" when empty) and a hash of its event, matcher and command,
// as "Bash#1a2b3c4d5e6f". The same command under the same event and matcher
// is the same hook in every layer, so the highest layer's definition (its
// timeout and onError) wins and it runs once; any other hook is distinct and
// runs alongside.
func Name(event hooks.Event, matcher, command string) string {
	sum := sha256.Sum256([]byte(string(event) + "\x00" + matcher + "\x00" + command))
	label := matcher
	if label == "" {
		label = "*"
	}
	return label + "#" + hex.EncodeToString(sum[:6])
}

// Resolve merges the hooks of the three layers, each given as the hooks of
// its settings files from least to most specific. Within a layer a hook a
// later file defines again replaces the earlier definition (the closest file
// wins, as for other settings); across layers hooks.Resolve applies managed >
// user > project by name. Every resolved hook is validated.
func Resolve(managed, user, project [][]hooks.Hook) ([]hooks.Hook, error) {
	resolved, err := hooks.Resolve(flatten(managed), flatten(user), flatten(project))
	if err != nil {
		return nil, err
	}
	for _, h := range resolved {
		if err := withTimeout(h, DefaultTimeout).Validate(); err != nil {
			return nil, err
		}
	}
	return resolved, nil
}

// flatten joins one layer's files, a later definition of a name replacing
// an earlier one in its place.
func flatten(files [][]hooks.Hook) []hooks.Hook {
	var out []hooks.Hook
	at := map[string]int{}
	for _, file := range files {
		for _, h := range file {
			if i, ok := at[h.Name]; ok {
				out[i] = h
				continue
			}
			at[h.Name] = len(out)
			out = append(out, h)
		}
	}
	return out
}

// withTimeout gives h the timeout d when its own is zero (its entry set none).
func withTimeout(h hooks.Hook, d time.Duration) hooks.Hook {
	if h.Timeout == 0 {
		h.Timeout = d
	}
	return h
}
