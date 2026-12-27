package provider

import (
	"errors"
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

// keyRefSchemes are the reference schemes the secrets resolver serves:
// file, env, keychain (keyring), op (1Password) and helper.
var keyRefSchemes = map[string]bool{"file": true, "env": true, "keychain": true, "keyring": true, "op": true, "helper": true}

// RedactedKeyRef is how a value that is not a key reference is shown.
const RedactedKeyRef = "<redacted: not a key reference>"

// DisplayKeyRef is how every key reference is shown, from any source (the
// environment alias, the gateway variable, the configuration or
// providers.yaml), in auth status, its JSON and errors: the scheme and path
// of a reference in a scheme the resolver serves, never a query, fragment or
// userinfo, and RedactedKeyRef for anything else (a key pasted where its
// reference belongs, say).
func DisplayKeyRef(ref string) string {
	r, err := secrets.ParseRef(ref)
	if err != nil || !keyRefSchemes[r.Scheme] {
		return RedactedKeyRef
	}
	_, rest, _ := strings.Cut(strings.TrimSpace(ref), "://")
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		rest = rest[:i]
	}
	return r.Scheme + "://" + stripUserinfo(rest)
}

// stripUserinfo drops a userinfo part ("user:pass@") from the authority of
// a reference's remainder (the part before its first "/"), for every scheme:
// file:// keeps its whole remainder as a path, so the parser's Authority
// field cannot be relied on.
func stripUserinfo(rest string) string {
	authority, path, hasPath := strings.Cut(rest, "/")
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		authority = authority[i+1:]
	}
	if hasPath {
		return authority + "/" + path
	}
	return authority
}

// keyRefError is err from resolving ref, as DisplayKeyRef would show it: the
// raw reference, its query or fragment and any userinfo never appear, even
// where a resolver repeats them.
func keyRefError(err error, ref string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	msg = strings.ReplaceAll(msg, ref, DisplayKeyRef(ref))
	if _, rest, ok := strings.Cut(ref, "://"); ok {
		if i := strings.IndexAny(rest, "?#"); i >= 0 {
			msg = strings.ReplaceAll(msg, rest[i:], "")
		}
		if at := strings.LastIndex(strings.SplitN(rest, "/", 2)[0], "@"); at >= 0 {
			msg = strings.ReplaceAll(msg, rest[:at+1], "")
		}
		msg = strings.ReplaceAll(msg, rest, stripUserinfo(rest))
	}
	return errors.New(msg)
}

// validKeyRef reports whether ref is a key reference Nanite resolves: one
// DisplayKeyRef shows. Anything else is never resolved, used as a key or
// shown.
func validKeyRef(ref string) bool { return DisplayKeyRef(ref) != RedactedKeyRef }

// shown is how a reference appears in Tried, Source and errors.
func (k keyRef) shown() string {
	if validKeyRef(k.ref) {
		return DisplayKeyRef(k.ref)
	}
	return k.origin + " " + RedactedKeyRef
}

// invalid is the error for a reference that is not valid: it names the
// setting, never the value.
func (k keyRef) invalid() error {
	return fmt.Errorf("%s is not a key reference (%s): want file:///path, keychain://..., env://NAME or op://...; the value is not shown and is never used as a key", k.origin, RedactedKeyRef)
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
