# amq-board

`amq-board` shows published tasks for one AMQ project. It reads sources through
an explicit sync command. A view refresh only reads the published snapshot.

## Quick start

```sh
amq-board sync --init              # first initialization and acquisition
amq-board sync --watch             # acquire and publish once per minute
amq-board                         # text
amq-board --json                  # complete model, schema amq/board/v3
amq-board --pane-json             # bounded native pane, amq/board-pane/v1
amq-board --html --out board.html  # one self-contained page
amq-board serve                   # live view on 127.0.0.1
amq-board check                    # one line per floor problem (exit 6 when any)
amq-board check --notify lead,alt --as floor  # send new incidents once per recipient
amq-board retro [--since DUR] [--json]  # request history per seat
amq-board classify --classifier NAME --next 8 --json  # export requests to label
amq-board classify --file labels.json                 # import labels
```

## Views

Use `--view NAME` or `--task ID` to read one part of the publication. Both
accept `--json` and otherwise print text. Selectors are exclusive with each
other, `--pane-json` and `--html`. Each JSON answer includes the publication
time, freshness and project context of the full model.

| Selector | Answer |
| --- | --- |
| `amq-board` | First look at what needs the owner, fleet problems and seats, Flow stage counts and up to five additional Blocked, In review and Ready cards each, list-price cost, and sources that hide work. |
| `--json` | All fields, including Suggestions, Historical tasks and the full Roster. |
| `--view inbox` | Items that wait on the owner. |
| `--view flow` | Every stage of current work, including the former Needs you, Marked in progress, Blocked, Backlog and Requested columns. Shipped shows the newest twelve and counts the rest. |
| `--view floor` | Seats, their observed state, and dormant mailbox counts. |
| `--view cost` | Account limits and fleet, model and seat usage at list prices. |
| `--view requests` | Counts and coverage, with up to five recent requests per addressee. Unreplied requests come first, then newer requests. JSON rows include the message ID, subject, sender, recipients and dates. |
| `--view sources` | Source status, observation times and coverage. |
| `--view next` | Ranked actions and the cards they name. |
| `--task ID` | The full card from current work, history, or the forge. Exact card IDs take precedence over aliases, then references. Use a bead ID, a full forge reference, or a pull request or issue number (`#1664` or `1664`). An ambiguous selector exits 2 and lists the matching card IDs. A consolidated ID reports its destination and appears in JSON as `redirected_from`. A missing task exits 3. |

The default view fits each row to the terminal width. It prints whole rows
when redirected or piped. Use `--view inbox` or `--task ID` for full details
and copyable commands.

Views keep old publications readable as history. A publication past
`liveness_window` or with no publication time starts text and HTML with the
STALE sentence `Every number below is from then.` The specific publication age
follows it when known. `--json` and `--pane-json` always include a boolean
`stale` and `published_age_seconds`. A view reads no source and performs no
refresh.

`amq-board serve` follows `pane.json` on its existing polls. The page has one
STALE banner. Its local clock marks the current publication old after
`liveness_window`, including between polls. An old loaded page still becomes
old if the bound is shorter than its refresh interval. Reception of an
explicitly stale or over-age publication shows the banner; a fresh observed
publication hides it. No poll reads a source or retries a failed provider.

`retro` refuses old input and exits 1, like `check`: sync before acting.
`check`'s `source_failed` kind means the applicable source's `read_failed` fact
is true: the source supplied no current list for a read it attempted. Retained
cards do not turn that failure into success. Healthy partial, capacity-limited,
unavailable and disabled sources are not source failures; a source's coverage
names those other limits. Machine-readable source coverage includes
`read_failed` where applicable. A `source_failed` problem carries the source
under `source`, not `session`, so that source name is also its incident
identity. Floor-problem text still uses the source's existing coverage gap.

`amq presence list` prints every stored note with its age, or `(age unknown)`
for a missing or invalid `note_at`. A note older than `liveness_window` still
prints here; only the board Floor hides it. `note_at` changes when the note
text changes, not on a liveness Touch.

