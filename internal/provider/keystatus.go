package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/hollis-labs/libs/security/secrets"
)

// KeyStatus says whether a provider's key can be found and where from. It never holds the key.
type KeyStatus struct {
	Provider string `json:"provider"`
	Found    bool   `json:"found"`
	// Source is where the key came from: the key reference ("keychain://…", "file://…", "env://…")
	// or "env:<NAME>" for the NANITE_PROVIDER_KEY_ENV fallback; "none" for a provider that needs
	// no key; "" when not found.
	Source string `json:"source,omitempty"`
	// Tried are the references looked at, in order.
	Tried []string `json:"tried"`
	Error string   `json:"error,omitempty"`
}

// ResolveKey finds a built-in provider's key as a request would: the reference in
// NANITE_PROVIDER_KEY_REF_<PROVIDER> (KeyRefEnv), then the gateway key reference
// (NANITE_GATEWAY_KEY_REF over nanite.gateway.key_ref), then keychain://nanite/provider/<provider>,
// then (with NANITE_PROVIDER_KEY_ENV=1) ANTHROPIC_API_KEY or OPENAI_API_KEY. It returns the key and
// where it came from. Not finding it is an error that names these options.
func ResolveKey(ctx context.Context, provider string, gateway Gateway, resolver *secrets.Resolver) (string, KeyStatus, error) {
	if resolver == nil {
		resolver = secrets.New()
	}
	st := KeyStatus{Provider: provider, Tried: []string{}}
	refs := builtinRefs(provider, gateway)
	var failures []error
	for _, k := range refs {
		st.Tried = append(st.Tried, k.shown())
		if !validKeyRef(k.ref) {
			// A setting that holds no reference is an error, not a step to
			// the next source: it is never used as a key.
			err := fmt.Errorf("resolve %s provider key: %w", provider, k.invalid())
			st.Error = err.Error()
			return "", st, err
		}
		resolved, err := resolver.Resolve(ctx, k.ref)
		if err == nil {
			st.Found, st.Source = true, DisplayKeyRef(k.ref)
			return resolved.Secret.Reveal(), st, nil
		}
		failures = append(failures, keyRefError(err, k.ref))
		if ctx.Err() != nil {
			return "", st, ctx.Err()
		}
	}
	if os.Getenv("NANITE_PROVIDER_KEY_ENV") == "1" {
		name := builtinKeyEnv(provider)
		st.Tried = append(st.Tried, "env:"+name)
		if value := os.Getenv(name); value != "" {
			st.Found, st.Source = true, "env:"+name
			return value, st, nil
		}
	}
	err := fmt.Errorf("resolve %s provider key: %w (%s)", provider, errors.Join(failures...), KeyHelp(provider, builtinKeyEnv(provider)))
	st.Error = err.Error()
	return "", st, err
}

// Has reports whether a secret reference resolves, without the secret: for a status check that
// must not read it (a keychain read can prompt). checked is false when it could not tell
// without reading (a helper backend), and then found is the caller's best guess.
type Has func(ctx context.Context, ref string) (found, checked bool, err error)

// KeyRefPresent reports whether a key reference names something present,
// without reading a secret: a file:// reference whose file exists as a
// regular file (by stat; a file it cannot read still counts), resolved as the
// secrets file backend resolves it (an absolute path; ~ through the user
// database; any other remainder an entry of the managed file store under
// secrets.StateDir), and an env:// variable that is set. Any other scheme
// (keychain, op, helper) is not looked at and counts as absent. It is the
// probe for offering models, which must never read keys.
func KeyRefPresent(_ context.Context, ref string) (found, checked bool, err error) {
	r, err := secrets.ParseRef(ref)
	if err != nil {
		return false, true, err
	}
	switch r.Scheme {
	case "file":
		path, ok := fileKeyPath(r)
		if !ok {
			return false, true, nil
		}
		info, err := os.Stat(path)
		return err == nil && info.Mode().IsRegular(), true, nil
	case "env":
		v, ok := os.LookupEnv(r.Key())
		return ok && v != "", true, nil
	}
	return false, true, nil
}

