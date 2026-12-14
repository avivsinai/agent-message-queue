# amq-zap

`amq-zap` moves dirty Git worktrees between directories or hosts. One
artifact file carries, for each exported worktree: the committed HEAD, the
index snapshot as a tree object, and the byte sidecar of every working file —
staged, unstaged, untracked, symlinks, and paths that are absent on disk.

The workspace codec design (membership, refusal list, artifact shape) is the
worktree section of the AMQ workspace spec.

## Commands

```sh
amq-zap worktree export --repo DIR [--worktree PATH ...] FILE
amq-zap worktree import --repo DIR [--worktree ID ...] [--at ID=PATH ...] FILE
```

Both commands accept `--json` (manifest on stdout). Flags come before the
artifact path. zap moves linked worktrees; the main checkout stays and is the
anchor. An empty selection selects every registered worktree. Export
prints each worktree's id next to its path; on import, `--worktree` selects
ids or recorded paths, and `--at ID=PATH` places a worktree at a different
repository-relative path than the one it was recorded under. The import
summary prints each worktree at its actual destination path — the `--at`
placement, not the path recorded in the artifact.

`amq-zap --version` prints the build version and exits 0. A usage error —
unknown command, missing flag, or a malformed `--at` value — prints the
usage text and exits 2.

## Registered slots

```sh
amq-zap slot add ENV --root R --workspace DIR --control C --peer HOST
amq-zap slot list [--json]
amq-zap slot remove ENV [--json]
```

A slot records the queue root, workspace, private control directory, and
pinned peer host. The host-local index is `~/.amq/zap/slots/ENV.json`; the
full record is `C/slot.json`. The root, control, and workspace paths are
canonicalized at registration. Adding an existing environment returns
`SLOT_EXISTS`; loading a slot whose root identity changed returns
`SLOT_MOVED`.

Removal requires an open gate and no transaction in flight. It removes only
the index and slot record. The queue root, gate binding, and completed
transaction history remain. Slot commands are supported on macOS and Linux.

## Artifact

One tar file, three member kinds:

- `manifest.json` — the table of contents; its digests bind the bundle and
  every sidecar byte;
- `bundle.pack` — a Git bundle carrying transaction-private
  `refs/amq-zap/<tx>/<id>/{head,index}` refs (removed from the source again
  before the export finishes);
- `sidecar/<id>/<path>` — the working bytes, with one symlink entry per
  symlink.

## What does not move

Stashes, upstream settings, non-sample hooks, ignored paths, and anything
outside the selected worktrees stay behind. The export lists them in the
manifest's `omitted` array.

## Refusals

Every command fails closed: nothing is written until every check has
passed, and a failure during the import removes the worktrees, branches,
refs, and staging it created. Each refusal is one typed line, prefixed with
its code, and exits 6 (`AMQ_ZAP_*`). A malformed `--at` value is not one of
these: it is a usage error and exits 2 (above).

| Code | Condition |
| --- | --- |
| `NOT_A_REPOSITORY` | path is not a Git repository, or is a linked worktree rather than a root |
| `NOT_A_WORKTREE` | selected path is not a registered worktree |
| `DUPLICATE_WORKTREE` | path selected twice |
| `MEMBERSHIP` | the export scope holds an AMQ root, `.amqrc`, or `.amq/launch.json` |
| `MERGE_IN_PROGRESS`, `REBASE_IN_PROGRESS`, `CHERRY_PICK_IN_PROGRESS`, `REVERT_IN_PROGRESS`, `BISECT_IN_PROGRESS` | in-progress Git state |
| `SPARSE_CHECKOUT`, `SHALLOW_CLONE`, `PARTIAL_CLONE` | partial working tree or history |
| `CLEAN_SMUDGE_FILTER`, `LFS` | filter drivers (content is not portable through them) |
| `SUBMODULES` | `.gitmodules` present |
| `ASSUME_UNCHANGED`, `SKIP_WORKTREE` | index bits that hide working bytes |
| `INTENT_TO_ADD` | `git add -N` entries; commit or unstage them |
| `NESTED_REPOSITORY` | an embedded repository below the worktree root |
| `UNSUPPORTED_FILE_TYPE` | fifo, socket, device, or Git index mode outside 100644/100755/120000 |
| `TOO_MANY_FILES` | more than 200,000 selected files |
| `WORKTREE_CHANGED` | a file changed while the artifact was written |
| `DEST_EXISTS` | the destination already holds that worktree path, or the path is a registered worktree |
| `BRANCH_CONFLICT` | the recorded branch exists at a different commit or is checked out in another destination worktree |
| `DIGEST_MISMATCH` | manifest digest does not match the bundle or a sidecar byte |
| `SECRET_MATERIAL` | the bundled history contains a bridge identity or host id file at any depth |
| `IMPORT_IN_PROGRESS` | another import holds the destination's lock |
| `NAME_COLLISION` | two selected paths the destination filesystem cannot distinguish (case folding or Unicode) |
| `ARTIFACT_CORRUPT` / `ARTIFACT_UNREADABLE` / `ARTIFACT_UNWRITABLE` | the artifact is damaged, unreadable, or its path unwritable |
| `NOT_IN_ARTIFACT` | a selected id or path is not in the artifact |

