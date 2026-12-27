package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"

	acp "github.com/hollis-labs/libs/agent/acp"
	"github.com/hollis-labs/libs/agent/agentdir"
	"github.com/hollis-labs/nanite/agent"
	"github.com/hollis-labs/nanite/chatrunner"
	"github.com/hollis-labs/nanite/internal/acpagent"
	"github.com/hollis-labs/nanite/workspace"
	"github.com/hollis-labs/substrate/module"
	"github.com/hollis-labs/substrate/modules/logging"
	"github.com/hollis-labs/substrate/modules/policy"
	"github.com/hollis-labs/substrate/modules/secrets"
	"github.com/spf13/cobra"
)

const acpUsage = `usage: nanite acp [-C <agent-directory>]

Serves Nanite as an ACP agent (Agent Client Protocol v1) on stdin and stdout
(docs/acp.md). With -C every session runs that agent directory, in the
session's cwd. Without it, a session whose cwd is an agent directory runs that
agent; any other cwd is a workspace, run by the Nanite home (NANITE_HOME,
default ~/.nanite) as the CLI's workspace mode does.`

// acpCommand lists `nanite acp` in the root's help. runArgs serves acp before
// the root runs (each ACP session picks its own agent), so this command
// never runs; `nanite help acp` shows acpUsage.
func acpCommand() *cobra.Command {
	return &cobra.Command{Use: "acp [-C <agent-directory>]", Short: "Serve Nanite as an ACP agent on stdin and stdout (docs/acp.md)",
		Long: acpUsage, Args: cobra.ArbitraryArgs, DisableFlagParsing: true,
		// Never reached: runArgs serves acp first. A RunE lists it under
		// Available Commands rather than as a help topic.
		RunE: func(cmd *cobra.Command, args []string) error {
			return runACP(cmd.Context(), ".", false, args)
		}}
}

// runACP serves `nanite acp`. Standard output carries the protocol only: the
// rest of the process writes to standard error.
func runACP(ctx context.Context, dir string, dirGiven bool, args []string) error {
	if hasHelpFlag(args) {
		_, err := fmt.Fprintln(os.Stdout, acpUsage)
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("nanite acp takes no arguments besides -C (got %q); see nanite acp --help", args)
	}
	restore, err := useConfigFile(false)
	if err != nil {
		return err
	}
	defer restore()
	h := &acpHost{stderr: os.Stderr}
	if dirGiven {
		if _, err := agentdir.Load(dir); err != nil {
			return fmt.Errorf("load agent directory: %w", err)
		}
		h.agentDir = dir
	}
	started, err := start(ctx, "")
	if err != nil {
		return err
	}
	defer func() { _ = started.Stop(context.Background()) }()
	h.app = started.App
	out := os.Stdout
	os.Stdout = os.Stderr
	defer func() { os.Stdout = out }()
	a := acpagent.New(h)
	srv := acp.NewServer(a, acpagent.Options(naniteVersion()))
	err = srv.Serve(ctx, acp.NewStdioTransport(os.Stdin, out))
	return errors.Join(ignoreEOF(err), a.Close())
}

