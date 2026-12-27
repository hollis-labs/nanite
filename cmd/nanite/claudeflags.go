package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/hollis-labs/nanite/agent"
	"github.com/hollis-labs/nanite/internal/definition"
	"github.com/hollis-labs/nanite/internal/headless"
	"github.com/hollis-labs/nanite/internal/hookengine"
	"github.com/hollis-labs/substrate/module"
	"github.com/hollis-labs/substrate/modules/logging"
	"github.com/hollis-labs/substrate/modules/secrets"
	"github.com/spf13/cobra"
)

// claudeFlags are the claude -p flags Nanite accepts, so a program that drives Claude Code can
// drive Nanite with the same argv (docs/headless.md).
type claudeFlags struct {
	model, permissionMode, settings, promptTool string
	appendPrompt, appendPromptFile              string
	systemPrompt, systemPromptFile              string
	mcpConfig, addDirs, pluginDirs              []string
	settingSources                              string
	skipPermissions, strictMCP                  bool
	// changed reports a flag given on the command line, to tell --system-prompt "" from no
	// flag; nil when no command line was parsed (ACP).
	changed func(name string) bool
}

func (f *claudeFlags) register(cmd *cobra.Command) {
	fl := cmd.Flags()
	f.changed = fl.Changed
	fl.StringVar(&f.model, "model", "", "Model for this run, over host.yaml and providers.yaml's chat selection")
	fl.StringVar(&f.permissionMode, "permission-mode", "", "default, acceptEdits (accept-edits), plan, or bypassPermissions (yolo)")
	fl.BoolVar(&f.skipPermissions, "dangerously-skip-permissions", false, "Run every tool without asking (--permission-mode bypassPermissions)")
	fl.StringArrayVar(&f.mcpConfig, "mcp-config", nil, "MCP servers to add, a .mcp.json-shaped file or inline JSON; repeatable")
	fl.BoolVar(&f.strictMCP, "strict-mcp-config", false, "Use only the --mcp-config servers, not the agent directory's .mcp.json")
	fl.StringVar(&f.systemPrompt, "system-prompt", "", "Replace Nanite's base prompt with this text (\"\" for none), over settings' systemPrompt")
	fl.StringVar(&f.systemPromptFile, "system-prompt-file", "", "Like --system-prompt, from a file")
	fl.StringVar(&f.appendPrompt, "append-system-prompt", "", "Instructions added after the agent's own")
	fl.StringVar(&f.appendPromptFile, "append-system-prompt-file", "", "Like --append-system-prompt, from a file")
	fl.StringVar(&f.settings, "settings", "", "A claude settings file or inline JSON: permissions (allow, ask, deny, defaultMode, additionalDirectories), env and model are used")
	fl.StringVar(&f.promptTool, "permission-prompt-tool", "", "Ask this MCP tool (mcp__<server>__<tool>) to approve tool calls, with claude's request and reply")
	fl.StringArrayVar(&f.addDirs, "add-dir", nil, "Another directory the file tools may use; repeatable")
	fl.StringArrayVar(&f.pluginDirs, "plugin-dir", nil, "A claude plugin directory: its skills/ are offered; repeatable")
	fl.StringVar(&f.settingSources, "setting-sources", "", "Accepted for compatibility; Nanite reads only --settings")
}

// projectConfig is what workspace mode found for the workspace (workspace), least
// specific first: settings files, MCP files and skill directories that the flags then override.
// userSettings is the one of settings that is the home's (the user layer of hooks).
type projectConfig struct {
	settings, mcp, skillDirs []string
	userSettings             string
}

// managedSettings is the machine's managed settings file, like Claude Code's
// managed-settings.json: Nanite reads only its hooks, the managed layer, which no user or
// project hook overrides. A missing file has none.
var managedSettings = func() string {
	if runtime.GOOS == "darwin" {
		return "/Library/Application Support/Nanite/managed-settings.json"
	}
	return "/etc/nanite/managed-settings.json"
}()

