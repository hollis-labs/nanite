package provider

import (
	"context"
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"maps"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/hollis-labs/libs/llm/core/llmcontracts"
	"github.com/hollis-labs/libs/security/redact"
	"github.com/hollis-labs/libs/security/secrets"
	"github.com/hollis-labs/nanite/internal/provider/anthropic"
	"github.com/hollis-labs/nanite/internal/provider/openai"
	"github.com/hollis-labs/nanite/internal/provider/station"
)

// Wires a named provider can speak.
const (
	// WireAnthropic is the Anthropic Messages API.
	WireAnthropic = "anthropic"
	// WireOpenAI is the OpenAI API, choosing Chat Completions or Responses
	// per request, as the built-in openai provider does.
	WireOpenAI = "openai"
	// WireOpenAIChat is Chat Completions only: any OpenAI-compatible server.
	WireOpenAIChat = "openai-chat"
	// WireOpenAIResponses is the Responses API only.
	WireOpenAIResponses = "openai-responses"
)

// Auth schemes for a named provider.
const (
	// AuthDefault is the wire's own scheme: x-api-key for Anthropic, a
	// bearer token for OpenAI.
	AuthDefault = ""
	// AuthBearer sends the key as a bearer token on the Anthropic wire.
	AuthBearer = "bearer"
	// AuthNone sends no real key, for a local server without auth.
	AuthNone = "none"
	// AuthWarden sends a short-lived Warden token for Audience and Scopes
	// as a bearer token on every request, minted from the agent's parent
	// credential (identity.yaml).
	AuthWarden = "warden"
)

// Built-in provider names. They are configured by the host's Gateway and
// cannot be redefined.
const (
	BuiltinAnthropic = "anthropic"
	BuiltinOpenAI    = "openai"
)

// Spec describes a named provider: an endpoint, the wire it speaks and how
// it is authenticated. A Spec carries a reference to its key, never the key.
type Spec struct {
	Name string `yaml:"-" json:"name"`
	// Wire is one of the Wire constants.
	Wire string `yaml:"wire" json:"wire"`
	// BaseURL is the endpoint root: without /v1 for the Anthropic wire, with
	// /v1 for the OpenAI wires (http://127.0.0.1:8080/v1).
	BaseURL string `yaml:"base_url" json:"base_url"`
	// KeyRef is a secrets reference (keychain://..., env://..., file://...).
	// Empty uses keychain://nanite/provider/<name>.
	KeyRef string `yaml:"key_ref,omitempty" json:"key_ref,omitempty"`
	// KeyEnv names an environment variable holding the key. It is read only
	// when NANITE_PROVIDER_KEY_ENV=1, like the built-in providers' keys.
	KeyEnv string `yaml:"key_env,omitempty" json:"key_env,omitempty"`
	// Auth is one of the Auth constants.
	Auth string `yaml:"auth,omitempty" json:"auth,omitempty"`
	// Headers are sent on every request. Credentials do not belong here.
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	// Audience and Scopes are the Warden token's audience (the gateway's app
	// name, such as llm-gateway) and scopes, with auth warden.
	Audience string   `yaml:"audience,omitempty" json:"audience,omitempty"`
	Scopes   []string `yaml:"scopes,omitempty" json:"scopes,omitempty"`
	// DisableAnthropicBeta and DisableCacheControl turn off the Anthropic
	// wire's beta header and cache_control markers, for a gateway or
	// compatible server that rejects them.
	DisableAnthropicBeta bool `yaml:"disable_anthropic_beta,omitempty" json:"disable_anthropic_beta,omitempty"`
	DisableCacheControl  bool `yaml:"disable_cache_control,omitempty" json:"disable_cache_control,omitempty"`
	// Models are the models this provider serves on its wire, offered as a
	// conversation's model choice (an ACP session's model option) besides
	// the ones the use section names. A gateway whose aliases each speak one
	// wire is one provider per wire, each listing its aliases. In
	// providers.yaml an entry is a name, or {id, effort} (a ModelEntry) to
	// say how that model takes an effort, which goes to ModelEfforts.
	Models []string `yaml:"-" json:"models,omitempty"`
	// ModelEfforts are effort hints for some of Models, by model:
	// EffortAdaptive, EffortBudget or EffortNone. A model's hint comes before
	// the provider's Effort.
	ModelEfforts map[string]string `yaml:"-" json:"model_efforts,omitempty"`
	// Effort says how this provider's models take a reasoning effort when
	// the name does not tell: EffortAdaptive, EffortBudget or EffortNone. A
	// model entry's own effort comes first. Empty: inferred from the model
	// name (Claude models on the anthropic wire, the OpenAI reasoning wires).
	Effort string `yaml:"effort,omitempty" json:"effort,omitempty"`
}

