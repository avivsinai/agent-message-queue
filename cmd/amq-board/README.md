# amq-board

`amq-board` reads published tasks for one AMQ project. An explicit `sync`
reads sources; every view reads only the published snapshot. The board
never claims a process is running or has stopped; state words name evidence.

Throughout this guide, **fleet** means the agents working in one project,
**seat** means one agent seat in that fleet, **role** is what a seat does
(builder, reviewer, lead), **lead** is the seat assigning work, and **owner**
is the human. A **wake** is a notification delivered to a harness; a
**doorbell** is the harness-facing message that triggers a turn. **Beads** is
the tracker CLI `bd`; the board reads it but never writes it.

## Quick start

```sh
amq-board sync --init               # first init and acquire
amq-board sync --watch              # react to changes; check all sources every 10 min
amq-board                           # text first look
amq-board --json                    # full model, schema amq/board/v3
amq-board --pane-json               # bounded native pane, amq/board-pane/v1
amq-board --html --out board.html   # one self-contained page
amq-board serve                     # live view on 127.0.0.1
amq-board check                     # one line per floor problem (exit 6 when any)
amq-board check --notify lead,alt --as floor  # send new incidents once per recipient
amq-board retro [--since DUR] [--json]  # request history per seat
```

The installed `amq` must support `amq thread list --all-sessions --json`. The
board does not scan mailboxes itself or fall back to another source.

## The one-screen terminal view

Plain `amq-board` prints one terminal-height summary: what waits on the
owner, the fleet's seats, the Flow stage counts, the five most recent
Blocked, In review and Ready cards, list-price cost, and the sources that
hide work. The text view opens with `== Inbox ==`; the Requests headline
equals Needs you. `--json` emits every record, including request bodies;
`--pane-json` is the bounded projection the native panel reads.

Refresh runs only when a `sync` runs. A publication past
`liveness_window`, or with no publication time, starts text and HTML with
the STALE sentence `Every number below is from then.` Both JSON faces carry
`stale` and `published_age_seconds`. A stale publication is never
silently refreshed.

`retro` refuses old input and exits 1; `check` exits 6 on floor problems.
A `source_failed` problem means the applicable source's `read_failed` fact
is true for this pass; the source's name is the incident identity.

## Selectors

`--view NAME` reads one part; `--task ID` reads one card. Both accept
`--json` or print text; selectors are exclusive with each other,
`--pane-json` and `--html`.

| Selector | Answer |
| --- | --- |
| *(none)* | First look at Inbox, Floor, Flow stage counts, the next few cards, list-price cost and source gaps. |
| `--json` | Every field: Suggestions, History, full Roster. |
| `--view inbox` | Items that wait on the owner. |
| `--view flow` | Every stage of current work, including the former Needs you, Marked in progress, Blocked, Backlog and Requested columns. Shipped lists the newest twelve and counts the rest. |
| `--view floor` | Seats, observed state, dormant mailbox counts. |
| `--view cost` | Account limits and fleet, model and seat usage at list prices. |
| `--view requests` | Counts and coverage; up to five recent requests per addressee, unreplied first. |
| `--view sources` | Source status, observation times, coverage. |
| `--view next` | Ranked actions and the cards they name. |
| `--task ID` | A full card from current work, history or the forge. Accepts a bead ID, a forge reference or a PR/issue number (`#1664` or `1664`). Exact card IDs beat aliases. Ambiguous exits 2 and lists matches; missing exits 3. A consolidated ID reports its destination and returns `redirected_from` in JSON. |

The default view fits each row to the terminal width and prints whole rows
when piped. Use `--view inbox` or `--task ID` for the full card and copyable
commands.

## The card

A task is one card. The card carries three things from the tracker record so
a reader knows what it is, who owns it and whether it can be undone:

- **Plain line.** The first sentence of the bead's `In plain words:`
  paragraph. The card shows that sentence.
- **Owner.** The native `human` label when the task is the owner's to do
  (`bd human list` shows it); otherwise the assignee's handle. With neither,
  the card reads `no owner yet`.
- **Door.** The label `door:two-way` when a revert or a rewrite undoes the
  work, `door:one-way` when it cannot be undone. The card writes
  `One-way door` next to its title with a drawn door mark, never colour
  alone.

A card whose record lacks any part says which in its side sheet; that is a
note, not a floor problem.

