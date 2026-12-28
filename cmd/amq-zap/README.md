# amq-zap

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
For a Git-only transfer, see [Worktree commands](#worktree-commands).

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

Commit this [scope](plan_scope.go) as `.amq/zap.json` in the main checkout.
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

On the sending host, [membership checks](plan_local.go) require every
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
copy A's roster on B. [Preparation](prepare.go) rejects any portable
entry on a fresh destination, even an empty roster. The incoming records
supply the roster and mail. Keep the same seats and sessions in B's
scope so B can send them back later.

Both workspaces need a [committed scope matching the file on disk](../../internal/zapworktree/zap_plan.go).
They can have different absolute paths. For each [repository ID and set
of worktree paths](prepare_binding.go), B needs its own [local Git anchor](prepare_anchor.go).
Here `.` means the main checkout. Leave `trees/app` absent on B, on the
same filesystem as the anchor's Git directory. Keep the incoming branch
free of [branch conflicts](../../internal/zapworktree/zap_prepare.go).

### Share open Beads work

Skip this step if the project does not use Beads. For open Beads
work, set `"tracker": {"kind": "beads", "remote": "shared"}` in the
scope on both hosts. Install `bd` on both, including on B's noninteractive
SSH path. Use the same dedicated, credential-free Git-backed Dolt remote
URL as `tracker_url` on both hosts. Keep authentication outside the URL.

From A's workspace with its existing Beads database, register the remote
if missing and publish the tracker changes.

```sh
bd dolt remote list
bd dolt remote add shared "$tracker_url"   # only if shared is absent
bd dolt push shared
```

On B, use `bd init --remote "$tracker_url"` only for a new local database.
Check `bd dolt remote list`. If `shared` is missing, add it as
above. Verify that `shared` points to the same database on both hosts.
Pull the changes on B.

```sh
bd dolt pull shared
bd list
```

Check that the expected open items appear. Repeat the tracker push and
pull in the direction of each move. Zap does no tracker sync. Its
[tracker checks](plan_tracker.go) require a local `.beads` directory in
the registered workspace, inspect `bd --readonly --sandbox --json dolt remote list`
and check the receiving host's [noninteractive Git access](../../internal/zapworktree/zap_plan.go).
Use `git+ssh://`, `ssh://` or `https://` with no password, query or
fragment. A successful probe alone cannot prove both databases agree.

`TRACKER_SCHEMA_MISMATCH` means that host's `bd` is older than the local
tracker schema. Upgrade `bd` on the named source or destination host. A
probe and a pull refusal name that host. Other tracker configuration,
command and Git transport failures remain `TRACKER_UNAVAILABLE`.

### Tracker through a host broker

A sandbox without outbound network access cannot reach the tracker
remote directly. Give the tracker a credential-free HTTPS URL that each
host resolves to its own loopback smart-HTTP broker. The broker owns
authentication upstream; the sandbox owns egress to the broker.

Configure the same HTTPS tracker URL on both hosts. Each host runs a
local broker that proxies to the real remote. The broker terminates TLS
with a certificate the host's Git installation already trusts. No Git
configuration changes, environment overrides, or protocol relaxation
are needed.

The zap tracker probe uses `git ls-remote` with the host's scrubbed
environment (`GIT_ALLOW_PROTOCOL=ssh:https`). The broker must serve
HTTPS; plain HTTP is not permitted. A broker refusal (403, timeout)
stops the tracker check with `TRACKER_UNAVAILABLE`.

Each host uses its own broker for both push and pull. In each direction
the receiving host probes the tracker before any work moves: B on push,
A on pull. A broker refusal on either path stops the transfer with
`TRACKER_UNAVAILABLE`; the slot gates and journal are unchanged.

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

Keep an existing [bridge identity](../amq-bridge/identity.go). If the
root has never had one, provision its [local host ID](../../internal/bridge/auth.go)
once, then generate its private key locally. Never copy a private key
or overwrite an existing host ID.

```sh
(umask 077 && mkdir -p "$root/bridge" && set -C &&
  printf '%s\n' "$local_id" > "$root/bridge/host-id") &&
  amq-bridge identity init --root "$root"
```

On B, obtain its [fingerprint](../amq-bridge/peer.go) and give it to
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

From an interactive terminal on A, [pair both hosts](../amq-bridge/peer_pair.go)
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
pairing succeeds, [save the dial](../amq-bridge/dial.go) on A.

```sh
amq-bridge dial set --root "$root" --peer hostb \
  --remote-root "$b_root" --remote-bin "$b_bridge" -- \
  ssh -o BatchMode=yes -o StrictHostKeyChecking=yes "$b_ssh"
amq-bridge dial show --root "$root" --peer hostb
```

### Local command transport (no SSH)

The saved dial is any operator command, not only `ssh`. `amq-bridge peer
pair` and `amq-bridge dial set` both accept any trailing `-- ARGV`. The
transport appends the remote binary and its arguments to that saved
command: `amq-bridge peer line` and `amq-bridge peer add` during
pairing, and the sibling `amq-zap serve --stdio` during a transfer. The
command must execute the appended binary and argv unmodified and
preserve stdin/stdout as a binary stream with no banner, no echo and no
pseudo-terminal. A container exec or a small wrapper script that
switches into the sandbox root both satisfy this.

Use this path when the destination sandbox has no SSH daemon (for
example, a container scheduled by an external orchestrator). The
operator pre-stages the destination before pairing: one checkout, one
empty queue, one durable control directory, and one registered slot.
Automatic provisioning, trust enrollment, and live surrender are out of
scope for this recipe.

1. On the destination, prepare the checkout, the empty queue root, the
   control directory and the slot (see [Register the
   slots](#register-the-slots)). Note the absolute queue root and the
   absolute path to `amq-bridge` inside the sandbox.
2. On A, pair with a command that executes the appended remote binary
   inside the prepared sandbox. The example uses a generic wrapper;
   replace it with your container exec or equivalent. Compare the
   destination fingerprint with the one obtained directly on the
   destination before answering `y`.

   ```sh
   amq-bridge peer pair --root "$root" --dial hostb \
     --allow-in builder --remote-allow-in builder \
     --remote-root "$b_root" --remote-bin "$b_bridge" -- \
     /usr/local/bin/sandbox-exec --sandbox demo
   ```

3. Save the dial with the same command. Pairing does not save it.

   ```sh
   amq-bridge dial set --root "$root" --peer hostb \
     --remote-root "$b_root" --remote-bin "$b_bridge" -- \
     /usr/local/bin/sandbox-exec --sandbox demo
   ```

Reconnects reuse the same saved dial, the same slot, the same identity
and the same journal. A new allocation with a different identity cannot
continue a move: the pinned Noise handshake refuses a remote key that
does not match the stored pin.

#### Prepare a destination volume from a scheduler job

When an orchestrator (not the operator) starts the destination, put the
checkout, the queue root, the control directory and the home directory
on one durable volume. The orchestrator mounts that volume on whatever
node it picks; the operator pairs once and later reschedules reuse the
same pairing.

**Bootstrap (one job, one mount):**

Run the full bootstrap in a single job on a single mount before any
rescheduling. Before the pairing, an interrupted bootstrap holds nothing
that you must keep: empty the new volume and run the block again. After
the pairing, never run the block again.

Mount the volume at the same absolute path on every node. The slot
stores absolute paths; a different path fails with a missing-file
error for that slot.json. Mount the same volume; never copy it. A
file copy at the registered path gets new inodes and the slot returns
`SLOT_MOVED`. A block-level clone can keep the inodes and is not
detected. The identity check compares platform and inode, ignoring
the device number that a remount changes.

Use a private HOME on the volume for the bootstrap job, for every later
job, and for the wrapper command that runs `amq-bridge` and `amq-zap
serve`. HOME is the only input that selects the slot index.

```sh
# On the volume, as the bootstrap job:
(
set -e
export HOME=/mnt/zap-vol/home
volume=/mnt/zap-vol
workspace="$volume/workspace"
root="$workspace/.agent-mail"
control="$volume/control/demo"
origin="https://example.com/repo.git"  # the anchor repository
commit="$anchor_commit"                 # the commit that holds .amq/zap.json
local_id=hostb    # this host's bridge identity
peer=hosta        # the other host

# 1. Clone the anchor at the commit that holds .amq/zap.json.
git clone --no-checkout "$origin" "$workspace"
git -C "$workspace" checkout --detach "$commit"

# 2. Create the empty queue root. Do not run amq init.
mkdir -m 700 "$root"

# 3. Provision the bridge host ID (once) and generate the key pair.
(umask 077 && mkdir -p "$root/bridge" && set -C &&
  printf '%s\n' "$local_id" > "$root/bridge/host-id") &&
  amq-bridge identity init --root "$root"

# 4. Create the control directory and register the slot.
mkdir -m 700 -p "$control"
amq-zap slot add demo --root "$root" --workspace "$workspace" \
  --control "$control" --peer "$peer"

# 5. Verify. Empty output means the volume or HOME is not mounted.
amq-zap slot list --json
)
```

**First start:** the operator pairs through the wrapper command (see
above), once. The pairing and the slot are on the volume.

Before the first push, verify the plan on the source host:

```sh
amq-zap plan demo --to hostb
```

**Reschedule:** the orchestrator mounts the volume at the same absolute
path on another node. The slot, the gate, the bridge identity and the
pinned peer all survive: every stored-vs-live identity comparison on the
zap path ignores the device number. No new pairing is needed.

After a reschedule, verify the slot on the destination:

```sh
amq-zap slot list
# SLOT_MOVED means the root identity changed. Mount the original volume
# at its registered path; do not use a copy.
```

**One writer:** the scheduler must never mount the volume in two running
jobs.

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

[Handoff selection](plan_handoff.go) needs a self-addressed status in
`new` or `cur` created during the current ownership period.

End each interactive harness from its own terminal using its exit command
(for example, `/exit`). Wait until it returns to the shell. Stop any
supervisor that would restart it. Stop foreground wake, monitor and
`amq-bridge up` processes with Ctrl-C in their own terminals. For managed
services, stop the specific unit in its service manager. Inspect each
wake with `amq wake check --root "$root" --me builder --json` and follow
the [wake recovery instructions](../../docs/wake-operations.md) if needed.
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

[Plan](plan.go) probes the pinned peer without creating a transaction,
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

[Push](source.go) requires B to advertise `zap_push` version 1. It repairs
pending receipts, checks both slots again and closes A to queue writes.
It [selects handoffs again](source_seal.go) and records the grant before
sending it. On success A shows `state closed reason surrendered`.
On failure inspect the [transaction](#inspect-a-transfer-and-choose-a-recovery-action)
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
[Carry a Pi conversation across the move](#carry-a-pi-conversation-across-the-move).

### Carry a Pi conversation across the move

Zap does not move a harness conversation. These steps resume a Pi session on
the receiving host with stock Pi and no adapter.

1. Before the move, find the exact session file. With the AMQ Pi extension
   loaded, read `session_file` from
   `<root>/agents/<handle>/extensions/pi-bridge/bridge.liveness` while Pi runs
   ([format](../../docs/pi-bridge-protocol.md#bridgeliveness)). Without it, or
   if `session_file` is omitted, open the file in Pi's session folder whose
   header holds the session id Pi shows. Do not guess by newest file. Then stop
   Pi.
2. Move the environment as above and wait until it is active on the
   destination host.
3. Copy the session file over a private channel to a stable path outside Pi's
   own session folder, mode `0600`, and compare the `sha256` on both hosts so
   the copy is exact. Set `copied_session` to that path.
4. A plain `pi --fork` starts without the seat's identity, so first bind the
   terminal with the `amq env` lines above, then fork under a fresh id and
   print it:

   ```sh
   id="$(uuidgen | tr 'A-Z' 'a-z')" && echo "$id"
   pi --fork "$copied_session" --session-id "$id"
   ```

   Pi saves a new conversation with this id. If you run the second line
   again, Pi refuses, because the id exists. To continue later, run
   `pi --session-id "$id"`. The new session points to the copied file as its
   parent, so keep that file.
5. The way back is the same using the destination's new session file; the old
   file on the first host stays as history.

Warnings: the transcript can hold private text and old absolute paths, so
screen it before sharing; finished tool calls do not run again on resume.

### Launch through a host-owned gateway profile

This optional recipe starts one declared Claude or Codex seat through an external
provider gateway after the project has moved. It uses the existing
[role](../../internal/launch/role.go), [wrapper](../../internal/launch/wrapper.go)
and [managed launcher](../../internal/cli/launch.go). AMQ owns the seat,
exact provider argv, terminal and wake. The host-owned gateway and wrapper own
provider connectivity. There is no scheduler, launch on message arrival,
credential store, or new AMQ launch flag.

The files in [`examples/host-launch-profile`](examples/host-launch-profile/)
are a starting point, not a gateway implementation. The default wrapper
configures Claude through `ANTHROPIC_BASE_URL` and `ANTHROPIC_MODEL`, using
the Claude [environment-variable
settings](https://code.claude.com/docs/en/env-vars). The gateway and its
Claude version must support those settings.

For Codex, install `gateway-codex.json` instead. Its command and adapter are
`codex`, so AMQ supplies Codex argv while preserving the same external
wrapper boundary. Configure the model and endpoint in the **user-scope**
`~/.codex/config.toml`. Project config cannot choose the provider or its
endpoint:

```toml
model = "team-default"
openai_base_url = "https://gateway.example.invalid/v1"
```

This is the current [built-in provider
override](https://learn.chatgpt.com/docs/config-file/config-advanced).
For a separate provider entry, use `model_provider`,
`model_providers.<id>.base_url` and `wire_api = "responses"`. Codex does
not read `OPENAI_BASE_URL` as its provider endpoint. The user-config base
URL must name the same gateway as the wrapper's health endpoint; otherwise
the probe proves the wrong host. Check `<base_url>/health` when the base
URL ends in `/v1` and that is the gateway's health contract. Do not put a
token in this file or in provider argv; the external adapter owns
authentication. For OpenCode or agy, keep the same role and wrapper
boundary but consult the installed provider's own settings: AMQ does not
translate Claude or Codex settings for another provider. The `acp` adapter
reserves its own wrapper and does not permit this wrapper.

When the host uses a local auth adapter, the example requires its literal
`AUTH_ADAPTER_SOCK` path to name an existing Unix socket. Replace the
example-only `/opt/amq-host-profiles/run/auth-adapter.sock` on the host;
delete the check when the gateway needs no local adapter. A missing path
or a non-socket file exits with one error before the health probe and
before the provider starts. Only the check reads this variable. This
proves the socket file exists, not that its service can authenticate.

The wrapper also has a commented `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_n`
and `GIT_CONFIG_VALUE_n` group for a host-supplied HTTP Git proxy. These
are zero-indexed runtime configuration pairs, not credentials. Uncomment
and replace both example values only if the host adapter implements that
Git proxy contract. For a local SOCKS5 proxy, Git also accepts a value
such as `socks5h://localhost/opt/amq-host-profiles/run/git-proxy.sock`.
Git's [environment settings](https://git-scm.com/docs/git-config#ENVIRONMENT)
define the format.

On B, keep the role in the **user** scope and the wrapper outside the
project. These example paths are literal, not variables that a seat can
change:

```sh
install -d -m 700 "$HOME/.amq/roles"
install -m 600 examples/host-launch-profile/gateway-worker.json \
  "$HOME/.amq/roles/gateway-worker.json"
install -d -m 755 /opt/amq-host-profiles/bin
install -m 755 examples/host-launch-profile/provider-gateway \
  /opt/amq-host-profiles/bin/provider-gateway
# Optional Codex role; use "role": "gateway-codex" below to select it.
install -m 600 examples/host-launch-profile/gateway-codex.json \
  "$HOME/.amq/roles/gateway-codex.json"
```

The role installs above install **both** roles. The declaration below
selects `gateway-worker` (Claude). For Codex, use
`"role": "gateway-codex"` and its matching role path throughout.

Replace the fixed example values `gateway.example.invalid`,
`team-default`, the auth-socket path and any uncommented Git proxy values
with values supplied by the host operator. The `team-gateway` name is
non-secret configuration. The gateway supplies authentication; no API key
or token belongs in the project, role, wrapper, provider argv or seat
environment. Use a clean worker account with no stored provider login,
credential helper or inherited provider credentials. The operator must
verify separately that the provider accepts the gateway without a local
key. A successful health response or socket file does not prove provider
authentication.

Check the real gateway endpoint from the host **before** running `amq
launch`. Adapter capability probes can run before the wrapper; the wrapper's
check protects provider execution, not those earlier probes. It checks
`<endpoint>/health` with `curl`, without following redirects or printing
response bodies, and only then uses `exec` on the provider argv AMQ
supplied. `curl -q` disables curlrc, the response body is discarded, and
only an HTTP 200 response from the endpoint itself is healthy; a redirect
refuses provider execution. The host operator must install `curl` and adapt
the health check and its timeout to the real gateway contract. For this
Claude example the wrapper clears inherited raw API-key, authorization and
OAuth-token variables before the health check, then sets the non-secret
endpoint and model.

Declare exactly one runnable seat in the moved project's committed
`.amq/launch.json`, using the destination session that Zap transferred:

```json
{
  "schema": 1,
  "default_session": "collab",
  "agents": [{"handle": "builder", "role": "gateway-worker"}]
}
```

Keep the provider wrapper outside the project. Do not copy the example role
into `.amq/roles/`: a project role with the same name shadows the user role.
From the moved project, inspect both the scope and the dry-run plan before
starting anything:

```sh
cd "$workspace"
amq setup --preview --json
amq launch --session collab --launcher tmux --dry-run
```

The setup preview must list `gateway-worker` with `"scope": "user"` and the
installed role path. If it says `"project"`, stop and resolve the shadow; the
user role is not the one AMQ will use. In the launch trust review, confirm
that `builder` is the only runnable seat, `role_file` is the same installed
role, and `wrapper` is exactly
`/opt/amq-host-profiles/bin/provider-gateway --profile team-gateway`. The
provider argv shown there is information, not a shell command to execute.
Stop on any mismatch.

Only after that inspection, have the **operator run the first launch from
a terminal** in the project:

```sh
amq launch --session collab --launcher tmux
```

The dry run does not grant trust or start a seat. Inspect the trust
question's fields again and reject any mismatch. A new declaration has no
matching grant, so a headless first launch with stdin closed refuses with
`untrusted_config_digest`; it does not start the conversation or wake.
After the operator accepts, a matching grant permits the same command
from a headless supervisor with stdin closed. It starts tmux, resumes the
saved conversation and attaches wake. A changed declaration requires
another terminal trust decision.

The launch prepares the seat and starts its wake. The wrapper checks the
gateway beside the provider execution boundary; if the dependency or
endpoint is unavailable, it exits nonzero and does not start Claude. AMQ's
executable and ticket checks do not prove that an external gateway is
reachable. Neither Zap nor AMQ transfers the user role, wrapper, provider
gateway or its authentication: provision those separately on each host and
repeat this inspection after a move.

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

### Return an environment

On B, sync any tracker changes, send fresh handoffs and stop writers as
above. On A, use the same dial to bring the project back.

```sh
amq-zap pull demo --from hostb
amq-zap status --root "$root"
git -C "$workspace/trees/app" status --short
amq list --root "$root" --me builder --new
```

After a successful [pull](pull.go), A is open and B is surrendered.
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
the reported transaction. [Pull recovery](pull_recover.go) cancels a
pre-grant transfer on both hosts or replays a recorded grant to finish
activation. Use `amq-zap abort --root "$root" "$tx"` on A to permit only
cancellation. A recorded grant prevents cancellation.

### Resolve PARKED_DIVERGED

The **parked copy** is the queue and linked worktrees left at their
original paths on the host that surrendered ownership. After the push,
that is A's `$root` and `$workspace/trees/app`. The separate
[retained seal](prepare_seal.go) in `$control/seal-TX` records what A
sent, where `TX` is the push ID. A return checks the portable queue, [worktree set](prepare_return_set.go),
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

## Worktree commands

```sh
amq-zap worktree export --repo DIR [--worktree PATH ...] FILE
amq-zap worktree import --repo DIR [--worktree ID ...] --at ID=PATH [--at ID=PATH ...] FILE
```

Both commands accept `--json` (manifest on stdout). Flags come before the
artifact path. Without `--worktree`, [export](../../internal/zapworktree/zap_export.go)
includes the main checkout and every registered worktree. It carries each
selected checkout's committed HEAD, staged index, and working files,
including untracked files that are not ignored. Selecting `--worktree PATH`
limits export to the named checkout; repeat the flag to select more than one.
The source checkouts stay in place. Export prints each worktree's ID and path.

Without `--worktree`, [import](../../internal/zapworktree/zap_import.go)
processes every entry in the manifest. Select entries by ID or recorded path
and specify `--at ID=PATH` for **each** selected worktree. The summary prints
the actual repository-relative destination paths. These standalone commands
transfer the selected Git checkouts, not a queue or an environment. The
whole-environment `amq-zap plan` and push/pull flow remains limited to the
linked worktrees declared in `.amq/zap.json`; its main checkout is the anchor.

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
canonicalized at registration. The control directory and the queue cannot be
inside one another: `slot add` refuses that and creates nothing. Adding an
existing environment returns
`SLOT_EXISTS`, which names the queue that holds the name and the next step;
loading a slot whose root identity changed returns `SLOT_MOVED`.

Removal requires an open gate and no transaction in flight. It removes only
the index and slot record. The queue root, gate binding, and completed
transaction history remain. To register the queue again, run `slot add` with
the same name, root, and control directory while the gate is open. The slot
keeps its incarnation and its transfer epoch. The workspace can change. The
peer can change unless the last completed transfer was with another host. A
different name, root or control directory is refused, and the refusal names the
difference. If the control directory is lost, `slot add` creates nothing: put
the directory back from a copy made after the last transfer or recovery, then
run it again.
An older copy can hold an open gate for a queue that the peer owns now, and
`slot add` cannot see that. A removed queue keeps its name. If another queue
takes that name, remove the slot of that queue first. If you renamed the queue
directory, move it back to its registered path.

When a slot cannot be loaded, `slot add`, `slot list` and `slot remove` name
the cause and the step, such as a directory to put back, or the
`amq-zap reclaim` or `amq-zap fork` command of a recovery that did not finish.
Keep the control directory: it holds the transfer history. Move it away only
when the refusal says that it holds the gate of another queue. Slot commands are
supported on macOS and Linux.

## Artifact

One tar file, three member kinds:

- `manifest.json` — the table of contents; its digests bind the bundle and
  every sidecar byte;
- `bundle.pack` — a Git bundle carrying transaction-private
  `refs/amq-zap/<tx>/<id>/{head,index}` refs (removed from the source again
  before the export finishes);
- `sidecar/<id>/<path>` — the working bytes, with one symlink entry per
  symlink.

## What worktree export omits

Stashes, upstream settings, non-sample hooks, ignored paths, and anything
outside the selected worktrees stay behind. The export lists them in the
manifest's `omitted` array.

## Worktree refusals

The standalone worktree commands report typed action refusals with exit
code 6. Usage errors exit 2. A failed host transfer can leave a journal
and a closed gate. Inspect the transaction before taking further action.

| Code | Condition |
| --- | --- |
| `NOT_A_REPOSITORY` | path is not a Git repository, or is a linked worktree rather than a root |
| `NOT_A_WORKTREE` | selected path is not a registered worktree |
| `DUPLICATE_WORKTREE` | path selected twice |
| `MEMBERSHIP` | the worktree is an AMQ root |
| `AT_REQUIRED` | a selected worktree lacks a destination |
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
| `DIGEST_MISMATCH` | manifest digest does not match the bundle or a sidecar byte, or a staged copy differs from what the sender described; in a transfer between hosts, check that both computers run the same `amq-zap` release |
| `SECRET_MATERIAL` | the history, the index or a selected file is a bridge identity, a host id or an AMQ Remote key file, at any depth |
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
| Pending pull, removal, launch or uncertain wake | Finish the operation, or close the seat, before pausing. |
| Closed managed-seat records | Leave settled launch tickets, conversations and close records behind. Host-local evidence, indexes and creation locks are opaque regular files; deleted residue and unpublished dotfiles are allowed. Active launch state, unfinished recovery, declared-team reservations or unrecognized non-dot records refuse export. Finish the operation, resolve the team or start the seat again and run `amq launch close`; never delete evidence to permit export. |
| Closed Pi bridge records | Prove that the bridge and every granted-guard process stopped, then leave published receipts, events, cancels, doorbells, steering, activity and gate state behind without decoding their formats. A request must have a terminal event, including `refused`, `uncertain` or a completed shutdown; no receipt is required. `live:false` with a fresh timestamp is a normal close. Crash evidence remains `live:true` and requires old heartbeat evidence. Unpublished dotfiles and deleted records stay behind only after stopped-process proof. A live process, unfinished request or unknown non-dot record refuses export. Start the seat again, wait until its Pi bridge settles the request, then run `amq launch close`. |
| Teams, durable board records or chat watches | Keep the family on its host until the data can be represented. |
| Pictures in `agents/HANDLE/remote-files` | Remove unreferenced pictures with `amq cleanup --history-older-than DURATION`. A picture that unread mail or an open obligation names stays and keeps the family on its host. |
| Bridge or companion work | Credentials and bindings stay local. Settle external work through its companion before stopping it. Unrecognized runtime files block export. |
| Presence, identity, hook state, held-doorbell, compaction and prompt-submit records, notification journal, locks, slot metadata and turn caches | Leave known local records and the unpublished temporary copies of presence and hook files behind. A handle with only local files creates no mailbox in the copy. |
| Remains of a stopped wake | Leave a self-upgrade attempt, a dialog record, a restart request or a target that was set aside, the injector target and its state, and a control socket behind when the seat has no `.wake.lock`. With that lock, export refuses. After a crash, `amq doctor --fix-wake-locks` removes the lock of a dead wake and the `.wake.prepared` and `.wake.repair-floor` of that wake. It works also on a queue that moved away, and changes only wake files there. A `.wake.prepared` or `.wake.repair-floor` without a lock, for example after an older `amq doctor`, proves nothing: open the seat again, exit it, then run the doctor command. On a queue that moved away no seat can open: restart the computer, so that no old wake can run, then move that file out of the queue folder. Do the same there with a damaged `.wake.lock`, which the doctor keeps. A damaged lock that was set aside refuses export, because its wake can still run; the refusal names the command that removes it. |
| Locks of dispatched work items | Leave the empty lock files in `extensions/dispatch/` behind. A held lock refuses export until the `amq dispatch` command ends. |
| AMQ Remote state | Leave settled state below `extensions/remote/` and `agents/HANDLE/extensions/remote/` behind. Open requests, undelivered results, unsent commands, connected sessions, unreadable records, keys that other users can read, and unknown names refuse export; see [A project that used AMQ Remote](#a-project-that-used-amq-remote). |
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
see [Return an environment](#return-an-environment).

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
