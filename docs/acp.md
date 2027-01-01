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

## Running in a Tether seat

A Tether or Cerberus seat runs `nanite acp` as its ACP agent. Everything it needs comes from the
command line and the environment the seat passes; nothing below needs Nanite's code.

### Command line

```json
["/home/<user>/.local/bin/nanite", "acp"]
```

Give the binary's absolute path: a seat may run with a private `HOME`, where `~` names another
directory. Without `-C`, each session's `cwd` decides what runs (the table below): a workspace runs
the Nanite home's agent. Add `"-C", "<agent-directory>"` only when every session of the seat must
run one agent directory (its own `agent.md`, permissions and providers), whatever the cwd.
`nanite --help` lists `acp`; `nanite acp --help` prints its usage.

### State

The Nanite home is `$NANITE_HOME`, default `$HOME/.nanite`. The first run sets it up (`agent.md`,
`host.yaml`) and says so on standard error. A session in a workspace keeps its state in
`$NANITE_HOME/projects/<workspace>/<session id>/` (`nanite.db`, `transcripts/`, `traces/`), where
`<workspace>` is the cwd's absolute path with each `/` made `-`. A seat whose `HOME` is private
per workspace gets a fresh home each time; set `NANITE_HOME` to one directory the seat keeps when
sessions should be loaded and resumed later.

### Credentials

A built-in provider's key (`anthropic`, `openai`) is looked for in this order; the first found
is used:

1. `NANITE_PROVIDER_KEY_REF_<PROVIDER>`: a key reference, such as
   `NANITE_PROVIDER_KEY_REF_ANTHROPIC=file:///srv/seat/llm.token`. `<PROVIDER>` is the provider
   name in upper case, other characters than letters and digits made `_` (a providers.yaml
   provider `my-gateway` is `NANITE_PROVIDER_KEY_REF_MY_GATEWAY`, tried before its `key_ref`).
2. `NANITE_GATEWAY_KEY_REF`, else `nanite.gateway.key_ref` in the configuration file
   (`$XDG_CONFIG_HOME/nanite/nanite.yaml`, default `~/.config/nanite/nanite.yaml`, or the file
   `NANITE_CONFIG` names).
3. `keychain://nanite/provider/<provider>`: the macOS keychain. Linux hosts have no keychain
   backend here.
4. With `NANITE_PROVIDER_KEY_ENV=1` only: `ANTHROPIC_API_KEY` or `OPENAI_API_KEY`.

`NANITE_GATEWAY_URL` sends requests to another base URL (a gateway, or the provider's own, such
as `https://api.anthropic.com`; for `openai` include `/v1`); it does not change where the key comes
from.

A private `HOME` or `XDG_CONFIG_HOME` hides the configuration file and the keychain entry, and
then the first turn fails with `resolve anthropic provider key: … not_found:
keychain://nanite/provider/anthropic (set NANITE_PROVIDER_KEY_REF_ANTHROPIC=…, or …)`. Use one of
these environment-only recipes:

| Recipe | Environment | Notes |
| --- | --- | --- |
| Key reference (preferred) | `NANITE_PROVIDER_KEY_REF_ANTHROPIC=file:///<abs>/llm.token` | No secret in the environment. This version on. |
| Gateway key reference | `NANITE_GATEWAY_URL=https://api.anthropic.com` and `NANITE_GATEWAY_KEY_REF=file:///<abs>/llm.token` | The same, and works on v0.22.0 too. Use your gateway's URL for a gateway. |
| Key in the environment | `NANITE_PROVIDER_KEY_ENV=1` and `ANTHROPIC_API_KEY=…` | Puts the secret in the seat's environment; use only where no key file can be provided. |

A `file://` key file must be an absolute path (not `~/`, which a private `HOME` moves), a regular
file owned by the user the seat runs as, mode `0600` or tighter, not empty, and not reached
through a symbolic link that leads outside the user's home (on macOS write `/private/var/...`,
not `/var/...`). The file holds the key only; Nanite never prints it, and errors name the path
and the rule that failed, never the contents.

`auth: warden` (short-lived tokens for the `llm-gateway` audience, [agent-directory.md](agent-directory.md#identity-and-warden-auth))
needs a Warden identity enrolled for each seat (`identity.yaml` in the agent directory) and a
gateway that accepts those tokens. It has not been verified for fleet seats as of 2026-12-27, so
it is not the recommended setup yet.

### Fleet seats: the LLM gateway

Fleet seats use the fleet's LLM gateway (`https://<gateway>/api/llm-gateway`; the fleet's seat
configuration has the host). Its model aliases
are wire-specific: each alias answers on one API (Anthropic Messages, OpenAI Chat Completions or
OpenAI Responses), and an alias asked on another wire answers `model_not_available`. So the seat's
agent home names one provider per wire, each listing the aliases it serves, with `use.chat`
selecting the default. `-C <agent-directory>` is the only flag `nanite acp` accepts: the seat sets everything here
through the home's files and the environment.

The seat's environment points `NANITE_HOME` at that agent home (with its `host.yaml`, `agent.md`
and this `providers.yaml`):

