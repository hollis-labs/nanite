# Hooks

Nanite runs hooks written in Claude Code's settings format: a command that gets an event as
JSON on stdin and may answer on stdout. Nanite follows the harness hooks contract
(`github.com/hollis-labs/libs/harness/core/interception/hooks`): its eleven events, the JSON a
hook gets and gives back, the `allow` / `deny` / `ask` decisions, a failure mode with no
default, and managed > user > project layering. The engine is `internal/hookengine`; the events
fire in `internal/engine` (`hooks.go`).

Hooks run as subprocesses with your authority, in the workspace (the agent's working
directory), with `NANITE_PROJECT_DIR` and `CLAUDE_PROJECT_DIR` set to it. Nanite does not
sandbox them.

## Configuration

The `hooks` key of a settings file, in Claude Code's shape, plus one Nanite key:

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          { "type": "command", "command": "/usr/local/bin/conduit hook claude", "timeout": 600, "onError": "closed" }
        ]
      }
    ]
  }
}
```

| Key | Meaning |
|---|---|
| `matcher` | Which calls the group's hooks see. For the tool events, the tool's name as Claude names it (below): an exact name, a `|` or `,` list, or a regular expression (Go RE2). Empty or `*` matches every call. For SessionStart it matches the source (`startup`, `resume`), for SessionEnd the reason, for PreCompact and PostCompact the trigger (`auto`), for SubagentStart and SubagentStop the variant. UserPromptSubmit and Stop ignore it. |
| `type` | Only `command`. Any other type (`http`, `prompt`, `mcp_tool`, ...) is a configuration error naming the hook. |
| `command` | A shell command, run with `/bin/sh -c`. |
| `timeout` | Seconds; default the agent's `hook_timeout`, 60 unless set (Claude Code's default). |
| `onError` | **Required, Nanite's key.** `open` or `closed`: what a failure of this hook means. Claude Code ignores keys it does not know, so the same file still works there. |

### `onError`

The contract requires every hook to declare its failure mode and gives no default; Claude's
format has no such field. So each entry carries `"onError": "open"` or `"onError": "closed"`.

- `open`: a failed hook is ignored (logged) and the action goes on as if the hook had not run.
- `closed`: a failed hook counts as a deny.

A failure is an exit code other than 0 or 2, running past the timeout, or output that is not a
valid answer (not JSON, or an unknown decision word). Exit 2 is not a failure: it is a deliberate
deny, with stderr as the reason, whatever `onError` says.

**A hook without `onError` is a configuration error, and Nanite refuses to start**, as for any
other invalid settings. The error names the file, the event and the hook's index, for example:

```
settings /work/.nanite/settings.json: hooks.PreToolUse[0].hooks[1]: "onError" is required ("open" or "closed"): Claude's format has no failure mode and Nanite does not assume one
```

Nanite never runs a hook in a guessed mode, and never drops one silently. A hook event Nanite
does not fire (Claude Code has more, such as `Notification`) is named on stderr and not used.

### Layers

| Layer | File |
|---|---|
| managed | `/etc/nanite/managed-settings.json` (macOS: `/Library/Application Support/Nanite/managed-settings.json`). Nanite reads only its `hooks`; other keys are named on stderr. |
| user | `~/.nanite/settings.json` (`$NANITE_HOME/settings.json`), in workspace mode |
| project | each `.nanite/settings.json` from the workspace up (workspace mode), then `--settings` |

Claude's config gives hooks no names, so Nanite names each one from its event, matcher and
command: `<matcher>#<hash>` (`*` for an empty matcher), for example `Bash#3f9a1c0e22d4`. Layers
are resolved by name (`hooks.Resolve`): **the same command under the same event and matcher is
the same hook in every layer, and the highest layer's definition wins outright** (its `timeout`
and `onError`); it runs once. Any other hook is distinct and runs alongside the others, whatever
its layer: a project cannot remove or weaken a managed hook, and a managed deny is not undone by
a project allow (deny wins, below). Within one layer, a later file's definition of the same hook
replaces an earlier one (the closest `.nanite/settings.json`, then `--settings`, win). The
resolved set is validated as a whole.

Because names come from the command, a lower layer cannot override a higher layer's hook by
writing a different command under its name, and a higher layer can only replace a lower
layer's hook by repeating its exact command.

### Embedding

A host passes resolved hooks in `agent.Options.Hooks` (`agent.Hook` is the contract's
`hooks.Hook`); each must be a valid command hook with `OnError` set, and is run as given (the
host resolves its own layers with `hooks.Resolve`). The CLI reads settings files with
`internal/hookengine`.

