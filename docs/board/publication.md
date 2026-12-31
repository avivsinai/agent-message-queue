# Board state and publication

*Architecture.*

`amq-board` reads published tasks for one AMQ project. An explicit `sync`
reads sources. Ordinary views read only the published snapshot. Model quality
and the served Usage view also read the project's stored usage answer for exact
cost. Without one they read the durable local history index, compact response
records, and journal. `--view cost` and
the full `--json` output also read the saved usage history. Exact response rows are limited
to settled-task seats and exclusive work windows. Unknown boundaries retain the
relevant conversation. Ordinary Usage hour buckets are unchanged. Response-only
cost reads do not build buckets, and their cache is keyed by its seat/window filter. Read paths never scan transcripts or
create history state. The board never claims a process is running, and it
claims a process has stopped only when doctor proves that the process of a
managed seat has ended; state words name evidence.

Throughout this guide, **fleet** means the agents working in one project,
**seat** means one agent seat in that fleet, **role** is what a seat does
(builder, reviewer, lead), **lead** is the seat assigning work, and **owner**
is the human. A **wake** is a notification delivered to a harness; a
**doorbell** is the harness-facing message that triggers a turn. **Beads** is
the tracker CLI `bd`; the board reads it but never writes it.

## Publication and recovery

The board resolves `base_root` and `base_root_id` through `amq env --json` and
binds that identity for the process lifetime. Sessions with the same canonical
base share `<base>/extensions/board/`. The extension contains a versioned JSON
snapshot with its journal, a recovery copy, immutable hash-addressed evidence,
and a writer lock.
The persistent host identity lives at `~/.amq/board-host-id` and is shared across
projects. A host mismatch requires recovery. Back up the whole extension and
keep it on one host's local filesystem.

Initialization is explicit. A read of a project with no board directory
names `amq-board sync --init` in its error. `amq-board sync --init` makes a
board, the owner's `amq setup --coordinator` makes one for a new hub queue, and
the owner's run of `amq team new` makes one after a question. A new board
names `amq-board serve` and, without a registered passkey, `amq-board passkey
add`. An
existing directory, missing initialized state, invalid identity, or
interrupted publication requires recovery. The board never
allocates replacement IDs from a cache miss or automatically restores a backup.
Restore a known complete extension only after reconciling acknowledged owner
corrections; an older backup can lack cancellations.

Source acquisition runs outside the lock. The watch compares each complete
source read against the published facts. If they are equal, only the atomic
`freshness.json` stamp advances: it is mode `0600` and contains
`{"generation":N,"at":"RFC3339","machine":{...}}`, naming the confirmed
generation, the pass time and the computer load that the pass read. Unchanged requests, beads files and stopped-goal journals retain their
published facts. Read views use the stamp to confirm viability and advance
request ages and Floor deadlines. `published_at` and `observed_at` date the
publication and the source measurement. JSON model and pane `confirmed_at`
names the latest matching confirmation. When doctor supplies exact unread
and presence timestamps, the board derives their ages at projection time.
Older readings count forward from the time AMQ measured them. A missing or
mismatched stamp leaves the publication time visible as stale. Source read
failures retain the last successful observation.

A watch holds the decoded state and a content hash of the committed snapshot
and journal. It reads the pair under the shared publication lock. An exact
match reuses the validated state. A changed pair is replayed and validated
before use, even if the generation is the same.

Publication reloads the latest state and retains owner corrections. Evidence
is written and synchronized before the snapshot references it. The snapshot
is synchronized, renamed, and its directory synchronized. The exclusive
publication lock covers the swap. An abandoned publication marker
after lock acquisition requires recovery. An uncertain publication stops writes.
Each publication appends its changes to `journal.jsonl` beside the snapshot, so
a refresh writes what changed, not the whole history. When the journal reaches
a quarter of the snapshot, the next publication writes a new snapshot: the
old snapshot and its journal are kept as `snapshot.backup.json` and
`snapshot.backup.journal.jsonl`, which together are the last generation before
the new snapshot, and `journal.jsonl` is removed once the new snapshot is
durable. Readers replay the journal over the snapshot; a journal that does not
continue the snapshot's generation one by one requires recovery.

An interrupted publication leaves `write-pending`. Run `amq-board recover`
from the project directory. It validates the marker and published files under
the publication lock, then prints the planned recovery without changing files.
Run `amq-board recover --yes` to apply that plan; add `--json` for machine
output. The plan names whether the journal is kept, truncated or removed.
An unknown marker, unreadable file, invalid identity, or journal that does
not continue the snapshot refuses unchanged with a typed reason.

For `journal append pending`, recovery accepts a verified missing, empty or
complete journal and removes only a trailing partial line. For
`new base pending: generation N`, it validates the installed snapshot alone.
Before removing a nonempty old journal, it requires the same bytes in the
recovery copy, replays that copy through the ordinary journal reader, and
requires its validated generation to be N-1. Without the installed base the
retained primary pair is itself validated through the ordinary reader and
kept only when its effective generation is exactly N-1. Invalid operations,
an unrelated journal, or missing provenance refuse unchanged. Every recovery path validates the retained
result's schema, identity and replayed state, checks the directory before
taking the writer lock and the live store identity under it. Retained
snapshot and journal files are synchronized before the directory is
synchronized and the marker is removed.

To restore the recovery copy, copy `snapshot.backup.json` to `snapshot.json`
and `snapshot.backup.journal.jsonl` to `journal.jsonl` (or remove
`journal.jsonl` when there is no backup journal).

The snapshot bound is 64 MiB, including 1 MiB reserved for coverage-only
publication; the evidence bound is 256 MiB. A publication past the snapshot
bound first prunes the oldest history that no task, suggestion, or withdrawal
holds, down to three quarters of the bound, and does not acquire those
messages again. Pruned ids are kept for 30 days after their messages'
creation; a message older than that which appears for the first time after a
prune is not acquired. A pruned message's dismissal, action cancellation, and request
labels go with it; tasks, their attachments, and task-level corrections stay.
Each new snapshot removes every evidence file that neither it, the recovery
copy, nor a pending retirement names, so pruned and abandoned evidence does not
count against the evidence bound. A refresh that would pass the evidence bound first publishes a new snapshot,
which removes the evidence nothing names, and measures again. Only named
evidence still past the bound prunes the oldest unheld history, by the bytes
over it, and publishes incomplete source coverage; the pruned evidence goes
at a later publication, and ingestion resumes. Evidence staged by a refresh
and removed by a new snapshot before that refresh publishes is staged once
more. If the snapshot is still at its bound, or nothing is left
to prune, ingestion stops and publishes incomplete source coverage;
identities and corrections are not evicted.