The installed `amq` must support `amq thread list --all-sessions --json`.
An unavailable command is reported as incomplete history. The board does not
scan mailboxes itself or fall back to a different source.

## Operations

### Check the floor

`amq-board check` reads the published snapshot, not sources. After `amq-board sync`:

- `seat_stalled`: a seat has unread mail and shows no activity since it arrived.
- `seat_at_limit`: a seat is at its plan limit and owns current work.
- `account_near_cap`: a harness account's freshest cap reading shows 90 percent or more of a cap used. A reading stays current until its future reset time; without one, its timestamp must be within the 15-minute limit bound. It needs no mapped worker and no card. Codex reports the pre-limit figures; Claude Code and pi report nothing before the limit, so they give no line.
- `ready_not_started`: a seat with nothing in progress is idle or off and has ready work assigned.
- `in_progress_not_worked`: a card is in progress longer than the liveness window, and its owner's last observed work (a usage record, or presence when no wake is live) is older than that window. Sent and read mail do not count as work. A seat with no observed work is not listed.
- `seat_waits_on_dialog`: a seat's terminal holds a prompt marker a person
  must answer at that terminal. An open prompt (or an unconfirmed marker past
  `dialog_wait`) reads this way; an unconfirmed marker is a may and says so.
  The prompt markers are the Claude Code permission and question dialogs,
  the Codex permission requests, the pi prompts, the agy permission and
  auth screens, and the coop exec Startup markers of Claude Code, Codex and
  Cursor (the trust, update or hook-review screens before the first turn).
- `reply_overdue` covers overdue agent replies, owner questions and owner rulings. The sender reads the thread, follows up on an unanswered question, and takes the stated default for an unanswered ruling. Owner todos and review requests stay under Needs you.

An unclosed request older than `obligation_max_age` (14 days by default) expires, as in `amq thread open`. It leaves Needs you and the overdue check. Set `obligation_max_age` to `0` to disable expiry.

`news_overdue` means a request's first-news clock passed without news from its owner. A news-only obligation stays in the projection even without a completion deadline. A message with references is news about only those requests; a message without references can be news for each open request in its thread.

### Notify floor problems

`amq-board check --notify lead,alt --as floor` sends one ordinary status message with label `floor` for each new incident to each listed recipient. Create `floor` as a mailbox in the board's session. If the board uses the base queue directly rather than a session, name a complete declared base-root mailbox and complete declared base-root recipients instead. The sender is this dedicated observer, never a working seat or interactive agent. Every sender and recipient resolves in the live route at the board's session root or base root before the first send. A sender equal to a recipient is an error. This is an explicit broadcast to all listed recipients, not one alternate receiving only after another fails. Each send has the observed problem as its text, so both recipients see what the observer saw. The sender receives no notice copy.

The delivered set is under the board directory, scoped by incident, recipient and that recipient root's session name (empty for the base queue). One lock covers reading, evaluation, sends and pruning. Each incident/recipient/session pair is recorded after its send succeeds. The operator's supervisor schedules the two commands; AMQ starts nothing:

```sh

# the OS supervisor's schedule definition runs this pair, e.g. every minute
amq-board sync && amq-board check --notify lead,alt --as floor
```

A stale or unusable existing board snapshot sends `board_stale` once for each recipient and retains all current incident records; any read or decode error exits 1, even if a partially decoded value looks fresh. With no board store, the command sends nothing, creates no file under the board store and returns the same no-board error. This leaves the next `amq-board sync --init` able to initialize that store. Incidents in another session are independent. It does not deduplicate a stale record against seat/request incidents. An incident's identity ignores prose, age and the limit's example card. A fresh snapshot with no such incident clears its record; a later recurrence sends again. An unread floor notice remains unread mail and can make a seat that reads nothing look stalled once; it does not create new card or request incidents. A crash between a send and its durable record can send that one notice twice immediately after retry. A failed send returns 1 after every other notice was tried; the next run retries the missing pairs. Without `--notify`, exits are 0 for a clean floor, 6 for floor problems, 1 for an unusable board and 2 for a bad invocation. A notification failure returns 1; `--json` keeps the documented successful report schema and no stdout report is emitted for an unusable snapshot.

