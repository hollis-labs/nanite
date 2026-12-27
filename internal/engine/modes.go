package engine

import (
	"context"
	"sync"

	"github.com/hollis-labs/libs/security/policy"
	"github.com/hollis-labs/nanite/internal/permission"
)

// Permission modes, as permissions.yaml, host.yaml and agent.Options name
// them.
const (
	ModeDefault     = "default"
	ModeAcceptEdits = "accept-edits"
	ModePlan        = "plan"
	ModeYolo        = "yolo"
)

// Modes are the permission modes, in order.
var Modes = []string{ModeDefault, ModeAcceptEdits, ModePlan, ModeYolo}

// liveModes are root conversations' chosen permission modes as SetChoices
// last set them, so a running turn's next tool decision follows a change.
type liveModes struct {
	mu    sync.Mutex
	modes map[string]string
}

func (l *liveModes) set(conversation, mode string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.modes == nil {
		l.modes = map[string]string{}
	}
	l.modes[conversation] = mode
}

func (l *liveModes) get(conversation string) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	mode, ok := l.modes[conversation]
	return mode, ok
}

// modePDP is a turn's authored permission rules under its root
// conversation's current mode: each decision reads the mode, so a mode
// chosen during the turn applies from the next tool decision. The rules
// themselves, explicit denies first, hold in every mode (RulePDP).
type modePDP struct {
	engine   *Engine
	root     string // the conversation whose mode applies
	authored string // the mode with no conversation choice
	rules    []byte

	mu     sync.Mutex
	start  string // the root's choice when the turn began
	byMode map[string]*permission.RulePDP
}

func newModePDP(e *Engine, root, authored, chosen string, rules []byte, base *permission.RulePDP) *modePDP {
	m := &modePDP{engine: e, root: root, authored: authored, rules: rules, start: chosen, byMode: map[string]*permission.RulePDP{}}
	m.byMode[authored] = base
	return m
}

// mode is the mode the next decision uses.
func (m *modePDP) mode() string {
	chosen, ok := m.engine.modes.get(m.root)
	if !ok {
		chosen = m.start
	}
	if chosen == "" {
		return m.authored
	}
	return chosen
}

func (m *modePDP) current() (*permission.RulePDP, error) {
	mode := m.mode()
	m.mu.Lock()
	defer m.mu.Unlock()
	if p, ok := m.byMode[mode]; ok {
		return p, nil
	}
	p, err := permission.Rules(mode, m.rules)
	if err != nil {
		return nil, err
	}
	m.byMode[mode] = p
	return p, nil
}

// Evaluate decides with the current mode's rules; a mode whose rules do not
// build fails closed (a deny and the error, which the evaluator also denies).
func (m *modePDP) Evaluate(ctx context.Context, req policy.Request) (policy.Decision, error) {
	p, err := m.current()
	if err != nil {
		return policy.Decision{Effect: policy.Deny, Reason: "permission rules: " + err.Error()}, err
	}
	return p.Evaluate(ctx, req)
}

// Mode is the effective mode name.
func (m *modePDP) Mode() string {
	p, err := m.current()
	if err != nil {
		return m.mode()
	}
	return p.Mode()
}

// authoredMode is the permission mode of a definition with no conversation
// choice: the host's override or the authored one, defaulting to default.
func authoredMode(mode string, rules []byte) (string, error) {
	p, err := permission.Rules(mode, rules)
	if err != nil {
		return "", err
	}
	return p.Mode(), nil
}
