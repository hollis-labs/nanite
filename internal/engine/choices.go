package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/hollis-labs/libs/llm/core/llmcontracts"
	"github.com/hollis-labs/nanite/internal/authored"
	"github.com/hollis-labs/nanite/internal/definition"
	"github.com/hollis-labs/nanite/internal/provider"
	"github.com/hollis-labs/nanite/internal/provider/anthropic"
	"github.com/hollis-labs/nanite/internal/subagent"
)

// A conversation's runtime choices are kept with it, as its settings, so a
// host restart or a resumed session finds them. "" is the agent's own.
const (
	settingChoiceModel  = "runtime.model"
	settingChoiceEffort = "runtime.effort"
	settingChoiceMode   = "runtime.permission_mode"
)

// Reasoning effort levels. A model that takes an effort level natively
// (Anthropic's adaptive-thinking models: Claude 4.6 and later) gets it as
// output_config.effort. Other models get a reasoning budget: none for low,
// 8k tokens for medium and 20k for high (Anthropic thinking budget_tokens on
// older Claude models; OpenAI low, medium and high effort). With no effort
// chosen a turn sends none, and the model reasons as it does by default.
const (
	EffortLow    = "low"
	EffortMedium = "medium"
	EffortHigh   = "high"
)

// Efforts are the effort levels, in order.
var Efforts = []string{EffortLow, EffortMedium, EffortHigh}

var effortBudget = map[string]int{EffortLow: 0, EffortMedium: 8_000, EffortHigh: 20_000}

// minThinkingBudget is the smallest budget Anthropic accepts.
const minThinkingBudget = 1024

// ErrInvalidChoice wraps a runtime choice that is not one of the offered
// values.
var ErrInvalidChoice = errors.New("invalid runtime choice")

// Choices are a conversation's runtime choices: the chat model (a
// "<provider>/<model>" id; SetChoices also takes a bare model it can resolve)
// and the reasoning effort its turns use, and the permission mode its tool
// calls are decided in. "" leaves the agent's own.
type Choices struct {
	Model          string
	Effort         string
	PermissionMode string
}

// ChoiceState is what a conversation's turns will use and what may be
// chosen: the effective model and effort ("" when the model reasons as it
// does by default), the values a choice may name, and the conversation's own
// choices.
type ChoiceState struct {
	// Model is the "<provider>/<model>" id of the model the next turn uses;
	// Models are the ones that may be chosen.
	Model   string
	Models  []ModelChoice
	Effort  string
	Efforts []string
	// Mode is the permission mode the next tool decision uses; Modes lists
	// them all.
	Mode   string
	Modes  []string
	Chosen Choices
}

// knownModels are offered for a built-in provider besides the models the
// agent names: the current models of the family.
var knownModels = map[string][]string{
	provider.BuiltinAnthropic: {"claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"},
	provider.BuiltinOpenAI:    {"gpt-6-astra", "gpt-5.6"},
}

// Choices returns a conversation's runtime choices and what may be chosen.
func (e *Engine) Choices(ctx context.Context, conversation string) (ChoiceState, error) {
	chosen, err := e.chosen(ctx, conversation)
	if err != nil {
		return ChoiceState{}, err
	}
	def, err := e.chatDefinition()
	if err != nil {
		return ChoiceState{}, err
	}
	sel, models := e.models(ctx, def)
	current := ModelID(sel.Provider, sel.Model)
	if chosen.Model != "" {
		// A choice the agent no longer offers is still what the next turn
		// uses (if it resolves), so it is listed.
		if c, err := resolveModel(sel, models, chosen.Model); err == nil {
			current = c.ID
		} else if p, m, ok := strings.Cut(chosen.Model, "/"); ok {
			current = chosen.Model
			models = append(models, ModelChoice{ID: chosen.Model, Provider: p, Model: m, Wire: e.wireOf(def, p)})
		}
	}
	mode, err := authoredMode(def.Snapshot.Profile.Permissions.Mode, def.Rules)
	if err != nil {
		return ChoiceState{}, err
	}
	st := ChoiceState{Model: current, Models: models, Effort: e.defaultEffort(), Efforts: effortsFor(e.choiceOf(def, models, current)),
		Mode: mode, Modes: slices.Clone(Modes), Chosen: chosen}
	if chosen.PermissionMode != "" {
		st.Mode = chosen.PermissionMode
	}
	if chosen.Effort != "" {
		st.Effort = chosen.Effort
	}
	if st.Effort != "" && !slices.Contains(st.Efforts, st.Effort) {
		st.Effort = "" // the model takes no effort: nothing is sent
	}
	return st, nil
}