// readManaged reads the managed layer's hooks.
func readManaged(stderr io.Writer) ([]agent.Hook, error) {
	raw, err := os.ReadFile(managedSettings) // #nosec G304 -- the machine's managed settings file, a fixed path.
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("managed settings: %w", err)
	}
	hooks, unused, err := hookengine.Parse(raw, managedSettings)
	if err != nil {
		return nil, err
	}
	var all map[string]json.RawMessage
	_ = json.Unmarshal(raw, &all)
	for k := range all {
		if k != "hooks" {
			unused = append(unused, k)
		}
	}
	if len(unused) > 0 {
		slices.Sort(unused)
		_, _ = fmt.Fprintf(stderr, "nanite: managed settings %s: not used (Nanite reads only its hooks): %s\n", managedSettings, strings.Join(unused, ", "))
	}
	return hooks, nil
}

// apply sets the flags on the agent's options, over base. It returns the gate to use when
// --permission-prompt-tool is set, and a func that releases it.
func (f *claudeFlags) apply(app *module.App, dir string, stderr io.Writer, o *agent.Options, base projectConfig) (agent.Gate, func() error, error) {
	noop := func() error { return nil }
	// Settings: each file in order, then --settings; a later one's model, mode and env win, and
	// rules and directories add up.
	var settings headless.Settings
	sources := append([]string(nil), base.settings...)
	if f.settings != "" {
		sources = append(sources, f.settings)
	}
	// Hooks: managed > user (the home's settings.json) > project (each workspace
	// .nanite/settings.json, then --settings), resolved by name; see docs/hooks.md.
	managed, err := readManaged(stderr)
	if err != nil {
		return nil, noop, err
	}
	var userHooks, projectHooks [][]agent.Hook
	// The base prompt: --system-prompt[-file], else the nearest settings file that sets one,
	// else the built-in one.
	var prompt basePrompt
	for _, src := range sources {
		one, err := headless.ReadSettings(src)
		if err != nil {
			return nil, noop, err
		}
		if len(one.Ignored) > 0 {
			_, _ = fmt.Fprintf(stderr, "nanite: settings %s: not used: %s\n", settingsName(src), strings.Join(one.Ignored, ", "))
		}
		if len(one.UnusedHooks) > 0 {
			_, _ = fmt.Fprintf(stderr, "nanite: settings %s: hook events Nanite does not fire: %s\n", settingsName(src), strings.Join(one.UnusedHooks, ", "))
		}
		if base.userSettings != "" && src == base.userSettings {
			userHooks = append(userHooks, one.Hooks)
		} else {
			projectHooks = append(projectHooks, one.Hooks)
		}
		for k, v := range one.Env {
			if err := os.Setenv(k, v); err != nil {
				return nil, noop, fmt.Errorf("settings env %s: %w", k, err)
			}
		}
		rules, err := one.Rules()
		if err != nil {
			return nil, noop, fmt.Errorf("settings %s: %w", settingsName(src), err)
		}
		o.PermissionRules = append(o.PermissionRules, rules...)
		switch {
		case one.SystemPrompt != nil:
			prompt = basePrompt{text: one.SystemPrompt, source: "settings " + settingsName(src)}
		case one.SystemPromptFile != "":
			prompt = basePrompt{file: one.SystemPromptFile}
		}
		settings.Model = firstNonEmpty(one.Model, settings.Model)
		settings.Permissions.DefaultMode = firstNonEmpty(one.Permissions.DefaultMode, settings.Permissions.DefaultMode)
		settings.Permissions.AdditionalDirectories = append(settings.Permissions.AdditionalDirectories, one.Permissions.AdditionalDirectories...)
	}
	if o.Hooks, err = hookengine.Resolve([][]agent.Hook{managed}, userHooks, projectHooks); err != nil {
		return nil, noop, fmt.Errorf("settings hooks: %w", err)
	}
	o.Model = firstNonEmpty(f.model, settings.Model)
	mode := firstNonEmpty(f.permissionMode, settings.Permissions.DefaultMode)
	if f.skipPermissions {
		mode = "bypassPermissions"
	}
	if o.PermissionMode, err = headless.PermissionMode(mode); err != nil {
		return nil, noop, err
	}
	mcpFiles := f.mcpConfig
	if !f.strictMCP {
		mcpFiles = append(append([]string(nil), base.mcp...), f.mcpConfig...)
	}
	mcp, err := headless.ReadMCPConfig(mcpFiles)
	if err != nil {
		return nil, noop, err
	}
	o.MCPServers, o.StrictMCP = mcp.Servers, f.strictMCP
	switch {
	case f.systemPromptSet() && f.systemPromptFile != "":
		return nil, noop, errors.New("--system-prompt and --system-prompt-file cannot be used together")
	case f.systemPromptSet():
		prompt = basePrompt{text: &f.systemPrompt, source: "--system-prompt"}
	case f.systemPromptFile != "":
		prompt = basePrompt{file: f.systemPromptFile}
	}
	if o.BasePrompt, o.BasePromptSource, err = prompt.resolve(); err != nil {
		return nil, noop, err
	}
	if f.appendPrompt != "" {
		o.Instructions = append(o.Instructions, f.appendPrompt)
	}
	if f.appendPromptFile != "" {
		b, err := os.ReadFile(f.appendPromptFile) // #nosec G304 -- named on the command line.
		if err != nil {
			return nil, noop, fmt.Errorf("--append-system-prompt-file: %w", err)
		}
		o.Instructions = append(o.Instructions, string(b))
	}
	for _, d := range append(append([]string(nil), f.addDirs...), settings.Permissions.AdditionalDirectories...) {
		abs, err := filepath.Abs(d)
		if err != nil {
			return nil, noop, err
		}
		o.AddDirs = append(o.AddDirs, abs)
	}
	o.AddSkillDirs = append(o.AddSkillDirs, base.skillDirs...)
	for _, d := range f.pluginDirs {
		skills := filepath.Join(d, "skills")
		if info, err := os.Stat(skills); err == nil && info.IsDir() {
			o.AddSkillDirs = append(o.AddSkillDirs, skills)
		}
	}
	if f.promptTool == "" {
		return nil, noop, nil
	}
	// The tool's server comes from --mcp-config, else the agent directory's .mcp.json.
	servers := mcp
	if _, ok := servers.Servers[promptServer(f.promptTool)]; !ok && !f.strictMCP {
		if snap, err := definition.LoadAgentDir(dir); err == nil {
			servers = snap.MCP
		}
	}
	value, _ := app.Value(logging.Key)
	logger, _ := value.(*slog.Logger)
	gate, err := headless.NewPromptGate(f.promptTool, servers, dir, secrets.Resolver(app), logger)
	if err != nil {
		return nil, noop, err
	}
	return gate, gate.Close, nil
}

