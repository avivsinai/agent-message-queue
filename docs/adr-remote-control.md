# ADR: Remote control attaches to a running session

## Status

Accepted.

## Context

Coding harnesses (Codex, pi, Claude Code) run on a laptop under a
person's own terminal or app. Another client, a phone on Buzz or an agent on a
second host, wants to see what such a session does, give it work, follow that
work to its result, and cancel it. The first-party answers route through a
vendor relay, need an organization policy change, or require a specific
client. The open-source answers own the harness process or wrap its PTY,
and they cannot reach a session the user already started.

AMQ already owns durable local delivery, receipts, a bridge envelope, a wake
capability vector, and a session guard. It does not own execution, and its
core has no daemon and no network listener.

## Decision

A companion binary, `amq-remote`, attaches to a session that is already
running and exposes it to another client. The companion follows these
invariants.

1. **Attach, never replace.** The harness keeps its launch parent, its
   terminal, its conversation store, and its own permissions. The companion
   is not a wrapper, a PTY proxy, a scheduler, or a restart supervisor.
   Removing the companion leaves the local session intact.
2. **Each operation names its medium.** The operations are Send (a prompt
   in), Answer (the result out), Watch (live events or the screen), Decide
   (approve or reject a pending tool call), and Stop (cancel the running
   turn). A medium is how the companion touches the session:
   - **message**: the agent reads an AMQ message and writes its own reply.
     It is cooperative, not a weaker native medium.
   - **native**: the harness's own transcript, protocol, hook, or extension
     API. It is preferred wherever it exists.
   - **terminal**: the screen of the harness's terminal and single keys.
     It is opt-in per shared session. It never carries Send. A key is sent
     once, before it expires, and only while the prompt region that a
     per-harness rule extracts still matches the capture the owner saw.
     A harness with no rule has no terminal Decide.

   Fallback goes only from native to terminal, and a surface always shows
   which medium an operation uses. No competing process is resumed on the
   same session file. An operation that no medium supports is advertised as
   unsupported.
3. **A request has an identity and a result; a terminal has a picture.**
   Every remote work item carries a caller-generated request id, an opaque
   target id, and a registration epoch. Its state is one of `received`,
   `dispatching`, `running`, `completed`, `failed`, `cancelled`, `rejected`,
   or `uncertain`. `uncertain` is a real state, never a fabricated outcome
   and never permission to dispatch again. Global idle is not completion.
   The terminal medium has no request identity, so a terminal Stop leaves
   the record `uncertain` until native evidence arrives.
   An `uncertain` record keeps its target busy until the owner releases it
   on the machine: the adapter disowns the run, so a late delivery runs as
   a turn no request owns, and the record ends `failed` with
   `released_by_owner`.
4. **Exact cancellation.** Cancel names the original request; the native
   boundary compares the bound run before signalling. A cancel that arrives
   before its submit leaves a tombstone. A cancel of a request refused as
   `busy` with nothing sent ends it `cancelled`, so its identical resubmit
   never runs. A late cancel for one request never
   aborts another. A harness that offers only a session-wide abort does not
   advertise exact cancellation. The local socket, the user's own
   terminal, reads every request. A Buzz share reads and cancels only the
   requests it submitted; the AMQ mailbox and the local socket cannot cancel
   them. A link reads and cancels only the requests it created, submits only
   to the sessions shared with it, and sees only those sessions, with other
   sources' request and interaction references removed; it never answers an
   interaction and never reads session events. A link's cancel of an
   absent request is refused and leaves no record. Its busy request leaves
   a busy tombstone with no input, which only the same signed document (the
   same request id, input and `not_after`) re-admits, at most once and never
   after `not_after`. A link holds at most four open requests.
5. **Capabilities are observed, not inferred.** Each attachment publishes a
   projection (`inspect`, `submit`, `cancel_request`, `answer_question`,
   `approve_tool`, `steer`, `terminal`). Values come from the installed
   runtime. Weaker capability is refused, not substituted, as in
   [the wake capability-vector ADR](adr-wake-capability-vector.md).
6. **One writer, atomic records.** Request state lives in one atomic JSON
   record per request under the companion's own state directory, written
   with the repository's durable-write primitives. One endpoint process per
   user per root holds a process lock; a second exits with a diagnostic.
