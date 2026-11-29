package engine

import (
	"context"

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

// ToolPolicyFromContext returns a detached admitted policy for host persistence.
func ToolPolicyFromContext(ctx context.Context) *toolpolicy.Policy {
	p, _ := ctx.Value(toolPolicyKey{}).(*toolpolicy.Policy)
	if p == nil {
		return nil
	}
	snapshot := p.Copy()
	return &snapshot
}
