package mcpclient

import (
	"log/slog"
	"testing"
	"time"

	"github.com/hollis-labs/libs/security/redact"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLimitsDefaultsAndOverrides(t *testing.T) {
	c := New(t.TempDir(), nil, redact.NewScope(), slog.Default(), nil, Limits{})
	t.Cleanup(func() { _ = c.Close() })
	if c.limits != (Limits{CallTimeout: 300 * time.Second, ListTimeout: 30 * time.Second, MaxResponseBytes: 1 << 20}) {
		t.Fatalf("defaults %+v", c.limits)
	}
	set := Limits{CallTimeout: 20 * time.Minute, ListTimeout: 2 * time.Minute, MaxResponseBytes: 10}
	c2 := New(t.TempDir(), nil, redact.NewScope(), slog.Default(), nil, set)
	t.Cleanup(func() { _ = c2.Close() })
	if c2.limits != set {
		t.Fatalf("configured %+v", c2.limits)
	}
	// The response cap truncates a tool result.
	result, err := toolResult(&sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "0123456789abcdef"}}}, set.MaxResponseBytes)
	if err != nil || result.Text != "0123456789\n[MCP output truncated]" {
		t.Fatalf("%q, %v", result.Text, err)
	}
}