7. **AMQ carries durable intent and evidence.** Commands and results travel
   as ordinary AMQ messages to a dedicated handle in the same root. Local
   CLI requests, AMQ-delivered requests, Buzz-delivered requests, and
   link-delivered requests (a server the machine itself dialed) end in the
   same handler. Live activity is a projection and never mutates.
8. **Exit codes follow the AMQ contract.** `0` success, `1` native work
   failed or cancelled, `2` usage, `3` not found, `4` timeout, `6` action
   required (busy, unsupported, unshared, expired, or
   uncertain), `130` reader interrupted. JSON output never changes a code.

### Settled contract details

- **A submit window is explicit and enforced natively.** `not_after` defaults
  to two minutes and is checked at the native admission boundary, not only on
  arrival. A request whose window closed while it waited is `expired`, which
  is action-required, never a silent dispatch. When the harness receiver has
  no deadline of its own, the adapter is the boundary. The Claude Code and
  Codex adapters check `not_after` again right before they write and send
  nothing past it, but once the bytes are written Codex itself may start the
  turn after the deadline.
- **Steering is influence, not ownership.** Remote steering is a separate
  operation that names the target request's ref and the turn it expects to
  be running. It never takes ownership of another caller's run and never
  rebinds that run's identity; if the expected turn is no longer current the
  operation is refused. `deliver=steer` stays disabled in v1 (below) until
  that ownership model is implemented.
- **`capabilities.submit` stays boolean.** Per-mode differences are published
  as a typed evidence projection rather than by splintering the capability
  into one flag per mode, and a caller states the minimum evidence class it
  will accept. A caller that needs `admitted` is refused by an adapter that
  can only prove `submitted`, instead of being silently given the weaker
  guarantee — the same "weaker capability is refused, not substituted" rule
  as invariant 5.
- **`busy=queue` is refused in v1.** Queuing needs a per-runtime reservation
  covering dispatching, unresolved and unacknowledged work, plus a
  `not_after` check at native admission for the queued item. A busy target is
  refused with `busy` (action-required) rather than admitting work whose
  ordering and expiry we cannot honour. An adapter
  whose requests share no native turn (the AMQ mailbox) holds no per-target
  reservation, so a second request does not wait for the first.
- **A decision uses the medium of its evidence.** The owner answers the
  exact interaction that was shown: a native approval by its interaction id,
  a terminal approval by the capture it was shown with. The harness applies
  the first answer it receives, from any side. Each interaction ends with one
  recorded resolution: `answered` (the answer the companion delivered),
  `answered_elsewhere` (the harness resolved it without that answer),
  `run_ended`, or `delivery_unknown` (the companion began to deliver an
  answer and cannot tell whether it arrived). The companion never reports an answer as applied when the
  harness resolved the interaction first. Only the owner's Buzz share that
  submitted the request may answer its interactions; the AMQ mailbox and the
  local socket are refused, so the asking agent cannot answer itself.
- **A link submit runs only from verified signed bytes.** The command a link
  carries is the one decoded from the bytes the owner signed, never a second
  copy beside them. The record keeps the signed native session, and core
  compares it with the attachment's native session at native admission, just
  before the handoff. A mismatch or an unknown session is refused
  `session_changed` and nothing runs. The consent key is checked again at the
  same point: a key removed before the handoff ends the request
  `consent_invalid`, and nothing runs. A key removed after the handoff does
  not recall the task; it stops every later one. A binding whose consent is
  `local` holds a verified task outside the store until the person confirms
  it on the machine: `amq-remote link confirm ID` (a terminal) opens a page
  the endpoint itself serves on the one loopback port it records for the
  root, which shows the exact text with hidden characters visible, and the link's local passkey (relying party `localhost`) signs a
  challenge bound to the digest shown. The endpoint verifies that assertion
  itself and moves the task into the store once. A held task lives only in
  memory: a restart or its deadline drops it, and the next hello no longer
  lists its digest.
  A re-attach or a new native session changes what the binding reports, and
  every older signature stops matching.