A pull request joins the task's card when the PR body has one body line at
column 0 that is exactly `Bead: <id>`. Two `Bead:` lines join nothing; a
bare mention in prose is a names note. Forge cards are not tasks: they
cannot take attachments and stay outside task counts. A request that names
a bead stays its own card.

## Flow

Flow places each current card in one stage, first match wins:

- **In review** — an open, non-draft pull request is linked.
- **Blocked** — the tracker records a blocker.
- **In progress** — the tracker says started, or the only open PR is a draft.
- **Shipped** — done or merged within `shipped_window` with a recorded
  close time; beads use `closed_at`. Codex goals and Claude tasks record no
  close time, so their finished work stays in History.
- **Ready** — assigned, not started.
- **Backlog** — everything else that is current.

Recorded `in_progress` is tracker state, not proof of execution. Source
disappearance never completes a task; the card moves to History outside
current work counts and Next. `--json` carries `flow` (stage, title, card
IDs, omitted count) and `forge_cards`; each card carries `stage`,
`stage_since`, `flags` and `ci` (`CI green`, `CI red`, `CI running`, or
no CI). Pane task rows carry `stage`.

## Inbox

The Inbox is what waits on the owner, by one rule:

1. an open obligation owed by `user` (a question, review request or todo
   that no closer closed, opened within `obligation_max_age`, default 14 d);
2. a card under Needs you: an open bead of type `decision`, an in-progress
   bead with a human assignee, or work whose blocker needs a human;
3. a seat whose terminal holds a prompt marker past `dialog_wait`.

The text header, the Flow strip, the pane's `waiting_total` and the
Requests headline all count these items. Items are listed blocking first,
then oldest first.

A question whose header carries a valid `context.decision` shows the
options with pros and cons, the recommended option, the
`context.decision.why` reasons, whether it blocks, what happens if the
answer comes late, and one copy command per option (the option label is
the body). A free-text answer command follows. A question whose
`context.decision` is malformed shows as a plain question. A question
whose top-level `context.task_ref` names a task joins that task's card;
a one-way-door task folds its own row into the question that names it.

A request with no answer command says why (for example, the requester's
project is missing from the configured peers). A past reply-by time is
marked overdue. A bead shows its `bd show` command.

`Answered (last 12h)` follows the work list: each row repeats the
question, the chosen words and time, and the drained-receipt evidence
("read by `<handle>` at `<time>`" or "delivered, not read yet"). A row
counted here never counts in Needs you, the Inbox headline, or mail.

`Decided without you` lists two-way-door decisions an agent made on its
own inside `decided_window` (default 24 h). The owner can overrule with
one reply; the overrule reaches the decider as an open todo. An
undisputed two-way-door decision leaves the lane quietly once the
window passes.

After the items, the owner's unread mail is one line per session with
count, oldest age and the `amq drain` command. Mail is not an item.

## Floor

The Floor is one plate per agent seat of the AMQ roster. A seat shows
when its wake is live, it shows activity inside `liveness_window`, it
has unread mail newer than `stale_after`, or a current card names it;
other mailboxes fold into one dormant count per session. Presence notes
older than the freshness window are hidden; `note_at` tracks text
changes, not liveness.

Seats whose mailbox sits directly under the base root (no session) form
one group labelled "base root" and follow the same Floor rules as named
sessions. A project that also has named sessions now sees any old
base-root mailboxes as a group in the Quiet part of the Floor; remove a
stale one with `amq cleanup --mailbox <handle> --root <base root>`. Reply,
Drain, Wake-check and Message actions are not offered on these plates:
they route through `--session`, which cannot name the base root, so the
action builder fails closed.

The state is the first that matches:

- **Waits on a prompt** (`waits_on_dialog`) — the seat's terminal shows
  a permission prompt a person must answer there. Any open prompt reads
  this way at once; `dialog_wait` is when the prompt becomes a blocking
  Inbox item and a check problem, not a Floor threshold.
- **Limit reached** — the account reports a reached limit whose reset is
  ahead, and neither the seat nor any session on the account was active
  after the limit was read.
- **Stalled** — mail older than `liveness_window` waits and the last
  activity is older than that mail.
- **Working** — measured activity inside `liveness_window`.
- **Off** — no wake is live and no fact of any kind sits inside
  `liveness_window`.
- **Not measured** — no usage record exists for the seat.
- **Quiet** — the seat is measured and the newest usage record is older
  than `liveness_window`.
