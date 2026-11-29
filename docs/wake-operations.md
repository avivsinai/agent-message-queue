# Wake operations

This reference defines the operator-facing contracts for `wake check`,
`repair`, `recover-owner`, `retire`, self-upgrade, and doctor wake repairs. For
durable file and crash invariants, see
[Wake state invariants](wake-state-invariants.md) and the
[wake lifecycle document](wake-lifecycle.md).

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

At startup, a wake prepares a missing mailbox, resumes interrupted preparation,
and publishes its complete inbox last unless a sender creates the inbox first.
For an established mailbox the watcher retries a temporarily missing `inbox/new`,
and for a preparation error the wake names the path to fix before restarting.

The wake child appends full runtime diagnostics to the private
`agents/<agent>/.wake.log`; the controlling terminal receives only
terminal-safe attention output, so fatal-error text stays out of full-screen
agent composers. A wake prints notice text and runtime diagnostics to a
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
| Codex | `amq wake install-dialog-hook --harness codex`, then trusted and enabled in Codex `/hooks` |
| Cursor | `amq wake install-dialog-hook --harness cursor` |
| agy | `AGY_CLI_OSC7501=on` in the environment of `amq coop exec agy` |
| pi | the AMQ pi extension, installed in pi |

`amq coop exec` prints one line on stderr before it starts the harness:
`dialog guard: plain`, or `dialog guard: proper (<harness>)` when the guard
of that harness is on. Only with the guard on does coop exec write a
`Startup` marker (below); without it, it removes one an earlier launch
left.

A marker that does not prove an open dialog (older than 10 minutes, dated
in the future, unreadable, or behind an agent directory that is no longer
canonical) holds input only while the AMQ dialog hook of the harness that
wrote it is installed: Claude Code, Codex (trusted) or Cursor. A Claude
Code hook marker names no harness; a marker that cannot be read falls back
to the wake's `--harness`. The wake cannot see the agy relay or the pi
extension, so an agy or pi marker holds only while it proves an open prompt
or turn. Otherwise the wake reads the marker as closed and rings, so no hold
outlasts 10 minutes without an installed hook. A plain agy launch, which
runs no relay, removes an agy marker an earlier relay left. An open marker
holds as described below. The wake checks the hook without starting a
process and reads the hooks files again only when they change or a hook's
amq binary appears or goes, so an uninstall or a removed binary releases an
aged marker at the next recheck. A hook installed after launch holds at
once, because it writes the markers; startup protection waits for the next
launch.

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

Local send and reply report a hold after ten minutes, and follow-up and
news notices include the cause observed for a recipient in the same queue.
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
setting with `amq wake check --json` (look for `"attended": true`). When
`amq wake config --attended=true` accepts the value it prints one reminder:
attended applies to a wake of this release or newer; check with
`amq wake check`.

In `amq wake check --json`, `attended` is the live wake's applied value: a
seat with no wake reads `false` even when the settings file says otherwise.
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

In `amq wake check --json`, `doorbell` shows the channel the live wake
published (`typed`, `hook` or `none`) and `waiter_live` reports the lock.
With no live wake, `doorbell` is absent (schema 1) or null (schema 2). A
drain receipt records consumption.

The terminal hook has been observed on macOS with Claude Code 2.1.330.
The desktop app uses its existing wait hook on 2.1.321 and later.
`claude -p` never runs the waiter. The terminal behavior is unverified on
Linux, earlier terminal versions, and Codex.

## Input guard (macOS)

The input guard is off by default: the wake then uses the quiet window of
input deferral only. Turn it on for one seat with
`amq wake config --input-guard=true`, or for every seat of the user with
`amq wake config --machine --input-guard=true`; a running wake applies the
change without a restart. Turning it on applies from the next delivery: a
doorbell already being typed finishes without the guard. Turning it off
applies at once, also to a doorbell that waits for its Enter. With the guard off, an
installed Claude or Cursor submit hook still records the submit time in
`agents/<me>/.wake.submit`; no wake reads it. `coop exec` prints `input guard: off`, `plain` or
`proper (claude)` / `proper (cursor)`.

