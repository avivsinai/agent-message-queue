# amq-zap

`amq-zap` moves an AMQ environment and its selected linked Git worktrees to
another computer. It can also export one seat or transfer Git worktrees without
moving the queue. The source closes before a granted project move; work continues
in the open, active copy. Start fresh harness sessions on the receiving host.

Use the same AMQ release on both hosts, with Git and your harness installed.
[Homebrew](../../INSTALL.md) and the [release archives](../../.goreleaser.yaml)
include `amq-zap` on macOS and Linux. The Windows archive omits it.

```sh
brew install avivsinai/tap/amq    # or brew upgrade amq
amq-zap --version
amq-bridge --version
command -v amq-bridge
```

Use owner terminals outside managed seats for setup. Run each step only after
the preceding one succeeds.

## Prove a move with a disposable project

Start with the self-contained proof when both computers are available:

```sh
amq-zap demo USER@HOST
```

The demo creates new projects, moves unread work and uncommitted edits, proves
divergence handling, pulls the project back, and cleans up its own artifacts.
It refuses inherited AMQ pins and existing generated paths. Read the SSH,
shell, path, fingerprint, and cleanup requirements in
[Prove a move](../../docs/zap/move.md#prove-a-move-with-a-disposable-project).

## Move a project to another host

Follow [Move a project to another host](../../docs/zap/move.md). After preparing
both checkouts, integrations, slots, and handoffs, the central commands are:

```sh
amq-zap plan demo --to hostb
amq-zap push demo --to hostb
amq-zap status --root "$root"
```

`plan` checks the move without creating a transaction or pausing the queue.
`push` closes the source to queue writes before it sends the grant. Keep the
source closed after a grant and inspect a failed transaction before retrying.
The guide includes the required preparation and destination checks; the three
commands alone are not the whole procedure.

### Prepare the two checkouts

The committed `.amq/zap.json` scope, membership rules, empty destination queue,
and Git layout moved to [Prepare the two checkouts](../../docs/zap/move.md#prepare-the-two-checkouts).

### Share open Beads work

The shared Beads remote and destination initialization moved to
[Share open Beads work](../../docs/zap/integrations.md#share-open-beads-work).

### Tracker through a host broker

Tracker broker setup and credential boundaries moved to
[Tracker through a host broker](../../docs/zap/integrations.md#tracker-through-a-host-broker).

### Pin the hosts

Bridge pairing and host verification for the move moved to
[Pin the hosts](../../docs/zap/move.md#pin-the-hosts).

### Local command transport (no SSH)

The operator-selected local transport and its limits moved to
[Local command transport](../../docs/zap/integrations.md#local-command-transport-no-ssh).

#### Prepare a destination volume from a scheduler job

The scheduler-job destination preparation moved to
[Prepare a destination volume](../../docs/zap/integrations.md#prepare-a-destination-volume-from-a-scheduler-job).

### Hand off work and stop writers

Required handoffs, writer shutdown, wake checks, and prompt-capture handling
moved to [Hand off work and stop writers](../../docs/zap/move.md#hand-off-work-and-stop-writers).

### Register the slots

Slot registration on both hosts moved to
[Register the slots](../../docs/zap/move.md#register-the-slots).

### Check a transfer

Plan checks, handoff waivers, seat previews, and active-writer diagnosis moved
to [Check a transfer](../../docs/zap/move.md#check-a-transfer).

#### A project that used AMQ Remote

Phone-session settlement, old-mail cleanup, and remote-state exclusions moved
to [A project that used AMQ Remote](../../docs/zap/move.md#a-project-that-used-amq-remote).

### Push a transfer

Grant recording, source closure, and failure handling moved to
[Push a transfer](../../docs/zap/move.md#push-a-transfer).

### Start the seats on B

Destination status, Git and mail checks, pull-back, and startup order moved to
[Start the seats on B](../../docs/zap/move.md#start-the-seats-on-b).

### Carry a Pi conversation across the move

Pi session export and restoration moved to
[Carry a Pi conversation](../../docs/zap/integrations.md#carry-a-pi-conversation-across-the-move).

### Launch through a host-owned gateway profile

The host-owned launch profile and credential boundary moved to
[Launch through a host-owned gateway profile](../../docs/zap/integrations.md#launch-through-a-host-owned-gateway-profile).

### Transfer command flags

`plan`, `push`, and `pull` flags moved to
[Transfer command flags](../../docs/zap/move.md#transfer-command-flags).

## Run one seat on another host

To export one worker without moving the project, follow
[Run one seat on another host](../../docs/zap/seat.md). This path selects one
mailbox and worktree and does not widen to siblings.

## Worktree commands

Git-only `worktree export` and `worktree import` moved to
[Worktree commands](../../docs/zap/worktrees.md#worktree-commands).

## Registered slots

Slot add, list, and remove behavior moved to
[Registered slots](../../docs/zap/worktrees.md#registered-slots).

## Artifact

The transfer artifact format and integrity checks moved to
[Artifact](../../docs/zap/worktrees.md#artifact).

## What worktree export omits

Excluded files and secret-material refusals moved to
[What worktree export omits](../../docs/zap/worktrees.md#what-worktree-export-omits).

## Worktree refusals

Typed worktree export and import refusals moved to
[Worktree refusals](../../docs/zap/worktrees.md#worktree-refusals).

## Environment

Environment selection and resolution moved to
[Environment](../../docs/zap/worktrees.md#environment).

## Return an environment

Pull-back and return-set behavior moved to
[Return an environment](../../docs/zap/recovery.md#return-an-environment).

## Resolve PARKED_DIVERGED

The divergence remedy moved to
[Resolve PARKED_DIVERGED](../../docs/zap/recovery.md#resolve-parked_diverged).

## Save a paused queue and inspect an offline copy

Offline export and the omission table moved to
[Save a paused queue](../../docs/zap/recovery.md#save-a-paused-queue-and-inspect-an-offline-copy).

## Inspect a transfer and choose a recovery action

Transaction states, `status`, `recover`, `reclaim`, and `fork` moved to
[Inspect a transfer](../../docs/zap/recovery.md#inspect-a-transfer-and-choose-a-recovery-action).

### Settle a pending abort when the peer is permanently gone

The abort settlement path moved to
[Settle a pending abort](../../docs/zap/recovery.md#settle-a-pending-abort-when-the-peer-is-permanently-gone).

## Settle or abort a transfer

Use [Inspect a transfer](../../docs/zap/recovery.md#inspect-a-transfer-and-choose-a-recovery-action)
to choose the state-specific action, including `recover`, `reclaim`, `fork`, or
settlement of a pending abort. Do not repeat `push` after a grant.

## Recover from the local checkpoint

Checkpoint contents and recovery moved to
[Recover from the local checkpoint](../../docs/zap/recovery.md#recover-from-the-local-checkpoint).

### Archive the checkpoint and review outstanding work

Checkpoint archiving and outstanding-work review moved to
[Archive the checkpoint](../../docs/zap/recovery.md#archive-the-checkpoint-and-review-outstanding-work).