- **Unknown** — the inbox was not counted, or mail waits with no observed
  activity.
- **May wait on a prompt** (`may_wait_on_prompt`) — an older prompt
  marker was never proven closed. A may, not a fact: it does not block,
  and it replaces Off, Not measured, Quiet and Unknown for an unconfirmed
  marker.

Activity is the newest of: the seat's last sent message, its last read
of mail, its newest usage record, and presence last seen when no wake
is live. The plate names the fact it used. The board never claims a
process is running or has stopped.

Each seat shows the cards that name it (In progress first, then In
review, Ready, Blocked), the spend line, and a context line: the prompt
size of the newest counted response with its age, plus the 5 h
cache-read share when the window holds cache reads. The line is a
measured fact; the board sets no threshold.

`amq presence list` shows every stored note with its `note_at` age or
`(age unknown)`. The Floor alone hides notes older than
`liveness_window`.

A limit read before later activity shows as "limit reported N ago;
active since" (or "the account was active since"); a limit with no
reset time shows only when it was read. The board records harness,
note and notifier mode, doorbell-parked and roster JSON keys from
`amq who --json` and `amq doctor --ops --json` at sync; `--json` carries
`stations` and `dormant_mailboxes` for every seat and dormant mailbox.

## Cost

Spend is the list-price equivalent in US dollars: each token class
times that model's list price per million tokens. A subscription is
not billed this way. Fast-mode, batch and regional multipliers are not
applied. Prompt-length tiers and the recorded cache-write split are
applied. The shipped price table is `internal/board/usage/prices.json`;
each entry is a model id or prefix, longest match wins. Override or
extend it under `{"usage":{"prices":{"models":[...]}}}` in
`~/.amq/board.json`.

Each counted response keeps its model: Claude `message.model`, the
Codex `turn_context` model before the token count, and pi
`message.model`. A Codex count read before the first `turn_context`
of its rollout carries no model and counts as `unknown model` with
no price.

A request whose prompt is over an entry's `over_prompt_tokens` is
priced whole at the entry's `over` rates (a Codex request's prompt
is its `last_token_usage` input). Cache writes Claude Code records
as 1-hour writes are priced at `cache_write_1h`; the rest at
`cache_write`. A cost pi recorded keeps its own kind. The override
accepts entries shaped `{"match":"<id>","input":0,"cache_read":0,
"cache_write":0,"output":0}`; every class except `cache_write_1h`
(default `cache_write`) needs a price from 0 to 1,000,000. A refused
entry, or a later entry with a match already listed, logs a warning
and is ignored.

Cost is shown per model and per seat over 7 d, with a 5 h and 7 d row
each. Tokens of a model with no price are never priced at zero; the
figure that leaves them out says so (`unpriced_tokens` in JSON). A
plan window half used and used faster than its clock reads, for
example, `5 h 62% used at 40% of the window: on pace to reach the limit
before it resets`.

## Requests

Every recorded `question`, `review_request` and `todo` in AMQ history
is a request, outside task and work counts. The board keeps facts,
observations and opinions apart.

A direct reply is a message whose last ref is the request, sent by a
recipient. Later thread activity is secondary context. Neither means
answered or finished. Opinions come from a classifier the caller runs
and never change a fact, an observation or a count.

A recipient's scope comes from the AMQ record (`reply_to`,
`reply_project`, and `amq thread list` per copy root). The board never
guesses a session from a bare handle.

Requests from the last 14 days are Recent; the rest are Older, or
Undated when the time is missing, unreadable or in the future. The
Requests headline counts the Inbox items, so it always equals Needs
you. The section also reports requests to agents with no direct reply
("N recent requests to agents have no direct reply observed"), which
is the agents' bookkeeping, not unfinished work.

An unclosed request older than `obligation_max_age` expires, as in
`amq thread open`, and leaves both Needs you and the overdue check.

## Check the floor

`amq-board check` reads the published snapshot, not sources. After
`amq-board sync`:

- `seat_stalled`: a seat has unread mail and shows no activity since it
  arrived.
- `seat_at_limit`: a seat is at its plan limit and owns current work.
- `account_near_cap`: a harness account's freshest cap reading shows
  90 percent or more of a cap used. A reading stays current until its
  future reset time; without a reset time, its timestamp must sit
  inside the 15-minute limit bound. The newest cap fact decides
  before the threshold: an older 95-percent reading beside a newer
  half-used one raises nothing. No mapped worker or card is needed.
  Codex reports pre-limit figures; Claude Code and pi publish nothing
  before the limit, so they give no line.
