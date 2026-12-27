package acpagent

import (
	"context"
	"encoding/json"
	"errors"

	acp "github.com/hollis-labs/libs/agent/acp"
	"github.com/hollis-labs/nanite/chatrunner"
	"github.com/hollis-labs/nanite/internal/engine"
)

// The session config options. Their ids are fixed: Tether builds its
// adapter profile from them.
const (
	// ConfigModel is the chat model (category model, select). Its values are
	// the agent's models (agent.ChoiceState.Models).
	ConfigModel = "model"
	// ConfigEffort is the reasoning effort (category thought_level, select):
	// low, medium or high, or EffortDefault.
	ConfigEffort = "effort"
	// EffortDefault is the effort value of a session that has chosen none:
	// the agent's effort, or none sent, so the model reasons as it does by
	// default. Setting it clears the session's choice.
	EffortDefault = "default"
)

var effortNames = map[string]string{
	EffortDefault:       "Default",
	engine.EffortLow:    "Low",
	engine.EffortMedium: "Medium",
	engine.EffortHigh:   "High",
}

var effortHelp = map[string]string{
	EffortDefault:       "The agent's or the model's own",
	engine.EffortLow:    "Least reasoning",
	engine.EffortMedium: "Moderate reasoning",
	engine.EffortHigh:   "Most reasoning",
}

// configOptions are the session's options for st.
func configOptions(st engine.ChoiceState) []acp.ConfigOption {
	model := acp.ConfigOption{ID: ConfigModel, Name: "Model", Description: "The model the session's turns use",
		Category: "model", Type: "select", CurrentValue: jsonString(st.Model)}
	for _, m := range st.Models {
		model.Options = append(model.Options, acp.ConfigOptionValue{Value: m, Name: m})
	}
	current := st.Effort
	if st.Chosen.Effort == "" {
		current = EffortDefault
	}
	effort := acp.ConfigOption{ID: ConfigEffort, Name: "Effort", Description: "How much the model reasons before it answers",
		Category: "thought_level", Type: "select", CurrentValue: jsonString(current)}
	for _, e := range append([]string{EffortDefault}, st.Efforts...) {
		effort.Options = append(effort.Options, acp.ConfigOptionValue{Value: e, Name: effortNames[e], Description: effortHelp[e]})
	}
	return []acp.ConfigOption{model, effort}
}

func jsonString(s string) json.RawMessage {
	raw, _ := json.Marshal(s)
	return raw
}

// choicer is the part of agent.Conversation the config options use.
type choicer interface {
	Choices(ctx context.Context) (engine.ChoiceState, error)
	SetChoices(ctx context.Context, c engine.Choices) error
}

// conversation is the session's conversation, on its runner (opened if
// another session of the same state had it). It does not wait for a running
// turn: a choice applies from the next one.
func (a *Agent) conversation(ctx context.Context, s *session) (choicer, error) {
	r, err := a.open(ctx, s, true)
	if err != nil {
		return nil, err
	}
	return conversationOf(ctx, r, s.id)
}

func conversationOf(ctx context.Context, r *chatrunner.Runner, id string) (choicer, error) {
	c, err := r.Agent().Conversation(ctx, r.ConversationOf(id))
	if err != nil {
		return nil, err
	}
	return c, nil
}

// sessionState is what session/new, load and resume answer with besides
// the id: the config options.
type sessionState struct {
	config []acp.ConfigOption
}

func stateOf(ctx context.Context, c choicer) (sessionState, error) {
	st, err := c.Choices(ctx)
	if err != nil {
		return sessionState{}, err
	}
	return sessionState{config: configOptions(st)}, nil
}

// SetConfigOption implements acp.ConfigOptionSetter: model or effort, from
// the next turn, kept with the conversation (so load and resume find it).
// An unknown option or value is -32602 and changes nothing. The answer and a
// config_option_update carry every option.
func (a *Agent) SetConfigOption(ctx context.Context, as *acp.Session, req acp.SetConfigOptionRequest) (acp.SetConfigOptionResponse, error) {
	var value string
	if err := json.Unmarshal(req.Value, &value); err != nil {
		return acp.SetConfigOptionResponse{}, acp.ErrInvalidParams("config option " + req.ConfigID + " takes a string value")
	}
	s, err := a.session(as.ID())
	if err != nil {
		return acp.SetConfigOptionResponse{}, err
	}
	c, err := a.conversation(ctx, s)
	if err != nil {
		return acp.SetConfigOptionResponse{}, err
	}
	st, err := c.Choices(ctx)
	if err != nil {
		return acp.SetConfigOptionResponse{}, err
	}
	chosen := st.Chosen
	switch req.ConfigID {
	case ConfigModel:
		chosen.Model = value
	case ConfigEffort:
		chosen.Effort = value
		if value == EffortDefault {
			chosen.Effort = ""
		}
	default:
		return acp.SetConfigOptionResponse{}, acp.ErrInvalidParams("unknown config option " + req.ConfigID)
	}
	if err := c.SetChoices(ctx, chosen); err != nil {
		if errors.Is(err, engine.ErrInvalidChoice) {
			return acp.SetConfigOptionResponse{}, acp.ErrInvalidParams(err.Error())
		}
		return acp.SetConfigOptionResponse{}, err
	}
	if st, err = c.Choices(ctx); err != nil {
		return acp.SetConfigOptionResponse{}, err
	}
	options := configOptions(st)
	if err := as.Update(ctx, acp.ConfigOptionsChanged(options)); err != nil {
		return acp.SetConfigOptionResponse{}, err
	}
	return acp.SetConfigOptionResponse{ConfigOptions: options}, nil
}
