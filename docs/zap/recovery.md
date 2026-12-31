# Recover or inspect an AMQ transfer

Return an environment, resolve divergence, inspect offline state, settle or
abort a transfer, and use the local checkpoint. The normal transfer path is
in [Move a project to another host](move.md).

### Return an environment

On B, sync any tracker changes, send fresh handoffs and stop writers as
above. On A, use the same dial to bring the project back.

```sh
amq-zap pull demo --from hostb
amq-zap status --root "$root"
git -C "$workspace/trees/app" status --short
amq list --root "$root" --me builder --new
```

After a successful [pull](../../cmd/amq-zap/pull.go), A is open and B is surrendered.
On B, `status` then names A as the computer that has the project and prints
the command that brings it back. If B has no dial to A, that command is a push
on A. B knows only the moves that it took part in.

A return that displaces a worktree prints the path to its copy under
`.git/amq-zap-displaced-TX/`. No `amq-zap` command removes that copy, which Git
keeps locked, or the empty `.git/amq-zap-stage-TX` folder of a finished
transfer. When you do not need the copy, remove both in the repository. Set `tx`
to the ID of that finished pull and `copy` to the printed path. Git refuses to
remove a copy with changed or untracked files.

```sh
git worktree unlock "$copy" && git worktree remove "$copy" &&
  rmdir ".git/amq-zap-displaced-$tx" ".git/amq-zap-stage-$tx"
```

Activation removes A's private `receive-TX` offer. A first move keeps B's
`seal-TX` as the evidence needed for a return; activation of that return
removes the seal that this return consumed; copies from moves made before
this version stay.
Only one pull can use a slot at a time. If the initial handshake drops,
repeat the same pull command to continue that transaction.
After acceptance, run `amq-zap recover --root "$root" "$tx"` on A for
the reported transaction. [Pull recovery](../../cmd/amq-zap/pull_recover.go) cancels a
pre-grant transfer on both hosts or replays a recorded grant to finish
activation. Use `amq-zap abort --root "$root" "$tx"` on A to permit only
cancellation. A recorded grant prevents cancellation.

### Resolve PARKED_DIVERGED

The **parked copy** is the queue and linked worktrees left at their
original paths on the host that surrendered ownership. After the push,
that is A's `$root` and `$workspace/trees/app`. The separate
[retained seal](../../cmd/amq-zap/prepare_seal.go) in `$control/seal-TX` records what A
sent, where `TX` is the push ID. A return checks the portable queue, [worktree set](../../cmd/amq-zap/prepare_return_set.go),
[HEAD, branch, index and files](../../internal/zapworktree/zap_identity.go)
against that evidence. Restore the exact state at the time of the push,
including any staged and unstaged changes.

A seal made by release 0.294 or earlier does not name tracked `.amqrc` and
`.amq/launch.json`. The check ignores the working content of only these two
files, and only when the seal does not name them. The return keeps the
parked files with the displaced copy.

The sender prints the code and reason of a refused preparation, such as
`PARKED_DIVERGED`. The text after the code starts with
`on the receiving computer`, so run a command that it names there. It shows
`[path on the receiver]` instead of a path.
Only the rest of a folder name after `: ` or `; ` can still show. The output
of a failed command is left out, and an error without a code arrives as
`PREPARE_FAILED`. In a pull, the command that you run on the receiver prints
the full text. A push does not show it on either computer.

If the source refuses a pull for a cause that you can settle on it, the text
after the code starts with `on the source computer`. Do what it says there,
such as sending the handoff named after `HANDOFF_MISSING`, then pull again.
`[path on the source]` replaces a path, with the same limit, and the output
of a failed command is left out. Run `amq-zap plan` on the source to see the full text.

A printed command that needs the queue folder of the other computer names it
relative to the project folder, and the text says `in its project folder`. Run
that command there.

If a pull reports `PARKED_DIVERGED`, stop and keep both copies intact.
Set `tx` to the **failed pull's** ID. Inspect that transaction on both
hosts, using each host's own root.

```sh
amq-zap status --root "$root" --tx "$tx" --json
amq-zap status --root "$root"
```

1. A refused pull may already have completed the abort.
   If the pre-grant abort still needs confirmation, run
   `amq-zap abort --root "$root" "$tx"` on A and check both hosts again.
   [Status](../../internal/zaptx/state.go) reports `can_abort` for the
   source role only. If a grant exists, use recovery instead and leave the
   parked files alone. Stop on conflicting evidence.