With the guard on, for every managed owner-bound seat on macOS using built-in
raw or paste typing, the rule is: type when the editor is known empty, or when no input
was read for `input_stale_for` (default `30s`). A seat without a submit hook
uses the wake's own writes as proof: when nothing was read since the last
one, it types immediately, without waiting for the first input quiet timer.
An Enter with no text is sent only when nothing was read since the wake's
own write, and it always follows the wake's own text in the same delivery:
the wake sends one Enter after the doorbell text, no second one, and no bare
Enter as a reminder. For mail that stays unread after its doorbell, the wake
rings one more time with the full doorbell after the stale interval, and then
waits for new mail; an agent in a long turn takes that second line as one
more message. If input is read before that Enter, the wake drops the key; the
stale interval never releases it. An unread cohort retries with the full
doorbell once input is stale. After later input, the wake types nothing, emits its usual
out-of-band notice and retries on the existing schedule. When input remains
unknown past the stale interval, it sends the full doorbell; a draft left
untouched that long can be typed into and submitted. Set `amq wake config
--input-stale-for 0` to keep holding while input is unknown. Before the
wake's first own write of a launch, `input_quiet_for` and the existing input
deferral decide, as before. With the co-op hooks installed on Claude Code,
a held doorbell reaches the model at the user's next submit, through the hook.

A managed Claude Code or Cursor CLI seat with the installed submit hook adds the fact
that the editor was emptied by a submit. `amq wake install-dialog-hook`
installs the Claude Code hook, and updates an earlier installation's submit entry.
Cursor CLI needs `amq wake install-dialog-hook --harness cursor`, which installs
the submit receiver in the user's `hooks.json` while keeping the same neutral
JSON reply and startup-close behavior. Cursor reads `hooks.json` when a session
starts, so an existing session takes the new hook at its next start.
`coop exec` prints `input guard: proper (claude)` for an armed raw Claude
seat, `proper (cursor)` for an armed raw or paste Cursor seat, and
`input guard: plain` for a seat without the hook. `amq wake check
--json` records this as `input_guard` (`wake.input_guard` in schema v2).
For a doorbell pass that consults the input guard, the notification result records `input_guard` and, when enabled, `input_decision` (`plain`, `clean_submit`, `clean_own`, `unknown`, or `stale`).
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
launched Claude process's own inbox socket. It supports fresh managed Claude
Code 2.1.311 or later launches on macOS, without a wrapper. Its session record is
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
open dialog from an idle prompt, so the opt-in guard uses Claude Code hooks:

```bash
amq wake install-dialog-hook
```

The installer adds marked command hooks (`AMQ_DIALOG_HOOK=1`) to the user
settings file `$CLAUDE_CONFIG_DIR/settings.json` (default
`~/.claude/settings.json`), the file Claude Code reads, and leaves other
content as it is. The dialog guard reads the same file.
Running it again keeps current entries and replaces older forms;
`amq wake uninstall-dialog-hook` removes the entries. Running sessions pick up
the change through the settings watcher; if `/hooks` does not list the
entries, restart the session. `amq doctor` warns when `~/.claude` exists and
the hook is missing, runs an amq binary that is gone, or has an older form.
The installer reads `claude --version` from the `claude` on `PATH`, with
bounded output and a time limit, and adds `PostToolUseFailure` only for
Claude Code 2.1.119 or later, because before 2.1.101 an unknown hook event
made Claude Code ignore the whole settings file, and `SubagentStop` only for
2.0.42 or later, the first version whose `SubagentStop` input names its
`agent_id` per the Claude Code changelog. With no readable version it leaves
those events out. Doctor counts an event as missing only when that version
supports it.

- **Marker.** The hooks run `amq wake dialog open|close`. Claude Code can
  show several dialogs at once, the main thread's and each subagent's, so
  each open dialog is one entry: `<root>/agents/<me>/.wake.dialog/` is a
  directory of `<key>.json` files, where `<key>` is the first 32 hex digits
  of the SHA-256 of the dialog's session id, its `agent_id` (or `main`) and
  its `tool_use_id`, each entry one marker. The doorbell is held while any
  entry holds. `open` runs on `PreToolUse` for AskUserQuestion and
  ExitPlanMode, and on every `PermissionRequest`, and writes that dialog's
  entry. `close` runs on `PostToolUse` and `PostToolUseFailure` for the same
  two tools, and on `UserPromptSubmit`, `Stop`, `SubagentStop`,
  `SessionStart`, and `SessionEnd`. A `close` with empty input closes every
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
  whose host is proven gone (not running, or its pid now runs another process)
  closes, and `.wake.log` says `dialog host <pid> exited; entry closed`. An
  entry with no host, or a host the wake cannot prove gone, holds. Other writers (Codex, Cursor, agy,
  pi, `amq coop exec`) keep the single file `.wake.dialog`. When a Claude
  Code dialog opens over that file, the file becomes the entry
  `legacy.json` in one atomic exchange, so the path is never absent, and
  it keeps the single-file rules below. A marker the Claude Code dialog hook
  wrote closes by the rules above whether it is an entry or a single file.
  The directory goes with its last entry. The receiver exits 0 once its
  arguments parse and prints nothing, so it never decides a tool call or a
  permission. The marker is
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
  titled `AMQ` that names the agent, the number of waiting messages, and why
  input is held, for example `codex: 1 message waiting, doorbell held. Codex
  startup screen open; answer it in that terminal; a prompt typed there
  releases it`. It also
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

