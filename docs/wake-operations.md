# Wake operations

This reference defines the operator-facing contracts for `wake check`,
`repair`, `recover-owner`, `retire`, self-upgrade, and doctor wake repairs. For
durable file and crash invariants, see
[Wake state invariants](wake-state-invariants.md).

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
[the keepalive reference](amq-keepalive.md#detached-wake-diagnostics).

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
report as typing and holds the doorbell up to `input_stale_for`. Linux has no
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

## Doorbell retry after parking

Fifteen minutes after a cohort parks, its first parked offer becomes one full
built-in, non-Pi raw/paste reminder through every ordinary delivery gate,
including `input_stale_for`. The promotion counts inside the eight-attempt
lifetime cap. An unchanged cohort gets this promotion only once; later offers
stay non-stacking until new mail or a drain forms a new cohort. A gate that
holds the promoted attempt does not spend it. Deferred and attention outcomes
leave the promotion unspent and retime the parked offer instead of making it
immediately due. Attended, external-injector, Claude-native, and Pi delivery
keep their existing behavior. A parked seat with a live, verified Pi bridge
is offered the doorbell again when the same recheck cadence is due, without
stacking reminders; each successful publication writes `amq wake: reminders
for this unread mail stopped; offered the doorbell to the Pi bridge again` to
`.wake.log`. Retries of a busy offer use their shorter retry timing.

## Passive mail

Send or reply with `--notify passive` for mail the recipient can read on
their next turn. It has no notification deadline and never rings or blocks
Stop, including through hook fallback. It still counts on a natural prompt
and is included in ordinary drains. Missing intent uses wake eligibility.
The doorbell line is `: AMQ doorbell run amq drain --for-turn then act on
actionable mail`. `amq drain --for-turn` gives urgent mail first, then other
wake-eligible mail in full, then a digest of each passive message; a passive
remainder never asks for another turn. The prompt hook and the session
mirror also recognize the line an older wake or hook types, `: AMQ doorbell
run amq drain --include-body then act on it`.
Upgrade all live wake and hook binaries before sending passive mail.

## Send a metadata-only webhook

Save this Python 3 example as a private executable outside the project.
Set the HTTPS host and path to your receiver. Put a single bearer token in
a file readable only by the wake owner (mode 0600). Only the file path is
an argument. The script ignores the notification text that AMQ appends.
It reads the current inbox without draining it and builds a new object from
selected fields. Subjects, bodies, labels and local paths stay on the host.

```python
#!/usr/bin/env python3
import http.client
import json
from pathlib import Path
import subprocess
import sys

session, recipient, secret_file, _notification = sys.argv[1:]
rows = json.loads(subprocess.check_output(
    ["amq", "list", "--session", session, "--me", recipient, "--new", "--json"],
    timeout=3,
))
messages = [
    {"id": row["id"], "sender": row["from"], "kind": row.get("kind", ""),
     "priority": row.get("priority", ""), "thread": row["thread"]}
    for row in rows or [] if row.get("notify") != "passive"
]
if messages:
    token = Path(secret_file).read_text(encoding="ascii").strip()
    if not token or not token.isprintable():
        sys.exit("Invalid webhook token")
    data = json.dumps({"session": session, "recipient": recipient, "messages": messages})
    conn = http.client.HTTPSConnection("hooks.example.org", timeout=3)
    try:
        conn.request("POST", "/amq", data, {
            "Authorization": "Bearer " + token, "Content-Type": "application/json",
        })
        status = conn.getresponse().status
    except (OSError, http.client.HTTPException):
        status = 504
    finally:
        conn.close()
    if status == 429 or 500 <= status < 600:
        print("AMQ_INJECT_PROGRESS=deferred", file=sys.stderr)
        sys.exit(1)
    if not 200 <= status < 300:
        sys.exit("Webhook refused the notification")
print("AMQ_INJECT_PROGRESS=accepted", file=sys.stderr)
```

Run from the project with `AM_ROOT` set to the `collab` session root. Use an inbox
dedicated to this receiver. The snapshot can differ from the set that
triggered the wake. An empty snapshot needs no POST. Transport errors defer delivery. A timeout can occur
after delivery, so the receiver must deduplicate by session, recipient and
message ID before acting. A 2xx response acknowledges notification only.
The receiver still needs to drain the mailbox.

```sh
amq wake --me mayor --root "$AM_ROOT" --retry-until injected \
  --inject-via "$HOME/bin/amq-webhook" --inject-timeout 15s \
  --inject-arg collab --inject-arg mayor --inject-arg "$HOME/.amq/webhook-token"
```

## Hold by priority

Holds delay the first notification for wake-eligible mail. Use
`--notify passive` for mail that should never ring.

Each doorbell can start a full-context turn, and mail comes in bursts. Two
opt-in settings let a wake hold its first doorbell.

A hold delays even a single message. It is not burst batching. To combine
arrivals close together, use `debounce` (default `250ms`). The burst window
starts at the first eligible arrival. Keep both holds at `0` when a lone
message should ring promptly.

For example, to delay the first notification by priority:

```bash
amq wake --me claude --hold-normal 5m --hold-low 30m
amq wake config --me claude --hold-normal 5m --hold-low 30m
```

The first command sets the hold on a fresh start. The second changes it on a
running wake. Both write [`.wake.settings`](#live-settings).

- `hold_normal` and `hold_low` (flags `--hold-normal` and `--hold-low`) set the hold for `normal` and `low` mail.
  A message without a priority counts as `normal`. Both default to `0`,
  so holds are off unless requested. The example's `5m` / `30m` is a workload
  choice for batching routine mail, not a default.
- The first undrained message sets one deadline: its inbox arrival time plus
  the hold for its priority. Before the first attempt, a later message can
  pull this deadline earlier, never later. When the deadline passes, the
  first doorbell becomes eligible. Draining all pending mail before then
  cancels it. A drain can take held mail, but respects its message limit
  (default 20, filename order); urgent hold bypass does not change drain order.
- Arrival time comes from the file's modification time in `inbox/new`, not
  the sender's header clock. A restart with the same hold settings reads
  the same file and retains its deadline. A missing or future-dated
  modification time bypasses the hold. No separate hold state is persisted.
- The hold is a setting, not target metadata. It lives in `.wake.settings`, so
  `amq wake repair`, `coop exec`, keepalive, and self-upgrade replacements
  start with the stored hold. A change to the hold applies to the pending
  cohort: a shorter hold releases held mail at the next scan or within 2
  seconds, and a longer hold moves the deadline later from the file's
  modification time. After the first attempt, holds no longer apply.
- `urgent` mail skips the priority hold, including when a cohort is parked.
  A distinct urgent message can revive a parked cohort for one further
  attempt, also when both holds are 0. Urgent mail bypasses debounce and
  still respects input-quiet deferral; urgent mail with the configured interrupt label follows
  the interrupt path. On a plain seat a doorbell can join and submit an idle
  draft after the quiet interval.
- The hold changes only the first doorbell's timing. After an attempt, the
  configured retry and backoff rules apply, including the finite input-attempt
  budget for an unchanged cohort. Injection modes and recovery are unchanged.
  A hold does not ack or delete a message, or guarantee when the recipient
  will drain it.

Use `amq send --priority urgent` or `amq reply --priority urgent` for a
time-critical verdict or unblocking request that should skip the hold.
Ordinary review responses remain normal by default.

## Plain doorbell and the opt-in dialog guard

The default wake is a plain doorbell on every harness and terminal: it types
the doorbell text and Enter (with the harness's own submit keys, such as
Codex's LF before the Enter), or hands it to the bound `--inject-via`
injector, and retries as usual. It installs no hook, holds for no dialog,
and reads no screen, so it always rings and never stays held. The accepted
risk: a doorbell that lands on an open dialog can answer it.

Safety is opt-in per harness. The dialog guard holds the doorbell only for
a dialog that an opted-in writer reports in the `.wake.dialog` marker:

| Harness | Opt-in |
| --- | --- |
| Claude Code | `amq wake install-dialog-hook`, every entry present and its amq binary present |
| Codex | `amq wake install-dialog-hook --harness codex`, then trust and enable **AMQ approval guard** in Codex `/hooks` |
| Cursor | `amq wake install-dialog-hook --harness cursor` |
| agy | `AGY_CLI_OSC7501=on` in the environment of `amq coop exec agy` |
| Grok | Grok's own terminal status under `amq coop exec grok` ([below](#dialog-guard-grok-prompts)) |
| pi | the AMQ pi extension, installed in pi |

`amq coop exec` prints one line on stderr before it starts the harness:
`dialog guard: plain`, or `dialog guard: proper (<harness>)` when the guard
of that harness is on. A guarded launch, or a managed launch with unclear
startup or a bypass flag, writes a `Startup` marker (below). A clear launch
removes one an earlier launch left.

Except for `Startup`, a marker that does not prove an open dialog (older
than 10 minutes, dated in the future, unreadable, or behind an agent
directory that is no longer canonical) holds input only while the AMQ dialog hook of the harness that
wrote it is installed: Claude Code, Codex (trusted) or Cursor. A Claude
Code hook marker names no harness; a marker that cannot be read falls back
to the wake's `--harness`. No dialog hook is installed for agy, Grok or
pi, so an agy, Grok or pi marker holds only while it proves an open prompt
or turn. Otherwise the wake reads the marker as closed and rings, so no
non-Startup hold outlasts 10 minutes without an installed hook. A plain agy launch, which
runs no relay, removes an agy marker an earlier relay left. An open marker
holds as described below. The wake checks the hook without starting a
process and reads the hooks files again only when they change or a hook's
amq binary appears or goes, so an uninstall or a removed binary releases an
aged marker at the next recheck. A hook installed after launch holds at
once, because it writes the markers; startup protection waits for the next
launch.

`Startup` is the exception: marker age alone does not release a guarded
hold. Exact provider evidence, provider exit, or the exact operator close
removes it. An unguarded managed Codex or Pi hold also has a 120-second
evidence fallback. New wake lock generations advertise this behavior as
`startup_hold_capability: marker-v1`. A capable reused wake reads the marker
normally. An older or unknown capability gets no new unguarded managed hold,
while guarded markers keep their existing behavior. `coop exec` never
requests a restart for Startup and never infers capability from a version.

For a live typed doorbell, `amq wake check --me SEAT` names the oldest
delivery hold (a `.wake.dialog` marker or an uncertain pi bridge with waiting
mail), its cause, age, source (main session, child, or bridge), what releases
it, and how the owner can read mail immediately. Both JSON schemas expose
`delivery_hold`. Its `certainty` is `unconfirmed` when the guard still
holds input but the evidence is uncertain. An unknown age omits
`opened_at` and `age_seconds`. The notification loop has its own health
status. A seat with the hook doorbell can report a held typed fallback
while the hook channel remains enabled. Startup also retains its `startup_hold` object. The pre-marker
launch pipe synchronizes one launch until it publishes its decision or
exits and is outside the dialog inspection.

Local send and reply report missing unguarded managed Startup evidence at
120 seconds. Guarded holds retain their existing 10-minute attention
reporting. Follow-up and news notices include the cause observed for a
recipient in the same queue.
The owner Inbox prompt's read action adds `--locate-seat` to the wake check
for that AMQ session and handle. Running it reads the managed Rex inventory
and reports the Rex session, window and terminal block for that seat. An
unmanaged seat, unsupported backend, changed server generation or unverifiable
layout reports an unknown location with a reason. The board snapshot does
not query Rex. Opening the details neither focuses a pane nor answers a prompt.

In both JSON schemas, `seat_location.delivery_hold_reported` says whether
this wake check reports a delivery hold. The existing `delivery_hold` object
gives the cause and certainty. The check does not measure how many messages
a dialog held. An unread count alone cannot establish a hold.

A sender can direct the owner to `amq wake check --me SEAT`. The held
desktop notice names the cause and age on its existing attention cadence.

The guard does not change hold by priority, urgent and interrupt delivery,
the bounded wait while the person types (at most 15 seconds, then attention
only and a retry), or the opt-in `claude-native` injector.

## Attended seats

Attended is off by default. Turn it on for one seat with
`amq wake config --attended=true`, or for every seat of the user with
`--machine`. A person works in that terminal, so the wake never writes to
its input: no doorbell text, no Enter, no interrupt key — whatever else is
true. The one exception is the owner's own command from the chat app: it is
the owner's input, typed on the owner's order.

The person sees the mail as a notice (terminal title, bell, desktop notice),
once per unread cohort, and one more notice when more mail arrives —
whatever transport the wake would otherwise use, including the external
injector (`--inject-via`). On Claude Code or Codex with the co-op hooks
installed, the model learns of the mail at the person's next submit through the
`UserPromptSubmit` hook, and the Stop guard reports unread mail at a turn
end without extending the turn. On Codex, this is a warning line in the
window. Mail that arrives while the seat is idle has the terminal-title
notice described above. The input guard is not needed on an
attended seat: nothing is typed into the terminal anyway.

`attended` is read from the settings file at each wake. A running wake
applies the change without a restart: attended on drops an owed Enter or
pending payload of an earlier delivery (the owner's own queued command
stays), and attended off announces the pending cohort fresh at the next
scan. A wake of an older
release refuses a settings file that carries the key, so before you rely
on it: upgrade and restart every wake, then confirm the live wake took the
setting with `amq wake check --json` (look for `"attended": true`;
`wake.attended` in schema 2). When
`amq wake config --attended=true` accepts the value it prints one reminder:
attended applies to a wake of this release or newer; check with
`amq wake check`.

In `amq wake check --json`, `attended` (`wake.attended` in schema 2) is the live
wake's applied value: a seat with no wake reads `false` even when the settings
file says otherwise.
A seat with no wake reads the setting with `amq wake config`.

## Hook doorbell

When a Claude permission request holds terminal input, the wake can offer
wake-eligible mail to a hook of the same Claude process and session. An armed
waiter can return the doorbell after the main turn ends. Without a waiter, the
main Stop hook can return it at a turn end while the offer is live. Passive
mail and attended seats keep their existing policy. The hook records the
physical inbox file before returning its doorbell. If the hook disappears,
the file stays unread and the wake suppresses terminal replay. A replacement
file has its own delivery. Only the recipient's drain receipt proves ingestion.

If the held seat has no waiter, `amq wake check --me <seat>` and `amq doctor`
show the owner's recovery action. On a supported Claude terminal with the
co-op hooks installed, `amq wake config --me <seat> --hook-doorbell=true`
enables the waiter at a subsequent SessionStart or Stop. To read the mail
immediately in the held session, run `amq drain --me <seat> --for-turn`.

On a Claude Code terminal with the co-op hooks installed, run
`amq wake config --hook-doorbell=true` to let the hook wake the session
when mail arrives. A fresh session can receive mail before its first prompt,
and a draft stays in the editor. The setting defaults to false. Add
`--machine` to set the machine default, or use `--hook-doorbell=false`
to switch a running seat back to its typed doorbell.

A built-in typing wake yields only when the hook covers every unread
message. A message is covered when a waiter holds its lock and no hook
announced the message yet, or when a hook announced it less than 2 minutes
ago: the waiter rang for it, or the turn-end hook reported it. When no
waiter runs, mail that arrives during a turn that a ring started waits for
that turn's end, at most 2 minutes after the ring: the waiter that starts
at the turn's end rings it. For an unheld cohort, the wake otherwise types the
doorbell when the usual delivery guards allow it. This also covers a
missing or stopped hook, and an unread file whose header cannot be read
(only a drain resolves it, by moving it to the dead-letter queue).

With no wake (`--no-wake`), nothing rings a message a second time: the
waiter rings it one time, and the turn-end hook reports it at most one
time. Under a notify-only wake the terminal waiter does not run, as on a
seat with no setting, and the turn-end hook reports only mail that arrived
before the wake started.

The grace runs from the announcement. After a ring that no drain followed
within 2 minutes, the wake starts its typed doorbell one time (the doorbell,
then its usual reminders), also while a waiter holds its lock. The same
applies to mail that the turn-end hook reported and nobody drained. So when
the turn that follows a ring or a report lasts longer than 2 minutes, the
wake can type during that turn. A wake from an older release
refuses a settings file that holds `hook_doorbell` and keeps its last
settings until it upgrades; it keeps typing.

A `PreCompact` hook from a current `amq coop install-hooks` records the
compacting session. The wake holds typed delivery of its unannounced mail
from that record for what remains of the same 2-minute grace. The
`SessionStart` hook at source `compact` ends the matching session's
pending grace without extending it; its waiter takes delivery.
A missing, corrupt or expired record, a different session, or hooks not yet
upgraded keeps the existing typed behavior. The bounded grace observes
Claude's compaction only; AMQ cannot detect whether the editor accepted or
retained typed text.

In `amq wake check --json`, `doorbell` (`wake.doorbell` in schema 2) shows the
channel the live wake published (`typed`, `hook` or `none`) and `waiter_live`
(`wake.waiter_live` in schema 2) reports the lock. With no live wake, `doorbell`
is absent (schema 1) or null (schema 2). A drain receipt records consumption.

Supported releases and verification live in
[Claude wake seams](remote-compat.md#claude-code-wake-seams). `claude -p` never
runs the waiter.

A new owner-bound Pi paste wake waits up to 5 seconds for Pi to report a
model-ready native bridge or to draw its input editor. The screen probe reads
text from the matching tmux pane only after its TTY matches the wake's bound
terminal; it never reads terminal input or captures an image. If neither
readiness signal arrives, the wake logs the timeout and pastes as before. The
existing single re-ring still covers an undrained message. Later writes do not
repeat the startup wait.

## Input guard (macOS)

The input guard is off by default: the wake then uses the quiet window of
input deferral only. The waiting policy and the read fact are separate: a
managed macOS raw or paste wake remembers whether anything was read after its
own last write. `amq wake check --json` reports this as `input_read_fact`
(`wake.input_read_fact` in schema 2):

- `clean_own`: the terminal was read after AMQ's write, with no later input.
- `changed`: input arrived after that read, or bytes are still waiting.
- `unknown`: a delivery is incomplete, a read is still owed, or the terminal cannot be checked safely.
- `no_own_write`: this wake process has not typed a doorbell, including after a self-upgrade or after only an interrupt key.
- `unavailable`: this platform or wake mode cannot provide the fact.

An older wake, or one that does not answer, gives `unknown`. A key read during
the drain or the 10 ms wait after it counts as AMQ's read. After a completed
doorbell or bare-Enter reminder, the wake waits one 10 ms poll before recording its read;
health reporting takes one sample and adds no wait. An exit credits only the
read sampled after its raw payload settle and that poll (about 160 ms). A key
between the drain and that sample counts as AMQ's own. A read first visible
after the sample fails closed. Any later key, including one during the final
Claude check, refuses the Enter. Turning `input_guard` on or off changes only
whether a doorbell waits. Turn it on for one seat with
`amq wake config --input-guard=true`, or for every seat of the user with
`amq wake config --machine --input-guard=true`; a running wake applies the
change without a restart. Turning it on applies from the next delivery: a
doorbell already being typed finishes without the guard. Turning it off
applies at once, also to a doorbell that waits for its Enter. With the guard off, an
installed Claude or Cursor submit hook still records the submit time in
`agents/<me>/.wake.submit`; no wake reads it. `coop exec` prints `input guard: off`
(or `off (Linux)` on Linux), `plain` (with the `install-dialog-hook` hint when
Claude Code or Cursor lacks its submit hook), or `proper (claude)` /
`proper (cursor)`, and appends `, attended: on` when `attended` is enabled.

With the guard on, for every managed owner-bound seat on macOS using built-in
raw or paste typing, the rule is: type when the editor is known empty, or when no input
was read for the release time — `input_stale_for` (default `30s`), at least
five minutes when the published doorbell channel is the harness hook, because
the hook delivers the mail at the turn end or while idle. The wake's own writes are the
only proof of an empty editor: when nothing was read since the last one, it
types immediately, without waiting for the first input quiet timer. A submit
stamp does not prove the editor is empty, because a harness also runs its
submit hook for items it delivers from a queue, so a draft typed before such
a delivery is older than the stamp.
An Enter with no text is sent only when nothing was read since the wake's
own write, and it always follows the wake's own text in the same delivery:
the wake sends one Enter after the doorbell text, no second one, and no bare
Enter as a reminder. For mail that stays unread after its doorbell, the wake
rings one more time with the full doorbell after the stale interval. A later
parked cohort may receive one final full reminder at its first 15-minute
bound, also after the stale interval and inside the lifetime cap, before it
waits for new mail. An agent in a long turn takes each line as one more
message. If input is read before that Enter, the wake drops the key; the
stale interval never releases it, and the next try follows the normal retry
steps, not the time that read turns stale. An unread cohort retries with the full
doorbell once input is stale. After later input, the wake types nothing, emits its usual
out-of-band notice and retries on the existing schedule. While the cohort is
still retrying, the next try comes when that input turns stale if that is
sooner, but at least 5 seconds after the try before; a parked cohort keeps its
schedule. The guard cannot tell keys from other reads, such as the focus
report a terminal sends on a tab or window switch, so such a read holds the
doorbell for the release time. When input remains
unknown past the release time, it sends the full doorbell; a draft left
untouched that long can be typed into and submitted. Set `amq wake config
--input-stale-for 0` to keep holding while input is unknown. With the guard
armed, after a real Enter nothing reads as clean until the wake's next own
write, so a doorbell can wait up to the release time (`input_stale_for`, at
least 5m with the hook doorbell). With `0` the terminal
doorbell is typed only after an own write of the wake: a submit proves
nothing, so it never releases the hold. Until then the mail reaches the agent
through the submit hook's unread count at the next prompt or the Stop-hook
waiter. Those two fallbacks exist only on Claude Code (and Codex); Cursor has
neither, so on Cursor `0` can hold a doorbell without limit. Before the
wake's first own write of a launch, `input_quiet_for` and the existing input
deferral decide, as before. With the co-op hooks installed on Claude Code,
a held doorbell reaches the model at the user's next submit, through the hook.

A managed Claude Code or Cursor CLI seat with the installed submit hook records
the submit time, which arms the guard and keeps its terminal sampled. The
stamp is not evidence that the editor was emptied: a queued or system item
runs the same hook. `amq wake install-dialog-hook`
installs the Claude Code hook, and updates an earlier installation's submit entry.
Cursor CLI needs `amq wake install-dialog-hook --harness cursor`, which installs
the submit receiver in the user's `hooks.json` while keeping the same neutral
JSON reply and startup-close behavior. Cursor reads `hooks.json` when a session
starts, so an existing session takes the new hook at its next start.
`coop exec` prints `input guard: proper (claude)` for an armed raw Claude
seat, `proper (cursor)` for an armed raw or paste Cursor seat, and
`input guard: plain` for a seat without the hook. `amq wake check
--json` records this as `input_guard` (`wake.input_guard` in schema v2).
For a doorbell pass that consults the input guard, the notification result records `input_guard` and, when enabled, `input_decision` (`plain`, `clean_own`, `unknown`, or `stale`). Records written by an earlier version may still carry `clean_submit`; that value is accepted on read.
A `written` result with `input_decision: unknown` means the wake did not type the doorbell text on that pass, so measure an observed hold from the first such result to the later write for the same pending messages and use that pass’s decision to identify the release reason.

Each submit hook records the time and host identity in
`agents/<me>/.wake.submit`.

macOS can assign the terminal's read time on the first stat after a read.
The hook stats it at submit, and the wake samples guarded seats on its
existing two-second settings tick, so an idle draft ages between mail
arrivals. A human keystroke interleaved with a write or arriving after the
last sample can still be submitted. The wake takes its own read time 10 ms
after the terminal queue is empty, because the editor marks its read after
the queue empties; a keystroke the editor consumes in that interval counts
as the wake's write. The guard reduces collisions; it does
not see drafts or approval dialogs.

Linux, external injectors, native Claude delivery, attention-only mode and
`amq wake` with no known owner keep plain input deferral. Linux tty
timestamps can miss reads within an eight-second interval. Unusable
terminal samples also use plain deferral for that attempt. Setting
`defer_while_input=false` or `input_max_hold=0` disables both input waits.
Labeled urgent interrupts keep their own immediate path.

## Dialog guard (Claude Code)

### Native delivery

The opt-in `claude-native` injector sends the fixed AMQ doorbell through the
launched Claude process's own inbox socket. It supports fresh managed launches on the releases named in
[Claude wake seams](remote-compat.md#claude-code-wake-seams), without a wrapper.
Its session record is
read from the launch's Claude configuration directory ($CLAUDE_CONFIG_DIR, else
~/.claude). Set the participant's
`execution.require_wake` to `true` and
`execution.wake.injector.mode` to `claude-native` in the Launch API intent.
Existing AMQ dialog hooks are required. A SessionStart or UserPromptSubmit
hook must confirm the launch's session ID and process ancestry before delivery.

The original direct-child wake checks the connected peer PID and pins the
session and socket. A detected destination change disables native delivery
until a new launch. Native delivery retains startup and unknown dialog holds;
it can enqueue behind a known permission or question dialog without changing
the selected option. It never types terminal input or reads native auth keys.
One durable unconfirmed attempt suppresses replay until AMQ drain or DLQ
receipts close its message cohort. A successful socket write alone is not
consumption. Before any write, unavailable endpoints are rechecked at the
dialog-hold cadence without spending the input attempt budget.
Resume, `/clear`, wake repair, and self-upgrade are unsupported;
already queued native prompts cannot be retracted after a session change.

### Terminal delivery

Doorbell text and its Enter answer whatever has focus. When Claude Code shows
AskUserQuestion, ExitPlanMode, or a permission dialog, injected input picks an
option the person did not choose. The terminal gives no signal that tells an
open dialog from an idle prompt, so the opt-in guard uses
[Claude Code dialog hooks](cli.md#amq-wake-install-dialog-hook).

The installer adds marked command hooks (`AMQ_DIALOG_HOOK=1`) to the user
settings file `$CLAUDE_CONFIG_DIR/settings.json` (default
`~/.claude/settings.json`), the file Claude Code reads, and leaves other
content as it is. The dialog guard reads the same file.
Running it again keeps current entries and replaces older forms;
`amq wake uninstall-dialog-hook` removes the entries. Running sessions pick up
the change through the settings watcher; if `/hooks` does not list the
entries, restart the session. `amq doctor` warns when `$CLAUDE_CONFIG_DIR`, or
`~/.claude` when it is not set, exists and
the hook is missing, runs an amq binary that is gone, or has an older form.
The installer reads the harness version with bounded output and a time limit,
and installs only the events that release supports. The version gates and
compatibility evidence are in [Claude wake seams](remote-compat.md#claude-code-wake-seams).
With no readable version it leaves the optional events out. Doctor counts an
event as missing only when that release supports it.

- **Marker.** The hooks run `amq wake dialog open|close` (and `submit` on macOS
  for `UserPromptSubmit`). Claude Code can
  show several dialogs at once, the main thread's and each subagent's, so
  each open dialog is one entry: `<root>/agents/<me>/.wake.dialog/` is a
  directory of `<key>.json` files, where `<key>` is the first 32 hex digits
  of the SHA-256 of the dialog's session id, its `agent_id` (or `main`) and
  its `tool_use_id`, each entry one marker. The doorbell is held while any
  entry holds. `open` runs on `PreToolUse` for AskUserQuestion and
  ExitPlanMode, and on every `PermissionRequest`, and writes that dialog's
  entry. `close` runs on `PostToolUse` and `PostToolUseFailure` for the same
  two tools, and on `Stop`, `SubagentStop`, `SessionStart`, and `SessionEnd`
  (plus `UserPromptSubmit` on Linux; on macOS `UserPromptSubmit` runs `submit`,
  which closes main-thread entries and records `.wake.submit`). A `close` with
  empty input closes every
  entry. `SubagentStop` closes every entry of its `agent_id`. The other
  events close only entries of their own session: a tool call's close only
  the entry of that tool call, `Stop` and `UserPromptSubmit` its main-thread
  entries, `SessionEnd` (whatever its reason, `clear` included) and a
  `SessionStart` from `startup` or `resume` (a new process) all of them; a
  `--resume` of the same session in a second terminal therefore also closes
  the first terminal's entries of that session. A `SessionStart` from
  `clear`, `compact` or `fork` closes nothing. An entry also records its
  host, the Claude Code process: the `open` hook passes the pid of the
  process that ran it (`--host-pid "$PPID"`, the parent of its `sh -c`),
  and the receiver records it only when it is one of its own first two
  ancestors, each parent edge proven by its process start token. No
  executable name is matched, so an npm install that runs as `node` has a
  host too. An `open` hook of the older form passes no pid and records no
  host; `amq doctor` reports that form as stale, and
  `amq wake install-dialog-hook` replaces it. After an upgrade of amq, run
  `amq wake install-dialog-hook` or `amq-remote doctor --fix` once. A
  dialog cannot outlive its
  process, so while the doorbell is held an entry
  whose host is proven gone (not running, or its pid belongs to another process)
  closes, and `.wake.log` says `dialog host <pid> exited; entry closed`. An
  entry with no host, or a host the wake cannot prove gone, holds. Other writers (Codex, Cursor, agy,
  pi, `amq coop exec`) keep the single file `.wake.dialog`. When a Claude
  Code dialog opens over that file, the file becomes the entry
  `legacy.json` in one atomic exchange, so the path is never absent, and
  it keeps the single-file rules below. A Claude Code hook does not remove a
  single file that Codex, agy or pi wrote, except by a close with empty
  input or when it is a Codex approval marker that records no host. A
  marker the Claude Code dialog hook
  wrote closes by the rules above whether it is an entry or a single file.
  The directory goes with its last entry. The receiver exits 0 once its
  arguments parse and prints nothing on stdout; a refused hook says why on
  stderr. So the receiver never decides a tool call or a permission. The
  marker is
  advisory and is written without fsync; a marker lost in a crash leaves the
  wake as it is without the hook. Every hook has a 5 second timeout, except
  `SessionEnd` at 1 second, so the hook never extends Claude Code's exit.
- **Identity.** The receiver finds the mailbox through `AM_ME` and `AM_ROOT`
  in the Claude Code environment, which `amq coop exec` and `amq launch` set.
  A Claude Code process started without them gets no marker, and its wake
  behaves as it does without the hook. The hook command tests these in the
  shell before it starts amq: without `AM_ME` it starts nothing. A close
  skips amq only when `AM_ROOT` is absolute with no `.` or `..` segment and
  no surrounding whitespace, `AM_ME` holds only handle characters, and
  `<AM_ROOT>/agents/<AM_ME>` is a directory without a marker; otherwise it
  runs amq. Every other Claude Code session pays one `sh` per hook.
- **Hold.** Before each doorbell, reminder, or `--inject-cmd`/`--inject-via`
  delivery, the wake reads the marker. While it exists, the wake writes no
  terminal input, checks again every 2 seconds, and rings the full doorbell
  once the marker is gone. The message stays in `inbox/new`. A hold is not a
  delivery attempt: it does not use the reminder budget or write the
  notification ledger. Every terminal write checks the marker again, so a
  dialog that opens during a doorbell stops its remaining bytes; the held
  Enter is sent after the dialog closes. Urgent and interrupt mail is held the
  same way.
- **Held-doorbell notice.** A held doorbell is never silent, except during
  a busy harness turn (below). At the first
  delivery attempt a marker blocks, the wake shows a desktop notification
  titled `AMQ: <handle>@<project>[:<session>]`. Its body says how many
  messages of the whole pending cohort wait (`1 message waits.`, `N messages
  wait.`) and the hold reason, for example `1 message waits. Mail waits
  behind a Claude Code dialog (AskUserQuestion) (3 min)`. A startup marker
  shows only that a startup screen may be open, so its reason also says what
  to do when none is: `Mail waits behind the codex startup screen
  (resume_dir) (7 min). Open the seat's terminal and answer the prompt. If
  none shows, tell the agent to run amq drain --include-body` That is the
  command the doorbell types, and `amq coop exec` sets the seat's root and
  handle, so the notice names no path. If the notice returns after a prompt
  in that session, run `amq wake check --me <handle> --root <root>`, because
  the startup hooks may not reach AMQ. It also
  writes the terminal attention floor (title, bell, and an OSC 9 or OSC 777
  notice where the terminal supports one) to the wake's attention output. The
  notice repeats once per attention period (30 seconds, doubling to 15
  minutes) while the hold lasts; new messages do not make it due sooner. A
  new marker (a changed marker file) starts a new ladder, so a new prompt's
  notice shows at once, also when the wake never saw the busy turn between
  two prompts; an unchanged marker keeps its ladder.
  A change of cause logs one hold line in `.wake.log`. On
  macOS the notification comes from `osascript`; on
  Linux from `notify-send` when it is installed; elsewhere only the terminal
  floor is written. Each notification is one child process with a 2-second
  limit, and a failure is one diagnostic line. The live setting `held_notice`
  (default `true`) turns the desktop notification off; the terminal floor
  stays. During the moment before `amq coop exec` writes or clears the
  `Startup` marker, the wake holds without a notice.
- **Hold after a permission dialog.** Permission hook input has no tool
  call id, so no hook of a tool call clears a permission marker: a call that
  Claude Code allows without asking, with the same tool and input, would
  close a dialog that still shows. The events above clear it, and so does
  the session transcript. While a
  permission dialog blocks a tool call, the main chain writes no new
  assistant message, because the model waits for the whole tool batch. At
  each recheck (every 2 seconds while the doorbell is held, on the input
  retry ladder once the marker is older than 10 minutes) the wake reads the
  same bounded transcript tail as below and removes the marker when it
  holds a record with `type` `assistant`, not `isSidechain`, dated after
  the marker opened, whose message has no record dated at or before that.
  The marker opened by the end of its `opened_at` second or at its mtime,
  whichever is later. Subagent (sidechain) records run alongside a dialog,
  a later record of the message that asked belongs to the same batch, and a
  record whose `model` is `<synthetic>` (an API error Claude Code writes
  itself) can land while a dialog shows, so none of them proves anything.
  A dialog of a subagent (the hook input names its `agent_id`) blocks only
  that subagent while the main chain runs on, so the main transcript never
  proves it; only the subagent's own transcript does: an assistant record
  by the same rule without the sidechain filter, or a `user` record dated
  after the marker opened that carries an interrupt (`[Request interrupted
  by user`), which a reject writes after the rejected `tool_result` and an
  Esc writes at once, so the hold ends even when no `SubagentStop` follows.
  A `tool_result` alone proves nothing, because another call of the same
  batch can finish while the dialog still shows. A permission
  hook gives no `agent_transcript_path`, so the wake reads the transcript
  where Claude Code writes it:
  `<dir>/<session_id>/subagents/agent-<agent_id>.jsonl` or one or two
  subdirectories deeper (a workflow's subagents write to
  `subagents/workflows/<wf>/`), beside the session transcript
  `<dir>/<session_id>.jsonl`. It reads only a regular file reached through
  no symbolic link, found exactly once across those depths; none, several, or
  an unreadable file is no proof. A subagent can outlive the main thread's
  turn, so the main thread's `Stop` and `UserPromptSubmit` and a
  `SessionStart` from `clear`, `compact` or `fork` do not clear its entry,
  and a later dialog's open writes its own entry beside it. It clears on its
  proof, on its own `SubagentStop`, on `SessionEnd`, or on a `SessionStart`
  from `startup` or `resume`, which is a new Claude Code process that cannot
  show the old one's dialog. A doorbell that would land mid-turn after a
  permission dialog lands once the turn moves on, the turn ends, or the
  person types.
- **AskUserQuestion and ExitPlanMode.** An entry that the call's own
  `PreToolUse` wrote keeps its tool call id, so that call's `PostToolUse` or
  `PostToolUseFailure` closes it. A `PermissionRequest` names no tool call,
  so it writes its own permission entry beside the call's entry; no open
  replaces another dialog's entry. Where the file system refuses the
  exchange that turns a single file into entries, the single file stays:
  the new dialog's marker replaces it, except that a tool call's marker
  keeps a present marker without a tool call id. Esc on such a dialog runs no hook, but  Claude Code writes a `tool_result` for that tool call id (`is_error`, "User
  rejected tool use") to the session transcript at once, or for a subagent's
  call to the subagent's own transcript, which the wake finds as for a
  subagent's permission dialog above. The marker keeps the hook's
  `transcript_path` and `agent_transcript_path`. At each recheck the wake
  reads, read-only, at most the last 256 KiB of that file (a regular file,
  no symlink followed), and removes the marker when the tail holds a
  `tool_result` for the marker's tool call id. It removes it under the
  marker lock, without waiting, and only if the marker is still the version
  it read. A missing or unreadable transcript proves nothing: the hold
  stays, and the hold line says so.
- **Esc on a permission dialog, and stale markers.** Esc or a deny on a
  permission dialog runs no hook and interrupts the turn, so no new
  assistant message follows, and the marker stays until the person's next
  prompt. While the hook stays
  installed, a marker older than 10 minutes, dated in the future, or one the
  wake cannot read, still blocks input. The wake then stops the 2-second
  recheck and retries on the input retry ladder (5 seconds, doubling to 2
  minutes), with the held-doorbell notice on the attention cadence. The
  marker's age never releases the hold, because Enter on an open permission
  dialog approves the tool call; only a hook or a transcript proof does. Each hold line in  `.wake.log` starts with the UTC time and names the marker's event, kind,
  harness, tool, age, and transcript state.
  `Startup` is different: an aged Startup stays an open-dialog hold with
  the 2-second recheck instead of becoming `unconfirmed` on the input retry
  ladder. Input stays held, and no tight loop forms.

### Startup prompts

- **Marker creation.** Claude Code and Codex ask whether to trust a new
  directory before the session starts. Enter submits the selected answer.
  Codex can also show its update prompt first, whose default choice runs
  the upgrade. A launch publishes a Startup hold only when that launch shape
  has automatic provider-generated release evidence. New unguarded managed
  Claude launches, daemon Codex, agy, print and other non-interactive launches,
  disabled hooks or extensions, missing provider identity, and old reused wakes
  keep plain delivery. Unguarded Codex resume, fork, and ephemeral launches
  also keep plain delivery; guarded ones use their existing prompt-hook evidence. A
  bypass flag is allowed and can produce a hold of kind `bypass`. With the guard
  on, before it execs either harness, `amq coop exec` reads
  where the harness records trust: Claude Code's `.claude.json` (in
  `CLAUDE_CONFIG_DIR` or the home directory) for the directory or an
  ancestor inside its Git checkout, and Codex's `config.toml` `[projects]`
  for the directory or its Git trust root. Outside any Git checkout Codex
  may ask on every start and record no answer, so AMQ treats trust there as
  pending. Once its
  wake holds the agent's wake lock, coop exec writes a `Startup` marker that
  names the harness and directory when the harness has not recorded that it
  trusts the directory, including a Codex directory saved as untrusted,
  which opens on a restricted dialog. For Codex it also writes one when the
  update prompt or, on a release that reviews hooks, the hook review is not
  ruled out (see below). Otherwise it removes a
  `Startup` marker an earlier launch left. Guarded and native Claude keep
  their existing Startup markers. Guarded Claude keeps its trust-record
  release; native Claude does not release on a trust record. New unguarded
  managed Claude launches use plain delivery. Until coop exec has done this, its wake
  types nothing: coop exec passes the wake a startup-hold pipe and closes it
  only after the marker is durable and any launch-local signal file is
  synced. If Pi signal setup fails, the managed wrapper removes the marker
  and prints the error before exec. The managed wrapper then execs the provider
  in the same process.
  Claude Code native wake and Codex naming retain the provider PID; there
  is no Startup provider relay. Exec keeps the launcher and provider in one
  process, so no launcher can exit while its child still shows the prompt.

  Guarded Claude also releases on its trust record or `SessionStart` hook,
  as before. Managed Pi 1.8.0 and newer releases on `session_start` with reason
  `startup`, `new` or `resume`, or on `turn_start`; `reload` and `fork` do not close
  the original launch. Fresh Codex releases on launch-owned `session_meta`
  at or after `OpenedAt`, or a later exact root `task_started`. Cursor retains its
  existing session-start and prompt-hook release. A guarded Codex marker
  never closes on a shared trust record or marker age alone.

  Provider-exit cleanup takes precedence. The owner wake matches the
  provider PID and process-start identity and removes the exact marker and
  signal files. An enabled guard never releases a hold because of its age,
  since Enter on a trust screen can accept trust for the user. For an
  unguarded managed Codex hold with rollout evidence or a managed Pi hold
  with a launch signal, missing exact evidence releases the hold after 120
  seconds, logs a warning, and performs the same cleanup. If a startup
  screen is still open then, the next doorbell can reach it as it can for an
  unheld launch. Doctor and sender views report stored hold state without
  process or descriptor scans.
  `amq wake check` reports the hold as `startup_hold`, and `amq doctor
  --ops` reports Codex as `codex_trust_hold`. `amq launch close` cleans
  Startup state after proving the seats vacant, and `amq cleanup
  --launch-execution` removes the cleaned ticket's signal files.

  A late provider hook exits quietly. After the screen is gone, close an
  exact remaining hold with `amq wake dialog --me SEAT --root ROOT
  --opened-at OPENED_AT --kind=KIND close-startup`. It reads no stdin. A
  missing or different marker returns not found; evidence that cannot close
  returns action required. A clear relaunch also removes the marker. If
  the relaunch reports a stale owner-bound wake, inspect
  `amq wake check --me SEAT --json` and follow its `next_action`.
  To read mail immediately in that session, run `amq drain --me SEAT --for-turn`.
  agy has no Startup hold; its separate OSC 7501 permission relay is
  unchanged.

  Codex's "Not now" on the update prompt records nothing, so an update
  prompt marker does not release on a config change or marker age.
  Coop exec and `amq launch` start a Codex seat that carries AMQ's `-c`
  identity overrides with `-c check_for_update_on_startup=false`. Codex shows
  the prompt only when a legacy managed configuration layer or managed/cloud
  requirement overrides it, so the flag alone is not evidence. AMQ does not
  edit `config.toml`. A daemon seat has no launch-owned terminal rollout,
  so it gets no Startup hold and keeps its existing daemon behavior.

  The version-specific checks of the update cache, directory trust, native hook
  review and resume directory are in
  [Codex wake launch compatibility](remote-compat.md#codex-wake-launch-compatibility).
  Directory trust and native hook review are separate startup screens. Coop
  exec asks Codex's own bounded probes when available and resolves each screen
  without changing its configuration. A seat starts with no `Startup` marker
  only when all three—the update prompt, trust and hook review—are ruled out.
  Unknown or newer releases, unreadable or unproven state, `session` mode,
  arguments AMQ cannot classify, or a `--profile` launch fail closed to a
  marker only for an embedded launch with rollout evidence. The provider
  must hold the exact rollout descriptor, its first metadata must name the
  launch's user thread, and another holder makes the evidence ambiguous. A
  fresh launch binds the ID from that metadata. Resume appends to the old
  rollout without writing new metadata, so unguarded resume and fork get no
  hold. This rollout release requires fresh Codex 0.178.0 or newer; older
  guarded launches retain their existing prompt-hook path. The trust record is shared across terminals, so another
  terminal's client or prompt cannot release it. A turn-level open never
  replaces the startup marker under the marker lock. A `Stop`, `Interrupt`
  or session event never releases a Codex Startup marker.

  For a resume or fork whose launch directory differs from the recorded thread
  directory, the compatibility checks above determine whether the seat needs
  a directory prompt. Coop exec preserves the effective resume mode. An unset
  mode becomes current only when AMQ proves it, using the seat's own app-server
  current-mode override or the daemon seat's launch directory. A mode AMQ
  cannot read, an unclassifiable set of arguments, or a thread-directory mode
  whose trust or hooks AMQ did not check, holds only when the embedded
  launch has rollout evidence.
  `-i`/`--image` takes one or more values before the next option.

  A seat on the Codex daemon runs its hooks in the daemon and has no
  launch-owned rollout. It therefore gets no Startup hold rather than
  switching to an embedded provider. With `TERM=dumb` (as Codex detects it)
  Codex asks `Continue anyway? [y/N]` before its TUI starts, where the
  doorbell's Enter answers No; coop exec refuses every Codex launch there
  with a usage error that names the remedy (set `TERM` to the terminal's
  type), except help, version, and the command modes listed in
  [Codex wake launch compatibility](remote-compat.md#codex-wake-launch-compatibility).
  An option AMQ does not classify, such as
  `-i`, refuses too. A managed launch gets the same check, with the
  provider, arguments and environment overlay of its execution ticket.

  `amq-remote` holds a turn for a Codex seat on the managed daemon whose
  thread identity coop exec recorded: while that seat has a `Startup`
  marker that needs launch-specific dialog or rollout evidence, or operator
  close, the attachment refuses the
  submit as `busy`, so a remote prompt does not end the hold while the TUI
  shows a startup screen. The seat's `CODEX_HOME` comes from the daemon:
  the thread's rollout path, `<home>/sessions/YYYY/MM/DD/...`, must name
  the home the identity record holds. The `CODEX_HOME` of `amq-remote`
  itself and the socket's directory play no part. When the daemon reports
  no rollout path of that shape, AMQ cannot find the seat's marker and
  nothing holds. A busy attachment sends nothing to Codex, and the endpoint keeps
  the request re-admittable, so the sender's retry of the same request runs
  it once the marker closes. A retry while the target is offline is `busy`
  too, and a cancel ends the request at once as `cancelled`. A request
  from Buzz or a link keeps its terminal `busy` refusal; sending it again
  takes a new request. A turn from another client does not prove that this
  terminal's startup screens closed and does not release the hold.

  A raw doorbell's submit keys wait until the terminal reports that its
  text was read. Queued text or an unavailable queue inspection keeps those
  keys pending; a timeout never submits text left behind by an exited seat.

The guard does not cover other dialogs without a hook: MCP elicitation, slash-command pickers, the `/resume` and `/model` menus, the
rewind selector, login prompts, and update prompts other than Codex's startup prompt. It also cannot recall bytes the
terminal already holds when a dialog opens. Use `--inject-mode none` when AMQ
must write no terminal input at all.

## Dialog guard (Codex approvals)

A doorbell at a Codex approval prompt cancels the pending command and runs
as a new prompt. The same marker and hold guard that prompt through
[Codex hooks](cli.md#amq-wake-install-dialog-hook).

The installer writes `AMQ_DIALOG_HOOK=1` entries into `$CODEX_HOME/hooks.json`
(default `~/.codex/hooks.json`), after the entries already there, so the
trust of the person's own hooks stays where it is. Codex runs a new or
changed hook only after the person trusts it: open `/hooks` in Codex and
review the **AMQ approval guard** entries. Older installations show **Unnamed hook**.
Identify those entries by a command beginning with `AMQ_DIALOG_HOOK=1`.
The Codex startup review also offers "Trust all and continue".
Existing trusted entries keep working. The next install adds the label, which
changes the trust hash and requires a new review. Until the entries are trusted
and enabled, the guard is off and the seat gets the plain doorbell.

- **Open and close.** `PermissionRequest`, with no matcher, opens the marker.
  Only a turn or session event closes it: `Stop`, `Interrupt`,
  `UserPromptSubmit`, `SessionStart` (`startup|resume|clear`) or
  `SessionEnd`. A tool call's `PostToolUse` does not: Codex gives a prompt
  no call token, and a parallel call that Codex allowed without asking can
  finish with the same tool and input as the call whose prompt still shows.
  Each event closes only a marker of its own `session_id`. Subagents carry
  the root thread's `session_id`, so the main thread's `Stop` also closes a
  subagent's approval. A `SessionStart` from `startup` or `resume` closes the
  marker of any session, so a new Codex in the seat ends an approval that a
  crashed one left open. A second Codex started with the seat's `AM_ROOT`
  and `AM_ME` therefore also closes an open approval of the first one. A
  `clear` reaches the hook and closes only its own session's marker.
  `compact` and `fork` do not reach it. Codex runs no `Stop` hook for a turn
  that ends in an error. After such a turn, the next prompt of the same
  session closes the marker. After `/clear`, the `SessionEnd` of the old
  session closes it when Codex unloads that thread, about one minute later
  by default (`thread_unload_delay_secs`). With empty
  input, `amq wake dialog --harness codex close` closes an approval marker
  of any session, and `amq wake dialog close` also closes a Startup marker.
  The approval marker records its host, the Codex process that ran the
  hook: Codex starts each hook as `$SHELL -c`, so the host is the parent of
  the hook's shell. While the doorbell is held, the wake removes the marker
  once that process is gone, so an approval that a crashed Codex left open
  ends even when the seat next runs another harness. A marker that records
  no host, as when the hook cannot read its process chain, closes by any
  `Stop`, prompt or session event of any session, and by a Claude Code or
  Cursor hook too. A seat on the Codex daemon has the daemon as its host, so its marker
  ends when the daemon exits. A launch of another harness that owns the
  seat's wake, through `amq coop exec` or `amq launch`, removes a Codex
  approval marker. An approval that the daemon opens after that launch
  holds the doorbell until the daemon exits, the same Codex session has its
  next event, or a hand release. A Codex launch, also under a name from
  `~/.amq/harnesses.json`, keeps the marker, because a resume can show the
  same prompt again. So does a launch of a program that AMQ does not know,
  which may run Codex. To
  release it sooner, run `amq wake dialog close </dev/null` with the seat's
  `AM_ROOT` and `AM_ME`.
  A doorbell due mid-turn after an approval waits for the turn's end.
  `Interrupt` and `SessionEnd` have a 1 second timeout, the rest 5 seconds.
- **Identity.** Codex hooks run in the Codex process environment under the
  user's `$SHELL`. With `AM_ME` set (an embedded Codex started by
  `amq coop exec` or `amq launch`) the receiver uses it. Without it, the
  receiver takes the seat that `amq coop exec` recorded for the hook's
  `session_id`, the thread id, in `~/.amq/codex-threads`. With neither
  `AM_ME` nor that store the hook starts nothing; on a machine that has the
  store, a Codex session without `AM_ME` starts amq once per event.
- **Exit status.** The entries keep the shell as the parent and end in
  `|| true`, so an older amq that exits 2 never blocks a Codex prompt or
  continues a turn.

`amq doctor` reports, when the Codex home exists, Codex settings that run no
user hooks (`features.hooks = false` or `codex_hooks = false` in user
`config.toml`, or `features.hooks = false` or `allow_managed_hooks_only` in
`/etc/codex/requirements.toml`), missing or partial entries, a missing binary
or an older form (command, matcher, timeout, or an `async` entry, which would
let a prompt show before the marker), entries disabled in `/hooks`, and entries
whose stored `trusted_hash` does not match Codex's hash of the current entry.
It names the event for each missing or outdated trust record.
It reads the user `config.toml` and `/etc/codex/requirements.toml` only; a
project or profile layer that turns hooks off is not seen.

## Dialog guard (Cursor approvals)

Cursor's "Run this command?" prompt selects "Run (once)" by default, so a
doorbell's Enter approves the command. Cursor runs no hook when the prompt
opens (it maps Claude Code's `PermissionRequest` and `Notification` to
nothing), but it runs `preToolUse` and waits for it to end before it decides
whether to ask. The guard uses
[its installed hooks](cli.md#amq-wake-install-dialog-hook).

The installer writes `AMQ_DIALOG_HOOK=1` entries into `~/.cursor/hooks.json`
after the entries already there, and starts a missing file with
`"version": 1`, without which Cursor loads none of it. Cursor deletes `//`
to the end of a line and `/*` through the next `*/` before it parses the
file, inside strings too, so the entries write each `/` as `\/` and each `*`
as `\u002a`. Cursor reads the file when a session starts; restart running
sessions after an install.

- **Open and close.** `preToolUse`, with no matcher, opens the marker on
  every tool call. A matching `stop`, `sessionStart`, or `sessionEnd`
  closes it. A queued `beforeSubmitPrompt` cannot close a turn hold.
  Background abort/error stops need the same generation ID; a completed
  stop is awaited by Cursor and can close without that ID. A `postToolUse`
  does not: parallel calls
  share no prompt token, and Cursor reports a rejected call as a
  `postToolUse` too. The doorbell therefore waits from a turn's first tool
  call to the end of that turn, prompt or not. Every entry has a 5 second
  timeout and ends by printing `{}`: Cursor fails a hook whose stdout is not
  JSON, and the empty object gives no permission, follow-up or environment
  verdict.
- **Identity.** Cursor runs hooks in the agent's environment, so `AM_ME` and
  `AM_ROOT` from `amq coop exec` or `amq launch` reach the receiver. The
  commands carry the same shell gate as the Claude Code entries and
  `--harness cursor`. Cursor also runs the hooks of `~/.claude/settings.json`
  and drops a Claude Code hook whose command equals one of its own, so the
  flag keeps both. The receiver applies the same Cursor event and turn
  checks to imported Claude Code closes. Their `PreToolUse` and
  `PostToolUse` matchers (`AskUserQuestion|ExitPlanMode`) name no Cursor
  tool.
- **Startup.** With the hook installed, `coop exec` holds input before Cursor
  starts. Trust acceptance alone cannot release it because MCP and sandbox
  prompts can follow. Native `sessionStart` releases it; resumed sessions
  use the first human `beforeSubmitPrompt`. Without the hook coop exec
  writes no startup marker, and the doorbell rings plain.
- **Session naming.** coop exec starts the `/rename` namer only after it
  has published the startup marker decision. The namer waits while a dialog
  marker holds input, as the doorbell does, and checks the marker again
  before it types the command and right before its Enter; a marker then
  stops the attempt with the manual-rename reminder. When the seat is
  attended (`amq wake config --attended=true`), the attempt stops with the
  same reminder naming the attended seat.
- **Not covered.** Prompts that Cursor shows before any tool call run no
  hook: ask-question, mode switch, web search, and image approval. Esc on
  "Run this command?" opens "Tell the agent what to do instead"; that box is
  inside the same turn, so the hold covers it.

`amq doctor` reports, when `~/.cursor` exists, missing or partial entries, a
hooks file without a numeric positive integer `version`, unsafe comment
markers inside strings, a missing binary, or an older command. Reinstall
repairs AMQ entries; unrelated unsafe content needs an operator edit.

## Dialog guard (agy turns and prompts)

AMQ reads agy's prompt state only from the terminal status (OSC 7501) that agy
writes when `AGY_CLI_OSC7501=on`. AMQ does not turn it on. No agy hook opens or
closes the marker: the [owner-input plugin](owner-instructions.md) handles
submitted prompts only. With Google Cloud sign-in, agy 1.6.3 loads and runs
that plugin's hook. When the person sets it and stdin is a terminal,
`amq coop exec agy` runs agy on a pseudo-terminal, passes its output
through unchanged, sets `AGY_CLI_OSC7501_MESSAGES=brief` unless it is set,
and keeps the marker in step with the status. Otherwise agy runs directly
and gets the plain doorbell.

- **Open.** `blocked:kind=permission` and `blocked:kind=auth` open the
  marker, and so does `working`. agy queues a doorbell typed during a turn
  and ignores the Enter-only reminders, so without the turn hold the
  attempt budget ends while agy is busy and nothing rings when it is
  idle. agy reports `working` once when a turn starts and again after a
  prompt is answered. Each `working` report writes the marker again, and a
  repeated `blocked` report of the same prompt changes only its file time,
  so its age is the time since agy last reported.
- **Close.** `done` and `idle` close it, and so does agy's exit. Esc reports
  `idle`. The marker records the relay process (`amq coop exec`) as its
  host, so the wake removes a marker that a killed relay left once that
  process is gone. A Claude Code hook does not remove it. The doorbell rings once, within 2 seconds of the close. A held
  attempt is not an attempt, so the turn spends no budget. A turn hold is
  quiet: it shows no desktop notice and no terminal attention, and the
  `.wake.log` hold line says the harness is busy. A permission or sign-in
  prompt shows the held notice at once.
- **Not covered.** A marker agy has not renewed for 10 minutes reads as
  closed, so the doorbell rings during a longer turn (agy queues it) or at a
  prompt still open after 10 minutes. Another `blocked` kind changes
  nothing and is logged once. A record with an `id`, a child's, changes
  nothing. A plain launch removes a marker that a relay
  killed during a turn left.

## Dialog guard (Grok prompts)

AMQ has no Grok dialog hook. Grok reports its prompts in the same terminal
status (OSC 7501), but only after its terminal answers Grok's status query
(`OSC 7501 ; ?`). tmux and most terminals do not answer it. So when stdin is a
terminal, and stdout and stderr are terminals too, `amq coop exec grok` runs
Grok on a pseudo-terminal and acts as Grok's terminal for this query: it
answers with the states and kinds it reads, using the query's own
terminator, and does not pass the query on, so the outer terminal cannot
answer a second time. The answers go out on
their own, so a Grok that does not read its input cannot stop its own
output: one answer waits, and further ones are dropped. The first answer,
and the first drop or failure, are logged in `.wake.log`. A Grok whose
output goes to a file or a pipe starts directly, as before, and keeps the
plain doorbell. The relay passes the rest of Grok's output through
unchanged and keeps the marker in step with the status. A Grok that sends no
status changes nothing: no marker is written and the doorbell stays plain.
The startup line still says `dialog guard: plain`, because it cannot know
whether Grok will report.

- **Open.** `blocked` with kind `permission`, `question` or `auth` (sign-in)
  opens the marker. Grok's `working` does not: a Grok turn keeps the plain
  doorbell, as it has without the status. A record with an `id` is a
  child's, such as a subagent's. Its prompt shows in the same terminal, so
  its `blocked` holds too, also while Grok's own record says `working`.
  A repeated `blocked` report of a prompt already held changes only the
  marker's file time, so its age is the time since Grok last reported the
  prompt, and the wake does not read a new prompt.
- **Close.** Each record closes on its own: `working` (the prompt was
  answered), `done`, `idle` or `error` for that record, or a `clear` of it
  or of its parent. Grok's own `idle`, `done`, `error` or `clear` (no
  `id`) closes all records: its turn ended, also for a subagent whose record
  Grok never closed. So does Grok's exit. The marker stays while any record holds. The
  marker records the relay process (`amq coop exec`) as its host, so the
  wake removes a marker that a killed relay left once that process is gone.
  The doorbell rings within 2 seconds of the last close.
- **Not covered.** Another `blocked` kind changes nothing and is logged
  once. A marker Grok has not renewed for 10 minutes reads as closed, also
  while the prompt is still open: the doorbell can then answer it. A
  status or query inside a DCS, SOS, PM or APC string, such as tmux's
  passthrough wrapper, is the outer terminal's and is not read; CAN or SUB
  ends such a string, as in a terminal, even inside tmux's wrapper, where
  tmux may keep it as data. CAN or SUB inside a status or a query cancels
  it, as in a terminal: it passes through unread, and the text after it
  shows. A string that never ends hides
  later statuses until an `ESC \`. A Grok that wraps its query for tmux
  gets no answer, so its seat keeps the plain doorbell. Only the plain query
  (`OSC 7501 ; ?`) is answered, not a form with parameters. While one
  prompt closes and another stays open, the held notice can name the kind
  of the closed one. A subagent prompt still open after Grok's own turn
  ended would get the doorbell. Output Grok
  shows as it is, such as a file's raw bytes, can carry a false status. A
  managed launch and `amq coop exec --no-wake` run no relay.

## pi bridge doorbell

A seat with a live pi bridge (`extensions/pi-bridge/bridge.liveness`,
revision 9) is never typed into, whatever `--harness` the wake runs with,
except for the one doorbell_turns_failed operator signal below. The
bridge is its doorbell. The [pi bridge protocol](pi-bridge-protocol.md#bridge-revision-9-busy-doorbell-queueing-and-never-type-rule)
owns the process-liveness predicate, owner proof, generation-bound claim,
one-queued-doorbell limit, `followUp` delivery, and terminal-path bypass rules.

An uncertain bridge state while the pi process is alive holds input with zero
terminal writes. That includes a stale, absent, or unreadable heartbeat,
failed proof of a recorded owner, or withdrawn ask. Inspect this shared hold
through `amq wake check`, sender hold reports, and held-doorbell notices. The
cause is `the pi bridge does not answer; mail waits until its turn ends or the
seat restarts`. Read mail with `amq drain --me <seat> --for-turn` in that
seat. A busy hold shows there too. The wake retries the bridge until pi
finishes its turn.

A doorbell turn that starts and then dies without draining the mail counts
as one failure for its unread cohort: an accepted:false drop after a claim,
or an ended turn attestation while the cohort stays unread. After three
consecutive failures the wake publishes no new bridge ask for that cohort
and types the full fixed doorbell line once (`doorbell_turns_failed`) as the
operator signal, then holds quietly until a drain empties the cohort and
resets the count. The terminal path records `bridge_unloaded`, `no_bridge`,
`pi_exited`, or `doorbell_turns_failed` as its bypass branch. This
failure-budget hold is wake memory; `amq wake check` does not show it.
For a live wake whose bridge is unloaded for new mail,
`amq doctor --ops --json` reports `pi_bridge: "unloaded"` and the
`pi_bridge_unloaded` warning, and the Floor wake line shows
`bridge not loaded`.

## Dialog guard (pi prompts)

pi asks "Trust project folder?" before a session starts in a folder with
project resources, and extensions open prompts (`confirm`, `select`,
`input`, `editor`, custom). The AMQ pi extension
(`integrations/pi/amq-bridge.ts`) writes the `.wake.dialog` marker
(`harness` `pi`) while either is open: `event` `project_trust` from pi's
`project_trust` event until the session starts, and `event` `ui_prompt`
while pi waits on an extension prompt. The wake holds the doorbell with the
same hold rules as above; a pi marker older than 10 minutes reads as
closed. The marker names the newest open question and
stays until the last one ends, also over a change of the chat; a question
that pi closes together with its chat, and every question when pi quits,
counts as ended. When a signal ends pi while it still asks the trust question,
the marker goes away at the next start of pi, or reads as closed after the 10
minutes. The extension is the only writer of a pi agent's marker and
removes only a marker it wrote. The guard runs only when the AMQ pi
extension is loaded; without it pi gets the plain doorbell. The marker
carries its process, session generation and prompt ID. Fresh bridge liveness
publishes the open-prompt count. `doctor --ops` retains an aged prompt as
`unconfirmed` only while the same live process and generation report an open
prompt; a closed prompt or replacement generation reads `none`. This
diagnosis does not change the 10-minute delivery hold or 15-minute reminder
bound.

## Live settings

A running wake reads its policy values each time it uses them: `debounce`,
`re_ring_after`, `hold_normal`, `hold_low`, `preview_len`, `bell`, `defer_while_input`,
`input_quiet_for`, `input_guard`, `input_stale_for`, `input_poll_interval`,
`input_max_hold`, `interrupt`, `interrupt_label`, `interrupt_priority`,
`interrupt_notice`, `interrupt_cooldown`, `inject_timeout`, `self_upgrade`,
`held_notice`, `hook_doorbell`, and `attended`. Each policy key has a flag
with `-` in
place of `_`.

`re_ring_after` (flag `--re-ring-after`) defaults to `3m`. After a terminal
write to a bridgeless pi seat, an undrained message gets one full doorbell at
that delay, then the cohort parks. Draining the message cancels the re-ring.
Set it to `0` to disable the re-ring. Editing the delay re-times a pending
re-ring without a restart.

[Wake settings files](configuration.md#wake-settings-files) owns file format,
trust, precedence, identity exceptions, reload timing, and start/resume
behavior. Use [amq wake config](cli.md#amq-wake-config) for flags and examples.
There is no list of wakes, so machine-scope `--wait` checks only the resolved
agent's wake.

The `wake config` status is `applied`, `pending`, `refused: <error>`,
`unreported`, or `no running wake`. Refused-file rows show defaults, not the
running wake's values. On a refused file, set and `--unset` exit 1 and point at
`--reset`. A bad value or a restart-only flag exits 2 and writes nothing. If a
missing agent file leaves the wake `unreported` for 5 seconds, set and unset
exit 6. Restart the wake to seed its settings flags, or use `--reset` with the
full set. `--wait` exits 4 on timeout, 1 when the wake refuses the changed
file, and 6 after the same unreported grace. It exits 0 at once with no wake.
A refusal of the other file is a warning with exit 0.

## Self-upgrade

A resume-eligible wake started by `coop exec` follows the stable AMQ launch
path (for example the Homebrew `bin/amq` symlink). When an installer points
that path at a strictly newer release image, the wake waits for a quiescent
delivery boundary and replaces its running image in place: the PID, terminal
ownership, and unread work stay. On Darwin, a running wake whose mapped
executable still has the recorded device and inode counts as the same image
after the package manager removes the old path. When that removal deletes the
last name of the running file, macOS reports no executable path for the
process; AMQ then selects the mapped executable by the recorded device and
inode, and treats a process that does not map exactly that file as unproven.
The wake's identity (lock, generation, process start, and owner) is proven
separately and does not depend on its image path. On Homebrew or Scoop installs,
`amq upgrade` delegates to the package manager. A managed seat running a release
that pinned its resolved Homebrew image needs one restart into a release with
stable-locator recovery. Later `brew` upgrades follow the stable path without
another restart.

- **Candidates.** The wake reads the candidate's version from the recorded
  `-X main.version` linker assignment and never runs the candidate to discover
  it. A build with any linker flag other than `-s`, `-w`, and
  `-X main.version`, a versioned `go install`, a `-trimpath` build, or an image
  whose build metadata cannot be read is deferred. An incumbent without a
  parsable version does not self-upgrade. On Darwin, the staged image must pass
  `/usr/bin/codesign --verify --strict`.
- **Preflights.** After the image is bound and verified, the wake runs it
  twice before the exec: `--version` must print the version read from the
  metadata, and a launch-contract preflight must confirm the exact wake argv
  and bootstrap. Each probe runs in its own process group with a timeout and
  is killed with that group. A descendant that calls `setsid` or `setpgid`
  leaves the group and escapes this cleanup.
- **Not eligible.** Pinned binaries, ownerless and keepalive wakes, repair
  flows, destructive interrupts, and `--inject-cmd` wakes never self-upgrade.
- **Disable.** Start the wake with `--no-self-upgrade`,
  `AMQ_NO_SELF_UPGRADE=1` (or legacy alias `AMQ_WAKE_NO_SELF_UPGRADE=1`), or
  set the live `self_upgrade` setting to `false` (see
  [Live settings](#live-settings)).
- **Failure guard.** A failed candidate is tried at most once per wake
  generation, with memory of the 8 most recent candidates. Before the exec,
  the wake writes a private `.wake.selfupgrade.attempt` record; a later wake
  that reaches maintenance refuses the same image while that attempt is fresh.
  The guard cannot help when the new image dies before any wake reaches
  maintenance. A wake built without the guard ignores the record, so a mixed
  pair of old and new images has no crash-loop protection.
- **No rollback.** AMQ does not write or keep the executable. Recover from a
  bad image by reinstalling or selecting a known-good package version.

Schema-2 `wake check` and `doctor` JSON report the latest decision under
`self_upgrade`. The `amq-keepalive` supervisor has its own contract in
[the keepalive reference](amq-keepalive.md#self-upgrade-and-rollback).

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
[co-op guide](../COOP.md#supervisor-recipes) owns supervisor recipes; the
[keepalive reference](amq-keepalive.md) covers the macOS companion.