2. After a confirmed abort, check that B is open and A still surrendered.
   Only then continue on A.
   Save the extra edits outside the workspace and compare against a
   known pre-push backup. For example, if the only change was an edit
   to a regular tracked file that **matched the index at push time** and
   the index is unchanged, save the file and restore just its working
   bytes from the index. Set `file` to its worktree-relative path.

   ```sh
   wt="$workspace/trees/app"
   git -C "$wt" status --short
   git -C "$wt" diff --cached -- "$file"
   git -C "$wt" diff -- "$file"
   saved=$(mktemp -d "$HOME/zap-edits.XXXXXXXX") &&
     cp "$wt/$file" "$saved/edited" &&
     git --literal-pathspecs -C "$wt" restore --worktree -- "$file"
   ```

3. For earlier unstaged changes, restore the exact pre-push bytes and
   mode from your backup. Never reset or clean the whole tree. If the
   queue, seal or Git identity changed, or the original state is uncertain,
   preserve both copies for inspection. Do not edit queue files or force
   the gate open.
4. Once A matches its seal, confirm B has current handoffs and no writers.
   Retry `amq-zap pull demo --from hostb` on A. Check the gate and files
   before resuming work. Keep saved edits separate until you review them
   against the returned project.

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
| Pending pull, removal, launch or uncertain wake | Finish the operation, or close the seat, before pausing. |
| Closed managed-seat records | Leave settled launch tickets, conversations and close records behind. Host-local evidence, indexes and creation locks are opaque regular files; deleted residue and unpublished dotfiles are allowed. Active launch state, unfinished recovery, declared-team reservations or unrecognized non-dot records refuse export. Finish the operation, resolve the team or start the seat again and run `amq launch close`; never delete evidence to permit export. |
| Closed Pi bridge records | Prove that the bridge and every granted-guard process stopped, then leave published receipts, events, cancels, doorbells, steering, activity and gate state behind without decoding their formats. A request must have a terminal event, including `refused`, `uncertain` or a completed shutdown; no receipt is required. `live:false` with a fresh timestamp is a normal close. Crash evidence remains `live:true` and requires old heartbeat evidence. Unpublished dotfiles and deleted records stay behind only after stopped-process proof. A live process, unfinished request or unknown non-dot record refuses export. Start the seat again, wait until its Pi bridge settles the request, then run `amq launch close`. |
| Teams, durable board records or chat watches | Keep the family on its host until the data can be represented. |
| Pictures in `agents/HANDLE/remote-files` | Remove unreferenced pictures with `amq cleanup --history-older-than DURATION`. A picture that unread mail or an open obligation names stays and keeps the family on its host. |
| Bridge or companion work | Credentials and bindings stay local. Settle external work through its companion before stopping it. Unrecognized runtime files block export. |
| Presence, identity, hook state, held-doorbell, compaction and prompt-submit records, notification journal, locks, slot metadata and turn caches | Leave known local records and the unpublished temporary copies of presence and hook files behind. A handle with only local files creates no mailbox in the copy. |
| Remains of a stopped wake | Leave a self-upgrade attempt, a dialog record, a restart request or a target that was set aside, the injector target and its state, and a control socket behind when the seat has no `.wake.lock`. With that lock, export refuses. After a crash, `amq doctor --fix-wake-locks` removes the lock of a dead wake and the `.wake.prepared` and `.wake.repair-floor` of that wake. It works also on a queue that moved away, and changes only wake files there. A `.wake.prepared` or `.wake.repair-floor` without a lock, for example after an older `amq doctor`, proves nothing: open the seat again, exit it, then run the doctor command. On a queue that moved away no seat can open: restart the computer, so that no old wake can run, then move that file out of the queue folder. Do the same there with a damaged `.wake.lock`, which the doctor keeps. A damaged lock that was set aside refuses export, because its wake can still run; the refusal names the command that removes it. |
| Locks of dispatched work items | Leave the empty lock files in `extensions/dispatch/` behind. A held lock refuses export until the `amq dispatch` command ends. |
| AMQ Remote state | Leave settled state below `extensions/remote/` and `agents/HANDLE/extensions/remote/` behind. Open requests, undelivered results, unsent commands, connected sessions, unreadable records, keys that other users can read, and unknown names refuse export; see [A project that used AMQ Remote](move.md#a-project-that-used-amq-remote). |
| Files of other tools, configuration backups and files made by hand | The refusal names the path. Move the file out of the queue folder and run the command again. |
| Temporary mail, unknown entries, links, inaccessible or malformed state | Resolve incomplete operations, restore access or obtain codec support. Never remove evidence just to allow export. |
| Invalid archive, conflicting digest or unexplained stage state | Check the original file and slot status. Use the matching file or digest. Preserve inconsistent state for inspection. |

## Inspect a transfer and choose a recovery action

Use the queue root and the transaction ID from the transfer. The ID consists
of 32 lowercase hexadecimal digits.

```sh
amq-zap status --root "$root" --tx "$tx" --json
```

`status` is read-only. `abort` and `recover` use the local journal and
contact the authenticated peer when needed. Omit `--json` for
text output. The following steps describe push recovery. For a pull,
see [Return an environment](recovery.md#return-an-environment).

- `status --tx` shows the role, phase, epoch, gate, digest when known,
  whether abort is safe, and the next step. Without `--tx`, `status` shows
  the slot, any offline stage and an unfinished transfer with its next step,
  and does not wait for a transfer that runs.
- `abort` records a pending pre-grant abort, then reconnects with the
  original transaction and asks the destination to abort. A lost connection
  blocks a new transfer even if the source has yet to close its gate.
  Run `recover` to confirm peer cleanup and release any source fence.
  After peer confirmation, the source removes the aborted transfer archive.
  The destination removes the worktrees it staged for that transaction. If its
  scope or a repository no longer resolves, the abort still succeeds and
  those worktrees stay without a notice. `git worktree list` in that
  repository shows them below `amq-zap-stage-TX`, where `TX` is the aborted
  transaction. Remove each with `git worktree remove --force --force PATH`.
  After a grant, abort exits 6. Use `status --tx` to inspect the next step.
- `recover` continues the same source transaction. Before sealing, it checks
  the committed scope and uses the recorded handoff waivers. If the push ended
  while it waited for a running AMQ command, recovery waits for that command
  and closes the queue. After sealing,
  it checks the archive against the journal digest. A prepared destination
  returns its original nonce. Once granted, recovery replays the same grant,
  waits for activation and finishes acknowledgement and surrender.
  An acknowledged source finishes only its local gate change. Destination
  recovery replays the recorded activation and may install files and worktrees
  and open the destination gate.
- If the other computer paused its queue before the transfer closed it, `recover`
  and `abort` refuse with `QUEUE_PAUSED` and name the `amq-zap resume` command
  for that computer. After it, run the same command again.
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

A transaction that ended as `aborted` before a grant binds nothing. If the
queue has not moved with a computer yet, the next push can go to another one:
run `amq-zap slot remove ENV`, then `amq-zap slot add` with the new `--peer`.
After the first grant the peer stays the same. A transaction that is stopped or
uncertain also keeps its peer until it ends.

### Settle a pending abort when the peer is permanently gone

Try `amq-zap recover --root R TX` first. If the peer will never answer,
`amq-zap abort --root R TX --settle-local` lets the owner release a pending
source abort before a grant. Check the peer, slots and transaction at the
terminal and type `settle-local TX`. This records a local decision without
a peer acknowledgement. It reopens only this transfer’s fence and cannot
cancel a grant.
If the push ended while it waited for a running AMQ command, that command
must end first. Until then the settlement refuses with `WRITERS_ACTIVE`.
The old peer may still be fenced. If it comes back and `amq-zap status` there
shows the transaction, run `amq-zap recover --root R TX` on this computer again.
It asks the peer to cancel the same transaction, records the confirmation and
leaves this queue open. Until then the peer refuses the next push, and `status`
shows the command again. Both computers need the same AMQ version for this;
otherwise the peer refuses with `VERSION_MISMATCH`, or an older version with
`NOT_AUTHORIZED`. If the peer does not show the transaction, there is nothing
to cancel. The command also works after the queue moved with another computer,
but only until a reclaim or a fork of this queue: `amq-zap reclaim` and
`amq-zap fork` retire the transaction, recover then returns `SUPERSEDED`, and the
old peer stays closed for this project. So run the command before a reclaim or a
fork if the old peer can answer. If the slot is removed, names another computer
or belongs to another queue, the command prints the commands that register the
slot again. If a fork of another queue retired the slot name, this queue cannot
be registered again on this computer, and the command refuses with `SUPERSEDED`.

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
  replacement slot must have no transaction history. Cancelled transactions do
  not count. The first push uses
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