The in-progress inactivity rule requires an observed activity time. Other rules
use their own evidence, including unread mail, ready assignments and observed
account limits.

Exit `0` when no floor problem exists, `6` when at least one exists, and `1` when the snapshot cannot decide (including stale or missing data). `--json` emits the same rows in `amq/board-check/v1`. With `--notify --as`, exit 1 also means an identity, snapshot or delivery error; the report keeps a valid snapshot's existing output before the final exit code is selected.

```sh
amq-board check
amq-board check --json
```

### Retro

`amq-board retro --since 14d` measures requests opened during the last 14 days, the default period. Add `--json` for durations in seconds. The numbers measure recorded messages and cannot tell you how well an agent worked. The owner-wait line reports how long your own requests waited on you in the period, blocking ones apart, and what still waits now.

- **Seat** identifies the recipient by session and handle. Your seat appears as `you`.
- **Requests** counts one request for each recipient of a question, review request, or todo that opens an obligation.
- **Open** counts requests still open under the rules of `amq thread open`.
- **First reply** gives the median and longest time from opening to the recipient's first reply in the conversation.
- **Done** gives the median and longest time from opening to the message that closed the request.
- **Follow-ups** counts follow-up notices that fired for the request.
- **Rework rounds** gives the total requester replies and the largest count on one request, excluding follow-up notices and the closing message.

## Tasks

A supported native task and an explicitly admitted AMQ outcome have a permanent
project-local task ID. Each admitted task has one card. Native references and
exact AMQ messages are evidence on that card. Delivery copies share one logical
message key: canonical base namespace plus message ID. Root, session, and mailbox
observations remain separate facts. A title match, thread membership,
or mentioned bead ID does not merge tasks or admit new work.

Recorded `in_progress` is tracker progress. The board does not treat assignment,
a live notifier, or a recent session as proof that a task is running. Source
disappearance keeps the last task state in History, outside current work counts
and Next; it never completes a task.

Copy commands in the page run only when the user runs them in a terminal.
Source/context commands can appear on a card; owner corrections remain
explicitly labelled in Details and do not make a task a Next action.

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

## Requests

Every recorded `question`, `review_request`, and `todo` in AMQ history is a
request, outside task and work counts. The board keeps three things apart:

- The message is a fact.
- Observations are derived for each view and never stored. A direct reply is
  a message whose last ref is the request, sent by a recipient; its thread and
  time do not matter. Later activity is a message in the same thread, with a
  strictly later recorded time, sent by a recipient. Neither means answered
  or finished.
- Opinions are labels from a classifier the caller runs. Each label names its
  classifier and the evidence digest it judged, and never changes a fact, an
  observation, or a count.

A party's scope comes from what AMQ records: `reply_to` (handle@session) and
`reply_project` on routed sends, and, for each root that holds a copy, the
agents that `amq thread list` reports for that thread in that root. A handle
is scoped to the one copy root whose agents name it; for a routed message the
sender's session is never the recipient's. When no root or several roots
name the handle, or the recipient is in another project, the scope is
unknown and the recipient is not assessed: a copy location alone is never
proof, and a copy without recorded agents names no handle. The board never guesses a session from a bare
handle.

Requests from the last 14 days, by recorded message time, are Recent; the
rest are Older, or Undated when the time is missing, unreadable, or in the
future. Age never completes a request. Recent requests are grouped by scoped
addressee, with requests that have no direct reply first. The Requests
headline counts the Inbox items (see Inbox), so it always equals Needs you.
The Requests section states the requests to agents in one sentence, "N
recent requests to agents have no direct reply observed", and calls it the
agents' bookkeeping: agents often answer with a new message instead of a
reply. A request addressed to the owner handle `user` never counts there; any
other request counts once when any scoped recipient sent no direct reply; later
thread activity is a secondary observation on the row. In a `p2p/` thread
every message between the pair shares the thread, so later activity there is
weak evidence. Requests with an unknown recipient scope are listed and
counted separately in the Requests section, which also states incomplete
history coverage. Neither count is a count of unfinished work.

