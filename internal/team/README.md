# Team records

Board team views will use these records to project declared teams. There is no
standalone team-listing binary and no board projection in this package.

An orchestrator completes its staged launch, then calls
`team.EnsureRecord(root, record)`. It never asks this package to create a
worktree, launch a harness, or close a team. Worktrees use `internal/workspace`;
execution uses the staged managed-launch flow.

The schema identifies the team and source repository, the child queue session,
seat programs/models/worktree paths, and lifecycle timestamps. `Origin` is
`launched` or `declared`. An open launched record binds to the exact launch
subject digest. An open declared record has no launch subject and may retain
the valid, unique handles of an existing, unmanaged fleet. Declared seats
must be distinct and cannot use the reserved human handle. Missing origin on
an older record means `launched` in memory without rewriting that file.
Origin cannot change. Records are `open` or `closed`, with canonical UTC RFC3339 timestamps.
A closed record retains its seat declarations. The file does not contain
message text or a separate confirmation count.

`NewRecord(Declaration)` validates an open declaration without writing it.
`EnsureRecord` refuses an open declaration when its child session has
`meta/launch/binding.json`, returning `ErrLaunchBindingExists` without
publishing a team record. An unreadable binding also fails closed.
`CloseDeclaredRecord` closes only a declared record, keeps its model history,
and leaves harness and launch processes alone. Closing a launched record
refers the owner to `amq launch close --session <session>`.
`CheckLaunchAllowed` must run before launch side effects. It refuses both open
and closed declared records because this record model has no new-generation
field. It does not adopt a declared record or remap its seats.

Declaration holds the child session's launch lease while checking the binding
and writing the record. A busy lease refuses declaration with
`ErrLaunchBindingExists`; it never waits for the launch to finish. Launch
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