- **A session grant stands in for a signature per task, only while the
  session asks.** The owner may sign one grant, for at most 24 hours, that
  lets a link send tasks to one shared binding with no signature each. A
  granted task runs only when, at the handoff to the harness, the machine
  holds the grant with the digest the record names, its generation is the
  binding's generation now, now is before its `not_after`, the link's key
  list is the one the grant was accepted under, the share's consent is
  `passkey`, and the harness reports from its own state that the session
  asks before a tool acts. Every share write, detach and revoke mints a new
  random generation, which ends the grant; a key added, dropped or revoked
  ends it for good, also when the key list later returns to its earlier
  value. An end is kept on disk: the machine keeps the `issued_at` of the
  newest grant it accepted for a binding, so after a restart a grant that
  ended, and every grant signed before it, answers `grant_stale`. The
  machine writes an end it saw at its next tick; when it stops before that
  write, or the write fails, the grant stays stored: the run that saw the end
  refuses it, and after a restart it is live again only if what ended it no
  longer holds, until the next check ends it again. An end by a new
  generation is written before the answer. Within its time the server writes the
  task text; the session reads with no dialog what it can read with no
  dialog, rules the owner pre-allowed in the harness apply to granted tasks,
  and the mode is a report, not a lock. The machine shows a notice when it
  accepts a grant and when a grant ends. A signed submit stays valid on every
  binding at all times.
- **A revision is published when its sink acknowledged it.** A carrier counts
  a revision as published only after the sink confirms that it committed that
  revision or a newer one. Until then the revision stays owed and the
  reconcile sweep offers it again.
- **Activity divergence is acceptable for a cache, never for execution
  truth.** The live activity projection may lag or differ from the harness's
  own view; it is a convenience. Admission, cancellation and completion are
  decided from native evidence and the durable record alone, and a
  divergence in the projection never authorises a dispatch or a cancel.

### Carriers

The default carrier is the AMQ mailbox. `/amq-remote` binds this session's
AMQ handle. A Buzz direct message arrives as an AMQ message from `buzz`, and
the agent's `amq reply` is the answer that the machine agent posts on that
channel. No wake and no Stop hook are required.

Committed-declaration launch, named and reboot resume, and `amq team new`
also bind live seats when the machine has an enrolled machine-agent
credential. The owner detach stays authoritative. Their mailbox route carries
owner messages and replies, and approval dialogs reach the phone when the
seat's harness supports remote approvals. Launch records only the proven live
seat process holder, harness, conversation, working directory, and configuration
directory it knows exactly; session mirroring works after `mirror on` (the
mirror finds the record through the proven holder or the Pi bridge), and
`amq-remote attach --self` is needed when launch reports `unavailable` (without
a proven holder, launch writes no binding) or when the mirror has no record for
the session.

`--native` drives the exact native session through `amq-remote`. Claude needs
the Stop hook on that path.

One machine agent per machine runs inside `amq-remote serve` with its own
key and one owner-signed grant. A session starts in agent-to-human mode:
the owner gets the agent's questions, results and blockers, and approval
dialogs, without every turn. Full remote control (every turn mirrored) is an
explicit `mirror on` choice. A stored mode survives re-attachment; a binding
with no stored mode defaults to mirror off. The mode belongs to the binding
name.

It makes each private channel:

- **Machine agent.** The agent makes a private channel for each live
  session, adds the owner, and mentions them. A session with a mailbox
  binding and a native binding has one channel, the mailbox binding's. A
  message reaches a session only from that session's active channel, and
  only when the owner signed it. The route is relay, machine key and
  channel, and the session the channel names must still have the identity
  the channel was made for. A create whose outcome is unknown is never
  repeated: the agent chooses the channel id and records it before it signs
  the create, so it finds the channel that the create may have made; the
  owner's `amq-remote channel reset` is the only way to allow another. When
  a binding is gone or its session ended, its channel stops taking messages
  before it is archived; when the same session binds the name again, its
  channel is unarchived.
- **Route state.** An active route sends and takes messages only while
  the channel's relay-signed state is sound. A channel that is archived or
  public, an owner who is not an admin of it, or a machine agent that is not
  its owner suspends the route, with the reason. When the state shows every
  required fact again, the route works again, and turns that ended while it
  was suspended are not posted. AMQ never undoes the owner's change on the
  relay.
- **Name.** A binding's name belongs to its session identity: the clean
  root and handle for a mailbox, or the harness, root and working directory
  for a native session. The same session gets its name back, and its
  channel again unless the owner detached it. A different session never
  takes that name, even after the first one ended: a removed binding leaves
  a tombstone that keeps the name, and the new session gets the next free
  `<name>-N`.
