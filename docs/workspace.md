# Working in any directory

Run `nanite` in a directory that is not an agent directory, without `-C`, and it works the way
`claude` and `codex` do: the directory is the **workspace**, and the agent is Nanite's global
**home**.

```sh
cd ~/code/my-app
nanite                                   # the terminal
nanite -p "Why does the build fail?"     # one prompt
nanite -p --continue "And now?"          # the latest session in this workspace
```

An agent directory (one with `agent.md` and `host.yaml`) still runs as before, and so does
`-C <dir>` (also `--agent-dir <dir>`). See [Agent directory](agent-directory.md).

## The home

The home is `$NANITE_HOME`, by default `~/.nanite`. It is an agent directory: `agent.md`,
`host.yaml`, `.mcp.json`, `permissions.yaml`, `skills/` and the rest work as they do in any agent
directory. The first time Nanite needs it, it writes the files the home lacks (`agent.md`, Nanite's
built-in base, and `host.yaml`) and says so on stderr. It never overwrites a file you have.

Put your own standing instructions in `~/.nanite/AGENTS.md`. You need not touch `agent.md`.

The file tools work in the workspace (and any `--add-dir`), not in the home: the agent cannot
change its own definition, permissions or other sessions' state.

## Instructions

The agent reads, in this order, each one more specific than the last:

1. `agent.md`'s instructions (the Agent slot): the home's own, or Nanite's built-in base.
2. `~/.nanite/AGENTS.md`.
3. For each directory from the outermost down to the workspace, its `AGENTS.md`, or its
   `CLAUDE.md` when it has no `AGENTS.md`. The walk starts below your home directory (`$HOME`
   itself is not read) when the workspace is under it, and at `/` when it is not.
4. `--append-system-prompt` and `--append-system-prompt-file`.

These all add to Nanite's base prompt, which comes first. To replace the base prompt itself, use
`--system-prompt <text>` or `--system-prompt-file <path>` (`--system-prompt ""` for none), or set
`systemPrompt` or `systemPromptFile` in a settings file (below). The flag wins, then the nearest
settings file that sets one, then the [home agent’s model rules](agent-directory.md#base-prompts-and-sampling), then the built-in base prompt.

Files are read when a session starts and are at most 1 MiB each.

## Project settings

A directory between `$HOME` and the workspace can hold:

| File | What it sets |
| --- | --- |
| `.nanite/settings.json` | `model`, `permissions` (`allow`, `ask`, `deny` in claude's rule syntax, `defaultMode`, `additionalDirectories`), `env`, `hooks` ([hooks](hooks.md)), and `systemPrompt` or `systemPromptFile` (relative to the file's directory) to replace the base prompt: the same keys as `--settings` |
| `.mcp.json` | MCP servers, in claude's shape |
| `.nanite/skills/<name>/SKILL.md` | Nanite skills |
| `.agents/skills/<name>/SKILL.md`, `.claude/skills/<name>/SKILL.md` | fallback skill directories |

`~/.nanite/settings.json` is the global settings file. The closest directory wins: settings are
applied home first, then from the outermost directory in, so a nearer `model` or `defaultMode`
(or `systemPrompt` / `systemPromptFile`) replaces a farther one, while permission rules and additional directories add up (deny, then ask,
then allow, as always). A nearer `.mcp.json` server replaces one of the same name, and the home's
`.mcp.json` comes under all of them. The command line comes last: `--model`, `--permission-mode`,
`--settings`, `--mcp-config` (with `--strict-mcp-config`, only these servers) and the rest win
over the files.

## Rendered seats and embedding

Within one directory, Nanite resolves a skill name in `.nanite/skills` first,
then `.agents/skills`, then `.claude/skills`. The closest project directory
wins across layers. An authored skill in the agent directory always wins.
Use ordinary directories and files for the rendered copies.

Render Nanite hooks and translated permissions into the seat’s
`.nanite/settings.json`. Render trusted subtask definitions into
`$NANITE_HOME/variants/<name>.md` using the [variant format](agent-directory.md#subtask-variants).
Use a dedicated home per seat for isolation. Nanite does not load
`.claude/settings.json` or `.claude/agents/` automatically. Review the
commands, permissions, and MCP servers in a rendered seat before running it.

Embedders can import `github.com/hollis-labs/nanite/workspace` for the CLI's
defaults and discovery logic. Provide absolute paths and a session ID.
This example keeps the host in charge of the policy and tool configuration.

```go
func seatOptions(home, cwd, userHome, id string) (agent.Options, error) {
    if _, err := workspace.EnsureHome(home, workspace.DefaultAgent, workspace.DefaultHost); err != nil {
        return agent.Options{}, err
    }
    data, err := workspace.SessionDir(home, cwd, id)
    if err != nil {
        return agent.Options{}, err
    }
    layers, err := workspace.Instructions(home, cwd, userHome)
    if err != nil {
        return agent.Options{}, err
    }
    project := workspace.FindProject(home, cwd, userHome)
    opts := agent.Options{Dir: home, WorkDir: cwd, DataDir: data, HideDir: true,
        AddSkillDirs: project.SkillDirs, GlobalSkillsDir: "-"}
    for _, l := range layers {
        opts.Instructions = append(opts.Instructions, l.Text)
    }
    return opts, nil
}
```

`GlobalSkillsDir: "-"` excludes unrelated user skills from isolated trials.
`FindProject` also lists settings and MCP files. The example leaves those
unapplied. Configure the desired permissions, hooks, providers, and tools
on the returned options before calling `agent.Open`.

## Sessions

Each session keeps its state in its own directory,
`~/.nanite/projects/<workspace>/<session id>/` (the workspace path with `/` and other separators
turned into `-`): its conversation, traces and event log. A session is one conversation whose id
is the session id.

- A plain run starts a new session.
- `--continue` picks up the workspace's most recent session (a new one if it has none).
- `--resume <id>` and `--session-id <id>` name one; `--resume` fails for an id this workspace has
  no session for, and `--session-id` creates it.
- Several sessions in one workspace can run at once.

Sessions do not share memory yet: history search and notes are per session. A shared per-project
store is planned.

`nanite stop --all` applies to agent-directory runs; stop a workspace session with Ctrl-C or, run
headless, an interrupt.
