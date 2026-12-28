# Remote compatibility manifest and seam register

## 1. Purpose

This is the compatibility manifest and seam register for the `amq-remote`
companion described in [the remote-control ADR](adr-remote-control.md). It
records the exact symbol, RPC method, or CLI command each harness seam
depends on, and the evidence behind it. The evidence is not a claim about
current support on an unverified installation. Re-check the relevant rows
after upgrading a harness or runtime; a version bump alone does not change a
capability's truth value.

## 2. How to read the evidence

A row that depends on one harness build says which build it was observed on.
A row without a version describes a documented interface or a stable schema
method.

Sources are vendor documentation, vendor source at a pinned tag, the
harness's own CLI output (`--help`, `codex app-server generate-json-schema`),
the [Claude Code socket wire format](research/r0-03-cc-socket-wire-capture.md)
capture, and the AMQ Go symbol that enforces a row. Claims are graded:

- `[live]`: observed against a running harness.
- `[binary]`: derived from strings and symbols in the shipped binary.
- source-read: read from vendor source at the named tag, not observed live.
- **unverified**: inferred, not stated by the cited source or exercised.

## 3. Seam register

Each cell states the exact symbol, command, or RPC method, or `unavailable`,
plus its evidence class: **delivered** (bytes left this process),
**submitted** (the harness accepted the payload for later admission),
**admitted** (the harness gave back a run identity), or **completed** (the
harness reported a terminal outcome for that run).

### 3.1 Codex

Method names are from the app-server JSON schema that `codex app-server
generate-json-schema` writes; `thread/queue/*` appears only with
`--experimental`. The adapter is `internal/remote/codex`.

| Row | Mechanism | Evidence class | Citation |
| --- | --- | --- | --- |
| Submit entry | `turn/start` (fresh turn) or `thread/queue/add` (FIFO, applies when the thread goes idle) | admitted (see acceptance evidence); submitted (queue) | Schema; `Attachment.Submit` |
| Acceptance evidence | The `userMessage` item whose `clientId` matches the submit `clientUserMessageId`, **not** the `turn/start` `result.turn.id`. `[live]` `turn/start` on a busy thread joins the running turn and discards the caller's input, so the returned `turnId` cannot tell admitted input from a silent join; the `userMessage` echo survives reconnect via `thread/read`. | admitted | `Attachment.confirmRun` (the confirmation gate) |
| Native run identity | `turnId` bound to `threadId` | admitted | Schema |
| Completion evidence | `turn/completed` notification (`status: completed\|failed\|interrupted`) | completed | Schema |
| Exact cancellation gate | `turn/interrupt {threadId, turnId}`. `[live]` It works from a second connection that does not own the turn. | completed (drives `turn/completed(interrupted)`) | Schema; `Attachment.CancelExact` |
| Steer | `turn/steer` | submitted | Schema |
| Approvals/questions | `ExecCommandApproval`, `ApplyPatchApproval`, `FileChangeRequestApproval`, `CommandExecutionRequestApproval`, `PermissionsRequestApproval`, `ToolRequestUserInput`, `McpServerElicitationRequest` (server-initiated JSON-RPC requests). Every client on the thread receives the request, the first response wins, and `serverRequest/resolved` follows (source-read at `rust-v0.156.1`, `codex-rs/app-server/src/outgoing_message.rs:330-495`). AMQ shows every one in the Buzz channel of the binding that serves the thread with the options of `availableDecisions` (free text for user-input and elicitation requests) and answers from the owner's reply; a thread no binding serves answers in the terminal. This holds for a session on the app-server (`codex app-server daemon start`, then `codex --remote unix://`). Codex runs a `PermissionRequest` hook before it draws the TUI prompt, so a hook that waits would hide the terminal prompt; AMQ installs none, and a plain `codex` TUI session answers approvals in the terminal | submitted (request), answered by client | Schema; `Attachment.onServerRequest`; [remote approvals](../cmd/amq-remote/README.md#approvals-from-buzz) |
| Session-switch/reload epoch triggers | `thread/resume` (rehydrates full history), `thread/started` and `thread/status/changed` notifications | delivered | Schema |
| Local draft access (must not submit) | `unavailable`: the schema has no draft or compose method; the only staging primitive is `thread/queue/add`, which is a real queued submission, not a draft | n/a | Schema |
| Inspect/roster | `thread/read` (`includeTurns`), `thread/items/list`, `thread/turns/list`, `codex agents` | delivered (polling), strong typed schema | Schema; `codex agents --help` |
| Observation | Connecting and calling `thread/resume`, then reading the broadcast `item/*`, `turn/*` and `thread/status/changed` stream. `[live]` A second client that has not resumed already receives `thread/started` | delivered | `Attachment.onNotification` |
| Turn observation | The session mirror reads the thread's rollout file, which Codex appends to for every non-ephemeral thread: attach records `thread.path` from `thread/read`, or, for a plain TUI session, the current rollout file of `CODEX_THREAD_ID` under `$CODEX_HOME/sessions` (**unverified** live: the shell environment policy can filter `CODEX_HOME`). `thread/revert` (the TUI backtrack) moves the thread to `rollout-<time>-<thread>_<rollout id>.jsonl`; the mirror follows it with Codex's own rule (`find_thread_path_by_id_from_filenames`, `codex-rs/rollout/src/list.rs`): the newest name time, then the greatest rollout id; a file that exists only as `.zst` gets the note. A line is `{"timestamp","type","payload"}`; the mirror reads `event_msg` lines by `turn_id`: `task_started` (`turn_attribution.turn_trigger`), `item_completed` (`UserMessage` with `client_id`, which is the `clientUserMessageId` of the submit, `AgentMessage` with `phase`, and the tool items), `task_complete` (`last_agent_message`, `error`) and `turn_aborted`. Only `history_mode: paginated` persists `item_completed`; an ephemeral or legacy thread gets a note instead. It never decodes a command, its arguments or output, a file change or a tool input. Source-read at `rust-v0.164.0` (`codex-rs/protocol/src/protocol.rs`, `items.rs`, `codex-rs/rollout/src/recorder.rs`); shapes measured in rollouts of 0.145 to 0.165, not 0.166 | observed (rollout only) | `codex.ParseRolloutLine`; `internal/remote/sessionlog` |

