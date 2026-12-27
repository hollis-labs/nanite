package provider

import (
	"fmt"
	"os"
	"strings"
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

// envKeyRef is provider's reference from KeyRefEnv, "" when unset.
func envKeyRef(provider string) string {
	return strings.TrimSpace(os.Getenv(KeyRefEnv(provider)))
}

// KeyHelp names the ways to give provider a key without the configuration
// file, for a not-found error. It names variables, never values.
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
