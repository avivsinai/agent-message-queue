# amq-acp

`amq-acp` is an ACP v2 agent over stdio. It queues a prompt to an AMQ
mailbox on a durable cockpit thread and holds the turn open until a reply
arrives. Remote mode sends the prompt to a named `amq-remote` target.
[`amq-acp host`](#host-mode) runs an ACP agent as an AMQ participant.

It runs no model, executes no tools, and reads no files on behalf of a
client. `amq` itself gains no protocol server or listening socket.

## What it speaks

ACP **version 2**. `initialize` answers `protocolVersion: 2`.

| Method | Behavior |
| --- | --- |
| `initialize` | Answers `protocolVersion: 2`. Unknown top-level params are rejected. |
| `session/new` | Returns a `sessionId` and the durable thread. |
| `session/set_model` | Accepts the sole advertised model: `amq:<recipient>` or `amq-remote:<target>`. |
| `session/prompt` | Queues a prompt on the cockpit thread and holds it open for a bounded reply. |
| `_session/steering` | Mailbox mode only: delivers steering as untrusted task guidance, urgent during a turn and normal while idle (returns `-32601` in remote mode). |
| `session/cancel` | Ends the in-flight turn. The queued prompt is not retracted. |

Everything else returns JSON-RPC `-32601`. There is no `session/load`,
`fs/*`, `terminal/*`, or tool calling. A prompt carries text or resource
links only; image, audio and embedded resources are refused.

## Turn semantics

- Only a reply from the configured peer, in the prompt's thread, created
  after the prompt, whose refs name it, answers the turn.
- The peer check is not authentication; agents of the same user share the
  queue root and can write replies.
- A turn settles once: the first of reply, cancel, stream close and
  timeout decides it. A cancelled prompt's queued message is not retracted.
- The reply wait bounds at `AMQ_ACP_TURN_TIMEOUT`; expiry returns
  `stopReason: "refusal"` with `_meta.amq.state: "no_reply"` and reason
  `"reply_timeout"`, never a success.
- The channel-to-thread map persists in `AMQ_ACP_STATE_DIR` (default
  `AM_ROOT/meta/acp`), so the server resumes its thread after a restart.
- While a turn is open, the server sends `agent_thought_chunk` and
  `agent_message_chunk` notifications. Closing stdio ends turns with
  reason `"client_disconnected"`.

## Configuration

| Variable | Meaning |
| --- | --- |
| `AM_ROOT` | Absolute queue root. |
| `AM_ME` | Sender handle (required unless `AMQ_ACP_REMOTE_TARGET` is set). |
| `AMQ_ACP_TO` | Recipient handle for every prompt (required unless `AMQ_ACP_REMOTE_TARGET` is set; cannot be combined with it). |
| `AMQ_ACP_REMOTE_TARGET` | Submit each prompt to an `amq-remote` target. |
| `AMQ_ACP_REMOTE_NATIVE_SESSION` | Native session shared by the owner. |
| `AM_BASE_ROOT` | Pinned base root. |
| `AM_SESSION` | Pinned session name. |
| `AM_ROOT_ID`, `AM_BASE_ROOT_ID` | Identity tokens authenticating those roots. |
| `AMQ_ACP_STATE_DIR` | Durable thread state (default `AM_ROOT/meta/acp`). |
| `AMQ_ACP_TURN_TIMEOUT` | Reply wait (default `10m`). |
| `AMQ_ACP_POLL_INTERVAL` | Reply poll interval (default `100ms`). |
| `AMQ_ACP_HEARTBEAT_INTERVAL` | Session heartbeat interval (default `15s`). |

A prompt must not gain identity from its text. Set these variables in the
server process's environment. Configuration is fail-closed: a missing or
relative root, an unauthenticated pin, or a root that contradicts its
session pin refuses with exit code 5 before a message is written.

`~/.amq/acp.settings` overrides the durations at the next prompt. Its
JSON keys are `turn_timeout`, `poll_interval` and `heartbeat_interval`;
values are positive Go durations. Invalid JSON, unknown keys or
non-positive durations keep the last good values. A startup value remains
until the next prompt.

```sh
# Replace the placeholder root with the absolute queue root on this machine.
AM_ROOT=/absolute/path/to/.agent-mail/collab AM_ME=cursor AMQ_ACP_TO=codex amq-acp
```

`brew install avivsinai/tap/amq` puts `amq-acp` on `PATH`. Direct installs
use the `amq-acp_*_{linux,darwin}_{amd64,arm64}.tar.gz` release asset; see
[INSTALL.md](../../INSTALL.md).

## Remote mode

Set `AMQ_ACP_REMOTE_TARGET` to the bare target name. The advertised
model and the value `session/set_model` accepts are `amq-remote:<target>`;
the bridge supplies that prefix. A remote session connects through the local `amq-remote` endpoint at
`AM_ROOT/extensions/remote/endpoint.sock` to the target's pinned native
session. A `session/prompt` posts into that session. The endpoint's
session id must match `AMQ_ACP_REMOTE_NATIVE_SESSION`.

A `session/cancel` attempts to cancel the remote prompt. A prompt records
its delivery but not that the remote agent has acted.

## Host mode

`amq-acp host` runs an ACP agent as the mailbox participant whose handle
is `AM_ME`. Only a `question`, `review_request`, `todo`, `brainstorm`, or
message with no kind runs a turn. The host consumes other messages without
running one; for example, a `status` runs no turn. It answers each turn on
the original message's thread.

```sh
AM_ROOT=/absolute/path/to/.agent-mail/collab AM_ME=assistant \
  amq-acp host -- my-agent-command
```

The host runs one mailbox turn at a time. A steering message can arrive
while a turn is open with the `buzz-steer` label; it becomes the next
prompt after that turn ends. Host mode inherits the queue root's access
control: any writer on it can post to the mailbox. The agent executed by
`--` is not an access boundary.

Host mode speaks ACP version 1 to the spawned agent (use `--protocol
agy-stream` for `agy` stream-json mode) and reloads `turn_timeout`
(default `30m`) and `permission_policy` (`"deny"`, the default, or
`"allow_once"`) from `<root>/agents/<me>/extensions/acp-host/settings.json`
before each turn. Committed repo declarations cannot set this file, but any
local process running as this user with access to the seat's mailbox folder
can change it. With ACP, `"allow_once"` applies only when no Buzz binding
can serve the host or its dialog waits five minutes without an owner answer:
that silence selects the agent's first `allow_once` option (never
`allow_always`) and logs an audit line naming the seat, session, tool call,
and option. An owner's explicit denial or cancellation is never overridden.
When no readable binding serves the seat, unreadable binding evidence refuses
the call. An unreadable dialog, a dialog that cannot open, an unknown answer
option, and an answer whose resolution cannot be recorded also refuse the call.
An invalid `settings.json` keeps the last good `turn_timeout` and resets
`permission_policy` to `"deny"`.