## Events

Every input carries `hook_event_name`, `session_id` (the root conversation; a subtask's events
carry its root's), `cwd` and `permission_mode` (`default`, `acceptEdits`, `plan`,
`bypassPermissions`).

| Event | Fires | Input | Honoured output |
|---|---|---|---|
| SessionStart | Before the first turn of a root conversation in this process; `source` is `startup` for a new conversation, `resume` for one with history | `source` | `additionalContext` (added to that turn's message). A hook that fails closed refuses the turn. |
| UserPromptSubmit | Before every root turn a person or host starts (not a notice turn or a resumed turn), before the prompt is stored or sent | `prompt` | deny refuses the turn: the prompt is not stored or sent and the run fails with the reason. `additionalContext` is added to the message. |
| PreToolUse | Each model tool call that passed validation, before the permission check | `tool_name`, `tool_input`, `tool_use_id` | `decision` (below), `updatedInput`, `reason`, `additionalContext` (added to the call's result) |
| PermissionRequest | A call about to be put to the approval gate (an ask the rules, a hook or the mode made) | `tool_name`, `tool_input`, `tool_use_id`, `reason` | deny refuses the call; allow approves it once, except an ask a PreToolUse hook made |
| PostToolUse | After the tool ran, before its result is stored | `tool_name`, `tool_input`, `tool_result`, `tool_use_id` | `additionalContext`, and the reason of a deny/`block`, appended to the result the model sees |
| PreCompact | Each compaction pass, before the summary | `trigger` (`auto`) | `additionalContext`, added to the summary prompt |
| PostCompact | After a pass that succeeded | `trigger` | `additionalContext`, added to the summary the turn continues with (for the rest of the turn; a pass with no summary logs it) |
| SubagentStart | A subtask's first turn | `agent_id` (the child conversation), `agent_type` (the variant) | `additionalContext`, added after the goal. A hook that fails closed refuses the subtask's turn. |
| SubagentStop | A subtask's model ends a step without tool calls | `agent_id`, `agent_type`, `stop_hook_active`, `last_assistant_message` | `continue: false` with `stopReason` sends it back (below) |
| Stop | A root turn's model ends a step without tool calls | `stop_hook_active`, `last_assistant_message` | `continue: false` with `stopReason` keeps the turn going: the reason is added as a user message and the model is asked again; `stop_hook_active` is then true |
| SessionEnd | When the agent closes, for each conversation whose SessionStart fired | `reason` (`other`) | none (logged) |

`systemMessage` from any hook is logged. Tool names and inputs are Claude's where Nanite has an
equivalent tool: `bash` is `Bash` with `{"command": ...}`, `read_file` is `Read`, `write_file`
`Write`, `edit_file` `Edit`, `find_files` `Glob`, `search_files` `Grep`, `list_dir` `LS`,
`todo_write` `TodoWrite`, `subtask` `Task`; the file tools' `path`, `old` and `new` are
`file_path`, `old_string` and `new_string`. Other tools (MCP tools, Nanite's own) keep Nanite's
names, which is also what a matcher matches. A hook's `updatedInput` is in the same vocabulary
and is mapped back. If an `updatedInput` has both `file_path` and `path`, `file_path` wins.

### Model-aware hooks and bounded hints

Turn hooks receive `NANITE_HOOK_PROVIDER` and `NANITE_HOOK_MODEL` in their
environment. The JSON on stdin retains its original shape. Session end
has no active model. Slot sources and selectors receive the selected
provider and model through `agent.SlotTurnInfo`.

A PostToolUse hook can add a short hint via `additionalContext`. To bound
delivery, set `post_tool_hint_cap: 2` and `post_tool_hint_cooldown: 30s`
under the home agent's [runtime extension](agent-directory.md#timeouts-and-caps).
These example settings permit two batches per turn at least 30 seconds
apart. A batch joins the hints for one tool result. Parallel completions
share the same allowance. Both limits reset on the next turn and are
independently optional. Hooks still execute, and a denial reason still
reaches the model. The [manifest](architecture.md#context-manifest)
counts delivered and suppressed batches without recording hint text.

### Output

A hook answers on exit 0 with JSON on stdout (or nothing). Nanite reads both the contract's flat
shape and Claude Code's:

- flat: `decision` (`allow`, `deny`, `ask`), `reason`, `additionalContext`, `updatedInput`,
  `systemMessage`, `continue`, `stopReason`;
- Claude: `hookSpecificOutput.permissionDecision` with `permissionDecisionReason`,
  `hookSpecificOutput.updatedInput`, `hookSpecificOutput.additionalContext`; PermissionRequest's
  `hookSpecificOutput.decision.behavior` (`allow`/`deny`) with `message`; top-level
  `decision: "block"` (deny) on PreToolUse, UserPromptSubmit and PostToolUse and
  `decision: "approve"` (allow) on PreToolUse. A field of `hookSpecificOutput` wins over the
  top-level one.

Exit 2 with the reason on stderr is a deny. Hooks run through `cmdhook.Runner`, which owns exit
codes and timeouts; Nanite reads the stdout of a successful run itself to accept Claude's shapes.

## Decisions and the permission flow

Several hooks may match one event. They run one at a time, in configuration order (managed,
then user, then project; within a file, in the file's order). **Deny wins over ask, and ask over
allow.** The first deny ends the run: later hooks are not run. On PreToolUse a hook's
`updatedInput` is what the next hook sees, so a gate after a rewrite judges the command that will
run. Reasons given at the winning strength are joined; context from every hook is kept, each cut
to 10,000 bytes.

PreToolUse's decision goes through Nanite's permission flow; a hook can only tighten the rules,
or answer an ask they leave open:

| Rules (and mode) say | Hook says | Result |
|---|---|---|
| any | deny | Denied. The tool does not run; the model gets `denied by hook: <reason>` as the result. Also in `yolo` (`bypassPermissions`) mode. |
| deny | allow or ask | Denied by the rule. A hook cannot override a settings or `permissions.yaml` deny. |
| ask | allow | Allowed without asking. |
| allow or ask | ask | Asked: the call goes to the approval gate (the terminal prompt, `--permission-prompt-tool` in `-p`, `session/request_permission` in `nanite acp`, the host's `Gate`). Never auto-approved: not by `AutoApprove`, an earlier "allow for this conversation", a PermissionRequest hook's allow, or the mode. In `-p` without a prompt tool it is denied, as any unanswered ask. An approval covers that call only. |
| allow | allow or nothing | Allowed. |

`updatedInput` replaces the call's input unless the call is denied; the new input is checked like
the model's (the tool's schema, Bash parsing) and a call with invalid input is denied.

This matches Claude Code where its documentation is clear (`deny` blocks, `ask` prompts,
`allow` skips the prompt). Claude documents that a hook's `allow` bypasses permission prompts;
Nanite does not let it bypass a deny rule.

## Trace

Every turn's trace record lists the hooks it ran in `hooks_run`, as `<event>/<name>` (for
example `PreToolUse/Bash#3f9a1c0e22d4`), in order. It is `null` when no hooks are configured and
`[]` when hooks are configured but none ran in the turn. SessionEnd runs outside any turn and is
not in a record.

## Differences from Claude Code, and gaps

- `onError` is required (above). Claude has no failure mode per hook.
- Hooks run one at a time, in order, and the first deny stops the rest; Claude runs matching
  hooks in parallel.
- Only `command` hooks. `http`, `prompt`, `agent` and `mcp_tool` are configuration errors.
- Stop and SubagentStop follow the contract: `continue: false` with a `stopReason` keeps the
  turn going. In Claude, `continue: false` stops everything and `decision: "block"` is what keeps
  it going; the contract refuses `block` on these events (its conformance fixture
  `Stop/unknown-decision`), so Nanite does too.
- `continue: false` on the other events is not honoured (the contract honours it on Stop and
  SubagentStop only).
- Stop fires when the model ends a step on its own; a turn stopped by a step, token or time
  limit, or by cancellation, ends without it.
- PostToolUse fires for every tool call that ran, failed or not (Claude has a separate
  PostToolUseFailure). Calls that never ran (denied, invalid) fire none.
- Host dispatch (`Agent.Dispatch`) starts subtasks without a model tool call: no PreToolUse
  fires for those starts (their subtasks fire SubagentStart/SubagentStop as usual).
- `transcript_path` is not sent; Nanite's transcript is its store.
- SessionEnd's `reason` is always `other`; SessionStart's `source` is `startup` or `resume` only.
- PreCompact's `trigger` is always `auto`: Nanite has no manual compaction.
- Events Nanite does not have (`Notification`, `PostToolUseFailure`, ...) are reported and not
  used.
- The contract's known gaps apply: the PostToolUse result field (`tool_result`) and
  PermissionRequest's output are not confirmed against Claude's current reference.
