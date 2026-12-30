# Team records

Board team views use these records to project declared teams. This package
owns record persistence, not board projection.

An orchestrator completes its staged launch, then calls
`team.EnsureRecord(root, record)`. The package never creates a worktree or
launches a harness. Worktrees use `internal/workspace`; execution uses the
staged managed-launch flow.

The schema identifies the team and source repository, the child queue session,
seat programs/models/worktree paths, and lifecycle timestamps. `Origin` is
`launched` or `declared`. An open launched record binds to the exact launch
subject digest. An open declared record has no launch subject and may retain
the valid, unique handles of an existing, unmanaged fleet. Declared seats
must be distinct and cannot use the reserved human handle. Missing origin on
an older record means `launched` in memory without rewriting that file.
Origin cannot change. Records are `open` or `closed`, with canonical UTC RFC3339 timestamps.
A launched follower may carry `role: "consultant"`. Its handle is
`<team>-consultant-N`, and its `worktree` is the project root used as launch
cwd, not an owned worktree. Mixed consultant/coder records validate each
numeric handle and worktree from its own value rather than array position.
Other per-seat roles are refused. Records without the optional role keep their
original shape and validation.
A closed record retains its seat declarations. The file does not contain
message text or a separate confirmation count.

## Declare an existing fleet

Declare a session whose agents already exist without starting or restarting them:

```sh
amq team declare --lead captain=opus --coder writer=gpt-astra collab
```

Every handle must be in the session or base roster. `agentidentity` supplies the
observed program and working directory from the roster root that declares the
handle. Use repeated `--program HANDLE=PROGRAM` and `--worktree HANDLE=PATH`
only to fill missing facts. Input that conflicts with a live identity is
refused. Known live roles must agree with the declared lead/coder role, and
coordinators cannot be declared as lead or coder. A missing identity record
needs all program and worktree facts in the input; no provider or path is
inferred.

Worktree symlinks are resolved. Dirty worktrees are valid, but the filesystem
root and home folder are refused. Each coder needs a distinct worktree. The
repository is the main worktree of the lead's Git repository, including when
the lead uses a linked worktree. Use `--repo PATH` when Git cannot derive it.
Each model must pass its program's launch-layer validation. The exact supplied
model string is stored; declaration does not normalize it.

`--file team.json` accepts the same record shape instead of seat flags:

```json
{
  "schema": 1,
  "name": "collab",
  "session": "collab",
  "lead": {"handle": "captain", "model": "opus"},
  "coders": [{"handle": "writer", "model": "gpt-astra"}]
}
```

The file may also supply `repo` and per-seat `program` and `worktree` facts.
It cannot supply timestamps, model history, or a subject digest. The command
refuses `--file` combined with seat flags. JSON must be valid UTF-8 and cannot
contain duplicate object keys, including case variants.

History starts at the record's declaration time and has no value before it.
An identical replay preserves the original timestamp and bytes. A later model
change appends history at that later change. Unmanaged fleets have no launch
binding, so task confirmation remains `declared_unconfirmed`; conversation and
usage evidence determine the displayed `k of n confirmed` count. Declaration
does not launch, adopt, or remap a seat.

## Construction and lifecycle

