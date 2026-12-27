package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hollis-labs/libs/security/secrets/secretstest"
)

func TestKeyRefEnvName(t *testing.T) {
	for provider, want := range map[string]string{
		"anthropic":  "NANITE_PROVIDER_KEY_REF_ANTHROPIC",
		"openai":     "NANITE_PROVIDER_KEY_REF_OPENAI",
		"my-gateway": "NANITE_PROVIDER_KEY_REF_MY_GATEWAY",
		"lab.v2":     "NANITE_PROVIDER_KEY_REF_LAB_V2",
	} {
		if got := KeyRefEnv(provider); got != want {
			t.Errorf("KeyRefEnv(%q) = %q, want %q", provider, got, want)
		}
	}
}

// keyFile writes a fixture key under a real (symlink-free) temp path and
// returns its file:// reference.
func keyFile(t *testing.T, name, value string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return "file://" + path
}

// NANITE_PROVIDER_KEY_REF_<PROVIDER> comes before the gateway reference and
// the keychain, for a built-in and a providers.yaml provider alike.
func TestKeyRefEnvComesFirst(t *testing.T) {
	secretstest.Install(t)
	envRef := keyFile(t, "env.key", "fixture-from-env-ref")
	gwRef := keyFile(t, "gateway.key", "fixture-from-gateway-ref")
	t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", envRef)
	key, st, err := ResolveKey(t.Context(), "anthropic", Gateway{KeyRef: gwRef}, nil)
	if err != nil || key != "fixture-from-env-ref" || st.Source != envRef || st.Tried[0] != envRef {
		t.Fatalf("ResolveKey = %q, %+v, %v", key, st, err)
	}
	has := func(_ context.Context, ref string) (bool, bool, error) {
		return strings.HasPrefix(ref, "file://"), true, nil
	}
	if st := KeyStatusFor(t.Context(), "anthropic", Gateway{KeyRef: gwRef}, has); st.Source != envRef {
		t.Errorf("KeyStatusFor source %q, want the env reference", st.Source)
	}
	// Unset: the gateway reference is used, as before.
	t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", "")
	if key, st, err := ResolveKey(t.Context(), "anthropic", Gateway{KeyRef: gwRef}, nil); err != nil || key != "fixture-from-gateway-ref" || st.Source != gwRef {
		t.Fatalf("without the env ref: %q, %+v, %v", key, st, err)
	}

	t.Setenv("NANITE_PROVIDER_KEY_REF_MY_GATEWAY", envRef)
	spec := Spec{Name: "my-gateway", KeyRef: gwRef}
	if got := spec.keyRefs(); len(got) != 2 || got[0] != envRef || got[1] != gwRef {
		t.Errorf("named provider refs %q", got)
	}
	if st := NamedKeyStatus(t.Context(), spec, has); st.Source != envRef {
		t.Errorf("NamedKeyStatus source %q", st.Source)
	}
}

// Not finding a key names the environment options (variables only), so a
// seat with a private HOME can be fixed from the error, and never shows a
// key that is in the environment.
func TestKeyNotFoundNamesEnvOptions(t *testing.T) {
	secretstest.Install(t)
	const envValue = "fixture-env-key-must-not-appear"
	t.Setenv("ANTHROPIC_API_KEY", envValue)
	t.Setenv("NANITE_PROVIDER_KEY_ENV", "")
	t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", "")
	_, _, err := ResolveKey(t.Context(), "anthropic", Gateway{}, nil)
	if err == nil {
		t.Fatal("found a key")
	}
	msg := err.Error()
	for _, want := range []string{"keychain://nanite/provider/anthropic", "NANITE_PROVIDER_KEY_REF_ANTHROPIC", "NANITE_GATEWAY_KEY_REF", "NANITE_PROVIDER_KEY_ENV=1", "ANTHROPIC_API_KEY", "nanite auth status"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not name %s", msg, want)
		}
	}
	if strings.Contains(msg, envValue) {
		t.Fatal("error shows the key")
	}
}