- `ready_not_started`: a seat with nothing in progress is idle or off
  and has ready work assigned, past `ready_grace` (default 15 m).
- `in_progress_not_worked`: a card has been in progress longer than
  `liveness_window` and its owner's last observed work is older. Sent
  and read mail are not work.
- `seat_waits_on_dialog`: a seat's terminal holds a prompt marker a
  person must answer. The prompt markers are the Claude Code and
  agy permission and question dialogs, the Codex permission requests,
  the pi prompts, and the coop exec Startup markers of Claude Code,
  Codex and Cursor.
- `reply_overdue`: an overdue agent reply, owner question or ruling
  is past its time; the sender reads the thread, follows up on an
  unanswered question, or takes the stated default for an unanswered
  ruling.
- `news_overdue`: a request's first-news clock passed without news
  from its owner.
- `decision_without_options`: a decision task that waits on the owner
  (human-assigned or unassigned) has no valid question that carries its
  options: the owner cannot answer it.
- `door_without_go`: a one-way-door task reached In review or Shipped
  with no answered question naming it (once per task).
- `source_failed`: an applicable source's `read_failed` is true.

Claude Code error turns (`isApiErrorMessage`, model `<synthetic>`) are
neither spend nor activity, so they cannot settle an `in_progress_not_worked`
or a `seat_stalled` finding.

Exits: 0 clean, `6` at least one floor problem, `1` stale or unusable
snapshot, `2` bad invocation. `--json` returns `amq/board-check/v1`.

### Notify floor problems

`amq-board check --notify lead,alt --as floor` sends one ordinary
status message with label `floor` for each new incident to each listed
recipient. The observer is a dedicated mailbox, never a working seat
or interactive agent: its own unread mail must not raise stalls. All
recipients are distinct and validated live before the first send.
Each recipient sees the observer's original problem text. The observer
receives no notice copy.

Delivered pairs are scoped by incident, recipient and that root's
session, under the board directory. A stale or unusable snapshot
sends `board_stale` once per recipient and retains every record; the
next fresh snapshot clears the stale record. A crash between send and
record can send one notice twice; the next run retries failed pairs.

The operator's supervisor schedules the two commands; AMQ starts
nothing:

```sh
# the OS supervisor's schedule definition runs this pair, e.g. every minute
amq-board sync && amq-board check --notify lead,alt --as floor
```

## Retro

`amq-board retro --since 14d` measures requests opened during the last
14 days, the default. Add `--json` for durations in seconds.

Columns: seat (you appears as `you`), requests opened, still open,
first reply median and longest, done median and longest, follow-up
notices fired, rework rounds. The numbers measure recorded messages,
not how well an agent worked. The owner-wait line reports how long
your own requests waited on you, blocking ones apart, and what still
waits now.

Run it every two weeks or after a bad day. The lead takes the worst
number and assigns one fix to an owner. A rule nobody needed in the
period is a candidate for removal.

## Tasks

A supported native task and an explicitly admitted AMQ outcome have a
permanent project-local task ID. Each admitted task has one card.
Native references and exact AMQ messages are evidence on the card.
Delivery copies share one logical message key: canonical base
namespace plus message ID. A title match, thread membership or
mentioned bead ID does not merge tasks or admit new work.

`amq-board catalogue` inspects current, completed, cancelled and
historical tasks together; see the curation block below for its
additional `--task ID` behavior after consolidation.

```sh
amq-board admit --message '/canonical/base#message-id' --title 'Deliver an outcome'
amq-board attach --task task-ID --message '/canonical/base#message-id'
amq-board detach --task task-ID --message '/canonical/base#message-id'
amq-board move --from-task old-ID --task new-ID --message '/canonical/base#message-id'
amq-board dismiss --message '/canonical/base#message-id'
amq-board cancel --scope task --task task-ID
amq-board reopen --scope task --task task-ID
amq-board cancel --scope action --message '/canonical/base#message-id'
amq-board reopen --scope action --message '/canonical/base#message-id'
```

Admission reuses its permanent ID on replay. `--anchor` can set an explicit
stable admission anchor. Attach adds that exact message to the named task without changing other bindings.
Detach removes only the named binding; move names both the source and destination.
Task cancellation and request/review action cancellation are separate. Source
sync cannot clear either cancellation. Reopen is an explicit scoped action.