`NewRecord(Declaration)` validates an open declaration without writing it.
`EnsureRecord` refuses an open declaration when its child session has
`meta/launch/binding.json`, an unresolved or unreadable launch journal, or an
open executable launch ticket. It returns `ErrLaunchBindingExists` without
publishing a team record and preserves every recovery file. Refusals name an
applicable cleanup command when one supports the saved state. Other execution
state requires declaration in a new session because no cleanup command removes
it.
`CloseDeclaredRecord` closes only a declared record, keeps its model history,
and leaves harness and launch processes alone. Close still serializes with the
session lease when the session folder exists. If that folder is absent, close
writes the closed team record and keeps the base name reservation. Closing a
launched record names the two steps that end the team: `amq launch close
--session <session> --stop`, then `amq session remove <session>`.
`CloseRemovedRecord` closes a record of either origin. Only the session removal
calls it, after the archive rename; the removal refuses while a managed layout
or a launch journal exists, so no launch can resume the team. `amq launch close`
alone keeps the record open, because the layout can be resumed.
When the session folder is already gone, close names only the removal. For a
launched team that has ended, close changes nothing and says so.
The name of an ended team stays reserved: a launch and a new team with that name
are refused, and `amq team open` refuses an ended launched team. A declared team
opens again only after its session is created again. `EndedInProject` reports
that a record is closed, names the project, and has no session folder. Only then
may `amq team new` replace the declaration that the ended team left in the
project, and `amq setup` the root that its `.amqrc` selects.
`OpenDeclaredRecord` reopens a closed declaration through the same creation
lock, child lease, binding and recovery checks, reservation, and declaration
fact path as declaration. It changes only state and closure time under the
records lock and preserves unknown schema-1 fields. Opening a launched record
refers the owner to `amq launch --session <session> --resume-only`, until the
team has ended.
Every declared write also stores a launch-owned name reservation in the base
root under `WithSessionCreationLock`. The reservation survives child removal,
keeps open and closed names unavailable for launch, and is written before the
team record. Session-lease cleanup is registered before the base reservation is
written, and the base reservation is written before the child fact. Final model
history is validated and marshaled before either launch blocker is published,
so an oversized record leaves no fact, reservation, or team record. Ordinary
`AcquireLease` checks the base reservation under its interlock even when the
child fact or team record is missing after a failed publication. The shared
`CheckLaunchAllowed` preflight reads the same base reservation for plain
launch, public prepare, resume and dry-run, and board owner actions. Public Apply checks the reservation before publishing a
replacement child and before launching into an existing child. Declaration
recommends `amq launch close` only for a valid binding whose backend and agent
resources make it closable. Other binding state requires a new session.
`CheckLaunchAllowed` refuses both open and closed declared records because
this record model has no new-generation field. It does not adopt a declared
record or remap its seats. Declared records point to the launch-owned,
versioned `meta/launch/declared.json` fact through `declaration_fact`. Every
launch lease acquisition checks that fact before caller preflight or mutation,
including public `launchapi.Apply`. A missing fact allows pre-change teams to
launch without changing normal launch output; a present unreadable, invalid,
or wrong-version fact fails closed. Replaying an older declaration migrates its
missing record pointer and writes the sidecar without changing creation or
model history.

Declaration holds the child session's launch lease while checking recovery
state, atomically writing the mode-0600 declaration fact, and writing the
record. The fact is versioned and limited to 4 KiB. A busy lease refuses
declaration with `ErrLaunchBindingExists`; it never waits for the launch to finish. Launch
reconcilers, Apply, and seat replacement run their caller's preflight after
acquiring that lease, closing the declaration-versus-launch race. Closing a
declared record does not require the binding to be absent and does not stop
launch processes.

Each seat also has an additive `models` history, oldest first. Entries contain
`model` and a canonical UTC RFC3339 `since`. `EnsureRecord` initializes missing
history from `CreatedUTC` and appends one entry when a current seat model
changes. Declared lifecycle changes update only state and closure time.
Every seat class uses the same `record.seats()` iteration for identity
validation and model history. Callers cannot supply or rewrite history. Before this change, internal/team
refused every model change, so the reader can safely synthesize a legacy
record's initial declaration from
`CreatedUTC` in memory, without rewriting its file. No writer may change
`Seat.Model` outside internal/team. `ModelAt(seat, t)` returns the last
declaration in force at `t`, or `ok=false` before the first entry and for a
seat with no history. If entries have the same `since`, the later entry wins.
Stored history ends at the current model. Empty, corrupt, or non-monotonic
history returns unknown. An existing model cannot be cleared.

