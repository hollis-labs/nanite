package agent

import (
	"github.com/hollis-labs/libs/agent/agentdir"
	hooks "github.com/hollis-labs/libs/harness/core/interception/hooks"
	rules "github.com/hollis-labs/libs/security/policy/permission"
)

// MCPServer is one MCP server registration, in .mcp.json's shape (stdio command, or http/sse url).
type MCPServer = agentdir.MCPServer

// PermissionRule is one permission rule, as in permissions.yaml: a tool name or glob, an
// optional pattern on the tool's first string argument, and allow, ask or deny.
type PermissionRule = rules.Rule

// Hook is one hook, in the harness hooks contract's terms: the event it runs at, a tool
// matcher, the command, its timeout and its failure mode (open or closed; there is no
// default). Nanite runs command hooks only. See docs/hooks.md.
type Hook = hooks.Hook