// Effort hints: how a model takes a reasoning effort.
const (
	// EffortAdaptive: adaptive thinking with an effort level (Anthropic
	// output_config.effort), as Claude 4.6 and later take it.
	EffortAdaptive = "adaptive"
	// EffortBudget: a thinking budget (Anthropic budget_tokens), as older
	// Claude models take it.
	EffortBudget = "budget"
	// EffortNone: the model takes no effort; only default is offered.
	EffortNone = "none"
)

// ModelEntry is one model of a named provider: its id and, optionally, how
// it takes an effort (an effort hint). In providers.yaml an entry is a name
// or {id, effort}.
type ModelEntry struct {
	ID     string `json:"id"`
	Effort string `json:"effort,omitempty"`
}

// UnmarshalYAML reads a plain name or {id, effort}. An effort given but
// empty or null is refused: leave it out to use the provider's.
func (m *ModelEntry) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		return node.Decode(&m.ID)
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := node.Content[i].Value
			if k != "id" && k != "effort" {
				return fmt.Errorf("line %d: model entry field %q (want id and effort)", node.Content[i].Line, k)
			}
			if k == "effort" {
				if err := explicitHint(node.Content[i+1]); err != nil {
					return err
				}
			}
		}
	}
	var full struct {
		ID     string `yaml:"id"`
		Effort string `yaml:"effort"`
	}
	if err := node.Decode(&full); err != nil {
		return err
	}
	m.ID, m.Effort = full.ID, full.Effort
	return nil
}

// explicitHint refuses an effort key whose value is empty or null, which
// would read as no hint: a typo or a template's empty value would then
// silently inherit (review J3).
func explicitHint(v *yaml.Node) error {
	if v.Kind == yaml.ScalarNode && (v.Tag == "!!null" || v.Value == "") {
		return fmt.Errorf("line %d: effort is empty; give adaptive, budget or none, or leave the key out", v.Line)
	}
	return nil
}

// specFields is Spec without its UnmarshalYAML, to decode into.
type specFields Spec

// specYAML is Spec as providers.yaml writes it: models are ModelEntry.
type specYAML struct {
	specFields `yaml:",inline"`
	Models     []ModelEntry `yaml:"models"`
}

// specKeys are the keys a provider takes in providers.yaml.
var specKeys = func() map[string]bool {
	keys := map[string]bool{"models": true}
	t := reflect.TypeOf(Spec{})
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
		if name != "" && name != "-" {
			keys[name] = true
		}
	}
	return keys
}()

// UnmarshalYAML reads a provider: models entries are names or {id, effort},
// split into Models and ModelEfforts. Unknown keys are refused, as are an
// empty or null effort.
func (s *Spec) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := node.Content[i]
			if !specKeys[k.Value] {
				return fmt.Errorf("line %d: field %s not found in type provider.Spec", k.Line, k.Value)
			}
			if k.Value == "effort" {
				if err := explicitHint(node.Content[i+1]); err != nil {
					return err
				}
			}
		}
	}
	var raw specYAML
	if err := node.Decode(&raw); err != nil {
		return err
	}
	*s = Spec(raw.specFields)
	s.Models, s.ModelEfforts = nil, nil
	for _, m := range raw.Models {
		s.Models = append(s.Models, m.ID)
		if m.Effort != "" {
			if s.ModelEfforts == nil {
				s.ModelEfforts = map[string]string{}
			}
			s.ModelEfforts[m.ID] = m.Effort
		}
	}
	return nil
}

func validEffortHint(hint string) bool {
	switch hint {
	case "", EffortAdaptive, EffortBudget, EffortNone:
		return true
	}
	return false
}

// wireTakes reports an effort hint the provider's wire cannot send: adaptive
// and budget are Anthropic thinking (output_config.effort, budget_tokens),
// which only the anthropic wire carries. none applies to any wire. The
// OpenAI reasoning wires take an effort without a hint; openai-chat sends
// none.
func (s Spec) wireTakes(hint string) error {
	if (hint == EffortAdaptive || hint == EffortBudget) && s.Wire != WireAnthropic {
		return fmt.Errorf("effort %q is Anthropic thinking and applies to the anthropic wire only, not %s (use none, or no hint)", hint, s.Wire)
	}
	return nil
}