Records live under `<base>/extensions/amq-team/teams/<name>.json`. The writer
uses the existing delivery-root primitives to walk every directory without
following symlinks, locks the layer, and atomically writes mode-0600 files.
New directories and parent directories are synced before record publication.
Individual records are at most 256 KiB. Names, seats, paths, and lifecycle
fields are validated; control characters are refused. Unknown JSON fields are
ignored for forward compatibility within schema 1, but trailing JSON is an
error. The filename must match the record name.

Replaying an identical value succeeds. Current model changes append history;
an existing record with any other difference returns `ErrRecordExists`
unchanged. Invalid or unreadable content returns
`ErrRecordUnreadable` unchanged. Other filesystem failures retain their own
errors.

`team.List(root)` returns valid records in name order. `team.ReadAll(root)`
also reports each invalid or unreadable file in `Skipped`. Reading never
creates extension directories or repairs a record. See the
[extension contract](../../docs/adr-layer-extensions.md) for layer ownership.

## Scale dispatch eligibility

An owner can opt in one launched session at a time. Supply a complete, fresh
snapshot on stdin. Replace the example digest with the open team's
`subject_digest` from `amq team list --json` and use the observation's actual
RFC3339 time. The first apply fixes the pool membership and starts the dwell
clocks with all listed seats enabled.

```sh
amq team scale --plan --json < snapshot.json
amq team scale --apply < snapshot.json
```

```json
{
  "session": "alpha",
  "subject_digest": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
  "observed": "2026-12-30T12:00:00Z",
  "review": {"k_r": 4, "q": 1, "p": 2},
  "headroom": {"shared": [4, 3]},
  "seats": [
    {"handle": "alpha-1", "account": "shared", "status": "busy", "free": 1, "pinned": true},
    {"handle": "alpha-2", "account": "shared", "status": "idle", "free": 1}
  ],
  "ready": [
    {"id": "a", "kind": "build", "cost": {"alpha-2": [2, 2]}},
    {"id": "b", "kind": "review", "cost": {"alpha-1": [1, 2]}}
  ]
}
```

The caller supplies review capacity, current review inventory and committed
builds, plus a snapshot of spendable ledger headroom after guards and
reservations. Use integer units per window in a consistent order. A task lists
positive charges for compatible handles only. Planning spends a copy and
makes no reservation or assignment. Here F = max(0, max(2, 4) − 1 − 2) = 1.
The review spends [1, 2] first, leaving [3, 1]. The build needs 2 in the
second window and cannot fit. Only the busy pinned seat counts toward D.

Use at most 256 KiB, 128 distinct bound coders and 256 ready rows. Task IDs
count once. Reviews, fixes and unblocks precede builds. Within each class,
verified free parallel slots on busy seats precede idle seats, parked seats,
then parked seats marked `reserve`. Input order breaks ties. A parked seat
gets one initial slot. Each account, program, model and binding host group
counts the union of pinned, busy, starting and selected handles.

Only report `idle` for a clean, available seat with no running turn, open
obligations or pending PRs. Report `busy` for active work and count only
independent free workers in `free`. Status `starting`, `dirty` or `unmerged`
holds eligibility unchanged. Withhold the snapshot if facts are uncertain.
A parked busy seat drains existing work. A parked idle seat is drained.
Report `exited` only with positive evidence of graceful exit. Retirement is
informational. Quiet terminals supply no evidence. Scaling never launches,
stops, types into a terminal, changes trust or removes a worktree.

Preview writes nothing. Only an unpinned owner shell or the reserved user
can apply. Supply a newer sample less than 60 seconds old every minute.
Samples less than 60 seconds after an apply cannot advance timers. A gap of
120 seconds resets consecutive confirmations and continuous idle evidence.
Activation requires two funded samples, 15 minutes of dwell and at most one
addition per session every five minutes. Parking requires 15 minutes of dwell
and continuous idle surplus for 15 minutes. The child queue stores one locked,
atomically replaced mode-0600 checkpoint in `extensions/amq-team/scale.json`.
Parking blocks new dispatch assignments, moves to the seat and pull claims.
Existing deliveries can finish. Ordinary mail and harnesses remain available.