- **Grant.** The owner's signed grant lets the agent key act as the owner's
  Buzz agent for every event kind until the signed end date. The key is in
  `~/.amq/remote/machine/`. The owner's key stays in the `amq-owner-sign`
  process in the owner's own terminal. A copied agent key and grant stay
  valid until the end date; only removing the agent's access on the relay
  ends them earlier.

A link is the carrier to a server the user linked with `amq-remote link add`.
The machine dials it (`wss://`, `ws://` only to loopback) and answers only
the server id it pinned at linking. A link identifies the machine: its device
key and store live in one root, the machine root `~/.amq/remote/root` unless
`--root` names another, and only that root's endpoint dials it. A revision
counts as published only after the server acknowledged that it committed it;
until then the store owes it.
The link's sink is its creator host, `link-` and 16 hex digits of the device
key's hash. Removing the link, or a server revoke, retires the sink: its
device key is deleted and its records settle without network.

An agent on a linked machine calls the server's tools through the endpoint,
never with a token of its own: `amq-remote mcp --link NAME` is a stdio MCP
server for MCP clients, and `amq-remote link call TOOL --args JSON [--wait]`
serves scripts and agents without MCP. Both reach the endpoint over the local
socket's versioned `link.v1` operation, whose limit covers the complete
record (a 4 MiB frame plus 64 KiB of envelope) and whose read deadline is the
wait plus 10 s; every other operation keeps its 1 MiB and 30 s. A call carries
a durable key, printed before it is sent, and `link call resume KEY` reads the
same call again after a client lost its answer. Busy means "try again", and a
write that waits for the owner returns at once with where to decide.

The relay below — `share`, a body key, and per-kind grants — is an advanced
path. It is not how a session is connected. The relay enforces the owner
signature and, when it implements NIP-OA time bounds, the grant expiry; it
does not enforce `kind=` conditions at admission, so per-kind limits are the
endpoint's own restraint.


### Buzz surfaces

On the relay `share` path, the companion holds one owned body key per shared
session. The human owner attests the key with a NIP-OA `auth` tag
signed from their own Buzz identity. Activity is published as NIP-AO kind 24200 observer frames.
Assistant text is an `acp_read` frame whose payload is a genuine ACP
`session/update` line, with projection provenance in that line's extension
metadata. `session_resolved`, `turn_started`, and `turn_completed` use the
Desktop lifecycle payloads. Buzz Desktop renders those kinds unchanged.
Requests and results are a DM thread between the body and the owner;
reactions carry typed commands. A pending approval is its own message in
that thread: ✅ on it approves and ❌ rejects, and the message is edited with
the resolution. No Buzz client change is required.

## Kill-list amendments

Unchanged: `amq` gains no network listener; AMQ never holds a human's Buzz
nsec; prompt text never selects an executable, root, argv, or environment.

Clarified: a companion may hold a body key that the human owner attests. The
body key signs the companion's own events only. The companion runs as a
separate process beside `amq`, as `amq-keepalive` and `amq-bridge` do.

## Consequences

- Codex is the strongest first adapter: the shared app-server daemon fans
  every notification out to every connection, `turn/start` returns a turn
  id, and `turn/interrupt` works from a second client. `turn/start` on a busy
  thread silently joins the running turn and drops the new text, so the
  adapter checks status inside the admission boundary and, for an idle
  `turn/start`, admits only after our own `userMessage` item (keyed by
  `clientUserMessageId`) confirms the text landed; an unconfirmed turn is
  refused, never admitted.
- pi attaches through the pi-bridge, a pi extension that owns the input
  boundary inside the pi process and exchanges request, receipt, and event
  files with the adapter. Because pi's `sendUserMessage` cannot report its
  own rejection, the pi adapter's evidence class is `submitted`, never
  `admitted`, and it leaves a record `uncertain` rather than `rejected` when
  it retains nothing.
- Claude Code has no supported exact-turn interrupt for an independently
  running interactive session. The mailbox carrier does not use one: the
  agent's reply is the answer. Native submit into Claude is live-verified;
  its completion needs the Stop hook; cancel is unsupported. See the
  [compatibility manifest](remote-compat.md). A session-wide abort is not
  exact cancellation.
- The request contract does not include native Buzz panels. Terminal
  Watch and Decide exist only where a harness advertises them (invariant 5).
- The Claude Code cross-session socket wire format is not published upstream;
  [the compatibility manifest](remote-compat.md) pins the observed format.