// fileKeyPath is where the secrets file backend looks for a file://
// reference: the same rules (secrets/backend_file.go Resolve, managedPath),
// without opening anything.
func fileKeyPath(r secrets.Ref) (string, bool) {
	if len(r.Path) != 1 || r.Path[0] == "" {
		return "", false
	}
	p := r.Path[0]
	switch {
	case strings.HasPrefix(p, "/"):
		return p, true
	case p == "~" || strings.HasPrefix(p, "~/"):
		home := ""
		if u, err := user.Current(); err == nil && u.HomeDir != "" {
			home = u.HomeDir
		} else if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
		if home == "" {
			return "", false
		}
		return home + strings.TrimPrefix(p, "~"), true
	}
	// The managed store: file://<namespace>/<key>[/...], plain segments.
	segs := strings.Split(p, "/")
	if len(segs) < 2 {
		return "", false
	}
	for _, s := range segs {
		if s == "" || strings.HasPrefix(s, ".") || strings.ContainsAny(s, "\\") {
			return "", false
		}
	}
	root, err := secrets.StateDir()
	if err != nil {
		return "", false
	}
	return filepath.Join(append([]string{root}, segs...)...), true
}

// KeyStatusFor is ResolveKey's lookup without reading the key: the same references in the same
// order, each asked of has.
func KeyStatusFor(ctx context.Context, provider string, gateway Gateway, has Has) KeyStatus {
	st := KeyStatus{Provider: provider, Tried: []string{}}
	return walk(ctx, st, builtinRefs(provider, gateway), builtinKeyEnv(provider), has)
}

// builtinRefs are the references a built-in provider's key is looked for
// at, in order.
func builtinRefs(provider string, gateway Gateway) []keyRef {
	var refs []keyRef
	if k, ok := envKeyRef(provider); ok {
		refs = append(refs, k)
	}
	if gateway.KeyRef != "" {
		refs = append(refs, keyRef{ref: gateway.KeyRef, origin: "the gateway key reference (NANITE_GATEWAY_KEY_REF or nanite.gateway.key_ref)"})
	}
	return append(refs, keyRef{ref: "keychain://nanite/provider/" + provider, origin: "the keychain"})
}

// NamedKeyStatus is KeyStatusFor for a providers.yaml provider: the reference in
// NANITE_PROVIDER_KEY_REF_<NAME>, then its key_ref (else keychain://nanite/provider/<name>), then
// its key_env with NANITE_PROVIDER_KEY_ENV=1. A provider with auth none or warden needs no key.
func NamedKeyStatus(ctx context.Context, spec Spec, has Has) KeyStatus {
	st := KeyStatus{Provider: spec.Name, Tried: []string{}}
	if spec.Auth == AuthNone || spec.Auth == AuthWarden {
		st.Found, st.Source = true, spec.Auth
		return st
	}
	return walk(ctx, st, spec.keyRefs(), spec.KeyEnv, has)
}

func walk(ctx context.Context, st KeyStatus, refs []keyRef, envName string, has Has) KeyStatus {
	var failures []error
	for _, k := range refs {
		st.Tried = append(st.Tried, k.shown())
		if !validKeyRef(k.ref) {
			st.Error = k.invalid().Error()
			return st
		}
		ref := k.ref
		found, checked, err := has(ctx, ref)
		if found {
			st.Found, st.Source = true, DisplayKeyRef(ref)
			if !checked {
				st.Error = "not checked: reading " + DisplayKeyRef(ref) + " could prompt"
			}
			return st
		}
		if err != nil {
			failures = append(failures, keyRefError(err, ref))
		}
	}
	if envName != "" && os.Getenv("NANITE_PROVIDER_KEY_ENV") == "1" {
		st.Tried = append(st.Tried, "env:"+envName)
		if os.Getenv(envName) != "" {
			st.Found, st.Source = true, "env:"+envName
			return st
		}
	}
	if err := errors.Join(failures...); err != nil {
		st.Error = err.Error()
	} else {
		st.Error = "no key found"
	}
	return st
}
