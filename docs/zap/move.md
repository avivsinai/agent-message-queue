# Move a project to another host

Move the AMQ queue and selected Git worktrees from host A to host B. The
full path includes a disposable proof, preparation, handoff, transfer, and
seat startup. Integrations have their own [preparation guide](integrations.md).

## Prove a move with a disposable project

```sh
amq-zap demo USER@HOST
```

The demo needs Git and the same AMQ release on both computers, plus an SSH
login that works without a password prompt. It refuses an SSH destination with
options or extra arguments, inherited AMQ pins, and agent-session markers; run
it from an unpinned terminal. Use an SSH host whose key is already in
`known_hosts`; the command uses `StrictHostKeyChecking=yes`. The remote
account's login shell must parse POSIX shell syntax for non-interactive SSH
commands; having a POSIX-compatible `/bin/sh` elsewhere on the host is not
enough. The account also needs standard POSIX utilities and GNU or BSD `stat`.
Remote home and binary paths must be absolute and satisfy the bridge dial path
rule, without whitespace or shell metacharacters.

The command generates a new name and creates a small project only under
`~/NAME` on each computer, without a shared demo parent. It refuses if that
generated path already exists. It never opens or changes an existing project.
Git commands ignore inherited repository pins, global and system configuration,
hooks and signing configuration. The person compares the second computer's
independently read AMQ fingerprint with the pairing prompt and answers `y`
only when they match.

The demo moves the project with an uncommitted edit, an untracked file and an
unread question; answers that question on the second computer; changes the
closed original and requires `PARKED_DIVERGED`; restores the closed copy and
pulls the project back. It verifies both edits, the exact threaded answer and
the open/closed state on both computers. It then removes the generated
projects, queues, pairings, slots, bundles and worktrees on both computers.

A successful run ends in `PASS`. A failure prints `FAIL`, the failed step and
the next action. Cleanup checks regular ownership markers, directory identity
on both computers and the expected top-level entries. A replaced directory,
uncertain marker or unrelated top-level file is preserved and reported; the
demo never claims a shared parent or unknown sibling files.

## Move a project to another host

