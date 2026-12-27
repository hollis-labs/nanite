package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hollis-labs/libs/security/secrets"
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
	if got := spec.keyRefs(); len(got) != 2 || got[0].ref != envRef || got[1].ref != gwRef {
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

func TestDisplayKeyRef(t *testing.T) {
	// #nosec G101 -- key references and marker strings, not credentials.
	for ref, want := range map[string]string{
		"file:///srv/seat/llm-gateway.key":         "file:///srv/seat/llm-gateway.key",
		"keychain://nanite/provider/anthropic":     "keychain://nanite/provider/anthropic",
		"env://SEAT_KEY_VARIABLE":                  "env://SEAT_KEY_VARIABLE",
		"op://Fleet/gateway/credential":            "op://Fleet/gateway/credential",
		"keychain://nanite/provider/x?q=MARKER-q1": "keychain://nanite/provider/x",
		"file:///srv/k.token#MARKER-f2":            "file:///srv/k.token",
		"PASTED-VALUE-MARKER-7f3a":                 RedactedKeyRef,
		"https://example.test/MARKER-u3":           RedactedKeyRef,
		"":                                         RedactedKeyRef,
	} {
		if got := DisplayKeyRef(ref); got != want {
			t.Errorf("DisplayKeyRef(%q) = %q, want %q", ref, got, want)
		}
	}
}

// A value that is not a key reference (a key pasted where its reference
// belongs) is never shown, never resolved and never used as a key, from any
// source: the environment alias, the gateway reference or a providers.yaml
// key_ref. Resolution fails with a diagnostic that names the source, even
// when a later source has a key.
func TestInvalidKeyRefNeverShown(t *testing.T) {
	secretstest.Install(t)
	const marker = "PASTED-VALUE-MARKER-7f3a"
	good := keyFile(t, "good.key", "fixture-value")
	has := func(_ context.Context, ref string) (bool, bool, error) {
		return strings.HasPrefix(ref, "file://"), true, nil
	}
	check := func(where string, texts ...string) {
		t.Helper()
		for _, s := range texts {
			if strings.Contains(s, marker) {
				t.Errorf("%s shows the value: %q", where, s)
			}
		}
	}
	for _, tc := range []struct {
		name, origin string
		alias        string
		gateway      Gateway
	}{
		{"alias", "NANITE_PROVIDER_KEY_REF_ANTHROPIC", marker, Gateway{KeyRef: good}},
		{"gateway", "gateway key reference", "", Gateway{KeyRef: marker}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", tc.alias)
			key, st, err := ResolveKey(t.Context(), "anthropic", tc.gateway, nil)
			if err == nil || key != "" || st.Found {
				t.Fatalf("a pasted value resolved or was passed over: %q %+v %v", key, st, err)
			}
			check("ResolveKey", append(st.Tried, st.Source, st.Error, err.Error())...)
			if !strings.Contains(err.Error(), tc.origin) || !strings.Contains(err.Error(), RedactedKeyRef) {
				t.Errorf("error does not name %s: %v", tc.origin, err)
			}
			ks := KeyStatusFor(t.Context(), "anthropic", tc.gateway, has)
			check("KeyStatusFor", append(ks.Tried, ks.Source, ks.Error)...)
			if ks.Found || !strings.Contains(ks.Error, tc.origin) {
				t.Errorf("status %+v", ks)
			}
		})
	}

	t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", "")
	t.Setenv("NANITE_PROVIDER_KEY_REF_MY_GATEWAY", "")
	ns := NamedKeyStatus(t.Context(), Spec{Name: "my-gateway", KeyRef: marker}, has)
	check("NamedKeyStatus", append(ns.Tried, ns.Source, ns.Error)...)
	if ns.Found || !strings.Contains(ns.Error, "key_ref of provider my-gateway") {
		t.Errorf("named status %+v", ns)
	}

	// A valid reference is shown as its scheme and path.
	t.Setenv("NANITE_PROVIDER_KEY_REF_ANTHROPIC", good)
	if _, st, err := ResolveKey(t.Context(), "anthropic", Gateway{}, nil); err != nil || st.Source != good || st.Tried[0] != good {
		t.Errorf("valid reference: %+v, %v", st, err)
	}
}

// A providers.yaml provider's missing-key help names only what it resolves.
func TestNamedKeyHelp(t *testing.T) {
	help := NamedKeyHelp("station-claude", "")
	if strings.Contains(help, "NANITE_GATEWAY_KEY_REF") || !strings.Contains(help, "NANITE_PROVIDER_KEY_REF_STATION_CLAUDE") || !strings.Contains(help, "key_ref") {
		t.Errorf("named help %q", help)
	}
}

// Userinfo is never shown, for any scheme, file:// included, where the
// parser keeps the whole remainder as the path (review 34231).
func TestDisplayKeyRefStripsUserinfoEveryScheme(t *testing.T) {
	const marker = "SYNTH-USERINFO-MARKER"
	userinfo := "someone" + ":" + marker + "@" // built here, not a literal credential URL
	for _, tc := range []struct{ ref, want string }{
		{"file://" + userinfo + "/srv/seat/k.key", "file:///srv/seat/k.key"},
		{"file://" + userinfo + "fleet/gateway", "file://fleet/gateway"},
		{"op://" + userinfo + "Fleet/gateway/item", "op://Fleet/gateway/item"},
		{"keychain://" + userinfo + "nanite/provider/x", "keychain://nanite/provider/x"},
		{"keyring://" + userinfo + "nanite/provider/x", "keyring://nanite/provider/x"},
		{"env://" + userinfo + "SEAT_KEY_VARIABLE", "env://SEAT_KEY_VARIABLE"},
		{"helper://" + userinfo + "vault/key", "helper://vault/key"},
	} {
		got := DisplayKeyRef(tc.ref)
		if strings.Contains(got, marker) || got != tc.want {
			t.Errorf("DisplayKeyRef(<%s with userinfo>) = %q, want %q", strings.SplitN(tc.want, ":", 2)[0], got, tc.want)
		}
	}
}

// The presence probe finds what the secrets file backend resolves: a
// managed file-store entry and a home-relative path, not only absolute
// paths, and still only by stat (review 34236).
func TestKeyRefPresentMatchesTheResolver(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	entry := filepath.Join(state, "hollis", "secrets", "fleet", "gateway")
	if err := os.MkdirAll(filepath.Dir(entry), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry, []byte("fixture-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	managed := "file://fleet/gateway"
	if _, err := secrets.New().Resolve(t.Context(), managed); err != nil {
		t.Fatalf("the resolver does not find the managed entry: %v", err)
	}
	if found, _, _ := KeyRefPresent(t.Context(), managed); !found {
		t.Error("the probe misses a managed file-store entry the resolver finds")
	}
	if found, _, _ := KeyRefPresent(t.Context(), "file://fleet/missing"); found {
		t.Error("a missing managed entry counts as present")
	}
	// Home-relative, by stat only (no file is written in the home).
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	entries, _ := os.ReadDir(home)
	for _, e := range entries {
		if e.Type().IsRegular() {
			if found, _, _ := KeyRefPresent(t.Context(), "file://~/"+e.Name()); !found {
				t.Errorf("the probe misses ~/%s", e.Name())
			}
			return
		}
	}
	t.Log("no regular file in the home directory to probe ~ with")
}
