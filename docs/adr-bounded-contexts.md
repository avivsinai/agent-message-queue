# ADR: One repository, bounded contexts

## Status

Accepted.

## Decision

The bus and all its companion programs live in one repository and ship in one
release. All except `cmd/amq-link` share one Go module; that one has a module of
its own, which keeps its network libraries out of the other programs. The
board, the host move, remote control, the host bridge, the door, chat watch, owner notifications,
the ACP companion, and keepalive do not move to repositories of their own. The
swarm bridge stays a part of `amq`.

Safety and approval code decides this. Every program that writes a queue must
obey the same pause gate. The board answers harness dialogs, checks owner
proof, and records permission decisions with the code that remote control and
the `amq` command use. The host move reads launch state and pins its peer with
the code that wrote them. A separate repository would need a second copy of
these rules, and two copies of a safety rule can disagree.

The small companions stay for a simpler reason. A separate repository needs its
own self-upgrade, signing, and package formula. Here they share the ones that
the bus already has.

The consequence is that no repository border separates the concepts. This
document and an architecture test draw the borders instead.

## Context map

A bounded context is one concept with its own words, state, and packages. The
[layers](adr-factory-layer.md) say in which direction imports point. The
contexts say what belongs together inside and across those layers.

In the state column, `<root>` is a queue root and `<seat>` is
`<root>/agents/<handle>`. The column names the main paths that the context
writes.

