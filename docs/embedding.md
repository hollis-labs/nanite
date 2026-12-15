# Embed Nanite in a Go application

Run the [example host](../examples/embed-host/main.go) from the repository root.

```sh
go run ./examples/embed-host --offline
```

The command copies its bundled [authored agent](../examples/embed-host/agentdir/agent.md)
and [host profile](../examples/embed-host/agentdir/host.yaml) to a temporary
directory and opens it with `agent.Open`. The offline provider makes scripted
model requests and tool calls. Omit `--offline` to use the authored provider
with `NANITE_GATEWAY_URL`, `NANITE_GATEWAY_KEY_REF`, and optional
`NANITE_GATEWAY_AUTH` set for your gateway. Use `--dir` to supply an existing
authored directory and retain its conversations.

1. Open an agent and create a conversation. Keep that conversation across turns.
2. Give your application an owner with `a.Slots().Owner("demo")`. The example
   uses `Replace` to set the workspace and selection before each send.
3. Register tools with `a.Tools().SetGroup("demo", tool)`. Replacing a group
   removes the previous group's tools from the next turn. The first turn offers
   `notes_search` and the second offers `files_list`.
4. Use `conversation.Send` and consume `run.Events()`. Handle question events
   with `run.Answer`, then call `run.Wait` for the result and error. A host that
   wants to approve permission requests implements `agent.Gate`. The default
   gate denies requests that need approval.
5. Use `writer.Clear()` and `a.Tools().RemoveGroup("demo")` to remove the host
   contributions before the third turn. Call `a.Close()` at shutdown.

### Auto approvals for testing

**Testing only:** `agent.Options{AutoApprove: true}` lets a pilot agent run calls
that would normally ask for approval, including subtask and host-dispatch calls.
It is off by default. Set `chatrunner.Options.Agent.AutoApprove` for a chat host;
there is no `host.yaml` setting. Explicit authored and host-PDP denies still deny.
The host Gate is bypassed for asks, so do not enable this on agents whose actions
need human review.

Opening the agent logs one WARN. Each skipped approval logs a WARN with the tool,
conversation, and a fully redacted input-size summary, and emits `AutoApproved`;
chatrunner renders it as an `auto-approved` activity. Tool-package calls log their
package name and digest. MCP startups and reconnects log those fields too.
Unapproved or changed packages can run, but all file, environment and startup
integrity checks remain active. Auto mode never saves package approvals or
conversation grants, so opening with it off restores the normal gates.

For Nanite-managed Warden authentication, a missing grant still files its request,
but the call fails immediately with the audience and request ID as an ordinary
error. It logs a WARN and creates no `AuthWaiting` callback or chat hold. Existing
chat grant watches are not resumed in auto mode; their saved state is retained for
when normal mode returns. Auto mode does not grant access at Warden or bypass its
checks. A host-supplied provider continues to own its authentication behavior.

`SlotsAssembled` reports each slot's estimated token count, whether its content
changed since the previous turn, and each entry's disposition. A changed slot
with zero tokens was cleared. The example also prints the names it observes
in the provider request, including Nanite's built-ins. The system and permissions token
counts vary with the lengths of the workspace paths.

```text
Turn 1 slots:
  universal: 625 tokens, changed yes
    engine/rules: ship
  system: 72 tokens, changed yes
    engine/environment: ship
  agent: 19 tokens, changed yes
    file/instructions: ship
  permissions: 79 tokens, changed yes
    engine/mode: ship
  workspace: 1 tokens, changed yes
    demo/view: ship
  context: 4 tokens, changed yes
    demo/selection: ship
Tools offered: ask_user, fetch_tool_result, find_files, list_dir, notes_search, read_file, scratchpad_read, scratchpad_write, search_files, search_tool_result, skill_get, skill_list, subtask, todo_list, todo_write
Tool called: notes_search
The notes mention a planning meeting.
Turn 2 slots:
  universal: 625 tokens, changed no
    engine/rules: ship
  system: 72 tokens, changed no
    engine/environment: ship
  agent: 19 tokens, changed no
    file/instructions: ship
  permissions: 79 tokens, changed no
    engine/mode: ship
  workspace: 1 tokens, changed yes
    demo/view: ship
  context: 4 tokens, changed yes
    demo/selection: ship
Tools offered: ask_user, fetch_tool_result, files_list, find_files, list_dir, read_file, scratchpad_read, scratchpad_write, search_files, search_tool_result, skill_get, skill_list, subtask, todo_list, todo_write
Tool called: files_list
The workspace contains agenda.md.
Turn 3 slots:
  universal: 625 tokens, changed no
    engine/rules: ship
  system: 72 tokens, changed no
    engine/environment: ship
  agent: 19 tokens, changed no
    file/instructions: ship
  permissions: 79 tokens, changed no
    engine/mode: ship
  workspace: 0 tokens, changed yes
  context: 0 tokens, changed yes
Tools offered: ask_user, fetch_tool_result, find_files, list_dir, read_file, scratchpad_read, scratchpad_write, search_files, search_tool_result, skill_get, skill_list, subtask, todo_list, todo_write
The workspace context is clear.
```

## Building a provider yourself

`agent.Open` builds the providers that `host.yaml` and `providers.yaml`
select, so most hosts never build one. A host that wants a provider outside
an agent (a live eval, a workbench, a one-off request), or wants to choose it
explicitly through `agent.Options.Provider`, uses
`github.com/hollis-labs/nanite/agent/providers`:

```go
p, err := providers.New(providers.Config{
    Name:    providers.OpenAI, // or providers.Anthropic
    Gateway: agent.Gateway{KeyRef: "keychain://nanite/provider/openai"}, // a reference, never the key
    Options: providers.Options{Redactor: scope}, // the scope your logs are scrubbed with
})
// A named provider, as providers.yaml defines one:
q, err := providers.NewNamed(spec, providers.Options{Redactor: scope})
```

A built-in provider looks for its key at `Gateway.KeyRef`, then at
`keychain://nanite/provider/<name>`, then, only with
`NANITE_PROVIDER_KEY_ENV=1`, in `ANTHROPIC_API_KEY` or `OPENAI_API_KEY`.
`Gateway.BaseURL`, `Headers` and `Auth` route it through a gateway, as for
`agent.Open`; with a third-party gateway, make sure `KeyRef` resolves, or the
provider's own key is sent there. Keys are resolved on each request and
added to `Options.Redactor`: pass the scope you scrub logs and traces with,
since with none the key goes to a scope nothing reads. A key that cannot be
resolved fails the request, not `New`.