Owner dismissal and action cancellation remove a request from the view. An
attachment or an adopted suggestion binds a task to the request; the request
stays listed and shows the task's recorded state as separate context. A
request that names a current card's bead ID appears on that card as related
context; this never attaches, admits, or moves work.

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

## Inbox

The Inbox is what waits on the owner, by one rule:

1. an open obligation owed by the owner handle `user`: a question, review
   request, or todo addressed to `user` that no closer closed, by the rule of
   `amq thread open`, opened within `obligation_max_age` (14 days by default);
2. a card under Needs you: a bead of type `decision` that is open, or in
   progress with a human assignee, or work whose blocker or blocked state
   needs a human;
3. a seat whose terminal holds a prompt marker past `dialog_wait`: an open
   prompt blocks; an unconfirmed marker reads "may still wait" and does not
   block, and leaves the Inbox at the same age at which an unanswered
   request expires.

Nothing else is an item. Needs you in the text header, the
Flow strip, the pane's `waiting_total`, and the Requests headline count these
items. On the page, the Requests headline links to the Inbox view, and each
tile of the Flow view's Needs you strip links to its item there. Items are
listed blocking first, then
oldest first. A question whose header carries a valid `context.decision`
shows its options with pros and cons, the recommended option, whether it
blocks, what happens if the answer comes later, and one copy command per
option that answers with the option label as the body; the free-text answer
and the acknowledgement follow. A decision that breaks the `send` rule shows
as a plain question. A request with no answer command says why (for
example, the requester’s project is missing from the configured peers); a reply-by time in the past is marked overdue. A bead shows
its `bd show` command. After the items, the owner's unread mail is one line
per session with its count, oldest age, and the `amq drain` command whose
`--limit` covers that count; mail is never an item.

The first section of the text view is `== Inbox ==`; it shows at most 25
items; `--json` carries every item under `inbox` (`items`, `mail`).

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
`freshness.json` stamp advances: it names the confirmed generation and pass
time. Unchanged requests, beads files and stopped-goal journals are read on
each pass but are not published again. Read views apply that stamp to
successful facts and advance a request's Recent/Older age with the read clock.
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

## Sources and configuration

Sync reads AMQ through read-only CLI commands. Historical metadata comes from
`amq thread list --all-sessions --json`; full bodies come from the existing
`amq thread --id THREAD --agents HANDLES --include-body --json --root ROOT`.
Missing bodies, conflicting message content, and read bounds are coverage gaps.
Beads comes from `bd --readonly --sandbox list --json --all --limit 0`; an
open bead's description and notes show in its details; every bead shows a
one-sentence summary of its description.
Its namespace is the canonical `database_path` returned by `bd --readonly
--sandbox info --json`, checked before and after acquisition.
Closed task identities remain known. The board never changes source records.

Roster, usage, GitHub, and configured provider coverage remain secondary facts.
Codex goals are read with `sqlite3` read-only, without writing to the Codex
home. A live WAL database needs its `-wal` and `-shm` files. When Codex has
checkpointed and removed `-wal`, the main file holds every commit and is read
immutable, which creates no sidecar; if the main file changes during that
read, the source degrades and the next sync reads again. Codex goal aliases
use canonical `CODEX_HOME` plus the native goal UUID; the thread UUID is
container context. A replacement goal keeps a distinct permanent
task. Explicit AMQ bindings can attribute a container; cwd alone does not name
an owner. Active status records source progress, never observed execution.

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

Configuration uses `~/.amq/board.json` and `.amq/board.json`. Settings include
`sources`, `humans`, `forges`, `providers`, `liveness_window`, `stale_after`,
`ready_grace` (default `15m`), `dialog_wait` (default `3m`: how long a prompt marker waits before the
blocking Inbox row and the floor problem appear),
`shipped_window` (default `7d`), `obligation_max_age`, and user-only `usage`. Sync and serve reload configuration;
a refused edit keeps the last good value. Source identity is restart-only.
Usage collection can be disabled with `{"usage":{"enabled":false}}`. Enabled
usage reads numeric harness usage facts; Codex plan limits use its installed
app-server interface and the existing bounded collector cache.

