# The bus, seat runtime, and optional factory

AMQ can carry a message between two agents with only a queue on disk. A
project can also coordinate several seats, each with a terminal, a working
directory, and a reviewer. These uses share the message protocol. A project
can adopt the bus without adopting fleet policy.

## Dependencies

The bus owns delivery, threads, routing, and receipts. Its packages import
only other bus packages within the module. The seat runtime handles the launch,
wake, identity, and terminal of one harness seat. The factory coordinates
work across seats. The fleet board and swarm integration belong there.
Dependencies point inward. The runtime can use the bus, and the factory
can use both. The CLI and command binaries wire these parts together.

A layer holds several concepts. The [bounded contexts](adr-bounded-contexts.md)
name each one and say which of its packages other contexts may import. That
document also says why the companion programs stay in this repository.

The workspace package is a tool available to the outer layers. It owns Git
worktree operations, including the read-only queries used for diagnostics.
It can use bus primitives such as filesystem identity. The board may query
the repository through its read-only runner and display workspace facts
from launch state. The workspace package owns tree mutation. The factory assigns work items to seats through `amq dispatch`.
The lead or authorized reviewer initiates PR landing through
`amq dispatch land`. AMQ never merges on its own. Decomposition and
priority belong to the lead seat or orchestrator.

## Flow planning

`internal/plan` computes a deterministic fleet plan from a JSON-serializable
`World`. It owns the duration and reviewer estimates, assignment preferences,
move reasons, and explicit unknowns. It reads no files, clocks, processes, or
random sources and imports no board or dispatch package. Time and every other
observation are inputs. The package computes advice only; a caller displays or
executes the resulting moves.

`internal/planstore` keeps the last `World` and its `Plan` in
one file, `<base root>/extensions/plan/plan.json`, so that readers need neither
the board's private state nor a second calculation. The background sync of the
board is its only writer and replaces the file in one rename. After a watch
publication, one coalescing worker computes the plan outside the publication
path; a newer publication replaces pending work, and shutdown drains the
worker. The store refuses an older generation and a plan of another project.

## Dispatch and the tracker

The bus keeps the dispatch obligation-reducer primitives (`format/dispatch.go`
and `thread/dispatch_finish.go`) because the obligation reducer is a bus rule
and an optional hook a caller can omit is worse than two dispatch names in the
bus. The bus also keeps the `dispatch` field on `route.Amqrc` because `.amqrc`
is one file with one struct and one parser, and a second parser for one field
adds a concept and setup risk without user benefit.

Dispatch is the factory’s first write into an external tracker. It updates an optional
Beads card on assignment, reassignment, and completion. Use `--tracker none`
for a brief without a card. The board reads tracker and pull request state.
Dispatch uses the same GitHub source to verify a merged pull request. The
opener message ID identifies each assignment generation. Move and finish retries
name that opener with `--expect`. The board supplies it from the displayed
assignment. Cleanup keeps work-item threads so dispatch history survives mailbox
retention. A completed assignment requires `assign --reopen` to start again.

A tracker card already in progress with a different assignee prevents a new
assignment in a queue with no open request unless the caller chooses `--reopen`.
Assignment and move compare the tracker status and holder read by dispatch;
Beads refuses the write if another queue changed either fact first.

A local seat other than the builder can run
`amq dispatch land <item> --pr <number> --head <full-commit> --json`.
A seat other than the requester or `user` needs a PR linked to the item
through the tracker card or a `Bead: <item>` trailer. The same rule applies
to `dispatch finish --pr`. For finish, the original requester keeps requester
authority across an owner move. An explicit reopen starts a new assignment.
The independent review for landing belongs to the item thread or answers a
builder handoff for that item. Use a structured verdict,
a first line of `GO <full-commit>`, or a `go` label on a handoff for that
exact commit.
A later hold or changes request on the head requires the reviewer to clear it.
After a base change, landing waits ten seconds and checks the evidence again
before its single retry. After verifying the merge, `land` attempts to
fast-forward the shared checkout. If the sync fails, `land` records the
reason in `landing.sync_error` and still runs finish.
It verifies the resulting branch and HEAD again. If another actor switched the
branch between validation and the fast-forward, the landing reports the
identity mismatch; it does not roll back the completed forward.

Workspace Git commands remove inherited `GIT_*` and `SSH_ASKPASS*` overrides.
Ordinary process entries such as `HTTP_PROXY` and `HTTPS_PROXY` remain.
They disable hooks, filters and other ordinary repository-execution channels.
They do **not** scrub all local transport configuration: the selected
repository's configured remote URL, SSH command, proxy or credential helpers,
include-files and their executable paths are trusted inputs and can run during
a fetch or push. Keep those settings within the same owner and repository
trust boundary as launch. AMQ does not make an untrusted repository's local
transport configuration safe to execute.

## Workspace boundary for launch

A seat worktree declaration belongs to the public launch specification.
When configured, launch calls `workspace.Prepare` to
resolve the pinned base and produce the path, action, and filesystem
identity. Workspace operations use a scrubbed Git environment and refuse
foreign, locked, shared, or symlinked paths. Launch records the prepared
facts in its journal. Apply calls `workspace.Verify` on those facts
before starting the harness. Both the CLI and the public launch API use this
single Prepare/Apply path. With no worktree declaration, launch uses the
existing directory and produces the same plan and digest.

## Boundary for optional action policy

A gate takes action facts and a configured policy and returns allow, ask,
or deny. A harness adapter translates its pre-tool event into facts and
maps the result to the harness's own decision. Claude's PreToolUse hook and
Pi's tool_call hook are the adapter boundaries. An ask opens the native
dialog, which the owner can answer at the terminal or through AMQ Remote.
Each call receives its own decision, including a changed action after an
earlier approval. An approval applies to that call. The policy function is independent of
remote control and needs no per-attempt record. The board can show the existing dialog.

A gate requires an installed policy and a pre-tool adapter. Without a
policy the harness keeps its usual behavior. A seat without a supported
adapter is reported as ungated. The workspace and gate boundaries define
where optional features belong; their availability depends on the installed
release and harness.

## Enforcement

The architecture tests assign each module package to a layer and check
production imports, including platform-specific files. They reject outward
edges from the bus, a runtime dependency on factory policy, and a workspace
dependency on the runtime or factory. A production source scan confines
direct Git commands to the workspace package and the board's read-only
queries. The command dispatcher stays reachable only from the AMQ binary.

A second test keeps the borders between concepts inside and across the layers;
see [bounded contexts](adr-bounded-contexts.md#enforcement).
