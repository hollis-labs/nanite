# Changelog

## 0.23.7

Torque CW-20261227-0069: the L1 release (34298, 34300) and the D1 review findings (34269–34272).

- **Conversations steered with 0.23.0–0.23.5 can resume again** (K1). Those versions stored a steer
  as a plain user message inside the running turn, which the integrity check reported as a second
  person's message (`illegal_role_ordering`, unsafe), so resuming or the next prompt was refused.
  Such a message (plain unnamed text, inside the running turn, after its first message, with no tool
  call waiting for a result) is now accepted, as an Info finding `legacy_steer_accepted` naming its
  line. Any other stray user message stays unsafe.
- **A bad skill in the agent's own `skills/` no longer fails the session** (L1). `session/new` (and
  every entry point that loads an agent directory) failed with `-32603 load agent: …` when the agent
  home held one malformed `SKILL.md` (an unquoted `: ` in a description, say). Agent directories now
  load with `agent/agentdir` v0.8.0's tolerant listing, as host skill directories already did: a
  frontmatter strict YAML rejects is read leniently, an unreadable skill (or a `skills/` directory
  that cannot be listed) is skipped and named on standard error, and `nanite validate` warns about
  it. Host skill directories use the same listing (one implementation).
- **A steer that failed to commit is never recovered** (D9a). When a steer's record reached the disk
  but its index update failed, the agent answered `promptRequired` yet the record survived, so after
  a crash it came back as a recovered steer beside the client's resend. A `nanite.input.void` record
  now voids it before the answer.
- **Resuming an interrupted turn folds its own pending steer** (D9b). `Conversation.Resume` skipped
  a steer the interrupted turn had accepted; it is now stored and sent once.
- **No crash points in release builds** (CH1). The crash-test hook is compiled only with
  `-tags crashpoint`; `NANITE_TEST_CRASHPOINT` has no effect on any other build.
- Dependencies: `agent/agentdir` v0.8.0; Substrate at hollis-labs/substrate#116 (the BOM with it).

- **Effort hints match the wire** (J1, 34269). `adaptive` and `budget` are Anthropic thinking: on an
  `openai-chat`, `openai` or `openai-responses` provider (or one of its models) they are now refused
  by `nanite validate` and when the agent directory loads, naming the wire, instead of offering
  `low`/`medium`/`high` that no request carried. `none` stays valid on any wire.
- **A thinking budget without the beta header** (J2, 34270). With `disable_anthropic_beta: true`,
  a `budget` hint (and an older Claude model) offered `medium` and `high` but sent no budget: the
  budget was tied to the interleaved-thinking beta. `thinking.budget_tokens` needs no beta, so it is
  now sent (8000, 20000) without the header; only interleaving between tool calls needs the beta.
- **An empty or null effort is refused** (J3, 34271), on a provider or a `models` entry, instead of
  silently inheriting. Leave the key out to inherit.
- **`ProviderSpec.Models` is `[]string` again** (J4, 34272), as before 0.23.5, so existing Go
  embedders compile. Per-model hints are the new `ProviderSpec.ModelEfforts` (model → hint), which
  providers.yaml's `{id, effort}` entries fill. Code written against 0.23.5's `[]ModelEntry` must
  move to `Models` plus `ModelEfforts`.

## 0.23.6

- **Durable steering (D9).** An `injected` answer to `_session/steering` (and a successful
  `Run.Inject`) now means the input is in the transcript: one fsynced `nanite.input.pending`
  record, with its id and turn, written before the answer. The message that stores it lists it
  (`nanite_inputs`) and clears it in the same record. After a SIGKILL each input is stored or
  pending, never both: session/load shows pending input once after the history, marked
  `_meta.recovered: true`, without starting a turn, and the next prompt sends it to the model once,
  ahead of its own text, in a text block named `agent.RecoveredInputBlock`. Real-process tests kill
  `nanite acp` after the answer and before the turn takes the input, after the storing record and
  before the index commits it, and across two resumes; each checks the replay and the model request
  carry the input exactly once. New `Conversation.PendingInput`, `agent.PendingInput` and
  `Message.Inputs`; index migration 11 (`pending_inputs`).
- **Integrity check accepts stored steering.** A user message later in a turn that lists the inputs
  it stores is steering, not a second person's message (`illegal_role_ordering`). Steering stored by
  0.23.0 to 0.23.5 has no such list and is still reported unsafe when a check runs.

## 0.23.5

- **Effort hints in providers.yaml (D1).** A provider or a `models` entry (now a name or
  `{id, effort}`) can say how a model takes a reasoning effort when its name does not tell, as for
  a gateway alias: `adaptive` (adaptive thinking with `output_config.effort`), `budget` (a thinking
  budget) or `none` (only `default` offered). The ACP `effort` option and each request follow it;
  without a hint the name decides as before. `nanite validate` refuses other values; the fleet
  example marks `anthropic-opus` and `anthropic-sonnet` adaptive. New `agent.ModelEntry` and
  `EffortHint*` constants.

## 0.23.4

- **Dependencies (D8)**: Substrate at the revision carrying hollis-labs/substrate#115
  (`libs/agent/acp` v0.2.0 in the BOM) and `libs/agent/chat` v0.4.1, which keeps a steer the turn
  took in its run's stream. `project.yaml` matches `go.mod`, and `substrate pins check --app .`
  passes again (skipped from 0.23.0 to 0.23.3). A steer that arrives as its turn ends is either
  injected and shown exactly once live and in replay, or answered `promptRequired`
  (`TestSteeringNearTurnEnd`).

## 0.23.3

- **Skipped skills are said at session/new** (G8). The fleet's `-32603 skills in …/.claude/skills`
  came from `session/new`, which loads the definition (with the workspace's `.claude`, `.agents`
  and `.nanite` skill directories) to build the ACP model options; since 0.23.1 that load skips a
  bad skill, and it now also logs each skipped skill (file and reason) to standard error, once,
  before any turn. A real `nanite acp` test drives that entry point; on 0.23.0 it fails with the
  fleet's exact error.
- **Docs**: the effort mapping states the final Chat Completions rule: `reasoning_effort: none` only
  on tool turns of GPT-5.5 and later (G4).

## 0.23.2

Review findings on 0.23.1 (Torque CW-20261227-0069, checklist 34238).

- **No userinfo in a key reference, for any scheme** (34231, security). `file://` keeps its whole
  remainder as a path, so userinfo there was still shown by `auth status` (text and `--json`);
  it is now stripped from every scheme's reference and from resolver errors.
- **Model offers find every file reference the resolver finds** (34236): home-relative (`~`) and
  managed file-store references (`file://<namespace>/<key>`) count as present, still by stat only.
- **Chat Completions sends `reasoning_effort: none` only to GPT-5.5 and later** (34235): those
  default to medium reasoning, which the API refuses with tools. GPT-5.1 to 5.4 already default to
  none and now get nothing at effort `default`.
- **Skills**: a global skills directory that cannot be read (a symlink loop) is skipped instead of
  failing `session/new` (34232); a `SKILL.md` that is not a regular file is skipped without being
  opened, so a FIFO cannot block (34237); `nanite validate` reports skipped skills from every
  workspace layer (`.agents`, `.claude`, `.nanite` of the cwd and its ancestors) (34233); and each
  skipped skill is a `SkillSkipped` event in the event log (`agent.delta`, phase
  `skill_skipped`) (34234).

Known issues: a steer acknowledged as injected can be lost if the adapter process is killed
(SIGKILL) before the turn's next model request; planned for 0.23.3 with the per-model effort
hints. The libs `agentdir` tolerant listing is hollis-labs/libs#211.

## 0.23.1

Review findings on 0.23.0 (Torque CW-20261227-0069).

- **A steer is acknowledged only once its turn can take it** (34175). A steer that arrived while
  its turn was being admitted was answered `injected` and lost if admission failed; it is now
  `promptRequired` until the turn's run exists.
