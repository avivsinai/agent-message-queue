# Wake inspection and recovery

Reference for `amq wake`. Read-only checks, process and injector identity, doctor, repair, owner recovery, and retirement. Return to [Wake operations](../wake-operations.md).

## Inspect before mutation

Run `amq wake check --me <agent> --json` before stopping, repairing, or
replacing a wake. The check is read-only. Its `restart_capability` is
`agent_safe`, `operator_only`, or `unavailable`, and it supplies the next
action when one is safe. Only `agent_safe` authorizes an automated agent to
act. `operator_only` requires the owning terminal or supervisor.

A non-TTY agent must preserve a live wake unless the check reports
`agent_safe`. The check is advice, not mutation authority: every mutating
command revalidates the current process, target, generation, root, and owner
state before it changes anything.

`amq wake restart` asks the live wake, through its control endpoint, to
restart itself. On macOS the wake accepts a requester that presents the owner
token and either runs in the owner's OS session or descends from the exact
owner process, so a harness tool that runs commands in a session of its own
under the agent qualifies. When the wake refuses, the requester's error and the
wake log name the reason, and the request is marked refused so it does not hold
a later restart or self-upgrade. A pending request whose requester exited
before the wake took it is marked refused at the wake's next self-upgrade
check. A wake from an older release refuses without a reason; its request
stays pending until the next `amq wake restart` adopts it.