func ignoreEOF(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// acpHost places `nanite acp` sessions as the CLI places its runs: an agent
// directory (-C, or a session cwd that is one) keeps every session in its
// .nanite store; a workspace keeps each in the home's
// projects/<workspace>/<session id>/, the CLI's --session-id directory.
type acpHost struct {
	app      *module.App
	agentDir string // -C
	stderr   io.Writer
}

// mode is where one session runs: the agent directory, and the workspace
// mode run when it is the home.
func (h *acpHost) mode(id, cwd string) (string, *wsMode, error) {
	if h.agentDir != "" {
		return h.agentDir, nil, nil
	}
	if workspace.IsAgentDir(cwd) {
		return cwd, nil, nil
	}
	home, err := workspace.Home()
	if err != nil {
		return "", nil, fmt.Errorf("nanite home: %w", err)
	}
	userHome, _ := os.UserHomeDir()
	ws := &wsMode{home: home, workspace: cwd, userHome: userHome, session: id}
	if ws.dataDir, err = workspace.SessionDir(home, cwd, id); err != nil {
		return "", nil, err
	}
	return home, ws, nil
}

// StateKey implements acpagent.Host: the session's data directory.
func (h *acpHost) StateKey(id, cwd string) (string, error) {
	dir, ws, err := h.mode(id, cwd)
	if err != nil {
		return "", err
	}
	if ws != nil {
		return ws.dataDir, nil
	}
	return filepath.Join(dir, ".nanite"), nil
}

// Open implements acpagent.Host.
func (h *acpHost) Open(ctx context.Context, id, cwd string, servers []acp.MCPServer, create bool) (*chatrunner.Runner, error) {
	dir, ws, err := h.mode(id, cwd)
	if err != nil {
		return nil, err
	}
	if ws != nil {
		if !create {
			if _, err := os.Stat(ws.dataDir); err != nil { // #nosec G703 -- SessionDir refuses ids with separators or dot names
				return nil, acpagent.ErrNoSession
			}
		}
		wrote, err := workspace.EnsureHome(ws.home, workspace.DefaultAgent, workspace.DefaultHost)
		if err != nil {
			return nil, fmt.Errorf("nanite home %s: %w", ws.home, err)
		}
		if len(wrote) > 0 {
			_, _ = fmt.Fprintf(h.stderr, "nanite: set up %s\n", ws.home)
		}
		if ws.instructions, err = workspace.Instructions(ws.home, cwd, ws.userHome); err != nil {
			return nil, err
		}
		ws.project = workspace.FindProject(ws.home, cwd, ws.userHome)
	}
	gw, err := gatewaySettings(h.app)
	if err != nil {
		return nil, err
	}
	value, _ := h.app.Value(logging.Key)
	logger, _ := value.(*slog.Logger)
	// As the CLI opens its agent (openAgent), less the substrate store: each
	// session's agent opens the store in its own data directory.
	o := agent.Options{Dir: dir, DecisionID: os.Getenv("NANITE_DECISION_ID"), WorkDir: cwd, Logger: logger, Builtins: agent.AllBuiltins(), TraceFiles: true, KeyProbe: keyHas(h.app),
		Secrets: secrets.Resolver(h.app), PDP: appPDP{policy.From(h.app)}, Gateway: gw}
	var base projectConfig
	if ws != nil {
		base = ws.projectConfig()
	}
	// The project's settings, MCP files and skills as the CLI reads them with
	// no flags; permission prompts go to the client (the runner's gate).
	var none claudeFlags
	if _, _, err := none.apply(h.app, dir, h.stderr, &o, base); err != nil {
		return nil, err
	}
	// The client's servers come last: one of the same name replaces the
	// agent's or the project's.
	if len(servers) > 0 {
		o.MCPServers = maps.Clone(o.MCPServers)
		if o.MCPServers == nil {
			o.MCPServers = map[string]agent.MCPServer{}
		}
		for _, s := range servers {
			o.MCPServers[s.Name] = mcpServer(s)
		}
	}
	if ws != nil {
		ws.options(&o)
	}
	return chatrunner.Open(ctx, chatrunner.Options{Agent: o})
}

// mcpServer is an ACP MCP server in .mcp.json's shape.
func mcpServer(s acp.MCPServer) agent.MCPServer {
	pairs := func(nv []acp.NameValue) map[string]string {
		if len(nv) == 0 {
			return nil
		}
		m := make(map[string]string, len(nv))
		for _, p := range nv {
			m[p.Name] = p.Value
		}
		return m
	}
	if s.IsStdio() {
		return agent.MCPServer{Type: "stdio", Command: s.Command, Args: s.Args, Env: pairs(s.Env)}
	}
	return agent.MCPServer{Type: s.Type, URL: s.URL, Headers: pairs(s.Headers)}
}
