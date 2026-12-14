package selftools

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBashPreflight(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`{"command":"shutdown"}`, "blocked by denylist"},
		{`{"command":"printf hi","timeout_seconds":3601}`, "between 1 and 3600"},
		{`{"command":"printf hi","timeout_seconds":0}`, "between 1 and 3600"},
		{`{"command":"printf hi","timeout_seconds":3600}`, ""},
		{`{"command":"printf hi"}`, ""},
	} {
		_, err := ParseBash([]byte(tc.raw), BashLimits{})
		if (tc.want == "" && err != nil) || (tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want))) {
			t.Errorf("%s: %v", tc.raw, err)
		}
	}
}

// The default and largest timeouts come from BashLimits, in the schema the
// model sees and in what a call may ask for.
func TestBashLimits(t *testing.T) {
	in, err := ParseBash([]byte(`{"command":"true"}`), BashLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if got := in.ShellCommand("/", nil, BashLimits{}).Timeout; got != 600*time.Second {
		t.Fatalf("default timeout %v, want 600s", got)
	}
	lim := BashLimits{Default: 90 * time.Second, Max: 120 * time.Second}
	if got := in.ShellCommand("/", nil, lim).Timeout; got != 90*time.Second {
		t.Fatalf("configured timeout %v", got)
	}
	if _, err := ParseBash([]byte(`{"command":"true","timeout_seconds":121}`), lim); err == nil || !strings.Contains(err.Error(), "between 1 and 120") {
		t.Fatalf("over the configured max: %v", err)
	}
	var schema struct {
		Properties struct {
			Timeout struct{ Maximum, Default int } `json:"timeout_seconds"`
		}
	}
	if err := json.Unmarshal(BashSchema(lim), &schema); err != nil || schema.Properties.Timeout.Maximum != 120 || schema.Properties.Timeout.Default != 90 {
		t.Fatalf("schema %+v, %v", schema, err)
	}
	if err := json.Unmarshal(BashSchema(BashLimits{}), &schema); err != nil || schema.Properties.Timeout.Maximum != 3600 || schema.Properties.Timeout.Default != 600 {
		t.Fatalf("default schema %+v, %v", schema, err)
	}
}