// EffortFor is how the provider's model takes an effort: the model entry's
// hint, else the provider's, else "" (inferred from the name).
func (s Spec) EffortFor(model string) string {
	if h := s.ModelEfforts[model]; h != "" {
		return h
	}
	return s.Effort
}

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Validate reports the first problem with s. It never echoes a header value.
func (s Spec) Validate() error {
	if !namePattern.MatchString(s.Name) {
		return fmt.Errorf("provider name %q must be lowercase letters, digits, - or _", s.Name)
	}
	if s.Name == BuiltinAnthropic || s.Name == BuiltinOpenAI {
		return fmt.Errorf("provider name %q is built in and cannot be redefined", s.Name)
	}
	switch s.Wire {
	case WireAnthropic, WireOpenAI, WireOpenAIChat, WireOpenAIResponses:
	default:
		return fmt.Errorf("provider %s: wire %q must be one of anthropic, openai, openai-chat, openai-responses", s.Name, s.Wire)
	}
	switch s.Auth {
	case AuthWarden:
		if s.KeyRef != "" || s.KeyEnv != "" {
			return fmt.Errorf("provider %s: auth warden takes no key_ref or key_env", s.Name)
		}
		if err := ValidateAudience(s.Audience, s.Scopes); err != nil {
			return fmt.Errorf("provider %s: %w", s.Name, err)
		}
	case AuthDefault, AuthNone:
	case AuthBearer:
		if s.Wire != WireAnthropic {
			return fmt.Errorf("provider %s: auth bearer applies to the anthropic wire; the openai wires always use a bearer token", s.Name)
		}
	default:
		return fmt.Errorf("provider %s: auth %q must be empty, bearer, none or warden", s.Name, s.Auth)
	}
	if s.Auth != AuthWarden && (s.Audience != "" || len(s.Scopes) > 0) {
		return fmt.Errorf("provider %s: audience and scopes apply to auth warden", s.Name)
	}
	if s.Auth == AuthNone && (s.KeyRef != "" || s.KeyEnv != "") {
		return fmt.Errorf("provider %s: auth none takes no key_ref or key_env", s.Name)
	}
	if !validEffortHint(s.Effort) {
		return fmt.Errorf("provider %s: effort %q must be adaptive, budget or none", s.Name, s.Effort)
	}
	if err := s.wireTakes(s.Effort); err != nil {
		return fmt.Errorf("provider %s: %w", s.Name, err)
	}
	seen := map[string]bool{}
	for _, m := range s.Models {
		if strings.TrimSpace(m) == "" || strings.TrimSpace(m) != m {
			return fmt.Errorf("provider %s: models must be non-empty names without surrounding spaces", s.Name)
		}
		if seen[m] {
			return fmt.Errorf("provider %s: model %q is listed twice", s.Name, m)
		}
		seen[m] = true
	}
	for _, m := range slices.Sorted(maps.Keys(s.ModelEfforts)) {
		hint := s.ModelEfforts[m]
		if !seen[m] {
			return fmt.Errorf("provider %s: model_efforts names %s, which models does not list", s.Name, m)
		}
		if hint == "" || !validEffortHint(hint) {
			return fmt.Errorf("provider %s: model %s: effort %q must be adaptive, budget or none", s.Name, m, hint)
		}
		if err := s.wireTakes(hint); err != nil {
			return fmt.Errorf("provider %s: model %s: %w", s.Name, m, err)
		}
	}
	if u, err := url.Parse(s.BaseURL); err != nil || u.Host == "" {
		return fmt.Errorf("provider %s: base_url must be an http(s) URL", s.Name)
	}
	if err := s.settings().Validate(); err != nil {
		return fmt.Errorf("provider %s: %w", s.Name, err)
	}
	// A credential belongs behind key_ref, where it is resolved and redacted,
	// never in a header value under some other name.
	for name := range s.Headers {
		lower := strings.ToLower(name)
		for _, word := range []string{"key", "token", "secret", "auth", "password", "credential"} {
			if strings.Contains(lower, word) {
				return fmt.Errorf("provider %s: header %q looks like a credential; use key_ref", s.Name, name)
			}
		}
	}
	return nil
}