A named provider with `auth: warden` sends a short-lived Warden token instead
of a key. Build one `Warden` from the agent's `identity.yaml` and pass it to
every such provider, so they share one token cache and one parent credential:

```go
id, ok, err := authored.LoadIdentity(dir) // ok is false without identity.yaml
w, err := providers.NewWarden(dir, id, providers.WardenOptions{
    Redactor:      scope,           // learns every token and parent minted
    OnAuthWaiting: showGrantRequest, // a missing grant is filed and reported here
})
q, err := providers.NewNamed(spec, providers.Options{Redactor: scope, Warden: w})
```

`NewNamed` refuses `auth: warden` without `Options.Warden`, and refuses an
`Options.Redactor` that is not the Warden's own scope. `NewWarden` refuses a
credential file inside the agent directory.

The Warden mints under the same `<credential_file>.lock` and
`<credential_file>.inflight` marker as a running Nanite agent, so a Workbench
can share an agent's credential file with that agent. Never share it with the
Warden client or the `warden` CLI: they take the lock but ignore the
in-flight marker, so after a lost mint answer they can present a spent parent
credential, and Warden revokes the whole credential family.

## Steering

`Options.Steering` turns on modes, work slots, reflexes and a classifier for
root turns (libs `agent/steer`). Pass what is in front of the person in
`Input.Situation`, and set the mode only from the person's own choice with
`Conversation.SetMode`. See [steering.md](steering.md).

With chatrunner, `Options.Situation` supplies the situation for each turn,
and `Options.OnSteered` sees each `Steered` event, including the reflex
actions for the host, which never go on the wire. With a front desk, a message
is steered before intake, a halted message is not planned, and
`DeskOptions.Mode` defaults to the conversation's mode.

## Slot budgets

Every slot except the agent's instructions has a token budget (estimated at
about 4 bytes a token). `agent.SlotBudget(name)` reports it, so a host can
size what it writes. `Options.SlotBudgets` overrides it per slot; the
Universal slot, which holds the base prompt, keeps its own: 1,000 tokens, or
the size of a larger replacement (below).

## Replacing the base prompt

`Options.Instructions` adds to the agent's instructions. To replace Nanite's
base prompt (`agent.DefaultBasePrompt`, the Universal slot), set
`Options.BasePrompt`:

```go
opts.BasePrompt = agent.BasePromptText(variantText) // replace
opts.BasePrompt = agent.BasePromptText("")          // no base prompt at all
opts.BasePrompt = nil                                // authored rules, then the built-in one
opts.BasePromptSource = "eval/lens-v1"               // optional label for traces
```