`wake check` and `doctor` JSON has two schemas. Schema 1 is the default and is
byte-compatible for a missing lock; a live or stale lock adds
`wake_generation`, `wake_target_digest`, `started_at` (the lock's start time),
and `baseline_at` (when this generation published its prepared marker, after
its startup baseline snapshot) when they exist (omitted when empty). Schema 2
is explicit with `--json-schema=2` (which requires `--json`). It gives a closed
action kind, actor, reason code, and an argv command object for a directly
executable action or a safe operator diagnostic. Missing evidence is JSON
`null`, including `wake.generation`, `wake.target_digest`, `wake.started_at`
(the lock's start time), and `wake.baseline_at` (as in schema 1);
`image.status="unknown"` is a real classification, not an error. In doctor
schema 2, each wake-lock entry carries the same decision under `wake_check`.

`live_wake` (schema 2: `wake.live`) proves that the lock's exact process
exists; it does not prove delivery. On macOS the check also sends a read-only,
generation-bound request through the control socket and waits at most one
second for the notification loop to answer. Schema 1 reports `health_status`
and `health_detail`; schema 2 reports `health.status` and `health.detail`.
`healthy` means the loop answered with an armed watcher and no scan retry or
input recovery pending. `degraded` means the loop is retrying or needs input
recovery. `unresponsive` means an advertised loop did not return a valid
answer; restart then requires its owning terminal or supervisor. Older wakes
without the protocol, and Linux wakes, report `unknown`. An unproven loop
reports wake status `unverified`, and a failed loop reports `degraded`;
the live process claim is preserved. When the wake state changes while the
check inspects it, the check reports wake status `unverified` with
`live_wake` false and tells the caller to run `amq wake check` again. This
check does not prove that a harness received or consumed a doorbell. Use a
drained receipt for consumption proof.

A presence note has its own `note_at` timestamp. `presence set` changes it
only when the note text changes; wake and mailbox activity update
`last_seen`, not `note_at`. `presence list --json` and `who --json` include
the note timestamp. Board shows the note with its own age, removes it at the
configured liveness bound, and labels it age unknown when a legacy record
has no valid timestamp. A fresh wake never makes an old note fresh.

`doctor --ops` probes advertised loop health in both JSON schemas and text output. Schema 1 adds
`health_status` and `health_detail` to the wake row; schema 2 uses `wake_check.health`.
A degraded or unresponsive loop also produces a warning hint. A valid process lock alone does not prove loop health.

`image_status` (schema 2: `image.status`) is `outdated` when the recorded
running version is older than this installed CLI. `different` reports other
confirmed image differences, including same-version rebuilds. Installing a
new CLI does not prove that an existing wake upgraded; inspect `self_upgrade`
in schema 2 and follow the reported next action.

The co-op Stop hook (`amq coop hook stop`, installed by `amq coop install-hooks`)
blocks a stop only for mail no wake will ring for. Mail that the co-op wait
hook rang for still counts once: that ring is an attempt, not a delivery. With no live wake, every pending message counts. Under a
live wake, only mail created at or before `baseline_at` counts, because a wake
started with `--baseline-existing` never rings for that cohort. Every message
counts when a live wake has no `baseline_at` yet (its baseline is not done) or
when the lock changes while the hook reads it. A live wake that is demoted
or parked signals through its own pane attention and `doctor --ops`
(`doorbell_parked`); the Stop hook does not duplicate that.

When the Stop hook lets the main agent stop, it also reminds the agent once
of each request it read that is still pending: owed by the same rule as
`amq thread open --owed-by <me>`, with no answer and no acknowledgement, such
as a status line or a handoff. The reminder names the subject and age of each
request, says "Read its thread first.", and gives the reply that closes it, as
`amq drain` prints it. It also says: "If you still work on it, end your turn
again; no reply is needed. If you are blocked or will not do it, say so:
`amq reply --id <id> --kind status --notify passive --body "<one line>"`."
The hook names up to 3 requests, then "and N more" with the listing command,
and records every named or counted request in `.stop-owed-state.json`, so it
does not remind of it again while that record lasts. It never reminds the
`user` handle. It reminds nobody on an attended seat, at a subagent stop,
while the mailbox is in recovery, while mail that the hook announced is still
unread, after 5 blocks in one chain, or when the scan takes over 500 ms,
fails, or the reminder cannot be recorded. The hook reads the thread header
cache but never writes it. On a large mailbox with no cache the scan can take
over 500 ms, so there is no reminder until `amq drain --for-turn` or a
session start builds the cache.

At startup, a wake prepares a missing mailbox, resumes interrupted preparation,
and publishes its complete inbox last unless a sender creates the inbox first.
For an established mailbox the watcher retries a temporarily missing `inbox/new`,
and for a preparation error the wake names the path to fix before restarting.

The wake child appends full runtime diagnostics to the private
`agents/<agent>/.wake.log`; the controlling terminal receives only
terminal-safe attention output, so fatal-error text stays out of full-screen
agent composers. A wake that ends writes a last line
`amq wake: ended: <reason>` (`signal <NAME>`, `stop requested`, `harness
exited`, `owner observation failed: <text>`, or `error: <text>`); a log with no
such line means the wake was killed or the machine stopped. It prints notice text and runtime diagnostics to a
terminal only when it is that terminal's foreground process group, for
example a wake that runs in the foreground of its own pane; each notice line
then ends with CR LF. A wake that runs behind a harness, such as a background
job (`&`) or the wake of `amq coop exec`, writes only non-printing signals to
that terminal: the OSC 0 title, a bell, and an OSC 9 or OSC 777 notice where
the terminal supports one. It drops diagnostics that have no log. A wake under
`amq coop exec` never prints text to a terminal. Output to a destination that
is not a terminal, such as a log file, is always plain text. A new wake
truncates the log when it has reached 1 MiB, and
the 30-second maintenance tick checks again, so a long-lived wake bounds its
own log. In a log, a notice that repeats the previous notice is counted
instead of written again; one timestamped line reports the count before the
next different notice. The keepalive launcher's detached variant is in
[the keepalive reference](../amq-keepalive.md#detached-wake-diagnostics).

Inside tmux, `TERM_PROGRAM` names tmux, so the wake asks tmux with
`list-clients` which terminals show its pane (`client_termtype`): each client
whose session holds the pane, also through a grouped session. When one of them
is iTerm2 or Ghostty, the wake sends the OSC 9 notice wrapped for tmux
passthrough; tmux writes it to every client that shows the pane. Other
terminals, a pane that no client shows, or a failed query get the title and
bell only. Use
regular tmux, not `tmux -CC`: a control-mode client reports no terminal type
and gets no passthrough. Set `allow-passthrough all` (tmux 3.4 or later); with
`on`, and in tmux before 3.4, tmux passes the notice only from a visible pane.
On macOS, with the input guard on, set `focus-events off`: otherwise tmux sends
focus reports to each program that turns them on, and the guard reads each
report as typing and holds the doorbell for the release time
(`input_stale_for`, at least 5m for a likely draft). Linux has no
input guard, so this does not apply there. Inside tmux, `amq doctor` reads the
terminals that show its own pane, `allow-passthrough` as it applies to that
pane and the server's `focus-events`, with `list-clients` and `show-options`;
it never changes them. It warns about `allow-passthrough` only when iTerm2 or
Ghostty shows the pane or no terminal named itself, and about `focus-events`
only on macOS.

A notice for a person (the terminal title, the OSC 9 or OSC 777 notice, and a
desktop notice) is addressed as `AMQ: <handle>@<project>[:<session>]`; the
terminal title reads `AMQ attention: <handle>@<project>[:<session>]`. The
project is the project name that a sent message carries: the project file's
`project`, else the name of the project file's directory, else the name of
the directory that holds the base root. The notice says who sent the mail
and its subject, not the agent's drain instruction. Message priority alone
marks it urgent (`Urgent mail from`, `N urgent messages`, or `N messages, K
urgent` when only some are urgent), whether or not the harness is
interrupted. Operator input (`--inject-cmd`, `--interrupt-notice`) changes
only the harness input, not the person's notice.

The same title and one notice also mark a tab whose seat waits on the owner:
`AMQ: <address>` with "1 request waits on you." or "N requests wait on you.".
They go through the same attention output, so a wake that writes to a log
writes the line there. Wake finds the open requests that the seat asked `user`
by the rule of `amq owner list`, from the headers in the seat's own
`inbox/new`, `inbox/cur` and `outbox/sent` only, in files named in the last 14
days. It looks at wake start and at each 30-second maintenance tick, after
that tick's doorbell work, and reads the headers only when one of those
folders changed. It reads the folder state before the headers, so a file that
arrives during the read is seen at the next tick. A message file that cannot
be read is skipped, as `amq owner list` skips it: the requests that were read
still mark, the file is logged once, and the next tick reads again. After a
folder that cannot be listed or a failed mark, it keeps the old folder state
and tries again at each tick. It logs that error once, and again only after a
good look. Each request marks once: `.wake-owner-marks.json` in the seat
folder keeps a marked id while the request is in the seat's mail of the last
14 days, also after the owner answers, and across a wake restart. A look that
skipped a file drops no id. If the record cannot be read at wake start, the
wake logs it once, marks nothing, and reads it again at each tick. If it
cannot be written, the wake logs it once and marks those requests no more
while it runs. A record over 64 KiB is not written, so the last good record
stays. Wake never clears the title: the harness's next title write replaces
it. A request to `buzz` or `amq-remote` does not mark, as in `amq owner list`.

## Doctor

`amq doctor --ops` reports queue depth, sibling-session backlog, DLQ age,
presence freshness, integration hints, and wake health. Wake locks have two
conservative problem states:

- `stale`: AMQ proves that the recorded process is gone, mismatched, or not the
  same `amq wake`. `--fix-wake-locks` rechecks and removes only this exact lock
  and the `.wake.prepared` marker that the same wake wrote.
  After a machine restart, `amq wake`, `amq coop exec`, and
  `amq doctor --fix-wake-locks` each replace a proven-stale lock themselves; the
  PID the lock records may name an unrelated process.
  When the lock's image or restart stage lives under a directory that no longer
  exists, `amq wake check --json --json-schema=2` reports
  `action.reason_code=binary_dir_gone`, and `amq doctor --ops --json` reports
  `reason=binary_dir_gone` on the entry in `ops.wake_locks`; both name
  `amq doctor --fix-wake-locks` as the next action instead of a raw ENOENT.
- `unverified`: AMQ cannot prove ownership or staleness. Startup fails closed
  and doctor preserves the lock for operator inspection.

Run at a project (base root), plain `amq doctor` shows one `Wake locks` row for
the base root and every session under it, with stale counts by session, and
`amq doctor --fix-wake-locks` rechecks and removes the proven-stale locks of
that whole project; a session whose repair is refused is reported with its
reason and does not stop the others. Unverified locks stay preserved.

Stale-lock removal and staged-executable deletion use independent identity
checks. If a stage no longer matches its saved file identity (for example,
device numbering changed after a reboot), cleanup preserves that file and
prints its path, while exact stale-lock removal can continue. Doctor also
quarantines an abandoned restart record while preserving its unmatched stage
when no wake lock exists. This does not authorize deleting the retained file.

Wake-lock repair follows the session guard. A target outside the authenticated
pinned base is inspected but not changed unless the command has an explicit
root and `--ignore-session-pin`. A guard refusal is a structured doctor error;
doctor otherwise exits 0.

`notifier_live` means the wake-lock inspector confirmed a live wake process.
It proves only that a live wake process owns the entry, not that a doorbell was
delivered or read. `hook_live` means a
co-op wait hook of the agent's Claude Code session or Codex chat holds its
doorbell; it
proves that a process waits to wake the session, no more. `recent_activity`
means only that `last_seen` is fresh. AMQ does not claim `consumer_live`
without a separate monitor heartbeat or lock.

## Injector identity

AMQ identifies an external injector (`--inject-via`/`--wake-inject-via`) by its
resolved executable path and its ordered fixed arguments
(`--inject-arg`/`--wake-inject-arg`), which `.wake.target` stores as
`inject_via` and `inject_args`. Put any provider target identity that
distinguishes a pane, window, or session in those fixed arguments. Environment
variables and external provider configuration are not part of the identity, so
repair, recovery, and retirement cannot detect a target change made only
through them: after repointing a provider that way, restart the wake.

## Repair

`amq wake repair --me <agent>` can replace a proven-stale inject-via wake. It
can also supersede an unverified ownerless generic lock only after the saved
target and continuity state pass the same fail-closed validation. Raw TTY
wakes, owner-bound or invalid claims, and leftover targets without an eligible
lock are not repairable.

Repair requires a private mode-0600 `.wake.target` whose digest matches the
lock. It also requires `.wake.repair-floor` to match the exact generation,
target, physical root, boot, and owner state. The floor contains only the file
identities already suppressed by that wake, not message IDs. Repair passes it
to the replacement instead of taking a new inbox baseline, so arrivals during
downtime and same-name DLQ retries remain eligible. Missing, corrupt, or
mismatched continuity state requires a normal wake restart.

A queue that moved to another computer accepts no new wake, so repair refuses
there before it changes a file. `amq wake check` then names
`amq doctor --fix-wake-locks`, which removes the proven-stale lock and starts
no wake.

Replacement diagnostics go to `agents/<agent>/.wake.repair.log`. Repair must
not keep output pipes open after its command response exits. `doctor --ops`
may report `target_present`, `repair_available`, and `repair_reason`, but it
never starts a wake.

## Owner recovery

`amq wake recover-owner` releases one cooperative owner claim. A live owner
must present the AMQ-managed `AMQ_WAKE_OWNER` token. A conclusively dead owner
does not require the token. There is no force mode: unknown, live, legacy, or
malformed owner state is preserved.

## Retirement

`amq wake retire` requires the expected absolute inject-via executable and its
ordered fixed arguments. It stops only an identity-confirmed live inject-via
wake with an unchanged saved target, using Linux pidfd signaling or the Darwin
control socket. It can also remove an exactly bound proven-stale lock.
`--if-generation` is a compare-and-swap against the generation from
`amq wake check`: schema 1 reports `wake_generation` and `wake_target_digest`
(omitted when empty); schema 2 reports `wake.generation` and
`wake.target_digest` (JSON null when absent). A replacement published after
that check is refused and preserved.

`--takeover` is an explicit take by another surface of the same user, such as
a desktop app retiring a wake that a CLI started. The caller still passes its
own `--inject-via`; retire adopts the saved target's injector identity and
retry policy instead. It requires `--if-generation`. The generation, lock,
process-identity and owner-bound checks still apply, so a replaced or
owner-bearing wake is refused.

Darwin does not signal by numeric PID. A process that appears between the last
identity recheck and TERM/KILL is never signaled; raw numeric signaling is
`operator_only`. Live inject-via retirement uses the cooperative control
socket. Raw wakes are stopped from the owning terminal or supervisor.

Retirement preserves mailbox contents. Exact lock removal is its commit point:
a failure before that point is `refused`; a later target or state cleanup
failure is `retired_with_residue`, an exit-0 success with a warning. The other
successful result is `retired`. A wake that removes its own lock while exiting
from the retire's SIGTERM is `retired` once that exact process is gone; a lock
that vanishes while the process stays alive is `refused`. A replacement
generation is never selected for cleanup.

The lifecycle boundaries are:

- `repair` replaces a proven-stale eligible inject-via wake.
- `recover-owner` releases one cooperative owner claim.
- `doctor --fix-wake-locks` removes one proven-stale lock and the prepared
  marker of its generation.
- `retire` stops an identity-confirmed inject-via wake.
- launchd, systemd, or the owning shell stops a raw wake.

Retirement does not unload a supervisor and cannot promise that the supervisor
will not start another wake. Long-running wake and monitor supervision belongs
to launchd, systemd, or another layer above daemon-free AMQ. The
[co-op guide](../../COOP.md#supervisor-recipes) owns supervisor recipes; the
[keepalive reference](../amq-keepalive.md) covers the macOS companion.