| Context | Responsible for | Its words | State it owns | Program or command |
| --- | --- | --- | --- | --- |
| Messaging | Delivery, threads, routing, receipts, presence. This is the bus. | **Root**: one queue directory. **Handle**: the name of a mailbox in a root. **Thread**: messages that share a thread ID. **Receipt**: the consumer's record that it drained or dead-lettered a message. **Door**: the server that gives a hosted agent one mailbox. | `<seat>/` mailbox folders, `<root>/meta/config.json`, `<root>/extensions/thread-turn-cache/`, `<base>/meta/session-archive/`, `~/.amq/door/` | `amq send`, `amq drain`, `amq thread`, `amq-door` |
| Workspace | Git worktrees for seats. | **Plan**: the path, action, and pinned base of one worktree. **Prepare**: make the plan without a write. **Verify**: check the plan again and create the worktree when that is authorized. | Linked Git worktrees; no AMQ folder | None; other contexts call it |
| Host services | What any long-running program needs from the host: self-upgrade, login services, process cleanup, desktop notices, the delay before a restart. | **Safe point**: the moment a program may replace itself. **Unit**: one login service definition for launchd or systemd. **Version store**: the copies that long-running programs run from on macOS. | `~/.amq/state/versions/` on macOS | `amq upgrade` |
| Seat launch | Starts and identifies one harness seat, and recovers a launch. | **Seat**: one agent position with a handle and a harness. **Binding**: the committed record of a launched session. **Journal**: the record written before a terminal is created. **Trust**: the owner's confirmation of a launch declaration. | `<root>/meta/launch/`, `~/.amq/launch-roots/`, `~/.amq/state/launch/` (launch trust; a host that still has the older `launch` folder in its platform state directory keeps it there), the identity stores such as `~/.amq/claude-sessions/` | `amq launch`, `amq coop exec` |
| Wake and keepalive | Tells a seat that mail waits, and keeps that notifier attached. | **Wake**: the process that notifies one seat. **Doorbell**: the text or signal that starts a turn. **Cohort**: the unread messages that one doorbell covers. **Target**: the injector that a wake uses. | `<seat>/.wake.*`, `<seat>/receipts/notification-attempts.jsonl`, `~/.amq/keepalive/` | `amq wake`, `amq-keepalive` |
| Remote control | Lets the owner reach a running session from another client. | **Attach**: serve a session that already runs. **Remote binding**: the consent record of one served session. **Request**: one remote work item with an identity and a result. **Dialog**: a harness question that is open for an answer. **Link**: the connection to a linked server. | `<root>/extensions/remote/`, `<seat>/extensions/remote/`, `~/.amq/remote/` | `amq-remote`, `amq-owner-sign` |
| Host bridge | Carries messages and agent lists between two hosts. | **Trusted host**: a remote host whose signing key this root holds; commands name it with `--peer`. **Pairing**: the signing key and the exchange key of a trusted host, with the local handles that it may write to. **Transfer record**: the signed unit that carries one message in an exchange. **Envelope**: the signed file that `apply-file` reads. **Alias**: a `<host>/<agent>` address that the receiver publishes. **Dial**: the operator's saved transport command. **Exchange**: one two-way byte stream between the adapters of two hosts. **Transport ID**: the name of a host's transport key, which signs no message. **Link**: the local entry that lets one trusted host use the mail and agent list services of one queue. **Companion**: the `amq-link up` process of one user. **Courier**: the `amq-bridge up` process of one queue. **Setup offer**: the public line that two operators exchange to make a pairing and a link. **Invitation** is a private, single-use line for pairing one queue through a pinned relay. The **issuer** is a relay member allowed to invite. The **guest** is the peer it admits for circuits to that issuer. | `<root>/bridge/`, `~/.amq/bridge-dial/`, `~/.amq/link/` | `amq-bridge`, `amq-link` |
| Host move | Moves a queue and its worktrees to another host. Also owns the pause gate for every writer. | **Slot**: one registered environment that can move. **Gate**: the open or closed state that admits writers. **Fence**: the check that stops an unadmitted write. **Transaction**: one side of one transfer. | `<root>/meta/zap/`, `<root>/meta/zap-binding`, `~/.amq/zap/slots/`, the control directory of the slot | `amq-zap` |
| Action policy | Decides one-way actions and remembers approvals and permission answers. | **One-way action**: a tool call that the policy guards. **Decision**: allow, ask, or deny for one call. **Approval**: owner evidence bound to one exact call. **Pattern**: a redacted group of equal permission prompts. | `extensions/actiongate/` and `extensions/permlearn/`, below `<root>` or, for a session without a queue root, below `~/.amq/`; `~/.amq/gate-decisions.jsonl` | `amq gate`, `amq permissions` |
| Owner instructions | Keeps the owner's words with their evidence, and lists the requests that wait on the owner. | **Event**: a raw capture, which is not an instruction. **Capture**: the opt-in recording of one native terminal. **Promotion**: the explicit step from event to instruction. **Display alias**: a short stable name for a message ID. **Owner request**: an open question, review request or todo owed by `user`. | Owner messages in the `user` mailbox, `<root>/agents/user/remote-files/` (pictures), `<root>/extensions/instructions/`, `<seat>/extensions/instructions/`, `<root>/meta/display-aliases.json` | `amq instruction`, `amq owner list`, `amq owner answer` |
| Usage | Collects what harness accounts report about plans and spend. | **Fact**: one observed value of one account, with its evidence. **Window**: one plan window as the provider reports it. **Failure**: a collection error kept as a value. | `~/.amq/usage/` | `amq-board`, cost view |
| Owner notifications | Sends an empty push when a new request waits on the owner. | **Subscription** connects one browser to a push service. | `~/.amq/push/` | `amq-push` |
| Chat watch | Turns replies in an external chat into AMQ notices. | **Reader**: the operator's read-only command. **Watch**: one followed conversation. **Cursor**: the position up to which replies were handled. **Tick**: one poll. | `<root>/extensions/chat-watch/` | `amq-chatwatch` |
| ACP companion | Speaks the Agent Client Protocol for AMQ. | **Cockpit thread**: the durable thread behind an ACP session. **Turn**: one prompt that is open until its first outcome, such as a reply, a cancel, a disconnect, or the timeout. **Host mode**: an ACP agent that runs as a mailbox participant. | `<root>/meta/acp/`, `<seat>/outbox/acp-events/`, `<seat>/extensions/acp-host/` | `amq-acp` |
| Board | Shows the fleet's work and takes the owner's answers. | **Card**: one unit of work with its evidence. **Source**: a read-only origin of facts. **Snapshot**: the published state that views read. **Station**: one seat as the board observes it. | `<root>/extensions/board/`, `<root>/extensions/teams/`, `~/.amq/board/` | `amq-board` |
| Flow planning | Computes deterministic work advice and estimates without reading or writing fleet state. | **World**: all observations at one input time. **Plan**: the indexed moves, waits, stage estimates, and unknowns derived from a world. **Move**: one advised build, review, repair, or wait with its reason. | None; callers own all input and output state | None in this slice; factory callers |
| Dispatch and team | Assigns work items, records declared teams and provides read-only agent lists to local and paired callers. | **Item**: one unit of work with a local thread. **Opener**: the message that starts one assignment. **Land**: merge a reviewed head and finish the item. **Team record**: the declared seats of one session. | `<root>/extensions/dispatch/`, `<root>/extensions/amq-team/`, `~/.amq/who/` | `amq dispatch`, `amq team`, `amq who --all` |
| Swarm bridge | Connects a seat to a Claude Code Agent Team. | **Agent Team**: the harness's own team and task list. **Member**: a registered participant. **Bridge**: the process that turns task changes into messages. | `meta/swarm-bridge/` in the base root | `amq swarm` |