Use `amq-board catalogue` to inspect current, completed, cancelled, and historical
tasks together. `--task ID` also resolves a copied ID after consolidation.
Sources keep their own facts; the owner chooses which alias supplies lifecycle
state when tasks are consolidated or an alias is moved.

```sh
amq-board consolidate --task kept-ID --absorb duplicate-ID --authority ALIAS --generation N
amq-board move-alias --alias ALIAS --task destination-ID --donor-authority owner --generation N
```

Read the catalogue's current generation and authority aliases before either
command. Absorbed IDs redirect to the survivor. Consolidation preserves owner
cancellation; reopening requires an explicit owner action.

## Sources and configuration

Sync reads AMQ through read-only CLI commands. Historical metadata
comes from `amq thread list --all-sessions --json`; full bodies come
from `amq thread --id THREAD --agents HANDLES --include-body --json
--root ROOT`. Missing bodies, conflicting message content and read
bounds are coverage gaps. Beads comes from `bd --readonly --sandbox
list --json --all --limit 0`; an open bead's description and notes
show in its details; every bead shows a one-sentence summary of its
description. The namespace is the canonical `database_path` returned
by `bd --readonly --sandbox info --json`, checked before and after
acquisition. The board never changes source records.

Roster, usage, GitHub and configured provider coverage are secondary
facts. Codex goals are read with `sqlite3` read-only, without writing
to the Codex home; a live WAL database needs its `-wal` and `-shm`
files. Active status records source progress, never observed
execution. Codex goal aliases combine the canonical `CODEX_HOME` and
the native goal UUID; the thread UUID is container context, never
identity. A replacement goal keeps a distinct permanent task.

Claude filesystem tasks are read from any Claude Code version; a task file
without the expected id, subject, description, status, blocks and blockedBy
fields is refused. Their identity includes canonical home, list ID and task ID. Default UUID lists need
a matching session transcript in that exact home with a project cwd. Team and
custom lists need an explicit project-local snapshot binding:

```sh
amq-board bind-claude-list --home /absolute/claude-home --list native-list
amq-board unbind-claude-list --home /absolute/claude-home --list native-list
amq-board unbind-claude-list --binding-key '["/absolute/claude-home","native-list"]'
```

Binding changes share the serialized owner path. Revocation accepts the exact
stored key even when the native home or its path alias has disappeared. Acquisition with a removed
or replaced binding cannot admit tasks at commit. Native task owners remain
separate from AMQ container attribution. The source reads filesystem task
lists and states that storageV5 is not read as its scope. A list with no task
file is no tasks. Unbound lists and unreadable or unsupported files are
incomplete coverage; only a read that cannot run (the Claude home or its
task directory unreadable, or the project worktrees unknown) degrades the
source, and a degraded source always states its reason.
A single 16 MiB acquisition byte budget covers task payloads and session scope
reads across all homes. A stopped or incomplete scope preserves prior facts.
The filesystem adapter cannot certify other backends are empty. Native file
absence retains the prior task fact; it does not complete or cancel a task.
Native acquisition does not use model inference. Optional local suggestions
are a separate owner-adopted surface.

Configuration uses `~/.amq/board.json` and `.amq/board.json`. Settings
include `sources`, `humans`, `forges`, `providers`, `liveness_window`,
`stale_after`, `ready_grace` (default `15m`), `dialog_wait` (default
`3m`), `shipped_window` (default `7d`), `obligation_max_age`
(default 14 d), `decided_window` (default 24 h), and user-only
`usage`. Sync and serve reload configuration; a refused edit keeps
the last good value. Source identity is restart-only. Usage
collection can be disabled with `{"usage":{"enabled":false}}`.

Codex plan limits use its installed app-server interface and the
existing bounded collector cache; Claude Code and pi publish no
pre-limit figures. `amq presence set` and `amq presence list` read
freshness but never write a source-pinned fact. `usage.homes` adds a
harness home for a harness that writes no record; for example
`{"usage":{"homes":{"pi":["~/other-home"]}}}`.

## The page

The live server binds 127.0.0.1 on a free port with a random token on
every route and Host checks against DNS rebinding. The page opens on
Inbox; primary views are Inbox, Flow, Floor, Cost, with Requests,
Suggestions, History and Sources under More. Every figure comes from
the published usage view. The page shows publication freshness and
each source not fully read. An unanswered copy action falls back to a
selectable command field. The live page polls `pane.json` every
15 seconds, switches the button to Update when a newer publication or
confirmed read-clock projection exists, and reloads only when Update is
clicked. Update also drops a source request in the watch's store; a failed
poll keeps the waiting update with a visible source error.