Each counted response keeps its model (Claude `message.model`, the Codex
`turn_context` model before the token count, pi `message.model`; a record
with none is `unknown model`). A Codex token count read before the first
`turn_context` of the part of a rollout the reader reads has no model, so it
counts as `unknown model` with no price. Cost is the list-price equivalent in
US dollars: each token class times that model's list price per million
tokens. It is a list-price equivalent for comparison: a subscription is not
billed this way. Fast-mode, batch and regional (data residency) multipliers
are not applied. Prompt-length tiers and the recorded cache-write split are
applied: a request whose prompt is over an entry's `over_prompt_tokens` is
priced whole at its `over` rates (a Codex request's prompt is its
`last_token_usage` input), and cache writes Claude Code records as 1-hour
writes are priced at `cache_write_1h`, the rest at `cache_write`. A cost pi
recorded keeps its own kind. The shipped price table
(`internal/board/usage/prices.json`) holds only prices read from the
vendors' pricing pages, each with its source and date; an entry's `match` is
a model id or id prefix, and the longest match wins. Add or replace entries
with `{"usage":{"prices":{"models":[{"match":"<id>","input":0,"cache_read":0,"cache_write":0,"output":0}]}}}`
in `~/.amq/board.json`. Every class except `cache_write_1h` (default
`cache_write`) needs a price from 0 to 1,000,000; a refused entry, or a later
entry with a match already listed, is a warning and is ignored. Tokens of a
model with no price are never priced at zero: a figure that leaves them out
says so (`unpriced_tokens` in `--json`). `--json` carries `models` per account
and `fleet_models`, each with the 5 h and 7 d rows, largest 7 d cost first,
and `prices_as_of`. Money is printed in the text view's `cost` block, after
`limits` (the fleet per window, the five largest models and seats over 7 d,
and the other sessions; a model id spent under more than one harness names
the harness), and as a seat's 5 h cost on its roster line. A plan window that is at least half
used and used faster than its clock reads, for example, `5 h 62% used at 40%
of the window: on pace to reach the limit before it resets`.

## Views

Text, JSON, static HTML, and the live page use the same pure task projection.

The page's primary destinations are Inbox, Flow, Floor, and Cost; Requests,
Suggestions, History, and Sources are under More. Inbox lists each owner item
with its options, the recommended one first, and a copy button per answer
command, then the owner's unread mail per session; the Inbox tab shows the
item count. Cost shows the list-price sentence, a table per model and a table
per seat over 7 d with each row's share, and each account's limit sentences.
Every figure comes from the published usage view in the text view's words; a
share is the row's part of its table's priced total.

The page opens on Inbox. Flow is a page view and a text section. It puts every
current card in one stage, first match wins: In review (a linked pull request
is open and not a draft), Blocked (the tracker records a blocker), In progress
(the tracker says started, or the only open pull request is a draft), Shipped
(done or merged within `shipped_window`, with a recorded close time), Ready
(assigned, not started), and Backlog (everything else that is current). A
bead's close time is its `closed_at`; Codex goals and Claude tasks record no
close time, so their finished work stays in History. Shipped lists the 12
newest cards and counts the rest. Flow cards also include the open GitHub pull
requests and issues of the published snapshot. A forge item joins a task card
only when the task's bead records it as the same work (`external_ref gh-N`); a
pull request that only names a bead stays its own card and shows the name.
Forge cards are never tasks: they have no task ID, cannot take attachments,
and stay outside task counts. Needs you (a structured field waits on you) is a
flag on the card, not a stage; the strip above the board lists the cards that
need you, the unread messages for you, and the requests to you that have no
direct reply; on the page each tile links to its item in the Inbox view. A pull request card shows its checks as CI green, CI red,
CI running, or no CI. `--json` carries `flow` (stage, title, card IDs,
omitted count) and `forge_cards`; each card carries `stage`, `stage_since`,
`flags`, and `ci`. Pane task rows carry `stage`. Next leaves the page; the
Inbox holds what waits on the owner and Blocked is a Flow stage.