`--protocol agy-stream` reads the same file for `turn_timeout` but ignores
`permission_policy`; configuring `"allow_once"` logs one line saying it has
no effect. Only agy's own arguments and settings grant its tool calls. The
agent starts in the launch directory by default; `--cwd` selects its working
directory, and `--check` runs the handshake only, prints the result as JSON,
and exits 0 or 6.

### OpenCode seats (`adapter: "opencode"`)

`amq setup` and `amq launch` support OpenCode as a first-class ACP adapter
(`adapter: "opencode"`, `resume_policy: "fresh"`), planning
`amq-acp host -- <command>` while keeping wake disabled (the host consumes
its own inbox).

- **Default command**: `amq setup` and `amq launch seat add` write
  `["opencode", "acp"]`. A configured command must include `acp` after the
  executable; AMQ refuses a missing subcommand and never rewrites the user's argv.
- **Wrapper preservation**: when OpenCode runs behind a host wrapper
  (for example `["opencode-wrapper", "acp"]` or `["agent-wrapper", "opencode", "acp"]`),
  configure the wrapper argv prefix directly in `command`. Launch preserves it
  byte-for-byte without requiring standalone `opencode` on `PATH`.
- **Pre-trust boundary**: launch validates both executables against the project
  and runs only `amq-acp --version`; the ACP handshake runs inside `amq-acp
  host` after trust. `amq setup` runs `<opencode> --version` for its default
  invocation after containment validation, with no ACP handshake.
- **Worktree & permission isolation**: each seat stores its own ACP session
  record under `<root>/agents/<me>/extensions/acp-host/session.json` bound
  to `(agent, cwd)`, and routes `session/request_permission` dialogs through
  its own mailbox binding. For autonomous isolated-worktree runs where no
  Buzz operator approves each tool call, configure OpenCode's own local
  permission policy outside committed launch declarations (for example via
  the host wrapper's `OPENCODE_CONFIG_CONTENT`); committed repo config
  never carries `--always-approve`.