In the served Inbox, choosing an option or opening "Answer in your
own words" sends up to 4 KiB as `user` through a per-start token. The
server checks the obligation and runs `amq reply` in the owner
mailbox. Concurrent board submissions serialize across tabs and
servers on the same project; an ordinary CLI answer between the
final check and send can produce a duplicate. Two concurrent legacy
publications that interrupt one sync commit leave the failing command
printing `another writer published during this commit; run the command
again`; no publication is lost.

Text and HTML withhold request bodies; `--json` and the served
`model.json` carry the full published model, including request bodies.
Inspect the original thread when you need the text of a reply
referenced by key.

`~/.amq/board/serve.json` (mode 0600) lets local clients find the
view; shutdown removes its own record. The optional Claude Code panel
reads `amq/board-pane/v1` from `pane.json` or `--pane-json`; both
transports cap at 4 MiB. The panel starts no acquisition, no
initialization and no worker. Run `amq-board sync --watch` separately
for updates.

## Serve and login service

`amq-board serve` follows `pane.json` on its existing polls. The page
has one STALE banner; an old loaded page stays old between polls. No
poll reads a source or retries a failed provider.

`sync --watch` reacts to queue directories and explicit refresh requests. Its
worker acquires sources serially, combines ordinary bursts with five-second
debounce, and spaces event-driven passes at least 60 seconds apart.
New-seat/root discovery bypasses debounce and rebuilds the watch set. A new
publication directory is inspected by its parent watch. A queue with no sessions
is not watched (tracked in bead `je0a`). Overflow or a lost
watch is logged and uses a sixty-second convergence fallback; it is never
treated as proof that nothing changed. A slow complete acquisition runs after
ten quiet minutes. An open page never requests a pass: sources with no local
event can appear up to ten minutes older until its Refresh control is used.
With notifications enabled, minute-timer floor checks
project held state only: they do not read sources or make the evidence newer.
A failed pass prints once and the loop continues.

Reads never fork a source pass. An explicit update or a command read whose
confirmation is older than a minute writes `refresh-requests/refresh.json` in the existing board store. The watch's
added directory watch reacts to it while the root is reachable. This request
file is evidence-free and does not change the viability contract. A fatal
read-only error on a command still exits nonzero; an HTTP refresh returns
asynchronously. The page meanwhile probes the written generation and renders
the current view. The panel retains its existing `pane.json` polls and runs
no acquisition, initialization or worker.

### Login service

After initializing the board with `amq-board sync --init`, run the following
from the project directory to react to directory events and send floor notices.

```sh
amq-board service install --session review --notify lead,alt --as floor
amq-board service status --json
amq-board service uninstall
```

Omit both notice flags to publish without sending notices. Install starts
`amq-board sync --watch` and configures it to start at login. If macOS has no
GUI login session, the service starts at the next login. Each canonical board store has one service, named by the first eight hex digits
of its path's SHA-256 digest; reinstalling from another directory using the
same store replaces the service and updates its working directory.
Install resolves the login route without the shell's AMQ pins, prints the
session and project, and checks every notice handle against that session's
roster. Select a named session with `--session NAME`. An invalid name exits 2
and a missing session exits 3. Install looks up `amq` on the service PATH.

- On macOS the agent is `~/Library/LaunchAgents/io.github.avivsinai.amq-board.HASH.plist`.
  The installed `BASE_ROOT/extensions/board/watch.log` receives startup errors
  and watch output, with one rotated copy. Each file holds at most 1 MiB.
- On Linux the unit is `$XDG_CONFIG_HOME/systemd/user/amq-board-HASH.service`.
  The default configuration directory is `~/.config`. Read the log with
  `journalctl --user -u amq-board-HASH.service`.

Status reports whether the installed unit is current, stale or missing,
whether it is running, its executable and version, and its notice recipients
and observer. Status and uninstall work after the board store is removed.
After pointing a project at another store, run `amq-board service install` again.
Uninstall before moving a project. On macOS uninstall also removes the watch
log, rotated copy and lock. A refused stop leaves the unit in place for a retry.

After upgrading the binary, rerun the install command with the desired notice
flags to restart the service on the new version.

