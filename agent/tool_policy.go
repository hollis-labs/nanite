package agent

import (
	"context"

	"github.com/hollis-labs/nanite/internal/engine"
	"github.com/hollis-labs/nanite/internal/toolpolicy"
)

// ToolPolicy is a per-turn exact-name tool restriction. Nil Input.Tools inherits
// a descendant's policy; a new root defaults to unrestricted. Always copy before
// editing a policy already passed to a running turn.
type ToolPolicy = toolpolicy.Policy

// ErrToolPolicyUnreadable means recovery refused a corrupt policy snapshot.
var ErrToolPolicyUnreadable = toolpolicy.ErrUnreadable

// Capabilities reports runtime-enforced embedding features.
type Capabilities struct{ ToolPolicy bool }

// Capabilities reports support for per-turn offer filtering and call denial.
func (a *Agent) Capabilities() Capabilities { return Capabilities{ToolPolicy: true} }

// ToolPolicyFromContext returns a detached snapshot admitted by TurnContext,
// or nil when no policy has been admitted. It cannot mutate a running turn.
func ToolPolicyFromContext(ctx context.Context) *ToolPolicy { return engine.ToolPolicyFromContext(ctx) }
