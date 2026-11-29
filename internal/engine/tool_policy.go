package engine

import (
	"context"

	"github.com/hollis-labs/nanite/internal/toolpolicy"
)

type toolPolicyKey struct{}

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

// inheritedPolicy follows persisted ancestors for a child without a live context.
func (e *Engine) inheritedPolicy(ctx context.Context, id string) (toolpolicy.Policy, error) {
	for id != "" {
		raw, version, err := e.cfg.Store.LastToolPolicy(ctx, id)
		if err != nil {
			return toolpolicy.Policy{}, err
		}
		if version != 0 || len(raw) > 0 {
			return toolpolicy.Decode(raw, version)
		}
		info, err := e.cfg.Store.Conversation(ctx, id)
		if err != nil {
			return toolpolicy.Policy{}, err
		}
		id = info.ParentID
	}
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