## Publication and recovery

The board resolves `base_root` and `base_root_id` through `amq env --json` and
binds that identity for the process lifetime. Sessions with the same canonical
base share `<base>/extensions/board/`. The extension contains a versioned JSON
snapshot with its journal, a recovery copy, immutable hash-addressed evidence,
and a writer lock.
The persistent host identity lives at `~/.amq/board-host-id` and is shared across
projects. A host mismatch requires recovery. Back up the whole extension and
keep it on one host's local filesystem.

Initialization is explicit. An existing directory, missing initialized state,
invalid identity, or interrupted publication requires recovery. The board never
allocates replacement IDs from a cache miss or automatically restores a backup.
Restore a known complete extension only after reconciling acknowledged owner
corrections; an older backup can lack cancellations.

Source acquisition runs outside the lock. The watch compares each complete
source read against the published facts. If they are equal, only the atomic
`freshness.json` stamp advances: it is mode `0600` and contains
`{"generation":N,"at":"RFC3339"}`, naming the confirmed generation and pass
time. Unchanged requests, beads files and stopped-goal journals are read on
each pass but are not published again. Read views use the stamp to confirm viability and advance a request's
Recent/Older age and the floor's deadline clock. `published_at` and
`observed_at` retain the last complete read's real clock; JSON model/pane
`confirmed_at` names the later generation-matching confirmation. Unread and
presence ages still count forward from their last actual AMQ measurement,
rather than being reset by a completed-pass stamp. The stamp covers all read
surfaces, served answers and retro, but does not invent a mechanical timestamp.
A missing or mismatched stamp leaves the publication time visible as stale.
Source read failures retain the last successful observation. Configured stops
and near-limit usage accounts still revalidate their live state. A changed
fact or cross-writer publication performs the normal publication path.

Publication reloads the latest state under the interprocess lock and retains
owner corrections. Evidence is written and synchronized before the snapshot
references it. The snapshot is synchronized, renamed, and its directory
synchronized. Readers never acquire the writer lock. An abandoned publication marker
after lock acquisition requires recovery. An uncertain publication stops writes.
Each publication appends its changes to `journal.jsonl` beside the snapshot, so
a refresh writes what changed, not the whole history. When the journal reaches
a quarter of the snapshot, the next publication writes a new snapshot: the
old snapshot and its journal are kept as `snapshot.backup.json` and
`snapshot.backup.journal.jsonl`, which together are the last generation before
the new snapshot, and `journal.jsonl` is removed once the new snapshot is
durable. Readers replay the journal over the snapshot; a journal that does not
continue the snapshot's generation one by one requires recovery.

An interrupted publication leaves `write-pending`, and its text says which
step was interrupted:

- `journal append pending`: the last journal line can lack a newline. Its
  generation was never published: remove that partial line, then
  `write-pending`.
- `new base pending: generation N`: if `snapshot.json` has generation N, the
  new snapshot is published: remove `journal.jsonl` if it is still there, then
  `write-pending`. Otherwise the old snapshot and `journal.jsonl` are still the
  published state: remove only `write-pending`.
- `durability uncertain`: the publication is written, but its directory sync
  failed. Once the disk is healthy, remove `write-pending`.

To restore the recovery copy, copy `snapshot.backup.json` to `snapshot.json`
and `snapshot.backup.journal.jsonl` to `journal.jsonl` (or remove
`journal.jsonl` when there is no backup journal).

The snapshot bound is 64 MiB, including 1 MiB reserved for coverage-only
publication; the evidence bound is 256 MiB. A publication past the snapshot
bound first prunes the oldest history that no task, suggestion, or withdrawal
holds, down to three quarters of the bound, and does not acquire those
messages again. Pruned ids are kept for 30 days after their messages'
creation; a message older than that which appears for the first time after a
prune is not acquired. A pruned message's dismissal, action cancellation, and request
labels go with it; tasks, their attachments, and task-level corrections stay.
Each new snapshot removes every evidence file that neither it, the recovery
copy, nor a pending retirement names, so pruned and abandoned evidence does not
count against the evidence bound. A refresh that would pass the evidence bound first publishes a new snapshot,
which removes the evidence nothing names, and measures again. Only named
evidence still past the bound prunes the oldest unheld history, by the bytes
over it, and publishes incomplete source coverage; the pruned evidence goes
at a later publication, and ingestion resumes. Evidence staged by a refresh
and removed by a new snapshot before that refresh publishes is staged once
more. If the snapshot is still at its bound, or nothing is left
to prune, ingestion stops and publishes incomplete source coverage;
identities and corrections are not evicted.