## Environment

The export never writes the user's index, branches, or user refs. The import
creates worktrees detached at the bundled HEAD inside a private staging
directory under the destination's git dir, restores the index through a
temporary index file, and writes the sidecar bytes with digest and size
verification, never through a symlink. The artifact appears at its path only
when complete (written to a temp file first), and a lock file
`.git/amq-zap-import.lock` exists only while an import runs.

## Save a paused queue and inspect an offline copy

Use an explicit family base, even when you only need one session. Stop external writers, companions and wake before pausing. A pause controls AMQ writers only. Use a private control directory (mode `0700`). Keep the queue and control directories separate from each other and outside any worktree you plan to transfer. A root operation checks for nested worktrees, including linked worktrees. It cannot check a separate Git export.

On the source, choose a new file outside both directories.

```sh
amq-zap pause --root "$source"
amq-zap root export --root "$source" queue.tar
```

Transfer the file separately. Protect it like the original mail. Compare the printed digest with the source digest through a trusted channel. The digest identifies the manifest and does not authenticate its author.

On the destination, use a separate registered slot with no mail, timers or roster entries. Import checks a private copy and keeps the verified tar offline. It never extracts members, routes mail, installs a queue or grants authority.

```sh
amq-zap pause --root "$destination"
amq-zap root import --root "$destination" queue.tar
amq-zap status --root "$destination" --json
amq-zap root discard --root "$destination" --digest "$digest"
```

Export leaves the source closed with reason `manual-pause`. Import leaves the destination closed with reason `staged`. Status shows the digest and `importing`, `complete` or `discarding`. Repeat an interrupted import with the same file, or discard with the recorded digest. Repeat an interrupted discard with that digest. Discard removes only the offline copy and its journal. The family remains paused until an explicit `amq-zap resume --root B`. A slot with no stage reports `no-stage` on discard.

The uncompressed v1 tar starts with `manifest.json` and contains one regular `blobs/<sha256>` member for each distinct digest in sorted order. The manifest lists the source environment and incarnation, logical roots, mailbox membership and sorted entries with lengths and hashes. Message origins retain mailbox, leaf, ID, namespace, host when known, addresses and any capture namespace. The manifest and each record are limited to 16 MiB. Each root command accepts `--json`. Exit 2 means invalid usage, 6 means action required and 1 means unexpected I/O failure.

| Queue state | Export behavior and remedy |
| --- | --- |
| Inbox new and cur, sent mail, empty mailboxes | Copy exactly. Cur remains history even without a receipt. Reconcile conflicting claims first. |
| Receipts, follow-up and news timers, legacy acknowledgments | Copy settled records. Resume for receipt repair if any receipts are pending. |
| DLQ new and cur | Copy settled envelopes without moving them. Resolve pending or indeterminate retries with the owning tool. |
| Roster | Only a plain roster is portable. Use a separate plain-roster slot if local policy or extra fields exist. Keep policy intact. |
| Pending pull, removal, launch or uncertain wake | Finish the operation or retire wake before pausing. |
| Teams, durable board records, chat watches or remote files | Keep the family on its host until the data can be represented. |
| Bridge or companion work | Credentials and bindings stay local. Settle external work through its companion before stopping it. Unrecognized runtime files block export. |
| Presence, identity, hook state, notification journal, locks, slot metadata and turn caches | Leave known local records behind. A handle with only local files creates no mailbox in the copy. |
| Temporary mail, unknown entries, links, inaccessible or malformed state | Resolve incomplete operations, restore access or obtain codec support. Never remove evidence just to allow export. |
| Invalid archive, conflicting digest or unexplained stage state | Check the original file and slot status. Use the matching file or digest. Preserve inconsistent state for inspection. |

