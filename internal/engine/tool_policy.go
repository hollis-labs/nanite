package engine

import (
	"context"
	"fmt"

	"github.com/hollis-labs/nanite/internal/toolpolicy"
)

type toolPolicyKey struct{}

// childAdmission is only issued by the engine while starting a freshly created
// child. A caller's ordinary TurnContext cannot replace a missing spawn record.
type childAdmissionKey struct{}
type childAdmission struct {
	id     string
	policy toolpolicy.Policy
}

func policyFrom(ctx context.Context) toolpolicy.Policy {
	p, _ := ctx.Value(toolPolicyKey{}).(*toolpolicy.Policy)
	if p == nil {
		return toolpolicy.Policy{}
	}
	return *p
}
func prepareToolPolicy(ctx context.Context, in *Input) (context.Context, error) {
	inherited, _ := ctx.Value(toolPolicyKey{}).(*toolpolicy.Policy)
	p := toolpolicy.Policy{}
	if inherited != nil {
		p = inherited.Copy()
	}
	if in.Tools != nil {
		if err := in.Tools.Validate(); err != nil {
			return ctx, err
		}
		p = in.Tools.Copy()
		if inherited != nil {
			p = toolpolicy.Intersect(*inherited, p)
		}
	}
	in.Tools = &p
	return context.WithValue(ctx, toolPolicyKey{}, &p), nil
}

// childToolPolicy resolves a child's own immutable boundary for both model
// turns and host-recorded exchanges. A later ancestor policy is not evidence
// of the original spawn boundary.
func (e *Engine) childToolPolicy(ctx context.Context, id string) (toolpolicy.Policy, error) {
	raw, version, err := e.cfg.Store.LastToolPolicy(ctx, id)
	if err != nil {
		return toolpolicy.Policy{}, err
	}
	if version != 0 || len(raw) > 0 {
		return toolpolicy.Decode(raw, version)
	}
	if admission, ok := ctx.Value(childAdmissionKey{}).(childAdmission); ok && admission.id == id {
		return admission.policy.Copy(), nil
	}
	history, err := e.cfg.Store.History(ctx, id)
	if err != nil {
		return toolpolicy.Policy{}, err
	}
	if len(history) == 0 {
		return toolpolicy.Policy{}, fmt.Errorf("%w: child never reached admission; start a new subtask", toolpolicy.ErrUnreadable)
	}
	// A genuine legacy child's history predates policy persistence.
	return toolpolicy.Policy{}, nil
}

// ToolPolicyFromContext returns a detached admitted policy for host persistence.
func ToolPolicyFromContext(ctx context.Context) *toolpolicy.Policy {
	p, _ := ctx.Value(toolPolicyKey{}).(*toolpolicy.Policy)
	if p == nil {
		return nil
	}
	snapshot := p.Copy()
	return &snapshot
}