- **Startup prompts.** Claude Code and Codex ask whether to trust a new
  directory before the session starts. Enter submits the selected answer.
  Codex can also show its update prompt first, whose default choice runs
  the upgrade. Startup holds apply only with the guard of that harness
  on; a plain launch gets no `Startup` marker, runs no Codex probe, and keeps
  a Codex seat on the daemon. With the guard on, before it execs either
  harness, `amq coop exec` reads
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
  `Startup` marker an earlier launch left. A Claude Code trust file AMQ
  cannot read writes no marker. Until coop exec has done this, its wake
  types nothing: coop exec passes the wake a startup-hold pipe and closes it
  afterwards, and exec or exit closes it too.

  Claude Code's `SessionStart` hook close removes the marker when the hook
  is installed. Without a hook close, the wake reads Claude Code's trust
  file again on each recheck while a trust marker exists and treats the
  marker as closed only once Claude Code records that it trusts the
  directory, so the doorbell rings within 2 seconds of acceptance. A Codex
  `Startup` marker never closes on a record, whatever its kind or Codex
  version: the trust record is shared by every terminal, and another
  terminal's answer does not close this terminal's screen. Only the dialog
  hook's prompt close of the same launch releases it (below). The Claude
  Code trust record does not prove that the harness accepts input yet, so
  while the marker stays, a written doorbell does not count as presented: each
  retry types the full doorbell again, not only Enter, until the agent
  drains after such a doorbell, which proves that the harness accepts input.
  A drain before the release, such as one from another terminal, and an
  inbox file replaced in place prove nothing. A trust file that becomes
  unreadable keeps the hold. A Codex hold stays until the first-turn close
  of the Codex dialog hook; past 10 minutes it ages as above (input held,
  with the held-doorbell notice) while the hook stays installed and trusted.
  `amq wake check` reports a `Startup` marker that holds input as
  `startup_hold`, and `amq doctor --ops` as `codex_trust_hold` for Codex:
  the harness, the directory, how long it has been open, and what releases
  it.

  **If a seat still has a Startup hold after ten minutes**, check its
  terminal and answer any prompt there. For Codex, Cursor, and native Claude Code, only
  evidence from that launch releases its Startup hold. An enabled guard never releases a hold because of
  its age, since Enter on a trust screen can accept trust for the user. After
  ten minutes the hold and warning persist only with that harness's dialog
  guard installed and enabled. Without the guard, the seat gets its doorbell.

  If the terminal is ready, restore the dialog hooks with
  `amq wake install-dialog-hook --harness claude`, `--harness codex` or
  `--harness cursor`, as printed by `amq wake check --me SEAT`. In Codex,
  also trust the installed hooks in `/hooks`. End the old seat and start it
  in the same session with its original `amq coop exec` command. Keep its
  conversation resume arguments to continue the same conversation.
  If the relaunch reports a stale owner-bound wake, the owner can inspect
  `amq wake check --me SEAT --json` and follow its `next_action` for that claim.
  To read mail immediately in that session, run `amq drain --me SEAT --for-turn`.
  Pi and agy use their own prompt events and do not create this Startup hold.

  Codex's "Not now" on the update prompt records nothing, so an update
  prompt marker releases only through the dialog hook's first-turn close.
  coop exec and `amq launch` start a Codex seat that carries AMQ's `-c`
  identity overrides with `-c check_for_update_on_startup=false`. Codex
  shows the prompt only when that setting is in effect, a legacy managed
  configuration layer ranks above `-c`, and managed or cloud requirements
  can pin the setting on, so the flag alone is not evidence. The update
  prompt is ruled out in either of two ways. In the probe below, Codex's
  `config/read` for the launch directory returns an effective
  `check_for_update_on_startup` of exactly `false`, and its
  `configRequirements/read` returns no requirements, or requirements whose
  `checkForUpdateOnStartup` is absent, null or false; an absent or true
  value, an error, a timeout or an unreadable reply proves nothing. Or, on
  the verified releases `0.145.0`, `0.161.0`, `0.163.0`, and `0.164.0`,
  `$CODEX_HOME/version.json` was checked less than 19 hours ago and its
  `latest_version` is not newer than the installed version, or is the
  dismissed version. Otherwise the seat gets an update prompt marker, and
  anything missing or unreadable keeps the hold until the dialog hook runs
  at the first turn. An `amq launch` daemon seat names the daemon with an
  explicit `--remote`, carries the `-c` too, and gets no marker: launch
  admits it on its daemon before Codex starts. A coop exec seat on the
  managed daemon carries no `-c` override,
  so there the effective value comes from the configuration files: setting
  `check_for_update_on_startup = false` in `$CODEX_HOME/config.toml`
  (default `~/.codex/config.toml`) releases a daemon seat too, when no
  managed layer or requirement turns it on. The probe runs only for
  releases that review hooks (below), so on `0.145.0`, `0.161.0` and
  `0.163.0` only the version cache rules the prompt out. AMQ does not edit
  `config.toml`.

  Directory trust and native hook review are separate startup screens.
  Codex `0.164.0` and later reviews new or changed hooks after its trust
  screen and before the session starts, and records that review in
  `[hooks.state]`, apart from `[projects]`. For every release other than
  the verified releases before `0.164.0`, an unknown or newer one included,
  coop exec writes no `Startup` marker only when all three are ruled out:
  the update prompt (as above), the directory trust (Codex records that it trusts the
  directory), and the hook review. The hook review is ruled out only when
  Codex's own `hooks/list` for the launch directory, spelled as the TUI
  spells it (the physical working directory with symlinks resolved; a
  `-C` directory resolved against it to its real path, unless it lies below
  a symlink that is not at the top level, which keeps the given spelling),
  asked on the backend the TUI uses, lists every hook as trusted or
  managed, or none (Codex
  reviews only untrusted and modified hooks): the managed daemon for
  a seat on the daemon, or a stdio `codex app-server` started with the
  seat's `CODEX_HOME`, directory, and `-c`, `--enable` and `--disable`
  options for any other seat. The probe is bounded to 5 seconds, and its
  output stays out of AMQ diagnostics. An error, a timeout, an unreadable
  reply, an untrusted, modified, missing or unknown trust status, a working
  directory AMQ cannot resolve, a `--profile` seat, or a backend AMQ
  cannot tell writes the marker. A marker written for such a release
  releases only through the dialog hook's `UserPromptSubmit` close: the trust
  record never releases it, and the recheck does not probe again. A
  turn-level open (a Codex `PermissionRequest`, for example from an older
  daemon turn) never replaces a Codex `Startup` marker; the replacement
  reads the marker under the marker lock. The marker records the launch
  process (the pid coop exec execs into Codex, with its
  start time). A `UserPromptSubmit` releases it only when the hook's
  `AM_ROOT` and `AM_ME` come from its own environment, not from a thread
  identity record, and the hook process descends from that launch process.
  An embedded Codex runs hooks as its own children, so a prompt typed in the
  seat matches; a prompt from another client of the thread does not. A
  `Stop`, `Interrupt` or session event never releases a Codex `Startup`
  marker, because a daemon turn admitted before this terminal started sends
  them.
  `codex app-server` refuses `--profile`, and `-c profile=<name>` selects a
  legacy `[profiles]` table rather than the profile file `--profile` loads,
  so a `--profile` seat cannot be probed and gets the marker.

  A `codex resume` or `codex fork` launch asks which directory to resume in
  when the resume mode (`tui.resume_cwd`) is unset and the thread's recorded
  directory differs from the launch directory, and Enter picks one
  (tui/src/session_resume.rs:35-43 and 84-141 at rust-v0.164.0). A
  `-C`/`--cd` makes the mode current. Otherwise coop exec reads the
  effective mode only from the launch-time probe's `config/read`, which runs
  with the seat's whole `-c`, `--enable` and `--disable` sequence (Codex
  applies it in order, the last one winning) and merges the system, user and
  trusted project layers; a `--profile` seat cannot be probed. Only when
  that mode is proven
  unset does it set the current mode: a seat that runs its own app-server
  gets `-c tui.resume_cwd="current"`, and a recorded seat on the Codex
  daemon gets `-C <launch directory>`, because any other `-c` override
  would take its TUI off the daemon (tui/src/daemon_startup.rs:89-113). A
  set mode is kept. With `session` Codex resumes in the thread's own
  directory, whose trust and hooks AMQ does not check, and a mode AMQ cannot
  read (a `--profile`, or a `config/read` that fails) may still ask, so in
  both cases coop exec writes a `Startup` marker. So it does for arguments
  AMQ cannot classify, which may be a resume or fork; `-i`/`--image` takes
  one or more values up to the next option, as Codex reads it.

  A seat on the Codex daemon runs its hooks in the daemon, not under its
  launch, so no prompt hook could release its `Startup` marker. coop exec
  therefore decides the marker before it names or records a thread: a seat
  whose startup screen may show runs its own app-server for that launch,
  with the identity overrides and no daemon thread or thread record, and a
  seat stays on the daemon only when no screen can show. A seat that starts
  with a screen pending runs embedded for that launch, so `amq-remote`
  native attach is not available to it. With `TERM=dumb` (as Codex detects it)
  Codex asks `Continue anyway? [y/N]` before its TUI starts, where the
  doorbell's Enter answers No; coop exec refuses every Codex launch there
  with a usage error that names the remedy (set `TERM` to the terminal's
  type), except help, version, and the subcommands that run no interactive
  TUI (cli/src/main.rs at rust-v0.164.0: `exec`, `review`, `login`,
  `logout`, `mcp`, `plugin`, `app-server`, `remote-control`, `app`,
  `completion`, `update`, `doctor`, `sandbox`, `debug`, `execpolicy`,
  `apply`, `queue`, `archive`, `delete`, `unarchive`, `migrate-rollouts`,
  `migrate-nfs-db`, `responses-api-proxy`, `stdio-to-uds`, `exec-server`,
  `features`, `tcp-tunnel`). An option AMQ does not classify, such as
  `-i`, refuses too. A managed launch gets the same check, with the
  provider, arguments and environment overlay of its execution ticket.

  `amq-remote` holds a turn for a Codex seat on the managed daemon whose
  thread identity coop exec recorded: while that seat has a `Startup`
  marker that only the dialog hook releases, the attachment refuses the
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
  takes a new request. A client other than AMQ that submits a turn on the
  same daemon thread runs the first-turn hook and can end the hold early.

  A raw doorbell's submit keys wait until the terminal reports that its
  text was read. Queued text or an unavailable queue inspection keeps those
  keys pending; a timeout never submits text left behind by an exited seat.