AMQ never deletes an archive under `<base>/meta/session-archive/`; the owner does.

The host bridge owns `amq-bridge`, `amq-link`, `internal/commanddial` and
the packages below `internal/bridge`: `xferv3` holds transfer records,
pairings and signed agent lists; `link` opens an exchange for one queue;
`linkipc` holds the companion settings and local sockets.

Dispatch and team owns `internal/inventory`, which builds the agent list.
Messaging owns `amq-door`, which runs the installed `amq` for each tool and
takes no part in an exchange.

## Rules

1. Layers point inward, as the [layer ADR](adr-factory-layer.md) defines.
2. A package belongs to exactly one context.
3. A context has published and private packages. Any context may import a
   published package. Only the same context and its own programs may import a
   private one. A package is private unless another context needs it.
4. One context owns each state path. Another context changes that path through a
   published package of the owner or through the `amq` command.
5. A new companion adds its row here and its entry in the test in the same pull
   request.
6. A safety or approval rule has one implementation. Another context calls it
   and does not copy it.

Some paths have more than one writer by design. The
[pi bridge protocol](pi-bridge-protocol.md) assigns the subfolders of
`<seat>/extensions/pi-bridge/`: the wake publishes doorbells and urgent-steer
requests, remote control writes requests and cancels, and the pi extension
writes the answers and the evidence. The wake's dialog marker,
`<seat>/.wake.dialog`, is also written by `amq coop exec` at launch and, in a pi
seat, written and removed by that extension. Some contexts keep state in the
mailbox folders of messaging: the wake its notification journal in
`<seat>/receipts/`, the ACP companion its events in `<seat>/outbox/`, and owner
instructions the owner messages in the `user` mailbox. Remote control also
leaves requests for the ACP host in `<seat>/extensions/acp-host/`. Seat launch
and `amq setup` write the handles of a session into `<root>/meta/config.json`
through `internal/config`, the bus package that holds its only writer. A
transfer replaces entries of a paused root, whichever context owns them.

## Enforcement

`internal/archtest/contexts_test.go` holds the only list of packages by
context. The test fails when:

- a package below the entry layer has no context, or has two (test support
  packages have none);
- a program in the list is not in the entry layer;
- a package under `cmd/` or in the entry layer is a program of no context;
- production code imports a private package of another context;
- an exception in the list is not needed any more.

An exception is an import that exists although it is wrong by design. Each one
has a reason beside it in the test. A program may import the private packages of
every context it is listed under.

The test reads imports only. It enforces rules 2 and 3, and the test entry that
rule 5 asks for. The layer tests beside it enforce rule 1. Review checks rules 4
and 6, and the row in the context map.