Host A owns the project and can reach host B over SSH. A runs both
`push` and the later `pull`. B can work while A is offline. Only work in
the open, active copy. Zap transfers the AMQ queue and selected linked
Git worktrees. Start fresh harness sessions on the receiving host.
For a Git-only transfer, see [Worktree commands](worktrees.md#worktree-commands).

Use the same AMQ release on both hosts, with Git and your harness installed.
[Homebrew](../../INSTALL.md) and the [release archives](../../.goreleaser.yaml)
include `amq-zap` on macOS and Linux. The Windows archive omits it.

```sh
brew install avivsinai/tap/amq    # or brew upgrade amq
amq-zap --version
amq-bridge --version
command -v amq-bridge
```

Use owner terminals outside managed seats for setup. Run each step only
after the preceding one succeeds. The example uses environment `demo`,
bridge IDs `hosta` and `hostb`, and a single seat `builder`. Add `--json`
to `plan`, `push` or `pull` for structured output.

### Prepare the two checkouts

On A, start in the project's main checkout. The example uses a queue at
`.agent-mail` and a linked worktree at `trees/app`. Keep both paths out
of the main checkout's Git index. If the repository has a commit
but no queue or linked worktree yet, create them now. Otherwise, use
your existing paths and roster.

```sh
amq init --root .agent-mail --agents builder
git worktree add -b demo-work trees/app HEAD
```

Commit this [scope](../../cmd/amq-zap/plan_scope.go) as `.amq/zap.json` in the main checkout.
Adjust it for your actual mailboxes, repositories and tracker before
committing. Publish the commit through your normal Git workflow.

```json
{
  "version": 1,
  "env": "demo",
  "root": ".agent-mail",
  "sessions": [],
  "repositories": [{"id": "app", "anchor": ".", "worktrees": ["trees/app"]}],
  "seats": ["builder", "user"],
  "tracker": {"kind": "none", "remote": ""}
}
```

On the sending host, [membership checks](../../cmd/amq-zap/plan_local.go) require every
child session name and the union of all roster handles and mailboxes in
the base and child sessions. [Initialization](../../internal/cli/init.go)
also creates the `user` mailbox. A [plain roster](../../internal/zapstate/manifest.go)
has only `version`, `agents` and `created_utc`. A policy or extra field
blocks the transfer. If plan, push or pull refuses a seat or a session with
`MEMBERSHIP`, the text names the entry to add to `seats` or `sessions` in
`.amq/zap.json`, or to remove from it. If it refuses a worktree, that folder
is itself a queue: move the queue out of it. If it refuses the environment or
the root, `env` or `root` in that file differs from the registered slot. Declare
an unused seat too: `amq cleanup` removes a mailbox, but its handle stays in the
roster. Keep the declared paths relative to the workspace.

On B, set `repo_url` and `branch` to the Git origin and branch containing
the scope. Use a new full clone. Create an empty queue directory
and the parent directory for the worktree.

```sh
git clone --branch "$branch" "$repo_url" demo
cd demo
git show HEAD:.amq/zap.json
mkdir -p trees
mkdir -m 700 .agent-mail
```

**Leave B's queue empty.** Do not run `amq init`, create sessions, or
copy A's roster on B. [Preparation](../../cmd/amq-zap/prepare.go) rejects any portable
entry on a fresh destination, even an empty roster. The incoming records
supply the roster and mail. Keep the same seats and sessions in B's
scope so B can send them back later.

Both workspaces need a [committed scope matching the file on disk](../../internal/zapworktree/zap_plan.go).
They can have different absolute paths. For each [repository ID and set
of worktree paths](../../cmd/amq-zap/prepare_binding.go), B needs its own [local Git anchor](../../cmd/amq-zap/prepare_anchor.go).
Here `.` means the main checkout. Leave `trees/app` absent on B, on the
same filesystem as the anchor's Git directory. Keep the incoming branch
free of [branch conflicts](../../internal/zapworktree/zap_prepare.go).

### Pin the hosts

From the main checkout on **each** host, set the local paths and IDs.
Use the same paths again when you open a new terminal.

```sh
workspace=$(pwd -P)
root="$workspace/.agent-mail"
control="$HOME/.amq/zap-control/demo"
local_id=hosta  # use hostb on B
peer=hostb      # use hosta on B
```

Keep an existing [bridge identity](../../cmd/amq-bridge/identity.go). If the
root has never had one, provision its [local host ID](../../internal/bridge/auth.go)
once, then generate its private key locally. Never copy a private key
or overwrite an existing host ID.

```sh
(umask 077 && mkdir -p "$root/bridge" && set -C &&
  printf '%s\n' "$local_id" > "$root/bridge/host-id") &&
  amq-bridge identity init --root "$root"
```

On B, obtain its [fingerprint](../../cmd/amq-bridge/peer.go) and give it to
the operator on A through an independent trusted channel.

```sh
amq-bridge peer line --root "$root" --fingerprint
```

On A only, set `b_root` to the absolute path of B's queue, `b_bridge`
to the absolute path printed by `command -v amq-bridge` on B and
`b_ssh` to B's SSH destination. Verify the SSH host key independently
and enable noninteractive login. Use remote paths without spaces or shell
metacharacters. The [dialer](../../internal/zapwire/transport.go) runs
`amq-zap serve` beside B's `amq-bridge`.

From an interactive terminal on A, [pair both hosts](../../cmd/amq-bridge/peer_pair.go)
with the SSH command below. The two lists authorize incoming bridge deliveries
on A and B respectively. Use only handles you intend to authorize.
This example permits delivery to `builder` on both hosts.

```sh
amq-bridge peer pair --root "$root" --dial hostb \
  --allow-in builder --remote-allow-in builder \
  --remote-root "$b_root" --remote-bin "$b_bridge" -- \
  ssh -o BatchMode=yes -o StrictHostKeyChecking=yes "$b_ssh"
```

Check the host IDs and compare the remote fingerprint with the one
obtained directly on B before answering `y`. Stop on a mismatch.
Run `amq-bridge peer list --root "$root"` on each host to inspect the pins.

Pairing pins the hosts but does not save the SSH command. Only after
pairing succeeds, [save the dial](../../cmd/amq-bridge/dial.go) on A.

```sh
amq-bridge dial set --root "$root" --peer hostb \
  --remote-root "$b_root" --remote-bin "$b_bridge" -- \
  ssh -o BatchMode=yes -o StrictHostKeyChecking=yes "$b_ssh"
amq-bridge dial show --root "$root" --peer hostb
```

### Hand off work and stop writers

On the current owner, have each seat save its files and send itself a
status note describing what to do next. Put the note outside the queue
and selected trees. For example, set `note` to the path of that file.

```sh
amq send --root "$root" --me builder --to builder --allow-self \
  --kind status --notify passive --labels zap-handoff --body "@$note"
```

Repeat for every mailbox in each root. Use the child root for a session.
For `user`, the [human owner](../../internal/ownerproof/guard.go) runs
the following command in an unpinned terminal.

```sh
amq send --root "$root" --me user --to user --allow-self \
  --kind status --notify passive --labels zap-handoff --body "Review the builder handoff on arrival."
```

[Handoff selection](../../cmd/amq-zap/plan_handoff.go) needs a self-addressed status in
`new` or `cur` created during the current ownership period.

End each interactive harness from its own terminal using its exit command
(for example, `/exit`). Wait until it returns to the shell. Stop any
supervisor that would restart it. Stop foreground wake, monitor and
`amq-bridge up` processes with Ctrl-C in their own terminals. For managed
services, stop the specific unit in its service manager. Inspect each
wake with `amq wake check --root "$root" --me builder --json` and follow
the [wake recovery instructions](../wake-operations.md) if needed.
Stop editors, file watchers and Git operations in the selected worktrees
on both hosts. [Process checks](../../internal/zapprocess/writers.go)
and [writer locks](../../internal/zapgate/writers.go) can refuse a move.
The queue gate cannot stop a Git edit. Leave the source gate open for
`plan` and `push`. Manual pause is for offline operations.

Prompt capture settings stay on the source host. Run
`amq instruction configure` on the destination to set them up again.
A staged capture must be saved before the move. While its prompt
capture is still enabled, send any owner message:
`amq send --me user --to SEAT --body TEXT`. A capture that you disable
first cannot be saved this way.

### Register the slots

On **each** host, [register the slot](../../internal/zapslot/slot.go) once with a
fresh, private control directory outside the queue and worktrees.
If the slot already exists, verify all its paths and its peer.

```sh
amq-zap slot add demo --root "$root" --workspace "$workspace" --control "$control" --peer "$peer"
amq-zap slot list
```

### Check a transfer

On A, review the selected Git heads, changed file counts, ignored paths,
queue counts, handoff IDs, versions and B's reservation.

```sh
git -C "$workspace/trees/app" status --short
amq-zap plan demo --to hostb
```

[Plan](../../cmd/amq-zap/plan.go) probes the pinned peer without creating a transaction,
exporting data or pausing the queue. For an explicit exception, repeat
`--no-handoff SEAT` for base mailboxes or `--no-handoff session/NAME:SEAT`
for child mailboxes on both plan and push. Pull accepts no waivers: for a
mailbox that no agent uses, send the handoff with the command that the refused
pull prints.

To inspect the facts needed for one worker without selecting a family for
transfer, use a seat preview:

```sh
amq-zap seat preview demo --seat child/builder --to hostb/builder \
  --worktree trees/app --json
```

`--seat` selects a local mailbox. Qualify its session when necessary to
resolve exactly one local root; `--to` is a separate remote host/agent alias.
The worktree is its explicit, relative key in the committed `.amq/zap.json`.
`--repo` is required when the scope has multiple repositories. A preview
cannot widen to sibling worktrees.

The report names the local seat and session, selected worktree and base
commit, and the peer pinned in that local root. The pin proves the peer host
only. It does not prove a remote workspace, remote mailbox or worker
availability. This command does not probe the peer, create a transaction,
export data, reserve a seat or close the queue. It has no retry, timeout or
remote-dial options.

On macOS and Linux, a current AMQ Remote login service can keep running
on a separate queue. The [process scan](../../internal/zapprocess/writers.go)
checks the supervisor and child against the user-owned `amq-remote` installed
beside `amq-zap`, verifies the child's writer lease, and checks that the
moving queue and its sessions have no active writers.

If you see `WRITERS_ACTIVE`, let routed writes finish. If a service holds a
lease on the moving queue, coordinate a stop with its owner. For AMQ Remote
the refusal names the queue. Run `amq-remote service status --root ROOT` first.
If the login service runs this queue, `amq-remote service uninstall` stops it.
There is one login service for each user, so this ends it for all sessions. If
the login service does not run this queue, end the `amq-remote up` process.
If you see `WRITERS_UNRESOLVED`, check the reported PID and command. A process
started in the registration second or a service whose identity or lease
cannot be verified can trigger this check. The check runs until the slot
closes its gate for its first transfer. An open permission question in a
Claude session does not trigger it. An `amq launch` can wait for an answer in
its terminal, so answer it there. Wait for the process to finish or arrange
a safe stop with its owner before repeating the plan. Do not stop a shared
service without coordinating with its users. A process that has ended and
only waits for its parent to collect it does not trigger this check.

#### A project that used AMQ Remote

The project moves; its phone connection does not. Everything that AMQ Remote
wrote in the queue, keys included, stays on this computer and is not in the
transfer. `amq-zap plan` then prints a line that says so. On the destination,
connect the session again with `amq-remote attach --self`. Git moves what it
tracks, so a key file in the index or in the history of a selected worktree
refuses with `SECRET_MATERIAL`.

Before the move, settle what AMQ Remote still owes:

1. Answer the open messages from your phone.
2. Disconnect each session of the project: `amq-remote bindings` lists them,
   and `amq-remote detach --name NAME` ends one. An ended session needs no
   detach. After it, the move does not look for open phone messages. An answer
   that your phone does not show yet is not sent after the move; it stays in
   the mailbox.
3. If you run `amq-remote up` for this queue, let it deliver its results, then
   stop it.

[Plan and push](../../internal/remote/closedroot/closedroot.go) refuse with
`UNSETTLED_STATE` while a request is open or its result is not delivered, a
command waits to be sent, or a session is still connected. The refusal names
the file or the session and the command that settles it. A record that cannot be
read, or that does not match its file name, also refuses: repair the named file
or restore it from a copy. A binding file in `~/.amq/remote` that cannot be read
refuses too, because it can belong to this project. Keys are checked by name
and file mode only; they are never opened.

A reply that the relay did not accept is sent only while its session is
attached. If that session ended, attach the same session again.

A request in the state `uncertain` can be released only while its Claude Code
session is attached: `amq-remote requests release REF --yes`. For another
harness, or when that session is gone, the project cannot move.

An answer that AMQ Remote 0.296.0 or older sent by mail to an agent has a `:` in
its file name, and the move refuses that name. Newer versions use names that
move, and the names of old mail do not change. An older version could also send
an answer and not mark it as sent. The plan then names that answer first, with
the queue for which to start the updated AMQ Remote. Do this step before the
cleanup below, which can delete the request that it needs. Then clear the old
mail with `amq-remote` stopped. The refusal gives the queue and the mailbox: for
`agents/HANDLE/...` the queue is `$root`, and for `SESSION/agents/HANDLE/...`
it is `$root/SESSION`.

```sh
queue="$root"
amq list --me HANDLE --root "$queue"
amq read --me HANDLE --root "$queue" --id ID
amq thread open --me HANDLE --owed-to HANDLE --root "$queue" --max-age 0 --json
amq thread settle --me HANDLE --thread THREAD --older-than 0 --root "$queue"
amq cleanup --root "$queue" --history-older-than DURATION --dry-run
amq cleanup --root "$queue" --history-older-than DURATION --yes
```

1. `amq list` shows the ID of each mail. Read each ID that has a `:`;
   `amq read` prints its text. Do not use `amq drain` here: it marks other
   unread mail as read without its text, and then the cleanup deletes that mail.
2. `amq thread open` lists the open requests that HANDLE sent. Settle each one
   that went to AMQ Remote (`opener.to` names `remote` or `amq-remote`), because
   cleanup keeps the mail of an open request. The `thread` field is THREAD. If
   the request also went to another seat, it stays open until that seat answers.
   Wait for that answer, or settle: this withdraws the request from all seats.
   `amq thread settle` looks back 14 days only. If it says that there is nothing
   to settle for a thread in the list, close that request with its message ID,
   the field `opener.id`. OWNER is the field `owed_by.handle`:

   ```sh
   amq reply --me OWNER --root "$queue" --id ID --kind answer --labels done --body closed
   ```

   If no such request is in the list, go on with the cleanup.
3. The cleanup deletes the history older than DURATION in **all** mailboxes of
   this queue, not only these answers: read mail, sent copies, receipts and
   received pictures. Unread mail and the mail of open requests stay.
   `--dry-run` lists the files first. To keep the history, copy the queue
   folder to a place outside the workspace before this step.
4. Cleanup never deletes mail on a thread whose name starts with `work/`. If the
   plan still refuses such an answer (`amq read --json` shows its thread), close
   the seat of HANDLE, read its unread mail, and remove its mailbox with all its
   read mail, sent copies and receipts, also those of open requests:
   `amq cleanup --mailbox HANDLE --root "$queue" --yes`. If this refuses, the
   refusal names the cause. The mailbox comes back when the seat starts again.
   This step does not work for the mailbox `user`, because
   `amq cleanup --mailbox user` always refuses, so a project with such an answer
   to `user` cannot move.

DURATION must be shorter than the time since you read the last answer, because
reading writes a receipt with the same name. For example, wait two minutes and
use `1m`. Then repeat the plan, and do the steps again for each queue and
mailbox that it names. Do not start AMQ Remote 0.296.0 or older again before the
move, because it answers the settle mail with another such name.

AMQ Remote uses the mailboxes `buzz`, `amq-remote` and `remote`. Name those that
exist in the scope. No agent reads a handoff there, so use
`--no-handoff buzz`, for example, on plan and push.

### Push a transfer

On A, back up any uncommitted edits outside the workspace in case
you need to restore the parked files. Run the push and save the
transaction ID it prints.

```sh
amq-zap push demo --to hostb
amq-zap status --root "$root"
```

[Push](../../cmd/amq-zap/source.go) requires B to advertise `zap_push` version 1. It repairs
pending receipts, checks both slots again and closes A to queue writes.
It [selects handoffs again](../../cmd/amq-zap/source_seal.go) and records the grant before
sending it. On success A shows `state closed reason surrendered`.
On failure inspect the [transaction](recovery.md#inspect-a-transfer-and-choose-a-recovery-action)
before retrying. Keep A closed after a grant.

### Start the seats on B

On B, verify that the gate is open and review the staged, unstaged and
untracked changes and the unread mail before starting work.

```sh
amq-zap status --root "$root"
git -C "$workspace/trees/app" status --short
amq list --root "$root" --me builder --new
```

Without a team record, open a new terminal per seat. For the example,
set `workspace` and `root` to B's paths, then [bind the seat](../../internal/cli/env.go)
and check the printed root and handle.

```sh
cd "$workspace/trees/app"
amq_context="$(amq env --root "$root" --me builder)" && eval "$amq_context"
amq env --json
```

Once the root and handle match, start your harness (here, Codex).

```sh
codex
```

For a child session, bind its existing root instead. This manual launch
does not start wake. Have the seat read its handoff and drain mail with
`amq drain --for-turn`. A [declared launch layout](../../internal/cli/launch.go)
can use `amq launch --session SESSION` from the project when the declaration
and session are available locally. Zap does not restore terminal windows,
focus, or harness conversations; to carry a Pi conversation across, see
[Carry a Pi conversation across the move](integrations.md#carry-a-pi-conversation-across-the-move).

### Transfer command flags

Run `plan` and `push` on the host that has the project. Run `pull` on the
host that it must return to. A command that AMQ prints works as it stands on
the host where it shows, unless the text names the other host. These examples
show every transfer flag. `--json` can follow each of these commands, and
`--help` prints the options of each.

| Command and flag | Example |
| --- | --- |
| `plan --to` | `amq-zap plan demo --to hostb` |
| `plan --no-handoff` | `amq-zap plan demo --to hostb --no-handoff builder --no-handoff session/work:reviewer` |
| `push --to` | `amq-zap push demo --to hostb` |
| `push --no-handoff` | `amq-zap push demo --to hostb --no-handoff builder --no-handoff session/work:reviewer` |
| `pull --from` | `amq-zap pull demo --from hostb` |
| `status --root` | `amq-zap status --root "$root"` |
| `status --tx` | `amq-zap status --root "$root" --tx "$tx"` |
| `recover --root` | `amq-zap recover --root "$root" "$tx"` |
| `recover --slot` | `amq-zap recover --slot demo "$tx"` finds the queue through the local slot, so it needs no path |
| `abort --root` | `amq-zap abort --root "$root" "$tx"` |
| `abort --settle-local` | `amq-zap abort --root "$root" "$tx" --settle-local` |