// SetChoices replaces a conversation's runtime choices. A model, effort or
// mode outside the offered values is ErrInvalidChoice and changes nothing.
// The next turn uses the model and effort; a running turn keeps what it
// started with. The permission mode applies from the next tool decision,
// in a running turn too, and to the conversation's subtasks.
func (e *Engine) SetChoices(ctx context.Context, conversation string, c Choices) error {
	_, err := e.UpdateChoices(ctx, conversation, func(next *Choices) { *next = c })
	return err
}

// UpdateChoices changes a conversation's runtime choices with update, which
// is given the current ones, and returns the state after. Updates of one
// engine run one at a time, so two hosts changing different choices (the
// mode and the model, say) never undo each other. As SetChoices, a value
// that is not offered is ErrInvalidChoice and changes nothing, with one
// exception: when the model changes and the effort update kept is not one
// the new model takes, the effort goes back to the default instead.
func (e *Engine) UpdateChoices(ctx context.Context, conversation string, update func(*Choices)) (ChoiceState, error) {
	if _, err := e.cfg.Store.Conversation(ctx, conversation); err != nil {
		return ChoiceState{}, err
	}
	e.choicesMu.Lock()
	defer e.choicesMu.Unlock()
	prev, err := e.chosen(ctx, conversation)
	if err != nil {
		return ChoiceState{}, err
	}
	c := prev
	update(&c)
	if c.PermissionMode != "" && !slices.Contains(Modes, c.PermissionMode) {
		return ChoiceState{}, fmt.Errorf("%w: permission mode %q (want one of %v)", ErrInvalidChoice, c.PermissionMode, Modes)
	}
	if c.Effort != "" && !slices.Contains(Efforts, c.Effort) {
		return ChoiceState{}, fmt.Errorf("%w: effort %q (want one of %v)", ErrInvalidChoice, c.Effort, Efforts)
	}
	def, err := e.chatDefinition()
	if err != nil {
		return ChoiceState{}, err
	}
	sel, models := e.models(ctx, def)
	model := e.choiceOf(def, models, ModelID(sel.Provider, sel.Model))
	if c.Model != "" {
		if c.Model == prev.Model {
			// Unchanged: still the conversation's, offered or not.
			if m, err := resolveModel(sel, models, c.Model); err == nil {
				model = m
			}
		} else {
			if model, err = resolveModel(sel, models, c.Model); err != nil {
				return ChoiceState{}, err
			}
			// Kept provider-qualified, so the choice means the same
			// provider after a resume whatever the agent's chat provider
			// is then.
			c.Model = model.ID
		}
	}
	if c.Effort != "" && !slices.Contains(effortsFor(model), c.Effort) {
		if c.Model != prev.Model && c.Effort == prev.Effort {
			c.Effort = "" // a model switch never fails on the effort it carried
		} else {
			return ChoiceState{}, fmt.Errorf("%w: effort %q for model %s (it takes %v)", ErrInvalidChoice, c.Effort, model.ID, append([]string{"default"}, effortsFor(model)...))
		}
	}
	if err := e.cfg.Store.SetSetting(ctx, conversation, settingChoiceModel, c.Model); err != nil {
		return ChoiceState{}, err
	}
	bg := context.WithoutCancel(ctx)
	if err := e.cfg.Store.SetSetting(ctx, conversation, settingChoiceEffort, c.Effort); err != nil {
		// Put the model back: a choice is set whole or not at all.
		return ChoiceState{}, errors.Join(err, e.cfg.Store.SetSetting(bg, conversation, settingChoiceModel, prev.Model))
	}
	if err := e.cfg.Store.SetSetting(ctx, conversation, settingChoiceMode, c.PermissionMode); err != nil {
		return ChoiceState{}, errors.Join(err, e.cfg.Store.SetSetting(bg, conversation, settingChoiceModel, prev.Model),
			e.cfg.Store.SetSetting(bg, conversation, settingChoiceEffort, prev.Effort))
	}
	e.modes.set(conversation, c.PermissionMode)
	return e.Choices(ctx, conversation)
}

func (e *Engine) chosen(ctx context.Context, conversation string) (Choices, error) {
	var c Choices
	var err error
	if c.Model, err = e.cfg.Store.Setting(ctx, conversation, settingChoiceModel); err != nil {
		return Choices{}, err
	}
	if c.Effort, err = e.cfg.Store.Setting(ctx, conversation, settingChoiceEffort); err != nil {
		return Choices{}, err
	}
	if c.PermissionMode, err = e.cfg.Store.Setting(ctx, conversation, settingChoiceMode); err != nil {
		return Choices{}, err
	}
	return c, nil
}

