package definition

import (
	"os"
	"path/filepath"

	"github.com/hollis-labs/libs/agent/agentdir"
	"github.com/hollis-labs/nanite/internal/authored"
	"github.com/hollis-labs/nanite/internal/provider"
	"github.com/hollis-labs/nanite/internal/provider/sampling"
)

type Context struct{ Name, Text string }

type Definition struct {
	// SkippedSkills are skills of the agent directory's skills/ or of the
	// global or host skills directories that could not be loaded; the session
	// runs without them.
	SkippedSkills   []SkippedSkill
	ContextSettings authored.ContextSettings
	Sampling        *sampling.Settings
	Snapshot        agentdir.Snapshot
	Runtime         agentdir.Runtime
	BasePrompts     []authored.BasePrompt
	Skills          map[string]agentdir.SkillRef
	GlobalSkills    map[string]agentdir.SkillRef
	Context         []Context
	Rules           []byte
	// Providers are the named providers from providers.yaml.
	Providers map[string]provider.Spec
	// Use selects a provider and model per use (chat, summarizer, subtask, desk)
	// from providers.yaml. A use not listed falls back to chat; chat not
	// listed uses host.yaml's runtime.provider and runtime.model.
	Use map[string]authored.Selection
	// Identity is identity.yaml, nil without one. The agent reads it when it
	// opens; loading it here validates it with the rest.
	Identity *authored.Identity
}

func Load(dir, globalSkillsDir string) (Definition, error) {
	snap, err := LoadAgentDir(dir)
	if err != nil {
		return Definition{}, err
	}
	out := Definition{Snapshot: snap, Runtime: snap.Profile.Runtime, Skills: make(map[string]agentdir.SkillRef), GlobalSkills: make(map[string]agentdir.SkillRef)}
	out.SkippedSkills = skippedSkills(snap.SkippedSkills, "", "")
	if out.ContextSettings, err = authored.LoadContextSettings(snap.Definition); err != nil {
		return Definition{}, err
	}
	if out.BasePrompts, err = authored.LoadBasePrompts(snap); err != nil {
		return Definition{}, err
	}
	if out.Sampling, err = sampling.FromDefinition(snap.Definition); err != nil {
		return Definition{}, err
	}
	providers, err := authored.LoadProviders(dir)
	if err != nil {
		return Definition{}, err
	}
	out.Providers, out.Use = providers.Named, providers.Use
	identity, ok, err := authored.LoadIdentity(dir)
	if err != nil {
		return Definition{}, err
	}
	if ok {
		out.Identity = &identity
	}
	if out.Runtime.Provider == "" {
		out.Runtime.Provider = "anthropic"
	}
	if out.Runtime.Model == "" {
		out.Runtime.Model = os.Getenv("NANITE_DEFAULT_MODEL")
		if out.Runtime.Model == "" {
			out.Runtime.Model = "claude-sonnet-5-5"
		}
	}
	// runtime.max_steps has no default: zero means the turn has no step
	// limit and only the engine's runaway ceiling applies.
	if out.Runtime.ToolConcurrency == 0 {
		out.Runtime.ToolConcurrency = 4
	}
	if globalSkillsDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return Definition{}, err
		}
		globalSkillsDir = filepath.Join(home, ".nanite", "skills")
	}
	if globalSkillsDir != "-" {
		global, skipped, err := listSkills(globalSkillsDir)
		if err != nil {
			// The directory itself cannot be read (a symlink loop, say): the
			// session runs without it (review 34232).
			skipped = append(skipped, SkippedSkill{File: globalSkillsDir, Reason: err.Error()})
		}
		out.SkippedSkills = append(out.SkippedSkills, skipped...)
		for _, ref := range global {
			out.Skills[ref.Name] = ref
			out.GlobalSkills[ref.Name] = ref
		}
	}
	for _, ref := range snap.Skills {
		out.Skills[ref.Name] = ref
	}
	for _, file := range snap.Context {
		out.Context = append(out.Context, Context{Name: file.Name, Text: file.Body})
	}
	out.Rules = snap.PermissionsRaw
	return out, nil
}