The guard does not cover other dialogs without a hook: MCP elicitation, slash-command pickers, the `/resume` and `/model` menus, the
rewind selector, login prompts, and update prompts other than Codex's startup prompt. It also cannot recall bytes the
terminal already holds when a dialog opens. Use `--inject-mode none` when AMQ
must write no terminal input at all.

## Dialog guard (Codex approvals)

A doorbell at a Codex approval prompt cancels the pending command and runs
as a new prompt. The same marker and hold guard that prompt through Codex
hooks:

```bash
amq wake install-dialog-hook --harness codex   # or --harness all
```

The installer writes `AMQ_DIALOG_HOOK=1` entries into `$CODEX_HOME/hooks.json`
(default `~/.codex/hooks.json`), after the entries already there, so the
trust of the person's own hooks stays where it is. Codex runs a new or
changed hook only after the person trusts it: open `/hooks` in Codex and
trust the AMQ entries, or choose "Trust all" when Codex asks at start. Each
change of an entry's command costs that once. Until the entries are trusted
and enabled, the guard is off and the seat gets the plain doorbell.

- **Open and close.** `PermissionRequest`, with no matcher, opens the marker.
  Only a turn or session event closes it: `Stop`, `Interrupt`,
  `UserPromptSubmit`, `SessionStart` (`startup|resume|clear`) or
  `SessionEnd`. A tool call's `PostToolUse` does not: Codex gives a prompt
  no call token, and a parallel call that Codex allowed without asking can
  finish with the same tool and input as the call whose prompt still shows.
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
user hooks (`features.hooks = false`, `codex_hooks = false`, or
`allow_managed_hooks_only` in `/etc/codex/requirements.toml`), missing or
partial entries, a missing binary or an older form (command, matcher,
timeout, or an `async` entry, which would let a prompt show before the
marker), entries disabled in `/hooks`, and entries whose stored
`trusted_hash` is not Codex's hash of the entry as it is now. It reads the
user `config.toml` only; a project or profile layer that turns hooks off is
not seen.