## Withdrawals

To adopt recorded withdrawals, run `amq-board adopt --file withdrawals.json`.
Both messages must already be in the published history. The command is the
local operator's authorization; a source handle or message body does not grant
authority. The full batch commits together.

```json
{"withdrawals":[{"message_key":"/root#request-id","withdrawal_key":"/root#withdrawal-id"}]}
```

## Local suggestions

Suggestions are optional interpretations of exact quoted message spans. They
remain outside task and work counts until the owner adopts them. Their accuracy
on AMQ work has not been measured. Unsupported matches stay unmatched;
bounded retrieval does not establish that an outcome is new.
Replies, status updates, and answered requests can supply attachment evidence;
they do not establish current work or qualify for a new task.

Each pass handles one whole message with at most eight quoted units. Episode
context contains whole exact referenced messages and direct replies, with a
bound of eight messages and 16 KiB. Excess required context is refused, not
clipped. Omitted shared-thread context is stated and prevents a new-task
suggestion. The worker skips unchanged attempts and advances through pending
messages; `--message KEY` selects an exact message for a manual pass.

```sh
amq-board suggest --endpoint http://127.0.0.1:11434 --model qwen3.5:4b --digest FULL_DIGEST
amq-board suggestions
amq-board adopt-suggestion --suggestion ID --choice SELECTED_ID --generation N
amq-board ignore-suggestion --suggestion ID --generation N
```

Supply the full model digest from your local installation. The endpoint must
be literal loopback HTTP. The client checks the pinned Ollama version, model
digest, and disabled-cloud status; it does not start a server or download a
model. A failed check leaves tasks unchanged.

Text, JSON, and web views show the selected interpretations, source quotes,
and owner commands. Adoption requires the current generation and every
published selected choice ID; repeat `--choice` for multiple selections. A
new task also requires `--confirm-independent` after the owner reviews existing
and historical candidates. It is marked inferred/requested, never running.
Adoption applies to the quoted span, so other evidence in the message remains
separate. Ignoring a suggestion preserves the source message.

For sync-time processing, explicitly run `amq-board sync --suggestions` and
set `suggestions.endpoint`, `suggestions.model`, and `suggestions.digest` in
the user configuration `~/.amq/board.json`. Provider settings are user-only and
reload with the existing configuration. Ordinary sync does not run inference.

### Classification on demand

```sh
amq-board classify --classifier MODEL/requests-v1 --next 8 --json > batch.json
amq-board classify --file labels.json
```

Export is read-only. It lists up to `--next` Recent requests without a label
from that classifier for their current evidence digest, newest first. Each
candidate carries whole messages, never clipped: the request, its direct
parent, direct replies, later thread messages, then other referrers, up to
eight messages and 16 KiB, with the count of omitted evidence messages. A
request larger than 16 KiB alone is `unclassifiable` and takes `unclear`.

The evidence digest covers the request, its direct parent, its referrers,
same-thread messages not recorded earlier, the scoped identities, bound
tasks (ID, binding, recorded state, cancellation), owner disposition, the
resolved sender scope of every evidence message, and the structured history
coverage (complete, and the count of omitted records; never its wording),
including messages left out of the slice. Each successful import drops stored
labels whose message is gone and earlier labels of the messages it labels;
other labels stay. An import that adds and drops nothing publishes nothing. New evidence makes the request current for
classification again; the earlier label stays stored but is no longer shown.

The label file has schema `amq/board-request-labels/v1`, the export's
`project_id` and `classifier`, and `labels` entries with `message_key`,
`evidence_digest`, `value` (`done`, `open`, `superseded`, `not_an_ask`, or
`unclear`), and an optional `quote` of `message_key`, `field` (`body` or
`subject`), and `text`. Every value except `unclear` needs an exact quote from
a message in the candidate's slice; the check proves where the text came
from, not that the judgment is right. Import validates the whole file under
the writer lock and publishes it as one snapshot update in
`request_labels`, keyed by the SHA-256 of `[message_key, evidence_digest,
classifier]`. An identical label is accepted again; a different value for
the same key is refused, so a revised classifier uses a revised name. The
board runs no model and schedules nothing; the `amq-board` skill describes
the classification loop for a harness model.
