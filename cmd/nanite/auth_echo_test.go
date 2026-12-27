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

// Every source of a key reference goes through one formatter in auth
// status, text and JSON: the per-provider alias, NANITE_GATEWAY_KEY_REF, the
// configuration's nanite.gateway.key_ref and a providers.yaml key_ref. A
// valid reference shows its scheme and path; a pasted value never appears,
// and auth status reports an error that names the source.
func TestAuthStatusKeyRefSources(t *testing.T) {
	const marker = "PASTED-VALUE-MARKER-91c2"
	keyDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(keyDir, "seat.key")
	if err := os.WriteFile(keyPath, []byte("fixture-seat-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	valid := "file://" + keyPath
	for _, tc := range []struct {
		name, origin string
		set          func(t *testing.T, dir, ref string)
	}{
		{"alias", "NANITE_PROVIDER_KEY_REF_ANTHROPIC", func(t *testing.T, _, ref string) { t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", ref) }},
		{"gateway variable", "NANITE_GATEWAY_KEY_REF", func(t *testing.T, _, ref string) { t.Setenv("NANITE_GATEWAY_KEY_REF", ref) }},
		{"configuration", "nanite.gateway.key_ref", func(t *testing.T, _, ref string) {
			cfg := filepath.Join(t.TempDir(), "nanite.yaml")
			if err := os.WriteFile(cfg, []byte("nanite:\n  gateway:\n    key_ref: \""+ref+"\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("NANITE_CONFIG", cfg)
		}},
		{"providers.yaml", "key_ref of provider station-claude", func(t *testing.T, dir, ref string) {
			providers := "providers:\n  station-claude:\n    wire: anthropic\n    base_url: https://gw.example.test/api/llm-gateway\n    key_ref: \"" + ref + "\"\nuse:\n  chat: {provider: station-claude, model: anthropic-sonnet}\n"
			if err := os.WriteFile(filepath.Join(dir, "providers.yaml"), []byte(providers), 0o600); err != nil { // #nosec G703 -- the test's temporary agent directory.
				t.Fatal(err)
			}
		}},
	} {
		for _, asJSON := range []bool{false, true} {
			var args []string
			mode := "text"
			if asJSON {
				args, mode = []string{"--json"}, "json"
			}
			t.Run(tc.name+"/"+mode+"/valid", func(t *testing.T) {
				sealAuthEnv(t)
				dir := t.TempDir()
				if err := initAgent(dir); err != nil {
					t.Fatal(err)
				}
				tc.set(t, dir, valid)
				out, failed := authStatusRun(t, dir, args...)
				if failed || !strings.Contains(out, valid) {
					t.Errorf("a valid %s reference: failed %v, output:\n%s", tc.name, failed, out)
				}
			})
			t.Run(tc.name+"/"+mode+"/query", func(t *testing.T) {
				// A valid reference with a query and fragment: only the scheme
				// and path are shown, for file:// and op:// alike.
				sealAuthEnv(t)
				dir := t.TempDir()
				if err := initAgent(dir); err != nil {
					t.Fatal(err)
				}
				for _, ref := range []string{valid + "?x=" + marker + "#" + marker, "op://Fleet/gateway/item?x=" + marker} {
					tc.set(t, dir, ref)
					out, _ := authStatusRun(t, dir, args...)
					if strings.Contains(out, marker) {
						t.Fatalf("auth status shows a query or fragment of %s:\n%s", strings.SplitN(ref, "?", 2)[0], out)
					}
				}
			})
			t.Run(tc.name+"/"+mode+"/userinfo", func(t *testing.T) {
				// userinfo on file:// (whose remainder the parser keeps
				// whole) and op:// is never shown (review 34231).
				sealAuthEnv(t)
				dir := t.TempDir()
				if err := initAgent(dir); err != nil {
					t.Fatal(err)
				}
				userinfo := "someone" + ":" + marker + "@"
				for _, ref := range []string{"file://" + userinfo + keyPath, "file://" + userinfo + "fleet/gateway", "op://" + userinfo + "Fleet/gateway/item"} {
					tc.set(t, dir, ref)
					if out, _ := authStatusRun(t, dir, args...); strings.Contains(out, marker) {
						t.Fatalf("auth status shows userinfo:\n%s", out)
					}
				}
			})
			t.Run(tc.name+"/"+mode+"/pasted", func(t *testing.T) {
				sealAuthEnv(t)
				dir := t.TempDir()
				if err := initAgent(dir); err != nil {
					t.Fatal(err)
				}
				tc.set(t, dir, marker)
				out, failed := authStatusRun(t, dir, args...)
				if strings.Contains(out, marker) {
					t.Fatalf("auth status shows the value:\n%s", out)
				}
				if !strings.Contains(out, "<redacted: not a key reference>") || !strings.Contains(out, tc.origin) {
					t.Errorf("output does not redact and name %s:\n%s", tc.origin, out)
				}
				if asJSON {
					if !strings.Contains(out, `"loggedIn":false`) || !strings.Contains(out, `"error":`) {
						t.Errorf("JSON does not report the error:\n%s", out)
					}
				} else if !failed {
					t.Errorf("auth status succeeded with a pasted value:\n%s", out)
				}
			})
		}
	}
}

// authStatusRun is authStatusOutput, also reporting whether auth status
// returned an error.
func authStatusRun(t *testing.T, dir string, args ...string) (string, bool) {
	t.Helper()
	var errText string
	out := captureStdout(t, func() {
		if err := runArgs(t.Context(), append([]string{"-C", dir, "auth", "status"}, args...)); err != nil {
			errText = err.Error()
		}
	})
	return out + "\n" + errText, errText != ""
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
