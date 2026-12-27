package provider

import (
	"fmt"
	"os"
	"strings"

	"github.com/hollis-labs/libs/security/secrets"
)

// KeyRefEnvPrefix starts the environment variable that names a provider's
// key reference: NANITE_PROVIDER_KEY_REF_<PROVIDER>, the provider name in
// upper case with every other character than a letter or digit made "_"
// (NANITE_PROVIDER_KEY_REF_ANTHROPIC, NANITE_PROVIDER_KEY_REF_OPENAI,
// NANITE_PROVIDER_KEY_REF_MY_GATEWAY for a providers.yaml provider
// "my-gateway"). Its value is a key reference (file://, keychain://,
// env://...), never the key itself. It is tried before every other
// reference, so a host that gives Nanite a private HOME (a Tether seat) can
// name the key without the configuration file or a keychain.
const KeyRefEnvPrefix = "NANITE_PROVIDER_KEY_REF_"

// KeyRefEnv is the name of provider's key reference variable.
func KeyRefEnv(provider string) string {
	var b strings.Builder
	b.WriteString(KeyRefEnvPrefix)
	for _, r := range strings.ToUpper(provider) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// keyRef is one place a key is looked for: a reference, and the setting it
// came from (an environment variable or a configuration key), which is what
// a diagnostic names when the reference is not valid.
type keyRef struct {
	ref    string
	origin string
}

// validKeyRef reports whether ref is a key reference Nanite shows and
// resolves: file://, keychain:// (keyring://) or env://. Anything else (a
// key pasted where its reference belongs, say) is opaque: never shown,
// logged or handed to a resolver whose error could echo it.
func validKeyRef(ref string) bool {
	r, err := secrets.ParseRef(ref)
	if err != nil {
		return false
	}
	switch r.Scheme {
	case "file", "keychain", "keyring", "env":
		return true
	}
	return false
}

// shown is how a reference appears in Tried, Source and errors: itself when
// valid, else only where it came from.
func (k keyRef) shown() string {
	if validKeyRef(k.ref) {
		return k.ref
	}
	return k.origin + " <redacted: not a key reference>"
}

// invalid is the diagnostic for a reference that is not valid.
func (k keyRef) invalid() error {
	return fmt.Errorf("%s is not a valid key reference: want file:///path, keychain://... or env://NAME (the value is not shown)", k.origin)
}

// envKeyRef is provider's reference from KeyRefEnv, if set.
func envKeyRef(provider string) (keyRef, bool) {
	ref := strings.TrimSpace(os.Getenv(KeyRefEnv(provider)))
	return keyRef{ref: ref, origin: KeyRefEnv(provider)}, ref != ""
}

// NamedKeyHelp is KeyHelp for a providers.yaml provider: only what its
// key is resolved from.
func NamedKeyHelp(name, keyEnv string) string {
	help := fmt.Sprintf("set %s=file:///path/to/key (a key reference; the file holds the key), or key_ref for provider %s in providers.yaml (else keychain://nanite/provider/%s)", KeyRefEnv(name), name, name)
	if keyEnv != "" {
		help += fmt.Sprintf(", or NANITE_PROVIDER_KEY_ENV=1 with %s", keyEnv)
	}
	return help + "; check with nanite auth status"
}

// KeyHelp names the ways to give a built-in provider a key without the
// configuration file, for a not-found error. It names variables, never
// values.
func KeyHelp(provider, keyEnv string) string {
	help := fmt.Sprintf("set %s=file:///path/to/key (a key reference; the file holds the key), or NANITE_GATEWAY_KEY_REF (with NANITE_GATEWAY_URL for a gateway)", KeyRefEnv(provider))
	if keyEnv != "" {
		help += fmt.Sprintf(", or NANITE_PROVIDER_KEY_ENV=1 with %s", keyEnv)
	}
	return help + "; check with nanite auth status"
}

// BuiltinKeyEnv is the key variable NANITE_PROVIDER_KEY_ENV=1 reads for a
// built-in provider (ANTHROPIC_API_KEY, OPENAI_API_KEY).
func BuiltinKeyEnv(provider string) string { return builtinKeyEnv(provider) }

// builtinKeyEnv is the key variable NANITE_PROVIDER_KEY_ENV=1 reads for a
// built-in provider.
func builtinKeyEnv(provider string) string {
	if provider == "openai" {
		return "OPENAI_API_KEY"
	}
	return "ANTHROPIC_API_KEY"
}