## Restore the declared layout

After activation on the destination, run plain `amq launch --session SESSION` in the project to create the declared team layout with a fresh local binding. If the moved environment has no team record, start its seats by hand. `LauncherPane`, focus, and OS window position are not restored.

## Inspect a transfer and choose a recovery action

Use the queue root and the transaction ID from the transfer. The ID consists
of 32 lowercase hexadecimal digits.

```sh
amq-zap status --root "$root" --tx "$tx" --json
```

`status` is read-only. `abort` and `recover` use the local journal and
contact the authenticated peer when needed. Omit `--json` for
text output.

- `status --tx` shows the role, phase, epoch, gate, digest when known,
  whether abort is safe, and the next step. Without `--tx`, `status` shows
  the slot and any offline stage.
- `abort` records a pending pre-grant abort, then reconnects with the
  original transaction and asks the destination to abort. A lost connection
  blocks a new transfer even if the source has yet to close its gate.
  Run `recover` to confirm peer cleanup and release any source fence.
  After peer confirmation, the source removes the aborted transfer archive.
  After a grant, abort exits 6. Use `status --tx` to inspect the next step.
- `recover` continues the same source transaction. Before sealing, it checks
  the committed scope and uses the recorded handoff waivers. After sealing,
  it checks the archive against the journal digest. A prepared destination
  returns its original nonce. Once granted, recovery replays the same grant,
  waits for activation and finishes acknowledgement and surrender.
  An acknowledged source finishes only its local gate change. Destination
  recovery replays the recorded activation and may install files and worktrees
  and open the destination gate.
- A source still at `begin` or an older fence without recorded scope requires
  `abort`. The destination keeps partial staging until activation or abort. Inspect the
  transaction with `status` before deciding whether to abort.

To cancel a source transfer before a grant, run the abort command.

```sh
amq-zap abort --root "$root" "$tx" --json
```

To finish a recorded decision, run the recovery command.

```sh
amq-zap recover --root "$root" "$tx" --json
```

Status JSON retains `read_only: true`. Successful abort and recovery return
the resulting transaction view. An uncertain outcome exits nonzero without
reopening source admission.

### Settle a pending abort when the peer is permanently gone

Try `amq-zap recover --root R TX` first. If the peer will never answer,
`amq-zap abort --root R TX --settle-local` lets the owner release a pending
source abort before a grant. Check the peer, slots and transaction at the
terminal and type `settle-local TX`. This records a local decision without
a peer acknowledgement. It reopens only this transfer’s fence and cannot
cancel a grant.
The old peer may still be fenced. Resolve its reservation before reuse.

## Recover from the local checkpoint

Use this procedure when the remote host is permanently gone. A timeout,
an unreachable dial or bridge status cannot establish whether the remote
host can restart. The local slot must have surrendered the environment or
recorded the grant while waiting for the remote acknowledgement.
Resolve pending transfers that have no grant first. For a pending abort with a permanently
lost peer, follow the local settlement procedure above.

Both commands use the local copy parked at the last grant. Check the
transaction and epoch printed at the terminal. Type the exact
`lose work after TX epoch E` line shown. Any work done on the remote
host after that checkpoint is absent from this copy. Standard input and
output must both be terminals. No flag or environment variable can supply
the confirmations.

- **Reclaim the same environment** with `amq-zap reclaim --root R ENV`.
  The shorter `amq-zap reclaim ENV` uses the registered root. Stop every
  seat on the remote host and every copy that can restart it. Only when
  you can confirm this, type the second line
  `retired HOST SLOT epoch E checkpoint TX` using the displayed host ID, slot and last
  granted epoch. Reclaim records the retirement, gives the local slot a
  new incarnation and keeps the old history read-only. A late recovery
  of a retired transaction returns `SUPERSEDED` without sending a grant.
  After discharge, push to a new, empty slot on the pinned peer. The
  replacement slot must have no transaction history. The first push uses
  the retired grant as its predecessor and advances the epoch by one.
  If you cannot confirm retirement, decline the prompt. The command
  changes nothing and prints the fork command.
- **Start a separate environment** with
  `amq-zap fork --root R ENV --as NEWENV`. This needs only the checkpoint
  confirmation. It registers the same local root under a fresh environment
  and slot with no prior grants. The old local history stays read-only.
  The remote host keeps ownership of ENV if it returns.