// chatDefinition is the agent's definition with the host's overrides, as a
// root turn loads it.
func (e *Engine) chatDefinition() (definition.Definition, error) {
	def, err := definition.Load(e.cfg.Dir, e.cfg.GlobalSkillsDir)
	if err == nil {
		err = e.cfg.Overrides.Apply(&def)
	}
	if err == nil {
		// This load is what session/new (the ACP model options) runs before
		// any turn: a skill it skips is said here, once per file, not only
		// when a turn runs.
		e.warnSkippedSkills(def.SkippedSkills)
	}
	return def, err
}

// warnSkippedSkills logs each skipped skill once per process (file and
// reason) to the engine's logger, which is standard error for the CLI and
// nanite acp.
func (e *Engine) warnSkippedSkills(skipped []definition.SkippedSkill) {
	for _, sk := range skipped {
		key := sk.File + "\x00" + sk.Reason
		if _, seen := e.skillWarnings.LoadOrStore(key, true); seen {
			continue
		}
		e.cfg.Logger.Warn("nanite: skill skipped", "file", e.scrub.Text(sk.File), "reason", e.scrub.Text(sk.Reason))
	}
}

// ModelChoice is one model a conversation may choose: ID is
// "<provider>/<model>", the provider a providers.yaml provider or a built-in
// (anthropic, openai), and Wire the wire it speaks.
type ModelChoice struct {
	ID, Provider, Model, Wire string
	// Effort is the model's providers.yaml effort hint (adaptive, budget,
	// none), "" when its name decides.
	Effort string
}

// ModelID is the id of model on provider: "<provider>/<model>". Provider
// names never contain "/", so the id splits at its first "/".
func ModelID(provider, model string) string { return provider + "/" + model }

// models is the chat selection and the models a conversation may choose, in
// order: the selected one; those every use and subtask variant names, on
// their providers; each named provider's models list; the host's Models (on
// the chat provider); and the current models of the built-in anthropic
// provider when it is in use.
func (e *Engine) models(ctx context.Context, def definition.Definition) (authored.Selection, []ModelChoice) {
	sel, ok := def.Use[authored.UseChat]
	if !ok {
		sel = authored.Selection{Provider: def.Runtime.Provider, Model: def.Runtime.Model}
	}
	var out []ModelChoice
	add := func(provider, model string) {
		if provider == "" || model == "" {
			return
		}
		id := ModelID(provider, model)
		if slices.ContainsFunc(out, func(c ModelChoice) bool { return c.ID == id }) {
			return
		}
		out = append(out, ModelChoice{ID: id, Provider: provider, Model: model, Wire: e.wireOf(def, provider), Effort: e.effortHint(def, provider, model)})
	}
	add(sel.Provider, sel.Model)
	for _, use := range slices.Sorted(maps.Keys(def.Use)) {
		add(def.Use[use].Provider, def.Use[use].Model)
	}
	if variants, err := subagent.Load(e.cfg.Dir); err == nil {
		for _, name := range slices.Sorted(maps.Keys(variants)) {
			v := variants[name]
			add(cmp.Or(v.Provider, sel.Provider), v.Model)
		}
	}
	named := maps.Clone(def.Providers)
	if named == nil {
		named = map[string]provider.Spec{}
	}
	maps.Copy(named, e.cfg.Providers)
	for _, name := range slices.Sorted(maps.Keys(named)) {
		for _, m := range named[name].Models {
			add(name, m)
		}
	}
	for _, m := range e.cfg.Models {
		add(sel.Provider, m)
	}
	// A built-in provider's family only where its key can be found (as
	// auth status finds it, without reading it): a gateway seat with no
	// Anthropic key offers no anthropic/claude-*.
	for _, name := range []string{provider.BuiltinAnthropic, provider.BuiltinOpenAI} {
		if len(knownModels[name]) == 0 || !e.builtinKeyFound(ctx, name) {
			continue
		}
		for _, m := range knownModels[name] {
			add(name, m)
		}
	}
	return sel, out
}

// builtinKeyFound reports whether a built-in provider's key is present,
// without reading it or any other secret: a file:// reference that exists,
// an env:// variable that is set (provider.KeyRefPresent). The keychain and
// other stores are never looked at here.
func (e *Engine) builtinKeyFound(ctx context.Context, name string) bool {
	return provider.KeyStatusFor(ctx, name, e.cfg.ProviderConfig.Gateway, provider.KeyRefPresent).Found
}

// choiceOf is the offered choice with id, or one made from it (a model no
// longer offered still names its provider).
func (e *Engine) choiceOf(def definition.Definition, models []ModelChoice, id string) ModelChoice {
	if i := slices.IndexFunc(models, func(c ModelChoice) bool { return c.ID == id }); i >= 0 {
		return models[i]
	}
	p, m, _ := strings.Cut(id, "/")
	return ModelChoice{ID: id, Provider: p, Model: m, Wire: e.wireOf(def, p), Effort: e.effortHint(def, p, m)}
}