## Dialog guard (Cursor approvals)

Cursor's "Run this command?" prompt selects "Run (once)" by default, so a
doorbell's Enter approves the command. Cursor runs no hook when the prompt
opens (it maps Claude Code's `PermissionRequest` and `Notification` to
nothing), but it runs `preToolUse` and waits for it to end before it decides
whether to ask. The guard uses that:

```bash
amq wake install-dialog-hook --harness cursor   # or --harness all
```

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

agy runs no hooks with Google Cloud sign-in; its only prompt signal is the
terminal status (OSC 7501) it writes when `AGY_CLI_OSC7501=on`. AMQ does not
turn it on. When the person sets it and stdin is a terminal,
`amq coop exec agy` runs agy on a pseudo-terminal, passes its output
through unchanged, sets `AGY_CLI_OSC7501_MESSAGES=brief` unless it is set,
and keeps the marker in step with the status. Otherwise agy runs directly
and gets the plain doorbell.

- **Open.** `blocked:kind=permission` and `blocked:kind=auth` open the
  marker, and so does `working`. agy queues a doorbell typed during a turn
  and ignores the Enter-only reminders, so without the turn hold the
  attempt budget ends while agy is busy and nothing rings when it is
  idle. agy reports `working` once when a turn starts and again after a
  prompt is answered.
