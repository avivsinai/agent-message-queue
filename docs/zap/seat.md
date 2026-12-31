# Run one seat on another host

Export one seat without moving the whole project. For a complete project
move, use [Move a project to another host](move.md).

## Run one seat on another host

Use this recipe to offload one worker while A's queue and other seats stay
active. It is not a seat transfer. Do not copy a mailbox, peer pin or slot,
and do not use `amq-zap push` or `pull`. The worker on B is a new seat in B's
own queue. The worktree moves separately, and `amq-bridge` carries only the
mail allowed by the two host pins.

The example uses seat `builder` on A, new seat `worker` on B, worktree
`trees/app`, and the `demo` slot and host IDs from the setup above. B must
already have its own AMQ queue with a `worker` mailbox and a checkout of the
project. Create its worktree parent but leave `trees/app` absent. Both hosts
must run the same current AMQ release that includes the host-addressed bridge
receiver fix (#2600, after 0.275.0). Set `$b_checkout` and `$a_checkout` to
the two absolute checkout paths, `$b_ssh` to B's SSH destination and `$a_ssh`
to A's. Run owner commands in owner terminals, not inside a managed seat.

1. Pair the hosts once with restricted inbound allow lists. `builder` is A's
   sender and receiver; `worker` is B's new receiver and sender. This one
   operation writes matching pins on both hosts. Compare each reported
   fingerprint with `amq-bridge peer line --root "$root" --fingerprint` on
   the other host before typing `y`.

   ```sh
   amq-bridge peer pair --root "$root" --dial hostb \
     --allow-in builder --remote-allow-in worker \
     --remote-root "$b_root" --remote-bin "$b_bridge" -- \
     ssh -o BatchMode=yes -o StrictHostKeyChecking=yes "$b_ssh"
   ```

   Pairing does not save the transport command. On A, configure it explicitly.
   Only A needs a saved dial: one sync is a bidirectional exchange.

   ```sh
   amq-bridge dial set --root "$root" --peer hostb \
     --remote-root "$b_root" --remote-bin "$b_bridge" -- \
     ssh -o BatchMode=yes -o StrictHostKeyChecking=yes "$b_ssh"
   ```

2. Ask A's local seat to stop writing code and to supply its current task,
   decisions, relevant message IDs and next step in a handoff. Wait for it to
   stop. Old unread mail in that local mailbox stays on A, so include what the
   new worker needs in the handoff. Then check the one seat and explicit
   worktree:

   ```sh
   amq-zap seat preview demo --seat builder --to hostb/worker \
     --worktree trees/app --json
   ```

   The preview is local and read-only. It does not export or reserve anything,
   change a gate, contact B or bind mailboxes. Check its worktree head and
   `queue_open`; `peer_pinned` does not prove that B's worker or workspace
   exists.

3. Commit any work on A that you intend to keep before exporting. Then export
   only that worktree. Name `--worktree` explicitly every time; never rely on
   an implicit selection for this operation. Save both the tar and the JSON
   report: the report contains the worktree ID needed for import.

   ```sh
   amq-zap worktree export --repo . --worktree trees/app \
     outbound.tar --json > outbound.json
   ```

   Copy both files to B's checkout with ordinary file transfer:

   ```sh
   scp outbound.tar outbound.json "$b_ssh:$b_checkout/"
   ```

   On B, read `.worktrees[0].id` from `outbound.json`, then import at a new,
   repository-relative path:

   ```sh
   WORKTREE_ID="$(python3 -c \
     'import json; print(json.load(open("outbound.json"))["worktrees"][0]["id"])')"
   amq-zap worktree import --repo "$b_checkout" \
     --at "$WORKTREE_ID=trees/app" outbound.tar --json
   ```

   Import refuses an existing destination with `DEST_EXISTS`; it never
   overwrites the original path. The report and `git status` must show the
   expected HEAD, staged state and working files before the worker starts.

4. B's owner explicitly starts the new `worker` seat in
   `"$b_checkout/trees/app"`, bound to B's own queue root. Do not start a
   copy of A's old seat or assume that preview or import started a harness.
   A then sends the handoff through the pinned bridge and runs an exchange:

   ```sh
   amq send --root "$root" --me builder --to hostb/worker \
     --thread work/TASK --kind todo --body @handoff.md
   amq-bridge sync --root "$root" --peer hostb --dial
   ```

   B drains `worker`, works in the imported tree, and replies to the delivered
   message. A runs this command again to exchange B's reply:

   ```sh
   amq-bridge sync --root "$root" --peer hostb --dial
   ```

   B does not need a dial or a separate sync. Both sides can continue on the
   same thread while A's other seats use A's queue normally. Receipt waits and
   follow-up clocks are local; use explicit exchanges rather than cross-host
   `--wait-for` or `--follow-up`.

5. Prefer a normal Git return. Set `$branch` to the worker's branch. With the
   same ordinary Git remote configured on both hosts, commit and push on B,
   then fetch and fast-forward in A's linked worktree:

   ```sh
   git -C "$b_checkout/trees/app" add -A
   git -C "$b_checkout/trees/app" commit -m "Complete offloaded work"
   git -C "$b_checkout/trees/app" push origin "$branch"
   git -C trees/app fetch origin "$branch"
   git -C trees/app merge --ff-only FETCH_HEAD
   ```

   For uncommitted work, first export the explicit tree on B and save the JSON
   report:

   ```sh
   amq-zap worktree export --repo "$b_checkout" --worktree trees/app \
     return.tar --json > return.json
   ```

   Copy both files to A's main checkout:

   ```sh
   scp return.tar return.json "$a_ssh:$a_checkout/"
   ```

   On A, verify that its old checkout has no edits. If it does, commit or
   export them first; never discard or force away work.

   ```sh
   git -C trees/app status --short
   ```

   After that output is empty, remove A's old checkout with Git:

   ```sh
   git worktree remove trees/app
   ```

   If A's old branch has a different commit from B, delete that old local
   branch with `git branch -d BRANCH`. Use `-D` only after the artifact or Git
   remote has preserved every commit and you have reviewed the difference.
   Read B's worktree ID from `return.json`, then import at a new path:

   ```sh
   WORKTREE_ID="$(python3 -c \
     'import json; print(json.load(open("return.json"))["worktrees"][0]["id"])')"
   amq-zap worktree import --repo . \
     --at "$WORKTREE_ID=trees/review-return" return.tar --json
   ```

   If the artifact's branch is checked out at another path or exists at a
   different commit, import returns `BRANCH_CONFLICT`; resolve that conflict
   without overwriting either version. Never import over A's original tree.
   Review the returned HEAD, index and working files in
   `trees/review-return`. Commit them or merge the branch with Git as
   appropriate. Remove the returned worktree before deleting its branch.

6. If B is lost, A still owns its original queue and can continue from the
   last commit available in its own repository or Git remote. Uncommitted
   work that exists only on B is lost. Recreate a worker elsewhere from the
   last available commit; do not treat a preview, export or peer pin as a
   backup of later work.

7. When the worker is done, have B's owner stop its harness. Teardown is
   explicit and owner-only. On A, remove the exact paired host and its saved
   dial, then verify that the pin is absent:

   ```sh
   amq-bridge dial clear --root "$root" --peer hostb
   amq-bridge peer remove --root "$root" --host hostb --confirm-host hostb
   amq-bridge peer list --root "$root"
   ```

   On B, remove the reverse pin and verify that it is absent:

   ```sh
   amq-bridge peer remove --root "$b_root" --host hosta --confirm-host hosta
   amq-bridge peer list --root "$b_root"
   ```

   Verify A's gate is open, then remove A's slot under A's HOME:

   ```sh
   amq-zap status --root "$root"
   amq-zap slot remove demo
   ```

   Verify B's gate is open, then remove B's slot under B's HOME:

   ```sh
   amq-zap status --root "$b_root"
   amq-zap slot remove demo
   ```

   Slot removal removes the slot index and record, not the queue, gate or
   transaction history. B's worker harness remains an owner-managed process;
   AMQ does not stop it as part of peer or slot removal.
