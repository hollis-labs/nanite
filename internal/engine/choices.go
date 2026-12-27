package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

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

// Choices are a conversation's runtime choices: the chat model and the
// reasoning effort its turns use, and the permission mode its tool calls
// are decided in. "" leaves the agent's own.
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
	Model   string
	Models  []string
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
	sel, models := e.models(def)
	mode, err := authoredMode(def.Snapshot.Profile.Permissions.Mode, def.Rules)
	if err != nil {
		return ChoiceState{}, err
	}
	st := ChoiceState{Model: sel.Model, Models: models, Effort: e.defaultEffort(), Efforts: slices.Clone(Efforts),
		Mode: mode, Modes: slices.Clone(Modes), Chosen: chosen}
	if chosen.PermissionMode != "" {
		st.Mode = chosen.PermissionMode
	}
	if chosen.Model != "" {
		st.Model = chosen.Model
		if !slices.Contains(st.Models, chosen.Model) {
			st.Models = append(st.Models, chosen.Model)
		}
	}
	if chosen.Effort != "" {
		st.Effort = chosen.Effort
	}
	return st, nil
}

// SetChoices replaces a conversation's runtime choices. A model, effort or
// mode outside the offered values is ErrInvalidChoice and changes nothing.
// The next turn uses the model and effort; a running turn keeps what it
// started with. The permission mode applies from the next tool decision,
// in a running turn too, and to the conversation's subtasks.
func (e *Engine) SetChoices(ctx context.Context, conversation string, c Choices) error {
	if _, err := e.cfg.Store.Conversation(ctx, conversation); err != nil {
		return err
	}
	if c.PermissionMode != "" && !slices.Contains(Modes, c.PermissionMode) {
		return fmt.Errorf("%w: permission mode %q (want one of %v)", ErrInvalidChoice, c.PermissionMode, Modes)
	}
	if c.Effort != "" && !slices.Contains(Efforts, c.Effort) {
		return fmt.Errorf("%w: effort %q (want one of %v)", ErrInvalidChoice, c.Effort, Efforts)
	}
	if c.Model != "" {
		def, err := e.chatDefinition()
		if err != nil {
			return err
		}
		if _, models := e.models(def); !slices.Contains(models, c.Model) {
			return fmt.Errorf("%w: model %q (want one of %v)", ErrInvalidChoice, c.Model, models)
		}
	}
	prev, err := e.chosen(ctx, conversation)
	if err != nil {
		return err
	}
	if err := e.cfg.Store.SetSetting(ctx, conversation, settingChoiceModel, c.Model); err != nil {
		return err
	}
	if err := e.cfg.Store.SetSetting(ctx, conversation, settingChoiceEffort, c.Effort); err != nil {
		// Put the model back: a choice is set whole or not at all.
		return errors.Join(err, e.cfg.Store.SetSetting(context.WithoutCancel(ctx), conversation, settingChoiceModel, prev.Model))
	}
	if err := e.cfg.Store.SetSetting(ctx, conversation, settingChoiceMode, c.PermissionMode); err != nil {
		bg := context.WithoutCancel(ctx)
		return errors.Join(err, e.cfg.Store.SetSetting(bg, conversation, settingChoiceModel, prev.Model),
			e.cfg.Store.SetSetting(bg, conversation, settingChoiceEffort, prev.Effort))
	}
	e.modes.set(conversation, c.PermissionMode)
	return nil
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
	return def, err
}

// models is the chat selection and the models a conversation may choose:
// the selected one, those the agent names for the same provider (its uses
// and subtask variants), the host's Models, and the current models of a
// built-in provider.
func (e *Engine) models(def definition.Definition) (authored.Selection, []string) {
	sel, ok := def.Use[authored.UseChat]
	if !ok {
		sel = authored.Selection{Provider: def.Runtime.Provider, Model: def.Runtime.Model}
	}
	var out []string
	add := func(m string) {
		if m != "" && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	add(sel.Model)
	for _, use := range slices.Sorted(maps.Keys(def.Use)) {
		if u := def.Use[use]; u.Provider == sel.Provider {
			add(u.Model)
		}
	}
	if variants, err := subagent.Load(e.cfg.Dir); err == nil {
		for _, name := range slices.Sorted(maps.Keys(variants)) {
			if v := variants[name]; v.Provider == "" || v.Provider == sel.Provider {
				add(v.Model)
			}
		}
	}
	for _, m := range e.cfg.Models {
		add(m)
	}
	for _, m := range knownModels[sel.Provider] {
		add(m)
	}
	return sel, out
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