### 3.2 pi

pi citations name files in the public
[pi repository](https://github.com/earendil-works/pi) under
`packages/coding-agent/`. The bridge is a pi extension that reads request
files from the pi-bridge directory and calls the extension API; a claim marked
**unverified** is not stated in those files.

| Row | Mechanism | Evidence class | Citation |
| --- | --- | --- | --- |
| Submit entry | The bridge extension calls `pi.sendUserMessage(text, {deliverAs: "followUp"})` for each request file | delivered (queues natively; not itself a receipt) | (source: pi `src/core/extensions/types.ts` `sendUserMessage`; `docs/extensions.md` "Choose an integration point") |
| Acceptance evidence | The native send returns no acknowledgment. The bridge creates a per-request receipt. See [adapter recovery and evidence](pi-bridge-protocol.md#adapter-recovery-and-evidence) for how the adapter interprets it. | submitted at session level, evidence per request | `Attachment.Inspect` and the bridge protocol |
| Native run identity | The native send returns no run ID. The bridge serializes remote requests, checks idle state and correlates the request by message text and the persisted entry. Duplicate text can be ambiguous. | per-request observation | [Extension processing rules](pi-bridge-protocol.md#extension-processing-rules) |
| Completion evidence | Read the terminal event for the request ref. For a running request, the reference extension collects the assistant output and records the outcome on `agent_settled`. A `turn_end` can occur at each model round. | terminal event | [Per-request events](pi-bridge-protocol.md#eventsrefjsonl) |
| Exact cancellation gate | When the live bridge advertises revision 5 or later, cancel the named request by its ref. Read the terminal event for its outcome. Earlier bridges cannot cancel a running request. | cancel requested, then terminal evidence | [Exact cancel](pi-bridge-protocol.md#bridge-revision-5-exact-cancel) |
| Steer | `pi.sendUserMessage(text, {deliverAs: "steer"})`, or the `steer` RPC command | submitted | (source: pi `src/core/extensions/types.ts` `sendUserMessage`; `docs/rpc-commands.md` "steer") |
| Approvals/questions | `ctx.ui.select(...)` is an in-process await and `pi.events` is an in-process bus between extensions. Stock pi raises no tool approval that an extension can answer from outside. The reference bridge shows each prompt in Buzz with "answer in the terminal" | approvals: none from Buzz | (source: pi `src/core/extensions/types.ts` `select`, `events`; `docs/extensions.md` "Choose an integration point") |
| Session grant | pi has no approval mode. The bridge (revision 6) publishes `gate: true` only in the `tui` mode with its own `sendUserMessage`; while a granted task may still run, its `tool_call` handler blocks every call (`{block: true, reason}`) except pi's own `read`, `grep`, `find` and `ls` (`sourceInfo.path` `builtin:<name>` from `pi.getAllTools()`) until the person types `yes` in `ctx.ui.input` at the terminal (Escape and an aborted signal resolve `undefined`). Another mode, a host `deliver`, or an older bridge takes no grant. A reload loads the extension again (module state is lost; the guard file restores it), and pi refuses a reload while a run is active. **Live on pi 1.5.2:** typed approval, denial, typeahead, argument limits, built-in read and grep, and guard retention across steering and extension-initiated turns. An extension tool that starts its own agent is gated as one call: in a bridge-level live probe on pi 1.5.2 with pi's example `subagent` extension (a granted task injected by the probe, not an end-to-end signed server grant), each `subagent` call asked at the terminal, one typed `yes` ran that call, and the next call asked again. All four parent tasks completed. The first two scout processes failed during model selection, and the last two returned successfully. The typed `yes` covers everything that call starts (by the code, per the bridge's own prompt "AMQ cannot see what it does or starts; one yes covers the whole call"): the bridge does not see the tool calls of the subagent's own process. | terminal gate | (source: pi `src/core/extensions/types.ts` `ToolCallEvent`, `ToolCallEventResult`, `ExtensionContext.mode`, `getAllTools`, `ExtensionUIContext.input`, `InputEvent`; `src/core/source-info.ts` `BUILTIN_PATH_PREFIX`); [the guard](pi-bridge-protocol.md#bridge-revision-6-the-guard-of-granted-tasks) |
| Native session identity | The live bridge publishes `ctx.sessionManager.getSessionId()` as `session_id` starting at revision 4. Reload, resume and compaction keep the identity. A new or forked session gets another identity. | delivered (revision 4 or later) | [Session identity](pi-bridge-protocol.md#bridge-revision-4-session-identity) |
| Turn observation | The session mirror reads the bridge's `activity/<session_id>.jsonl` (activity version 2) for the session id the live bridge publishes; a live bridge without `activity: 2` in liveness gets the one "not available" note. One post is one run, from `run_start` to `settled`: `turn_start`/`turn_end` mark one model round each and `agent_end` can repeat inside one prompt when pi retries, while `agent_settled` is emitted once, in a `finally`, after the run's last `agent_before_settle`, whose `outcome` is `completed`, `aborted` or `error`. A request's own user record carries its `ref`, so a Buzz run shows no answer text twice. pi persists nothing at a settle, so its own session JSONL is not read. **Unverified:** that a skill prompt's user message holds its expanded text, and that the pi doorbell text equals the AMQ doorbell | observed (bridge record only) | (source: pi `src/core/agent-session.ts` `_emitAgentSettled`, `_runBeforeSettleBoundary`; `src/core/extensions/types.ts` `AgentStartEvent`, `AgentBeforeSettleEvent`, `AgentSettledEvent`); `internal/remote/sessionlog` |
| Session-switch/reload epoch triggers | `session_before_switch`, `session_before_fork`, `session_before_compact`, `session_shutdown`, `session_before_tree` extension events | delivered | (source: pi `src/core/extensions/types.ts` event declarations) |
| Local draft access (must not submit) | `ctx.ui.getEditorText()` reads the input editor text; the bridge does not read it. The `clear_queue` RPC command returns already-queued text, not an unsent draft | n/a | (source: pi `src/core/extensions/types.ts` `getEditorText`; `docs/rpc-commands.md` "clear_queue") |
| Inspect/roster | RPC `get_state`, `get_tree`, `get_messages`, `get_session_stats`, and `get_entries` with a `since` entry-id cursor | delivered | (source: pi `docs/rpc-commands.md`) |
| Owner terminal input | Revision 13 observes input on the verified live TUI after Pi accepts it. The exact target, generation, native session, canonical state directory, `surface=tui`, and `has_ui=true` must match at discovery and again at the receiver. Earlier input handlers can transform `event.text`, so this is observed TUI input, not proof of physical typing or original editor bytes. Capture requires the existing opt-in binding and never changes the input. | observed TUI input | (source: pi `src/core/extensions/types.ts` `InputEvent`); [Owner instruction evidence](owner-instructions.md) |
| Observation | Session JSONL append-only files under `~/.pi/agent/sessions/` plus the `pi.events` in-process bus for extensions in the same runtime; RPC mode is a child process over stdin/stdout, with no socket or server mode | delivered (a file tail is lossy for streaming deltas) | (source: pi `docs/sessions.md`, `docs/session-format.md`, `docs/rpc.md`) |

### 3.3 Claude Code

"Capture" is the [Claude Code socket wire format](research/r0-03-cc-socket-wire-capture.md),
observed on Claude Code 2.1.278. The adapter is `internal/remote/claude`.

| Row | Mechanism | Evidence class | Citation |
| --- | --- | --- | --- |
| Submit entry | Cross-session messaging socket (`messagingSocketPath` in `~/.claude/sessions/<pid>.json`), optional `{"type":"auth","token":"..."}` first line on macOS/Linux | delivered, not admitted | Capture §1, §2 |
| Wire protocol | Newline-delimited JSON over the UDS: auth line `{"type":"auth","token":"<target peerToken>"}` (token from `~/.claude/sessions/<pid>.<sha256(resolve(sockPath))>.key`), then one frame `{msgV:1,msg_id:<uuid>,type:"user",message:{role:"user",content:"<cross-session-message XML envelope>"},priority:"next",from:"<sender addr>"}`. Envelope: `<cross-session-message from="…" from-session="…" from-name="…">\n<body>\n</cross-session-message>`, byte-exact, because the receiver re-serializes and compares. 1 MiB line cap. No per-frame ack on the happy path; malformed frames are dropped silently. `[live]` A hand-crafted frame was delivered to a `claude --bg` target and rendered as `› Message from @…: …` | delivered | Capture §1-§4 |
| Acceptance evidence | `[live]` The target's JSONL transcript gains a `type: "queue-operation"` entry, then a `type: "user"` entry carrying the exact envelope plus the harness wrapper ("Another Claude session sent a message: …") and `origin: {kind: "peer", msg_id: <frame msg_id>}`. A target that is mid-turn absorbs the frame instead as a `type: "attachment"` entry with `attachment.type: "queued_command"` and the same `attachment.origin.msg_id`. The adapter correlates on that `msg_id` in both shapes | submitted | Capture §3.2; `parseTranscriptLine` |
| Busy/queue and dedup behavior | `[live]` Frames sent while the target is mid-turn are parked and queued, rendered as `› Message from @…` banners at the next turn boundary, and processed in one batched turn; duplicate bodies within 30 s are dropped with a visible in-session notice `Dropped a peer message from @…: identical to the previous message from this sender.` `[binary]` The queue cap is 50 (`maxQueuedPeerMessages`; overflow drops as `queue-full`); overflow is not live-exercised | delivered | Capture §5 |
| Inbound policy | `crossSessionInbound` setting: `accept`, `hold` or `refuse`; policy > user > repo, and a repo may only tighten; an invalid value fails closed to `hold`; an explicit value always wins. `[binary]` Unset is mode-parity gating, not unconditional delivery: it auto-delivers only when the sender's permission-mode class matches the target's, holds a mismatched sender, and holds a sender asserting no class while the target bypasses prompts. AMQ envelopes omit `from-mode`, so unattended sends need the user-level value **`accept`**. The listener is gated by the `CLAUDE_CODE_HARBOR_KITE` env, else flag `tengu_harbor_kite` (default on; fails closed on sockets-dir vetting) | delivered | Capture §5a |
| Native run identity | `unavailable`: the channel has no request id or turn id | n/a | Capture §3 |
| Completion evidence | Opt-in user-level `Stop` hook reporting `prompt_id`, `transcript_path`, `last_assistant_message` | completed (requires the target's own settings.json) | [Claude Code hooks](https://code.claude.com/docs/en/hooks) "Stop" |
| Exact cancellation gate | `unavailable`: no documented user-level way interrupts a running foreground turn without keystrokes | n/a | Claude Code hooks and CLI documentation |
| Steer | `unavailable`: delivery timing ("arrives between tool calls") is not steering semantics | n/a | Capture §5 |
| Approvals | Opt-in `PermissionRequest` command hook (`amq-remote claude install-approval-hook`). Its stdin carries `session_id`, `prompt_id`, `tool_name`, `tool_input`, `permission_suggestions` and `transcript_path`, but no `tool_use_id`. AMQ's hook writes one request per dialog, in the session's own channel (the binding of the session's AMQ handle or session id; else the binding the hook writes for the session as `attach --self` does: mailbox for an AMQ session, else native, held by its Claude process), shows the tool input and the options in Buzz, and prints `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}` (with an echoed `permission_suggestions` entry as `updatedPermissions` for "allow this session") or `{"behavior":"deny","message":"…"}` for the owner's answer. No output leaves the terminal dialog to decide. `[live]` on 2.1.283: a terminal reject sends SIGTERM to the hook, then SIGKILL about 1 s later; a terminal approve sends no signal, and the call's `tool_result` line in the transcript is the only trace, so the hook tails the transcript of the chain that asked (`transcript_path`, or for a subagent's call, whose stdin names its `agent_id`, the subagent's own transcript, laid out as the wake reads it) and ends with no decision on the call's `tool_result`, on an interrupt record of that chain (Esc), or on an assistant message of that chain that follows the asking call (`[live]` on 2.1.325: the asking message reaches the transcript about 0.1 s after the hook starts, so the proofs count only from that call on), polling every 250 ms and backing off to every 2 s; [live] on 2.1.325: Claude Code applies a PermissionRequest decision only when every PermissionRequest hook has ended, so another hook's decision waits while this hook waits for the owner (`amq-remote doctor` notes such a hook).. The allow path and the session-wide allow are not live-verified. `[live]` on 2.1.325: `AskUserQuestion` raises `PermissionRequest`; a decision with `updatedInput` (the input plus `answers`) answers it, which AMQ sends for one single-select question; other questions and `ExitPlanMode` are shown without options | delivered (live probe; DM path not live-verified) | [Claude Code hooks](https://code.claude.com/docs/en/hooks) "PermissionRequest" |
| Session grant: mode read | Opt-in `UserPromptSubmit` command hook (`amq-remote claude install-prompt-hook`). Its stdin carries `session_id`, `permission_mode` and `prompt`; the mode is the session's permission mode at that prompt, and no other seam shows it. A session takes a link session grant only while that mode is `default`, `acceptEdits` or `dontAsk`; `plan`, `auto`, `bypassPermissions` and a missing mode keep the signature per task. `[live]` on 2.1.330, entrypoint `cli`: the input holds `permission_mode`, and the hook's `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"…"}}` reaches the model as context of that turn. Not proven in the desktop app | observed (live probe, terminal only) | [Claude Code hooks](https://code.claude.com/docs/en/hooks) "UserPromptSubmit" |
| Turn observation | The session mirror reads the JSONL transcript that `~/.claude/sessions/<pid>.json` names (`sessionId` and `cwd`, which follow `/clear`), else the `transcript_path` the approval hook got. A user line carries `uuid`, `promptId`, `isMeta`, `isCompactSummary`, `isVisibleInTranscriptOnly`, `isSidechain`, `rowSource` (`local`, `harness`) and `origin.kind` (`human`, `peer`, `task-notification`, `auto-continuation`) with `origin.msg_id` on a peer delivery, and `turnOrigin: "scheduled"` on the meta prompt of a `/loop` or cron fire; an absorbed frame is an `attachment` of type `queued_command` with `attachment.origin`. An assistant message is one line per content block, each with the same `message.id` and `message.stop_reason`; a closing message's first line can be a thinking block with its text on a later line, and another writer's line can fall between them. `isApiErrorMessage` marks a synthetic error line (`stop_sequence`). `[live]` measured in transcripts of 2.1.280 to 2.1.318: the opener's `timestamp` can be earlier than the previous turn's lines, end times never; `system/turn_duration` is not written on every build, and `system/stop_hook_summary` only with a Stop hook, so neither is read | observed (transcript only) | `parseTranscriptLine`; `internal/remote/sessionlog` |
| Session-switch/reload epoch triggers | `unavailable` as a documented signal; `queue-operation` transcript entries mark messages queued while busy | delivered (observed in transcript only) | Capture §3.2 |
| Local draft access (must not submit) | `unavailable`: no draft or compose primitive on the messaging socket or CLI surface | n/a | Capture §3 |
| Inspect/roster | `claude agents --json` (`status`, `waitingFor`, `state`, `kind`, `pid`) | delivered, session-level polling only | `claude agents --help` |
| Observation | Transcript JSONL tail (`~/.claude/projects/<slug>/<uuid>.jsonl`) plus `~/.claude/sessions/<pid>.json` process metadata (`messagingSocketPath`, `peerProtocol`, `peerFeatures`) | delivered | Capture §1, §3.2; `transcriptPath` |

An owner terminal can also use that prompt hook for explicit,
channel-bound raw evidence capture. `amq-remote serve` requires the live
target, instance and native session, plus the enabled exact binding. The hook
sends a metadata-only probe and optional content on one connection. Consent
is bound to the target, instance, native session, and a generation.
Attachment replacement and endpoint shutdown close older channels. Rebind
closes those channels before waiting for the content lock. The endpoint
checks live consent before and after reading content and again before
writing; content never moves to a replacement channel. A native session
switch or capture-off between the read checks stops before the handler.
Disconnecting with `/amq-remote off` (`amq-remote detach --self`) does not
turn capture off; turn capture off to stop it. Other traffic remains
metadata-only. The content frame does
not run the grant handler again. The in-process prompt handler stores the unchanged
prompt as a low-priority `event` in the owner's outbox. The generic CLI
receiver never accepts Claude evidence. The prompt handler does not promote
the text or change the grant reply. See
[Owner instruction evidence](owner-instructions.md).

Input beginning with `<cross-session-message` is never recorded as native
owner input. This includes native wakes, `amq-remote submit` text and Buzz
answers, and injected continuations after a cleared stub. Each native receiver
applies this check before writing and treats the `amq_injected_input` receipt
quietly. These texts gain no owner authority from a session binding, a
quotation, or a reference to an existing request.

Claude Code 2.1.331 does not run the `UserPromptSubmit` hook for its own continuation prompt after a usage limit; a continued granted task stands on the mode report of its own prompt.

A link task whose turn ends without a Stop hook or a transcript interrupt stays
running until the session next reports a turn ending or its process exits.
A turn that ended in an API error is the exception: the next prompt that is
not a harness command row (`rowSource: "local"`) ends its task `failed`.

A request bound to one session (a Buzz share or a link) is refused with
`session_changed` when the registry names another session for the pid,
checked at dispatch and again right before the socket write. A frame names no
destination session and its token binds only the pid and the socket path, so
a session switch after that last check, on the same socket, is not detected.

### 3.4 ACP host

The adapter is kind `acp` in `internal/remote/pi`, over the bridge seam of
[the pi bridge protocol](pi-bridge-protocol.md) ("The acp-host wire"). The
extension side is `amq-acp host` (`internal/acp/host`), the only ACP client
of its agent. ACP facts are from agentclientprotocol.com.

| Row | Mechanism | Evidence class | Citation |
| --- | --- | --- | --- |
| Submit entry | The host writes the receipt, then sends one `session/prompt` with the request text | delivered | `Host.runRequest` |
| Acceptance evidence | None native: `session/prompt` returns only at the end of the turn | submitted | ACP `/protocol/prompt-turn` |
| Native run identity | `unavailable`: ACP returns no run id at prompt time | n/a | ACP `/protocol/prompt-turn` |
| Completion evidence | The `session/prompt` response `stopReason` | completed | ACP `/protocol/prompt-turn`; `requestOutcome` |
| Exact cancellation gate | The adapter writes `cancels/<ref>.json` (bridge revision 5). The host sends `session/cancel`, which is session-wide, only after checking that the ref is its prompt in flight; it is the agent's only client and keeps one prompt in flight, so the cancel stops that request alone. A ref that has not run is refused `cancelled` | completed (`stopReason: cancelled`) | ACP `/protocol/prompt-turn`; `Host.prompt`, `Attachment.CancelExact` |
| Steer | `unavailable` | n/a | - |
| Approvals | `session/request_permission` becomes a request file with the options the agent offered; Buzz shows them and the owner's answer picks one. Not live-verified against a real harness | approvals: any offered option | ACP `/protocol/tool-calls`; `Host.askOwner` |
| Native session identity | The ACP `sessionId`, published as `session_id` in `bridge.liveness` | delivered | `Host.writeLiveness` |
| Session-switch epoch triggers | A host start mints a new `session_generation` | delivered | `Host.startBridge` |
| Local draft access (must not submit) | n/a: the host has no editor | n/a | - |

### 3.5 agy

`amq-remote` has no agy session adapter. Its only agy seam is the owner-input
plugin in `internal/remote/agy`.

| Row | Mechanism | Evidence class | Citation |
| --- | --- | --- | --- |
| Owner terminal input | The user-level Agent Plugin `~/.gemini/config/plugins/amq-owner` registers a `UserPromptSubmit` command hook in `hooks.json`. AMQ reads `session_id` (the conversation), `prompt` and `hook_event_name` from its stdin. `[live]` on agy 1.6.3 with Google Cloud sign-in: agy loads the plugin and runs the hook as a direct child of the seat's process, and it does not show the hook's stderr when the hook exits 0. **Unverified:** a saved typed prompt from a real agy session | observed (hook run only) | `ParsePromptInput`; [Owner instruction evidence](owner-instructions.md) |

### 3.6 Wake compatibility

#### Claude Code wake seams

These wake-specific pins supplement the session adapter register above.
Operational marker and fail-closed rules remain in [Wake operations](wake-operations.md).

| Surface | Supported releases and evidence | AMQ use |
| --- | --- | --- |
| Co-op wait hook | Desktop-app sessions: `2.1.321` and later. Opted-in terminal sessions: `2.1.330` and later. Live proof covers macOS; terminal behavior on Linux and earlier versions is unverified. The desktop wait hook supports the chat on the supported releases. | The hook is the doorbell of a joined session with no typed wake. `claude -p` runs no waiter. |
| Native wake socket | Fresh managed launches on macOS: `2.1.311` and later. | The opt-in `claude-native` injector uses the same session record and native dialog hooks; it never reads native auth keys. |
| Wake dialog hook event coverage | The installer runs bounded `claude --version` from `PATH`. It installs `PostToolUseFailure` on `2.1.119` and later; before `2.1.101`, an unknown hook event made Claude ignore the settings file. It installs `SubagentStop` on `2.0.42` and later, the first release whose input names `agent_id`, per the Claude Code changelog. | An unreadable version omits these optional events. Doctor reports missing entries only for supported releases. |

#### Claude identity compatibility

`amq coop join` for a Claude desktop chat has observed its chat id preserved
across `/clear` in the desktop app. The rest of that handle-continuity path, on
Claude Code 2.1.321 outside the app, is not live proof of the desktop app's
whole chain. A chat bound by AMQ 0.141.0 has no handle after an upgrade because
that release bound the Claude session id; join again. `claude -p` runs no
waiter, so its doorbell requires the normal wake or a manual drain.

#### Codex wake wait-hook support

The co-op wait hook needs Codex 0.148 or newer. An older Codex skips an async
hook with a warning. These hooks require owner approval and a chat opened
after that approval; they are unrelated to the remote `turn/start` admission
rows above.

#### Codex wake launch compatibility

The wake launch adapter rules out startup screens instead of allowing a raw
doorbell to accept them. Each unknown or unproven condition creates a
`Startup` marker, released only by the matching launch's dialog hook; its
operational invariants are in [Wake operations](wake-operations.md#startup-prompts).

| Surface | Evidence and supported releases | Wake launch contract |
| --- | --- | --- |
| Update prompt cache | From `0.145.0`, `$CODEX_HOME/version.json`, checked less than 19 hours ago, whose `latest_version` is not newer than installed, or is the dismissed version, rules out the screen. | Before hook review, only this cache proof rules out the screen. Missing or unreadable cache gets the marker. |
| Update prompt probe | `config/read` for the launch directory returns effective `check_for_update_on_startup` exactly `false`; `configRequirements/read` returns no requirements, or no `checkForUpdateOnStartup` true. The probe runs for versions below `0.145.0` or `0.164.0` and later, and for unparseable versions. | An absent or true value, error, timeout or unreadable reply gets the marker. Coop exec does not edit `config.toml`. Daemon and own-app-server probe contexts use their actual configuration layers. |
| Native hook review | `0.164.0` and later reviews new or changed hooks after directory trust, recording `hooks.state` separately from `[projects]`. Unknown and newer releases fail closed. | `hooks/list`, asked on the backend the TUI uses, lists every hook trusted or managed, or none. Managed seats use their daemon; other seats use a stdio `codex app-server` with their home, directory and full `-c`, `--enable`, `--disable` sequence. A `--profile` seat cannot prove it. |
| Directory identity for probes | The physical working directory with symlinks resolved; a `-C` directory is resolved against it to its real path unless below a non-top-level symlink, which keeps its spelling. | A timeout (5 seconds), unreadable reply, untrusted/modified/missing/unknown hook state, unresolvable directory or unknown backend keeps the marker. The output stays out of AMQ diagnostics. |
| Resume/fork directory | At `rust-v0.164.0`, `tui/src/session_resume.rs:35-43,84-141`: a `tui.resume_cwd` unset mode can ask when thread and launch directories differ. `-C`/`--cd` selects current. `tui/src/daemon_startup.rs:89-113`: any other `-c` takes a recorded daemon TUI off the daemon. | `config/read` includes the full launch option sequence and merges system, user and trusted-project layers. A proven unset mode becomes `-c tui.resume_cwd="current"` for an own-app-server seat, or `-C <launch directory>` for a daemon seat. `session`, unreadable mode, `--profile` and unclassifiable arguments keep the marker. |
| Non-TTY TUI | At `rust-v0.164.0`, `cli/src/main.rs`: with `TERM=dumb`, prompt-free modes are `exec`, `e`, `review`, `login`, `logout`, `mcp`, `plugin`, `app-server`, `remote-control`, `app`, `completion`, `update`, `doctor`, `sandbox`, `debug`, `execpolicy`, `apply`, `a`, `queue`, `archive`, `delete`, `unarchive`, `migrate-rollouts`, `migrate-nfs-db`, `responses-api-proxy`, `stdio-to-uds`, `exec-server`, `features`, `tcp-tunnel`. Help and version also run; only the bare TUI, `agents`, `resume` and `fork` reach the interactive TUI, while `cloud` runs its own. | An interactive TUI prompt in this environment gets a usage refusal; it never receives a doorbell. Unclassified `-i`/`--image` also refuses. |

A `codex app-server` refuses `--profile`; `-c profile=<name>` selects a legacy
`[profiles]` table, not the profile file of `--profile`. No hook trust record
can release a Codex startup marker, because it is shared between terminals.

## 4. Measured adapter constraints

These observations constrain the adapters and remain part of the compatibility
contract:

- **Busy admission:** The v1 endpoint accepts `busy=reject` and `deliver=turn`. It
  refuses `busy=queue` and `deliver=steer` before a durable write. At the adapter
  boundary, check that the thread is idle before `turn/start` and confirm the
  matching `userMessage`. A busy thread can return an existing `turnId` while
  discarding the new input. (`Attachment.Submit` and `Attachment.confirmRun`.)
- **Codex transport and fanout:** the Unix socket is a WebSocket control
  socket; only `--stdio`/`stdio://` uses plain framing. Observed on codex-cli
  0.160: `codex app-server daemon start` makes the default control socket
  `~/.codex/app-server-control/app-server-control.sock` a symlink to the
  daemon's socket at `/private/tmp/codex-daemon-<uid>/<hash>`. Discovery
  follows that symlink only to a socket the current user owns and keeps the
  symlink path in the attach config. Re-check this layout after a Codex
  upgrade. `[live]` Server notifications and non-owning `turn/interrupt` fan
  out to connected clients. Approval-request fanout is source-read at
  `rust-v0.156.1`, not observed live (§5).
  (`DefaultControlSocket`, `checkControlSocket` in `internal/remote/codex`)
- **Codex approvals reviewer:** observed on codex-cli 0.160, a thread's
  `approvalsReviewer` (`user`, `auto_review`, or the legacy
  `guardian_subagent`) comes from `approvals_reviewer` in
  `~/.codex/config.toml` when the thread starts. An automatic reviewer
  answers approval requests itself, so few or none reach a remote client.
  `thread/resume` returns the thread's reviewer and
  `thread/settings/updated` reports a change; the adapter publishes an
  automatic one as the session's `approval_reviewer`, and doctor reports
  it. A `-c approvals_reviewer=user` on a resumed
  TUI does not change the reviewer of turns submitted remotely; a thread
  started with it does. An `approvalsReviewer` override on `turn/start`
  applies to that turn and every later one, the terminal's included, so the
  adapter never sends one.
  (`[live]`; schema; `Attach`, `autoReviewer`)
- **Claude Code delivery:** a message delivered to a busy session is read at
  a tool boundary and does not interrupt a running tool; an idle session
  starts a new turn. No documented user-level interrupt exists over the
  messaging socket, so delivery is not steering or exact cancellation.
  (Capture §5)

## 5. Capability projection per harness (schema `amq.remote.session/1`)

Fields: `inspect`, `submit`, `cancel_request`, `answer_question`,
`approve_tool`, `steer`, `terminal`. Each non-true value has a reason in the
seam rows above. The runtime schema uses Boolean negotiated capabilities,
with `terminal` as its fixed v1 `unavailable` enum. `unverified` is a
documentary evidence label and is not a schema value; `unavailable` is a
valid value for the runtime `terminal` enum.

| Harness | inspect | submit | cancel_request | answer_question | approve_tool | steer | terminal |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Codex | true | true | true | false | opt-in | false | unavailable |
| pi | true | true | bridge revision 5 | false | bridge revision 4 | false | unavailable |
| ACP host | true | true | true | false | reject only | false | unavailable |
| Claude Code | true | submitted | false | false | opt-in, reject only | false | unavailable |
| AMQ mailbox | true | submitted | true | false | false | false | unavailable |

The v1 endpoint masks `steer` to false, even where an attachment declares it
(`Endpoint.sessionProjection` in `internal/remote/core`). Claude Code
`submit` is graded **submitted**: after a socket send, the target's
transcript gains the `type: "user"` JSONL entry carrying the exact envelope
(preceded by a `queue-operation` entry). The harness accepted the payload,
but the channel has no admission receipt and no run identity, so a submit
never reaches `admitted`. The void-returning `sendUserMessage` seam is pi's,
not Claude Code's.

Reasons for every `false` (source: as cited per row in §3):

- `codex.approve_tool`: source-read at `rust-v0.156.1`: the app-server sends
  each approval request to every client on the thread, applies the first
  response, drops later ones with only a log line, and then sends
  `serverRequest/resolved` to every client
  (`codex-rs/app-server/src/outgoing_message.rs:330-495`,
  `thread_lifecycle.rs:864-885`). The adapter shows every approval and
  question of the thread in Buzz, whether the turn started in Buzz or in the
  Codex TUI, and clears one on `serverRequest/resolved` or when its turn
  completes, so a late answer is refused. Not live-verified against a running
  Codex terminal.
- `codex.daemon_pins`: `[live]` 0.167.0 CLI with 0.169.0 daemon:
  `sandbox`, `approvalPolicy`, `approvalsReviewer` and
  `config.model_reasoning_effort` given in `thread/start` or `thread/resume`
  hold after the terminal attaches, after a turn and after a cold resume;
  `sandbox_workspace_write.*` follows the daemon's configuration; the
  terminal refuses permission options on a daemon resume.
- `codex.answer_question`: user-input requests are not projected.
- `codex.terminal`: the app-server protocol has no PTY concept.
- `pi.cancel_request` follows the live bridge revision. See the exact cancellation
  row in section 3.2 and the capability returned by `amq-remote inspect`.
- `pi.approve_tool`: pi has no extension API that answers a prompt from
  outside, so Buzz shows the prompt and the owner answers in the terminal.
- `pi.answer_question`: the bridge has no external decision seam for the
  in-process `ctx.ui.select` await (source: §3.2 "Approvals/questions").
- `pi.terminal`: no terminal binding is part of this adapter contract.
- `acp.approve_tool`: the host writes a request file for each permission
  request, with the options the agent offered.
- `acp.answer_question`: ACP has no question seam the host serves.
- `acp.terminal`: no terminal binding is part of this adapter contract.
- `claude_code.cancel_request`: no user-level interrupt exists at all
  (§3.3 "Exact cancellation gate").
- `claude_code.approve_tool`: the `PermissionRequest` hook shows every
  dialog of the session in the session's own Buzz channel, and the owner's
  answer decides it (first answer wins). Not live-verified through Buzz.
- Discovery (`up --discover`) lists a live pi chat under the root as
  target `pi:<handle>` with its manifest entry, from the handle's
  `bridge.liveness`, and prints the chat's pi `session_id` as
  `native_session_id=` when the bridge publishes one. `attach --self`
  matches the liveness `pid` against its own process ancestry to find the
  chat it runs in, refuses when two chats report the same pid, and pins that
  chat's `session_id`.
- `claude_code.answer_question`: `[live]` on 2.1.325, `AskUserQuestion`
  raises `PermissionRequest`; a decision with `updatedInput` (the input plus
  `answers`) answers one single-select question. Other questions and
  `ExitPlanMode` are shown without options.
- `claude_code.steer`: "arrives between tool calls" is delivery timing, not
  steering semantics; nothing mid-turn exists beyond that (§3.3 "Steer").
- `claude_code.terminal`: `claude attach` works only on `--bg` sessions,
  which is a different kind of session than the one the user is typing into;
  no PTY or tmux binding is part of this feature.
- `mailbox.submit` is graded **submitted**: the message is in the handle's
  inbox, and nothing proves the handle read it. Its reply to the message is
  the result. Requests to one handle do not wait for each other.
- `mailbox.cancel_request` cannot unsend a delivered message: after delivery
  a cancel ends the request as delivered and no longer waited for. Before
  delivery it keeps the message from being written.
- `mailbox.approve_tool` and `mailbox.answer_question`: a mailbox has no
  interaction seam, so the asking agent cannot answer its own question
  through the share.
- `mailbox.terminal`: a mailbox has no terminal.