```yaml
# $NANITE_HOME/providers.yaml, as the fleet plants it, plus the models lists
providers:
  station:        {wire: openai-responses, base_url: https://<gateway>/api/llm-gateway/v1, key_ref: file://<home>/.config/nanite/gateway.key,
                   models: [go-gpt]}
  station-chat:   {wire: openai-chat,      base_url: https://<gateway>/api/llm-gateway/v1, key_ref: file://<home>/.config/nanite/gateway.key,
                   models: [go-glm, go-deepseek, go-deepseek-pro, openai-mini, gemini-flash]}
  station-claude: {wire: anthropic,        base_url: https://<gateway>/api/llm-gateway,    key_ref: file://<home>/.config/nanite/gateway.key,
                   models: [{id: anthropic-sonnet, effort: adaptive}, {id: anthropic-opus, effort: adaptive}, go-haiku]}
use:
  chat: {provider: station-claude, model: anthropic-sonnet}   # the fleet default
```

The provider names `station`, `station-chat` and `station-claude` (and the `X-Station-Session` header below) are the live keys the fleet plants for the LLM gateway; they are legacy names, and the rename is tracked in CW-20261231-0002 Part B.

| Wire | `base_url` | Requests go to |
| --- | --- | --- |
| `anthropic` | `…/api/llm-gateway` (no `/v1`) | `…/api/llm-gateway/v1/messages` |
| `openai-responses` | `…/api/llm-gateway/v1` | `…/v1/responses` |
| `openai-chat` | `…/api/llm-gateway/v1` | `…/v1/chat/completions` |

An Anthropic-wire `base_url` that ends in `/v1` asks for `/v1/v1/messages`, which the gateway
answers 404; the turn's error then says so. A model asked on a wire that does not serve it fails
with `model_not_available` and an error naming the provider and wire to check. Verified on
v0.22.0 (2026-12-27): `go-gpt` answers only on `openai-responses`; `go-glm`, `go-deepseek`,
`openai-mini` and `gemini-flash` on `openai-chat` (`openai-mini` fails on Responses); the built-in
`openai` provider picks the wrong wire for `go-gpt`, so name the wire explicitly as above.
`anthropic-opus`, `anthropic-sonnet` and `go-haiku` answer on the Anthropic wire.

The ACP `model` option then offers `station-claude/anthropic-sonnet` (current),
`station-claude/anthropic-opus`, `station/go-gpt`, `station-chat/go-glm` and the rest, and a
session switches between them, and so between wires, with `set_config_option`: a session that
needs Opus sets `{"configId": "model", "value": "station-claude/anthropic-opus"}`. Without the
`models` lists a seat offers only its `use.chat` model (`station-claude/anthropic-sonnet`): the
homes the fleet plants today have none, so whoever generates them adds the lists for an ACP
client to see every alias. `NANITE_DEFAULT_MODEL` is the model of a home whose `host.yaml` names no `runtime.model` (and the
model `nanite auth status` reports when there is no agent directory); it never overrides a model
the home names. An explicit `use.chat` in providers.yaml comes first: it selects the provider and
model, so a gateway seat sets `use.chat` and needs no `NANITE_DEFAULT_MODEL`. Every request carries `X-Station-Session` (the session's
conversation), which the gateway needs for `go-glm`, on every wire and after every switch.

### What the seat passes

- The credential recipe above (one of them), or for a fleet seat the gateway home's `key_ref`s.
- `NANITE_HOME`: the seat's agent home for a fleet seat; otherwise when sessions should outlive
  the seat's `HOME`.
- `NANITE_GATEWAY_URL`, for a single gateway with the built-in provider.
- `NANITE_DEFAULT_MODEL`, only for a home whose `host.yaml` and providers.yaml name no model.

A fleet gateway seat also needs its agent home's `providers.yaml` (above). Check the same
environment before the first session; `auth status`
never shows the key:

```sh
env NANITE_PROVIDER_KEY_REF_ANTHROPIC=file:///srv/seat/llm.token nanite auth status
# anthropic: key found (file:///srv/seat/llm.token); model claude-sonnet-5-5
nanite auth status --json   # {"loggedIn":true,...}; exit status 0 either way
```

Without a key it prints `no key found (tried [...])`, exits non-zero and names the options above.

On 2026-12-27 all ten Linux fleet installs of v0.22.0, and the fabric-managed build, reported
`no key found`: a fleet seat answers no prompt until one of the recipes is set up.

To check a seat setup from scratch, with a fresh `HOME` and `XDG_CONFIG_HOME` and the environment
alone:

```sh
seat=$(mktemp -d)
mkdir -p "$seat/home" "$seat/xdg" "$seat/work" && cd "$seat/work"
env -i PATH="$PATH" HOME="$seat/home" XDG_CONFIG_HOME="$seat/xdg" \
  NANITE_PROVIDER_KEY_REF_ANTHROPIC=file:///<abs>/llm.token nanite auth status
```

Then start `nanite acp` with the same environment and send initialize, session/new (with
`"cwd"` the work directory) and a session/prompt: the turn answers with `stopReason: end_turn`.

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
| `model` | `model` | `select` | `<provider>/<model>` ids (below) | the chat model of the session's turns, on its provider: that provider's wire, `base_url` and key |
| `effort` | `thought_level` | `select` | `default`, `low`, `medium`, `high` | how much the model reasons (below) |