// systemPromptSet reports whether --system-prompt was given, "" included.
func (f *claudeFlags) systemPromptSet() bool {
	return f.changed != nil && f.changed("system-prompt")
}

// basePrompt is where the base prompt comes from: text (nil for the built-in one) or a file.
type basePrompt struct {
	text         *string
	file, source string
}

// resolve returns the base prompt for agent.Options: nil for the built-in one, and its label.
func (b basePrompt) resolve() (*string, string, error) {
	if b.file == "" {
		return b.text, b.source, nil
	}
	raw, err := os.ReadFile(b.file) // #nosec G304 -- named on the command line or in a settings file.
	if err != nil {
		return nil, "", fmt.Errorf("system prompt file: %w", err)
	}
	text := string(raw)
	return &text, "file " + b.file, nil
}

// settingsName is a settings source as messages name it: inline JSON or a file path.
func settingsName(src string) string {
	if strings.HasPrefix(strings.TrimSpace(src), "{") {
		return "(inline)"
	}
	return src
}

func promptServer(tool string) string {
	rest, _ := strings.CutPrefix(tool, "mcp__")
	server, _, _ := strings.Cut(rest, "__")
	return server
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

var errPromptToolInteractive = errors.New("--permission-prompt-tool works with -p; the terminal asks you itself")
