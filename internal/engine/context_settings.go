package engine

import (
	"fmt"

	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/tools"
)

// Keep the catalog, validators, policy, hooks and journal keyed by canonical
// names. Only the provider's definitions and replayed tool_use blocks carry
// aliases. Check collisions against all registered tools before filtering.
func (x *execution) prepareAliases(catalog []tools.Tool) error {
	for name, override := range x.definition.ContextSettings.ToolOverrides {
		if override.Name != "" {
			if x.aliases == nil {
				x.aliases = make(map[string]string)
			}
			x.aliases[override.Name] = name
		}
	}
	if x.aliases != nil {
		for _, t := range catalog {
			if _, collision := x.aliases[t.Name]; collision {
				return fmt.Errorf("agent.md context_settings: tool alias %q conflicts with a registered tool", t.Name)
			}
		}
	}
	return nil
}

func (x *execution) canonicalName(name string) string {
	if canonical, ok := x.aliases[name]; ok {
		return canonical
	}
	return name
}

// historyView is ephemeral. Compaction and the journal retain the full
// history, so switching profiles can restore earlier turns. Never split a
// tool call from its result, or discard the latest in-turn host context.
func (x *execution) historyView() ([]llmtypes.ChatMessage, []string) {
	remaining := x.definition.ContextSettings.HistoryTurns
	if remaining <= 0 {
		return x.messages, x.messageIDs
	}
	for i := len(x.messages) - 1; i >= 0; i-- {
		if x.messageIDs[i] == "" || !ownerMessage(x.messages[i]) {
			continue
		}
		remaining--
		if remaining > 0 {
			continue
		}
		if i == 0 || (i == 1 && x.messageIDs[0] == "") {
			break
		}
		text := "[Earlier messages omitted by the history window.]"
		if x.messageIDs[0] == "" {
			text = x.messages[0].Content + "\n\n" + text
		}
		if pinned := x.compactionContext(x.messages[i:]); pinned != "" {
			text += "\n\n" + pinned
		}
		return append([]llmtypes.ChatMessage{{Role: "user", Content: text}}, x.messages[i:]...), append([]string{""}, x.messageIDs[i:]...)
	}
	return x.messages, x.messageIDs
}

func (x *execution) modelMessages() []llmtypes.ChatMessage {
	msgs := requestMessages(x.historyView())
	if x.aliases == nil {
		return msgs
	}
	out := cloneMessages(msgs)
	for _, m := range out {
		for i, block := range m.ContentBlocks {
			if block.Type == "tool_use" {
				if alias := x.definition.ContextSettings.ToolOverrides[block.Name].Name; alias != "" {
					m.ContentBlocks[i].Name = alias
				}
			}
		}
	}
	return out
}