Floor is a page view and a `== Floor ==` text section with one station per
agent seat of the AMQ roster. A seat is shown when its wake is live, it shows
activity inside `liveness_window`, it has unread mail newer than
`stale_after`, or a current card names it; the other mailboxes fold into one
dormant count per session, and so does a mailbox whose fresh mail arrived after
more than `stale_after` without activity. The state is the first that matches:
Limit reached (the account reports a reached limit whose reset is ahead, and
neither the seat nor any session of that account was active after the limit
was read: a limit is account-wide),
Unknown (the inbox was not counted, or mail waits and no activity was
observed), Off (no wake is live and no fact of any kind — a usage record,
sent or read mail, or a fixed start time — is inside `liveness_window`; the
reason names the newest fact it saw and its age), Not measured (the board has
no usage record for the seat, and the reason names why from evidence: the
usage read is off or failed, the read ran and proved itself but no session in
the read homes carries the seat's id — with the `usage.homes.<provider>`
folder to add when one is known — or the harness has no usage reader; a seat
whose only fact is that it was started reads "Started N min ago, no work seen
yet."), Quiet (the seat is measured, and its newest usage record is older
than `liveness_window`), Working (measured activity inside `liveness_window`:
a usage record, or fresh mail when the seat's work is measured), and Stalled
(mail older than `liveness_window` waits and the last activity is older than
that mail; unread ages date from the AMQ read). The first matching state wins: Limit, then Stalled, then
Working, then Unknown, then Off, then Not measured, then Quiet. A seat's
fixed start time comes from its identity record, so a seat started 2 minutes
ago with 5-hour-old usage and no wake reads Quiet, not Off. Activity is the newest
of the seat's last sent message and its last read of mail (both from
`amq doctor --ops`, the same for every harness), the worker's newest usage
record, and presence last seen when no wake is live: a live wake refreshes
presence itself, so it proves only the wake. The last sent message is dated
by its id; the last read of mail is the seat's newest drained or dlq receipt,
which every consumer writes when it moves mail out of `inbox/new`. The plate
names the fact it used: sent, read mail, usage, or presence. A harness AMQ
does not know prints no harness label. The board cannot see processes and never says a
worker is running or has stopped. A seat lists the current cards that name
it, In progress first, then In review, Ready, and Blocked; a card that names a
handle without a session is listed under each seat of that handle with
"handle in N sessions". The Floor ages a presence note from its own `note_at`, not wake activity. It prints the age, removes the note at the liveness bound, and reports `age unknown` if the original record has no timestamp. `amq presence list` preserves the old note and labels the same age.

The agent's presence note (Says) and free-text status
are quoted, never treated as facts, and each shows its age; either is hidden
once older than the freshness window, and a status with no recorded age stays
hidden. `ready_not_started` is raised only when the seat's work is measured
and the card has been ready with the seat past `ready_grace` (default 15m)
with no usage, sent mail or read receipt in that time; a seat whose work is
not measured never raises it, and its unread-mail stall stands on its own.
The handle `amq-board sync --watch --as` sends floor notices from is not a
seat: its own sent mail is alarm traffic. A limit read before later activity shows
as "limit reported N ago; active since" (or "the account was active since");
a limit with no reset time shows when it was read. Claude Code error turns
(`isApiErrorMessage`, model `<synthetic>`) are not spend or activity. `--json` carries `stations` and
`dormant_mailboxes`; harness, note, notifier mode and reason, and doorbell
parked come from `amq who --json` and `amq doctor --ops --json` at sync.
Roster agents carry their usage and reached account limit in every view. Each
seat also shows the context of its latest response as its own line, under the
spend line in the text view (six spaces, like the usage line) and as its own
paragraph after the spend line in the HTML Usage details — for example
`context 887.8K at 1h ago · cache reads 96.5% of 5 h`: the prompt size of the
newest counted
response of the worker's mapped sessions (input + cache reads + cache writes,
`last_context_tokens` in `--json`) with its age, and the 5 h window's
cache-read share (`cache_read / (fresh + cache_read)`, truncated to one
decimal, never rounded) when the window holds
cache reads. pi records no cache reads, so a pi seat shows no share. It is a
measured fact, not advice: no threshold, no forecast. A pi
seat joins through its live bridge's `session_id`, so its spend and last
activity attach to the seat. A seat's record that names its session file is
read with no setting; `usage.homes` is the way for a harness that writes no
such record. To read a pi home outside `~/.pi`, add
`{"usage":{"homes":{"pi":["~/other-home"]}}}` to `~/.amq/board.json`.
A request that names a current card's bead ID appears on that card as
related context, with a count and the newest request's thread command. Text
shows the newest 5 requests per addressee on one line each and the 25 most
recently updated historical tasks, with counts. Per addressee, the page's
Requests view shows 5 full rows, then a closed disclosure with the next 20,
then one muted line naming `amq-board --json` for the rest; search matches
rows inside the disclosure and opens it. The Include older than 14 days
checkbox shows the older group, which lists the newest 200 and counts the
rest. An opinion's quote names its sender and age. The text and HTML views
withhold bodies. `--json` and `model.json` include the published request
records and their bodies. Inspect the original thread when you need the text
of a reply referenced by key.

