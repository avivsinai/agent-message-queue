# Doorbell delivery

Reference for `amq wake`. Retry, passive mail, webhooks, priority, doorbell variants, attended seats, hooks, and the macOS input guard. Return to [Wake operations](../wake-operations.md).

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
running wake. Both write [`.wake.settings`](settings.md#live-settings).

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
| Grok | Grok's own terminal status under `amq coop exec grok` ([below](grok.md#dialog-guard-grok-prompts)) |
| pi | the AMQ pi extension, installed in pi |

`amq setup` reports a missing or stale hook for declared Claude Code, Codex,
and Cursor seats in `dialog_hooks` and prints the install command. Setup never
installs them. Direct `amq launch` reconciliation, including `--dry-run` and
`--resume-only`, reports the same notice for those seats. Launch never installs
them. Public API modes (`--plan`, `--prepare`, `--apply`, `--request`),
`amq launch resume`, `amq launch seat`, reconciliation errors, and owner-error
returns do not report dialog hooks.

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
while the hook channel remains enabled. Startup also retains its `startup_hold`
object. Its `kind` is the marker kind. For Claude, an empty kind means folder
trust is pending. The pre-marker launch pipe synchronizes one launch until it
publishes its decision or exits and is outside the dialog inspection.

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
[Claude wake seams](../remote-compat.md#claude-code-wake-seams). `claude -p` never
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
installed Claude or Codex raw-mode submit hook, or a Cursor raw or paste
submit hook, still records the submit time in `agents/<me>/.wake.submit`.
No wake reads a stamp while the guard is off, and no wake reads a Codex stamp
yet. `coop exec` prints `input guard: off`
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
a delivery is older than the stamp. On Darwin, a kqueue sensor watches the
terminal without reading bytes. Only an arrival of 1 or 2 bytes marks a
possible key. On a seat with a submit hook, a key starts a five-minute draft
hold when the key is at least two seconds later than the last submit stamp
and the terminal's last read is more than one second later. The one-second
margin excludes a pre-submit read that Darwin rounded up to the next second.
A key inside the two-second grace is treated as the submit Enter, so any draft
whose last key is inside the grace gets only the ordinary read release. A
future read stamp cannot order the key against the submit, so it gets only the
ordinary release timed from its first observation. A typed-doorbell seat
without a stamp keeps
`input_stale_for`. A hook-doorbell seat keeps its
five-minute minimum. The release is the later of the last key plus five
minutes and the ordinary read release. Focus, mouse and
query-answer reports use only the read wait and do not extend a draft hold.
A later submit ends the draft hold. If the sensor cannot start or stops, the
seat uses the ordinary read release, and `amq wake check` reports
`draft_sensor: off`. CJK typed one character at a time and a paste with no
key after it count as reports, so they get the ordinary read release, not a
key-based five-minute hold. A wake restart loses the time of the last key.
The sensor starts only when the input guard is on at wake startup. Turning
the guard off stops it. Turning the guard back on keeps it off until the
wake restarts. Non-Darwin seats do not run the sensor. On Linux the terminal
input guard is unavailable, so the wake keeps its plain input behavior.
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
schedule. When input remains
unknown past the release time, it sends the full doorbell and Enter. A draft
left untouched that long can still be submitted. Set `amq wake config
--input-stale-for 0` to keep holding while input is unknown. With the guard
armed, after a real Enter nothing reads as clean until the wake's next own
write, so a doorbell can wait up to the release time. This is
`input_stale_for`, with at least 5m for the hook doorbell or a later read
that can hold a draft. With `0` the terminal
doorbell is typed only after an own write of the wake: a submit proves
nothing, so it never releases the hold. Until then the mail reaches the agent
through the submit hook's unread count at the next prompt or the Stop-hook
waiter. Those two fallbacks exist only on Claude Code (and Codex); Cursor has
neither, so on Cursor `0` can hold a doorbell without limit. Before the
wake's first own write of a launch, `input_quiet_for` and the existing input
deferral decide, as before. With the co-op hooks installed on Claude Code,
a held doorbell reaches the model at the user's next submit, through the hook.

A managed Claude Code or Codex CLI seat in raw mode, or a Cursor CLI seat in
raw or paste mode, records the submit time with the installed submit hook.
For Claude Code and Cursor this arms the guard and keeps the terminal sampled.
A Codex seat keeps the plain guard, and no wake reads its stamp yet. An
existing close-form installation keeps its approval guard. Codex writes the
stamp only after `amq wake install-dialog-hook --harness codex` runs again and
the changed prompt hook is trusted again in Codex `/hooks`. The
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
While a doorbell waits, `presence.json` records `input_hold` as `draft`
or `read`, plus `input_hold_until` as its UTC release time. For a live
notifier, `amq wake check` shows them at `input_hold` and
`input_hold_until`, or `wake.input_hold` and `wake.input_hold_until` in
schema 2. Doctor agent JSON uses `input_hold` and `input_hold_until`.
Text uses "recent terminal input" for `read`. The wake clears both fields
when delivery finishes or its mail drains. Readers hide an expired hold
even when no new attempt runs. `input_stale_for 0` holds without a release
time and is not shown as an active input hold. A Darwin sensor that cannot
start also appears as `draft_sensor: off` and `draft sensor off` in wake
check JSON and text.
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
