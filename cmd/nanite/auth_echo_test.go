package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// authStatusOutput runs `nanite auth status [--json]` in a sealed HOME and
// returns stdout and the error text.
func authStatusOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	var errText string
	out := captureStdout(t, func() {
		if err := runArgs(t.Context(), append([]string{"-C", dir, "auth", "status"}, args...)); err != nil {
			errText = err.Error()
		}
	})
	return out + "\n" + errText
}

func sealAuthEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("NANITE_CONFIG", "")
	t.Setenv("NANITE_PROVIDER_KEY_ENV", "")
	t.Setenv("NANITE_GATEWAY_URL", "")
	t.Setenv("NANITE_GATEWAY_KEY_REF", "")
	t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", "")
	t.Chdir(t.TempDir())
}

// A value pasted where a key reference belongs (the alias, the gateway
// variable or the configuration file) never appears in auth status, text
// or JSON; the output names the setting.
func TestAuthStatusNeverEchoesAValue(t *testing.T) {
	const marker = "PASTED-VALUE-MARKER-91c2"
	for _, tc := range []struct {
		name string
		set  func(t *testing.T)
	}{
		{"alias", func(t *testing.T) { t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", marker) }},
		{"gateway variable", func(t *testing.T) { t.Setenv("NANITE_GATEWAY_KEY_REF", marker) }},
		{"configuration", func(t *testing.T) {
			cfg := filepath.Join(t.TempDir(), "nanite.yaml")
			if err := os.WriteFile(cfg, []byte("nanite:\n  gateway:\n    key_ref: "+marker+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("NANITE_CONFIG", cfg)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sealAuthEnv(t)
			tc.set(t)
			dir := t.TempDir()
			if err := initAgent(dir); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{nil, {"--json"}} {
				out := authStatusOutput(t, dir, args...)
				if strings.Contains(out, marker) {
					t.Errorf("auth status %v shows the value:\n%s", args, out)
				}
				if !strings.Contains(out, "not a key reference") {
					t.Errorf("auth status %v does not name the invalid setting:\n%s", args, out)
				}
			}
		})
	}
}

// A providers.yaml provider with no key: the hint names its own options,
// not NANITE_GATEWAY_KEY_REF (which it never reads), even when that is set.
func TestAuthStatusNamedProviderHint(t *testing.T) {
	sealAuthEnv(t)
	dir := t.TempDir()
	if err := initAgent(dir); err != nil {
		t.Fatal(err)
	}
	providers := "providers:\n  station-claude:\n    wire: anthropic\n    base_url: https://gw.example.test/api/llm-gateway\n    key_ref: keychain://nanite/provider/station-claude-missing\nuse:\n  chat: {provider: station-claude, model: anthropic-sonnet}\n"
	if err := os.WriteFile(filepath.Join(dir, "providers.yaml"), []byte(providers), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NANITE_GATEWAY_KEY_REF", "file:///nonexistent/gateway.key")
	out := authStatusOutput(t, dir)
	if strings.Contains(out, "NANITE_GATEWAY_KEY_REF") {
		t.Errorf("named provider hint names NANITE_GATEWAY_KEY_REF:\n%s", out)
	}
	if !strings.Contains(out, "NANITE_PROVIDER_KEY_REF_STATION_CLAUDE") || !strings.Contains(out, "key_ref for provider station-claude") {
		t.Errorf("named provider hint:\n%s", out)
	}
}