A model id is `<provider>/<model>`: the provider is a [providers.yaml](agent-directory.md)
provider or a built-in one (`anthropic`, `openai`), and the id splits at its first `/` (provider
names never contain one), so `station/go-gpt`, `station-claude/anthropic-opus` or
`anthropic/claude-sonnet-5-5`. The model option offers, in order: the chat selection; the model of
every providers.yaml `use` and subtask variant, on its provider; each named provider's `models`
list; an embedder's `Options.Models` (on the chat provider); and the current models of a built-in
provider (`anthropic`: `claude-opus-5-5`, `claude-sonnet-5-5`, `claude-haiku-5-5`; `openai`:
`gpt-6-astra`, `gpt-5.6`) only when its key is present: a `file://` key reference whose file
exists, or an `env://` variable that is set. Offering models never reads a key, and the keychain
is not consulted for it, so a key kept only in the keychain does not add its family (an explicit
`use` still names a model). A gateway
seat with no Anthropic key offers no `anthropic/claude-*`; providers.yaml providers are always
listed. Each value's name says its provider and wire
(`go-glm (station-chat, openai-chat)`). Values and `currentValue` are always provider-qualified,
and the session keeps the qualified id, so a resumed session uses the same provider.
`set_config_option` also takes a bare model: the chat provider's if it offers it, else the one
provider's that does; a bare model two other providers offer, or a model no provider offers, is
`-32602`. Choosing a model of another provider sends the next turn through that provider.

A providers.yaml effort hint (`effort: adaptive | budget | none` on a provider or a `models`
entry, [agent-directory.md](agent-directory.md)) decides first, for a model whose name says
nothing, such as a gateway alias: `adaptive` and `budget` offer `low`, `medium` and `high` (sent as
adaptive thinking with `output_config.effort`, or as a thinking budget), `none` only `default`.
`adaptive` and `budget` are accepted on the Anthropic wire only; on another wire the agent directory
is refused, so no offered level goes unsent. A thinking budget is sent without the
`anthropic-beta` header when the provider sets `disable_anthropic_beta`.
Without a hint, the `effort` values are `default` and the levels the current model takes: `low`, `medium` and
`high` on the Anthropic wire for a Claude model (`claude-*`) and on the `openai` and
`openai-responses` wires; only `default` on `openai-chat` (Chat Completions carries no effort) and
for a gateway alias on the Anthropic wire (`anthropic-opus`; Nanite does not know whether it takes
a thinking budget or an effort level). Setting a level the model does not take is `-32602`.
Switching to a model that does not take the session's effort resets the effort to `default`; the
switch never fails because of it, and the answer and its one `config_option_update` carry both
options. Choice changes are applied one at a time, so `set_mode` and `set_config_option` racing
each other both stick.

Effort reaches the provider as it takes it:

| Model | `low` / `medium` / `high` | `default` |
| --- | --- | --- |
| Claude 4.6 and later, all Claude 5 (adaptive thinking) | `thinking: {type: adaptive}` and `output_config.effort` of the same name | nothing sent: the model's default effort |
| older Claude models (thinking budget) | no thinking / `budget_tokens` 8000 / 20000 (kept below `max_tokens`) | no thinking |
| OpenAI reasoning models | `low` / `medium` / `high` reasoning effort (Responses) | nothing sent: the model's default; except a Chat Completions turn with tools on GPT-5.5 or later, which sends `reasoning_effort: none` (their medium default is refused with tools); GPT-5.1 to 5.4 default to none and get nothing |

At `default` no request carries a reasoning, effort or thinking setting on any wire. The one field
Nanite still sends there is Chat Completions' `reasoning_effort: none` for GPT-5.5 and later
(which default to medium reasoning), on a turn with tools: without it the API refuses the tools.
GPT-5.1 to 5.4 already default to none and get nothing.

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

### A steer survives the agent stopping

`injected` is durable: before Nanite answers it, the input is in the session's transcript, one
fsynced record with its own id and the turn it was given to. The message that stores the input
lists that id and clears it in the same record, so wherever the process stops (SIGKILL, a power
loss), each injected input is afterwards either stored in its place or pending, never both and
never lost.

- **Stored before the stop.** It replays as an ordinary `user_message_chunk` in its place, and the
  model sees it in the history of the next turn, once.
- **Pending (accepted, never stored).** session/load (and resume with replay) shows it after the
  history, once, as a `user_message_chunk` marked `"_meta": {"recovered": true}`. Loading or
  resuming never starts a turn. The session's next prompt stores it at the front of that turn's
  user message, ahead of the new text, and sends it to the model there, once; from then on it
  replays in that message, still marked `recovered`.

A turn is ready for steering once it has opened its transcript; a steer that arrives before that
waits for it (or answers `promptRequired` if the turn ends first). Embedded hosts read pending
input with `Conversation.PendingInput`; stored recovered input is a text block named
`agent.RecoveredInputBlock`.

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
