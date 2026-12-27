package acpagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	acp "github.com/hollis-labs/libs/agent/acp"
	"github.com/hollis-labs/nanite/chatrunner"
	"github.com/hollis-labs/nanite/internal/engine"
)

// The session config options. Their ids are fixed: Tether builds its
// adapter profile from them.
const (
	// ConfigModel is the chat model (category model, select). Its values are
	// "<provider>/<model>" ids (agent.ChoiceState.Models); setting it also
	// takes a bare model that resolves to one provider.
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
		model.Options = append(model.Options, acp.ConfigOptionValue{Value: m.ID, Name: fmt.Sprintf("%s (%s, %s)", m.Model, m.Provider, m.Wire)})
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
	UpdateChoices(ctx context.Context, update func(*engine.Choices)) (engine.ChoiceState, error)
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
// the id: the config options and the modes.
type sessionState struct {
	config []acp.ConfigOption
	modes  *acp.SessionModeState
}

func stateOf(ctx context.Context, c choicer) (sessionState, error) {
	st, err := c.Choices(ctx)
	if err != nil {
		return sessionState{}, err
	}
	return sessionState{config: configOptions(st), modes: modeState(st)}, nil
}

// The session modes are Nanite's permission modes; their ids are fixed.
var modeInfo = map[string]acp.SessionMode{
	engine.ModeDefault: {ID: engine.ModeDefault, Name: "Default",
		Description: "File edits and destructive tools ask first (session/request_permission); other tools run"},
	engine.ModeAcceptEdits: {ID: engine.ModeAcceptEdits, Name: "Accept edits",
		Description: "File edits run without asking; destructive tools and other writes ask first"},
	engine.ModePlan: {ID: engine.ModePlan, Name: "Plan",
		Description: "Read-only: any tool that is not read-only is refused"},
	engine.ModeYolo: {ID: engine.ModeYolo, Name: "Yolo",
		Description: "Every tool runs without asking, except what the agent's rules deny"},
}

func modeState(st engine.ChoiceState) *acp.SessionModeState {
	out := &acp.SessionModeState{CurrentModeID: st.Mode}
	for _, m := range st.Modes {
		out.AvailableModes = append(out.AvailableModes, modeInfo[m])
	}
	return out
}

// SetMode implements acp.ModeSetter: the session's permission mode, kept
// with the conversation, from the next tool decision (in a running turn
// too). An unknown mode is -32602. It sends current_mode_update.
func (a *Agent) SetMode(ctx context.Context, as *acp.Session, modeID string) error {
	if _, ok := modeInfo[modeID]; !ok {
		return acp.ErrInvalidParams("unknown mode " + modeID)
	}
	s, err := a.session(as.ID())
	if err != nil {
		return err
	}
	c, err := a.conversation(ctx, s)
	if err != nil {
		return err
	}
	if _, err := c.UpdateChoices(ctx, func(ch *engine.Choices) { ch.PermissionMode = modeID }); err != nil {
		if errors.Is(err, engine.ErrInvalidChoice) {
			return acp.ErrInvalidParams(err.Error())
		}
		return err
	}
	return as.Update(ctx, acp.CurrentMode(modeID))
}

// SetConfigOption implements acp.ConfigOptionSetter: model or effort, from
// the next turn, kept with the conversation (so load and resume find it).
// An unknown option or value is -32602 and changes nothing. The answer and a
// config_option_update carry every option.
func (a *Agent) SetConfigOption(ctx context.Context, as *acp.Session, req acp.SetConfigOptionRequest) (acp.SetConfigOptionResponse, error) {
	// A value is one of the option's advertised values: a non-empty string.
	// null and "" are refused rather than read as "clear" (the effort value
	// default is how to clear it).
	var value string
	if err := json.Unmarshal(req.Value, &value); err != nil || strings.TrimSpace(string(req.Value)) == "null" || value == "" {
		return acp.SetConfigOptionResponse{}, acp.ErrInvalidParams("config option " + req.ConfigID + " takes one of its values, a non-empty string")
	}
	s, err := a.session(as.ID())
	if err != nil {
		return acp.SetConfigOptionResponse{}, err
	}
	c, err := a.conversation(ctx, s)
	if err != nil {
		return acp.SetConfigOptionResponse{}, err
	}
	var update func(*engine.Choices)
	switch req.ConfigID {
	case ConfigModel:
		update = func(ch *engine.Choices) { ch.Model = value }
	case ConfigEffort:
		if value == EffortDefault {
			value = ""
		}
		update = func(ch *engine.Choices) { ch.Effort = value }
	default:
		return acp.SetConfigOptionResponse{}, acp.ErrInvalidParams("unknown config option " + req.ConfigID)
	}
	// One read-modify-write in the engine, so a concurrent set_mode or
	// another option's change is never undone. A model switch that leaves
	// the effort unsupported resets it to default: the answer and the one
	// config_option_update carry both.
	st, err := c.UpdateChoices(ctx, update)
	if err != nil {
		if errors.Is(err, engine.ErrInvalidChoice) {
			return acp.SetConfigOptionResponse{}, acp.ErrInvalidParams(err.Error())
		}
		return acp.SetConfigOptionResponse{}, err
	}
	options := configOptions(st)
	if err := as.Update(ctx, acp.ConfigOptionsChanged(options)); err != nil {
		return acp.SetConfigOptionResponse{}, err
	}
	return acp.SetConfigOptionResponse{ConfigOptions: options}, nil
}