// effortsFor are the efforts a model takes, besides the default (none
// sent): low, medium and high where Nanite sends them, on the anthropic wire
// for a Claude model and on the OpenAI wires that carry reasoning (openai,
// openai-responses). Chat Completions (openai-chat) carries none, and a
// gateway alias on the anthropic wire is not known to take a thinking
// budget or an effort level, so they take only the default.
func effortsFor(c ModelChoice) []string {
	// A providers.yaml effort hint decides first. adaptive and budget are
	// Anthropic thinking: validation refuses them on another wire, and they
	// offer nothing there, so an offer always changes the request.
	switch c.Effort {
	case provider.EffortNone:
		return nil
	case provider.EffortAdaptive, provider.EffortBudget:
		if c.Wire != provider.WireAnthropic {
			return nil
		}
		return slices.Clone(Efforts)
	}
	switch c.Wire {
	case provider.WireAnthropic:
		if strings.HasPrefix(strings.ToLower(c.Model), "claude-") {
			return slices.Clone(Efforts)
		}
		return nil
	case provider.WireOpenAI, provider.WireOpenAIResponses:
		return slices.Clone(Efforts)
	}
	return nil
}

// effortHint is the providers.yaml effort hint of model on a named
// provider, "" for a built-in or when none is given.
func (e *Engine) effortHint(def definition.Definition, name, model string) string {
	if spec, ok := e.cfg.Providers[name]; ok {
		return spec.EffortFor(model)
	}
	if spec, ok := def.Providers[name]; ok {
		return spec.EffortFor(model)
	}
	return ""
}

// wireOf is the wire provider speaks: a named provider's, or the built-in's
// own name.
func (e *Engine) wireOf(def definition.Definition, name string) string {
	if spec, ok := e.cfg.Providers[name]; ok {
		return spec.Wire
	}
	if spec, ok := def.Providers[name]; ok {
		return spec.Wire
	}
	return name
}

// resolveModel finds the choice value names: a "<provider>/<model>" id, or a
// bare model, which is the chat provider's if it offers it, else the one
// provider's that does. Anything else is ErrInvalidChoice.
func resolveModel(sel authored.Selection, models []ModelChoice, value string) (ModelChoice, error) {
	if i := slices.IndexFunc(models, func(c ModelChoice) bool { return c.ID == value }); i >= 0 {
		return models[i], nil
	}
	var matches []ModelChoice
	for _, c := range models {
		if c.Model == value {
			if c.Provider == sel.Provider {
				return c, nil
			}
			matches = append(matches, c)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		ids := make([]string, len(models))
		for i, c := range models {
			ids[i] = c.ID
		}
		return ModelChoice{}, fmt.Errorf("%w: unknown model %q (want one of %v)", ErrInvalidChoice, value, ids)
	}
	ids := make([]string, len(matches))
	for i, c := range matches {
		ids[i] = c.ID
	}
	return ModelChoice{}, fmt.Errorf("%w: ambiguous model %q: %s", ErrInvalidChoice, value, strings.Join(ids, ", "))
}

// applyModel makes c the definition's chat selection: its provider and
// model, so a turn routes through that provider's wire, base_url and key.
func applyModel(def *definition.Definition, c ModelChoice) {
	use := maps.Clone(def.Use)
	if use == nil {
		use = map[string]authored.Selection{}
	}
	use[authored.UseChat] = authored.Selection{Provider: c.Provider, Model: c.Model}
	def.Use = use
	def.Runtime.Model = c.Model
}

// defaultEffort is the effort of a conversation that has chosen none: the
// host's (Options.Effort), or "" (the model's default).
func (e *Engine) defaultEffort() string { return e.cfg.Effort }

// ValidMode reports whether mode is "" or one of Modes.
func ValidMode(mode string) bool { return mode == "" || slices.Contains(Modes, mode) }

// ValidEffort reports whether effort is "" or one of Efforts.
func ValidEffort(effort string) bool { return effort == "" || slices.Contains(Efforts, effort) }

// reasoning is the reasoning config a turn sends for effort, fitted under
// the request's output limit (Anthropic needs budget_tokens below
// max_tokens; 0 is the provider's own limit).
func reasoning(effort string, maxTokens int) (llmcontracts.ReasoningConfig, bool) {
	budget := effortBudget[effort]
	if maxTokens > 0 && budget >= maxTokens {
		budget = maxTokens / 2
	}
	if budget < minThinkingBudget {
		return llmcontracts.ReasoningConfig{}, false
	}
	return llmcontracts.ReasoningConfig{Enabled: true, BudgetTokens: budget, BetasHeader: anthropic.InterleavedThinkingBetaHeader}, true
}
