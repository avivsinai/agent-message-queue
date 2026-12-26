# pi bridge protocol (`amq:pi-bridge:v1`)

The pi bridge protocol lets `amq-remote` reach a live
[pi](https://github.com/earendil-works/pi) coding-agent session. Two parties
share one directory:

- the **adapter**: the `amq-remote` attachment for target kind `pi`;
- the **extension**: a pi extension that runs inside the pi process, such as
  [`integrations/pi/amq-bridge.ts`](../integrations/pi/amq-bridge.ts).

They never talk directly. Every fact crosses the filesystem as a complete,
atomically published file or as an fsynced line; the activity stream, which
is evidence of nothing, is appended without fsync. Anyone can implement either
side from this document.

## Identity and layout

The extension takes its identity from the AMQ participation contract: `AM_ROOT`
(the queue root) and `AM_ME` (the handle, `[a-z0-9_-]+`, not starting with
`-`). pi runs under `amq coop exec`, which sets both. Without them the
extension stays inactive. A host application that embeds the extension may
supply the root and handle itself (see [Embedding](#embedding)). The adapter
takes the handle from its manifest entry and never from its own environment.
A manifest entry with `root` names the session's AMQ root when that is
another root than the endpoint's.

```text
<AM_ROOT>/agents/<handle>/extensions/pi-bridge/
  requests/<ref>.json    adapter -> extension: one request per ref
  receipts/<ref>.json    extension -> adapter: admission proof
  events/<ref>.jsonl     extension -> adapter: lifecycle and terminal evidence
  cancels/<ref>.json     adapter -> extension: cancel of one request (revision 5)
  activity/<session_id>.jsonl  extension -> adapter: whole-session activity
  bridge.liveness        extension -> adapter: heartbeat
  granted-guard.<pid>.json  extension only: the guard of one pi process (revision 6)
```

Directories are mode 0700 and files are mode 0600.

`<ref>` is the request reference: `amqr1_` followed by lowercase base32 without
padding (`^amqr1_[a-z2-7]{16,472}$`). It encodes the request key and is already
a safe file name, so the file name is the ref. A reader derives the ref from
the file name and ignores every name that does not match, including the
adapter's temporary files.

## Ownership

The adapter writes only `requests/` and `cancels/`. The extension writes only
`receipts/`, `events/`, `activity/`, `bridge.liveness`, and the guard file of
its own pi process, `granted-guard.<pid>.json`, which no other party reads.
Neither side deletes or rewrites a file the other side owns. The extension
never deletes or rewrites a request; the adapter never deletes a request it
published. Cleanup of old files is an explicit operator action outside this
protocol.

One extension instance serves a mailbox, and `bridge.liveness` is the only
record of which one. Its owner is the generation it names while it is
younger than `OWNER_STALE_MS` (60 seconds, 30 heartbeats) and has
`live: true`. A starting instance that finds such a record for another
generation does not serve and tells the owner once in pi; a second pi started
with the same `AM_ROOT` and `AM_ME`, for example from a pi tool, never touches
the first bridge's requests or liveness. When two instances start at once,
the last liveness write wins: an instance that reads another generation in
liveness stops at once and tells its pi once that it no longer serves Buzz
requests.

An instance that does not serve, whether it was held off at start or
displaced, checks liveness every heartbeat and takes the mailbox by writing
liveness, as at start, telling its pi that it now serves Buzz requests. A
record that is absent or not live is taken at the next heartbeat; a clean
exit writes `live: false`. A `live: true` record is taken only after two of
these heartbeats, at least a heartbeat apart, saw it older than
`OWNER_STALE_MS` and unchanged, so an owner that resumes from sleep refreshes
it first. A stalled owner keeps the mailbox until then. A record that an
earlier image of the same process wrote has no owner left: it is taken at the
next heartbeat, without a notice (see [Restart in place](#restart-in-place)).
Only the owner writes liveness, including `live: false` on shutdown. Only the
owner opens the wake dialog marker or a Buzz dialog for the mailbox. The
marker and the dialogs follow the questions that are open on pi's screen, not
the chat: a question that an extension asks after its chat ended holds the
doorbell of the next chat until it is answered. A prompt whose start pi reports
only after its chat ended counts the same way; if pi already took it off the
screen, the hold stays until the next change of the chat, or until the wake
reads the marker as closed 10 minutes after the last change of a question,
because each change writes the marker again. A pi closes a marker or dialog
it opened itself when the question ends, when pi takes the question off the
screen with its chat, and when pi quits, even after it stopped serving; only
the owner closes a marker it did not open. A signal that ends pi while it still
asks the trust question, or `SIGKILL` during any question, leaves the marker,
which holds the doorbell until the next pi serves the mailbox, or until the
wake reads the marker as closed after 10 minutes.

## Protocol string

Every receipt, event line, and liveness record carries
`"protocol": "amq:pi-bridge:v1"`. A reader refuses a record with a different
non-empty protocol string instead of guessing its meaning:

- a liveness record without this protocol string, or with another one, reads
  as "no live bridge";
- a foreign receipt is an error for that ref, never admission evidence;
- one foreign event line refuses the whole event stream for that ref. The
  refusal holds until a present stream validates as v1 end to end; an absent
  stream does not lift it.

## `requests/<ref>.json`

```json
{
  "ref": "amqr1_...",
  "text": "summarize the diff",
  "deliver_as": "followUp",
  "not_after": "2026-01-01T00:00:00.123456789Z",
  "epoch_hint": "3f0c...",
  "created_at": "2026-01-01T00:00:00Z",
  "bridge_revision": 3
}
```

| Field | Meaning |
| --- | --- |
| `ref` | Equal to the file name without `.json`. |
| `text` | The user message to submit, verbatim. |
| `deliver_as` | Always `followUp` in v1. |
| `not_after` | RFC 3339 deadline. The extension does not deliver after it. |
| `epoch_hint` | The session generation observed by the caller. Always set. |
| `created_at` | RFC 3339 publication time; informational. |
| `bridge_revision` | The bridge revision the adapter requires. Always set. |
| `origin` | Optional: where the task came from, `{"carrier": "link", "name": "example"}`. `name` is the carrier's own name for the source that sent the task (for a link, the link's name in the AMQ manifest); `carrier` is the AMQ carrier that received it. Both are non-empty, and `name` is at most 64 bytes. The adapter writes `origin` only when both hold, and otherwise leaves the whole object out, so a local, mailbox or Buzz request has none. The extension may show "from <name>"; it is display text, never authority. |
| `event` | Optional: `nostr:<eventID>`, where `<eventID>` is the lowercase hex id of the owner's Buzz event that caused the request. The adapter writes it only for a request from the Buzz carrier, and the value is the same as the `nostr:<eventID>` label on a Buzz DM's AMQ prompt. See [The Buzz event](#the-buzz-event). |
| `granted` | Optional, from revision 6: `true` for a task that a link sent under a session grant, with no signature of its own. The adapter writes it only to a bridge that publishes `gate`, with `bridge_revision` 6, and leaves it out of every other request. See [Bridge revision 6](#bridge-revision-6-the-guard-of-granted-tasks). |

The adapter publishes create-new: it writes and fsyncs a temporary file in
`requests/`, hard-links it onto `<ref>.json`, removes the temporary name, and
fsyncs the directory. An existing `<ref>.json` means the ref was already
published; the adapter never overwrites it and never re-sends a ref.

Before a fresh publication the adapter checks liveness and writes nothing when
a check fails:

- no live bridge, or a live record with no valid `session_generation`:
  `attachment_lost`;
- a live record below the minimum bridge revision: `unsupported` (see
  [Bridge revision](#bridge-revision));
- on first contact, a live generation other than the one the caller's epoch
  names: `stale_epoch`.

### The Buzz event

A request's `event` names the owner's Buzz DM that caused it. The adapter
writes it only for the Buzz carrier, with the value `nostr:<eventID>`. It is
a pointer, not proof. The adapter never holds the signed event, and any local
process that can write `requests/` can write any value. The adapter never
adds the id to `text`, and an extension keeps it out of the model's context,
so a model cannot forge it as routing. An extension that ignores the field
works as before, and a record without it is valid.

A layer that must know the owner wrote the request fetches that event from
the relay and checks it itself. AMQ verifies nothing for the layer.

## `receipts/<ref>.json`

```json
{
  "protocol": "amq:pi-bridge:v1",
  "ref": "amqr1_...",
  "session_generation": "3f0c...",
  "delivered_at": "2026-01-01T00:00:00.500Z",
  "pid": 4242
}
```

The receipt is durable evidence of admission for this ref before a terminal
outcome exists. A retained `completed`, `failed` or `cancelled` event for a
tracked run also proves it ran. Use the
[recovery table](#adapter-recovery-and-evidence) for refusals and uncertain
outcomes. The extension writes the receipt create-new (temporary file, hard link,
directory fsync) immediately before it hands the
text to pi, in the same synchronous step. A link that fails because the
receipt exists means another bridge process claimed the ref; the extension
then does not deliver. This ordering makes delivery at-most-once.

`session_generation` is the generation live when the request was delivered.
`pid` is the pi process.

## `events/<ref>.jsonl`

One JSON object per line, appended and fsynced line by line:

```json
{"protocol":"amq:pi-bridge:v1","ref":"amqr1_...","event":"started","at":"..."}
{"protocol":"amq:pi-bridge:v1","ref":"amqr1_...","event":"completed","text":"two files changed","at":"..."}
```

| `event` | Fields | Adapter state |
| --- | --- | --- |
| `started` | - | running |
| `completed` | `text`: the final assistant text | completed, with the text as the result |
| `failed` | `error` | failed |
| `cancelled` | - | cancelled |
| `refused` | `reason`, optional `error` | rejected with a typed code |
| `uncertain` | `error` | uncertain: the extension stopped tracking the ref without a native outcome |

`refused` reasons map to typed codes:

| `reason` | Code |
| --- | --- |
| `expired` | `expired` |
| `generation` | `stale_epoch` |
| `busy` | `busy` |
| `revision` | `unsupported` |
| `cancelled` | `cancelled_before_admission` (revision 5) |
| anything else (for example `invalid`, `unsupported`) | `native_error` |

The first terminal event (`completed`, `failed`, `cancelled`, `refused`,
`uncertain`) is final for the ref; later lines are not evidence. Unknown event
types are ignored. A line whose `ref` names another request is ignored. A line
that does not parse is skipped. `text` and `error` are at most 256 KiB, cut on
a UTF-8 boundary.

The extension is the single writer of a ref's stream. Before every append it
checks the last byte of the file: a trailing fragment without a newline (a
crash or a failed write mid-append) is closed with a newline first, so the
fragment stays one skipped line and the new line always parses. The extension
never truncates or rewrites the stream. An append counts only after the line
is written in full and fsynced. A terminal outcome that fails to append is kept
in memory and appended again on later polls, so a skipped fragment is never
the only terminal evidence while the extension runs.

A missing events file means "no events yet", never an error. The adapter
reads only the current file, so rotating or truncating it loses history but
never fabricates a state.

## `activity/<session_id>.jsonl`

The extension records the whole pi session, not only remote requests, for the
relay's read-only session panel and the session mirror. `<session_id>` is pi's
own session id. The extension creates the file at its first record. One JSON
object per line: `protocol`, `seq`, `at`, `session` (the same session id),
`turn`, `kind`, and optional `run`, `id`, `text`, `tool`, `status`. `kind` is
`turn_start`, `turn_end`, `user`, `assistant`, `tool_start`, `tool_end`,
`run_start`, or `settled`. Messages are whole, never deltas. `text` is at most
48000 bytes; a longer tool result is cut and ends with `[truncated]`. Readers
skip a kind they do not know.

Activity version 2 adds runs. A run is one prompt: pi's `turn_start` and
`turn_end` mark one model round each, and `agent_end` can repeat inside one
prompt when pi retries; `agent_settled` comes once, when nothing more will
run.

- The first `agent_start` after a settle opens a run. Its id is
  `<first 8 characters of the session generation>-r<n>`, and every record
  from then until the run's `settled` record, inclusive, carries it as `run`.
  `agent_start` inside an open run opens nothing.
- A bridge that takes the mailbox during a run opens that run at once, with its
  own generation in the id. The records before the takeover, such as the run's
  first `user` record, are missing.
- `run_start` is written when the run opens.
- `settled` is written at `agent_settled`. Its `status` is `aborted` when the
  event reports an abort, else the outcome of the run's last
  `agent_before_settle` (`completed`, `aborted`, or `error`), else `error`.
- The `user` record of a request's own user message carries the request's
  `ref` as `id`.
- Past 4 MiB, the extension writes `run_start` after it replaces the file
  (a temporary file plus rename) with the records of the run before it, so a
  reader that has not read that run's `settled` record still finds it. A run
  never spans this replacement; past 16 MiB the extension truncates the file
  at any record.

The adapter tails the file from its end when it starts observing, reads it
only as a regular file in a plain `activity/` directory (never through a
symlink), skips lines that do not parse, carry another protocol, or name
another session, and never writes it. A bridge
without this file simply exports no activity. The stream is evidence of
nothing: it never decides a request outcome. The extension appends it without
fsync from an in-memory queue, so a crash can lose its last records, and
power loss can also lose the whole file just after a trim, which renames a new
copy into place without fsync. On `session_shutdown` pi waits at most one
second for queued records; the extension then drops the records still queued
and changes the file no more.

## `bridge.liveness`

```json
{
  "protocol": "amq:pi-bridge:v1",
  "live": true,
  "at": "2026-01-01T00:00:00.000Z",
  "pid": 4242,
  "surface": "tui",
  "session_generation": "3f0c...",
  "bridge_revision": 9,
  "doorbell": true,
  "gate": true,
  "session_id": "0199c0de-0000-7000-8000-000000000000",
  "session_file": "/path/to/sessions/2026-01-01T00-00-00Z_0199c0de-0000-7000-8000-000000000000.jsonl",
  "activity": 2
}
```

The extension replaces the whole file (temporary file plus rename) every 2
seconds. Freshness is the file's modification time: a record older than 5
seconds is stale. The extension does not fsync the record, so after power loss
it can be empty or torn. A record that does not parse and is younger than
`OWNER_STALE_MS` may be a live bridge's, so the wake holds the seat's typed
doorbells (`branch=bridge_unreadable`). One older than `OWNER_STALE_MS` reads as
absent, as a stale record that parses reads as not live, and a restarted pi
bridge takes it over about two heartbeats later. The record is live only when it
is fresh, parses, carries this protocol, and has `live: true` and `pid > 0`. `session_generation` is the
current generation; the adapter addresses first-contact requests to it. Only the
owner (see [Ownership](#ownership)) writes the record; the adapter's 5-second
staleness says whether the bridge is reachable now, not who owns the mailbox. On shutdown it writes
`live: false`, so the adapter sees the bridge offline at once; only a
[restart in place](#restart-in-place) leaves the record live.
`surface` is the pi run mode (`tui`, `rpc`, `json`, or `print`).
`bridge_revision` is the extension's implementation revision. An extension
may also publish `upgrade`, its own remedy for an owner whose bridge is too
old (for example the command that updates the pi build that ships it). The
adapter shows it, bounded, in the refusal instead of this repository's install
line. The record may also carry `session_id` (see
[session identity](#bridge-revision-4-session-identity)); from revision 4 it must.
`activity` is the version of the activity records the extension writes; a
record without it writes version 1, which has no runs. The activity version is
separate from `bridge_revision`, which names the request rules. `gate: true`
(revision 6) says that the extension asks the person at pi's terminal before
a granted task's tool calls; it is absent when the extension cannot (see
[Bridge revision 6](#bridge-revision-6-the-guard-of-granted-tasks)). `doorbell:
true` (revision 7) says that the extension serves the wake doorbell exchange
(below). The wake checks the surface and the live bridge process before it asks
the recorded generation. The extension advertises `doorbell: true` only when
pi has an active model. Session start uses `ctx.model`; `model_select` updates
the record and opens the doorbell. Before that, the bridge does not claim a
request and the live-process wake holds as `bridge_not_ready`, without typing
or recording a presentation, then rechecks after the model becomes ready. `session_file`
(revision 8, optional) is the absolute path pi's session manager reports for the
current session's `.jsonl`
file, omitted when unavailable (for example an in-memory session); readers
verify the path fail-closed before reading it.


Revision 12 publishes `open_prompts`, the number of questions of this mailbox
that are open in the pi process: extension prompts, also those that an
extension asked after its chat ended, and pi's trust question. A question that
two loads of the extension report counts once, with one Buzz dialog. The count
identifies prompt markers for doctor diagnosis, not wake delivery. Revision 13 publishes `prompt_state_dir`, exactly the root's
`extensions/remote` directory, and `prompt_target`, the adapter target. With
`session_generation` and `session_id`, these fields identify the endpoint used
for the opt-in owner-input capture consent channel; they never carry prompt
content.

A revision 9 bridge can also publish `process_start`, the opaque native
start token of its pid. It runs `amq coop parent-start --json` once, without
waiting, when the extension loads. The bridge stops a command that still
runs after one minute, or when pi exits normally. A signal that ends pi in its first
moments, or `SIGKILL` at any time, can leave the command running.
A record written before the command finishes, or after it fails, omits the field,
and the wake then checks only whether the pid is running. The bridge writes the
record again as soon as the command ends. The heartbeat's pid, token when
present, and generation identify one process. Another generation's ask
supplies no identity for that heartbeat.

## Bridge revision

The protocol string names the file formats; `bridge_revision` names the
extension rules the adapter relies on. Revision 3 is the rule set of every
section except [Bridge revision 4](#bridge-revision-4-session-identity),
[Bridge revision 5](#bridge-revision-5-exact-cancel) and
[Bridge revision 6](#bridge-revision-6-the-guard-of-granted-tasks): exact
generation addressing, busy refusal at the admission boundary, request ownership that ends at the next user message and completes
only on a final answer, retained terminal and refusal decisions, and orphan
recovery that retries until it succeeds. The protocol string stays
`amq:pi-bridge:v1`.

Revision 2 is withdrawn: its implementation completed a request with a
tool-use preamble when a user message ended ownership. Adapters and
extensions treat revision 2 like a missing revision.

The fence holds in both directions, and a missing field is revision 0, never
"compatible":

- **Old extension, new adapter.** The adapter sends new requests only to a
  live bridge whose `bridge_revision` is at least 3. Below the minimum,
  `Inspect` advertises no submit and `Submit` refuses `unsupported` with the
  fix: load the extension that the adapter's `amq-remote` carries
  (`pi -e "$(amq-remote pi bridge-path)"`) and reload the pi session.
- **Old adapter, new extension.** Every request carries the
  `bridge_revision` its adapter requires. The extension refuses a request
  without it, or outside the revisions it implements, with a `refused` event
  of reason `revision` and no receipt, on every fresh request and after
  every session switch. A current adapter maps the reason to `unsupported`.
  An adapter that predates the fence cannot: it reports the submission
  uncertain and then `native_error`, with no upgrade text. The extension
  therefore shows a notice in pi, once per extension runtime, that the
  `amq-remote` on the machine is older than the extension and must be
  upgraded and restarted.

A request's `bridge_revision` is the minimum rule set the adapter relies on
for that request. The adapter sends 3 on every request, also to a bridge of a
later revision, except a granted request, which carries 6. A bridge implements every revision from 3 up to the one it
advertises, so a revision-4 bridge accepts a request that carries 3 or 4. It
refuses with reason `revision` only a request with no `bridge_revision`, one
below 3, or one above the revision it advertises.

A rollout installs the extension, reloads every pi session, and restarts
every running `amq-remote` process. The revision gates only new
submissions: the adapter reads receipts and events already on disk from any
revision.

## Bridge revision 4: session identity

Revision 4 is revision 3 plus a required session identity in liveness.
Nothing in revision 3 changes, and the protocol string stays
`amq:pi-bridge:v1`.

A liveness record may carry `session_id`, and a revision-4 record must: pi's
own session id, from
`ctx.sessionManager.getSessionId()`. It stays the same across a reload and a
compaction, and it changes on a new session and on a fork. It matches
`^[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?$`, at most 128 characters. The
adapter reports it as the target's native session id, which a relay share
pins; without a live record carrying a valid `session_id` the adapter reports
none, and a share that needs one is refused. The reference extension in this
repository publishes it.

## Bridge revision 5: exact cancel

Revision 5 is revision 4 plus one seam: the adapter cancels one request it
published, and the extension stops it only if it is that request.

```json
{"protocol":"amq:pi-bridge:v1","ref":"amqr1_...","at":"2026-01-01T00:01:00Z"}
```

The adapter writes `cancels/<ref>.json` create-new, with the same steps as a
request, only while a live bridge advertises revision 5 or later, and never
rewrites it. A cancel already on disk is delivered. The adapter advertises
`cancel_request` only while the live record's `bridge_revision` is 5 or
higher.

The extension applies a cancel file with this `protocol` and `ref`:

- for a request with no receipt and no terminal event: a `refused` event with
  reason `cancelled` and no receipt, so the request never runs;
- for the request in flight: the native cancel of that request, after the
  extension has checked, in the same step, that the ref is the request it is
  running. The outcome is the request's usual terminal event, `cancelled`
  when the cancel took effect;
- for a request that already has a terminal event: nothing.

A cancel never reaches any other request or a local turn.

## Bridge revision 6: the guard of granted tasks

Revision 6 is revision 5 plus the request field `granted`, the liveness field
`gate`, and a guard in the extension. A link can send tasks to a pi session
under a session grant (see
[the link protocol](remote-link-protocol.md#session-grant)); pi has no
approval mode of its own, so the extension asks the person at pi's terminal
before each tool call of such a task.

**The gate.** The extension publishes `gate: true` in liveness only when pi
runs in its terminal UI (`surface` is `tui`) and the extension hands
requests to pi with its own `sendUserMessage`, not through a host's
`deliver` (see [Embedding](#embedding)). The adapter reads the session as
one that asks only while the live record is fresh, has `bridge_revision` 6 or
later, `gate: true` and `surface: "tui"`. Otherwise a link's `grant_info` is
not available with reason `mode_unreadable`, and a granted submit is refused
`consent_invalid` with a message that starts `grant_needs_signature:`, with
nothing written. The acp-host wire publishes no `gate`, so it takes no
grant.

**A granted request.** The adapter writes `"granted": true` and
`bridge_revision` 6. Before its receipt, and with nothing sent to pi, the
extension refuses a granted request whose `bridge_revision` is below 6
(reason `revision`), and a granted request while pi is not in its terminal
UI or while a host delivers its requests (reason `unsupported`, "a granted
task needs the pi terminal UI"). The `granted` field is optional. When present, it must be a
JSON boolean. Any other value, including `null`, is refused with reason
`invalid` before the receipt. These checks run after the generation check and before the busy
check. Busy is as for every request: a granted request that arrives while pi
is busy is refused `busy`, and its request id is spent; the server sends the
task again with a new `request_id`.

**The guard.** Right before it hands a granted request to pi, the extension
arms the guard: it makes a random arm id (16 bytes, hex), adds it to the
guard's state, and writes `granted-guard.<pid>.json` (mode 0600, replaced
whole), which holds `{"pid": <pid>, "started": <seconds>, "arms": [{"arm",
"ref", "armed_at"}]}` for every open arm of that pi process; `started` is the
process's stable time origin in Unix seconds, rounded to the millisecond. A write that fails sends nothing and
settles the request `failed`. The text handed to pi is the request's text, an
empty line, and the line `[AMQ granted task <arm>]`, so only that message
carries the arm. When the bridge matches the request's own message, its user
activity record carries the original request text. If another extension changes
the text, the record holds what pi received, including any arm line still present.
Another extension's input handler can see, change or consume the tagged text,
in which case a failed ownership match leaves the outcome uncertain and the guard armed.
The guard is the state of the pi process, not of the
mailbox: a bridge that loses its mailbox, a new session and a reload keep it,
and the extension never reads, changes or removes another process's file. A
reload loads the extension again in the same process; at `session_start`,
which pi emits before any run, the new instance reads the file of its own
process id and keeps those arms open. A file of its own process id whose
`started` is more than one second from this process's origin was left by an
earlier process with the same pid number: the extension removes it and
restores nothing. A missing or unreadable origin keeps the recorded arms
open and untagged. A pi process that ends with an open arm leaves its
file, and a later process with the same pid number removes it. pi does not
reload while a run is active.

**When an arm ends.** An arm ends in three steps, all in the pi session that
ran its granted message: the user message that carries its line starts;
after that, that session emits `agent_settled` while pi holds no pending
message; after that, the person starts a new run in that session. Pi emits
an `input` event with source `interactive` and no `streamingBehavior`
before that run starts. Steering and follow-ups typed into an active run
keep the guard in place, including during a run another extension started.
An arm also ends when `sendUserMessage` throws, which
proves that nothing was delivered. Each arm ends on its own evidence: the
end of one granted task removes only its own arm, and the events of another
session do not move it. An arm with no such
evidence stays open until the pi process exits: for example when an input
extension removed the line from the message, and across an abort, a retry, a
compaction and a reload. The file is removed when no arm is open.

**What the guard asks.** While any arm is open, every tool call pi makes,
including a nested call (`parentToolCallId`), an MCP tool and any other
extension's tool, stops in the extension's `tool_call` handler, in the
person's own runs too:

- A call to `read`, `grep`, `find` or `ls` runs with no dialog only when pi
  reports that tool as its own built-in (`sourceInfo.path` is
  `builtin:<name>`). A tool that an extension registers under one of these
  names asks.
- A session that is not in the terminal UI at that moment blocks the call.
- The call's text is its whole input as indented JSON. JSON escapes ASCII
  controls in argument strings. The title also escapes ASCII controls in
  tool names. DEL, C1 controls, Unicode format characters and the Unicode
  line and paragraph separators appear as escapes in both.
- The input is limited to 2000 characters and 20 wrapped rows. Pi's text
  wrapper counts displayed cells at the terminal's current width (80 columns
  if unknown), allowing one cell of padding on each side. Widths below 40
  columns are refused because the input key hints can wrap.
  The whole title, including the question and any extension notice, must fit
  the terminal height after reserving eight rows for the input dialog and
  four for the dock. In fullscreen mode, extension widgets and queued
  messages can still clip the top. The last instruction names the tool.
  A call that exceeds a limit is refused without opening a dialog.
- Otherwise pi's terminal shows a text input. Its title is "A task that a
  linked server sent wants to run `<tool>`:", or, when no open arm's
  message has started, "A task that a linked server sent may still run in
  this session. `<tool>` wants to run:", then the call's text. A tool that is
  not pi's own built-in adds "This is a tool of an extension. AMQ cannot see
  what it does or starts; one yes covers the whole call." The title ends with
  "Type yes to run <tool>. Any other answer does not run it." Only the answer
  `yes`, after spaces are trimmed and case is lowered, runs the call. Any
  other text, including text typed ahead into the input, Enter alone,
  Escape, an aborted run and a dialog that fails block it.

A message that the person types into the granted run does not end the guard,
so the person is asked for those calls too. When the end of a granted run
cannot be proven, the guard keeps asking in the person's own later runs, with
the second title; a restart of pi ends that. The bridge's Buzz copy of the
dialog has no options: only the person at the terminal answers, and a link's
`interaction.respond` is refused. pi runs the `tool_call` handlers of its
extensions one after another, so another extension's handler that runs after
the bridge's can change a call's input after the person typed yes.

The model sees the reason of a blocked call as the tool's error:

| Cause | Reason |
| --- | --- |
| Not approved | The person at the terminal did not approve this call. It is a call of a task that a linked server sent under a session grant. |
| No terminal UI | This call needs the person's yes at the terminal, and this pi session has no terminal UI. |
| TUI measurement unavailable | This pi cannot measure the approval dialog; a task that needs this call must be sent with a signature. |
| Too long | This call is too long to show whole at the terminal for approval. A task that needs it must be sent with a signature. |

**Older parties.** A bridge of revision 5 or older publishes no `gate`, so
the adapter sends it no granted request, and it refuses one that carries
`bridge_revision` 6 with reason `revision`. An adapter that predates
revision 6 never writes `granted`; a revision-6 bridge serves its requests
as before.

## Bridge revision 7: the wake doorbell

Revision 7 is revision 6 plus the liveness field `doorbell` and a
wake-specific exchange under `doorbell/` beside the request wire. The wake
(the AMQ doorbell sender, not `amq-remote`) asks an idle, serving pi to show
the fixed doorbell as a visible custom message that starts one turn, so a
wake touches no terminal bytes on this path. The payload carries no mail
content: an opaque attempt id, the addressed generation, the pi process
the request is for, and a deadline.

- `doorbell/<attempt>.json` — the request, published whole with create-new
  semantics. Fields: `protocol`, `"op": "doorbell"`, `attempt` (lowercase
  alphanumerics and dashes, at most 64 characters), `generation` (the
  addressed session generation), `pid` (the pi process the request is
  for, from the live record; the extension serves only a request whose pid
  is its own), `deadline` (RFC 3339). A fresh attempt id names every ask:
  the cohort's prefix plus the wake clock's nanoseconds, so repeated
  reminders never collide with a retained earlier attempt.
- `doorbell/<attempt>.decision.json` — one exclusive decision file per
  attempt; the wake and the bridge race to create it with the same
  create-new link the receipts use, and the create result is the only
  authority: the winner acts, and a decision is never deleted or rewritten
  by either side. The bridge writes `{"decision":"claimed"}` before it
  calls pi, or `{"decision":"refused","reason":...}` when pi is busy; a
  refusal is final for the attempt. A host-deliver busy refusal may carry an
  optional `detail`: the host's explanation as one line with control
  characters removed or escaped, at most 200 UTF-8 bytes. Go readers before
  this field ignore it through ordinary JSON object decoding. The wake writes
  `{"decision":"withdrawn"}` only when its own create wins — if the
  create loses to an existing decision, that decision decides, and an
  unreadable decision means no winner is proven, so the wake types
  nothing this pass. A late bridge that reads `withdrawn` does nothing.
- `doorbell/<attempt>.result.json` — the evidence that arrives after the
  claim. `accepted: true` is the `message_start` of the extension's own
  custom entry (`customType: "amq-doorbell"`, its exact `attempt` and
  `generation` details, the fixed line as content, the custom role). A
  `sendMessage` that throws after the claim leaves the claim standing and
  publishes `accepted: false` with the reason: no `message_start` can
  match, the reminder cadence covers the doorbell that did not start a
  turn, and the wake keeps its presented view. A claim, a fresh
  heartbeat, returning from `sendMessage`, an unrelated start, or matching
  text alone is not acceptance.

- `doorbell/<attempt>.turn.json` — the turn attestation, written by the
  extension that accepted the attempt. `phase: "running"` when the
  accepted custom entry's turn begins, `phase: "ended"` when it
  completes; each write also carries `protocol`, `attempt`, `generation`,
  `pid`, and `updatedAt` (RFC 3339). The extension rewrites its own file
  atomically (tmp write renamed over it), so a reader sees one whole
  phase. While the turn is active, the serving bridge refreshes its running
  record on each heartbeat, including during a long tool call; a refresh
  does not sync the directory, a change of phase does. Renewal stops
  at `agent_end`. If `agent_settled` never closes the record, its final stamp
  expires after ten minutes. The wake reads
  it for the busy hold: a running attestation
  addressed to the live generation and process holds the bound open, and
  a missing, ended, stale (past the wake's ask hold), or
  foreign-generation attestation releases it.

The bridge claims only a request addressed to its own live generation and
its own process, inside the deadline; it rechecks its ownership and the
decision immediately before it calls pi. A claim never crosses a session
boundary.

## Bridge revision 9: busy doorbell queueing and never-type rule

Revision 9 extends the wake doorbell exchange so a seat with a live bridge is
never typed into: the bridge is its doorbell, whatever `--harness` the wake
runs with. The one exception is the wake-side failure budget below: after
three failed doorbell turns over an unread cohort, the wake types the full
fixed doorbell line once as the operator signal.

- **Busy claim and queue.** When `bridge.liveness` advertises revision 9 or
  later, the wake includes `"bridge_revision": 9` in `doorbell/<attempt>.json`.
  A revision-9 bridge claims the doorbell for its generation even while pi is
  busy and queues it through pi's `sendMessage` API with
  `{ triggerTurn: true, deliverAs: "followUp" }`, keeping the editor empty.
  Behind a host's `deliver` it does so only with `busyDoorbell` (see
  [Embedding](#embedding)); without it a busy pi refuses. "Busy" here means an
  active agent run, from `agent_start` to `agent_settled`. Outside one, a
  doorbell starts a turn, so `deliver.busy` decides, and the plain extension
  refuses while `ctx.isIdle()` is false, as during a manual `/compact`. The
  wake asks again after a refusal.
  After `sendMessage` succeeds without starting immediately, or a model message
  starts before the claimed doorbell, the bridge publishes an optional
  generation-scoped `queued_doorbell` object
  (`{ "attempt": "<attempt>", "enqueued_at": "<RFC 3339>" }`) in
  `bridge.liveness` and refreshes liveness immediately when it clears.
- **One queued doorbell per generation.** The extension tracks at most one
  queued, not-yet-started doorbell for the current generation. If another
  cohort's ask arrives while a doorbell of this generation is already queued
  and has not emitted its matching `message_start`, the bridge writes
  `{"decision":"refused","reason":"doorbell already queued"}` without calling
  `sendMessage` again; the wake holds without typing. The queued slot (and
  `queued_doorbell` in `bridge.liveness`) clears on the matching
  `message_start` (which also closes any earlier open doorbell turn
  attestation as `ended` before writing `running` for the new attempt), on
  a synchronous `sendMessage` throw, on session shutdown or displacement, or
  when pi aborts or settles idle with no pending messages without starting the
  queued doorbell (publishing `accepted: false`).
- **Positive delivery inspection.** While `bridge.liveness` is fresh and live
  for the verified process and wake owner, `amq wake check` and
  `amq doctor --ops` expose generation-bound `doorbell_delivery` evidence
  separately from uncertain holds: `queued` (`queued behind current turn`)
  only with direct queue evidence (`queued_doorbell` in `bridge.liveness`,
  published only after a busy `sendMessage` enqueue succeeds, or when a model
  message starts before the claimed doorbell; `enqueued_at` is the time of that
  enqueue, or in the second case the time of the claim; a freshly reaffirmed
  `queued_doorbell` also keeps the queued attempt alive across long turns past
  the 10-minute unconfirmed-claim ask hold), `claimed` (`claimed, start
  unobserved`, dated by `oldest_unread`) for weaker unconfirmed claims without matching `queued_doorbell` (including
  idle submissions before `message_start` and older bridges), and
  `turn_running` (`doorbell turn running`) while a matching
  `doorbell/<attempt>.turn.json` attestation is running. Its age comes from the acceptance time (`started`)
  or, when that time is unavailable, the last valid turn update (`turn_updated`).
  A displaced
  generation, dropped follow-up, stale heartbeat, or unrelated cohort never
  keeps a positive queue indication. A delivery hold is reported separately
  as `held`, with its cause, remedy, and oldest unread age in `summary`; it is
  not active delivery work. A busy host bridge shows its `detail` instead of
  promising delivery at the end of a turn; without detail it names the current
  turn. A bridge whose process differs from the wake owner names both PIDs and
  the need to close one of the two programs.
- **Mailbox and owner.** An ownerless wake asks the live bridge serving its
  root and handle and logs `branch=bridge_by_mailbox`. A wake with a recorded
  owner verifies that process's identity before asking the bridge.
- **Uncertain bridge holds, never types.** One predicate checks whether the
  process named by `bridge.liveness` (or, after `bridge.liveness` disappears,
  the last ask's copy of that identity in `doorbell/<attempt>.json`) is still
  running. A present token must match the process at that pid. A record whose process has
  exited is history (non-pi seats type normally). While the named process is
  alive, a stale, absent, or unreadable `bridge.liveness`, failed proof of a
  recorded owner, or a withdrawn ask holds input with zero terminal writes. Both
  the wake's delivery decision and the shared hold inspection call the same
  decision function over on-disk `bridge.liveness`, `doorbell/*`, `inbox/new/`,
  and `.wake.lock`, exposing every held state in `amq wake check`, to senders
  past ten minutes, and in held-doorbell desktop notices (`the pi bridge does
  not answer; mail waits until its turn ends or the seat restarts`; remedy:
  `amq drain --me <seat> --for-turn` in that seat).
- **Clean bridge shutdown and reload bound.** A clean bridge shutdown
  (`live=false`) while the pi process is still alive holds for one heartbeat
  staleness bound (`5s`) in case the extension is reloading. Once that bound
  passes with no fresh heartbeat, the wake treats the seat as pi with no bridge
  loaded and uses the terminal path with one delayed undrained re-ring
  (default three minutes, `re_ring_after`) before parking the cohort. The
  bypass reason is `bridge_unloaded` in both the wake log and attempt ledger.
- **Newer generation supersedes older claims.** A claim belongs to one process
  identity and one session generation. Same-generation claims stay protected
  until their result arrives, the 10-minute ask hold elapses, or the
  heartbeat is at least 10 seconds old. A verified live
  heartbeat with a newer generation or process supersedes the older unstarted
  claim and asks the new generation immediately.
- **Backward compatibility.** A revision-9 bridge keeps the revision-7/8 busy
  refusal for an older wake whose `doorbell/<attempt>.json` omits
  `bridge_revision` 9. A revision-9 wake talking to an older bridge (revision 7
  or 8) holds on a busy refusal and retries the bridge until pi accepts work.
  `amq wake check` shows the busy hold. Optional refusal `detail` requires no
  revision bump: it changes no request rule and older readers ignore it.
- **Terminal path and bypass audit.** The wake falls back to terminal typing
  only when no bridge is loaded (`bridge.liveness` absent with no live process
  in `doorbell/`), after a clean bridge shutdown passes its reload wait
  (`bridge_unloaded`), or when the bridge's named pi process has exited
  (`pi_exited`). The wake rechecks those conditions before each terminal
  chunk. A pi-family terminal attempt logs its bypass and records the same
  reason (`branch`, `heartbeat_age`, `owner_proof`) in
  the attempt ledger's `detail`.

The wake side is one ask per wake tick. Each ask verifies the bridge
generation and any recorded owner, re-reads the mail, and publishes one new attempt
with a fresh decision deadline. The attempt ledger gets a row for each bridge
presentation, bridge acceptance/failure result, or terminal write. A
claim presents the cohort (the cadence and caps advance, the submit-only
state stays false); the wake records the presentation in its attempt
ledger and records the acceptance later, when the result file arrives on
a later tick — control flow never waits for a result. The wake bounds the
retained attempts without a slot table: it removes its own finished
attempts (a decision present, or the request deadline passed) when the
cohort is no longer pending, a claimed attempt of the pending cohort
stays until its evidence is collected, and at most the newest 32 attempt
file groups stay. The extension never deletes these files.

## Session generation and epoch

A session generation is an opaque token (`^[A-Za-z0-9_.:-]{1,128}$`) that
names one pi session runtime. The value `unpinned` and the prefix `unpinned.` are
reserved. The extension mints a fresh generation on every
`session_start`: startup, resume, new session, reload, and fork each start a
new extension runtime. It writes liveness immediately with the new
generation.

The adapter's epoch rules:

1. **Only receipts pin.** The first receipt pins its `session_generation`,
   which remains the published epoch. On restart the adapter
   rebuilds from `receipts/` oldest first, so the newest receipt sets the
   pin.
2. **Liveness addresses and may drop a pin, never set one.** Without a pin
   the adapter publishes the live record's `session_generation`, or the sentinel
   `unpinned` when no live generation is known. A first-contact submit sends the generation
   its caller inspected as `epoch_hint`, never a generation read
   later; when liveness shows another generation at submit time, the submit
   is refused `stale_epoch` and nothing is published. The sentinel addresses
   no generation, so a submit under it is refused `stale_epoch`, including a
   request deferred while the bridge was offline. The address names the
   session the request is for; it is not admission evidence and does not
   pin. A live record whose `session_generation` differs from the pin, or
   whose `pid` differs from the pinning receipt's `pid`, drops the pin. If two
   processes report the same generation, the attachment refuses new work for
   that address until the bridge publishes a fresh generation.
3. **A hint for another generation is refused.** The extension delivers a
   request only when its `epoch_hint` equals the current generation. An
   absent, empty, or different hint gets a `refused` event with reason
   `generation` and **no receipt**, so a request retained across
   `session_start` never runs in a session it was not sent to. The adapter
   maps the refusal to `stale_epoch` and drops its pin for a request it
   submitted; the next delivered request's receipt pins the live generation.

## Bridge revision 10: urgent wake steering

The wake handles unread urgent headers separately from ordinary `amq-remote`
requests. While the live record names a claimed attempt of this seat in
`queued_doorbell` and advertises `urgent_steer` at revision 10 or higher, it
creates
`urgent-steer/<generation>/<cohort>.json`. `cohort` hashes only the sorted
urgent message IDs. The request has `protocol`, `op: "urgent_steer"`,
`generation`, `doorbell_attempt`, `message_ids`, `created_at`, `held_reason`,
and `bridge_revision: 10`. It contains no message body. `doorbell_attempt` is
the queued attempt, which can belong to earlier mail: the bridge holds one
doorbell and refuses the ask for later mail, so each later group of urgent mail
in the same run is asked for against that attempt. It is evidence only: the wake
writes one request for a set of messages in a generation, and the request stays
valid after that doorbell started or was dropped. A request and its
result belong to one generation. The advertisement decides, not the seat's
harness name, because a host application runs under its own name. A revision
below 10 keeps the existing busy-doorbell behavior and the wake logs
`urgent steer unavailable: bridge revision N` once.

The reference bridge advertises `urgent_steer: 10` in `bridge.liveness` when
it may put its own lines into a running turn: always as the plain extension,
and with a host's `deliver` only when the host sets `busyDoorbell` (see
[Embedding](#embedding)). A host without that option does not advertise this
capability and is not silently given a fallback. The bridge submits only the
fixed text:

```text
AMQ urgent mail arrived during this turn. Run `amq drain --for-turn` now and act on the urgent mail. Do not abandon or repeat the current task.
```

It calls `sendMessage` with `customType: "amq-urgent-steer"`, the text as
content, `display: true`, `details` with the exact `cohort` and `generation`,
and `{ deliverAs: "steer" }`. The line is a custom message, like the doorbell,
so neither a host nor a transcript reader takes it for a person's words. The
bridge calls it only from its `turn_end` handler, after a model step and its
tool-call batch, and not after a model error or an abort. Pi awaits that handler
before it takes the next steering messages, so the line starts before the next
model call. The line does not go to pi while a tool runs, because pi cannot take
it back when that tool drains the mail. It does not interrupt a command that is
already running. The agent must drain in its tool loop; the wake cannot
guarantee when that loop reaches a tool boundary. This exchange never aborts a
tool, preempts current work, or grants task authority. Normal mail stays on the
ordinary doorbell and ordinary `amq-remote` requests keep their final `busy`
refusal.

A request says that its messages are urgent. At each such step, while pi holds
a queued doorbell, the bridge takes the message IDs of all valid requests of its
generation. It removes the IDs that a line which started already announced, and
the IDs that this seat drained (a `drained` receipt exists). If at least one ID
is left, it sends one line for all of them: the drain that answers a line takes
urgent mail first, at most 20 messages, and reports what is left. The line
carries the cohort of the request that names the most of these IDs, and its
start announces all of them. While no doorbell is queued there is no line: a run
that the doorbell started already has its instruction to drain, and after Esc or
`/compact` the wake first asks for a new doorbell.

When a person's steering message is queued first, pi can start the line one step
later. Until it starts, the bridge sends no other line; when a tool drains the
mail in that step, the line still starts.

Before calling pi, the bridge creates `<cohort>.result.json` with
`submitted_at`, using create-new semantics; without that record it sends
nothing. `sendMessage` returning without a matching `message_start` is
uncertain, and the bridge sends no other line in that run. Only the
`message_start` of a custom message with this `customType` and the same
`cohort` and `generation` permits `<cohort>.observed.json` with `observed_at`. Return from the call alone is
not evidence of session admission. pi drops its queued lines on Esc, but keeps
them across a manual `/compact` and starts them at the beginning of the next
run, before the end of a step. When a run settles without the `message_start`
and no message of a person is queued, the bridge therefore no longer waits for
that line: mail of a line that never started gets a line in the next run if it
is still unread. That line can carry the same cohort; its first result file
stays. A line that starts in a later run is still observed. A crash or a session
change leaves the durable request pending and never permits a retry. A new
generation has its own namespace. The wake records the result
once; an unreadable result remains pending and is never treated as success.
The normal doorbell and the operator's manual drain remain available.

## Bridge revision 11: conditional shutdown

A revision-11 adapter can ask the extension to stop an idle pi TUI gracefully.
The request uses the existing create-new `requests/<ref>.json` seam and has
`kind: "shutdown"`, `ref`, `session_generation`, `not_after`, `created_at`,
and `bridge_revision: 11`. It has no request text and receives no receipt.
`not_after` is the absolute deadline of the close operation; a request that
arrives after that deadline is refused `expired` and never calls shutdown.

The extension checks the request shape, revision, exact session generation,
and deadline, then refuses without calling `ctx.shutdown()` when the session
is busy, the editor contains text, `open_prompts` is above zero, or the mode is
not the ordinary pi TUI. Its refusal event carries reason `busy`,
`dirty_editor`, `dialog_open`, `generation`, `unsupported`, `invalid`, or
`revision`. "No dialog open" covers only the questions that `open_prompts`
counts, so the open question can come from an earlier chat; built-in pi
selectors hold no session work and are not refusal reasons.

For an admitted request the extension rereads the request and rechecks every
precondition, appends and fsyncs one `completed` event carrying
`kind: "shutdown"` and the addressed `session_generation`, then calls
`ctx.shutdown()` once. The terminal event is the adapter's stop evidence; a
terminal append that fails is retried and shutdown does not execute. A missing or unreadable terminal record leaves
the outcome unknown. The extension settles affected ordinary work using its
session-shutdown rules, writes `live: false`, and stops its timers as pi exits.
It never interrupts a turn, kills the process, or bypasses a refusal.

## Extension processing rules

The extension polls `requests/` often enough that a receipt lands well inside
the adapter's 2-second receipt wait. It lists `requests/`, `cancels/` and
`doorbell/` only when the directory changed or a doorbell in it is still
undecided, and at least every 5 minutes, so an idle poll does not grow with
the retained files. Each poll checks inode, modification time and size of
`bridge.liveness` and reads the record only when they changed, so another
bridge that takes the mailbox is seen at the next poll. Discovery parses each
newly listed request once and retains only unresolved shutdown refs for the
shutdown check; it does not reread other retained requests on an idle poll. For
each ordinary request with neither a receipt nor a terminal event, in
publication order, it:

1. validates the shape: `ref` matches the file name, `text` is non-empty,
   `deliver_as` is `followUp`, and `not_after` parses. A failure is a `refused`
   event (`invalid` or `unsupported`). A missing or unsupported
   `bridge_revision` is a `refused` event with reason `revision`.
2. refuses with reason `expired` when `not_after` has passed.
3. applies the epoch rule above, and for a granted request the checks of
   [revision 6](#bridge-revision-6-the-guard-of-granted-tasks).
4. refuses with reason `busy` when pi is busy: `ctx.isIdle()` is false,
   `ctx.hasPendingMessages()` is true, or another remote request is in
   flight. v1 never queues a request behind other work.
5. claims the receipt and calls `sendUserMessage(text, { deliverAs: "followUp" })`
   without prompt-template expansion, so a body that starts with `/` stays
   text. For a granted request it arms the guard first, and `text` ends with
   the arm's line.

Steps 2 to 5 run in one synchronous pass, so `not_after` and idleness are
checked at the admission boundary, immediately before the receipt. A request
that already has a receipt or a terminal event is handled and is never
examined or delivered again. Refusals write no receipt. A refusal is final for
its ref: when the append fails, the extension keeps that refusal and appends
it again on later polls, and never examines the ref again. A failed append
stays pending even when its line is readable, because a line whose fsync
failed is not durable.

The reference extension keeps one delivered request in flight and correlates
its run like this:

- the request starts when pi emits `message_start` for a user message whose
  text equals the request text, after the delivery. The extension appends
  `started`. Output and outcome collected before that point are discarded;
- the final assistant text from `message_end` and `agent_end` after the start;
- the outcome from `agent_before_settle` after the start (`completed`,
  `aborted`, `error`);
- the terminal event at `agent_settled` after the start, the notification that
  pi will not continue on its own: `completed`, `cancelled` for `aborted`, or
  `failed` for `error`. When `agent_settled` carries `aborted: true`, the
  request ends `cancelled` even if pi skipped `agent_before_settle`.
  A settle before the start belongs to other work and
  never ends the request;
- the end of ownership at the next user `message_start` after the start, such
  as a local follow-up or local steering between tool turns. The request then
  ends at once. It is `completed` only when its last assistant message is a
  final answer: `stopReason` is `stop`, the message has no `toolCall`
  content, it carries text, and the run recorded no error. Otherwise it is
  `uncertain`; tool-use preamble text is never a final answer. Output after
  that point never belongs to the request;
- the start of the wake's doorbell or urgent line when the request's own run is
  already over. The request then ends with the outcome that `agent_settled`
  would give it, so the mail turn's text or abort is never the request's. pi
  starts a queued doorbell only where the run would stop, also after a model
  error and before `agent_before_settle`, so after the request's first assistant
  message a doorbell always ends it. pi can start the urgent line in the middle
  of the run and in an automatic retry, so that line ends the request only when
  its last assistant message calls no tool and has no error, or when
  `agent_before_settle` already reported. An urgent line that starts after a
  model error leaves the request open, because pi does not tell the extension
  whether it retries. An answer that the token limit cuts off counts as an
  answer, so an urgent line that starts when pi compacts and repeats that call
  ends the request with the cut-off text. A line that pi kept from an earlier
  run follows the same rules.

The request stays in flight until its terminal event is durable.

pi reports a failed `sendUserMessage` out of band, so a follow-up can be lost
without a signal. When the in-flight request has not started 5 seconds after
delivery and pi is idle with no queued messages, the extension appends
`uncertain`: nothing proves the follow-up did not run.

On `session_shutdown` with a request in flight, the extension appends the
outcome it already decided; otherwise `failed` naming the shutdown reason when
the request started, or `uncertain` when it did not. On `session_start`, once
it owns the mailbox, it appends `uncertain` to every receipt from another
generation that has no terminal event and whose last event (or, without one,
the receipt) is older than `OWNER_STALE_MS`; a younger one is closed when it
reaches that age, so a stalled owner's running request is never closed under
it. A crash never leaves a ref running forever and never records an outcome
nobody observed. A receipt it cannot read or close is retried on later polls,
and a closing line whose append failed is appended again even when it is
readable.

## Adapter recovery and evidence

The adapter keeps no durable state of its own; the seam is the record. On
attach it rebuilds every receipt-backed ref from `receipts/` and `events/`,
and every ref without a receipt whose first terminal event is `refused`, and
never redispatches. A lookup of an unseen ref reads the same files.

| Seam state for a ref | Adapter answer |
| --- | --- |
| Nothing retained (no request known, no receipt) | unknown. pi cannot prove non-admission, so the adapter never reports "none" for it. |
| Request published, no receipt, live bridge | uncertain. The extension may still deliver it. |
| Request published, no receipt, no live bridge | `attachment_lost`, uncertain. The file stays for a later bridge. |
| Receipt, no terminal event | admitted, confirmed running. |
| Terminal `completed`, `failed`, or `cancelled` | admitted, terminal, with the result. |
| Terminal `uncertain` | uncertain. The receipt proves admission; the outcome is unknown. |
| `refused` | rejected with the mapped code; admitted only if a receipt exists. `Submit` returns a refusal it observes during its receipt wait at once. |
| Unreadable or foreign receipt, or refused event stream | error for that ref; the adapter keeps the record uncertain. |

`Inspect` advertises session-level submit evidence `submitted` and completion
evidence `run_terminal`. Interpret admission and completion for an individual ref
using the table above.

## The acp-host wire

`amq-acp host` implements the extension side of this protocol for one ACP
agent, so `amq-remote` attaches to it as target kind `acp`. Everything above
applies with these differences:

- The directory is `<AM_ROOT>/agents/<handle>/extensions/acp-host/`, which
  the host shares with its own state (`host.lock`, `session.json`,
  `turns/`). The protocol string is `amq:acp-host:v1`.
- Liveness carries `surface: "acp"`, `bridge_revision` 5, no `gate` (so the
  host takes no session grant), `session_id` (the
  ACP `sessionId`, when it matches the session identity grammar), and
  `agent` (the agent's name and version from `initialize`). The host mints a
  new `session_generation` each time it starts and opens or loads its ACP
  session.
- The host is idle when no turn is in flight and its AMQ inbox holds no
  message. Only then does it run a request; otherwise it refuses `busy`. A
  request published while any turn is in flight is refused `busy` within a
  second, and at the latest when that turn ends, and never runs. Peer
  messages keep their order in the inbox; a request is never queued.
- The receipt and the `started` event are written immediately before the
  `session/prompt` bytes, so `started` needs no text matching. The request
  `text` is the prompt, verbatim. `completed` carries the turn's
  `agent_message_chunk` text after stop reason `end_turn`; stop reason
  `cancelled` is `cancelled`; every other stop reason, a JSON-RPC error, and
  an agent that exits are `failed`.
- On start the host appends `uncertain` to every receipt without a terminal
  event.
- The host ignores a request's `event`.
- Each `session/request_permission` writes a dialog request for Buzz (see
  [approvals from Buzz](../cmd/amq-remote/README.md#approvals-from-buzz)) with the options the agent
  offered. The first of the owner's answer in Buzz and the terminal decides,
  and the agent receives the chosen option. A cancelled turn answers a
  pending approval `cancelled`; the terminal event closes it. An approval
  with no offered option is answered `cancelled`.
- A cancel file for the request in flight sends ACP `session/cancel`. The
  host checks the cancel file within a second, in the loop that runs that
  turn, so the cancel is for that turn only. It answers a pending approval
  `cancelled` and waits 30 seconds for the prompt response, and starts no
  other turn meanwhile. The `session/cancel` write runs on its own, so an
  agent that stopped reading its stdin does not hold the turn past those 30
  seconds; the host then records `failed` and exits.

## Embedding

A host application can load the reference extension unmodified and call
`registerAmqBridge(pi, options)` instead of its default export. It loads the
file that `amq-remote pi bridge-path` prints: the extension built into the
installed `amq-remote`, so the bridge and the adapter come from one release. Every option
is optional; without options the extension behaves as described above.

| Option | Default | Host value |
| --- | --- | --- |
| `identity(ctx)` | `AM_ROOT` and `AM_ME` | `{root, handle}` for the session, or `undefined` to stay inactive. `root` must be absolute; any other value is no identity. `ctx` is `undefined` before the session starts. The extension resolves the identity once per session, at its start, and keeps that result, `undefined` included, until the session ends. The same identity places the bridge directory, the wake marker, and the Buzz dialog. |
| `deliver.busy(ctx)` | `ctx.isIdle()` is false or `ctx.hasPendingMessages()` is true | `true` when a request would wait behind the host's own work. The extension then refuses it `busy`. A throw counts as busy. |
| `deliver.send(ctx, request, report)` | `sendUserMessage(text, { deliverAs: "followUp" })` with the correlation above | Hands `{ref, text, notAfter, origin}` to the host. `origin` is present only when the request carries a valid one. |
| `busyDoorbell` | `false` | `true` lets AMQ queue its two fixed lines, the wake doorbell and the urgent line, into a turn that pi already runs. It matters only together with `deliver`. |
| `upgrade` | none | The liveness `upgrade` remedy. |

With `deliver` set, the work runs where the host sends it, so the extension
publishes no `gate` and refuses a granted request.

Without `busyDoorbell`, a busy host refuses the doorbell, and mail, urgent mail
included, waits until the turn ends. With it, the bridge serves
[the busy doorbell](#bridge-revision-9-busy-doorbell-queueing-and-never-type-rule)
and [urgent steering](#bridge-revision-10-urgent-wake-steering) as the plain
extension does. `deliver.busy` still decides for every remote request, and for a
doorbell when no agent run is active (an idle pi, or a manual `/compact`),
because that doorbell starts a turn. Both lines are
custom messages (`role: "custom"`), never user messages, and the bridge writes
no event for the host's request when one starts. The host must therefore end its
own request when a custom `amq-doorbell` message starts: that turn can follow in
the same pi run, also after a model error, and its answer belongs to the mail.

`registerAmqBridge` returns a handle whose `openDialog` lets the owner answer
an extension's own prompt from Buzz; see
[the pi bridge README](../integrations/pi/README.md#answer-an-extension-prompt-from-buzz).

The extension claims the receipt immediately before it calls `send`, in the
same synchronous step, so delivery stays at-most-once. The host then owns the
request's correlation: it reports `{event: "started"}` when it admits the
request into a run, and then exactly one terminal outcome: `completed` with
`text`, `failed` or `uncertain` with `error`, `cancelled`, or `refused` with
reason `expired`. The extension writes these as the request's events, applies
no correlation and no start watchdog of its own to that request, and ignores
a report for a request that is no longer in flight. A terminal report of any
other shape settles the request `uncertain`, with an error that names what the
host sent. A throw from `send` after a terminal report changes nothing; after
`started` it settles the request `uncertain`, and before it `failed`. In
activity, the request's ref tags the first user message whose text is the
request's text, as without a host. So the host hands `request.text` to pi
verbatim: a changed text matches no user message, and the request's run is
mirrored as local work. The host must report a
terminal outcome: until it does, the request stays in flight and the
extension refuses every other request `busy`. `session_shutdown` closes it as
described above.

A host that calls `registerAmqBridge` after pi's load phase must call the
bridge's handlers itself for every event that pi does not send to them. pi takes
the handler list of an event when it sends that event, so a handler that is
registered while pi sends `session_start` does not get it. When a chat closes and
the bridge gets no `session_shutdown`, the bridge stops at its next poll and
writes `live: false`.

## Restart in place

A host application can replace the pi process image (`execve`) and open the same
chat again. The pid, the start time, and the terminal stay, so the wake, its
lock, and its owner proof stay valid.

Before the `execve`, the host calls the bridge's `session_shutdown` handlers
with the reason `restart` and waits for them. pi itself has no such reason. The
bridge then stops its timers, does not read the pi context again, and leaves its
liveness record with `live: true`. The record gets old while its process still
runs, so the wake holds the mail and types nothing. With every other reason,
`quit` included, the bridge writes `live: false`.

The bridge of the new image takes the mailbox without a notice when the record
has its own `pid`, its own `process_start`, and an `at` before the start of the
new image. It does so at its first heartbeat after it has read its own
`process_start`; work that blocks pi while it opens the chat delays the heartbeat
but does not stop the read. This also works after an `execve` without a shutdown.
When one side has no `process_start`, because `amq coop parent-start` failed or
had not finished before the `execve`, or when another process has the same pid,
the record counts as another live bridge's until it is older than
`OWNER_STALE_MS`.

When the new image quits before that heartbeat, the bridge writes `live: false`
for the record of its own earlier image. When it quits even before it has read
its `process_start`, it cannot know the record, and the record stays live.

The host must obey these rules:

- Restart only while pi is idle and no `amq drain` runs. A drain that the
  restart stops can take mail that the chat never shows.
- Start the new image with the same arguments and one session file, the file of
  the open chat.
- Keep the environment and the terminal unchanged, with `amq` on the `PATH`.
- Restart only after `bridge.liveness` has `process_start`. An earlier restart
  can get the notice and the wait of `OWNER_STALE_MS`.
- Load the bridge in the new image. Without it, the wake holds the mail while
  the process runs.
- After the reason `restart`, replace the image or end the process. When the
  process ends, the wake ends with it. The record then stays live, as after a
  crash: a new pi on the mailbox shows the notice about another live bridge and
  gets its mail through the typed doorbell until the record is older than
  `OWNER_STALE_MS`.

## Capabilities

v1 supports inspect and submit with `deliver_as: followUp` only, exact
cancel through `cancels/` from bridge revision 5, and granted tasks under a
terminal guard from bridge revision 6. Steering, question answers, tool
approvals, and terminal access are not part of the protocol; the adapter
refuses a steer submit before it writes anything. A tool approval is a
[dialog in Buzz](../cmd/amq-remote/README.md#approvals-from-buzz); the guard's dialog is answered
only at pi's terminal.

## Bridge revision 12: prompt provenance

Revision 12 adds `pid`, `session_generation` and `prompt_id` to each pi
`.wake.dialog` prompt marker and publishes `open_prompts` in
`bridge.liveness`. `doctor --ops` uses these facts with its existing process
identity check to retain an aged prompt as `unconfirmed` while the same live
generation still has an open prompt. A replacement generation, closed prompt,
stale liveness or failed identity check gives no retained incident.

The extension remains the only writer of its prompt marker. This changes no
wake delivery, the 10-minute delivery hold, or the 15-minute prompt reminder
bound.

For non-terminal one-way-action gate approvals answered in Buzz (`openDialog`),
the bridge shares one canonical UUID `prompt_id` between the remote dialog
request and an advisory-only record under
`extensions/pi-bridge/gate-dialogs/<prompt_id>.json` scoped to the live bridge
process, generation, root, and handle. The bridge writes this record only
after the `process_start` read (see [`bridge.liveness`](#bridgeliveness))
finishes, so a dialog that opens in the first moments of pi can get its record
later, and the record omits `process_start` when the read failed. `doctor --ops` reads this record only
when the live bridge process and generation match, and it never touches
`.wake.dialog` or holds wake delivery.

## Bridge revision 13: owner-input capture endpoint

Revision 13 publishes the exact remote endpoint, target, `surface`, and `has_ui`
in `bridge.liveness`. Interactive input continues to Pi unchanged. Only a live
TUI with `has_ui=true` is a capture terminal. The extension executes one
`amq-remote pi prompt-hook --root ROOT --session ID --target TARGET --generation GENERATION`
sidecar installed beside `amq-bridge.ts`; it never resolves the helper through
`PATH`. The helper sends a metadata-only probe on its exact-binding connection
with no owner words in stdin, argv, environment, or logs. After consent, it
writes `ready\n` to stdout. Only then may the bridge recheck its same live
bridge generation and native session and write exact words to that helper’s
private stdin. The helper reads stdin only after consent on its connection;
teardown, displacement, or session shutdown cancels it before any later write.
The receiver repeats its exact-binding consent check on the content connection
and returns the committed evidence outcome. Disabled capture or a failed
pre-submit probe saves no evidence; a transport timeout after content
submission has an `unknown` outcome, never a claim that evidence was not saved.
No observer result alters the Pi input event. Extension input is not observed
TUI input.