- **Key references show only scheme and path** (34168 and the primary's widened finding). One
  formatter for every source (`NANITE_PROVIDER_KEY_REF_<PROVIDER>`, `NANITE_GATEWAY_KEY_REF`,
  `nanite.gateway.key_ref`, a providers.yaml `key_ref`) in `auth status` text and `--json` and in
  errors: never a query, fragment or userinfo; a value that is not a reference in a scheme the
  resolver serves (`file`, `env`, `keychain`, `op`, `helper`) is `<redacted: not a key
  reference>` and an error naming the setting, never used as a key and never passed over for the
  next source. `--json` writes `<` and `>` unescaped.
- **One bad skill never fails a session** (fleet). A host or global `SKILL.md` that strict YAML
  rejects is read leniently for its name and description (an unquoted `: ` loads, as in Claude
  Code); one that still cannot be read is skipped with a warning, and `nanite validate` lists it.
- **Offering models reads no keys** (34162). A built-in provider's family is offered when its key
  is present: a `file://` key that exists (stat only) or an `env://` variable that is set; the
  keychain is not consulted. `agent.Options.KeyProbe` is removed.
- **The OpenAI family is offered** (34161): `openai/gpt-6-astra` and `openai/gpt-5.6` when an
  OpenAI key is present.
- **null or an empty value is `-32602`** for `set_config_option` (34167): nothing changes and no
  update is sent; the effort value `default` clears it.
- **Effort `default` sends no reasoning setting** (34173): the Responses adapter no longer sends
  `reasoning: {effort: low}` by default. Chat Completions keeps `reasoning_effort: none` on tool
  turns of GPT-5.1-and-later models, which the API requires.
- **Docs**: `NANITE_DEFAULT_MODEL` and its precedence under `use.chat` (34163).
- **Tests**: restart then resume with a real second process (`TestACPRestartThenResume`).

Known issues: a steer acknowledged as injected can be lost if the adapter process is killed
(SIGKILL) before the turn's next model request. `substrate pins check --app .`
still reports `libs/agent/acp` v0.2.0 ahead of the pinned BOM (hollis-labs/substrate#115).

## 0.23.0

`nanite acp` as a full Tether ACP runtime (Torque CW-20261227-0069): steering, the `model` and
`effort` config options, session modes, and seat setup from the environment.

- **Seat credentials from the environment.** `NANITE_PROVIDER_KEY_REF_<PROVIDER>` (for example
  `NANITE_PROVIDER_KEY_REF_ANTHROPIC=file:///srv/seat/llm.token`) names a provider's key reference
  and is tried before the gateway reference, the configuration file and the keychain, so a seat
  with a private `HOME` needs only its environment. `NANITE_GATEWAY_*` work as before. A key that
  cannot be found is an error that names these options (never a value). `nanite --help` lists
  `acp`. [Running in a Tether seat](docs/acp.md#running-in-a-tether-seat) documents the command,
  state directory and credential recipes.
- **ACP session modes.** session/new, load and resume list `modes` (`default`, `accept-edits`,
  `plan`, `yolo`, Nanite's permission modes) and `session/set_mode` sets the session's mode,
  kept with the conversation and applied from the next tool decision, in a running turn and its
  subtasks too, with a `current_mode_update`. Explicit permission denies hold in every mode,
  `yolo` included. Embedders set it with `Choices.PermissionMode`. See
  [session modes](docs/acp.md#session-modes).
- **ACP config options `model` and `effort`.** session/new, load and resume list them, and
  `session/set_config_option` sets them for the session from its next turn; they persist with the
  conversation. Effort reaches Anthropic's adaptive-thinking models (Claude 4.6 and later) as
  `thinking: {type: adaptive}` with `output_config.effort`, whose thinking blocks the adapter now
  keeps without the interleaved-thinking beta; older Claude models get a thinking budget (none,
  8k, 20k) and OpenAI reasoning models an effort. With no effort chosen nothing is sent, as before.
  Embedders get `Conversation.Choices` and `SetChoices`, `Options.Models`, `Options.Effort`,
  `ErrInvalidChoice` and the `Effort*` constants; the context manifest records `effort`. See
  [config options](docs/acp.md#config-options).
  Model ids are `<provider>/<model>` (`station/go-gpt`): the option lists every providers.yaml
  provider's models (from `use`, subtask variants and a provider's new `models` list), and a
  choice routes the next turn through its provider's wire, `base_url` and key; the session keeps
  the qualified id. A built-in provider's model family is offered only where its key is found
  (`Options.KeyProbe`, as `auth status` checks it). Effort lists only the levels the model takes,
  and a model switch the effort does not suit resets it to `default`. Choice changes are applied
  one at a time (`Conversation.UpdateChoices`). A gateway refusal from a misconfigured provider (`model_not_available` on the
  wrong wire, or an Anthropic-wire `base_url` ending in `/v1`) says what to check.
- **ACP steering.** `nanite acp` advertises `_meta.steering.supported` in the initialize result
  and serves `_session/steering`: input sent during a turn joins it (`injected`) and goes to the
  model with its next request; with no turn running the answer is `promptRequired`. Embedders
  get `agent.Run.Inject`, `agent.ErrInputClosed`, the `agent.InputInjected` event and
  `chatrunner.Injector`. Requires `libs/agent/acp` with the steering extension. See
  [ACP steering](docs/acp.md#steering).
- **Key references never echo a value.** A value in `NANITE_PROVIDER_KEY_REF_<PROVIDER>`,
  `NANITE_GATEWAY_KEY_REF` or a `key_ref` that is not a `file://`, `keychain://` or `env://`
  reference is never used as a key and never shown: `auth status` (text and `--json`) and errors
  name the setting with `<redacted: not a key reference>`. A providers.yaml provider's missing-key
  hint names only what that provider resolves.
- **`write_file` creates missing parent directories.** Writing `replies/x.md` into a workspace
  without `replies/` used to fail with `openat replies/.nanite-write-<id>: no such file or
  directory`; it now creates the directories, as Claude Code's and OpenCode's write tools do. They
  are created only through the workspace root's handle (WorkDir and AddDirs), after the existing
  checks: a path that leaves the roots by `..`, an absolute path or a symbolic link, or that names
  a protected location, is still refused and creates nothing. A file standing where a directory
  should be, or a directory that cannot be written, is reported by its workspace path, and write
  errors name the requested file instead of the temporary one. `edit_file` only edits existing
  files and is unchanged.
- **Explicit permission denies hold across modes, and Bash globs are anchored (#126).**

Dependencies: `libs/agent/acp` v0.2.0 (the steering extension). The Substrate BOM bump to acp
v0.2.0 is hollis-labs/substrate#115; Nanite's Substrate pin is not moved in this release (the
newer Substrate BOM also moves `libs/agent/chat` to v0.4.1), so `substrate pins check --app .`
reports the acp pin ahead of the pinned BOM. Fix forward in 0.23.1.

Known follow-ups (0.23.1): a per-provider and per-model `effort` hint for gateway aliases; a
restart-then-resume regression run with a second process; the Substrate pin and `project.yaml`
alignment with `agent/chat` v0.4.1; the libs `agent/acp` CHANGELOG heading for v0.2.0; and
post-release review findings.

## 0.22.0

- **Workspace boot and evaluation controls.** The public `workspace` package
  exposes CLI discovery and defaults. Workspace runs discover fallback
  skill folders. Agent profiles can select base prompts by model and child
  variant, request sampling hints, and tune tool presentation and context.
  See [workspace boot](docs/workspace.md) and [profile controls](docs/agent-directory.md#base-prompts-and-sampling).
- **Turn attribution.** [Context manifests](docs/architecture.md#context-manifest)
  record prompt and profile digests, requests, tool exposure and skill
  retrieval. Hosts can supply decision IDs, limit post-tool hints, opt into
  nested instructions and fork a conversation after a completed turn.
- **The base prompt can be replaced, not just added to.** `agent.Options.BasePrompt` (a
  `*string`: nil keeps the built-in prompt, `""` sends none) replaces the Universal slot's text
  for every conversation, subtasks included, with an optional `BasePromptSource` label;
  `agent.DefaultBasePrompt` is the built-in text. The CLI takes `--system-prompt <text>` and
  `--system-prompt-file <path>` with Claude Code's replace semantics, and settings files
  (`~/.nanite/settings.json`, `.nanite/settings.json`, `--settings`) take `systemPrompt` or
  `systemPromptFile`; the flag wins, followed by the nearest settings file, matching agent rule and built-in prompt.
  A replacement over the built-in 1,000-token budget gets a Universal budget of its own size.
  `Agent.BasePrompt()`, the `SlotsAssembled` event (`BasePrompt`) and the runtime event log
  (`agent.delta`, `phase: base_prompt`) report its source, a 12-hex-digit SHA-256 digest and its
  size. Unset, requests are byte for byte as before.
- **Chat Completions reasoning is kept and sent back.** The OpenAI-compatible Chat Completions
  adapter now reads the reasoning a model streams in `reasoning_content` (DeepSeek, Z.ai GLM) or
  `reasoning` (OpenRouter, newer vLLM) and reports each run of it as a thinking block, so it
  reaches `Thinking` events, headless output and the transcript. Before, it was discarded. Later
  requests send that reasoning back on its assistant message, in the field it arrived in, but only
  to the model that wrote it: DeepSeek's thinking mode requires it on requests with tools, and
  GLM's interleaved and preserved thinking expect it unmodified. A model that streams no reasoning
  gets the same request as before. The Anthropic adapter never sends these blocks.
- **Every timeout and cap that can stop an agent is now configurable.** Each has an
  `agent.Options` field and a key in the agent folder, resolved Options > `host.yaml` >
  `agent.md` > default; negative values, unknown keys and contradictory values are refused when
  the agent opens and by `nanite validate`. Use agentdir v0.7.0 for host runtime settings.
  The same keys are available in the `agent.md` extension `dev.hollis-labs.nanite/runtime` (version `"1"`): `idle_timeout`,
  `bash_timeout`, `bash_max_timeout`, `mcp_call_timeout`, `mcp_list_timeout`,
  `mcp_max_response_bytes`, `hook_timeout`, `ask_wait`, `max_output_tokens_fallback`,
  `rate_limit_tpm`, `subtask_limit` and `subtask_limit_max`. New Options: `BashTimeout`,
  `BashMaxTimeout`, `MCPCallTimeout`, `MCPListTimeout`, `MCPMaxResponseBytes`, `HookTimeout`,
  `MaxOutputTokensFallback`, `RateLimitTPM`, `SubtaskLimitMax`; `IdleTimeout`, `SubtaskAskWait` and
  `SubtaskLimit` now also read the extension. See
  [docs/agent-directory.md](docs/agent-directory.md#timeouts-and-caps).
- **Behaviour change: longer default timeouts.** The model stream idle timeout is 600 s (was
  90 s). The Bash tool's default `timeout_seconds` is 600 (was 120) and its maximum 3600 (was
  600). An MCP tool call times out after 300 s (was 60 s).
- **Behaviour change: larger default output allowance.** When `runtime.max_output_tokens` is
  unset, the Anthropic adapter sends `max_tokens` 32,768 (was 16,384), or the model's own lower
  limit for Claude 3 (4,096), Claude 3.5 (8,192) and Claude Opus 4 / 4.1 (32,000). Non-streaming
  calls (`Complete`, compaction summaries, argument repair) stay at 16,384, which the SDK requires.
  The eval runner names 16,384 on every request, so its dollar-cap reservations are unchanged.
- Unchanged defaults, now configurable: hook timeout 60 s, MCP tool listing 30 s, MCP response
  1 MiB, relayed ask wait 30 min, rate-limit seed 50,000 input tokens per minute, 4 concurrent
  subtasks of each kind, at most 8. An `Options.Hooks` entry with a zero `Timeout` now gets the
  hook timeout instead of being refused.
- **Behaviour change: the step limit is opt-in, off by default.** `runtime.max_steps` no longer
  defaults to 50. Unset or zero now means a turn has no step limit: it runs until the model
  finishes, a token or wall-clock budget stops it, or it reaches a runaway ceiling of 10,000
  model steps (`engine.StepCeiling`), which stops it with the new stop reason `step_ceiling`
  (a limit reason like `max_steps`: closing reply, subtask status `limit`, headless
  `error_max_turns`, chat finish `turn_limit`) and logs a warning. A positive `max_steps`,
  `agent.Options.MaxSteps` or variant `budgets.steps` is enforced exactly as before, and replaces
  the ceiling even when larger. When the agent sets no `max_steps`, a variant's `budgets.steps`
  is the child's limit (a budget above the implicit 50 used to be ignored). **Embedders and agent folders
  that relied on the implicit 50 now get no step limit; set `max_steps` (or `Options.MaxSteps`)
  to keep one.** The shipped agents (`workflow-designer`, `nanite-setup-expert`), the
  `specialist` and `desk-pilot` examples and the eval scenarios no longer set `max_steps`.

## 0.21.0

Nanite can now run as an ACP agent (`nanite acp`), runs hooks written in Claude Code's format,
and parses shell commands for its denylist (v2). The hooks and the denylist change what Nanite
allows or blocks, so this is a minor release.

- **Hooks, in Claude Code's format.** The `hooks` key of the settings files (managed
  `/etc/nanite/managed-settings.json`, the home's `settings.json`, the project's
  `.nanite/settings.json`, `--settings`) is no longer ignored: `command` hooks run at all eleven
  events of the harness hooks contract (`libs/harness/core/interception/hooks`), through
  `cmdhook.Runner`, with Claude's and the contract's output both understood. A PreToolUse deny
  stops the call (also in yolo mode) and the model gets the reason; ask goes to the normal
  approval path (terminal, `--permission-prompt-tool`, ACP `session/request_permission`) and is
  never auto-approved; allow skips an ask but never overrides a deny rule; `updatedInput`
  rewrites the call. Layers resolve managed > user > project. Every hook entry needs Nanite's
  `"onError": "open"|"closed"` key; one without it, or of another type (`http`, ...), is a
  configuration error and Nanite does not start. Trace records fill `hooks_run`. New
  `agent.Options.Hooks` and `agent.Hook`. See [docs/hooks.md](docs/hooks.md). Conduit's Claude
  hook adapter (`conduit hook claude`) works with Nanite unchanged (#115).
- Nanite now imports `github.com/hollis-labs/libs/harness/core` itself (main already required it; no version change), still at the version the Substrate BOM
  pins (v0.17.1-0.20261119210534-e787671699c2).
- **`nanite acp`: Nanite as an ACP agent.** Serves the Agent Client Protocol (v1) on stdio with
  `github.com/hollis-labs/libs/agent/acp`. Each session is a chat conversation on `chatrunner`;
  the session id is a ULID that names its state as `--session-id` does. session/new takes `cwd`
  and `mcpServers`. session/load replays the transcript, and session/resume replays it when the
  client sends `replayFrom` (advertised). Permission requests follow the agent's own rules and
  mode. See [docs/acp.md](docs/acp.md) (#114, issue #107).
- Requires `github.com/hollis-labs/libs/agent/chat` v0.4.0 (was v0.2.0), which `agent/acp` needs.
  **Behaviour note:** with chat v0.4.0, `History` of a conversation with no runs answers
  `"events": []`, not `null`.
- **Shell denylist v2.** The Bash tool's denylist now parses each command (`mvdan.cc/sh/v3`
  v3.14.1) and adds structured rules, so it catches bypasses v1's text match missed (for example
  text piped into a shell, `$( )`, `bash -c`, redefined names, heredocs Bash and the parser read
  differently); commands that cannot be parsed or analyzed are blocked. The structured rules only
  add blocks. A v1 match is excused only when the whole command lies in a conservative one-line
  subset (no newline or control characters, no backslash, no unquoted `#`, no `<<`, no `$'…'` or
  `$"…"`, balanced quotes) and its v1 text never runs (for example `echo 'rm -rf /'`,
  `grep -n "dd if=" README.md`, `git commit -m "fix reboot loop"`). Everything else keeps v1's
  behaviour. **v1 behaviour kept:** commands outside the subset whose v1 text never runs, such as
  `printf '%s\n' "rm -rf /"`, a heredoc or here-string containing `rm -rf /` or `reboot`, stay
  blocked as in v1; some multi-line false positives therefore still block (#112).

## 0.20.0

Nanite moves to the libs agent modules Surface uses, which changes how standalone Nanite builds
its mode prompts. Embedded agents in Surface apps already behaved this way, since Surface
requires steer v0.2.0. Plus two test and macOS fixes.

- **Behaviour change: steer v0.2.0 layers modes by adding, not replacing.** `libs/agent/steer`
  and `libs/agent/chat` move from v0.1.0 to v0.2.0. In steer v0.2.0, `Registry.Resolve` unions
  lists across layers and appends an app layer's mode instructions to the shipped mode text;
  v0.1.0 let the app layer replace them. Standalone Nanite's mode prompts change accordingly. For
  example, the `focus` mode with app instructions `Be brief.` used to give
  `Mode: focus. Be brief.` and now gives `Mode: focus. The owner is concentrating. Keep replies
  short and do not raise new topics unless asked.`, a blank line, then `Be brief.`
- Dependency pins follow substrate main (147f32dc), whose BOM carries the v0.2.0 agent modules:
  `libs/ui/ui-go` v0.4.0 → v0.5.0 and `libs/mcp/plugin-mcp` v0.6.0 → v0.10.0. The Go API is
  unchanged (#111).
- macOS: concurrent registry-agent materializers no longer fail with a spurious
  `no such file or directory` when opening the materialize lock; the open retries briefly.
  CI now also runs the tests on macOS (#109, fixes #102).
- A chatrunner test no longer flakes on the asynchronous `chat.reset` run (#110).

## 0.19.0

- Upgrade the OpenTelemetry SDK to v1.47.0 for GO-2026-6974.
- Hosts can attach `agent.Input.Tools` to each turn and use
  `chatrunner.Options.TurnTools` on every new root input path. Exact-name
  restrictions filter the complete offered and callable catalog; forbidden
  calls produce `ToolDenied` before permission checks. Deferred discovery
  honors the same boundary. `Agent.Capabilities().ToolPolicy` reports support.
- Policies are copied, validated and journaled with the initial user message.
  Recovery restores the original versioned snapshot, and refuses corrupt or
  missing new-format snapshots with `ErrToolPolicyUnreadable`. Legacy turns
  retain their unrestricted behavior. SQLite migration is automatic.
- Descendants may only narrow their parent policy. Background job specs and
  desk plans retain the spawn boundary; restarted desk steps cannot widen it.
  `Dispatch` accepts an optional policy, otherwise inheriting the last root
  policy. Existing call sites remain valid; method-value interfaces must
  accept the new variadic argument. Approval and runtime safety floors remain.

## 0.18.0

Nanite works in any directory, the way `claude` and `codex` do: run it in a project and the
project is the workspace, the global home (`~/.nanite`) is the agent, instructions come from
`AGENTS.md` (or `CLAUDE.md`) walking up, project settings and MCP servers apply, and each session
keeps its own state. One behavior change: `nanite` in a directory that is not an agent directory,
without `-C`, used to fail and now runs in that directory with the home as the agent, setting
the home up on first use. Agent directories and `-C` work as before. The Go API change is
additive (`agent.Options.HideDir`).

- **Works in any directory, like claude.** In a directory that is not an agent directory, without
  `-C`, the directory is the workspace and Nanite's home (`$NANITE_HOME`, default `~/.nanite`) is
  the agent; Nanite writes the home's missing `agent.md` (its built-in base) and `host.yaml` the
  first time and says so. Instructions layer `agent.md`, `~/.nanite/AGENTS.md`, then each
  `AGENTS.md` (else `CLAUDE.md`) from the outermost directory below `$HOME` down to the workspace,
  then `--append-system-prompt`. Project `.nanite/settings.json`, `.mcp.json` and
  `.nanite/skills` apply, the closest winning over `~/.nanite/settings.json`, and the flags over
  all. Each session keeps its state in `~/.nanite/projects/<workspace>/<session id>/`; `--continue`
  takes the workspace's latest. The file tools do not reach the home. `--agent-dir` is `-C`'s long
  name. Agent directories and `-C` work as before. See [docs/workspace.md](docs/workspace.md).
- `agent.Options.HideDir` keeps the agent directory out of the file tools' roots (and keeps tool
  approvals out of a data directory inside it).

## 0.17.0

Nanite runs headless the way `claude -p` does, so a program that drives Claude Code can drive
Nanite with the same flags and stream-json messages: a long-running session over stdin and
stdout, interrupts, chosen session ids, MCP and settings flags, approvals through an MCP tool, and
questions answered over stdin. Plus `nanite auth status` and `--version`. The Go API changes are
additive.

- **Headless like `claude -p`.** `--output-format text|json|stream-json` writes Claude Code's
  message shapes (`system/init` with the session id and model, `assistant` and `user` content
  blocks, `result` with usage, stop reason and permission denials), and `--input-format
  stream-json` keeps the process running, reading user messages and `control_request`
  interrupts from stdin; a message sent mid-turn waits for the turn to end. SIGINT interrupts
  the running turn. `--session-id` names the conversation (created on first use). `-p` may now
  stand alone with the prompt as an argument, as with claude; `-p "text"` and `--output` work as
  before, except that a value after `-p` that starts with `-` is now read as the next flag, not as
  the prompt. See [docs/headless.md](docs/headless.md).
- **claude -p's flags.** `--model`, `--permission-mode` (claude's names or Nanite's),
  `--dangerously-skip-permissions`, `--mcp-config` (files or inline JSON, repeatable; merged over
  `.mcp.json`) with `--strict-mcp-config`, `--append-system-prompt[-file]`, `--settings`
  (permissions allow/ask/deny in claude's rule syntax, `defaultMode`, `additionalDirectories`,
  `env`, `model`; other keys are reported and ignored), `--add-dir`, `--plugin-dir` (its skills)
  and `--permission-prompt-tool mcp__<server>__<tool>`: with `-p`, approvals go to that MCP tool
  with claude's request and reply. `--setting-sources` is accepted.
- `agent.Options` gains `Model`, `PermissionMode`, `MCPServers`, `StrictMCP`, `Instructions`,
  `PermissionRules`, `AddDirs` and `AddSkillDirs`, applied to every turn over the authored files.
- **Questions over stdin.** With `--input-format stream-json`, a question the agent asks
  (`ask_user`, an MCP elicitation) is written as a `control_request` with subtype `elicitation`
  and answered with a `control_response` (`{"action":"accept","content":...}`); anything else, an
  interrupt or stdin closing declines it. Before, headless mode always declined.
- `nanite auth status [--json]` says whether the chat model's provider key can be found and from
  where, without reading it: a keychain entry is checked by its attributes only, so it never
  raises a macOS keychain access prompt, and a helper reference such as `op://` is not run.
  `--version` prints the version.
- `ask_user` no longer needs an approval of its own: it is read-only, so accept-edits mode no
  longer sends it to the permission prompt tool and plan mode no longer refuses it.

## 0.16.1

OpenAI adapter fixes found by replaying recorded provider exchanges, plus
standing fuzz targets and recorded test fixtures. No API changes.

- The OpenAI adapter no longer reports a stream cut before its
  `finish_reason` as a complete response: it ends without Done, so the turn
  fails as a truncated one instead of finishing with half-received tool
  arguments (the Anthropic adapter already did this without `message_stop`).
- The OpenAI adapter keeps the `http.Client` it was given when a gateway or
  a new key rebuilds its SDK client.

## 0.16.0

Mailbox delivery fixes, conversation integrity checks that tell an ordinary
interruption from a corrupt transcript, and workspace and tool-input fixes
from the test-suite audit. No breaking changes.

- Mail polling no longer skips the oldest unread message when mail arrives
  during a poll of more than 50 unread messages; the tail fetch repeats until
  the unread total is stable. Messages with equal timestamps keep their
  arrival order.
- The attempt cap and backoff are checked before mail is queued, and mail is
  withdrawn between attempts, so a user turn during backoff cannot deliver
  mail uncounted and a capped message gets no fourth delivery. New
  `Conversation.NoticeHandled` reads a keyed notice's outcome without
  queueing it.
- Mail always reaches the model: when the session slot has too little room
  for the mail or a trim of it, the message id and a withheld marker ship
  instead, from room the slot holds back for it (`slots.Entry.Reserve`).
- Add `internal/integrity`, a pure validator that classifies a conversation's
  transcript and index into typed findings, separating ordinary interruption
  from corruption. `Store.ValidateConversation` reads its input without
  writing.
- Recovery pairs tool calls with results per model step. Providers that
  number calls per response reuse an ID in later steps; a reused call left
  unanswered at a crash was taken as answered, so Resume and Discard sent
  the model a call with no result. It now gets its interrupted result.
- Protected workspace names are refused in any letter case, so `.GIT` or
  `.Ssh` cannot reach a protected directory on a case-insensitive filesystem
  (the macOS default). `list_dir` errors name the workspace-relative path,
  not the host path.
- `find_files` and `search_files` globs match non-ASCII names (`é.md`,
  `日本/*`).
- MCP tool model names stay within 64 characters: a longer name is
  shortened to a stable prefix plus a hash, and still calls the original
  tool. Nil content in an MCP tool result is skipped instead of panicking.
- Recovery validates the conversations it touches (a running turn, or a torn
  transcript tail) and marks an unsafe one blocked; the mark survives a
  restart. `Resume` always validates, and any other run validates only a
  blocked conversation, before reading history. An unsafe finding refuses the
  run with `*agent.IntegrityError` (`agent.ErrIntegrity`) carrying the
  findings, and `nanite --resume` prints them. `Discard` stays available but
  does not unblock. Adds `Conversation.CheckIntegrity` and a content-free
  `integrity` runtime event. A torn tail (an incomplete final line, never
  committed) no longer keeps the agent from opening: its committed prefix is
  projected and the conversation is refused until the tail is removed; the
  finding names the exact cut (`truncate_torn_tail`).
  Damage before the tail is now reported as changed history and still
  refuses to open. The chatrunner never resumes through an unsafe finding:
  its offers drop `resume` for a blocked chat and add `reset`, and the new
  `Runner.ResetChat` moves a blocked chat to a new conversation, kept across
  restarts, leaving the old one on disk. Adds `Conversation.Verify` and
  `Agent.BlockedConversations`.

## 0.15.0

Agents get their own Tether identity and mailbox: mail arrives as turns,
oldest first, and is marked read only after it is handled. Requires libs
agent/agentdir v0.6.0 (Substrate BOM b123217). No breaking changes.

- Bind agents to Tether with `identity.tether` and host-supplied credentials.
  The chatrunner mailbox polls unread mail into notice turns, persists keyed
  deliveries across restarts, and bounds delivery attempts with backoff and parking.
  Credentials come from private files; remote endpoints require HTTPS.

## 0.14.0

Agents materialize from the live Registry: `nanite agents materialize` reads
agent/1 and launch_profile/1 records (published, or drafts explicitly) with a
read-only bearer credential and builds an ordinary agent folder. No breaking
changes.

- Materialize live Registry records with explicit publication selection, reader
  credential files, exact revision checks and publication provenance. Fetch
  tool-package bytes through a host-configured paired Caster CLI, preserving
  existing digest and immutable pin checks without granting execution.

## 0.13.0

Specialist agents and Registry-defined agents. A starter template and two
specialist agents under `agents/`; Registry agent records materialize into
ordinary agent folders, keeping an agent's conversations across updates; a
live front desk pilot. No breaking changes.

- `agent.Open` takes a shared lock file beside the agent folder
  (`.nanite-publish-<name>.lock`) so a materializer cannot replace a folder an
  agent has open. It is skipped when the parent directory cannot be written.
- `agents/workflow-designer` carries the Surface Module conventions pack
  (v1.0.0, from Surface) as the `design-surface-workflow` skill and context notes.
- Materialize Registry agent records into validated local folders with provenance,
  atomic replacement, retained backups and pinned tool packages. Add the
  development-only `nanite agents materialize --registry-dir` command.
- Add `agents/workflow-designer`, a specialist agent that discovers how a
  person does a task and designs a user/agent workflow for a Surface Module.
- Add `examples/specialist`, a starter agent folder for specialist agents that
  own one area, with charter conventions and a memory skill. CI validates it.
- Add `agents/nanite-setup-expert`, a specialist agent for setting up Nanite
  and Surface ADE agents. CI validates every folder under `agents/`.
- Add an opt-in live front desk pilot with Warden gateway authentication,
  background planning, close/reopen recovery, delivery checks and usage reporting.

## 0.12.1

Fixes for pilots. No API changes.

- Wait for concurrent registry installs with cancellation, remove abandoned staging
  directories, and check for newly appeared packages before recording their pins.
- Keep internal closing prompts out of compaction turn boundaries and public
  conversation history; summary transcripts label them as host notes. Persisted
  closing markers continue to support interrupted-turn recovery.

## 0.12.0

Publish and install agent-built tool packages through a registry
(`tool-package/1`), pinned by digest. Ships with development fakes; the live
Registry and Caster adapter follows. No breaking changes.

- Add draft tool-registry publishing and pinned installs through a host-supplied
  client, `nanite tools publish/install`, and the configured `tool_install` builtin.
  Installs verify package bytes and record immutable digests in `tools.lock.json`;
  execution still uses package approvals or AutoApprove. The filesystem registry
  is development-only; shared-service transport and promotion are deferred.

## 0.11.0

A daily token cap per agent and a stop-everything switch. Requires libs
agent/agentdir v0.5.0 (Substrate BOM f70a163). No breaking changes.

- Add a persisted per-agent UTC-day token cap, with one 80% warning per day,
  through `runtime.daily_token_budget` and `Options.DailyTokenBudget`.
  Ledger corruption resets with a warning; write failures preserve completed
  responses and retry persistence with retained in-memory usage.
- Add `Agent.StopAll(ctx)` and `nanite stop --all` to cancel current work and
  prevent new turns, subtasks and background jobs until the agent is reopened.

## 0.10.0

Auto mode for testing and pilots. No breaking changes.

- Testing-only `agent.Options.AutoApprove` skips approval asks with WARN logs
  and host activity, runs unapproved packages without saving approval, and
  fails missing Warden grants without a chat hold. Explicit denies and package
  integrity checks remain active; the option is off by default.

## 0.9.0

Closing replies at turn limits, embedder limits and deferred tool schemas;
the latest tool step survives compaction; offline evals for steering host
actions. No breaking changes.

- Evals can stub steering host commands and tools by name, fire event/focus
  reflexes offline, and record fired actions and canned results as run evidence
  (`Scenario.HostStubs`, `Scenario.HostTriggers`, `Result.HostActions`).
- Step compaction preserves the latest tool call and its results for the next
  model request, including when the strip or dedupe stages run.
- Turns that hit a step or turn limit get one best-effort closing reply with
  tool calls disabled and the existing schemas and cache hints retained. The
  original limit reason and step count are preserved; usage includes closing.
  Exhausted token or wall-clock budgets and text-length stops end immediately.
- Embedders can override `runtime.max_output_tokens` and `runtime.max_steps`
  with positive `Options.MaxOutputTokens` and `Options.MaxSteps` values.
- Host tools can opt into deferred schemas with `Tool.Deferred`. Their short
  descriptions appear in `tool_describe`, which loads the full schema for the
  remainder of the current turn without changing tool permissions.

## 0.8.0

Safe first use of a conversation from concurrent callers, Warden waiters that
survive a restart, optional one-hour prompt caching, and tool-package
hardening. Requires libs agent/agentdir v0.4.0 and llm/core v0.5.0.

Breaking: tool-package approvals move out of the agent directory (see below);
hosts re-grant them once, and should set `Options.DataDir` to keep them in
host state.

- Auth decisions normalize case and whitespace, accepting `approved`, `denied`,
  `expired` or `withdrawn`, with `granted` as an approval alias. Unknown poll
  statuses keep watching. Warden waiters and pending request IDs persist in
  engine-owned state across restarts; successful retries suppress later notices.
  Waiters expire after 24 hours. Bad saved state warns and starts empty. A cached token
  never waits for another audience's mint, and an empty or unknown decision
  status leaves a pending request in place.
- `Agent.EnsureConversation(ctx, id, options...)` opens a conversation by ID,
  creating it on first use; concurrent first uses on one Agent create it once.
  chatrunner uses it, so a turn start racing a host event (`SteerEvent`,
  `SteerFocus`) on a new chat no longer fails with
  "transcript: conversation already has a writer".
- Tool-package change-time checks compile on other Unix targets, including
  FreeBSD, now covered by the CI cross-build. Deterministic regressions cover
  load-time credential URLs and files changed during package validation.
- Breaking: tool-package approvals no longer use the agent-local database.
  Existing packages need approval again; old approvals are not migrated.
  Explicit host `DataDir` uses `DataDir/tool-approvals`; otherwise approvals
  use the OS user config directory under `nanite/tool-approvals`. Locations
  resolving inside the agent directory are refused.
- Tool-package reads are nonblocking, type-checked and byte-bounded. Digest
  caching tracks file identity and timestamps, and MCP packages are rechecked
  immediately before each process start, including reconnects. Environment
  filtering also refuses database URLs, PATs, DSNs and credential-bearing URLs
  unless explicitly allowed by the host.
- Support `runtime.cache_ttl: 1h` (or `5m`) for system and tool cache markers.
  Empty preserves provider defaults and existing request bytes. Anthropic
  translates per-request TTL hints to `cache_control.ttl`; invalid mixed TTL
  ordering falls back to five minutes. OpenAI ignores the hints.

## 0.7.0

Steering, the front desk, Warden auth and the Workbench APIs. Root turns can
be steered (libs `agent/steer`: owner-set modes, work slots, reflexes and
classifier suggestions), including host turns (auto, errand) and event and
focus reflexes. chatrunner gains the front desk (libs `agent/desk`), which
survives a restart, and resumes interrupted turns. Agents authenticate with
short-lived Warden tokens (`identity.yaml`, `auth: warden`), and a missing
grant waits in the chat and continues on approval. Agents can write their own
tools (`tools/<name>/`). New public packages `agent/authored` (the rules for
an agent directory's Nanite files) and `agent/providers` (provider
constructors); evals run concurrently and can stub tools. Compaction matches
libs agent/host (recent turns kept whole, a configurable prompt and input
cap, request sizes on its events), with host.yaml keys for it and the idle
timeout. A model writing a long tool input is no longer taken for a stalled
stream.

Root conversations can search and read their own full transcript after
compaction, and a turn can carry its own composed profile and headers.

Also in this release:

- Front-desk completion notices wait for dispatched jobs to be registered,
  so fast jobs cannot leave accepted plans waiting forever. Concurrent pumps
  and explicit flushes publish each chat’s releases in order.

- Compaction protects both host context slots and checks the threshold before
  a root turn’s first model request, including text-only conversations.
  In-turn host context that would be lost is kept in the summary under a
  label saying newer context replaces it. With no `CompactAt`, the threshold
  is the model's context window, so an over-window history now compacts
  before the first request instead of after the provider refuses it.

- `Runner.Discard` is idempotent when no interrupted turn remains: it returns
  nil and sends no discard activity. Racing owner and timeout discards announce
  only the successful discard. Failed hold expiry retries back off from 100 ms
  to 30 seconds, logging once per delay level.

- Interrupted-turn holds retry after a failed or cancelled resume or a failed
  timeout discard. Hold timestamps belong to a specific turn, obsolete waiting
  notices are withdrawn, and a new message racing timeout discard succeeds.
  `agent.ErrNoInterrupted` identifies an already resolved interrupted turn.

- Recovery after compaction: the `history` built-in group
  (`agent.BuiltinHistory`) offers root conversations `history_search` (words,
  `k` up to 20) and `history_get` (up to 20 messages, stopping between messages after 32,000 characters, by
  number) over their own full transcript, including what compaction
  summarized. The compaction summary names them and the compacted message
  range. Subtask children keep `parent_history_*`. Hosts get
  `Conversation.SearchHistory` and `Conversation.HistoryMessages`, scoped to
  that conversation; results are redacted. Cross-conversation search is left
  to the shared transcript service.
- Per-turn composed profiles: `Input.AgentDir` selects instructions, context,
  skills, variants, tool packages and `steering.json` without rewriting the
  Open directory. Background descendants retain their starting snapshot.
- `Input.Headers` supplies non-credential MCP HTTP and model gateway headers
  for one turn and its descendants. Host-configured values win. Header names
  that suggest credentials and reserved transport names are refused, as are
  redacted values; limits are 16 headers and 256 printable ASCII bytes per value.
  MCP connection streams and close requests never carry turn headers.
- Turn profiles and headers survive interrupted-turn recovery. chatrunner's
  `TurnProfile` hook selects them; `Agent.TurnContext` shares the validated
  snapshot with planning and host dispatch. See [turn profiles](docs/turn-profiles.md).

Breaking (no aliases or compatibility layer):

- chatrunner: a turn the previous process left unfinished is no longer
  discarded when its chat is next used. **Call `Runner.RecoverTurns` once
  the chat Service starts**, or such turns wait (and are discarded after
  `Options.InterruptedHold`, default 15 minutes).
- evals: `Run` never changes the process's working directory; each run
  works in its copy through `agent.Options.WorkDir`, and `Config.Dir` is the
  base directory for the copies. A request that does not fit beside other
  runs' reservations waits instead of being refused.
- Agent directories: variants, `providers.yaml`, `identity.yaml` and tool
  packages are read through an `os.Root`, so a symlink that leaves the agent
  directory (a `variants/` linked to a shared folder, say) is an error.
- Tool names: `tool__*` and `tool_validate` are reserved for tool packages,
  and `.mcp.json` servers may not use the `tool:` prefix.
- `Input.Source`: besides person and notice, only `agent.SourceAuto` and
  `agent.ErrandSource(module)` (`errand:<module>`) are accepted; chatrunner
  refuses a turn with bad `errand` or `auto` meta.
- Events: `Steered` gains `Event` (set for event reflexes such as
  `nanite.compacted`).
- Background jobs: a job `Close` cancels has the reason `shutdown`, and one
  the next start finds still running has `process exit`, instead of a
  plain cancellation or failure.
- `providers.NewNamed` refuses `auth: warden` without `Options.Warden`, or
  with an `Options.Redactor` other than the Warden's scope;
  `providers.NewWarden` takes the agent directory and refuses a credential
  file inside it.
- Compaction: the default summary prompt is now
  `agent.DefaultCompactionPrompt`, and a summary call is sent one plain
  transcript instead of the raw messages.
- Store: migration 8 (`conversation_settings`) runs on open.
- Dependencies: libs `agent/steer` v0.1.0, `agent/desk` v0.1.0 and
  `agent/agentdir` v0.3.0, through the Substrate BOM (0d8ca5d), which also
  moves libs `harness/core` forward.

- Compaction parity with libs agent/host:
  - `Options.CompactKeepTokens` keeps recent turns whole: the turns that fit, cut only where the person's message starts a turn, and always the last turn. A turn too long to keep is cut inside, before one of the agent's steps (never between a tool call and its result), keeping the latest steps that fit. The keep budget is clamped to half the compaction budget, with a warning. With a keep budget the summary comes first, and the pipeline's dedupe and strip run only while the request still does not fit. Zero keeps the last four messages, as before.
  - A summary call is sent one plain transcript in one user message, never the raw messages, so the request cannot end with the agent's message.
  - A leading summary is merged into the person's message after it in requests, so there are never two user messages in a row.
  - `Options.CompactionPrompt` replaces the summary prompt. The default is now `agent.DefaultCompactionPrompt`, which asks for what was asked, decided and done, with the specifics, and what is unfinished.
  - `Options.CompactionInputTokens` (default 100,000) bounds a summary call's input; a longer span is sent as a clipped transcript with its start left out.
  - The Context slot is never dropped by compaction. Dropping it freed nothing, since its blocks were already in the request, and a pass then failed as "freed too little" on every turn.
  - `CompactionStarted` and `Compacted` carry `RequestBefore` and `RequestAfter` (the whole request, calibrated), and so does the `nanite.compact` activity.
  - Compaction no longer rewrites the live history's tool results while it dedupes.
  - host.yaml `runtime.compact_at`, `compact_keep_tokens`, `compact_prompt`, `compact_input_tokens` and `idle_timeout` (libs agent/agentdir v0.3.0), read when the agent opens; a non-zero Option wins.
- Steering host turns and event and focus reflexes (parity gaps 6 and 7).
  `agent.SourceAuto` and `agent.ErrandSource(module)` (module: 1–64 of
  `[A-Za-z0-9._-]`, starting with a letter or digit; text required) are
  steered like notice turns: the mode and work slots, no classifier and no
  reflexes. chatrunner maps chat turn meta to them (a non-empty `errand`,
  else a true or non-empty `auto`); such turns skip front-desk intake, do not
  discard the owner's interrupted turn (they are refused until it is resumed
  or discarded) and do not reset the notice-turn count. Traces record source
  `host` and the exact source in `situation.source`, with or without
  steering. `Conversation.SteerEvent(ctx, topic)` and `SteerFocus(ctx,
  view)` run the event and focus reflexes active in the mode in force and
  return `agent.HostFired{Fired, Actions}`, keeping cooldowns; they are host
  API only (no model tool), for root conversations, and return
  `ErrNoSteering` without steering. chatrunner adds `Runner.SteerEvent` and
  `Runner.SteerFocus`. After a successful root compaction Nanite posts
  `nanite.compacted` (`agent.TopicCompacted`); what fires is emitted as
  `Steered{Event: "nanite.compacted"}` to `OnSteered`. Event reminders wait
  for the next person's message (at most 10, in memory).
- A model writing a long tool input is no longer taken for a stalled stream.
  The Anthropic and OpenAI streams keep a tool call's input (and thinking)
  until the block ends; while those frames arrive they now send a
  `keepalive` event at most every 5 seconds (or a third of the idle timeout
  when that is shorter, never under 100ms), which the turn's idle timer
  counts and everything else ignores. A stream with no frames still stalls.
  `Options.IdleTimeout` sets the idle limit (default 90 seconds, as before).
- Waiting for a Warden grant shows in the chat and continues on approval.
  `agent.AuthWaiting` gains `Conversation` and `For` (`provider <name>` or
  `MCP server <name>`), which the grant request's purpose names too;
  `Agent.AuthRequest` and `Agent.AuthDecided` look a request up and mark it
  decided; `agent.IsAuthWaiting` recognizes a turn that failed for one. The
  chatrunner publishes a `nanite.auth.waiting` activity per request and chat,
  ends the turn with a run error saying it is waiting, and watches the
  request (`Options.AuthPoll`, default 30s doubling to 5m; kept in host
  state across restarts). A decision posts a notice of kind `auth` to each
  chat that waited, which on approval starts a notice turn to retry (with
  `NoticeTurns`; otherwise it asks to send the message again). A chat whose
  own later turn got the token is not told; retries to several chats are
  spaced out. The watch stops on a request Warden no longer shows, without
  a Warden identity, or after `Options.AuthWaitMax` (default 24h), telling
  the chats. `Runner.AuthDecided` takes a pushed decision and
  `Options.AuthStatus` replaces the lookup. `Agent.AuthDecided` takes the
  status (a refusal forgets the request, so the next attempt files anew);
  `Options.OnAuthGranted` and `agent.ErrAuthRequestGone` are new.
- `agent/providers`: named providers with `auth: warden`.
  `NewWarden(dir, identity, opts)` builds a token source from an agent's
  identity and refuses a credential file inside the agent directory
  (`WardenOptions` carries the redaction scope, a logger and
  `OnAuthWaiting`). `Options.Warden` passes it to `NewNamed`, which refuses
  `auth: warden` without one or with an `Options.Redactor` other than the
  Warden's scope. Share the credential file only with Nanite processes,
  never with the Warden client or CLI.
  Providers built with one Warden share its token cache. `agent/authored`
  exports identity.yaml: `Identity`, `WardenIdentity`, `MCPIdentity`,
  `ParseIdentity` and `LoadIdentity`. `agent.Open` builds its Warden through
  the same code.
- Tool packages: tools an agent writes for itself. `tools/<name>/tool.yaml`
  names an executable entry and a kind. `kind: command` is offered as
  `tool__<name>` and runs the entry per call (JSON arguments on standard
  input, a JSON result on standard output) with a timeout (default 60s, at
  most 10m), a 64 KiB output cap and its own process group; `background:
  true` runs it as a background job whose finish posts a notice, at most 4
  at once. `kind: mcp` runs the entry as a stdio MCP server whose tools are
  `tool__<name>__<tool>`, but only after a person approves that exact
  package through its approval tool `tool__<name>`. Approvals and
  conversation grants are keyed by the package's digest (the whole
  directory), so any change asks again; a package is re-checked just before
  it runs. Nothing runs and no Warden token is minted or requested before
  approval. A package gets only the base environment, the host variables it
  lists in `env` (credential-like names need `Options.ToolPackageEnv`), and
  a fresh Warden token for each `needs` entry. Package tools are never
  read-only to policy, and the approval prompt names the package, its
  digest and what it is given. An entry with other hard links is refused.
  Packages are read every turn; `tool_validate` and `nanite validate` check
  them. New built-in group `tools` (`agent.BuiltinTools`) and
  `Options.ToolPackageEnv`; `agent/authored` adds `ToolPackage`,
  `ParseTool`, `LoadTools`, `LoadTool`, `CheckToolName` and
  `CheckToolEnv`. `tool__*` names and `tool_validate` are reserved for host
  tools, and `.mcp.json` servers may not use the `tool:` prefix.
- chatrunner: interrupted turns can be resumed. A turn the previous process
  left unfinished is no longer discarded when its chat is next used.
  **Upgrade: call `Runner.RecoverTurns` once the chat Service starts.** It
  resumes each turn (`Options.ResumeInterrupted`) or offers it to the owner
  as a `nanite.interrupted` activity (`ActivityInterrupted`).
  `Runner.Resume` claims the turn and publishes it through `Options.Observe`
  without a new user message; the front desk does not plan it again.
  `Runner.Discard` abandons it, as a new owner message or `Record` does.
  `Runner.Interrupted` and `Runner.InterruptedChats` report them; the runner
  records each conversation's chat as host state `chat`. A turn left alone
  is discarded after `Options.InterruptedHold` (default 15 minutes, negative
  for never; the start survives a restart). Each discard is announced with
  `disposition: discarded` and a `reason`. The desk's dispatches on an
  interrupted chat wait, and the owner is told once.
- Warden auth. A new agent-directory file, `identity.yaml`, names the
  agent's principal, its Warden URL and parent credential file, and which
  `.mcp.json` HTTP servers get Warden tokens and claimed correlation headers
  (`X-Nanite-Principal`, `X-Nanite-Conversation`). A provider in
  `providers.yaml` (or `Options.Providers`) with `auth: warden`, `audience`
  and `scopes` sends a fresh bearer token on every request. Tokens are cached
  per audience and scope set and renewed at two thirds of their life; the
  parent credential rotates under `<file>.lock`, is written atomically, and a
  lost answer leaves `<file>.inflight` (with the presented parent's hash) so
  the spent parent is never presented again (`agent.ErrReenroll`). Mints are
  detached from the caller's context, never follow redirects and back off
  after failures; a 401 retries once with a fresh token. A missing grant files a Warden request and
  reports it through `Options.OnAuthWaiting` (`agent.AuthWaiting`,
  `agent.ActivityAuthWaiting` = `nanite.auth.waiting`). `nanite validate`
  checks `identity.yaml` and refuses a provider with `auth: warden` and no
  `warden` section. `authored.AuthWarden` and `ProviderSpec.Audience` and
  `Scopes` are new. `.mcp.json` and `host.yaml` are unchanged.
- evals: `Scenario.Stubs` declares stub host tools (name, description,
  schema, read-only, canned results matched by input fields or served in
  order) offered in every arm; `Result.StubCalls` counts the task turn's
  calls. Stubs are checked with the agent's host-tool rules before any run.
- New public package `agent/providers`: `New(Config{Name, Gateway,
  Options})` builds a built-in provider (anthropic, openai) from its name
  and an `agent.Gateway` (key reference, optional endpoint, headers, auth);
  `NewNamed(authored.ProviderSpec, Options)` builds a named provider as
  providers.yaml defines one. Resolved keys go to `Options.Redactor`. `nanite-eval` and the embed-host example use
  it instead of internal packages.
- `agent.Options.WorkDir`: the working directory the file tools resolve
  relative paths against first and bash runs in (an existing absolute
  directory; empty is the process's working directory at `Open`). MCP stdio
  servers still start in the process's working directory.
- evals: **breaking** — `Run` never changes the process's working directory;
  each run works in its copy through `WorkDir`, so `Run` is safe to call
  concurrently. `Config.Dir` is the base directory for the run copies.
  New `Config.Parallel` (and `nanite-eval -parallel`, 1–8) runs that many at
  once, sharing the dollar cap; results keep scenario and arm order. A
  request that does not fit beside others' reservations now waits for them
  instead of being refused; a failed run cancels the runs in flight.
- New public package `agent/authored`: the rules for the Nanite files in an
  agent directory, for editors and CI. `ParseVariant`, `LoadVariants`,
  `CheckVariantName`, `BuiltinVariants()`, `Variant` (JSON-tagged) and
  `MaxLastN` for `variants/*.md`; `ParseProviders`, `LoadProviders`,
  `Providers`, `Selection`, `Uses()` and the `Use*` constants,
  `ProviderSpec` with the `Wire*` and `Auth*` constants, and
  `BuiltinProviders()` for `providers.yaml`. The engine loads both through
  it (the engine's variant embeds `authored.Variant`), so there is one set of
  rules. Both loaders read through an `os.Root`, so a symlink cannot reach
  outside the agent directory.
- chatrunner front desk survives a restart. Each chat's plans, step
  states, job links, suggested plans and delivery queue are saved as the
  conversation's host state on every change, and the ledger the desk made
  agent-wide. `Open` restores them and runs the new `Desk.Recover`. A job
  that finished meanwhile is applied, a job a restart stopped is started
  again (it counts toward the three attempts), and held deliveries go out
  once. `Close` saves before it stops the agent.
- `agent.Conversation.HostState` / `SetHostState`, `agent.Agent.HostState` /
  `SetHostState` and `ConversationHostStates`: host values that outlive a
  restart and that the model never sees (stored with the conversation
  settings, under a `host.` key prefix; no migration).
- A background job `Close` cancels now has the reason `shutdown` (a job
  `Cancel` was asked to stop keeps a plain cancellation), and a job
  the next start finds still running (status `lost`) has `process exit`
  (`agent.JobReasonShutdown`, `agent.JobReasonProcessExit`), so a host can
  tell a restart from a cancellation or a failure.
- Fix: a turn sent the moment the previous turn's terminal event arrives
  waits for that turn to release the conversation instead of failing busy.
- Steering (libs `agent/steer`), off unless `agent.Options.Steering` is set.
  A root turn gets the conversation's mode (a preset: instructions and output
  style in the `mode` slot), the work slots in front with their instructions
  and top-of-mind tools (in `user_context`, before the message), reflexes
  (`remind` adds a reminder; `halt` answers without calling the model; other
  action kinds go to the host), and classifier suggestions that are never
  applied unless the policy sets a facet to `auto`. A notice turn gets the
  mode and work slots only. See `docs/steering.md`.
- `Conversation.SetMode`, `Mode` and `AcceptSuggestion`. Only the person sets
  a mode; there is no model tool for it, and it is kept across restarts
  (store migration 8, `conversation_settings`).
- `agent.Input.Situation`: what is in front of the person, for steering.
- `Conversation.Steer` steers a person's message ahead of its turn, so a host
  sees a reflex halt first; the turn takes the result in `Input.Steer`.
  chatrunner steers before front-desk intake and does not plan a halted
  message; `DeskOptions.Mode` defaults to the conversation's mode.
- chatrunner `Options.Situation` (the situation for each turn) and
  `Options.OnSteered` (each `Steered` event, with the reflex actions that
  never go on the wire).
- New event `Steered`, sent by chatrunner as the `nanite.steer` activity.
- Dependencies: libs `agent/steer` v0.1.0, through the Substrate BOM (which
  also moves libs `harness/core` forward).
- Trace records of steered turns fill `situation`, `classified`, `why` and
  `fired`, with no prompt content.
- Reflex cooldowns are kept per conversation across restarts;
  `Steering.StateFill` adds host facts for predicate reflexes.
- providers.yaml: a `desk` use for the front desk's planner, falling back
  to chat. `agent.Agent.Complete` makes one model request for a use
  outside any conversation, and chatrunner `DeskOptions.PlanWithModel`
  plans with it. A desk job's result whose lookup fails is read up to three
  times before its item is failed.

- chatrunner: the front desk (`Options.Desk`, libs `agent/desk`). Intake
  plans each user message (off, shadow, suggest or auto); suggested plans
  open the turn as a `nanite.desk.plan` activity and run on
  `Desk.AcceptPlan`; dispatched plans run as background subtasks, wave by
  wave as dependencies finish, with earlier results in later goals, and are
  tracked as topics in a ledger. Every notice no running turn carried goes
  through a delivery editor that paces it into composed `desk` notices:
  now, merge, hold while the owner answers, digest or file.

## 0.6.0

Code Mode: an agent can hand work to a `subtask` running a chosen variant,
with forked parent context, a validated result contract, inherited approvals,
side-by-side fan-out under shared budgets, progress events and trace links,
plus base-prompt guidance, docs (`docs/code-mode.md`) and evals. Schema
validation is now bounded, compaction counts tool schemas, per-turn
context no longer breaks the prompt cache, and no slot entry is dropped
silently. Hosts can start subtasks themselves (`Conversation.Dispatch`), and
notices reach the chat wire.

Breaking (no aliases or compatibility layer):

- `subagent_spawn`, `subagent_status` and `subagent_cancel` are removed;
  use `subtask`. The builtin group `subagents` is now `subtasks`.
- `providers.yaml`: the use `subagent` is renamed `subtask`.
- `subtask`, `return_result`, `parent_history_search` and
  `parent_history_get` are reserved tool names.
- Tool calls in a step run in model order; only consecutive read-only or
  `subtask` calls run side by side.
- Subtask limits: `agent.Options.SubtaskLimit` (or `runtime.subtask_limit`)
  sets the worker and lead pools; above 8 is refused. A foreground subtask
  over the limit waits for a slot.
- Events: `SubagentStarted` replaces `Role` with `Variant`, `Goal` and
  `Background`; `SubagentStarted`/`SubagentFinished` gain `ParentID` and
  `Depth`; the `nanite.subagent` activity carries `variant`, `parent_id`
  and `depth` instead of `role`.
- Trace records (libs `agent/trace` v0.2.0): `usage` is the turn's own
  requests only, without its subtasks'.
- Dependencies: libs `agent/trace` v0.2.0 and `agent/agentdir` v0.2.0.
- Schemas: unsafe schemas are refused with `ErrUnsafeSchema`; tool input
  nested deeper than 64 levels is refused; tool schemas over 256KB are
  refused.
- OpenAI usage: `InputTokens` excludes cached and cache-written tokens.
- Per-turn context (`user_context`, including chatrunner's turn context)
  moves from the system prompt into the turn, as a `nanite.turn_context`
  block stored with the user's message, so it now appears in history.
- Notices: `Agent.Notices()` and the `agent.Notice` alias are removed; use
  `Agent.SubscribeNotices(ctx)`. A notice turn uses
  `Input.Source = agent.SourceNotice`; an unknown `Input.Source` is refused.
- chatrunner: a second run on a conversation that already has one active is
  refused before it starts, instead of replacing the active run's entry.

- Per-turn context no longer breaks the prompt cache. Slots now have a
  placement. `user_context` (including chatrunner's turn context) is
  placed in the turn: it goes in a `nanite.turn_context` text block in front
  of the user's message and is stored with it, so the system blocks and
  earlier messages stay byte-identical across turns. Other slots stay in
  the system prefix. `agent.Options.SlotPlacement` moves slots, and
  `agent.TurnContextBlock` names the block for hosts that show history.
  A turn's context is now part of that message's history instead of being
  dropped after the turn.
- No slot entry is dropped silently. An entry over what is left of its
  slot's budget is replaced by its pointer, or else trimmed to fit with a
  marker (new `SlotTrim`). It is left out only when no room is left. Trims
  and omissions are logged, reported in `SlotsAssembled` and the
  `nanite.slots` activity (`cuts`), and listed in the trace.
  `Options.SlotBudgets` overrides budgets per slot (except Universal), and
  `agent.SlotBudget` reports them.
- Compaction counts everything a request carries. Tool schemas fill the
  Tools slot of the context window, and the provider's reported input for
  the last request is checked against the budget too. Before, a host with
  hundreds of tools could grow requests past the window without compaction
  ever firing. New `agent.Options.CompactAt` sets the budget in tokens.
  When the fixed slots and tool schemas alone fill the budget, compaction
  is skipped with a warning, since it cannot help.
- OpenAI usage: `InputTokens` now excludes cached and cache-written tokens,
  which is its meaning on the Anthropic wire and everywhere Nanite sums
  usage. Cached tokens were previously counted twice in turn usage, the
  turn token budget, traces and chatstream's uncached input.
- Host dispatch: `Conversation.Dispatch` starts subtasks for the host without
  a model call. It keeps the agent's gates: it needs the `subtask` tool (and
  the background tools for a background start), and each start is evaluated
  as a `subtask` call (a deny refuses it, an ask goes to the gate, and an
  approval covers that start only, never the model's own calls). It takes
  the same path as a model's `subtask` call (variants,
  budgets, slot limits, the turn budget, forked context, the result contract,
  relayed approvals attributed `dispatched`, progress and trace links). It
  runs as a run holding the conversation; `Result.Dispatched` has one outcome
  per start, in order. Its trace record has source `host` and lists each start
  in `tool_calls[]`. `agent.DispatchStart` is a plain struct with the
  `subtask` call's fields.
  `Conversation.Job` reads a background job, and `Conversation.PostNotice`
  posts a notice.
- Breaking, notices: `Agent.Notices()` (a lossy channel of 64) is replaced by
  `Agent.SubscribeNotices(ctx)`: each subscriber gets every notice in order,
  up to 1,024 unread; past that the oldest is dropped and counted in
  `Dropped`. A posted notice is also reported as a `NoticePosted` event on the
  conversation's running turn, if any. A turn started because of a notice
  uses `Input.Source = agent.SourceNotice` with empty text; its user message is
  `agent.NoticeTurnText` and the notice reaches the model in the session slot
  only (trace source `reflex`). Notices caused by a notice turn's work are
  `Chained`. The `agent.Notice` alias is removed.
- chatrunner: notices reach the wire as a `nanite.notice` activity, on the
  running turn or, with `Options.Observe` set to the chat Service's `Observe`,
  as a run of their own, per conversation; `Options.NoticeTurns` makes such a
  notice start a notice turn instead, adopted by the Service before it starts,
  never for a chained notice, and at most three in a row before a user turn. `Runner.Dispatch` publishes a host dispatch on the wire, so
  its relayed approvals are answered there. A relayed card from a dispatched
  subtask says it was started by the host.

- Code Mode evals (experimental): six scenarios (code search, research from a
  local corpus, a tool-heavy chore, a council review through a lead variant,
  a task needing earlier conversation history, and a list longer than a small
  result cap), each run with direct tool use and with `subtask`, plus arms
  that vary `last_n` and the result cap. Metrics come from the trace records
  (parent context tokens, total tokens, estimated cost, wall time, approvals,
  subtasks and the variants they ran, compactions). The scripted run is a
  harness check that runs in CI (`go test ./evals`); `go run ./cmd/nanite-eval
  -live` runs against a chosen model under a required token cap and a dollar
  cap that every request reserves against. See `docs/evals/code-mode.md`.
- Breaking, tool call order: a step's calls now run in model order, and
  only consecutive calls that may run side by side (read-only tools and
  `subtask`) run together, bounded by `runtime.tool_concurrency`. Before,
  every read-only call ran ahead of the step's other calls whatever their
  order. No option restores the old order.
- Breaking, fan-out: several consecutive `subtask` calls in one step run side
  by side, with results in call order. `subtask` is concurrency-safe but not
  read-only.
- Breaking, subtask limits: two agent-wide limits of `agent.Options.SubtaskLimit`
  slots each (default 4, at most 8), one for leads (`can_spawn` variants)
  and one for every other subtask, replace the single fixed limit of four.
  A foreground subtask over its limit now waits for a slot while its turn
  lasts instead of being refused; a background one is still refused at
  once, and the refusal text names the limit.
- New `agent.Options.TurnTokenBudget`: a token ceiling a root turn shares
  with its foreground subtasks at any depth, compaction summaries included
  (estimated; a failed summary call is not charged). Reaching it stops
  every running subtask mid-step with
  `limit` (`token_budget`) and the root at its next step; no foreground
  subtask starts on a spent budget; a subtask that has already returned its
  result keeps it. Background subtasks keep only their
  variant's budget; a resumed turn starts a fresh budget. A cost budget is
  not enforced: usage carries no price yet.
- Dependencies: libs `agent/agentdir` v0.2.0 and `agent/trace` v0.2.0
  (the trace record gains `ParentTurnID`, `ParentCallID`, `Depth` and
  `Subtasks`, visible through `agent.TraceRecord`), with Substrate repinned
  to the BOM that lists both.
- `host.yaml` gains `runtime.subtask_limit`, `runtime.turn_token_budget`
  and `runtime.subtask_result_cap` (libs `agent/agentdir` v0.2.0), read when
  the agent opens. A non-zero `agent.Options` value wins, then `host.yaml`,
  then the default. A `subtask_limit` above 8 is refused at open and by
  `nanite validate`, not clamped. The effective default result cap is about
  5,900 tokens (6,000 clamped to what one tool result shows in full).
- Code Mode guidance: the base prompt gains a short section on when to
  delegate with `subtask`, how to choose a variant, that a subtask sees only
  what it is passed and cannot ask the person, and how to read its status
  (only `ok` is finished work). The built-in variant prompts state their contract more fully:
  `code` names the files it changed and what it checked, `research` gives a
  source for each finding, `planner` names what each step touches.
- `nanite init` writes a commented example variant, `variants/reviewer.md`.
  An example lead variant is at `examples/variants/council.md`.
- New guide: `docs/code-mode.md`.
- New `subtask` tool, `subtask({goal, return_spec, variant, inputs?,
  context?, background?})`. `variant` is required; the model chooses and
  there is no default.
- Result contract: a child ends by calling the new `return_result({status,
  result, artifacts[], notes})`. A JSON Schema `return_spec` is validated
  (a malformed one is refused up front), with one repair, then `partial`
  with the validation error. The parent gets `{status, result, artifacts,
  notes, reason, cost{tokens_in, tokens_out}, child_id, variant, steps}`;
  status is `ok`, `partial`, `limit`, `error`, `cancelled` or `denied`
  (set only by the engine, when a person refused an approval the subtask
  asked for; `return_result` refuses `denied`). A child that
  never calls `return_result` gives `partial` (`no_return_result`) with the
  last 2KB of its output. The whole result is capped for every status
  (variant `result_cap`, else the new `agent.Options.SubtaskResultCap`, else
  6,000 tokens, clamped to the 23KB a tool result shows in full, so about
  5,900 in effect), with
  at most 50 artifacts. A larger return is scrubbed and stored for 30 days,
  and the parent gets a `result_ref` pointer for `fetch_tool_result` with
  `result_expires_at`. `return_result` must be the only call in its step,
  and is now a reserved tool name. A child gets `fetch_tool_result` and
  `search_tool_result` even when its variant's allow list leaves them out;
  an explicit deny removes them.
- Bounded schema validation, so no schema or value from a host, an MCP
  server or the model can crash, hang or exhaust the process. Nanite now
  validates with a vendored copy of jsonschema-go v0.4.3
  (`internal/third_party/jsonschema`, MIT, with upstream's tests and the
  JSON-Schema-Test-Suite subset; see its README) patched so `Validate` takes
  a context and a work budget: it stops past 200,000 units of work, charged
  in proportion to what each keyword does (schema-value visits, enum/const
  nodes compared, uniqueItems item sizes, string lengths, required names,
  instance keys, and regular-expression matching by input length times
  program size), checks the context every 64 units, and is cut off after
  2 seconds. Error text stays bounded while a failure still names its leaf
  path: wraps add only their prefix, discarded branches build no text, and
  long messages keep their start and end. A pattern compiling to more than
  20,000 instructions is refused. Validation that ran out of budget or time
  is not sent to argument repair. Cheap static checks still refuse, with
  `ErrUnsafeSchema`: a cycle among in-place keywords (`$ref`, `$dynamicRef`,
  `allOf`, `anyOf`, `oneOf`, `not`, `if`/`then`/`else`, `dependentSchemas`,
  draft-07 schema `dependencies`); more than 64 of them in a row on one
  value; more than 10,000 such runs from one schema; patterns compiling to
  more than 100,000 instructions together; a schema over 256KB (16KB for one
  the model writes); and JSON nesting past 256 levels. A value (tool input,
  `return_result`, `ask_user` answers) nesting more than 64 levels is
  refused before validation and is not sent to argument repair; validation
  error text is cut to 4KB. An MCP tool with an unsafe schema is left out of
  the catalog with a warning naming the server and tool; a host tool keeps
  its entry and each call fails with `invalid tool schema`. Resolved schemas
  are cached by content in an LRU bounded at 64MB, sized from measured
  per-entry memory.
- Schemas the model writes (`return_spec`, `ask_user`) are held to a strict
  subset: at most 16KB, no `$id`/`$anchor`/`$dynamicRef`/`$recursiveRef`,
  keywords spelled exactly, `$ref` only to `#/$defs/<name>` or
  `#/definitions/<name>`, and no
  reference cycle that never moves into a value, which jsonschema-go would
  otherwise overflow the stack on. Tool input schemas are unchanged.
- `background_status` for a subtask embeds its result as JSON under
  `result`. Expired cached and stored tool results are purged when the
  agent opens.
- Variants: built-in `code`, `research`, `worker` and `planner` (read-only,
  and denying `mcp__*` tools, since MCP `readOnlyHint` is not trusted),
  plus authored `variants/<name>.md` in the agent directory, re-read every
  turn. Frontmatter sets tool allow and deny patterns, `read_only`, `model`,
  `budgets` (steps, tokens, wall, cost), `last_n`, `result_cap` and
  `can_spawn`, plus an optional `provider` with `model`, resolved like a
  `providers.yaml` use (`model` alone stays on the `subtask` use's provider). A
  variant only narrows tools. `nanite validate` checks them, rejects
  `read_only` with `can_spawn`, and checks that a variant's provider exists.
- Depth is one level; a `can_spawn` variant (a lead) may go one level
  further. A lead's children get a tool only when the lead allows it too.
- Budgets only narrow: `budgets.steps` lowers `max_steps`, never raises it.
  The token budget counts input, output and cache tokens, and a lead's
  includes its finished children. The wall budget is a deadline on the child
  and stops a step in progress. New stop reasons `token_budget` and
  `wall_time`, both reported as limits.
- A child's token usage rolls into the parent turn: `Usage` gains `Subtask`,
  the child conversation id, on the rolled-up event.
- Background subtasks: only a root chat starts them, and the `background`
  field is offered only alongside `background_status`. Their notice and
  `background_status` use the subtask statuses; a cancelled one is an error.
  The notice carries the child's token usage, and a parent turn still running
  at completion gets a `Usage` event with `Subtask` set and the new
  `Background` flag. Background usage is not part of that turn's total;
  chatrunner forwards it as `nanite.subagent` activity (state `usage`)
  instead of a usage delta.
- Forked context: a child's first message copies the parent's last N
  messages (`context.last_n`, else the variant's `last_n`, else 6; at most
  50), leaving out the in-flight `subtask` call and never starting on a tool
  result without its call; calls and results pair by position, not by call
  ID. `context.full` copies all of them. `context.include` copies up to 8
  of `plan`, `todos`, `handoff` and `scratchpad:<key>`. Everything copied is
  redacted before it is shortened, and the whole seed fits 32,000
  characters: include items take at most half, and the newest messages fill
  the rest, saying how many items and messages were left out.
- Children get `parent_history_search` (full-text search over the parent's
  messages; snippets are cut from the redacted message, never from the
  index) and `parent_history_get` (messages by number, 20 at a time), in the
  `subtasks` group; root conversations never get them. The store adds an
  FTS5 index, `messages_fts`, kept in step with messages by insert, update
  and delete triggers (migration 7 builds it for existing messages).
- A child's `fetch_tool_result` and `search_tool_result` also read its
  parent's and then the root's cached results (a depth-2 child: the lead's,
  then the root's), so pointers in the copied context work. Never a
  sibling's.
- `agent.Message` gains `Seq`, the message's position in its conversation,
  set on messages read back from history (additive).
- Removed `subagent_spawn`, `subagent_status` and `subagent_cancel`, with no
  alias. `background_status` and `background_cancel` now also serve
  background subtasks. The built-in group `BuiltinSubagents` ("subagents") is
  now `BuiltinSubtasks` ("subtasks").
- The `providers.yaml` use `subagent` is renamed `subtask`, with no
  fallback: a file that still says `subagent` is refused like any unknown
  use.
- `SubagentStarted` replaces `Role` with `Variant`, `Goal` and `Background`;
  `SubagentFinished` gains `Variant` and `Status`. The `nanite.subagent`
  activity carries `variant` (and `status` when done) instead of `role`.
- Subtask progress: a running subtask's parent run gets `SubtaskProgress`
  events (ID, parent ID, depth, variant, step, tool, status line,
  background, and the final status of a background subtask), rate-limited
  per subtask (500ms, 5s for a background subtask) and never shown to the
  model. Steps are the turn's own step count. A foreground subtask waiting
  for a slot first reports "waiting for a subtask slot"; one that then never
  starts gets a last progress event with `Status` `cancelled`, `refused` or
  `error`. A depth-2 subtask's start,
  progress and finish reach the root's run through its lead. chatrunner
  sends progress as `nanite.subagent` activity with state `progress`.
- Breaking: `SubagentStarted` and `SubagentFinished` gain `ParentID` and
  `Depth`, and the `nanite.subagent` activity carries `parent_id` and
  `depth` in every state (start also `background`).
- Trace records use libs `agent/trace` v0.2.0: a subtask's record sets
  `parent_turn_id`, `parent_call_id` and `depth`, and every record lists the
  subtasks its turn started in `subtasks` (conversation and tool call IDs,
  variant, status including `running` and `denied`, background, steps,
  duration, and usage of the subtask's whole tree). Breaking: a record's
  `usage` is now the turn's own requests only, without its subtasks'; the
  run's `Result.Usage` and `Usage` events are unchanged.
- Subtask approvals. A subtask is now evaluated with its root conversation's
  role and conversation (scope), and the PDP request ID is `<child>:<call>`;
  the request context's `subtask_variant` carries the variant for rules that
  treat subtasks differently, with `subtask_conversation` and
  `subtask_depth`. Grants flow down: one given in the root covers its
  subtasks; one given on a subtask's relayed ask covers that subtask and its
  own subtasks only. An ask they do not cover, and an MCP elicitation, is
  relayed to the root: the gate gets a request with the root's
  `ConversationID`, ID `<child>:<call>` and the new
  `PermissionRequest.Subtask` (`agent.SubtaskOrigin`, with a scrubbed goal
  and the root's subtask call ID), and `Question` gains `Subtask`. One ask is
  open at a time per root conversation. `PermissionDecision` gains `Human`;
  a refusal a person gave ends the subtask with status `denied`. A
  background subtask's ask waits for the root's next turn, posts a notice
  that it is waiting, and ends `unanswered` after `Options.SubtaskAskWait`
  (default 30 minutes); the notice is withdrawn if the ask ends before a
  turn shows it. chatrunner shows a relayed ask as one `approval.request`
  attached to the root's subtask call, with `descriptor.subtask`, and takes
  only a once answer on it (`standing` false), so no standing grant against
  the root chat can reach the root or a sibling; before, a subtask's ask was
  denied. The REPL names the subtask when it asks. A subtask's title is
  stored with its goal scrubbed.

- Every turn writes one trace record (`libs/agent/trace`, schema version 1),
  however it ends. It holds identity and source, provider and model, slots
  and trimmed entries, tools offered, tool calls with permission and error
  kind, compactions, usage and outcome. The CLI appends records to
  `.nanite/traces/YYYY-MM-DD.jsonl`, hosts receive them through
  `agent.Options.TraceSink` (or `TraceFiles`), and the turn span carries
  the summary as attributes.
- Named providers. `providers.yaml` in the agent directory defines providers
  by wire (`anthropic`, `openai`, `openai-chat`, `openai-responses`), base
  URL, key reference, auth and headers, so any OpenAI-compatible server or a
  model gateway can be used. Its `use` section picks a provider and model for
  chat, compaction summaries and subtasks. Hosts can add providers with
  `agent.Options.Providers`.
- Every agent now gets a base prompt in the Universal slot, replacing the
  one-line rule. It frames tool results as the record of what happened,
  reporting actions only from their results, persistence, permissions and
  checking work. `nanite init` writes a shorter `agent.md` that no longer
  repeats it. See "The base prompt" in `docs/architecture.md`.
- A subagent that stops at its step, token or context limit now finishes
  with status `limit` and the stop reason instead of `succeeded`. The
  `subagent_spawn` and `subagent_status` results are flagged as errors, and
  `SubagentFinished` carries the reason in `Limit`. The jobs table gains a
  `reason` column (migration 00006).
- Compaction checks its progress. A pass that fails or frees nothing emits
  `CompactionFailed` and stops compaction for the rest of the turn, and the
  turn continues. A pass that frees less than 10% stops later passes. A turn
  makes at most three passes. An empty summary is a failure, not a
  compaction.
- Every Claude 5.x model, and undated 4.x aliases, now get the interleaved
  thinking beta when reasoning is enabled.
- chatrunner maps `model_context_window_exceeded` to the `context_exceeded`
  finish reason and `refusal` to `refusal`.
- `Complete` returns an error wrapping `failure.ErrEmptyResponse` on every
  adapter when the model returns no text. The OpenAI Chat Completions path
  used to return an empty string.
- Contain panics in code Nanite does not own and in every goroutine it
  starts, with `libs/core/panics`. A panicking host tool yields an error tool
  result; a panicking slot source, selector or provider stream fails the
  turn; a panicking gate or PDP denies the call; a panicking event sink is
  ignored; a panicking background job is marked failed. Errors carry only a
  `pnc_` reference. `Options.PanicReporter` receives the redacted record.
  The CLI exits with status 70 (`EX_SOFTWARE`) and the reference when a
  run ends in a panic, whether contained in the turn or not.

## 0.5.0

This release is a hard break. Initialize a new authored agent directory with
`nanite init`. The former server API, fleet deployment bundle, legacy config,
and legacy databases have no compatibility layer.

- Add an embeddable `agent` package and a local CLI with interactive chat,
  one-shot prompts, conversation management, and interrupted-turn recovery.
- Assemble fixed-order context slots with host contributions. Reload authored
  settings, MCP servers, and skills between turns.
- Run tools through permission rules and optional host approval. Support
  worker and planner subagents, background jobs, questions, and notices.
- Persist conversations to JSONL transcripts with a rebuildable SQLite index.
- Add the `chatrunner` package, which runs an agent behind the
  `libs/agent/chat` conversation handler with host tools and approvals.
- Send each tool's input schema to Anthropic in full. A schema without
  `properties` now gets an empty one, and keywords such as `$defs` and
  `additionalProperties` are kept. Top-level `anyOf`, `oneOf` and `allOf`,
  which the API refuses, are folded into `properties`.
