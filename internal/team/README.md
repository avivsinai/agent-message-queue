# Team records

Board team views will use these records to project declared teams. There is no
standalone team-listing binary and no board projection in this package.

An orchestrator completes its staged launch, then calls
`team.EnsureRecord(root, record)`. It never asks this package to create a
worktree, launch a harness, or close a team. Worktrees use `internal/workspace`;
execution uses the staged managed-launch flow.

The schema identifies the team and source repository, the child queue session,
seat programs/models/worktree paths, and lifecycle timestamps. An open record
binds to the exact launch subject digest. It does not contain message text.
Records are `open` or `closed`, with canonical UTC RFC3339 timestamps. A closed
record retains its seat declarations.

Each seat also has an additive `models` history, oldest first. Entries contain
`model` and a canonical UTC RFC3339 `since`. `EnsureRecord` initializes missing
history from `CreatedUTC` and appends one entry when a current seat model
changes. Current model is the only mutable field; callers cannot supply or
rewrite history. Before this change, internal/team refused every model change,
so the reader can safely synthesize a legacy record's initial declaration from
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