- **Close.** `done` and `idle` close it, and so does agy's exit. Esc reports
  `idle`. The doorbell rings once, within 2 seconds of the close. A held
  attempt is not an attempt, so the turn spends no budget. A turn hold is
  quiet: it shows no desktop notice and no terminal attention, and the
  `.wake.log` hold line says the harness is busy. A permission or sign-in
  prompt shows the held notice at once.
- **Not covered.** After 10 minutes the marker proves nothing and reads as
  closed, so the doorbell rings during a longer turn (agy queues it) or at a
  prompt still open after 10 minutes. Another `blocked` kind changes
  nothing and is logged once. A plain launch removes a marker that a relay
  killed during a turn left.

## pi bridge doorbell

A seat whose mailbox holds a live pi bridge (`extensions/pi-bridge/bridge.liveness`,
revision 9) is never typed into, whatever `--harness` the wake runs with: the
bridge is its doorbell. One process-liveness predicate decides whether the
bridge's named process is running: a bridge record whose process has exited is
history (non-pi harnesses type normally). An ownerless wake asks the bridge
serving its mailbox. A wake with a recorded owner verifies that process's
identity before asking. Idle or busy, a revision-9 bridge claims the
doorbell for its generation and queues it through pi's `followUp` API (at most
one queued doorbell per generation), leaving the terminal editor empty; a
verified live heartbeat with a newer generation supersedes an older unstarted
claim immediately. Older bridges can refuse an ask while busy. The wake
shows the busy hold in `amq wake check` and retries the bridge until pi finishes
its turn. When bridge state is uncertain while the pi process is alive
(stale, absent, or unreadable heartbeat, failed proof of a recorded owner,
or withdrawn ask), the wake holds input with
zero terminal writes and shares the exact same on-disk decision with
delivery-hold inspection (`amq wake check`, senders past ten minutes, and
held-doorbell desktop notices) with cause `the pi bridge does not answer; mail
waits until its turn ends or the seat restarts` and remedy
`amq drain --me <seat> --for-turn` in that seat. A clean bridge shutdown
(`live=false`) while the pi process stays alive holds for one heartbeat bound
(`5s`) for a reload, then takes the terminal path once per unchanged cohort with
bypass reason `bridge_unloaded`; a seat with no bridge loaded (`no_bridge`) or
an exited pi process (`pi_exited`) uses the same once-per-cohort terminal path,
recording `branch`, `heartbeat_age`, and `owner_proof` in both the wake log and
attempt ledger. See
[the pi bridge protocol](pi-bridge-protocol.md#bridge-revision-9-busy-doorbell-queueing-and-never-type-rule).

## Dialog guard (pi prompts)

pi asks "Trust project folder?" before a session starts in a folder with
project resources, and extensions open prompts (`confirm`, `select`,
`input`, `editor`, custom). The AMQ pi extension
(`integrations/pi/amq-bridge.ts`) writes the `.wake.dialog` marker
(`harness` `pi`) while either is open: `event` `project_trust` from pi's
`project_trust` event until the session starts, and `event` `ui_prompt`
while pi waits on an extension prompt. The wake holds the doorbell with the
same hold rules as above; a pi marker older than 10 minutes reads as
closed. A session start or shutdown also removes
the marker. The extension is the only writer of a pi agent's marker and
removes only a marker it wrote. The guard runs only when the AMQ pi
extension is loaded; without it pi gets the plain doorbell.

## Live settings

A running wake has two kinds of input.

- Identity and transport are fixed for the life of the process: `--me`,
  `--root`, `--inject-mode`, `--inject-via`, `--inject-arg`, `--inject-cmd`,
  `--interrupt-cmd`, `--retry-until`, and `--no-self-upgrade`. They are bound
  into the lock, the target, or the terminal authority. To change one, restart
  the wake through its owning terminal or supervisor after a `wake check`.
- Settings are policy values the wake reads each time it uses them: `debounce`,
  `hold_normal`, `hold_low`, `preview_len`, `bell`, `defer_while_input`,
  `input_quiet_for`, `input_guard`, `input_stale_for`, `input_poll_interval`, `input_max_hold`, `interrupt`,
  `interrupt_label`, `interrupt_priority`, `interrupt_notice`,
  `interrupt_cooldown`, `inject_timeout`, `self_upgrade`, and `held_notice`.
  The `hook_doorbell` key enables the [hook doorbell](#hook-doorbell).
  Each has a flag of the same name with `-` in place of `_`.
- `held_notice` (default `true`) shows the desktop notification of a
  dialog-held doorbell (see [Held-doorbell notice](#dialog-guard-claude-code)).
  `false` stops it at the next held attempt; the terminal attention floor
  stays.
- `self_upgrade` (default `true`) is the self-upgrade kill switch. `false`
  stops new self-upgrade candidates at the next maintenance tick (every 30
  seconds) without a restart; a restart request already published finishes.
  `true` does not enable a wake started with `--no-self-upgrade` or
  `AMQ_WAKE_NO_SELF_UPGRADE=1`: the wake stays disabled and its self-upgrade
  decision says to restart it. `wake check --json --json-schema=2` shows the
  decision under `self_upgrade`.

The settings file is `<root>/agents/<handle>/.wake.settings`, canonical JSON:

```json
{"schema":1,"settings":{"hold_normal":"5m0s","hold_low":"30m0s"}}
```

A key that is absent has its default. Durations are Go duration strings. The
file must be mode 0600 and owned by the current user, and the wake refuses a
file that is not, one with an unknown key or a newer schema, or one with a
value that fails validation. A refused file never changes the running settings.
Use `amq wake config` to edit it. For a hand edit, keep mode 0600.

**Precedence.** Effective settings are the defaults overlaid by the machine
file, then by the agent file.
Explicit settings flags on a fresh `amq wake` write their keys into the file,
including a value equal to the default. A resume (self-upgrade or
`amq wake restart`) ignores settings flags in argv when the file exists, so a
later `wake config` change is not undone by the original command line. When the
file is absent, a resume seeds it once from the settings flags in its argv; a
resume never exits because of the file. Repair, `coop exec`, and keepalive pass
no settings flags and start fresh on the stored file. A start that loses the
lock, and a start that adopts an existing live wake, write nothing. A
fresh start with explicit flags refuses to start when the file is refused or
cannot be written. A fresh start without settings flags runs with the defaults,
logs the error, and records `refused`. A self-upgrade or restart candidate is
refused at preflight while the file is refused, and the refusal is remembered
for the generation: fix the file, then request `amq wake restart`.

**Machine layer.** `~/.amq/wake.settings` holds defaults for every wake of
this user on this machine. It has the same JSON shape and trust rules as the
agent file (`~/.amq` is a real directory owned by the user and not group-writable
or world-writable, the file is mode 0600, and neither is a symlink; a missing
file always means no machine layer, even when `~/.amq` fails these checks), and it never travels with a root. Per key, the effective value is
the first of: the agent file, the machine file, the built-in default. A key the
agent file sets, including a value equal to the default, pins that key against
the machine layer. Every running wake re-reads the machine file with the agent
file and applies a change within 2 seconds.

A refused machine file never blocks a start or an upgrade. A running wake keeps
its last good machine settings and reports `refused` once. While the file is
refused, `amq wake config` shows the values without the machine layer. A start or resume that
finds a refused machine file runs without the machine layer (agent file over
built-in defaults), because a start has no last good value. A self-upgrade
under a refused machine file therefore can change the effective settings.
Resume preflight does not read the machine file. If the machine layer is valid
alone but the merge with the agent file is not (the interrupt keys depend on
each other), that wake runs without the machine layer and the applied record
names the merge error.

**Apply timing.** The wake checks the file at the start of each inbox scan and
every 2 seconds. The 2-second check rescans only when a hold changes; every
other key applies at its next use, so a change is in force for the next message. An armed debounce
timer keeps its duration; the new debounce applies from the next inbox event.

```bash
amq wake config --me claude                       # show values, source, wake status
amq wake config --me claude --hold-low 10m --wait # set, then wait for the wake
amq wake config --me claude --unset hold_low      # return a key to its default
amq wake config --me claude --reset --hold-low 10m # replace the file with exactly these keys
amq wake config --machine --hold-normal 5m --hold-low 30m  # machine default
amq wake config --machine --unset hold_low        # back to the next layer
amq wake config --machine --reset --hold-low 10m  # replace the machine file
```

`--machine` edits `~/.amq/wake.settings` instead of an agent file. It needs no
`--me`, opens no mailbox, and creates `~/.amq` with mode 0700 when it is
missing. Edits take an exclusive lock, so two edits do not interleave. The
machine file must be valid on its own over the built-in defaults. `--unset`
removes a key so the next layer applies (for an agent key, the machine value or
default; for a machine key, the default). `--reset` with no flags means no
overrides: an empty agent file, or an empty machine file. With `--me`
resolved, `--machine` also shows that agent's wake status, and `--machine
--wait` waits on that one wake; without a resolved `--me`, `--wait` is a usage
error. There is no list of wakes, so a machine-scope edit does not check
whether other wakes report.

`wake config` shows each setting with its source (`default`, `machine`, or
`file`, where `file` is the agent file) and a `machine_file` block (path,
status, error) beside the agent `file` block. The wake status is: `applied`, `pending`, `refused: <error>`, `unreported`, or
`no running wake`. A refused file shows `file: refused: <error>` and the rows
show defaults, not the running wake's values; the running wake keeps its last
applied settings. The JSON status `unreported` (text: `running wake does not
report live settings`) means the wake runs an older image, its status write
failed, or a resumed wake is still storing its command-line settings in the file;
restart it to adopt live settings, or wait a moment if it just resumed. `show` and `set` never create the
agent directory: a missing mailbox exits 3.
Any setting flag or `--unset` validates the whole new set and writes it. On a
refused file, `set` and `--unset` exit 1 and point at `--reset`, which replaces
the file with exactly the given keys (all defaults when none are given). While
the file is absent and the wake stays `unreported` for the 5 s startup grace, `set`
and `--unset` exit 6: the wake may run command-line settings the file lacks. Restart it (a resume seeds the
file from its flags) or use `--reset` with the full set. A bad
value exits 2 and writes nothing. A restart-only flag exits 2 with the restart
instruction. `--wait` waits until the running wake records the new file digest
in `.wake.settings.applied`, and for the machine layer its digest as well (a
wake that records no machine fields and sees a machine file shows
`unreported`); `--timeout` bounds it (default 60s, `0` waits
forever), exit 4 on timeout, exit 1 when the wake refuses the file the command changed (a refusal of the other file, agent or machine, is a stderr warning and exit 0), exit 6
when the wake stays `unreported` for 5 s, and exit 0 at once when no wake runs. `--json` prints the same data. The wake records its
state in `.wake.settings.applied`; the file is not a receipt of message
consumption.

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
`amq upgrade` delegates to the package manager.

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
- **Disable.** Start the wake with `--no-self-upgrade` or
  `AMQ_WAKE_NO_SELF_UPGRADE=1`, or set the live `self_upgrade` setting to
  `false` (see [Live settings](#live-settings)).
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
  same `amq wake`. `--fix-wake-locks` rechecks and removes only this exact lock.
  After a machine restart, `amq wake`, `amq coop exec`, and
  `amq doctor --fix-wake-locks` each replace a proven-stale lock themselves; the
  PID the lock records may name an unrelated process.
  When the lock's image or restart stage lives under a directory that no longer
  exists, `wake check --json` and `doctor --ops` report `reason_code=binary_dir_gone`
  and name `amq doctor --fix-wake-locks` as the next action instead of a
  raw ENOENT.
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
It proves prompt notification, not message consumption. `hook_live` means a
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
- `doctor --fix-wake-locks` removes one proven-stale lock.
- `retire` stops an identity-confirmed inject-via wake.
- launchd, systemd, or the owning shell stops a raw wake.

Retirement does not unload a supervisor and cannot promise that the supervisor
will not start another wake. Long-running wake and monitor supervision belongs
to launchd, systemd, or another layer above daemon-free AMQ. The
[co-op guide](../COOP.md#supervisor-recipes) owns supervisor recipes; the
[keepalive reference](amq-keepalive.md) covers the macOS companion.
