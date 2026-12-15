package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hollis-labs/nanite/agent"
	"github.com/hollis-labs/nanite/internal/store"
	"github.com/hollis-labs/nanite/workspace"
)

// Workspace mode: `nanite` run in a directory that is not an agent directory, without -C, works
// the way claude and codex do (workspace, docs/workspace.md). The global home
// (NANITE_HOME, default ~/.nanite) is the agent directory; the current directory is the
// workspace; each session keeps its state under home/projects/<workspace>/<session id>/.

// wsMode is a workspace-mode run.
type wsMode struct {
	home, workspace, userHome string
	session                   string // the conversation id; also the state directory's name
	dataDir                   string
	project                   workspace.Project
	instructions              []workspace.Layer
}

// detectWorkspace decides the mode before the app starts (it needs the state directory). It
// returns nil for an agent-directory run: -C given, or the directory is one.
func detectWorkspace(dirGiven bool, dir string, args []string, stderr io.Writer) (*wsMode, error) {
	if dirGiven || workspace.IsAgentDir(dir) {
		return nil, nil
	}
	home, err := workspace.Home()
	if err != nil {
		return nil, fmt.Errorf("nanite home: %w", err)
	}
	wrote, err := workspace.EnsureHome(home, workspace.DefaultAgent, workspace.DefaultHost)
	if err != nil {
		return nil, fmt.Errorf("nanite home %s: %w", home, err)
	}
	if len(wrote) > 0 {
		_, _ = fmt.Fprintf(stderr, "nanite: set up %s (%s); put your own instructions in %s\n", home,
			strings.Join(baseNames(wrote), ", "), filepath.Join(home, "AGENTS.md"))
	}
	userHome, _ := os.UserHomeDir()
	w := &wsMode{home: home, workspace: dir, userHome: userHome}
	switch {
	case flagValue(args, "--session-id") != "":
		w.session = flagValue(args, "--session-id")
	case flagValue(args, "--resume") != "" || flagValue(args, "--discard") != "":
		w.session = firstNonEmpty(flagValue(args, "--resume"), flagValue(args, "--discard"))
		d, err := workspace.SessionDir(home, dir, w.session)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(d); err != nil { // #nosec G703 -- SessionDir refuses ids with separators or dot names
			return nil, fmt.Errorf("no session %s in this workspace (%s)", w.session, dir)
		}
	case hasFlag(args, "--continue"):
		if w.session, err = workspace.LatestSession(home, dir); err != nil {
			return nil, err
		}
	}
	if w.session == "" {
		w.session = store.NewID(time.Now().UTC())
	}
	if w.dataDir, err = workspace.SessionDir(home, dir, w.session); err != nil {
		return nil, err
	}
	if w.instructions, err = workspace.Instructions(home, dir, userHome); err != nil {
		return nil, err
	}
	w.project = workspace.FindProject(home, dir, userHome)
	return w, nil
}

// options sets a workspace run's agent options, before the claude flags' (which come last).
func (w *wsMode) options(o *agent.Options) {
	o.DataDir, o.WorkDir, o.HideDir = w.dataDir, w.workspace, true
	var layered []string
	for _, l := range w.instructions {
		layered = append(layered, l.Text)
	}
	o.Instructions = append(layered, o.Instructions...)
}

func baseNames(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = filepath.Base(p)
	}
	return out
}

// flagValue is the value of --name in args ("--name v" or "--name=v"), "" when absent.
func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == "--" {
			return ""
		}
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v
		}
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == name || a == name+"=true" {
			return true
		}
	}
	return false
}

// projectConfig is the workspace's configuration files, as the flags see them.
func (w *wsMode) projectConfig() projectConfig {
	return projectConfig{settings: w.project.Settings, mcp: w.project.MCP, skillDirs: w.project.SkillDirs,
		userSettings: filepath.Join(w.home, "settings.json")}
}