It is a `*string` so that "replace with nothing" differs from "not set".
An explicit replacement is fixed when the agent opens and every conversation uses it,
subtasks included; it is sent byte for byte the same on every turn, so the
prompt cache holds. A replacement over 1,000 tokens gets a Universal budget
of its own size. `Agent.BasePrompt()` reports the host fallback. For the
actual choice on each turn, read `SlotsAssembled.BasePrompt`. It contains
`Source`, a 12-hex-digit SHA-256 `Digest` and estimated `Tokens`. See
[base prompts and sampling](agent-directory.md#base-prompts-and-sampling)
and [workspace boot for embedders](workspace.md#rendered-seats-and-embedding).

An entry that does not fit what is left of its slot is never dropped
without a trace. In order, the default selector:
1. ships the entry's pointer if it has one and the pointer fits;
2. otherwise trims the entry to fit, keeping the start of the content and
   adding a marker (`[trimmed to fit the <slot> slot budget of N tokens]`);
3. leaves the entry out only when fewer than 32 tokens of room are left.

Every trim and omission is logged as a warning. It is also reported in
`SlotsAssembled` (`SlotTrim` and `SlotSkip`), in the `nanite.slots`
activity, and in the trace's `trimmed` list.

## Recall for Agent Lab

Leave `SlotMemory` empty by default. Automatic Tesseract retrieval would
make the baseline depend on a changing external corpus and could expose
another trial's results. The embedding host owns authorization, retrieval,
and the choice to send recalled text to a provider.

For a recall experiment, freeze a Tesseract snapshot, filter it to the
current principal and workspace, and select a short excerpt with an opaque
source ID. Set a budget before opening the agent. For example, on new options
and a single input, use the following settings.

```go
opts.SlotBudgets = map[agent.SlotName]int{agent.SlotMemory: 512}
opts.SlotPlacement = map[agent.SlotName]agent.SlotPlacement{
    agent.SlotMemory: agent.SlotInTurn,
}
// After agent.Open and NewConversation, with an authorized excerpt:
run, err := conversation.Send(ctx, agent.Input{
    Text: question,
    Slots: []agent.SlotUpdate{{
        Slot: agent.SlotMemory,
        Entry: agent.SlotEntry{
            Owner: "recall", Key: sourceID,
            Content: "Retrieved evidence (" + sourceID + "):\n" + excerpt,
        },
    }},
})
```

This placement keeps variable recall out of the cached system prefix. It
persists the excerpt in the transcript, including in any subsequent fork
whose prefix contains that message. Exclude secrets. Compare the same task
with and without the entry, and save the snapshot version, source IDs and
`SlotsAssembled` dispositions alongside the result.

For live retrieval, register an `agent.SlotSource` in `Options.SlotSources`.
Implement `Name() string` and
`Slots(context.Context, agent.SlotTurnInfo) ([]agent.SlotUpdate, error)`.
Check the conversation and role before each lookup, including on subtasks.
A source error fails the turn before inference. Returning no updates leaves
the slot unchanged.

## Directory instructions on read

Set `Options.NestedInstructions` only for a trusted, explicit `WorkDir`.
The default is off. After a successful built-in `read_file`, Nanite can
append the containing directory's `AGENTS.md` as untrusted tool content.
Root instructions belong in the workspace boot. The lookup never walks up
the tree or extends into extra roots outside `WorkDir`. It skips symlinks,
protected paths, invalid text, files over 4,096 bytes, and implicit reads
that would require approval. A separate `PreToolUse` check can suppress
the lookup, including by requesting a rewrite. The original read's
`PostToolUse` sees the combined result.

Reads run in model order when this option is enabled. Only the first four
distinct nested directories per turn are considered, once each, including
misses and explicit reads of `AGENTS.md`. The same directory can contribute
again on a later turn.

## Forking a completed prefix

Use `branch, err := conversation.Fork(ctx, throughTurnID)` to repeat the next
decision from a known boundary. Select the **last completed turn before**
the decision using `Message.TurnID` from `conversation.History(ctx)`. The
boundary is inclusive. The source must be a root chat with no active run or
integrity check. All turns in the prefix must have completed successfully.
A missing boundary or an unsafe source transcript fails the fork.

The new chat has fresh conversation, turn and message IDs. It preserves the
ordered content blocks, tool call/result pairs and compaction summaries of
the prefix without invoking a model or tool. The host should record the
source ID, boundary, branch ID and changed settings with each experiment.
Pass the fresh input, profile, tool policy and routing decision to
`branch.Send`. Histories diverge independently after the fork.

The branch shares the agent's filesystem. Restore an isolated workspace
fixture before the next step when file state matters. Approval grants, jobs,
scratchpad, notices awaiting delivery, billed usage, cached tool bodies and
host configuration are not cloned. Large result references in copied
messages therefore cannot fetch the original chat's cached bodies. Use a
full trial when reproduction depends on those resources.

## Stalled streams and the idle timeout

A turn fails as stalled when its model stream sends nothing for
`Options.IdleTimeout` (zero means `host.yaml`'s `runtime.idle_timeout`, else
`agent.md`'s `idle_timeout`, else 600 seconds; negative is refused). Some
of what a model writes is not passed on as it arrives: a tool call's input
is kept until the block ends, and so is thinking. While such frames keep
arriving, each provider stream sends a `keepalive` event at most every 5
seconds, or every third of the idle timeout when that is shorter (never more
often than every 100ms), so a model writing a long tool input (a whole
document, say) is not mistaken for a stall. A keepalive carries nothing and never reaches the
reply, the transcript or the events. A stream that receives no frames at all
still stalls.

## Timeouts and caps

Every timeout and cap that can stop an agent is an `agent.Options` field as
well as a key in the agent folder: `IdleTimeout`, `BashTimeout`,
`BashMaxTimeout`, `MCPCallTimeout`, `MCPListTimeout`, `MCPMaxResponseBytes`,
`HookTimeout`, `SubtaskAskWait`, `MaxOutputTokensFallback`, `RateLimitTPM`,
`SubtaskLimit` and `SubtaskLimitMax`. A non-zero Option wins over
`host.yaml`, which wins over `agent.md`'s `dev.hollis-labs.nanite/runtime`
extension, which wins over the default; negative values are refused. The keys
and defaults are in [the agent directory](agent-directory.md#timeouts-and-caps).
An `Options.Hooks` entry with a zero `Timeout` gets the resolved hook timeout.

## Turn limits and deferred schemas

`Options.MaxOutputTokens` and `Options.MaxSteps` override the matching
`host.yaml` runtime limits when positive. Zero keeps the authored value;
negative values are rejected. The options also apply to subtasks, whose
variant budgets may narrow the step limit.

The step limit is opt-in. With no positive `runtime.max_steps` or
`Options.MaxSteps`, a turn has no step limit: it runs until the model
finishes, a token or wall-clock budget stops it, or it reaches the runaway
ceiling of 10,000 model steps (`engine.StepCeiling`), which stops it with
reason `step_ceiling` and a warning in the log. The ceiling is only a guard
against a broken loop; a positive limit replaces it, even a larger one.
Nanite 0.21 and earlier stopped a turn with no `max_steps` at 50 steps.

A turn that reaches `max_steps`, the step ceiling or a provider turn limit makes one best-effort
closing request with `tool_choice: none`, retaining the preceding request's
tool schemas and cache hints. The original stop reason and step count are
preserved; closing usage counts, but errors are logged without failing the
turn. The closing prompt is journaled. A resumed turn at its step limit
cannot run more tool steps. Text-length stops (`max_tokens`) finish without
an extra reply, as do exhausted token or wall-clock budgets.

For large host tool catalogs, set `Deferred: true` on tools that are not
needed in every turn:

```go
tool := agent.Tool{
    Name: "report_lookup",
    Description: "Look up a saved report.",
    Deferred: true,
    ReadOnly: true,
    InputSchema: schema,
    Handler: lookupReport,
}
```

Ordinary tools are sent with full schemas. Deferred tools appear by name
and a one-line description (up to 240 characters) in `tool_describe`.
Calling `tool_describe` with `{"name":"report_lookup"}` returns the full
schema and adds it to subsequent requests in that turn. The next turn
starts with the compact catalog again. Promotion changes the tools prefix,
so it can invalidate the prompt cache for the rest of that turn. Discovery honors subtask tool
filters and tool calls still pass through normal permissions and input
validation. `tool_describe` is reserved and only offered when there are
deferred tools.

## Per-turn tool policies

`a.Capabilities().ToolPolicy` is true in v0.19.0. Pass an optional policy
with a turn to restrict exact tool names across builtins, host tools, MCP,
authored packages, history and background tools:

```go
run, err := conversation.Send(ctx, agent.Input{
    Text: "Review the change.",
    Tools: &agent.ToolPolicy{
        ID: "context-review", Revision: "19", Restricted: true,
        Allow: []string{"read_file", "search_files"},
        Floor: []string{"card_ask", "card_show", "card_update", "cite_resolve"},
    },
})
```

`Restricted: false` ignores `Allow`; `Restricted: true` with an empty list
allows only the floor. Names are exact, not globs. Nanite always adds
`ask_user`, `return_result` and synthetic `tool_describe` to the policy
floor; discovery exists only when an allowed deferred tool exists. Floors
do not add missing tools or bypass builtin/variant availability or the
approval gate. The model sees only allowed tools, and a hallucinated
forbidden call emits `agent.ToolDenied` with snapshot ID and revision before
authorization or execution. Existing permission checks still apply to every
available tool. Policies are bounded to 64 KiB and 4096 total names.

Nanite copies the policy before admitting a turn. Mutating the caller's
slices or replacing host tools cannot change an active turn. A child inherits
the parent's admitted snapshot and variant narrowing; a child-supplied
policy can only narrow it. Recording a host-handled exchange in a child
preserves that boundary as well. New root sends with nil `Tools` are unrestricted.
`Conversation.Dispatch(ctx, starts, policy)` accepts an optional policy;
nil inherits the conversation's last root turn. `agent.ToolPolicyFromContext`
returns a detached copy admitted through `Agent.TurnContext` for hosts that
persist scheduled work.

For chatrunner, set `Options.TurnTools` to
`func(context.Context, chat.Turn) (*agent.ToolPolicy, error)`. It runs before
user, auto, errand, notice and mailbox turns, desk intake and host dispatch.
An error refuses admission before model/job work or mailbox acknowledgement.
A policy passed to `Runner.Dispatch(ctx, chatID, starts, policy)` intersects
the hook result. A nil hook result leaves the policy unset: new root sends,
including desk planning before the turn, use the unrestricted default. A
standalone dispatch without an admitted or explicit policy inherits the last
root policy; return an explicit unrestricted policy to loosen that dispatch.
Both Dispatch methods retain ordinary old call syntax but have a new variadic
signature for method-value/interface users.

The policy is stored with the initial user message as versioned JSON and a
digest. SQLite migrates automatically. Resume does not call the current
hook: it restores the stored snapshot, including a legacy unrestricted
selection. Missing, corrupt or unknown-version new snapshots refuse resume
with `agent.ErrToolPolicyUnreadable`; discard remains available. Do not
downgrade a data directory containing restricted turns to a runtime that
predates ToolPolicy support.

Background job specs and child journals retain the spawn policy. Engine
recovery marks interrupted jobs lost; it does not automatically resume them.
The chatrunner desk separately restores its plans and retries stopped steps
as new jobs. Plans persist their policy before dispatch, and retries intersect
that original boundary with the current hook policy, so loosening settings
cannot widen restored work. A policy change applies to newly admitted work.
If a process exits after creating a child but before its first turn reaches
the journal, that unadmitted child refuses direct re-entry; start a new
subtask. Nanite cannot reconstruct its original boundary from a parent's
later policy.

## Choosing the built-in tools

The application decides what its embedded agent can do. An agent whose
`host.yaml` says `kind: embedded` gets **no built-in tools** unless the host
names them in `Options.Builtins`; it has the tools the host registers and its
MCP tools. A stable or task agent, and any agent run by the terminal `nanite`
command, gets every built-in tool by default.

```go
a, err := agent.Open(ctx, agent.Options{
    Dir:      dir,
    Builtins: []agent.BuiltinGroup{agent.BuiltinFilesRead, agent.BuiltinSkills, agent.BuiltinNotes},
})
```

| Group | Tools |
|---|---|
| `BuiltinFilesRead` | `read_file`, `list_dir`, `find_files`, `search_files` |
| `BuiltinFilesWrite` | `write_file`, `edit_file` |
| `BuiltinShell` | `bash` |
| `BuiltinBackground` | `background_start`, `background_status`, `background_cancel` |
| `BuiltinSubtasks` | `subtask`, plus `parent_history_search` and `parent_history_get`, which only a subtask's child conversation is offered. Every child also gets `return_result`, which ends its subtask; it belongs to no group and is never offered to a root conversation. Background subtasks are offered only together with `BuiltinBackground`, whose `background_status` and `background_cancel` poll and cancel them. The built-in `planner` variant denies `mcp__*` tools. `Options.SubtaskResultCap` sets the cap on a subtask's whole result in tokens (zero means the effective default of about 5,900; a variant's `result_cap` overrides it; either is clamped to the 23KB a tool result shows in full). These three subtask settings can also come from `host.yaml` (`runtime.subtask_result_cap`, `runtime.subtask_limit`, `runtime.turn_token_budget`), read when the agent opens; a non-zero Option wins over `host.yaml`, and a `subtask_limit` above `subtask_limit_max` (8 unless set) is refused. `Options.SubtaskLimit` sets how many subtasks run at once across the agent, separately for leads and for other subtasks (zero means `host.yaml`, else `agent.md`, else 4; at most `SubtaskLimitMax`, 8 unless set; a foreground subtask over the limit waits for a slot, a background one is refused), and `Options.TurnTokenBudget` a token ceiling a root turn shares with its foreground subtasks, enforced mid-step (zero means none). Consecutive `subtask` and read-only calls in one step run side by side; calls otherwise run in model order. See "Subtasks and background jobs" in `architecture.md`. |
| `BuiltinSkills` | `skill_list`, `skill_get`, and the skill listing in the prompt |
| `BuiltinNotes` | `todo_list`, `todo_write`, `scratchpad_read`, `scratchpad_write` |
| `BuiltinQuestions` | `ask_user` |
| `BuiltinTools` | the agent's tool packages (`tool__<name>`, `tool__<name>__<tool>`) and `tool_validate`; see "Tool packages" in [agent-directory.md](agent-directory.md) |
| `BuiltinHistory` | `history_search` and `history_get`, offered to root conversations only: search the conversation's own full transcript, including messages compaction summarized, and read messages by number, up to 20 (and 32,000 characters) at a time. The compaction summary names them, with the compacted message range, when they are offered. |

Tool-package approvals are host state outside the agent directory. An explicit
`Options.DataDir` stores them in `<DataDir>/tool-approvals/`; otherwise they
use `os.UserConfigDir()/nanite/tool-approvals/`. The resolved path, including
symlinks, must be outside the resolved agent directory. Approvals are keyed
by that agent directory, package name, and digest, with private directory
and file permissions (0700 and 0600). Old approvals in the agent-local
database are ignored; approve those packages again. This separates approvals
from agent-authored files, but does not isolate arbitrary code running as
the same OS user. Such code can access the host's files; use OS isolation
when that boundary is needed.

Leaving `Builtins` nil gives the default for the agent's kind, as above.

`Conversation.History` returns stored messages in order but hides the engine's
internal closing prompts. The original user request and the agent's closing
reply remain visible. Message sequence numbers retain their stored values and
may have gaps; the recovery journal still contains the internal prompts.

A host can read a root conversation's own transcript itself with
`Conversation.SearchHistory` and `Conversation.HistoryMessages`; results are
redacted. Neither reaches another conversation: searching across
conversations belongs to the shared transcript service, where policy
applies.
Pass `agent.AllBuiltins()` to give an embedded agent everything. An empty
slice offers none for any kind. A
withheld tool is not sent to the model at all, which is different from a
permission rule: a denied tool is still described to the model and refused
when called. The two tools that page through a long tool result are always
offered. Tools the host registers with `a.Tools().SetGroup` and MCP tools are
not affected.

## Panics in host code

A panic in code the host gives Nanite does not take the host process down.
Nanite contains it at each boundary and turns it into an error carrying only
a reference, `internal error (ref pnc_...)`:

| Where it panics | What happens |
|---|---|
| A host tool's handler | The call gets an error tool result; the turn continues. |
| A slot source or the slot selector | The turn fails before any model request. |
| The approval gate or the PDP | The call is denied. |
| The event sink | The event is dropped; the turn continues. |
| A provider stream | The turn fails and is recorded as failed. |
| A background job | The job is marked failed. |

The next turn works as usual. The record of each panic, with its value and
stack passed through the agent's redactor, goes to `Options.Logger` and to
`Options.PanicReporter` when set. `agent.PanicRef(err)` returns the reference
from an error. Nanite never replaces the process-wide default guard of
`libs/core/panics`; that is the host's to set.

## Where an application keeps its agents

Nanite expects nothing beyond a directory path, so this is a convention for
hosts to share.

- One setting in the application's config, `agents.dir`, names a directory.
  The default is `agents/` beside the config file.
- Each agent is a subdirectory, and the directory name is the agent's name.
- The authored files (`agent.md`, `host.yaml`, `permissions.yaml`, `skills/`,
  `context/`) live there. They can be checked in or shipped read-only.
- The agent's `host.yaml` says `kind: embedded`, `lifetime: application`, and
  an `application_id` naming the application.
- Run-time state need not sit beside the authored files. Pass
  `Options.DataDir`, one directory per agent under the application's own
  state root. When it is empty, state goes in `.nanite/` inside the agent
  directory, as the terminal does.
- The working directory is where the file tools resolve relative paths
  first (then the agent directory) and where bash and background jobs run.
  It is `Options.WorkDir`, an existing absolute directory, or the process's
  working directory at `Open` when that is empty. Nanite never changes the
  process's working directory, so several agents in one process can each
  work in their own `WorkDir`. MCP stdio servers are the exception: they
  start in the process's working directory, so give them absolute paths.

Only one process can hold an agent's state directory open. If the
application keeps state in its own `DataDir`, `nanite -C agents/<name>` from a
terminal still works while the application runs: it reads the same authored
files and keeps separate conversations in `.nanite/` inside the agent
directory. If the application leaves `DataDir` empty, the two share one state
directory and the second to start is refused.

## Hosting an agent behind the chat handler

`github.com/hollis-labs/nanite/chatrunner` runs an agent behind the
conversation handler in `github.com/hollis-labs/libs/agent/chat`. It
implements `chat.Runner`, so the application gets the conversation routes,
replay, leases and approvals from the library and Nanite does the turns.

```go
r, err := chatrunner.Open(ctx, chatrunner.Options{
    Agent: agent.Options{Dir: "agents/desk", DataDir: stateDir},
    Tools: []chatrunner.Tool{{
        Name: "notes_save", Description: "Save a note.",
        InputSchema: schema, Level: chatrunner.LevelWrite,
        Run: func(ctx context.Context, call agent.ToolCall) (agent.ToolResult, error) { ... },
    }},
})
svc, err := chat.NewService(chat.Config{Runner: r, ...})
```

`Options.Agent` is the same `agent.Options` as above, so `Builtins` chooses
Nanite's own tools as usual. Leave `Gate` nil: approvals are answered on the
chat wire. `r.Agent()` gives the agent for slots, skills and notices, and
`r.Close()` releases the directory.

**Notices and host work.** Set `Options.Observe` to the chat Service's
`Observe`. A notice posted while a turn runs reaches the wire on that turn as
a `nanite.notice` activity (id, kind, body). With `Observe`, one posted while
no turn runs is published as a short run of its own, each conversation's
notices in order and independently of other conversations. With
`NoticeTurns` it starts a notice turn instead, whose user message is
`agent.NoticeTurnText` and which opens with the `nanite.notice` activity. The
turn starts only when the Service adopts it, so it never holds the
conversation before it is published; if a turn began meanwhile, the notice
turn only announces the notice, so the wire shows "A notice arrived." with no
model reply, and it still counts toward the limit. A chained notice never
starts one (a chained ask relayed between turns waits for a user turn or its
`SubtaskAskWait`), and at most three notice turns follow one another before a
user turn. `r.Dispatch(ctx, chatID, starts)` starts subtasks
for the host without a model call and publishes the dispatch as a run on the
wire, so the subtasks' activity and relayed approvals are seen and answered
like a turn's; it returns the outcomes once every foreground start has ended.
A background start's finish reaches the wire as a `nanite.notice`. Without
`Observe`, notices wait for the conversation's next turn and `Dispatch` fails.

**Front desk.** `Options.Desk` puts the front desk (libs `agent/desk`)
between the owner and the chat agent. It needs `Observe`, and dispatching
plans needs the `subtasks` and `background` builtin groups.

- *Intake.* Before each user turn, `DeskOptions.Intake` screens the message
  and, when it is worth it, plans it (`desk.Model` over a small model, or
  the rules). `PlanWithModel` plans with the agent's own provider, the
  `desk` use in `providers.yaml` (falling back to chat), with
  `PlannerInstructions` added to its prompt; `agent.Agent.Complete` is the
  one-request call behind it. Planning is bounded by `IntakeTimeout` (15s)
  and never blocks the message. A trivial plan changes nothing. In `suggest` mode the turn
  opens with a `nanite.desk.plan` activity (id, disposition, topic, card,
  plan) and the chat agent is told a plan was suggested; the host calls
  `r.Desk().AcceptPlan(ctx, chatID, id, edited)` or `DeclinePlan`, and
  `OnCorrection` sees the answer. In `auto` mode a confident plan is
  dispatched before the turn and the chat agent is told not to redo it.
  `OnPlan` sees every intake result, shadow ones included.
- *Running a plan.* Items run as their dependencies finish. Research and
  analysis run as background `research` subtasks, council and delegate as
  `worker` (`Variants` overrides); `Delegate` hands delegate items to their
  owning seat instead, and the host reports the outcome with
  `r.Desk().Complete`. An answer item is left to the chat agent. A question
  item goes to the owner at once, and the owner's next message after it has
  gone out answers it (the desk cannot tell an answer from a new subject).
  A later step's goal carries the results of the steps it depends on. Steps
  that come due while a turn runs start when it ends; a step that fails to
  start three times is marked failed and the owner is told. Desk notices are
  handled per conversation, so a slow `Delegate` holds up only its own chat.
- *Ledger.* Every plan is a topic in `r.Desk().Ledger()`: its work, results
  and the questions waiting on the owner. The desk saves the ledger it made
  and restores it on `Open`. A ledger you pass in `DeskOptions.Ledger` is
  yours to save and restore (it marshals to JSON); the desk only uses it.
- *Delivery.* With a desk, a notice no running turn carried does not go to
  the wire as it arrives. Each one (a desk job's result, a relayed ask,
  a host notice, a shell job) is an item for the chat's delivery editor,
  which applies `DeskOptions.Policy` (default `desk.DefaultPolicy()`): now,
  merge with more on the topic, hold while a question on the topic is open,
  digest, or file. What is due goes out as one `nanite.notice` of kind
  `desk` whose body is the composed message. A turn the owner sees, or
  `r.Desk().SetOwnerTyping(chatID, true)`, holds everything but critical
  items and questions until it ends. `Held` counts what waits and `Flush`
  sends it now. A desk job's result always goes through the editor, even
  when a running turn announced that the job ended.
- *Restarts.* The desk saves each chat's state as the conversation's host
  state (`agent.Conversation.SetHostState`, key `desk`) whenever it changes:
  its plans and how far each step got, the jobs running them, suggested
  plans not yet answered, and the delivery editor's queue. `Open` restores
  it before notices flow and then runs `r.Desk().Recover`. That looks up
  each job a step was waiting on. A job that finished meanwhile has its
  result applied, as its notice would have. A job Nanite stopping ended
  (`Close`, or a process exit: the job's reason is
  `agent.JobReasonShutdown` or `agent.JobReasonProcessExit`) is started
  again, counting as one of the step's three attempts. Then ready steps
  start and what the editor holds goes out when due. A job's finish is
  applied once, whether its notice or `Recover` sees it first, and an item
  the editor already released is not sent again. A release is saved before
  it is published, so a crash in that moment loses that one message rather
  than sending it twice. A step saved as running before its job was
  recorded goes back to planned on restart, without counting an attempt.
  Suggested plans nobody answers expire after 24 hours (at most 20 per
  chat). State saved by a newer Nanite is neither read nor overwritten.
  `Close` saves everything before it stops the agent. The owner's typing
  state is not saved.

**Conversations.** Each chat conversation is one Nanite conversation, created
on its first turn. Its ID is `chatrunner.ConversationID(chatID)` and is the
`runner_ref` on the chat conversation record. The runner records which chat
each Nanite conversation serves (host state `chat`), so a restarted runner can
find its interrupted turns.

**Conversation integrity.** `Conversation.Resume` checks the conversation's
transcript and its index before it reads the history. A conversation found
unsafe there, or by recovery on open, is marked blocked. Every later run on it
(`Resume`, `Send`, notice and host turns) checks again first and is refused
until a check passes, and so are `Dispatch` and `Record`. The refusal is an `*agent.IntegrityError`
(`errors.Is(err, agent.ErrIntegrity)`) whose `Report` lists every finding,
each with a stable `Code`, a `Severity`, the transcript records it concerns,
and identifier-only `Evidence`. `Discard` still closes an interrupted turn, but
the conversation stays blocked: start a new conversation, or repair the
transcript. A torn tail is never committed data and is safe to remove.
`Conversation.CheckIntegrity` returns the same report without writing; it
refuses with `ErrBusy` while the conversation has a run.
`Conversation.Verify` runs the check `Resume` runs, without a turn, and
records the outcome (blocked or cleared). `Agent.BlockedConversations` lists
the conversations marked blocked. `IntegrityError.Interrupted` says whether an
interrupted turn is left to discard. A runtime event
(`phase: integrity`) records each check's stage, disposition, worst severity
and per-code counts, and never message content.

**Interrupted turns.** A turn the previous process left unfinished (it was
killed mid-turn) is kept until the owner decides. **Hosts upgrading should
call `Runner.RecoverTurns(ctx)` once the chat Service starts**; without it
the owner is not offered the turn, and it waits out its hold.

- `Runner.RecoverTurns(ctx)` handles all of them. Call it once the chat
  Service the runner serves is running; `Open` cannot, because the Service is
  built on the runner and resuming publishes through `Options.Observe`. With
  `Options.ResumeInterrupted` it resumes each. Otherwise it offers each to
  the owner as a `nanite.interrupted` activity (`turn`, and `actions`:
  `resume`, `discard`) on a run of its own.
- `Runner.Resume(ctx, chatID)` continues the turn from its stored message as a
  new run published through `Options.Observe`, with no new user message (the
  owner's message is already in the chat). The front desk does not plan it
  again. The first `Resume` claims the turn; another before the resumed run
  ends fails with "no interrupted turn" and publishes nothing. `Resume`
  returns once `Observe` accepts the run, which waits while another run holds
  the chat.
- **Integrity.** A conversation that fails integrity checks is never resumed.
  `Runner.Resume` checks it under the same claim `Resume` uses and returns the
  agent's `*IntegrityError` before publishing anything. Both `RecoverTurns`
  modes then offer the turn with `integrity: blocked` and no `resume` action:
  `discard` while there is a turn the transcript can still close, and `reset`.
  `RecoverTurns` also offers `reset` alone for a blocked chat that has no turn
  left to discard (a torn tail leaves its turn running), and so does a discard
  that leaves the chat blocked. When the hold runs out on a turn that cannot
  be discarded, the hold stops and `reset` is offered instead of retrying.
- **Reset.** A blocked chat takes no new messages; the refusal says so.
  `Runner.ResetChat(ctx, chatID)` moves the chat to a new, empty Nanite
  conversation and returns its ID. It refuses while a run, a `Resume` or
  another reset holds the chat (`agent.ErrBusy`), and while the chat has an
  interrupted turn that `Discard` can still close (`ErrResetInterrupted`):
  discard it first. A turn whose transcript refuses the discard (a torn tail)
  stays behind with the old conversation. A message arriving during a reset
  is refused rather than run on the old conversation. The move is saved in agent host
  state, so a restart keeps it; `Runner.ConversationOf(chatID)` names the
  conversation serving a chat now (`ConversationID` is only the first). The
  previous conversation stays on disk untouched, for inspection and
  `nanite rebuild-index`. The chat is told with a `nanite.chat_reset` activity
  (`previous_conversation`, `conversation`, `reason`: `integrity` or
  `requested`). The front desk's state belongs to the chat, so its plans and
  ledger carry over to the new conversation. Grant waits a turn of the old
  conversation left behind are dropped: nothing resumes that turn.
- `Runner.Discard(ctx, chatID)` abandons it. A new message from the owner, or
  `Record`, also discards it: the owner has moved on.
- `Runner.Interrupted(ctx, chatID)` and `Runner.InterruptedChats(ctx)` report
  them. A conversation is found by the chat the runner records for it on
  first use (host state `chat`) or by front-desk state; one last used by an
  older version with neither is not listed.
- **The hold.** An interrupted turn waits `Options.InterruptedHold` (default
  15 minutes; negative waits indefinitely), counted from when the runner
  first found it; the start is saved, so a restart does not reset the clock.
  When it runs out the runner discards the turn.
- Every discard says so on the wire: a `nanite.interrupted` activity with
  `disposition: discarded` and `reason` `new message`, `timeout` or
  `requested`, so an offer card can close.

While a turn is interrupted, the front desk's dispatches on that chat wait,
as for any held conversation, and the owner gets one desk item saying work
is waiting (once the Service is known to run: after `RecoverTurns` or an
owner's turn). The work starts when the resumed turn ends, the turn is
discarded, or the hold runs out. A notice turn on that chat only announces
its notice.

**The turn's context.** `Turn.Context` goes into one slot entry
(`SlotUserContext` unless `Options.ContextSlot` names another) for that turn
only. A JSON string is placed as its text; any other JSON is placed as
written. Nanite still assembles everything else.

**Host tools.** A tool has a level, and the level decides whether a call asks
first. Replace the whole set between turns with `r.SetTools(...)`. A tool's
`Run` function can read the turn with `chatrunner.TurnFromContext(ctx)`.

| Level | In `default` mode |
|---|---|
| `LevelRead` | Runs without asking. |
| `LevelAct` | Runs without asking. |
| `LevelWrite` | Asks. An answer for the conversation, or a standing grant, covers later calls. |
| `LevelConfirm` | Asks every time, including in `yolo` mode. No answer covers a later call. |

An empty or unknown level is `LevelWrite`. `Options.Ask` is called before
each host-tool call and can make that one call ask, whatever the level; it
cannot make a call looser. `Options.Granted` reports a standing grant the
application stored through `chat.Grants`; a covered call runs without asking.
The agent's `permissions.yaml` and mode still apply to every tool.

**Approvals.** A call that asks becomes `approval.request` and the turn waits
for the answer the Service delivers. Its `descriptor` carries `description`,
`standing` (false for a `LevelConfirm` tool), `tool` and `input`. The scopes
`conversation` and `always` both stand for the rest of the conversation in
Nanite; keeping `always` beyond it is the application's `Granted` function.

**Subtask approvals.** A subtask asks through its root conversation. Its
call is decided under the root's rules and grants, so a tool the conversation
already allowed runs in the subtask without asking. Anything still needing an
answer arrives on the root's turn as one `approval.request` with ID
`<child>:<call>`, `call_id` set to the root's `subtask` tool call (so the card
can be shown with it), a `descriptor.description` of `subtask "<goal>" wants
<tool>: … (this call only)`, `descriptor.standing` false, `grant_scope`
`once` and a `descriptor.subtask` object (`child_id`, `variant`, `goal`,
`depth`, `call_id`). It takes only a once answer: a standing grant would be
kept against the root chat and reach the root and the subtask's siblings,
and the chat wire has no scope for one subtask. A controller's denial ends
the subtask with status `denied`; an expiry does not count as one.

**Events.** Each model step is a `step.start` / `step.finish` pair around one
assistant message that holds the step's text, reasoning, tool calls and tool
results. Activity kinds are `nanite.slots` (each slot's tokens and whether it
changed, plus `cuts`: entries that did not ship whole, with `disposition`
`pointer`, `trim` or `skip` and the reason), `nanite.subagent` (a subtask's
child conversation, with `variant`, `parent_id` and `depth`, and `status`
when done; state `progress` carries `step`, `tool` and `status_line` while
it runs, and a background subtask's start and progress carry `background`) and
`nanite.compact` (`value.state` is `start`, `done` or `failed`; `start`
and `done` carry `before` and `request_before`, `done` also `after` and
`request_after`: the conversation's and the whole request's estimated
tokens). `run.finish`
has reason `turn_limit` at the step limit and `length` at the model's output
limit. A cancelled turn ends in `run.abort`, a failed one in `run.error` with
code `turn_failed`. The `ask_user` tool is declined.

## Warden auth

An agent directory with `identity.yaml` (see
[agent-directory.md](agent-directory.md#identity-and-warden-auth)) gets
short-lived Warden tokens for providers with `auth: warden` and for MCP
servers named in its `mcp` section. Nothing else is needed from the host.
`ProviderSpec` entries in `Options.Providers` take `Auth: authored.AuthWarden`
with `Audience` and `Scopes` the same way, and use the directory's identity.

When the agent has no grant for an audience, Nanite files a grant request
and calls `Options.OnAuthWaiting` with an `agent.AuthWaiting` (request id,
status, tier, audience and scopes; nothing secret). Show it to the owner,
for example as an activity of kind `agent.ActivityAuthWaiting`
(`nanite.auth.waiting`), so they can approve it. The turn that needed the
token fails with an error naming the request; a later turn mints once the
request is approved.

`AuthWaiting.Conversation` names the conversation whose turn needed the
grant and `AuthWaiting.For` what needed it (`provider <name>` or
`MCP server <name>`); the grant request's purpose names both too, so the
approval card says what it is for. `Agent.AuthRequest` looks a request up,
and `Agent.AuthDecided` tells the agent a request was decided so the next
token request checks it at once.

The chatrunner does all of this for a chat: it publishes a
`nanite.auth.waiting` activity on the chat once per request (request id,
status, tier, audience, scopes and `for`), ends the turn with a run error
that says it is waiting for that request, and watches the request (every
`Options.AuthPoll`, default 30s, doubling up to five minutes; the watch is
kept in host state, so a restart goes on watching). When the request is
decided, each chat that waited gets a notice of kind `auth`
(`chatrunner.NoticeKindAuth`): on approval it says to continue, and with
`Options.NoticeTurns` it starts a notice turn that retries; on a denial or
expiry it says so, and the next attempt files a new request. A chat whose
own later turn already got the token is not told again, including after a
restart: the source persists its conversation/request waiting set and pending
request IDs in engine-owned state, without persisting minted tokens. Waiters
older than 24 hours are dropped on load and save. Invalid saved state logs a
warning and starts empty; the next save replaces it. When several chats
waited, their notices are spaced out; and a chat with no notice turn left
(or without `NoticeTurns`) is asked to send its message again instead. The
watch stops when Warden no longer shows the request (not found or
forbidden), when the agent has no Warden identity, or after
`Options.AuthWaitMax` (default 24 hours) without a decision; each chat that
waited is told. A host that is pushed decisions (from Gatecrasher or
Warden) calls `Runner.AuthDecided(ctx, requestID, status)` itself. It accepts
`approved`, `denied`, `expired` or `withdrawn`, ignoring case and surrounding
whitespace; `granted` is an alias for `approved`. Other statuses return an
error without consuming the watch. `Options.AuthStatus` replaces the lookup
the polling uses; unknown poll statuses leave the watch active.
`Options.Agent.OnAuthGranted` sees a conversation that waited get its
token.

`agent.ErrReenroll` (matched with `errors.Is`) means the parent credential
can no longer be used safely; see the agent directory doc for recovery.

Out of scope for now: launcher token exchange for subtasks or launched
agents (each gets the agent's own tokens), signing a verified run token,
and accepting Warden tokens on Nanite's own endpoints.

## Daily budget and stop-all

`Options.DailyTokenBudget` sets an agent-wide token cap for each UTC day. A
positive option overrides `host.yaml`'s `runtime.daily_token_budget`; zero uses
the file, and an unset file value disables the cap. Negative values are refused.
With a cap enabled, the count survives close/reopen in the agent state database and includes input,
output and cached tokens across conversations, foreground and background
subtasks, without counting child roll-ups twice. Helper completions and
compaction summaries use estimated tokens because their provider interface does
not return usage. Dollar budgets are not supported.

At the cap, new turns, resumed turns, dispatches, subtasks and model requests
return `ErrDailyBudget`. This is a local admission cap: requests already in
flight may report usage beyond it; it is not a gateway billing ceiling. Missing
provider usage cannot be counted. At 80%, one `BudgetWarning` is emitted per
UTC day, with a warning log and runtime event; conversation work also posts a
`budget` notice to the root conversation. The warning marker is persisted.
Invalid ledger data logs a warning and starts an empty ledger for today. A
ledger write failure keeps the count in memory and preserves the model response;
the next usage report retries persistence, including any pending threshold
notice. Usage since the last successful write can be lost on restart. With no
cap, ledger writes are skipped.

`a.StopAll(ctx)` cancels running turns, their subtasks and background jobs, and
waits for cleanup. It latches admission off: later work returns `ErrStopped`;
close and reopen the agent to run again. A cancelled context stops waiting,
while cancellation continues. Tools and custom providers must honor their
contexts. The operation is idempotent and does not discard interrupted turns.

A private local Unix socket exposes the same operation to `nanite stop --all
--dir <agent-directory>`. It contacts the existing process, including an embedded
agent, without opening its database or acquiring its agent lock. With a custom
`Options.DataDir`, use the embedding API. The socket endpoint is removed on
Close; no network listener is opened. If the local socket cannot start (for
example, the temporary directory is unavailable), Open logs a warning and
continues without CLI control; the embedding `StopAll` API remains available.

## Registry tool installation

`Options.ToolRegistry` accepts a host-supplied `toolregistry.Client`. When set,
`BuiltinTools` includes `tool_install`; installation pins and verifies content
without granting execution approval. See [tool registry](tool-registry.md) for
the draft contract, development CLI and deferred shared-service integration.

## Tether mailbox

Set `identity.tether` in `host.yaml` to an existing `msg://agent/<instance>/<id>`
address, or `auto` to register one. Registration uses a locally persisted external
ID; reopening the same data directory reuses it, including after a lost HTTP
response. `Agent.TetherURN()` reports the address, which also appears in the
agent's system context. Disabling the setting disables the integration.

Supply transport credentials through the host, not authored files:

```go
opts.Agent.Tether = &agent.TetherConfig{
    Endpoint: tetherURL,
    CredentialFile: tetherCredentialPath,
}
opts.Mailbox = &chatrunner.MailboxOptions{
    ConversationID: inboxChatID,
    PollInterval: 30 * time.Second,
}
opts.Observe = service.Observe
```

The inbox is a host chat conversation. `Observe` must adopt and drain runs as
`chat.Service.Observe` does. Polling starts after the first interval (30 seconds
by default); poll errors use exponential backoff up to at least one minute. The
bridge lists unread mail without consuming it, stores stable keyed notices, and
drains the oldest page in chronological order, one message per turn, and starts notice turns independently of the three-notice chain throttle. Mail is
JSON-framed as sender data with an explicitly unverified sender address, never system or developer instructions. Outgoing
mail uses the host's configured Tether MCP tools; the bridge adds no send tool.

Tether is marked read after a turn carrying the notice completes successfully.
A notice trimmed to fit the session slot includes an explicit trim marker and
counts as delivered; it does not trigger repeated turns. A failed acknowledgement is retried without another model turn,
including after restart. Each message has a persisted limit of three bridge
turn attempts, with delays of two then four poll intervals before retries. At
the limit, the bridge removes the pending notice, persists a parked tombstone,
logs an error with the message ID for host operators, and marks the message read
so later mail can proceed. Hosts can inspect parked messages in Tether. Interrupted turns
wait for the runner's normal resume/discard recovery policy. As with other
interrupted work, external tool side effects need their own idempotency keys:
this does not promise exactly-once side effects across a process crash. Keep the
agent data directory to preserve registration and delivery receipts.

The endpoint must use HTTPS except on loopback. The credential is loaded from
a regular file that refuses any group/other permission bits; the token is not
an authored setting or a raw configuration string. Requests are
bounded to 30 seconds, redirects are refused, and the credential is registered
with the agent redactor. This integration uses Tether credentials; Warden auth
and push wakes are not implemented.