Static HTML is self-contained and escapes source content. The live server binds
127.0.0.1 on a free port. Its random token protects every route; Host checks
protect against DNS rebinding. In the served Inbox, choose an option or open
**Answer in your own words** to send up to 4 KiB as `user`. The server requires
the exact local Origin and a separate per-start token embedded in the live
page. It checks the fresh published question and its open AMQ obligation,
then runs the installed `amq reply` in the owner mailbox with the answer on
stdin. The copy command in Details and static exports selects the owner mailbox
in a subshell and passes the answer to `amq reply` on stdin, preserving the
calling shell’s session pin. A delivery
confirmation identifies the asker and reply. If delivery is unconfirmed,
check the original thread before trying again.

Concurrent board submissions serialize across tabs and servers for the same
project; an ordinary CLI answer between the final check and send can produce
a duplicate. After an AMQ upgrade, restart the board to enable answers with
the new binary.

After two concurrent legacy publications interrupt one sync commit, it returns `another writer published during this commit; run the command again`; no publication is lost.

The live page reloads the snapshot once per minute or when Refresh is pressed.
It shows publication freshness and source coverage. Every view names the
sources not fully read in one plain line (read failed, unavailable, or
partly read). The line names an owner step the board detects (bind an
unbound Claude task list, install `sqlite3`). It says there is nothing for
the owner to do only when every source read ran and none of its gaps is an
owner step; otherwise it points to Sources, which gives each reason. A failed reload retains the
last rendered snapshot with a visible source error. `~/.amq/board/serve.json`
(mode 0600) lets local clients find the view; shutdown removes its own record.

The optional `amq-board` Claude Code panel reads `amq/board-pane/v1` from the
live server's token-protected `pane.json` or `amq-board --pane-json`. Both use
one bounded projection of the published model. `--json` and `model.json` export
the full published model, including its source coverage.

The pane shows all current task totals and up to 100 waiting tasks, with omitted
row counts. It includes up to 32 source summaries and states any omissions.
History and requests are outside its task counts. Commands are exact
context commands only; the pane does not copy owner mutations. Publication time
controls freshness, and recorded progress does not mean observed execution.

Both pane transports retain a 4 MiB encoded JSON limit. An unexpected overflow
fails visibly instead of clipping JSON. The panel starts no source acquisition,
initialization, or worker. Run `amq-board sync --watch` separately for updates.

`sync --watch` goes on after a failed pass: it prints the failure once and tries
again each minute. It ends on Ctrl-C or TERM, or when the project it serves was
replaced. With `--notify <handles> --as <observer>` it sends each new floor
problem once after every pass; a board that stops being published is reported
by the existing stale notice after the liveness window.

### Login service

After initializing the board with `amq-board sync --init`, run the following
from the project directory to publish it every minute and send floor notices.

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