func (s Spec) settings() station.Settings {
	auth := station.AuthDefault
	if s.Auth == AuthBearer {
		auth = station.AuthBearer
	}
	return station.Settings{BaseURL: s.BaseURL, Headers: maps.Clone(s.Headers), Auth: auth,
		DisableAnthropicBeta: s.DisableAnthropicBeta, DisableCacheControl: s.DisableCacheControl}
}

var tokenPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

// ValidateAudience checks a Warden audience and scope set.
func ValidateAudience(audience string, scopes []string) error {
	if !tokenPattern.MatchString(audience) {
		return fmt.Errorf("audience %q must be an app name (letters, digits, . _ : / -)", audience)
	}
	for _, scope := range scopes {
		if !tokenPattern.MatchString(scope) {
			return fmt.Errorf("scope %q must be letters, digits, . _ : / -", scope)
		}
	}
	return nil
}

// keylessPlaceholder is the key sent to a server configured with auth none.
// The SDKs require a non-empty key; such servers ignore it.
const keylessPlaceholder = "nanite-no-key"

// NewNamed builds the adapter for a named provider. cfg supplies the secrets
// resolver, redaction scope and panic guard; its Provider and Gateway are
// ignored.
func NewNamed(spec Spec, cfg Config) (llmcontracts.Provider, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	if cfg.Redactor == nil {
		cfg.Redactor = redact.NewScope()
	}
	resolver := cfg.Secrets
	if resolver == nil {
		resolver = secrets.New()
	}
	load := func(ctx context.Context) (string, error) {
		var failures []error
		for _, k := range spec.keyRefs() {
			if !validKeyRef(k.ref) {
				return "", fmt.Errorf("resolve %s provider key: %w", spec.Name, k.invalid())
			}
			resolved, err := resolver.Resolve(ctx, k.ref)
			if err == nil {
				value := resolved.Secret.Reveal()
				cfg.Redactor.Add("provider key", value)
				return value, nil
			}
			failures = append(failures, keyRefError(err, k.ref))
		}
		if spec.KeyEnv != "" && os.Getenv("NANITE_PROVIDER_KEY_ENV") == "1" {
			if value := os.Getenv(spec.KeyEnv); value != "" {
				cfg.Redactor.Add(spec.KeyEnv, value)
				return value, nil
			}
		}
		return "", fmt.Errorf("resolve %s provider key: %w (%s)", spec.Name, errors.Join(failures...), NamedKeyHelp(spec.Name, spec.KeyEnv))
	}
	settings := spec.settings()
	keyless := spec.Auth == AuthNone
	if spec.Auth == AuthWarden {
		if cfg.Warden == nil {
			return nil, fmt.Errorf("provider %s: auth warden needs identity.yaml with a warden section", spec.Name)
		}
		settings.Bearer = cfg.Warden.BearerFor(spec.Audience, spec.Scopes, "provider "+spec.Name)
		keyless = true
	}
	switch spec.Wire {
	case WireAnthropic:
		client := anthropic.New()
		cfg.configure(client)
		client.SetPanicGuard(cfg.Panics)
		client.SetGateway(settings)
		if keyless {
			client.SetAPIKey(keylessPlaceholder)
		} else {
			client.SetKeyFunc(load)
		}
		return client, nil
	default:
		client := openai.New(keylessPlaceholder, nil)
		client.SetPanicGuard(cfg.Panics)
		client.SetGateway(settings)
		switch spec.Wire {
		case WireOpenAIChat:
			client.SetAPI(openai.APIChat)
		case WireOpenAIResponses:
			client.SetAPI(openai.APIResponses)
		}
		if !keyless {
			client.SetKeyFunc(load)
		}
		return client, nil
	}
}

// keyRefs are the references the provider's key is looked for at, in
// order: NANITE_PROVIDER_KEY_REF_<NAME>, then key_ref (else
// keychain://nanite/provider/<name>).
func (s Spec) keyRefs() []keyRef {
	var refs []keyRef
	if k, ok := envKeyRef(s.Name); ok {
		refs = append(refs, k)
	}
	if s.KeyRef != "" {
		return append(refs, keyRef{ref: s.KeyRef, origin: "key_ref of provider " + s.Name + " in providers.yaml"})
	}
	return append(refs, keyRef{ref: "keychain://nanite/provider/" + s.Name, origin: "the keychain"})
}
