# Running Nanite as an ACP agent

`nanite acp` serves Nanite over the [Agent Client Protocol](https://agentclientprotocol.com) (ACP
v1) on stdin and stdout, so an editor or another ACP client can run it the way it runs any ACP
agent. The protocol is `github.com/hollis-labs/libs/agent/acp`. Its
[DESIGN.md](https://github.com/hollis-labs/libs/blob/main/agent/acp/DESIGN.md) records why it is
hand-rolled rather than built on `coder/acp-go-sdk`.

```sh
nanite acp                 # each session's cwd picks the agent, as `nanite` does in a directory
nanite acp -C ./my-agent   # every session runs this agent directory, in the session's cwd
```

Standard output carries only protocol frames. Logs and warnings go to standard error.

## Which agent a session runs

The client gives each session a `cwd` (session/new, session/load, session/resume). Nanite places
the session the way the CLI places a run:

| Case | Agent | Session state |
| --- | --- | --- |
| `-C <dir>` | `<dir>` | `<dir>/.nanite`, shared by every session (one conversation each) |
| no `-C`, `cwd` is an agent directory | `cwd` | `cwd/.nanite`, shared, as above |
| no `-C`, any other `cwd` | the home (`$NANITE_HOME`, default `~/.nanite`) | `~/.nanite/projects/<workspace>/<session id>/`, as `--session-id` keeps it ([workspace mode](workspace.md)) |

In workspace mode the session reads what `nanite` reads in that directory: the `AGENTS.md` layers,
`.nanite/settings.json` (permission rules and `defaultMode`), `.mcp.json` and `.nanite/skills`.
An agent directory's data directory is open for one session at a time. Sessions of the same
agent directory take turns with it: a session's agent is reopened when another session had it,
and a prompt fails while another session's turn is running there.

## Sessions and transcripts

- **session/new** mints a ULID, the session id. It names the session's state (above) and the
  chat conversation whose Nanite conversation is `chat-<ULID>` (`chatrunner.ConversationID`).
  The conversation is created at once, so a session with no turns can still be loaded.
- **session/load** replays the session's transcript as `session/update` before it answers.
- **session/resume** answers without replay unless the client sends `replayFrom`. Nanite
  advertises replay on resume (`sessionCapabilities.resume._meta["com.github.hollis-labs.acp/replay"]`
  with cursor `start`), so a v1 client may ask for it. The replay ends with one `replay_complete`.
- **session/close** releases the session's agent.
- An unknown session id, or one with no state for that `cwd`, is error `-32002`.

A turn left unfinished when the process died is kept, as the chat host keeps it: the next prompt
in the session replaces it.

## MCP servers

The servers in session/new (or load and resume) are added to the agent's and the project's
`.mcp.json` servers. A server with the same name replaces the configured one. stdio, `http` and
`sse` servers are accepted.

## Turns

Each prompt is one chat turn on [`chatrunner`](embedding.md), the runner the chat host uses.
Nanite's events become chatstream events there, and this table says what goes on the ACP wire:

| Nanite event (chatrunner's chatstream event) | ACP |
| --- | --- |
| `TextDelta` (text `part.delta`) | `agent_message_chunk` |
| `Thinking` (reasoning `part.delta`) | `agent_thought_chunk` |
| a text or reasoning part that arrived whole | one chunk with its text |
| `ToolCallStarted` (tool_call part) | `tool_call`: `toolCallId`, `title` the tool, `kind`, `status: pending`, `rawInput` |
| `ToolCallFinished` (tool_result part) | `tool_call_update`: `status` `completed` or `failed`, the result text as `content` |
| `PermissionAsked` (`approval.request`) | `session/request_permission` for that tool call (below) |
| `RunFinished` (`run.finish`) | the prompt's `stopReason`: `end_turn`; `max_tokens` (length or context window); `max_turn_requests` (step limit); `refusal` |
| cancelled (`run.abort`) | `stopReason: cancelled` |
| `RunFailed` (`run.error`) | a JSON-RPC error for session/prompt |
| `InputInjected` (activity `nanite.input`): steering input the turn took | `user_message_chunk` with the input |
| slots, usage, steering reflexes, notices and other activities | not sent (ACP v1 has no update for them) |

Tool kinds: `read_file` and `list_dir` are `read`; `write_file` and `edit_file` `edit`; `bash`
`execute`; `search_files`, `find_files` and `search_history` `search`; others `other`.

The prompt's `text` blocks are the user's message, and each `resource_link` adds a line with its
name and URI. Other content is ignored: no prompt capability beyond the baseline is advertised.

`session/cancel` cancels the turn. A prompt sent during a turn waits for it; to add to the
running turn instead, steer it.

## Config options

session/new, session/load and session/resume answer with two `configOptions`, set with
`session/set_config_option`. Their ids are fixed:

| id | category | type | values | effect |
| --- | --- | --- | --- | --- |
| `model` | `model` | `select` | the agent's chat model, the other models it names for the same provider (providers.yaml uses, subtask variants), embedders' `Options.Models`, and for the built-in `anthropic` provider `claude-opus-5-5`, `claude-sonnet-5-5`, `claude-haiku-5-5` | the chat model of the session's turns, as `--model` sets it for a run |
| `effort` | `thought_level` | `select` | `default`, `low`, `medium`, `high` | how much the model reasons (below) |

Effort reaches the provider as it takes it:

| Model | `low` / `medium` / `high` | `default` |
| --- | --- | --- |
| Claude 4.6 and later, all Claude 5 (adaptive thinking) | `thinking: {type: adaptive}` and `output_config.effort` of the same name | nothing sent: the model's default effort |
| older Claude models (thinking budget) | no thinking / `budget_tokens` 8000 / 20000 (kept below `max_tokens`) | no thinking |
| OpenAI reasoning models | `low` / `medium` / `high` reasoning effort | the adapter's default |

Effort cannot turn reasoning off on adaptive models: Claude 5 models (Opus 5.5 and Sonnet 5.5 among
them) always think adaptively, and `low` is their least reasoning. A new session starts at
`default`.

`currentValue` is what the next turn uses: the session's own choice, or else the agent's (its chat
model; `default` for effort, which uses `Options.Effort` when an embedder sets one). A change
applies from the next turn (a running turn keeps what it started with), is kept with the
conversation (so session/load and resume, in this process or a new one, show and use it), and is
answered with every option. A `config_option_update` with every option is also sent. An unknown
option id, a value that is not offered or a value that is not a string is error `-32602`, and
nothing changes. Setting `default` clears the session's effort. A turn's context manifest records
its `effort`.

```json
{"sessionId": "...", "configId": "effort", "value": "high"}
```

## Steering

Nanite takes input in the middle of a turn, as Tether sends it to claude-agent-acp and codex-acp.
The initialize result advertises it at its top level (not under `agentCapabilities._meta`):

```json
{"protocolVersion": 1, "agentCapabilities": {...}, "_meta": {"steering": {"supported": true}}}
```

The client sends the request `_session/steering`:

```json
{"sessionId": "...", "prompt": [{"type": "text", "text": "Also check the tests."}],
 "_meta": {"steering": {"idleBehavior": "promptRequired"}}}
```

| Session | Answer |
| --- | --- |
| a turn is running and takes the input | `{"outcome": "injected"}` |
| no turn is running, or the turn is ending or cancelled | `{"outcome": "promptRequired"}`: send it as `session/prompt` |
| unknown session | error `-32002` |
| no text in `prompt` | error `-32602` |

Injected input (the prompt's text, with a line per `resource_link`, as for session/prompt) is
stored in the transcript as a user message and sent with the turn's next model request: after the
tool results of the current step, or, when the model was giving its final answer, as one more
request in the same turn. Several injections before one request are one message with a text
block each. The turn reports each with one `user_message_chunk`, and session/load (and resume
with replay) show it once, in its place. Input the turn accepted but could not give the model,
because the turn stopped at a step or budget limit, failed or was cancelled, is still stored at
the end of the turn, so the next prompt sees it. After `session/cancel` the turn answers
`promptRequired`. A steer racing a cancel gets one of the two answers, never both. A steer is
for the turn running when it arrives (in wire order with prompts and cancels): if that turn ends
before it takes the input, the answer is `promptRequired` and no later turn ever receives it.

Embedded hosts use the same mechanism: `agent.Run.Inject` (or the `chatrunner.Injector` that
`Runner.Start`'s run implements) and the `InputInjected` event.

## Permissions

The agent's own permission rules and mode decide which calls ask (`permissions.yaml`, the
project's `.nanite/settings.json`, `host.yaml`'s `permissions.mode`), as do PreToolUse hooks that
answer `ask` ([hooks](hooks.md)). The client may choose another mode for the session (session
modes, below); nothing else here changes them. A call that asks is put to the client with
`session/request_permission`:

| Option | Kind | Nanite's answer |
| --- | --- | --- |
| Allow once | `allow_once` | allow this call |
| Allow for this session | `allow_always` | allow this tool for the rest of the conversation (not offered for a subtask's relayed ask, which is answered once) |
| Reject | `reject_once` | deny |

A cancelled request (the turn was cancelled) denies the call.

## Session modes

session/new, session/load and session/resume answer with `modes`: Nanite's permission modes,
whose ids are fixed. `currentModeId` is the session's own choice, or else the agent's mode (its
configuration's, `default` when it sets none).

| id | Tool calls with no rule of their own |
| --- | --- |
| `default` | read-only and other non-destructive tools run; file edits (`write_file`, `edit_file`) and destructive tools ask |
| `accept-edits` | file edits run; destructive tools and other writes ask |
| `plan` | read-only tools run; every other tool is refused |
| `yolo` | every tool runs without asking |

`session/set_mode` sets the session's mode. It is kept with the conversation (session/load and
resume show it), applies from the next tool decision, inside a running turn too, and to the
session's subtasks, which are decided as their root. A `current_mode_update` is sent. An unknown
mode is error `-32602`.

In every mode the agent's rules come first: a call a rule denies is refused, in `yolo` too, and a
rule's `ask` asks (except in `yolo` and `plan`, whose own decision follows the denies). A
PreToolUse hook's `ask` still asks in any mode. `yolo` is the client's choice for that session
only; `nanite acp` starts every session in the agent's configured mode.

The mode is not also offered as a `mode` config option. ACP lets an agent offer either; Nanite
offers session modes, the ids Tether's adapter uses, so that the mode has one source of truth.