### Archive the checkpoint and review outstanding work

Both commands leave the gate closed for recovery. Use the resulting
environment name for ENV below, including NEWENV after a fork. Archive
and discharge are separate operations. Only discharge opens the gate.

1. Run `amq-zap reconcile ENV` to inspect the transaction, checkpoint digest
   and number of messages with unknown outcomes.
2. Run `amq-zap reconcile ENV --archive-all DIGEST` and type
   `archive-all DIGEST`. The command writes and checks a read-only archive
   in the slot control directory before removing portable queue records.
   It keeps the plain roster and empty mailbox directories for the base and
   each session. The archive preserves message and thread IDs, read mail
   and receipts. The gate stays closed. After interruption, run the
   inspection again and follow the printed command.
3. Run `amq-zap reconcile ENV --discharge DIGEST`. Review every inbox/new
   entry, including the archive path and the optional resend command.
   Check whether the work already happened on the remote host. Type
   `discharge DIGEST` to reopen the queue. No messages or receipts are
   created. To repeat selected work after discharge, run its printed
   command as the owner. Each send creates a new message from `user`.
   Keep the archive and body files private.

## Check a transfer

Run `amq-zap plan ENV --to HOST [--json] [--no-handoff SEAT]` before a
transfer. Register the slot on each host first and pin both bridge
identities. The operator's dial configuration selects the remote host and
root. Install `amq-zap` beside the remote bridge executable.

Each incoming mailbox needs a current self-sent status message labelled
`zap-handoff`. Repeat `--no-handoff SEAT` to waive a base-root mailbox, or
use `--no-handoff session/NAME:SEAT` for a child session. The plan prints
advisory message IDs and explicit waivers. Push selects again after closing
the source gate and may seal a newer note. Destination preparation verifies
the sealed IDs against incoming mail.

Commit a version 1 `.amq/zap.json` in the registered workspace. For example,
a repository with a linked worktree at `trees/app` can declare this scope.

```json
{
  "version": 1,
  "env": "demo",
  "root": ".agent-mail",
  "sessions": [],
  "repositories": [{"id": "app", "anchor": ".", "worktrees": ["trees/app"]}],
  "seats": ["builder"],
  "tracker": {"kind": "none", "remote": ""}
}
```

Use workspace-relative paths for linked worktrees. The main checkout stays
in place as the anchor. Name every child session and seat. A Beads
tracker with open work needs a shared remote. Set `kind` to `beads` and
`remote` to its configured name. Both hosts must be able to use it.

The report shows selected Git heads, changed file counts, ignored paths,
queue record counts, versions and destination reservation state. The peer
probe uses the pinned connection. It does not begin a transaction. The plan
does not create Git refs or objects, pause the queue, or export any data.
A successful plan is a point-in-time observation. Preparation still has to
verify the content of each artifact.

## Push a transfer

Run `amq-zap push ENV --to HOST [--json]` with the same handoff waivers as
the plan. The destination must advertise `zap_push` version 1 on its probe.
A receiver with only planning support refuses the transfer before a source
transaction starts or receipts change. Push repairs pending receipts, checks both slots again, and closes
the source to writes before sealing the queue and selected worktrees.

The source records the grant before it sends it. If the connection fails,
use `amq-zap status --root R --tx TX` with the reported transaction ID.
After a grant, keep the source closed even if the destination has yet to
confirm activation. A completed push leaves the source surrendered.

## Return an environment

On the host that surrendered the environment, run
`amq-zap pull ENV --from HOST [--json]`. Use the peer that received the
last transfer. Prepare a new handoff for each mailbox on that peer first.
Pull accepts no handoff waivers. If the connection drops during the initial
handshake, repeat the same command to continue the original transaction.
Only one pull can use a slot at a time. After the destination accepts the
handshake, run `amq-zap recover --root ROOT TX` on the calling host with
the transaction ID from the error. Before a grant, recovery cancels the
transfer on both hosts. After a grant, it replays the recorded grant and
finishes activation. Use `amq-zap abort --root ROOT TX` on the calling
host to allow only cancellation. A recorded grant prevents cancellation.

The calling host connects to the peer once. The peer sends the queue and
selected worktrees back over that connection. The original host checks the
returned data against the archive it kept at surrender. On success its gate
is open and the peer has surrendered the environment.
