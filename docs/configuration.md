# Configuration

Reference for AMQ configuration. Product part names follow
[Architecture](architecture.md#parts-and-bounded-contexts).

AMQ configuration has four scopes. Each scope has one home, and a setting
lives in the narrowest scope that owns it.

| Scope | Location | Examples |
| --- | --- | --- |
| Agent | `<root>/agents/<me>/` | `.wake.settings` |
| Root | `<root>/meta/` | `config.json` |
| Project | the project directory | `.amqrc`, `.amq/launch.json`, `.amq/roles/`, `.amq/launch.local.json` (`launcher_preference`, local only) |
| User and host | `~/.amq/` | `wake.settings`, `roles/`, `remote/binding.json`, `remote/bindings/`, `remote/machine/`, `codex-threads/`, `claude-sessions/`, `launch-roots/`, `link/`, `setup-locks/`, `state/`, `passkeys.json` |

The user scope belongs to one user on one machine. It never travels with a
root: a root on shared storage meets each host's own user scope.

`~/.amq/setup-locks/` holds one empty lock file for each project folder that
`amq setup` wrote, and a `.gitignore` that hides the folder from git. The lock
makes setups of one project with the same `HOME` wait for each other, also when
they name different queue roots. When setup cannot make or open the lock, for
example in a sandbox that permits writes only in the project, it prints a
warning and continues without the lock.

A launch seat's role resolves from the project's `.amq/roles/` first, then
from `~/.amq/roles/`; see [Roles](launch-api.md#roles).

## Launch layout

`.amq/launch.json` accepts `layout.type` (`columns` or `main`) and an optional
`layout.target` (`current_window`, `new_window`, or `session`). With
`current_window`, tmux and Rex open the team beside the pane that runs
`amq launch`. See [Launchers](launch-api.md#launchers).

## Consultant launch seats

`.amq/launch.json` accepts a `consultants` list. Each entry declares `program`,
`model`, and optional `effort`. An explicit positive `n` gives the seat the
stable handle `<default_session>-consultant-<n>`:

```json
{
  "schema": 1,
  "default_session": "collab",
  "agents": [
    {"handle": "collab-lead", "command": ["claude"]}
  ],
  "layout": {"type": "main"},
  "consultants": [
    {"n": 2, "program": "codex", "model": "gpt-5"},
    {"n": 3, "program": "agy", "model": "gemini", "effort": "xhigh"}
  ]
}
```

Every entry requires `n` from `1` through `9999`. Duplicate or out-of-range
numbers are refused. Ordinary agents cannot use the reserved
`<default_session>-consultant-*` handle namespace. An empty list has no
consultant and keeps the ordinary layout.

A declaration that adds a consultant chooses an unissued number explicitly. The persistent
launch binding records the highest number ever issued, and the recovery journal
carries that mark during an interrupted launch. The last-close record retains
the mark and the closed identities after the binding is removed. Retained
consultant mailboxes provide allocation evidence if the close record is
removed. Outside total loss of the binding, journal, and close record, mailbox
names do not affect allocation. Total loss permits mailbox-based resume and
AMQ logs it when retained mailboxes add earlier consultants. Removing a seat does not lower an existing mark or permit reuse while that history exists.
Setup retains
every declaration and provisions every consultant mailbox on each idempotent
rerun. Numbers are protected only while a binding, journal, or close record
with consultant history exists. After an ordinary launch without consultants
closes, its close record has no consultant history; a later declaration can
issue `n: 1` again even if an old mailbox remains.

### Consultant message peers

When consultants are declared, setup uses `.amqrc` `dispatch.lead` when it
is set. Otherwise the first declared agent is the consultant lead, matching
the main layout's lead row. A role file named `lead` does not select that
position. Without `dispatch.lead`, a later seat with `role: "lead"` is refused
with an instruction to move it first, so an existing project cannot silently
reroute consultant mail. Setup writes `send_peers` to the root
`meta/config.json`:

```json
{
  "send_peers": {
    "collab-consultant-2": ["collab-lead"]
  }
}
```

A listed handle may exchange messages only with its listed peers. The human
owner and self-addressed notices are exempt. The `buzz` and `amq-remote`
owner carriers are exempt only as recipients, so consultants can answer the
owner without letting another seat claim a carrier identity. Send, reply, handoff, and direct settlement check both the claimed
sender and the process-pinned sender, so a consultant cannot claim another
handle to bypass its rule. A restricted sender with `AM_ME` unset is refused
even when `--me` names an allowed peer. This is a routing guard for cooperative
agents, not an identity boundary: `AM_ME` is set by the process itself and can
be scrubbed by a hostile process.

Unlisted handles and legacy configs without `send_peers` are unchanged.
Unreadable rosters keep the existing contract: strict sends refuse, while
non-strict sends warn and continue. A present but invalid `send_peers` rule
fails closed in both modes. Setup repairs invalid old rules and removes the
key when no consultants remain. Restricted pairs and the self exemption are
project-local: a same-named seat in another project cannot use them. Remote
`--host` sends are not checked.

With consultants, tmux and Ghostty use the main layout: the lead keeps 70% of
the top row and all consultants share the remaining 30% equally. Coders share
the row below. A detached consultant tmux session uses the caller's terminal
size. Before creating a pane, tmux refuses a width that gives each consultant
fewer than 10 columns after accounting for pane dividers. Allocation at the
`9999` high-water mark refuses another identity.

Ghostty equalizes the new team tab once, measures terminal columns, and then
adjusts only the lead divider. After a failure that follows observed divider
movement, it equalizes once more to restore the even split and logs the cause.
The same 10-column minimum applies. Unavailable, stalled, or undersized
geometry leaves the valid split tree in place and logs the reason without
failing the launch. Cmux, Rex, and commands launch the seats in their ordinary
columns layout and report `layout_fallback`.

## Owner question guidance

A queue can require complete guidance on questions sent to the owner. Set
`owner_questions.require_guidance` in `<root>/meta/config.json`:

```json
{
  "owner_questions": {
    "require_guidance": true
  }
}
```

The setting is off when absent or false. When enabled, `send` and `reply`
refuse an owner-directed `--kind question` unless `context.decision` has 2 to
6 options, at least one non-empty pro and con for every option, a
`recommended` option, and a non-empty `why`. The refusal is a usage error
that names the missing field, and no message is written. A session with a base
config uses the base queue's setting. Questions to other recipients and other
message kinds are unchanged. Priority keeps its normal default and the
existing `--priority` flag.

This is a write-side policy only. It does not change decision parsing, so
existing messages without the extra guidance remain readable.

## Renamed harness executables

Declare a direct executable’s harness in `~/.amq/harnesses.json`:

```json
{"aliases": {"work-agent": "pi"}}
```

Use a regular file of at most 64 KiB. The file and its containing directory
must belong to you and allow writes only by you. Keys are basenames made
of letters, digits, dots, underscores, plus signs or hyphens, without a
leading hyphen. Matching ignores case and one trailing `.exe`. Built-in
names and `amq-acp` are reserved. Values are `claude`, `codex`, `cursor`,
`grok`, `pi`, `agy`, or `opencode`. Invalid or duplicate declarations stop the launch.

Unmanaged `coop exec` reads the file only for a basename you can declare.
Changes take effect at the next launch. A match prints
`<basename> runs as harness <name> (user alias)` on stderr.
It supplies identity, naming, resume syntax and
terminal behavior. Managed adapters, trust, attachment and native delivery
require their own evidence. A renamed build may load hooks from a different
home, so an alias alone never creates a Startup marker.

For a managed Pi seat, use the declared basename as both `adapter` and
`command[0]`, for example `amq setup --agents builder=work-agent`. Launch
validates the executable
outside the project and asks for the usual project trust. The seat’s wake
checks the Pi bridge for the requested session ID before AMQ can resume it.
See [managed Pi session confirmation](launch-recovery.md#renamed-pi-executables).

## Settings precedence

For a setting that has layers, the most specific layer that sets a key wins,
and each key resolves on its own:

built-in default, then `~/.amq/wake.settings`, then the agent's `.wake.settings`

A key that a layer does not set falls through to the next layer. An explicit
agent value pins its key, including a value equal to the default. See
[Wake settings](wake/settings.md#live-settings) for the wake keys and the
commands that edit each layer.

`hook_doorbell` defaults to false. Set it for one seat with
`amq wake config --hook-doorbell=true` or for the machine with
`amq wake config --machine --hook-doorbell=true`. It applies while the wake
runs. See [Hook doorbell](wake/delivery.md#hook-doorbell).

Root routing is a separate chain with its own eligibility rules, not a
per-key overlay. See [Session routing and safety](session-routing.md).

## Board answer hold

`answer_hold` in `~/.amq/board.json` or `.amq/board.json` sets how long the
live Inbox holds an ordinary answer before posting it. The default is `15s`;
`0s` sends at once. A negative, malformed, or above-`10m` value is refused and
keeps the last good value. The ordinary hold is local: `z`, `Esc`, or Undo
cancels before any answer request. A signed one-way answer has no hold: the
board sends it after the passkey prompt. Snapshot replacement waits while a hold is pending;
owner-instruction overlays still clear on the next poll. Hiding
the page flushes a hold with a typed `allow` effect once with `keepalive`;
one-way-door, denial, missing-effect, and unknown-effect holds cancel instead. Board sync and serve reload
this setting with the rest of the board configuration, and an open page uses
the refreshed value for new holds after a live update.

## Board daily digest

`daily_digest` in `~/.amq/board.json` or `.amq/board.json` is an optional
host-local `HH:MM` wall time. Empty is off. One-shot sync ignores it. The
existing `amq-board sync --watch --as OBSERVER` sends one owner digest per day
to the unique published seat whose role is `coordinator`, after a successful
floor pass at or after that time. This form sends no floor notices. Explicit
`--notify HANDLES --as OBSERVER` keeps floor notices and uses those recipients
for the digest instead. Inferred routing requires a named observer session:
from the base session, run with `--session <name>` where the observer is
registered, or pass `--notify <handle>` registered in the base session. A
watch without the observer logs that the digest is off and continues. A missing, ambiguous, stale, or degraded inferred route
refuses the digest with `keep the board fresh, or pass --notify <handle>`.
A restarted watch catches up later that day. A skipped local time can fire
early; a doubled local time sends once. The duplicate check reads the current
observer session's outbox: moving a watch to another session on the same day
can send a second digest. The watch reloads this setting on
each refresh; a refused edit keeps the last good value.

## Board: follow own items elsewhere

`forges.github.follow_own_items_in` in `~/.amq/board.json` is the absolute path
of the one project whose `amq-board sync --watch` reports news on the issues and
pull requests that the user's GitHub account opened in repositories outside the
board, and whose board page shows the quiet **Opened elsewhere** group. Unset or
empty is off. `forges.github.follow_own_items_private` is a separate boolean
opt-in (`false` by default) that includes private and internal outside
repositories when `follow_own_items_in` is set. The project file cannot set
either key. The watch makes one GitHub GraphQL request at most every ten
minutes; a longer `forges.github.ttl` also delays this news. Both `sync --watch`
and `serve` reload these settings on each refresh; a refused edit keeps the last
good value. See [Fleet health](board/fleet-health.md).

## Board Retro mail

`retro_mail` in `~/.amq/board.json` or `.amq/board.json` controls owner mail
for a scheduled Retro. The default is `false`. Set it to `true` to send one
notice after a successful scheduled run. The schedule runs every Sunday at
06:30 in the owner's time zone and measures the previous seven days. Board
sync and serve reload this setting with the rest of the board configuration. A
`retro_mail` value refused at start leaves mail off. A refused later edit
keeps the last good value.
Under serve and `sync --watch`, each changed Retro configuration warning
produces one log line.

## Owner question reminders

`owner_question_reminder` in `~/.amq/board.json` or `.amq/board.json` opts a
queue into a reminder time for questions to the owner that have no
explicit `reply_by`. For example, `{"owner_question_reminder":"48h"}`
creates a `reply_overdue` problem after 48 hours and uses the existing
notification path. The notice goes to the `--notify` recipients; `user` must
be in that list to remind the owner. Unset keeps the previous behavior: no
reminder time. `0s` disables a user-file setting in a project file. The
question still has no default answer. Explicit reply clocks, rulings,
permission-learning questions, and non-owner questions are unchanged. A
malformed or negative duration is ignored with a warning.

A reminder at or above `obligation_max_age` (default 14 d) never fires
because the request expires first. The first enablement sends one notice for
each open question already past the limit.

## Dispatch plan

`dispatch.plan` in the project `.amqrc` selects how AMQ uses the flow planner:

```json
{
  "root": ".agent-mail",
  "dispatch": {
    "lead": "lead",
    "plan": "advise"
  }
}
```

| Value | Behavior |
| --- | --- |
| `off` | Disables flow planner advice and automatic move selection. |
| `advise` | Default (also used when omitted or empty). Shows the plan as advice without changing claim selection. |
| `follow` | Lets `amq dispatch next` claim this seat's planned Build move from a fresh plan for this project. A planned wait exits 6. A missing, unreadable, foreign, stale, or no-move plan falls back to ordinary dispatch order with one explanatory line. |

Unknown values are refused when the planner reads `dispatch.plan`, without
breaking unrelated `.amqrc` routing. `amq-board sync --watch` reloads
`.amqrc` `dispatch.plan` on each refresh: a refused edit logs once per change
and keeps the last good value (or writes no plan if no good value has been
loaded yet), and setting `off` stops plan computation and removes any stored
`plan.json` without a restart. `amq dispatch plan` checks `dispatch.plan`,
exits `0` with an off notice (`{"mode":"off"}` with `--json`) when `off`, and
exits `2` on a refused value. `dispatch.plan` is the only planner setting;
there are no numeric tuning knobs. A known login budget is checked again
under the base-root login lock before a claim; two sessions on one login share
that lock. Unknown usage means no limit and is disclosed, never treated as zero.
See [Flow planner](flow-planner.md).

## Hot reload

A long-running AMQ process must re-read its configuration while it runs.
This is the project rule. The wake reloads the agent and machine wake
settings files, the co-op wait hook reads the same two files each time it
weighs unread mail (it has no log, so it reports no refused edit),
`amq-keepalive supervise` reloads its settings file,
`amq-remote serve` reloads its relay shares and its links when the manifest
bytes change (a deleted manifest means no links and no shares), follows
the enrolled machine agent credential (see
[Machine agent credential](#machine-agent-credential)), and reads
`~/.amq/acp.settings` at the start of each machine-agent turn, `amq-acp` reads
`~/.amq/acp.settings` at the start of each turn, and `amq-board serve` and
`amq-board sync --watch` reload `~/.amq/board.json` and `.amq/board.json` on
each refresh (`amq-board sync --watch` also reloads `.amqrc` `dispatch.plan` on
each refresh and keeps the last good value on a refused edit). The watch gives its usage settings to each transcript child, so
a changed setting reaches the usage figures with the next child, within five
minutes on a busy board. A running watcher reads its metrics path
(`--metrics-out`) only at its start, and `amq-board serve` reads `--port` and
`--proxy-origin` only at its start. It reads `~/.amq/passkeys.json` again for
each signed answer. `amq-bridge up` re-reads each peer's dial record before every dial attempt
(`argv`, remote root and binary, `PATH`, `interval`, `timeout`, and whether it
still exists) and dials what it reads then: a new or changed record applies on
the next attempt, a cleared record stops dialing, and a refused read dials
nothing until the record is readable again. The dial tick runs only while at
least one record is scheduled. `amq-bridge up --link` runs no dial record and
follows `bindings.json` instead. `amq-chatwatch run` reads subscriptions and configuration on
each pass. Subscription changes take effect on that pass; reader command,
alert route and rooted identity changes still need a restart. A refused
configuration keeps the last good value. See [Chat watch](../cmd/amq-chatwatch/README.md).
`amq-push serve` reloads the private `~/.amq/push/details` file each scan.
Only `true` enables subjects and sender handles. Missing means off. A refused
edit keeps the previous value. The queue, origins and listener are fixed at
startup. See [Owner notifications](../cmd/amq-push/README.md).
`amq-link up` follows `link.json`, `bindings.json` and the relay's CA file, and
`amq-link relay` follows its configuration and its certificate, each within a
second. A malformed edit of a trusted file keeps the last good value. A missing or
untrusted file withdraws what depends on it: the CA file only the relay, and each
other file everything. The transport identity applies at the next start. See
[amq-link](../cmd/amq-link/README.md).
`amq-door up` re-reads `~/.amq/door/config.json` and the certificate files
every five seconds. A changed certificate, `tls_cert`, `tls_key`, `amq`, `path`,
`requests_per_minute`, `oauth_clients`, or `disable_dynamic_registration`
applies without a restart. A changed `origin`,
`listen` or `root`, or a change between a certificate and a proxy that ends TLS,
needs a restart and is reported. The mailbox records that
`amq-door add` and `amq-door remove` write apply at once, and a record that
cannot be read grants nothing. See [amq-door](../cmd/amq-door/README.md).
For owner-terminal capture, `amq-remote serve` reads the seat directory and
`extensions/instructions/capture.json` on each native prompt report. More than
512 entries refuses capture for every seat. Exactly one enabled configuration
must match the live binding.
Pi observed TUI input and Claude Code use only the live endpoint's exact
native binding and prompt handler. Changing `enabled`, the exact native binding,
or retention limits takes effect on the
next attempt. The agy hook reads the capture settings itself on each prompt,
without an endpoint. A malformed or unknown setting produces a reported capture
error, not silent capture-off or a new authority. For agy the report is only on
the hook's stderr, which agy does not show. Settings and the owner outbox
are traversed through direct, non-symlink child directories of the pinned
root. Disabling does not delete existing records or the other settings.
Configuration is an owner-terminal operation and refuses an agent session.
Lifecycle actions are retained by filename and message ID, and history
cleanup's real prune accepts only its previewed evidence paths.

At startup, `amq-board sync --watch` sets the Go garbage collector percentage
to 35, which bounds unused heap at about a third of the live heap. Set `GOGC`
in the watch process environment to choose a different percentage. To add a soft
memory limit, set `GOMEMLIMIT` there. The runtime can exceed a soft limit to
make progress on large inputs, and a limit near the live heap uses much more
CPU.

Each time a link connects, `amq-remote serve` rereads the server's link info
to refresh the granted tool profiles and the default profile.

- A change applies without a restart.
- A refused edit (bad syntax, unknown key, failed validation, failed trust
  check) keeps the last good value and is reported once, not on every check.
- The self-upgrade kill switch (`self_upgrade`) in `amq wake` and
  `amq-keepalive supervise` (`~/.amq/self-upgrade.json`,
  `~/.amq/wake.settings`, `.wake.settings`, and
  `~/.amq/keepalive/settings.json`): any `false` stops new replacements live,
  and `true` enables them again in a process that started enabled. `true`
  cannot enable a process started with `--no-self-upgrade`, because enabling
  needs the baseline a process captures at start; restart it.
  `AMQ_NO_SELF_UPGRADE=1` also disables replacement, at process start (for `amq wake`, `AMQ_WAKE_NO_SELF_UPGRADE=1` is a legacy alias).
- Identity is the exception. A value bound into a lock, a target, or resume
  state is fixed for the life of the process: `--me`, `--root`, `--harness`,
  `--inject-mode`, `--inject-via`, `--inject-arg`, `--inject-cmd`,
  `--interrupt-cmd`, `--retry-until`, and `--no-self-upgrade`. Changing it live
  would let a running process disagree with the claim that other processes
  verify, so it needs a restart through the owning terminal or supervisor.
  `~/.amq/board-label-key` is also fixed identity: each board process loads it
  once, and a replacement or loss stops the next store read or commit. Restart
  with one stable key; do not replace it while the board is running.

A start has no last good value. A start or resume that finds a refused user
file runs without that layer, so a refused file never blocks a start or a
self-upgrade. A self-upgrade under a refused machine file can therefore change
the effective settings. While the machine file is refused, a running wake keeps
its last good machine settings, and `amq wake config` shows the values without
the machine layer. See [Wake settings](wake/settings.md#live-settings).

## Commands not replaced in place

These commands retain their ordinary launch lifecycle. AMQ does not poll or
replace them in the background.

| Command | Reason |
| --- | --- |
| `amq-acp` (default stdio) | The parent client owns the stdio pipes and negotiated stateful JSON-RPC session; restart it from the client. |
| `amq-acp host` | It owns a live child harness process group; AMQ never restarts a user's harness. |
| `amq-remote mcp` | The parent harness or IDE owns the stdio pipes and negotiated MCP session; `amq-remote serve` can refresh behind it. |
| `amq coop exec` and `amq __terminal-relay` | They are short-lived before `exec`, except a relay that owns terminal raw mode and the child harness PTY. |
| `amq coop hook wait` and `codex-wait` | The harness owns the async hook lifecycle and exit-code doorbell; the next turn uses the new binary. |
| `amq-link up` and `amq-link relay` | A replacement would cut every open exchange, and each circuit through the relay. The operator or its service manager restarts it. |
| `amq-push serve` | The operator or service manager restarts the private listener between pushes to avoid interrupting subscription writes and deliveries. |
| `amq owner watch` | The program that reads its output owns it. It keeps no state, so a restart prints a new snapshot from the new binary. |

## The per-user home

`~/.amq` is the one per-user directory. `internal/amqhome` is its only
resolver: it returns the path and creates the directory with mode 0700. It
refuses only a symlink or a non-directory, and it does not check mode or
owner. A feature takes the path from `amqhome` and never joins its own home
path.

The machine wake settings file, `~/.amq/wake.settings`, has stricter rules for
read and write:

- `~/.amq` is a real directory (no symlink), owned by the user, and not
  group-writable or world-writable.
- The file is a regular file (no symlink), owned by the user, mode 0600.
- A file or directory that fails a check is refused, not repaired.
- A missing `~/.amq/wake.settings` always means no machine layer, even when
  `~/.amq` fails the checks.

## Board blocking-question popup

The user file `~/.amq/board.json` owns local popup behavior. Project
configuration cannot enable it. The running `amq-board sync --watch` reloads
the setting; a refused edit keeps the last good value.

| Setting | Values | Behavior |
| --- | --- | --- |
| `notifications.popup` | `off` (default), `blocking` | On macOS, show one popup at a time for new blocking owner questions; other platforms show none. |

A non-door question with one or two options has `Open board` plus those
options. Every other question has only `Open board`. `Open board` is always
the default button and never answers. Dialogs give up after 10 minutes, and
option picks use the normal guarded board answer path. Turning popups off
cancels the active dialog and clears pending popups.

## Usage state

`~/.amq/usage` contains local plan facts, collection coordination, and the
derived transcript history cache. They never enter a project queue root.
`amq-board usage-snapshot --json` prints sums of the history without paths or
session IDs. Transcript history lives under `history-v1/`:

- `collector.lock` and `journal.json` belong only to history collection.
  They are separate from the plan-facts lock and journal. Completed attempts
  are pruned on the same rules as the plan-facts journal.
- `index.json` holds per-transcript cursors and is capped at 32 MiB. Named
  per-transcript records hold compact response keys, attribution, and counts,
  not message text. Each record is capped at 128 MiB. Both read and write
  enforce these caps. A write that would exceed one is refused before replacing
  the last readable file. Normally loaded invalid files move aside under one
  `.unreadable` name. Index rebuilding skips an invalid retained record rather
  than including it as usable history.
- A history pass has its own deadline and byte budget (512 MiB by default).
  It checks the deadline between line chunks and recovery records. Record and
  recovery reads count against its byte budget. A tiny pass can advance one
  bounded source row or recovered record past its remaining budget, which
  prevents a stalled cursor. One transcript line is capped at 16 MiB; a
  larger line is skipped through its next newline, without advancing further
  after the deadline. Unverified row and file format versions stay in the
  records with an explicit count.
- Setting aside a corrupt index preserves the source beside it, then
  atomically publishes an empty pending checkpoint before reading any
  recovered record. Index recovery processes sorted records in bounded
  batches. A committed batch stores its file metadata and last processed
  record filename, so the next pass resumes after that checkpoint. A
  non-corruption read error is counted, advances past that file, and requests
  one retry after the remaining records are recovered. A second identical
  failure records its size, modification time, and mode in a separate
  metadata marker. The rebuilt usable index clears `Pending` and keeps `More`
  set; the deferred record is not read again until that metadata changes.
  Unchanged deferred records use marker-only checks, without another full
  recovery or revision bump. A changed marker retries only its named record.
  A repaired valid record takes precedence over its stale marker. Ordinary
  record writes use the same pending protocol.
- An oversized record keeps its last valid cursor and reports a write failure;
  other files can continue while the global index and budgets fit. Past 90%
  of the index limit, the collector commits a readable, capacity-limited
  subset with `full=true`, `unindexed_files` set, and `pending` cleared. It
  drops new paths first, then the oldest known paths by transcript
  modification time, until the index is under 75%. A save does not fail just
  because the index is too large. Omitted entries and transcripts are counted;
  their retained record bodies are never deleted. Known indexed paths can
  still append within their record limits, but new paths are not admitted
  while the index is full. The collector computes candidate entry sizes once,
  fits the index once, and writes it atomically. Capacity checks count omitted
  records and discovered transcripts from filenames and metadata without
  re-reading their bodies. Limits never silently delete valid history or
  bypass the configured budgets.
- This is a machine-local, full-history archive: valid records, including
  those for transcripts no longer present, are retained indefinitely. There
  is no total on-disk cap or automatic eviction. Per-file and per-index limits
  are not retention limits. Disabling usage collection stops new work; the
  explicit reset below is how an operator discards this retained history.
- A one-shot sync does not collect history. While usage collection is
  enabled, the watch's short-lived transcript child makes one history pass
  after its usage read, at most every five minutes. Partial work is retained
  for the next pass.
- `merge.state` (mode `0600`, capped at 64 MiB) lets the next child merge only
  what changed. It is a cache: a missing, damaged or older-format file, or one
  that does not describe the present `view.json`, costs one full merge and
  changes no figure.
- `model-cost-<project hash>.json` (mode `0600`, capped at 32 MiB) is the
  stored usage answer of one project: the time of the transcript read, and the
  response tokens of the settled tasks by conversation digest. The child writes
  it in each history pass, and a read uses it at any age. It holds no session ID
  and no list price. 16 projects keep their answer, keeping the most recently
  written. A report without a usable answer shows "not read yet".
- `remote-usage.json` (mode `0600`, capped at 64 MiB) holds the last reading of
  each computer in `usage.hosts`, for all projects. `amq-board sync` writes it
  under its own `remote-usage.lock`. It goes away with the last entry.
- One lock serves all projects of the machine. A child waits for it until 30
  seconds before its own time limit, then logs the process that holds it, and
  the next child tries again. A collection that reaches its time limit is still
  published, and the stored answer says that it was not complete.
- The child validates and atomically publishes `view.json` from the deduplicated
  history and current effective list prices. Serving retains the pinned
  history store after its first successful open, then reads this bounded,
  machine-local document after publication and retains its last valid copy
  when a changed document cannot be read. A failed open returns its error and
  can be retried by a later HTTP probe. The view uses its size and nanosecond
  modification time to avoid unchanged reads and repeated directory opens.
  It never reads transcripts, history indexes, prices, or provider processes
  for this view. Collection-pass metadata stays in the history journal, not
  the view; serving joins it to the verified document. Older views containing
  a pass remain readable, but their embedded pass is ignored.
  The derived document is not a plan-facts result, project snapshot, or
  sync/remote payload.
- The independent history journal records `history_publish.at` for each
  publication attempt, including a healthy refresh that leaves `view.json`
  unchanged. Its `error_code` is `history_write` after a failed document
  write and empty after a successful attempt. On a failed attempt,
  `history_publish.verified_at` carries forward the last healthy publication
  time (from the previous healthy `at` or previous failed `verified_at`,
  omitted when no earlier healthy time is known) so serving keeps that anchor
  across consecutive failed passes and restarts; a healthy attempt omits
  `verified_at`. Journal validation admits only those outcomes; an unreadable
  or unwritable journal is not replaced. A failed document write retains the
  last good document; the pass summary always comes from the journal. Serving
  anchors the projection at the later of the document's source time and the
  last healthy publication verified together with a valid document, without
  rewriting the document. A later failed write, corrupt document read, or
  failed journal read keeps that last verified publication anchor (without
  advancing to a failed attempt or to a newer journal read next to an
  unreadable document) while marking retained figures STALE and recording the
  failure. If `serve` has seen no healthy publication and the journal gives no
  healthy time (it is missing, unreadable, was set aside and rebuilt — including
  while that recovery pass still runs — or an older `watch` wrote a failed
  attempt without `verified_at`), serving anchors at the document's
  `source_time`, marked STALE (an unreadable document with no cached snapshot
  produces no figures).
  Serving also detects journal changes through a size/nanosecond timestamp
  probe and reads the bounded metadata when needed. A validated document whose
  stamp is unchanged is reused, not decoded again. The rendered view carries
  publication age and error state. An attempt older than twice the ten-minute
  publication cadence is overdue, while a failed write/read reports its
  normalized error code. After a failed write or read, the displayed age comes
  from that retained verified anchor (or the document's `source_time` when no
  healthy time is known); the journal attempt time remains separate. Either
  marks retained figures STALE and records the cause in History status. These
  history-local states never change plan-facts results.
- To clear derived history, stop usage collectors and remove `history-v1/`.
  The next watch pass rebuilds it from surviving source transcripts, capped as
  above. This reset permanently discards retained history for deleted
  transcripts. There is no automatic deletion of those records.

### Other computers

`usage.hosts` in `~/.amq/board.json` lists the owner's other computers. Each
entry has a `name` (`a-z`, `0-9`, `.`, `_`, `-`) and a `command`, the list of a
program and its arguments that prints the output of `amq-board usage-snapshot
--json` from that computer. The project file `.amq/board.json` cannot set it.
`sync --watch` applies an edit on its next pass. It refuses an edit with an
invalid entry, says so in its log and keeps the last good configuration. A sync
that starts with an invalid entry warns, and keeps the last reading of each
computer whose entry it cannot find. See
[Usage of several computers](board/usage.md#usage-of-several-computers).

## Machine agent credential

The AMQ Remote machine agent that runs inside `amq-remote serve` (see
[Machine agent](remote/machine-agent.md))
keeps its credential in the user scope, in
`~/.amq/remote/machine/<agent pubkey>/` (mode 0700):

- `body.key` (0600): the agent key, which `amq-remote machine request` makes.
- `grant.json` (0600): the owner's signed grant and the relay URL the owner
  named, which `amq-remote machine enroll --grant FILE` stores.
- `status.json`: what `serve` does with the agent, a snapshot that `serve`
  writes and other commands read; it is not configuration.

`serve` follows the enrolled credential while it runs:

- One key with a valid grant starts the agent. More than one key refuses a
  start (`identity_ambiguous`).
- The running key's directory removed stops the agent; a single new key in
  its place starts the new agent.
- A renewed grant for the running key, relay and owner applies with no
  restart.
- A second key keeps the agent running as it started. A grant that names
  another relay or owner for the running key keeps its current connection,
  and no new connection is made with that grant. In both cases `serve` says
  so once, and a restart of `serve` adopts the change.
- An ended grant or a relay that refuses the key is a refusal in
  `status.json`, and nothing reaches the relay until a new grant is enrolled
  or the relay accepts the key; neither needs a restart.
- A relay that now publishes a different self key stops the agent until
  `serve` restarts.

## Seat turn status

Managed Claude launches report turn activity through inline `--settings` hooks
when `AMQ_SEAT_STATUS=1` is present. The JSON contains only the `hooks` key
and uses the stable installed `amq` path; it does not modify the user's Claude
settings files. Set `AMQ_SEAT_STATUS=1` in a seat's `env` in `.amq/launch.json`,
or in launch API `env_overlay`, to opt in. An existing declaration without the
key keeps its released argv and trust digest, with no inline hooks. The value
`0` explicitly disables reporting. Pi's extension also stays off until `1` is
present. Every provider without a turn-status reporter — agy, Grok, Cursor and
ACP — refuses either value with `seat_status_unsupported`. Activation or
hook-path failure adds a seat warning and does not block the launch.

Codex reports through the existing user-level co-op `UserPromptSubmit` and
`Stop` hooks when the switch is `1`. Those hooks must already be installed in
`$CODEX_HOME/hooks.json` and approved in Codex `/hooks`; without them Codex
reports no seat status. Launch warns when the entries are absent. The switch
does not change the hook commands, hook trust, or provider argv. A prompt marks
the seat running and Stop marks it idle. An interrupted or crashed Codex turn
keeps `running` until the next prompt or Stop; the board hides it after
`liveness_window`. An environment overlay makes a fresh Codex launch use
embedded Codex, where seat status works, and refuses to resume a conversation
captured on the daemon.

Adding the opt-in key changes the Claude or Codex launch plan and requires
trust confirmation for that declaration. The first unattended launch returns
`untrusted_config_digest` until the owner confirms it. See
[Claude launch plan trust](launch-api.md#claude-launch-plan-trust-and-preview-placeholder).

## Launch trust state

Launch trust lives in `~/.amq/state/launch`, keyed by the canonical path and
file ID of the project and session root. While the legacy platform directory
`<legacy>/launch` exists, it is authoritative and `~/.amq/state/launch` is
inert, so old and new binaries share one record set. `<legacy>` is
`$XDG_STATE_HOME/amq` when that variable is set, else
`~/Library/Application Support/amq/state` on macOS, `%AppData%\amq\state` on
Windows, and `~/.local/state/amq` on Linux. `XDG_STATE_HOME` does not move
`~/.amq`.

An existing `<legacy>/launch` stays in use, and no move is needed. Do not
delete it: `~/.amq/state/launch` then becomes active and can hold older trust
grants.

Old records keyed by device number are neither read nor deleted: a reboot can
renumber a device, so the first new launch asks for trust once.

## Keepalive home

`amq-keepalive` keeps its registry, hook script, hook log and adapter state in
`~/.amq/keepalive`. An existing `~/.amq-keepalive` stays in use instead, and no
move is needed. A symlink or non-directory at either path is refused. If both
exist, every default-path command refuses and names the directory to remove;
check first that its registry has no entries that you need:
`amq-keepalive doctor --registry ~/.amq-keepalive/registry.json`. If the
directory comes back, an older `amq-keepalive` or a supervisor started with
that `--registry` still uses it: upgrade the binary, or remove the directory
and run `amq-keepalive install-launchd` again on macOS. A supervisor
explicitly started with `--registry` keeps its own path.

## Darwin wake restart stages

On macOS, a wake restart or self-upgrade stages a private copy of the new
binary under `~/.amq/state/wake-stages`, never a hardlink of the installed
file. `~/.amq` and `~/.amq/state` must not be symlinks,
another user's directories, or group-writable or world-writable; each level
below them is mode 0700.

- Legacy stages are still read: a wake also validates and prunes a stage
  under `<legacy>/wake-stages` (and a stage next to the binary), so a restart
  or self-upgrade that an older release started finishes, and its stage is
  removed
  ([issue 1046](https://github.com/avivsinai/agent-message-queue/issues/1046)).

## Darwin version store

On macOS, `amq wake`, `amq-keepalive supervise`, the `amq-bridge up`
courier, `amq-acp` (its worker and `host`), and `amq-remote serve`, `up`
and `mcp` first re-execute themselves, with the same arguments and environment,
from a private copy in `~/.amq/state/versions/<sha256>/<binary>`. A package
manager can then delete the installed file, as Homebrew deletes an old Cellar
version on upgrade, while the process keeps a named image; macOS cannot
attribute a process whose image has no name and then denies protected volumes
to every process of the same terminal. Keepalive self-upgrade publishes its
new image into the same store. An entry is a verified, code-signature-checked
copy that AMQ never replaces; it is removed only when no process of this user
runs it. If the store cannot be used, the process reports it once and runs
from the installed image. `amq doctor --ops` and `amq wake check` count a wake
that runs a store copy of the current binary as current.

## Wake settings files

The agent settings file is `<root>/agents/<handle>/.wake.settings`, and the
machine file is `~/.amq/wake.settings`. Both contain canonical JSON:

```json
{"schema":1,"settings":{"hold_normal":"5m0s","hold_low":"30m0s"}}
```

An absent key has its default. Durations are Go duration strings. The agent
file must belong to the current user and have mode 0600. The machine file and
its home follow [the per-user trust rules](#the-per-user-home). A wake refuses
an unknown key, newer schema, invalid value, or unsafe file. A refused agent
file never changes running settings. Use [amq wake config](cli.md#amq-wake-config)
instead of editing either file by hand. Keep mode 0600 after a hand edit.

Identity and transport belong to a wake for its process lifetime: `--me`,
`--root`, `--harness`, `--inject-mode`, `--inject-via`, `--inject-arg`,
`--inject-cmd`, `--interrupt-cmd`, `--retry-until`, and `--no-self-upgrade`. After
[inspecting the wake](wake/inspection.md#inspect-before-mutation), restart it
from its owning terminal or supervisor to change these values. The
`hook_doorbell` key enables the [hook doorbell](wake/delivery.md#hook-doorbell).

`held_notice` defaults to true. False stops new desktop notices for
[dialog-held doorbells](wake/claude-code.md#dialog-guard-claude-code) at the
next held attempt. The terminal attention floor stays. `self_upgrade` defaults
to true. False stops new candidates at the next 30-second maintenance tick. An
already published replacement finishes. True cannot enable a wake started with
`--no-self-upgrade`, `AMQ_NO_SELF_UPGRADE=1`, or its legacy alias
`AMQ_WAKE_NO_SELF_UPGRADE=1`. Restart that wake.
Schema-2 `wake check` reports the decision under `self_upgrade`.

A fresh `amq wake` with explicit policy flags writes those keys, including a
value equal to the default. A self-upgrade or `amq wake restart` ignores these
argv flags when the file exists. When the file is absent, resume seeds it once
from argv. Resume never exits because of the file. Repair, `coop exec`, and
keepalive pass no policy flags and start fresh on the stored file. A start that
loses the lock or adopts a live wake writes nothing. A fresh start with explicit
flags refuses an invalid or unwritable file. Without those flags it runs with
defaults, logs the error, and records `refused`. A self-upgrade or restart stays
refused for its generation while preflight refuses the file. Fix the file, then
request `amq wake restart`.

Each key resolves independently: the agent file, the machine file, then the
built-in default. An agent value, including one equal to the default, pins its
key against the machine layer. Every running wake checks both files at each
inbox scan and every 2 seconds. A hold change is rescanned then. Other keys
apply at their next use. An armed debounce timer keeps its duration. The new
debounce applies at the next inbox event.

A refused machine file never blocks start or upgrade. A running wake keeps its
last good machine settings and reports `refused` once. `amq wake config` shows
values without that layer. Start and resume skip the layer because start has
no last good value. A self-upgrade can therefore change effective settings.
Resume preflight does not read the machine file. If the machine layer is valid
alone but the merge with the agent file is invalid, that wake skips the machine
layer and the applied record names the merge error. Interrupt-key dependencies
can cause this.

The CLI owns edit commands, wait flags, and exit codes in
[amq wake config](cli.md#amq-wake-config). Machine edits take an exclusive
lock. The machine file must be valid on its own over the built-in defaults.
With `--machine`, no `--me`, and no `AM_ME`, the command opens no mailbox.
Otherwise those values resolve the agent whose wake `--wait` checks. A machine
edit creates a missing `~/.amq` with mode 0700. Each displayed setting names its
source as `default`, `machine`, or `file`, where `file` is the agent file.
The `machine_file` block reports path, status, and error beside the agent
`file` block. A refused file is omitted from the displayed effective values
(so the remaining valid layer and built-in defaults are shown, not the running
wake's last applied settings). `unreported` means an older image, failed status write, or
a resume that is still storing command-line settings. Restart the wake, or
wait if it just resumed. Show and set never create the agent directory. A
missing mailbox exits 3. `--wait` checks the recorded agent-file digest. It
also checks the machine-file digest when that file exists. When a machine
settings file exists but the running wake's applied record has no machine
fields, the status is `unreported`. The wake records state in
`.wake.settings.applied`, not a message-consumption receipt.

## Zap gate and writer leases

When an AMQ root is registered as a zap slot (`amq-zap slot add`), every
AMQ command and companion that changes portable state must hold an
admission or a writer lease before its first effect.

**Admission** (one-shot commands): `zapgate.Admit` pre-reads the gate,
takes `LOCK_SH` on `C/admission.lock`, and re-reads the gate under the
lock. Unregistered roots pay one `meta/zap-binding` stat and return an
unlocked handle. Multi-env admissions (`AdmitAll`) deduplicate by env
and sort in ascending env-id order.

**Writer leases** (long-running companions): `amq-bridge up/listen/sync`,
`amq-remote serve`, `amq-acp host`, `amq swarm bridge`, and
`amq-chatwatch run` each hold one lifetime `LOCK_SH` on
`meta/zap-writers.lock` per served root. The companion checks the gate
before and after taking the lease. After a self-upgrade re-exec (which
releases the flock), the new image repeats both steps before its first
effect.

**Pause** refuses with `WRITERS_ACTIVE` while any writer lease is held.
After all leases are released, pause proceeds. Wake can start or restart
during a manual pause. During recovery (after `reclaim` or `fork`, until
`amq-zap reconcile ENV --discharge DIGEST`), wake refuses to start, and Stop
hooks, wait hooks and wake do not notify about mail.

During a pause, wake defers follow-up delivery. The host can still create or
refresh `presence.json`, including status, last seen and doorbell state.
The file stays local and is excluded from queue exports.
One-way actions that require an approval state write fail closed.

Finish the first `amq init` before running `amq-zap slot add` on an empty
directory. Registration can race with initial directory creation before
the registration lock exists.

**Known limit**: the gate does not prevent writes that bypass AMQ
entirely (direct file edits, non-AMQ tools). The gate covers AMQ
commands and companions only.

## Environment variables and legacy aliases

Operators can override specific runtime behaviors with environment variables.
Prefer the canonical name when both a canonical variable and a legacy alias exist;
legacy aliases remain supported so existing environments keep their behavior.

| Variable | Canonical / Scope | Effect |
| --- | --- | --- |
| `AMQ_NO_SELF_UPGRADE` | All self-upgrading processes | Disables automatic self-upgrade at process start (`1`/`true`/`yes`/`on`). |
| `AMQ_WAKE_NO_SELF_UPGRADE` | Legacy alias of `AMQ_NO_SELF_UPGRADE` (`amq wake`) | Disables automatic wake self-upgrade at process start (`1`/`true`/`yes`/`on`). |
| `AMQ_CACHE_DIR` | `amq` update check | Moves the update-check cache directory; must be an absolute path. |
| `AMQ_KEEPALIVE_CACHE_DIR` | `amq-keepalive` | Moves keepalive readiness files; when unset, the platform cache directory is used. |
| `AMQ_KEEPALIVE_NO_START` | Keepalive SessionStart hook | When set to `1`, passes `--no-start` to `amq-keepalive reattach`. |
| `AMQ_KEEPALIVE_SELF` | Keepalive SessionStart hook | When non-empty, passes `--self <path>` to `amq-keepalive reattach`. |
| `AMQ_COOP_NAMED` | `amq coop exec` | Sets whether `amq coop exec` stamps the session and `AM_ME` onto the spawned harness session name (`1`/`0`, `true`/`false`, `on`/`off`, `yes`/`no`, overriding `.amq/launch.json` `"named"`; an explicit `--named` flag wins over it). |
| `AMQ_KEEPALIVE_BASELINE_EXISTING` | `amq-keepalive` | When set (`1`/`true`/`yes`/`on`), suppresses inbox mail that was already queued before a replacement wake starts. |
