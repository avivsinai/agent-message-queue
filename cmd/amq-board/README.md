# amq-board

`amq-board` reads published tasks for one AMQ project. An explicit `sync`
reads sources. Ordinary views read only the published snapshot. Model quality
and the served Usage view also read the project's stored usage answer for exact
cost. Without one they read the durable local history index, compact response
records, and journal. `--view cost` and
the full `--json` output also read the saved usage history. Exact response rows are limited
to settled-task seats and exclusive work windows. Unknown boundaries retain the
relevant conversation. Ordinary Usage hour buckets are unchanged. Response-only
cost reads do not build buckets, and their cache is keyed by its seat/window filter. Read paths never scan transcripts or
create history state. The board never claims a process is running, and it
claims a process has stopped only when doctor proves that the process of a
managed seat has ended; state words name evidence.

Throughout this guide, **fleet** means the agents working in one project,
**seat** means one agent seat in that fleet, **role** is what a seat does
(builder, reviewer, lead), **lead** is the seat assigning work, and **owner**
is the human. A **wake** is a notification delivered to a harness; a
**doorbell** is the harness-facing message that triggers a turn. **Beads** is
the tracker CLI `bd`; the board reads it but never writes it.

## Quick start

```sh
brew install avivsinai/tap/amq       # install amq-board and its companions
amq-board sync --init               # first init and acquire
amq-board sync --watch              # react to changes; check all sources every 10 min
amq-board                           # text first look
amq-board --json                    # full model, schema amq/board/v3
amq-board --pane-json               # bounded native pane, amq/board-pane/v1
amq-board --html --out board.html   # one self-contained page
amq-board serve                     # live view on localhost
amq-board check                     # one line per floor problem (exit 6 when any)
amq-board recover                   # inspect an interrupted publication
amq-board recover --yes             # complete a verified interrupted publication
amq-board check --notify lead,alt --as floor  # send new incidents once per recipient
amq-board retro [--since DUR] [--compare] [--reviews] [--json]  # request history per seat
amq-board tasks [--since DUR] [--limit N] [--out FILE] [--json] [--metrics-out FILE] [--request-refresh-after DUR]  # active and finished tasks (schema amq/board-tasks/v1)
amq-board models [--since DUR] [--tasks --sample N --auditor MODEL] [--gate tuner|audit] [--json]  # model quality and audits
amq-board retro --gate owner-audit --json
amq-board retro --owner-audit-batch --json
amq-board query <reviewer-capacity|stale-settled> --root DIR [options]  # read-only JSON queries (schema amq/board-query/v1) for amq
amq-board usage-snapshot --json [--window 5h|7d|30d|all]  # usage of this computer, for a board on another one
```

## Export tasks

`amq-board tasks` exports the active tasks and the recent finished tasks of the
published snapshot, with bounded read-only local usage history when usage is
enabled. It works across Beads and non-Beads projects without scanning
transcripts or writing source state. The JSON schema is `amq/board-tasks/v1`.

```sh
amq-board tasks
amq-board tasks --since 14d --limit 100 --json
amq-board tasks --since 14d --limit 100 --json --out tasks.json
amq-board tasks --json --out tasks.json --metrics-out board.prom
```

Use `--metrics-out` to collect [Prometheus metrics](#export-metrics) and tasks
from one published snapshot. Both reports share the same clock and `--since`
window. Only tasks use the local usage history, `--limit` and `--json`.

A periodic collector can ask an existing watcher to check the sources before
the next export. For example, add `--request-refresh-after 3m` to request a
pass once the current publication or its latest confirmation is three minutes
old. Omit the option or set it to `0` to disable requests. A confirmation
only counts for the current generation.

The export finishes first and keeps its measured age and stale flag. The
command sends the same request as a board view and returns without waiting.
The watcher coalesces requests. Without a watcher the board stays unchanged.
If writing the request fails, the command warns on stderr and keeps the
successful export.

In one directory, choose names that differ by more than letter case or
Unicode normalization. The command replaces the metrics file first, then
writes the tasks. Each file is atomic on its own.
If the second write fails, the command exits nonzero and the new metrics file
remains. Collectors that need both reports together can write to an empty
private directory and use the files only after the command succeeds.

- `active` holds the board cards that are `in_progress`, `in_review`,
  `blocked`, or waiting. A delivered task that waits for its verdict or has the
  verdict `fix` is open, so it is here when it has a card. An open AMQ request
  without a card is in neither list. `started_at` is the start of the recorded
  AMQ work, else the start that the tracker recorded, else the time that the
  present working stage began. The figures are lower bounds, because the work is
  still open.
- `history` holds only finished work, newest first: a card that is done with a
  known close time, or a delivered AMQ task with the final verdict `pass` or
  `takeover`. A card that its tracker no longer reports, a paused card, and a
  card that was cancelled without a recorded time are not finished work.

A task is in one list only: an active card takes the delivered AMQ task that it
matches. Each usage row counts at most once in the whole document. `tokens` and
`usd` are present only when `exclusive` is true, which means that the seat had
no other work in the measured time. A blocked or waiting card shares its seat
until it became blocked, and a card with an unknown start or end shares every
time that it can reach. When a handle exists in more than one session and the
card names no session, the reason is `ambiguous_seat`, unless the AMQ records of
the task name one of them. The time of AMQ work comes from its assignment and
delivery records; `active_seconds` is its sum, and `wall_seconds` runs from the
start to the end of the task. Without these records the time comes from the
tracker, and AMQ did not observe the work itself.

`card_id` is the ID that the board prints, so `amq-board --task ID` opens a
tracker card. A finished AMQ task without a card shows its AMQ task ID there.
`model` is present in `history` only when the seat's launch declared it for that
time; an active task can also show the model that the seat reported last or its
roster value.

| Field | Values |
| --- | --- |
| `outcome` | `closed`, `cancelled`, `pass`, `takeover` |
| `token_status`, `cost_status` | `ok`, `partial`, `unavailable` |
| `reason` | `in_flight`, `no_rows`, `unpriced_rows`, `not_exclusive`, `ambiguous_seat`, `unowned`, `start_unknown`, `end_unknown`, `usage_history_unavailable`, `usage_history_incomplete`, `partial_coverage`, `lead_history_unavailable`, `takeover_unmeasured`, `worker_only` |

One `reason` serves both statuses. An `unavailable` status always has a reason,
and a figure that is not known is absent, never zero. With `unpriced_rows` the
token count stays exact while `usd` is absent or covers only the priced rows.

## Export metrics

`amq-board metrics` reads one published snapshot. It performs no sync, calls
no model and reads no live team declarations, raw messages or usage journals.
Use the default Prometheus text format for a collector or select JSON for
a script. The JSON schema is `amq/board-metrics/v1`.

```sh
amq-board metrics
amq-board metrics --since 7d --format json
amq-board metrics --format prom --out board.prom
amq-board sync --metrics-out board.prom
amq-board sync --watch --metrics-out board.prom
amq-board service install --metrics-out board.prom
```

The last three examples are alternative ways to export Prometheus text after
each successful sync, including quiet watch passes. The service resolves the
output path at installation. Pick a dedicated file in an existing directory.
The writer replaces it atomically with a private file (0600 on Unix). Run the
collector with access to that file. Directories, symlinks at the destination
and special files are refused. `metrics --out` and
`service install --metrics-out` check this before they do any work. A one-shot
sync export failure returns a nonzero status even if sync already published. A
watcher logs the error and retries on the next successful pass; a missing
folder does not stop it.

`service status` shows the installed metrics path. A plain reinstall keeps it
and prints a warning when the folder is missing or the target is not a normal
file. It does not check write permission. To stop the export, run
`amq-board service uninstall` until it prints
`No login service for this project.`, then install without the option. This also
removes the page service; add `--serve` to install it again. One uninstall is
not sufficient when the directory also has a service for another board store:
each run removes one of them, and an install takes the path from the one that
stays.

The window ends at the last completed pass for this generation. It defaults
to 14 days and accepts positive durations such as `12h` or `7d`. All series
are gauges. Even totals can decrease as requests leave the window.

- `amq_board_snapshot_age_seconds` and `amq_board_snapshot_stale` describe
  freshness **at export time**. Monitor file age separately to catch a stopped
  writer. `amq_board_floor_problems` counts snapshot-only problems when fresh.
  `amq_board_owner_waiting` and `amq_board_owner_oldest_wait_seconds` use
  measured owner waits. The oldest wait is absent when nobody is waiting.
- `amq_seat_requests`, `amq_seat_open_requests`, `amq_seat_rework_rounds_total`,
  `amq_seat_rework_rounds_max`, `amq_seat_followups_total`,
  `amq_seat_first_reply_median_seconds` and `amq_seat_done_median_seconds`
  describe observed requests by responsible seat. `amq_seat_review_verdicts`
  counts deduplicated review cycles by reviewer and verdict (`pass`, `fix`,
  `takeover`).
- `amq_model_delivered_tasks`, `amq_model_first_pass_ratio`,
  `amq_model_mean_rework_rounds`, `amq_model_takeover_ratio` and
  `amq_model_escape_ratio` use published roster declarations and available
  model observations. Review and model series require covered history.
  `amq_model_cost_per_accepted_usd` requires complete pricing. Current
  snapshots omit the separate usage rows needed to calculate it.
- `amq_model_unattributed_tasks` (JSON `model_unattributed_tasks`) counts tasks
  delivered in the window without a known model, for example before a seat was
  relaunched or by a seat that left the roster. When it is above 0, the ratio,
  mean and cost rows of all models are left out and the task counts stay. It
  does not count a task whose event order is unclear, also when the model of
  that task is not known; see `order_unclear` below.
- `amq_model_left_out_tasks` (JSON `model_left_out_tasks`) counts other tasks
  delivered in the window that are in no model row. The `reason` label has two
  values:
  - `name_refused`: the export refuses the model name as a label.
    `amq-board models` shows the name. The rows of other models stay correct.
  - `order_unclear`: the order of the events of the task is unclear, for example
    a review before its first recorded delivery. That can hide a failed first
    review. The ratio, mean and cost rows of the model of the first recorded
    delivery are left out (of both models when two seats delivered at the same
    time), or of all models when that model is not known. A review without a
    recorded delivery in its own session is not counted.

Missing measurements are omitted. The only labels are the generated project
ID, optional AMQ session, seat, model, verdict, reason and normalized window
duration. Use public aliases for seats, sessions and models. Human request rows,
paths, email addresses, UUIDs and identifiers outside the 64-character ASCII
name policy are excluded. Model names may also contain `/` and `:`, as in
`provider/model-a`, but not an absolute path, a URL or `..`. Message text and
task identifiers never become labels.

A dimension with more than 256 rows is left out and the rest is written. The
dimensions are `seats`, `reviews` (reviewing seats) and `models`. The log and
the JSON field `omitted` name the ones that were left out. The tasks of left-out
`models` rows do not add to `amq_model_left_out_tasks`.

## Passkey setup

A passkey signs one-way answers and signed Allow on the page. Register it once
per computer account, on any operating system: every board of the account, in
every project, uses the same keys.

```bash
amq-board passkey add [--name NAME]   # create a key in the browser on this computer
amq-board passkey add --address https://my-mac.example.ts.net   # a key for the phone
amq-board passkey list                # name, host, short fingerprint, creation time
amq-board passkey remove NAME
amq-board passkey status [--json]
```

`add` prints a one-time link on a random `localhost` port. The page creates the
key and shows a 6-digit code. Type the code in the terminal: the code comes from
the challenge and the new public key, so a key that another browser made with
the link gives another code. One wrong code, a closed terminal, or two minutes
without a key or a code ends the command and stores nothing. A link takes one
valid key. An invalid attempt does not use the link up. Without `--name`, the
key gets a free name such as `passkey-1`. Add a second key on another device or
a security key as a spare.

`add` and `remove` need an owner terminal: they refuse an agent session, a seat
identity, and input or output that is not a terminal. `list` and `status` only
read. A running board reads the keys for each signature, so a new key works and
a removed key stops without a restart. When no key is registered, the page
names `amq-board passkey add`, and a one-way card says so before the owner
chooses: in the place of its send button it shows the setup command, the
terminal command of the chosen answer, and `Check again`, which reads the
passkey state from the board. Deny and terminal answers work without a key.

The keys are in `~/.amq/passkeys.json` with mode 0600. The file holds public
data only: name, host, credential ID, public key, algorithm, backup-eligibility
flag and creation time. The authenticator keeps the private key. A damaged
file, a symlink, another owner or an open mode is an error that names the path
in the terminal and the board log; it never reads as "no key", and no command
replaces it. Any program that runs as you can change this file. The passkey
protects against accidents and confused agents, not against a program that runs
as you.

The accepted algorithms are ES256, Ed25519 and RS256 with 2048 to 8192 bits. A
key signs only on the page host that created it: `localhost`, or the host of a
private HTTPS address. `list` and `status` show the host of each key.
A passkey in the macOS Keychain from an earlier release is not used: register
once again. AMQ does not read or delete that item.

The registration page and the board use `127.0.0.1` and `[::1]` on one port. A
computer without IPv6 has only the first address, and signed answers work there
too. When another program holds the `[::1]` port, `amq-board serve` and
`amq-board passkey add` refuse to start. After a self-update that gets no IPv6
listener on a computer with IPv6, the board continues and refuses signed
answers until you restart it: one-way cards show the reason and keep their
terminal answer commands, and a gated permission dialog hides its signed Allow
control and keeps a working Deny.

`--address` takes the exact `--proxy-origin` address of a running board of this
account (see [Private HTTPS proxy](#private-https-proxy)); it refuses another
address and names the command to run. The terminal prints the one-time link and
its QR code. The board forwards only that link, and only from its own address,
to the waiting command; it does not store the key. The code, the time limits
and the owner terminal are the same as on this computer. After `add` without
`--address`, the terminal names the command for the phone when a running board
has an address. When a page opens inside another app that has no passkeys, open
the link in Safari or Chrome.

A named option on a one-way-door question needs a passkey assertion. The
passkey prompt is the confirmation: there is no Undo hold after it. One request
carries the signed answer; the server consumes the challenge, verifies the
assertion, and delivers the answer at once, also when the page closes or the
phone locks after the request. Live refresh keeps the row visible while the
prompt is open. The final dispatch checks the current
question, options, route, one-way mark, and key. The signature also covers the
queue, so a signature for one project is refused in another. The server reads
the key again at owner-lock entry and immediately before delivery while still
holding that lock. The board log names the key and its short fingerprint. An
answer is refused when 60 seconds have passed since the challenge was issued:
the passkey prompt and the wait for the lock both count. Wrong origins, relying parties, assertions, digests, replays, and
expired or concurrent challenges write nothing. A repeated request and a lost
connection show as unconfirmed, because the first request can be delivered.
One-way free text is signed as exact bytes.
Ordinary two-way answers, Deny, terminal, and phone paths do not change. This
protects against accidents and page mistakes, not against a hostile process
that runs as you.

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

`sync --watch` leaves an atomic public projection for the next cold `serve`.
The server can render that copy immediately with its measured age while its
first fresh projection runs. The copy is bound to the queue and effective
configuration; it grants no freshness or write authority, and owner actions
recheck current state. Without a usable copy, startup waits for the first
fresh projection as before.

`retro` refuses old input and exits 1; `check` exits 6 on floor problems.
A `source_failed` problem means the applicable source's `read_failed` fact
is true for this pass; the source's name is the incident identity. The
notifier retains prior delivery records through a failed source read, so
recovery does not resend notices for ongoing incidents.

## Selectors

`--view NAME` reads one part; `--task ID` reads one card. Both accept
`--json` or print text; selectors are exclusive with each other,
`--pane-json` and `--html`.

| Selector | Answer |
| --- | --- |
| *(none)* | First look at Inbox, Floor, Flow stage counts, the next few cards, list-price cost and source gaps. |
| `--json` | Every public field: History, full Roster, request bodies. Native session IDs used by usage, hooks and retry, transcript paths, per-file model stops and usage-listing IDs stay private. |
| `--view inbox` | Items that wait on the owner. |
| `--view home` | Bounded owner items and decisions, Flow and fleet summaries. |
| `--view decisions` | The newest 50 retained decision records, total count, door type, refs and resolution state. |
| `--view flow` | Every stage of current work (In review, Blocked, In progress, Ready, Backlog, and Shipped). Shipped lists the newest twelve and counts the rest. |
| `--view floor` | Seats, observed state, dormant mailbox counts. |
| `--view newteam` | Configured repositories and models for one owner-approved team setup. Paths, launch preferences and executable arguments stay server-side. |
| `--view team` | Declared session teams, derived Mission and Repo facts, shared seat facts and a bounded direct conversation. |
| `--view cost` | Account limits and fleet, model and seat usage at list prices, plus locally retained machine-wide usage when history is enabled. It reads the saved history and never collects; while no history is saved it says so and names `amq-board sync --watch`. |
| `--view requests` | Counts and coverage; up to five recent requests per addressee, unreplied first. |
| `--view orders` | Active standing orders from the owner, newest first, with the full text. |
| `--view instructions` | Owner-only view of open and deviated promoted or imported instructions in the authenticated owner's queue, with exact words, capture source seat, promoter, lifecycle, assignee and overdue clock. The live owner page offers Done, Drop, and Ask again on current open rows. Done uses the existing resolve operation. Ask again sends the exact words to the assignee with the instruction ref; the message format appends a final newline when the captured words lack one. Drop records an owner-only withdrawn resolution through the existing CLI and owner-action journal. Deviations retain their reason and acceptance. Accept records the exact current deviation through the same owner-proof path; stale, agent, repeat and non-deviated requests are refused. At most 128 deviated rows are retained within the sidecar room left by current open and error rows, including promise text, with the omitted count shown; open rows and their overdue alerts are independent of that cap. If history is too large to read, open rows still show and the page says the history was not read. An older CLI without `--include-deviations` gets an open-only retry only for the exact unsupported-flag usage error. It also reports the count and oldest age of verified, unpromoted base-root captures as information, with no Floor problem, check failure or notice. Session roots are not included. Each unavailable optional read says `not read`; an unrecorded-read failure has a null JSON count, never zero. Non-owner static HTML and JSON omit these rows and show this summary as `not read` with a null count. Optional reads do not change AMQ status or coverage. |
| `--view history` | Historical tasks, with the newest cards first in text and the full history in JSON. |
| `--view sources` | Source status, observation times, coverage. |
| `--view next` | Ranked actions and the cards they name. |
| `--task ID` | A full card from current work, history or the forge. Accepts a bead ID, a forge reference, a PR/issue number (`#1664` or `1664`), or a printed admission anchor. Exact card IDs beat aliases. Ambiguous exits 2 and lists matches; missing exits 3. A consolidated ID reports its destination and returns `redirected_from` in JSON. |

The HTML Inbox filters the waiting items with Kind chips and a Team select. They show when more than 7 items wait or the project has more than one team; the select shows with more than one team. Each count covers every waiting item, including rows beyond the default display limit. The `kind` and `team` URL query parameters restore the selection; a present empty `team=` selects the base queue, while an absent parameter selects all teams. A team option uses its valid AMQ team record name, or the session label when no readable record exists. The team with the most waiting items comes first; equal counts keep name order.

The Inbox opens with one lead fact, such as "8 wait on you. 3 block work, and 2 are one-way doors."; a part that is zero is left out. Beside it, one link gives the Health figure and one gives the plan left that Usage shows first; each is the figure its own page prints, and an unknown figure has no link. Four tabs follow: Waiting, Answered, Between agents and Messages (`#inbox`, `#inbox/answered`, `#inbox/between`, `#inbox/mail`). A plain message in the owner's unread mail is on Messages: the messages with one subject from one agent are one row that opens to show each of them. A message counts in no waiting figure. The search box beside the tabs narrows the rows of every tab, and opens "Show n more" while a row in it matches.

On a live owner page, an opened row of Messages has a Dismiss button. It hides exactly the messages that the row showed, so a message that arrives later stays. Only a `status`, `answer` or `review_response` can be dismissed there. The server refuses every other kind, a message with a decision block, `reply_by` or `news_by`, and the `seat_waits_on_dialog` floor notice, because that notice stands for a prompt. Nothing is deleted: a dismissed message leaves the rows and the tab count, and the mailbox and its unread count keep it. "Dismissed" under the rows shows the newest 20 that are still unread, each row with a Bring back button. `amq-board dismiss` in a terminal hides these messages from the rows too, also when it ran before the page had this button.

Permission-learning items keep `kind: "question"`. Their optional `permission` object carries the learned-question metadata. Decided learned records and filter counts are in top-level `tool_permissions`. CLI views read the admitted permission-learning stores to attach these optional fields; unavailable data does not change an item's question kind.

The Usage view keeps machine-history reading, pending, failed and stale states distinct from recorded totals. Missing or unusable totals are null, not zero; unavailable-price tokens keep their count. A full history index warns in the main flow that new sessions are not counted, while scan details stay under History status.

The page-header links select one local-history window for machine-wide totals, teams/models and By project. They also select the matching 5 h or 7 d project/fleet presentation. For 30 d and All, plan limits remain visible and the page explains that the board has no matching project/fleet window. Model JSON keeps the full project source facts; window selection does not recollect them. The lower project/fleet card reports its separate account and status-line sources, with native or list-price estimates, so its seat figures can differ from local history. The combined page keeps the account limits inside its one total card and one visible By model table. Local-history models take precedence; account-facts models remain when machine totals are unavailable. Standalone Cost keeps its existing account and limits presentation. The project/fleet money line, when shown, precedes the price date and limit bars.

Native history session IDs and paths do not enter the public machine projection. An ordinary project uses its folder name. The exact home directory uses the label `Home`. A folder name containing a native transcript UUID uses its opaque project reference.

History has a separate publication age from the project facts. JSON exposes `published_at`, `published_age_seconds`, `stale` and any normalized publication error code. The page shows `Usage N old, STALE` when an attempt is older than twice the ten-minute publication cadence or a document write/read or journal read fails (reporting `history_write` or `cache_read`). Failed publish attempts carry the last healthy publication time in `history_publish.verified_at` (omitted when no earlier healthy time is known) so the age and window end survive consecutive failed writes and server restarts. If `serve` has seen no healthy publication and the journal gives no healthy time (it is missing, unreadable, was set aside and rebuilt — including while that recovery pass still runs — or an older `watch` wrote a failed attempt without `verified_at`), serving anchors at the document's `source_time`, marked STALE (an unreadable document with no cached snapshot shows no figures). The failed attempt's time remains visible separately. An overdue publication is described as overdue, not failed. A failed write retains the last verified figures when available and exposes `history_write`; the cause stays under History status. A later healthy publication clears that state.

Home JSON keeps bounded raw records, integer totals and allocated empty arrays.
`decided[].reply_disposition` is `recorded` or `not_recorded` from the published
owner reply, not from whether a body was hydrated; the reply body is omitted.
Home text names stale or unavailable fleet evidence instead of treating it as a
fresh, empty roster. A non-stale, complete AMQ read with no seats is `none`.
A matching freshness stamp can keep that quiet roster current without changing
its observation time.

The default view fits each row to the terminal width and prints whole rows
when piped. Use `--view inbox` or `--task ID` for the full card and copyable
commands.

The HTML menu is Inbox, Work, Teams, Rules, Usage, and Health. Inbox opens first.
At 861 px and above the menu is a sidebar. At 860 px and below it sits above
the page, and with JavaScript its links fold under a Menu button that shows the
Inbox count. There is no Navigation control, and an old browser-local
navigation choice has no effect. Machine faces keep their registered IDs:
`newteam`, `home` and `floor` are machine views with no HTML page of
their own. `flow` is the ID of the Work page, `cost` the ID of the Usage page
and `team` the ID of the Teams page. In `pages` and `landing_view`, `floor`
selects Teams, `home` selects Inbox, and `projects`, `roadmap` and `history`
select Work. A `pages` list that does not name `flow` has no Work page; a
`landing_view` of Work beside such a list is ignored, and the board says so
in one line when it starts, without refusing the file.
A `board.json` from before this menu can name the removed page `newteam` in
`pages` or `landing_view`. The board skips that name without a warning, so
owner actions and `amq-board query` keep working.
An index inside the Teams page lists each admitted team,
including closed teams with a managed resume. `/<token>/#team/<session>`
selects one team on the protected page. Without JavaScript, every team article
remains available through its index link. No tokenless path gives a
token-bearing address, except `/open/` after a verified passkey. Print removes navigation and gives every view a
full-width column.

The Work page shows each current card in the column of its stage, and
`amq-board --view flow` prints the same cards and recently shipped work.
Its Done tab (`#work-done`) lists every card shipped in the Shipped window,
newest first.
Retro has no board page. Retro measures request and owner-wait
facts from the previous seven days, and `amq-board retro --since 7d` shows
them. Its schedule runs every Sunday at 06:30 in the owner's time zone, on the first
production sync or board read after the slot. The first Sunday after a stored
Monday slot is due. After an upgrade, the latest Sunday slot can be due at
once, so a Retro and enabled mail can arrive immediately. Static HTML never
runs the scheduler. Scheduled runs send owner mail only with
`retro_mail: true`. The default is off. The mail names `amq-board retro --since 7d`.
No board page shows or runs Retro.
Sync and serve log corrupt schedule state, claims and refused Retro settings.

Rules includes applied rule-written Tool permissions and their existing Forget
commands. Pending permission questions remain in Inbox. Health orders its
sections as Problems, Sources, and This computer. Only the status projection's lead
problems appear in Problems; partial source reads stay in Sources.

The Teams page also shows a read-only chart from the same team records and
seat projection. A coop-exec session is admitted by an exact live current
process record; all roster seats stay visible. A seat with no live record
and no other seat evidence is `Not measured`; presence and hook activity
still show as on other teams, but never admit a session. A Pi-only coop
session has no admitting record. Unreadable exec evidence or unverified
liveness keeps every readable team visible and adds a Teams warning that some
coop teams may be missing. One recorded coordinator sits above every open team.
Each team puts consultants beside its declared lead, with coders below in one
column. A single lead card contains its team name. Every card reports confirmed,
unconfirmed, or unreported permission-marker evidence; missing evidence says
`prompt state not reported`, never `no prompt`. Missing
or ambiguous coordinators and leads, undeclared roles, and empty teams are
named without hiding seats. A route that names no open team hides the chart.
With no open team, Teams gives `amq team new` with a Copy button. Nodes use
the measured seat state of `--view floor` and the Inbox wait count.
The summary counts unique seats, seats that wait for the owner, running seats,
and unreadable teams. On the page a seat waits for an open question or review
request; `--view team` and its JSON count questions only. Unreadable teams are excluded from the wait count and named;
incomplete question reads use an at-least count with an explicit read note.
The legend uses recorded state words, and orange connectors
lead to waiting seats. Links use Inbox targets; an omitted Inbox row opens
the Inbox view. Desktop Canvas places the same nested list in a fixed frame.
Drag pans, and arrow keys pan when the frame itself has focus. Control or
Command with the wheel and a trackpad pinch zoom. Plus and minus zoom and zero
fits on the focused frame. Buttons provide the same zoom and Fit actions plus
Canvas and List. Desktop List is a flat server-rendered table of the
coordinator, team agents, and non-team stations, with state, current owned
work, last recorded activity, and filters. The Team column links to the team,
also when that team has no chart yet. It says Not on a team only when no agent
of the session has a team role. A row without a chart shows its unread messages.
Rows that share an agent name also show the AMQ session of each agent.
Its panel gives a wake check and one way to message the seat: the message
form for a base-root seat on the live page, else the command with a Copy
button. Such a seat has no second card under the List. With no team chart,
the List still shows the non-team seats. Focus reveals an off-screen card, and
page replacement restores its frame position. Print shows the whole chart without its frame.
The chart adds no execution controls or another data read.
Team panel behavior, interaction, accessibility, and fallbacks follow the
[board product contract](../../internal/board/web/PRODUCT.md).

## New team

New team creates one AMQ session per team under the shared hub base:
`<hub>/<team>`. The lead, consultants, and
coders have independent harness and full-model choices. These seats are
available on claude, codex, agy, and pi when the repository configures their
catalogs. The launcher choice comes from the repository's managed
launcher preference and must be usable on this computer.
Roots with the same canonical folder count as one choice with their
combined provider catalogs and managed launchers. Roots with different bases
or one provider alias mapped to different models stay separate choices. A
root joins the first compatible choice in file order. When a folder has
several separate choices, `amq team new` requires `--repo <name>`; a saved
action resumes its original repository.
[Coordinator home](../../docs/coordinator-home.md) sets up one coordinator
for teams in many repositories.

`amq team new <path>` creates a team for the top folder of any Git worktree in
one step, with no `team.roots` entry. A folder inside a worktree is refused,
and the error names the top folder to pass. The preview names the path and says that it is not in
`team.roots`. Enter, or `--yes` with the exact Trust token, approves the path
and the folder on disk that the token covers. Such a team uses `claude`, its
lead runs `claude-opus-5-5`, and one coder runs like the lead. It uses the
launchers in `.amq/launch.local.json` of the hub folder, which
`amq setup --launcher-preference` writes, in their order: the first available
one starts the team. Its name is the folder name.

A `team.roots` entry in user-owned `~/.amq/board.json` keeps other choices for
a repository: providers, model aliases, launchers and a base. Without exact
trust, creation still needs a `team.roots` entry. Today only `amq team new`
creates teams. A project-file `team.roots` is refused because repository roots and
launch authority do not belong to untrusted repository configuration. Add a
root from an unpinned owner terminal with `amq-board team roots add <path> --name NAME --harness PROVIDER
[--harness PROVIDER ...] --launcher LAUNCHER --model ALIAS=MODEL [--model
HARNESS:ALIAS=MODEL ...] [--default-coder ALIAS] [--base REF]`. The first
provider is the legacy primary. Later providers use `harness_models`; agy is
valid only as an additional provider. Unqualified model aliases belong to the
first provider. With no `--harness`, the command lists installed claude, codex,
agy, and pi executables and prints a complete two-provider example.

The helper validates the canonical Git worktree root, appends `commands` to the
launcher preference, and prints the lead model that New team uses. Repeating
it with the same name and path merges new providers and launchers in argument
order without duplicates and prints `Updated team repository`. Equal existing
values are no-ops. Conflicting model aliases, `--base`, or `--default-coder`
are refused without changing the file. The helper preserves unknown fields and
other roots, refuses invalid JSON and different duplicate names or roots, and
atomically updates only the user file. The `--view newteam --json` schema adds
an `aliases` list to each repository so saved drafts can resolve older root
names. Its `repositories` array combines compatible same-folder roots; roots
with different bases or conflicting provider aliases stay separate choices.

`amq team new` and `amq team defaults` are not supported on Windows because
native Windows terminal supervision is not a contract; see
[#891](https://github.com/avivsinai/agent-message-queue/issues/891).

`amq team defaults` saves owner-only lead, coder, consultant, and launcher
defaults in `~/.amq/team-defaults.json`. Without saved defaults, the lead runs
the lead model of the repository. There is one coder: the first
`--default-coder` of the `team.roots` entry on its primary provider, or else a
coder like the lead.
`amq team new` resolves the repository of the path, or of the current
folder, prints one schema-2 launch preview, and asks for Enter once before
creation. The path is one word, before or after the flags, or `--repo`.
In the owner's run, `amq team new` brings the board up to date before the
preview. When the hub queue has no board, it asks once on a terminal: `No board
in <hub>. If this queue had a board, stop and restore <hub>/extensions/board.
Press Enter to make a new board.` Enter makes the board and prints `Board:
created for <hub>`. End of input or any other answer makes nothing. Without a
terminal on stdin and stdout, the run asks nothing and makes no board. A board
folder on a computer with no board host identity stops every run, the previews
too: use the board on the computer that made it, or restore `board-host-id` in
the AMQ home.
`--dry-run` stops without writes and `--plan` prints the preview as JSON.
`--yes`, `--dry-run` and `--plan` never make a board: a missing board stops
them with the `amq-board sync --init` hint, and a stale board stops the
previews. An agent session may run only this plain preview: it has no
trust token and names the folder and the command that the owner runs there.
It may also ask for the team with `--request`, which brings a board that
exists up to date first and never makes one: on a computer with no board, the
refusal names the hub folder and the command for the owner.
Scripted creation uses `--yes --trust sha256:<TrustToken>`.
The token covers the versioned trust question, plan, executable, wrapper,
reviewer, terminal-only trust facts, the coordinator route, and the identity of
the repository folder on disk. When the route
changes after the preview, creation stops with `coordinator route changed`
before it reserves the action or writes anything; run `amq team new` again.
The question binds the session,
project, and required-action choices, not the internal subject digest whose
session identity exists only after session create. `--mission -` requires that
form because interactive confirmation owns stdin. After confirmation, Ctrl-C
and SIGHUP stay active until launch commit. After commit, they are ignored
until the stated deadline while Mission delivery finishes. `--action-id`
resumes a saved action and `--choice ITEM=OPTION` answers a launch choice.
Resume needs the original repository folder at its path. Resume fills the
default mission; a custom mission must be given again with `--mission` before
any write. Both commands use the matching `amq-board` sibling and owner proof,
except the plain preview from an agent session.

`amq team new --coder harness:full-model-id` adds one coder; repeat the flag
for more. The coders come in flag order, each with its own harness and model,
so one team can mix them, and they replace saved coder rows. `--coder` cannot
be combined with `--coders`, `--harness` or `--coder-model`. `amq team
defaults --coder harness:full-model-id`, repeated in place of `--coders
N:harness:model`, saves such a mix, and `amq team new` without coder flags
uses it. `--coders N` accepts a saved mix only for its own count, or 0 for no
coders. For another count, pass `--harness` and `--coder-model`, or one
`--coder` per coder. Zero coders keeps the saved consultants, and `--coders 0
--consultant none` gives the lead alone. A team has at most 6 followers,
consultants included.

A schema-2 `consultant` row declares an advice seat through the existing launch
`consultants` field. `amq team new --consultant harness:full-model-id` adds
one; repeat the flag for more. Explicit flags replace saved consultant rows in
flag order. `--consultant none` clears them. Coder flags change only coder
rows. Requests and launches use canonical order: lead, consultants, then
coders. Other request orders are refused. Each consultant runs in the project
root without a worktree. The preview states `Consultant: the lead is instructed
to request advice only; the consultant can still edit files in <root>.` The
lead sends design questions over AMQ and treats answers as advice, not
approvals. Mission goes only to the lead. Team records keep consultant and
coder seats in canonical order. Consultant seats have `role: "consultant"`; a
consultant is never a coder.

Setup makes the selected project's `.amqrc` resolve `root=<hub>/<team>`,
`base_root=<hub>`, and `session_name=<team>` through the project AMQ route.
Each root entry has `name`, absolute `project_root`, optional `base`,
`harness`, a `models` map of display alias to full model ID, optional
`default_coders`, optional `harness_models`, and `launcher_preference`.
`harness_models` maps additional schema-2 harness names to their own alias and
full-model maps. An invalid catalog prints one warning and is ignored without
dropping the root. Agy roots are available to schema-2 planning and creation.
The roots helper accepts agy only in `harness_models`, not as the legacy
primary. Saved-action recovery
reads its own plan, not the current roots. A schema-2 launcher choice must
already be in the root's `launcher_preference`; the choice moves first and the
remaining configured order stays as fallback. The CLI's Claude lead default is
`claude-opus-5-5`.
Each coder receives a board-derived, project-relative
`.worktrees/<team>-coder-N` declaration. Creation is detached at the prepared
commit. Reuse preserves registered work, branches, and uncommitted files. The
lead remains at the selected project root; New team does not create its own
lead worktree.

Configure at least one launcher per repository. Setup picks the first
configured available managed launcher. `commands` alone is refused. Up to six
coder and consultant seats are admitted. Name and Mission are required; Mission
is limited to 4000 characters. Entry calls `internal/ownerproof.GuardWrite`
on both the base and the new session root before any lookup, reservation, or
write. A marked agent session or conflicting root pin is refused before
mutation.

The team request asks for the `main` layout and leaves the placement target
to the launcher, as the team declaration does, so every managed launcher can
start a team. tmux starts a detached session. Ghostty and Rex open one new window
with the lead on top and the consultant and coders below, because the team
request carries the consultant as an ordinary participant. Rex works only
inside a Rex pane, and only a later `amq launch` of the team declaration opens
a Rex team with a consultant in columns. Cmux opens a new workspace with
columns. A Ghostty team ends when Ghostty quits; a tmux team
keeps running.

A schema-2 team
starts only with exact preview trust from `amq team new`. Any other schema-2
request refuses before reservation, and a
saved schema-2 action refuses to continue; only `amq team new --action-id <id>`
resumes it, and a custom mission is given again with `--mission`. Before
reserving the action, a read-only setup preview validates the project `.amqrc`
root and an available managed launcher. An open, closed, or unreadable Team
record with the requested name also refuses Start. A refusal reserves no action
and creates no child session. `amq team new` in the owner's terminal then
creates the session, previews and applies its own fleet through `amq setup`,
and starts the team with the typed launch Prepare/Apply API. The declaration
and prepared request both enable
`recover_exited_seats`, so new board seats record holder and conversation
evidence for later in-place recovery on tmux, Ghostty and Rex. Cmux seats use
`amq launch seat replace`. A saved team action keeps its original recovery
choice when it resumes. An existing declaration without the key keeps recovery
off; adding the key opts in with one trust confirmation per session. An
existing declaration for another team is preserved and refused, except the
declaration of an ended team of this project: its Team record is closed and its
session folder is gone. The setup preview decides which of `.amq/launch.json`
and `.amqrc` the new team replaces. The team preview names the ended team, and
an Undo or Abort removes the replacing files, does not restore the old ones, and
keeps an `.amqrc` that setup kept. A different prepared
subject also stops the existing choice before Apply. Only a real
stale, rebind, capability, or other native launch decision adds a second
confirmation, with the required action ID and its allowed choices.

A team launch that was interrupted during Apply does not resume.
`amq team new --action-id <id>` refuses and prints how to start again: exit
each agent of the session, run `amq launch close --session <team> --stop` and
`amq session remove <team>`, then run the same `amq team new` command with
`--name <team>`. If the close or a later `amq launch` reports a recovery
journal (`launch_journal_context_mismatch`), inspect it with
`amq cleanup --launch-journal --root <session root> --dry-run`, then run it
again without `--dry-run`. Cleanup asks first and leaves any half-started
window or session as it is; close that one by hand.

After committed launch, the owner handle `user` sends Mission once directly
to `<team>-lead` in the authenticated child session created by that action,
with strict recipient validation. It uses the same owner-send path as the Team
page, never an invented source session. Owner-send
also reads the typed team record directly, so a closed or unreadable record
refuses even when the Team view says open. The brief preserves Mission
verbatim. For the single published seat with role
`coordinator`, it includes this upward relay command (substituting the seat's
actual handle and session):

```sh
amq send --to <coordinator> --session <session> --kind event --notify passive --body - <<'AMQ_OWNER_WORDS'
OWNER SAID: <the owner's exact words>
AMQ_OWNER_WORDS
```

The quoted heredoc supplies literal stdin. Dollar signs, quotes, and backticks
in the owner's words are not shell-expanded. Replace only the placeholder
line and preserve `OWNER SAID`. If the words contain a line exactly
`AMQ_OWNER_WORDS`, choose a different quoted delimiter that does not occur in
the text.

Only a direct owner instruction, decision, approval, or standing order is
relayed, with the owner's exact words. Questions, status checks, and chat are
not forwarded. When unsure, forward. Keep passive delivery unless the owner
requires immediate action. With no published coordinator, the brief contains
no relay command. Before Enter, the `amq team new` preview prints this route
as its `Coordinator:` line, or says that no coordinator is published. More
than one published coordinator
refuses Start before action reservation. A coordinator without a named session
also refuses instead of emitting an unproven route. The brief includes all seven
points of the engineering quality bar and the complete optional
[task-tag rule](../../skills/amq-lead/references/task-tags.md) for existing
delivery and review messages. Its Mission message ID, thread, and recipient
are retained by the same action, so terminal replay never sends it twice.

If Apply refuses before mutation, or the real child roster proves the lead is
absent after launch, the action does not send Mission. It closes the exact
launch generation when one exists, removes the generated fleet and only the
declaration files this action created, and ends with `launch undone`. The
session name stays used; choose a new name to start again. A failed compensation
is indeterminate; retrying the same action resumes the close and cleanup without
launching or sending Mission. Unrelated hub-roster edits do not block that
compensation resume. A roster read error or an uncertain Apply never triggers
compensation. A later `mission-sent` stage never rolls back the delivered team.

The shared Team record is `extensions/amq-team/teams/<name>.json`, with
schema, repository, session, subject digest, lead, coders, and creation time.
Mission is never stored there. The hub roster is not changed.

The durable stages are session-created, setup-preview, setup-applied,
launch-prepared, applied, compensating, and complete. Each mutation has an
explicit in-flight state. An interrupted or uncertain mutation is indeterminate
and is not re-executed automatically. Only the compensating stage resumes its
own idempotent close and exact-file cleanup. A terminal replay returns the saved result
without creating seats or resending Mission. Inspect the exact session, setup,
launch journal, outbox, and owner-action record before recovering an
indeterminate action.

Only `amq team new --action-id <id>` continues
a saved schema-2 action; a resend of its payload refuses. A new ID does not
continue the attempt: once `<hub>/<team>` exists, it is refused as an existing
team. Before Mission starts, the result names the failed step but has no
lead-thread command because that thread does not exist yet. `check_thread`
appears for launch compensation and for `mission-sending` and later stages.

For an abandoned attempt, first prove that launch Apply and Mission did not
commit. Then remove the child `<hub>/<team>` (which includes
`extensions/teams/fleet.json`), the action record
`<hub>/extensions/board/owner-actions/<action-id>.json`, and only the
`.amqrc`, `.amq/launch.json`, and `.amq/launch.local.json` files that this action created in the selected
project. Preserve the hub's `meta/config.json` and every pre-existing project
declaration. After launch Apply or Mission, do not use this cleanup path and do
not start another team with the same name. Inspect the child launch journal,
Mission outbox, owner-action record, and
`<hub>/extensions/amq-team/teams/<team>.json` if present; use their typed
recovery path instead.

## The card

A task is one card. The card carries three things from the tracker record so
a reader knows what it is, who owns it and whether it can be undone:

- **Plain line.** The text after `In plain words:` in the bead's
  description. The label, also in bold, starts a line or follows a sentence
  of the same line. A card with no plain line shows the first sentence of its
  description, or its title when that is not a full sentence: a label of
  one or two words, only a reference to another item, the start of a list,
  or a cut inside a bracket. On the Work page a pull request with no task goes by its title, and
  a title has no commit prefix such as `fix(relay):`.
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

- **In review** — an open, non-draft pull request is linked, or an open
  `review_request` asks an agent to review the work.
- **Blocked** — the tracker records a blocker.
- **In progress** — the tracker says started, the only open PR is a draft,
  or an open `todo` assigns the work to an agent. Started work that waits
  for the owner stays here.
- **Shipped** — done or merged within `shipped_window` with a recorded
  close time; beads use `closed_at`. Codex goals and Claude tasks record no
  close time, so their finished work stays in History.
- **Ready** — assigned, not started; or not started and waiting for the
  owner, such as an open decision.
- **Backlog** — everything else that is current. A card that waits for the
  owner is never Backlog.

Open agent todos and review requests are work, with their subject, owner,
and request age. On the Work page a request that no task records is a row
of "Work without a card" that says when it was asked ("asked 3 h ago"); a
request whose subject names a pull request on the board by its address or as
`owner/repo#12` is the work of that card and has no row. A message-only card requires a live roster seat; human
requests, expired or closed obligations, and Off seats stay out. Dispatch
threads, task refs, explicit same-work links, and linked PRs reuse an
existing card instead of opening a duplicate. The same Flow cards supply
each seat's current-work text on the Floor.

Recorded `in_progress` is tracker state, not proof of execution. Source
disappearance never completes a task; the card moves to History outside
current work counts and Next. `--json` carries `flow` (stage, title, card
IDs, omitted count) and `forge_cards`; each card carries `stage`,
`stage_since`, `stage_entered`, `flags` and `ci` (`CI green`, `CI red`,
`CI running`, or no CI). `stage_since` orders a stage: for a task that is
not started and not closed it is the last edit, and for an open pull
request it is at best the creation, not a time in the stage.
`stage_entered` is present only when a source records when the card
entered its stage: the recorded start of a task, a review request between
agents, or the close. Pane task rows carry `stage`. A card line of
`--view flow` ends with the time in the stage only when `stage_entered` is
present; a card with an open pull request and no such time shows
`open <age>`, the open age of the pull request that decides its stage; a
card that stands for an open agent todo shows `asked <age>`, the age of
the request; any other card shows no age.

An unjoined PR with one `Bead:` trailer names the unresolved ID. A complete
tracker read makes the card say the bead is not in the tracker and to edit the
PR trailer. Partial tracker coverage says only that the ID is unverified.
Correcting the trailer restores the normal joined card.

## Inbox

After `dialog_wait`, supported Claude and Codex single-question dialogs show
their ordinary options and free-text answer control. Claude and Codex
permission requests offer Deny only when that option has one-shot scope. One
shared producer-shape classifier controls both the card and the writer. MCP
forms, multi-question forms, cancellation, persistent denial, Pi gate prompts,
and every unknown shape stay terminal-only. Text cut by its producer, whether
a question or a command, is terminal-only. A board answer uses the existing
write-token, Host and Origin checks, then revalidates the open phase, exact
action digest, which covers the request and binding, and exact option number
before one exclusive answer create.
Permission Deny takes two clicks. Permission Allow and every one-way answer
are refused without a file until signed owner approval is available. A
terminal-channel gated permission can use `Allow once` with the passkey
challenge. Its proof binds the exact request, tool call, dialog,
request body and selected option before `RecordBoardApproval` writes owner
evidence. The write-token page shows the tool name and full unredacted
request text before the passkey prompt. Signed Allow requires complete,
untruncated printable ASCII plus newlines. Redacted or otherwise ineligible
text keeps Allow terminal-only. External approval
keeps its owner-key signed Buzz reply, and
permission-learning writes keep their separate passkey digest domain. "Answer
in terminal" writes nothing. If answer publication fails after state
recording, the state rolls back but any written dialog answer files remain;
only the terminal can answer that dialog. A corrupt request, answer or
resolution is terminal-only and does not hide other dialogs. Board models omit tool input,
private roots and raw request digests. Mirrored posts show a fixed Board
outcome without answer text.

Dialog cards use the same verified queue-root membership as tool approvals. A
Claude seat that `amq launch` started gets an answerable card for an ordinary
prompt while the waiting hook runs under the seat's recorded live Claude
process, also after `/clear`. That card replaces the seat's own prompt item
when both show the same prompt: the same prompt ID or, when neither has one,
the same tool opened within 5 seconds with one such card only. After you decide
a prompt on the board, the seat's item for that prompt also goes, unless a
request that ended with no decision can be the same prompt. Without the
process proof the seat's prompt item stays, or a terminal-only card shows when
there is none. A gated request of a launched seat gets no dialog card while its
tool approval is pending or after it is decided; when the approval expires, a
prompt that still waits shows as terminal-only. A prompt whose hook process is
dead gets no card, for native sessions too. An unreadable dialog directory adds
an incomplete-reading notice instead of claiming the Inbox is empty. A binding
that cannot be read is skipped; healthy siblings remain visible. Dialog changes
advance the opaque overlay revision that refreshes an already-open tab.

Pending one-way tool approvals use the same owner-action controls as other
Inbox items, but never turn agent text into authority. The board derives
queue roster or exact native-binding membership, the tool-call ID and
digest from server-side validated state. Raw input, private root bindings
and tool-call IDs stay out of board JSON and HTML. Requests shows pending,
approved, denied, expired and spent records as read-only history. Unreadable
state is unavailable, not an empty list; excluded records contribute only a
count, without foreign identities.

`--view requests --json` includes the same non-nil `tool_approvals` object as
full model JSON. Every approval entry omits its private harness-session
identifier after exact membership verification. A native binding must also
match the base root or a published session root. Pending queue requests
require a `ready` conversation; revoked conversations retain history only.
Status includes pending approvals in Needs you. An approval read failure makes
that count unknown instead of claiming zero. An owner-approved reservation
that expires without a successful run is history, not waiting work, and is
labeled `Approved, expired before a successful run`.

The Inbox is what waits on the owner, by one rule:

1. an open obligation owed by `user` (a question, review request or todo
   that no closer closed, opened within `obligation_max_age`, default 14 d);
2. a card under Needs you: an open bead of type `decision`, an in-progress
   bead with a human assignee, work whose blocker needs a human, or a pull
   request that asks for the owner's review. Failed checks and requested
   changes are the builder's work, also when the owner's account pushed. A
   task whose linked pull request asks for the owner's review is under Needs
   you, and its Inbox row names the pull request;
3. a seat whose terminal holds a prompt marker past `dialog_wait`.

`amq owner list [--json]` lists the first kind from a terminal, without the
board: the same decision facts and order, and every root or file it could not
read. Its window is not `obligation_max_age`: it is `--max-age`, 14 d by
default, and a request older than it is marked `older`. A dismissal on the
board does not hide a request there. `amq owner watch --json` prints the same
list, then one line for each request that opens, changes or closes. It
watches the owner's new and sent mail, so an answer from the phone, which is
written only to the requester's inbox, shows at its next recheck (5 min).
[Outside channels](../../docs/owner-channels.md) shows a menu-bar count that
reads `amq owner list --json`, and a push notice that reads this watch.
`amq owner answer <id> <option>` answers a listed question by option number or
label, as on the phone, through `amq reply --me user`.

The text header, the Flow strip, the pane's `waiting_total` and the
Requests headline all count these items. Items are listed blocking first,
then oldest first. The live browser tab shows the same count and updates it
with each snapshot refresh. On a live owner page, `Enable blocking notices`
records consent for this board and asks for browser permission only if needed.
Pre-granted browser permission does not replace that click. Each blocking item
then shows the generic title `AMQ: blocking item needs you` once per tab; the
item tag replaces a duplicate still shown from another tab. No card title,
body, handle or raw mail is shown. A click opens the item's card or the Inbox
view. Read-only pages have no control and emit no notices. Denied or
unsupported notifications stay off. To use an app window, choose Chrome's
`Create shortcut` and enable `Open as window`.

A question whose header carries a valid `context.decision` shows the
options with pros and cons, the recommended option, the
`context.decision.why` reasons, whether it blocks, what happens if the
answer comes late, and one copy command per option (the option label is
the body). A free-text answer command follows. A question whose
`context.decision` is malformed shows as a plain question. A question
whose top-level `context.task_ref` names a task joins that task's card;
a one-way-door task folds its own row into the question that names it.

A question whose header carries a valid `context.triage` also shows its
look-for line, its effort in words (about 1 min, about 5 min, or 15 min or
more) and up to 3 links. Each link opens in a new tab with its host beside
the label. Link hosts must be ASCII; write an international name in its xn--
form. Inbox JSON carries the same `look_for`, `effort` and `links`. An
invalid triage block is hidden; the question, its options and its answer
commands stay.

The detailed terminal Inbox view shows the same facts as plain text. Links
read `label (host): URL`. Terminal control and bidi characters become `?`;
hosts and URLs are never truncated. The overview stays unchanged.

A request with no answer command says why (for example, the requester's
project is missing from the configured peers). A past reply-by time is
marked overdue. A bead shows its `bd show` command.

The Inbox has no letter or number key. Tab moves between the rows and the
controls, the arrow keys move inside the options of one item, and Space and
Enter press. With live answer controls, two keys do more:

| Key | Action |
| --- | --- |
| `Enter` on the row of the open item | Go to the send button of the item, when the item has an answer to send. |
| `Esc` | Cancel a held answer before it sends. |

No key sends an answer: only the send button sends, by a click or by a key
press on the button itself. Neither key acts inside a text field or together
with Ctrl, Alt, or Meta.

Ordinary answers wait for `answer_hold` (default 15 s) before the page posts
them. `Esc` or Undo cancels the hold without posting an answer. A signed
one-way answer has no hold: the board sends it after the passkey prompt.
While the prompt is open the card says that it waits and that nothing is sent;
`Cancel` closes the prompt and returns to the chosen answer with nothing sent.
A page that is out of date sends no answer. Its card keeps the choice and the
typed words open, says that the page is out of date, and offers `Update the
page`, which runs the live update and keeps both.
The ordinary hold names the answer, including a denial. Until it expires,
nothing is sent, and Undo needs no retract message. Snapshot replacement waits so the
hold stays visible; owner-instruction overlays still clear on the next poll. A live update keeps the option that the owner chose and
each typed text. When that option is gone, the card has no option chosen:
the page never chooses another one for the owner.
Hiding the page flushes a hold with a typed `allow` effect once with
`keepalive`; one-way-door, denial, missing-effect, and unknown-effect holds
cancel instead. New holds use the latest
`answer_hold` after a live update.
Set `answer_hold` to `0s` to send at once. Values above `10m` are refused.
The Undo and Send now buttons ignore a press in the first half second of a
hold, because the hold takes the place of the button that started it and the
second press of a double press lands there. `Esc` cancels at once.

An answer that the board refuses because the question or its options are not
the ones on the page carries `outcome: changed`. The page then says "The
question changed. Reload the page." and offers no second send of the same
answer. An answer to a question that is already closed carries `outcome:
closed`.

Permission-learning cards keep the generic answer action refused. `Keep
blocked` takes two clicks on the same live card, records board proof, and
closes the question. `Remember and write user rule` uses passkey signoff with
a separate action-specific digest and has no hold. The digest binds the
question, exact rule, settings path, link route, and file identity. An apply
failure leaves the question open; fix settings and confirm again to retry.
The reply for a recorded choice whose rule is not written carries `outcome:
choice_saved`, and `retry: true` when a new passkey step can finish it; the
page shows it as "Saved, not finished", not as an answer that was not sent.
If a settings replacement blocks that retry, `Keep blocked` replaces the
unapplied write and closes the question. An applied write cannot be replaced.
If write intent exists or the rule may already be present, Block is not
recorded: its reply carries `outcome: choice_saved` with no `retry`, because
an answer to allow is recorded and not finished, and it names the answer to
confirm with the passkey. An answer that meets any other recorded decision
carries `outcome: closed`. When the board cannot read the recorded decision,
the reply is `indeterminate`. Board passkey retry completes the same question and
rule from any device, including a phone-recorded pending write. A mid-apply
crash followed by an editor-style replace still needs a manual settings fix.
Retry finishes only apply and close. The terminal keeps Block only.

`Your last answers`, on the Answered tab, covers the last 12 hours: each row
repeats the question, the chosen words and time, and the drained-receipt
evidence ("Read by `<handle>` `<age>`" or "Delivered to `<handle>`, not read
yet"). A row with a thread opens in place and shows the last messages of the
thread as text. With nothing waiting, Waiting shows the lists of Answered in
place. A question
settled by `amq thread settle --superseded-by <owner-message-id>` instead
shows `settled in chat` and links the cited newer owner message; it is not
an answer and has no delivery receipt. A row counted here never counts in
Needs you, the Inbox headline, or mail.

`Decided without you` lists two-way-door decisions an agent made on its
own inside `decided_window` (default 24 h). The owner can overrule with
one reply; the overrule reaches the decider as an open todo. A row that can
still be overruled says until when. An
undisputed two-way-door decision leaves the lane quietly once the
window passes.

### Away periods

The owner-only **Away until** control records a pause in the published
snapshot. Every period has a required `Until` and requires both
`start <= now < until <= now + 14 days` and `until - start <= 14 days`.
Both limits apply to backdated starts. It refuses overlapping or second
active periods and retains at most 64 ordered periods. Each period receives a
server-assigned identifier. Before a new period reaches the cap, safe
retention removes ended periods that no open clock needs. If all 64 periods
are still needed, the start is refused until older owner questions are
answered or their overrule windows close.
There is no agent or CLI route. Start and return use the same fresh-login and
owner-proof checks as answers; every marked agent session gets the fixed 403
before a lock or write. A failed write leaves the old period unchanged.

For each away overlap, the time left at its start resumes at its `Until`.
Overlapping and back-to-back periods extend the moving deadline without
double-counting. A backdated start before the original deadline can take an
already-overdue owner question out of overdue; a period that starts after the
original deadline cannot revive it. Agent work, notifications, and delivery
do not pause. A Requests row for a question that also goes to an agent moves
only while the owner is its only open recipient, so a live agent deadline
never moves. Rulings keep their default time because the agent still acts at
the message deadline. Message `reply_by` values and Buzz text stay unchanged,
so the phone keeps the original deadline and every owner question keeps its
phone mention.

**I am back** ends only the active period whose server identifier the
control rendered. A stale or identity-less return cannot end a replacement,
even when the replacement reuses the same dates.
`Decided while you were away` then lists lead and standing-order agent
decisions created inside a
period. A row leaves when its paused overrule window expires; an owner reply
stays marked as answered. Restart and offline reads use the same snapshot.
Retention drops an ended period only when it overlaps neither an open
non-ruling owner question's creation-to-paused-deadline interval nor a
decision still inside its paused window. Dismissed open questions still count.
Questions without `reply_by` retain periods only when
`owner_question_reminder` gives them a reminder time. An incremental Watch
commit holds only changed messages, so it drops no period; the next full
board write applies the rule.

`older_obligations` folds unresolved obligations from before
`obligation_max_age` without adding them to the current items or headline.
It names the configured window, owner questions with their existing answer
controls, and counts for agent seats grouped by full participant identity.
Seat counts distinguish live wakes, off or dormant seats, and unknown
station evidence. Older owner answers use the same selection and settlement
revalidation as current questions. Older obligations never become current
work, blocking, overdue, or floor alerts merely because they appear here.

After the items, the owner's unread mail is one line per session with
count, oldest age and the `amq drain` command. Mail is not an item.

A `seat_waits_on_dialog` notice leaves the page's message list and its counts
when its prompt is over: a read after the prompt opened found the seat's
dialog state `none`, and the seat was active after the notice and after the
board saw the prompt disappear. Without that proof the notice stays. If the
board loses the proof, for example because a read missed the seat, the notice
returns until a new proof. The message stays in the mailbox, and the unread
count per session still includes it. The page has no list of these hidden
notices.

## Decisions

Run `amq-board --view decisions` for the read-only history.

Decisions lists retained `kind: decision` records, including two-way
and one-way records that are not eligible for the Inbox window. It excludes
standing orders and their withdrawals, which belong to Orders, and replies
that inherit `kind: decision` without decision context. Current
one-way choices wait in the Inbox as questions. An `Overrule: choose` todo
from the owner marks its direct-parent record `overruled`; another owner
reply marks it `answered_by_owner`; an owner-authored record is
`decided_by_owner`, and other records are `decided_without_owner`.
The view is read-only and links to the existing Inbox answer and overrule
cards. Web and text bound chosen text to 280 characters; JSON retains the
full chosen text and bounded 50 newest records alongside the integer total.

## Floor

The Floor is one plate per agent seat of the AMQ roster. A seat shows
when its wake is live, it shows activity inside `liveness_window`, it
has unread mail newer than `stale_after`, a current card names it, or
an open `todo` or `review_request` names it;
other mailboxes fold into one dormant count per session. Presence notes
older than the freshness window are hidden; `note_at` tracks text
changes, not liveness.

Epics and tasks with open blockers do not prevent a seat from taking a
ready task. The Floor and the Teams list show each excluded Beads ID and
the reason. Floor JSON includes `not_counted` on the station when this list
has entries. Without a confirmed open blocker, an ordinary task in progress
still counts.

Seats whose mailbox sits directly under the base root (no session) form
one group labelled "base root" and follow the same Floor rules as named
sessions. In a project that also has named sessions, base-root mailboxes
appear as a group in the Quiet part of the Floor; remove a stale one with
`amq cleanup --mailbox <handle> --root <base root>`. Reply,
Drain and Wake-check actions are not offered on these plates: they route
through `--session`, which cannot name the base root. Message is the sole
exception for one base-roster handle: the owner form sends a `todo` or
`question` with literal stdin text and an explicitly pinned `--root`.

The state is the first that matches:

- **Waits on a prompt** (`waits_on_dialog`) — the seat's terminal shows
  a permission prompt a person must answer there. Any open prompt reads
  this way at once; `dialog_wait` is when the prompt becomes a blocking
  Inbox item and a check problem, not a Floor threshold.
- **Limit reached** — the account reports a reached limit whose reset is
  ahead, and neither the seat nor any session on the account was active
  after the limit was read.
- **Stalled** — wake-eligible (non-passive) mail older than `liveness_window`
  waits, the last activity is older than that mail, and either a wake is live
  or some existence fact (usage, mail, or the seat's start) sits inside
  `liveness_window`.
- **Working** — measured usage activity inside `liveness_window`.
- **Unknown** — the inbox was not counted, or wake-eligible mail waits with no
  observed activity.
- **Off** — no wake is live and no fact of any kind (usage, mail, or the seat's
  start) sits inside `liveness_window`, even when unread mail waits, or doctor
  proves that the process of the managed seat has ended; this shows at once and
  comes before limit, error and mail states.
- **Not measured** — no usage record exists for the seat.
- **Quiet** — the seat is measured and the newest usage record is older
  than `liveness_window`.
- **May wait on a prompt** (`may_wait_on_prompt`) — an older prompt
  marker was never proven closed. A may, not a fact: it does not block,
  and it replaces Off, Not measured, Quiet and Unknown for an unconfirmed
  marker.

Activity is the newest of: the seat's last sent message, its last read
of mail, its newest usage record, and presence last seen when no wake
is live. The plate names the fact it used. The board never claims a
process is running, and it claims a process has stopped only when doctor
proves that the process of a managed seat has ended.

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
reset time shows only when it was read. The board records managed launch `role`, `cwd` and `model`, harness,
note and notifier mode, doorbell-parked and roster JSON keys from
`amq who --json` and `amq doctor --ops --json` at sync; `--json` carries
`stations` and `dormant_mailboxes` for every seat and dormant mailbox.
Project names come from the configured project, then the root folder name.
The user-only `title` display setting can replace that visible page name; it
does not change project identity, labels, hashes, or routing. An exact home
directory is `Home`; a native-ID folder uses its opaque reference.
The raw `Model.Dir` remains private routing evidence and is absent from model
JSON. The pane JSON `dir` field keeps its name but carries this project label,
not a filesystem path. Public bead aliases and source facts use the project
label when named, or the bead database filename when unnamed. A removable
worktree, service unit,
executable, discovery record, and binding home uses its own basename, `Home`,
or native-ID reference, never the project's name. Service operations still use
the real installed paths. Private snapshots retain source identity.

The raw launch working directory stays private. Where a seat needs a folder
label, Team and Coders show its basename, or `Home` for the home directory.
A native-ID folder becomes an opaque `container:` reference. Usage home labels
likewise use a basename, or `Home` for the current home, not an absolute path.
The Floor wake line shows `bridge not loaded` when doctor reports an
unloaded pi bridge for new mail. When doctor reports positive,
generation-bound pi-bridge `doorbell_delivery` evidence, the Floor row shows
`queued behind current turn`, `claimed, start unobserved`, or
`doorbell turn running` with the measured age source (`enqueued`,
`oldest unread`, `started`, or `last updated`) and a read-only `amq wake check` inspection
action for named sessions. A `held` delivery shows its cause and remedy with
the oldest unread age; it is not active delivery work. An otherwise quiet seat
with a proven `queued` or `turn_running` doorbell is not offered for idle work,
while dialog, model-error, and limit states retain their precedence.

## Team

Team reuses the same seat projection as Coders. A session is a team only when
it has at least one declared non-coordinator role. Other observed seats stay
under `Not on a team`. Every non-human declared role except `lead` and
`coordinator` is coder-class. A roleless member displays `Unknown`. The session
need not have a lead. The coordinator is routing evidence, not a member card.
Each page retains launch facts, Floor state, and seven-day seat usage. Team and
Coders show opt-in hook activity only inside `liveness_window`, as Floor does.
Status and Floor JSON retain the raw activity record, including `observed_at`,
for older-observation notes. Home prefixes are replaced with `~`; an absolute
path outside the known home contributes only its folder name. Harness and
handle never supply a missing model or role. Cost stays unpriced when the
usage record cannot price it, and hook activity does not change the Floor state.

The session's unique declared `lead` is its team lead. No declared lead displays
`no team lead declared`; more than one displays `ambiguous team lead`. Exactly
one declared `coordinator` across the published roster is the general lead.
Human mailboxes are not agent seats. These rules never infer identity from a
handle or presence claim.

The shared team record `<base-root>/extensions/amq-team/teams/<session>.json`
is read through the shared `internal/team` record reader.
Its `repo` supplies the header's repository folder name without exposing the
path, and its RFC 3339 `created_utc` supplies `open since` on open teams.
The HTML Team page lists a closed team only when its managed launch can be
resumed, and omits `open since`. Team JSON and text omit closed teams. The roster still supplies declared membership; the record does not
supply Mission text. The unnamed base roster has no team record. A new
named-session send accepts only the selected team's uniquely declared lead.
It rechecks the Team projection, shared records, and the live identity
records in the current rosters. A closed team, a session that is not a team,
or a recipient who is not the sole live lead returns HTTP 409 without sending.
With live owner write authority, each non-lead coder row in Agents also offers
`Change model`. Its label pairs the declared alias with the plain names of
the models reported under it. Lead, coordinator and unknown-role rows have no model control.
Static HTML and seat-pinned boards have no model control either. The action
and its recovery contract are described under Coders below.
A saved result still replays by its original action id. Base-root sends keep
their existing recipient checks.

Without a matching record, an absent record omits `open since`, and Repo is
the declared `.amqrc` project name when there is one. Else text and JSON name
the pinned base-root folder, and the page names the project folder.
File timestamps do not replace the recorded creation time.
The text always says `Mission: not in the team record`; the page says
`No mission set yet.` when there is no mission. Both quote the earliest
verified direct message to the declared team lead from the declared
coordinator or the owner, whichever came first. For a team with more than
one lead, the page quotes the first such message to one of its leads. A team
with no lead has no mission. The text labels are
`The first message from the lead,` and `The first message from you,`; the
page says `the coordinator` in place of `the lead`. If the
retained window may exclude earlier messages, it adds `among the newest
read`. Subject is preferred; otherwise the first 160 Unicode characters of
the body are used. Owner mission candidates are canonical p2p messages in
the team session, use the same 50-row bound and verified text, and do not
change the direct-message or thread counts. With neither message, the text
says `The lead has sent the team lead no message yet.` and the page says
`The coordinator has sent the team lead no message yet.` Neither fact
depends on an optional record.

With live owner write authority and exactly one declared lead, a rounded
message card stays open below the conversation, with its `To: team lead` pill
inside the card. The placeholder is `Message the team. The team lead passes it
on.` There is no message-kind selector; the lead classifies
messages. It uses the existing `send.handle` action with the selected session
and live declared lead. Static pages, seat-pinned boards, and teams without one
declared lead do not offer the form.
Adding a seat to an existing team is not a board action. This view does not
change team membership. Close team and Resume team use the existing managed
launch actions described below.

Conversation contains only canonical p2p messages with one recipient, between
the declared team members and the general lead, with evidence observed in the
current session. Seat facts and usage match both session and handle.
Custom threads, broadcasts, unrelated sessions and inferred roles are excluded.
A team with no declared lead, such as one started with `amq coop exec`, also
shows the threads with messages between any two of its seats or a seat and the
general lead, most recent first, and the owner questions of its seats without
a role. Those seats keep no role label.
At most six connections and the newest 50 messages per connection are read.
When a team with no declared lead has more threads with messages, the page and
text say that only the six with the newest messages are shown.
Each displayed message is bounded to 4,096 Unicode code points. Secret-shaped
text is masked and full hexadecimal commit hashes keep nine characters. A
closed long message keeps a visible eight-line preview outside its disclosure.
Native `Show all` / `Show less` expands the bounded text without another read.
Unreadable evidence leaves metadata visible but withholds its text explicitly.
Existing owner-question asks also join the timeline by time. Their sender's
session and handle must match a declared team lead, consultant or coder, or,
in a team with no declared lead, a seat without a role. They show the
question id, subject (bounded to 200 characters), state, and creation time,
without another history read. `owner_replied` displays Answered, a ruling
without a reply displays Accepted by default. A latest direct owner reply
labelled `discuss` displays Marked to discuss and still waits. Other open
questions wait for the owner. At most 50 questions per member are retained; a
cut window says older questions are omitted. A waiting
row links to Inbox only when that view is rendered. These rows do not change
the direct-message or thread counts.
`teams[]` in Team JSON carries these records and raw facts without display
labels or record paths.

The view orders header facts, Mission, latest direct team-lead report to the
general lead, Agents, and conversation like the reference Team page. It has no
forms or write handlers. The Inbox link is ordinary navigation. Its own
script only retains chat reading positions. One selected team is visible.

Read failures use their own sources: `Questions: <detail>.` for owner asks,
`Some messages were not read: <detail>.` for message failures, and `On and off
are unknown: <detail>.` for presence failures. An unavailable tool raises no
warning. Hook activity has no separate source status, so no fourth failure
line is printed.

## Coders

Coders uses the shared Team seat projection. The declared launch alias and
reported per-seat model IDs stay separate from each other and from request
outcomes. Last-message history uses already-loaded messages and exports only
a subject and timestamp, never a body. The columns are Coder, Model, Team,
State and Last message to its team lead. Coders is read-only. Configured Team
or Floor links stay inside the same page.

Team member cards and Coders rows use the same model label for every lead, coder
and consultant. A declaration with no observation shows `<declared> requested ·
not yet reported`; a matching observation shows the plain declaration; a
different observation shows `<declared> requested · running <observed>`. An
observation without a declaration is plain, and neither keeps the existing
empty presentation. Usage-off views show plain declarations because no
observation will arrive. Each value and the observation detail are trimmed,
cleaned, and capped at 80 runes with an ellipsis. JSON keeps the separate raw
`model` and `observed_model` fields. Team chart nodes also carry the optional
`model_label`, the same display label the page shows; `model` there stays the
declaration only. If a team record is unreadable,
roster models stay plain and the face explains that declaration status is
unavailable.

With authenticated browser write authority, a coder's row in Team → Agents
offers `Change model`. Unknown roles, coordinators, leads and teams without one
declared lead have no controls. The narrow-card layout stacks the selector and
its `Change model` button without dropping access on a phone.

A declared coder row also offers `Ask to remove <handle>`. This sends a fixed
question to the current team lead. The lead must stop the seat and confirm in
the thread; the board does not stop the seat or change the team record. Team
history changes only on a later real team event. The action rechecks the open
record, live coder role, roster and unique lead, and requires an unpinned owner
terminal. The browser cannot supply a lead, route, prose or context. An
identical action ID replays its saved result. The per-coder guard also keys on
the identity observation and team-record creation times, so a re-added coder
is a new generation and gets a new question. For the same generation, a new ID
replays a sent result. For a pending request, it recovers the marked question
or supersedes the undelivered pending record before sending once. An uncertain
result offers a read-only thread command and `Ask again`; that button clears
the saved browser ID but cannot bypass the marker and generation guards. Only named team sessions are eligible. Consultants,
leads, static pages and seat-pinned boards do not get this control.

The Models list omits aliases declared only by a coordinator. Other declared
aliases remain listed when no coder declares them.

The selector pairs each alias with any exactly reported model IDs and offers
only aliases declared in the same team. Owner prose and arbitrary metadata
are refused. If there is no alternate, the panel points to the team's launch
declaration. Another model alias can be added to the declaration in the
project's `.amq/launch.json`. The action rechecks the exact
coder, session, current alias, declared choices and launch generation, then
rechecks the coder in the exact queue root's live roster before reserving an
action. The legacy lead-question action also rechecks the live team lead. An
open team record supplies the displayed current alias through
`team.ModelAt`; launch identity aliases remain the fallback when no record
applies. A missing, closed or changed declaration refuses with HTTP 409 before
a journal reservation exists.

The action runs one `amq launch seat replace --root <session-root> --handle <handle> --model <alias> --keep-conversation --stop --wait 15s --if-generation <generation> --json`.
It does not send the lead a model-change question. A model-only edit inherits
an exact trust record for the current declaration. For any other declaration
the command refuses before a stop, and the panel shows what the owner must
trust: the authority lines, every initial and resume instruction, the other
declared fields and the launch plan, as `amq launch seat replace` prints them
in a terminal. The panel numbers each line of that text, so the wrapped part of
a long line has no number. A seat that declares `resume_policy: fresh`, as the
board's own teams do, keeps its conversation for this one replacement; a later
normal launch starts it fresh again.

**Confirm and change model** starts a new action with its own ID and the
payload `{"version":1,"trust_digest":"sha256:..."}`. The board accepts it only
when a refused action asked about that digest for the same session, seat and
model, then adds `--trust-digest <digest>` to the command. The command makes
the decision: it trusts the declaration only when its current digest is equal.
A declaration that changed after the owner read it refuses before a stop, and
the panel shows the new text. The journal keeps the digest and never the text,
so a replayed action returns its refusal without the text, and a page reload
needs **Change model** again. A text over 256 KiB is not cut: the refusal names
the terminal command. A board that runs in an agent session cannot confirm.

After a confirmed
replacement, or after the live execution ticket confirms that the model
already runs, the action updates only that seat's `Seat.Model` through
`team.EnsureRecord`, which appends the change to `team.ModelAt` history. The
old model remains in force before the change time. Clearing a model is not
offered. A definite refusal leaves the team record unchanged. If the seat is
using the new model but the team record update failed, the action stays
indeterminate and never retries blindly.

A live Pi seat uses the existing native conditional stop: exact generation,
idle TUI, empty editor, no extension prompt, and a fresh recheck immediately
before shutdown. A wake that starts a turn returns `seat_busy_in_turn` without
stopping Pi. An external inject-via wake refuses before shutdown. The
replacement also requires a dead old pane and stale old-holder leases before
it resumes the saved conversation. Every failure after a proven stop keeps its
specific reason and stays indeterminate. Only allowlisted refusals before the
native stop are definite. A live, acknowledged ticket for the requested model
updates the team record without another stop. Other live providers and live
holders in terminal tabs keep their existing refusals; exited supported seats
use the ordinary exact-ID resume path.

A committed result shows `Replaced with <alias>; conversation resumed`; an
identical replay does not run the command again. A definite refusal also
replays without another command when its exact action ID is retried. The
browser clears that ID after showing the refusal, so the next click starts a
new attempt. A pending or ambiguous replacement keeps its ID, stays
indeterminate and never retries blindly. A declaration change is not proof
that the provider's reported model IDs changed.

The owner's durable journal preserves the request fingerprint, checked scope,
and replacement payload, never owner prose. Changed reuse of an action ID is
refused. Pending or ambiguous replacement shows `Result unknown. ` plus the
reason, which names the seat and replacement journal. Legacy
`model.change.request` journals remain readable and retain their original
lead-question behavior. Released readers
ignore replacement records because they use the existing generic payload with
no legacy `model_change` field. Corrupt journal state disables new requests
and reports that model requests were not read. Static HTML has no model-change
forms or execution authority.

## Cost

Spend is the list-price equivalent in US dollars: each token class
times that model's list price per million tokens. A subscription is
not billed this way. Fast-mode, batch and regional multipliers are not
applied. Prompt-length tiers and the recorded cache-write split are
applied. The shipped price table is `internal/board/usage/prices.json`;
the longest accepted match wins. List-price rows keep model-prefix matching.
Only `public API equivalent` rows accept an organization prefix or an
optional `suffixes` entry around the public name at model-name delimiters;
an unlisted suffix stays unpriced. A `dated` row accepts only its exact id
or that id plus `-YYYYMMDD` or `@YYYYMMDD`. Override or extend it under
`{"usage":{"prices":{"models":[...]}}}` in `~/.amq/board.json`.
The `families` object beside `models` maps a bare model name to its fallback
full id; `{"usage":{"prices":{"families":{"sonnet":"claude-sonnet-5-5"}}}}`
replaces one. A bare response uses the most frequent full id of that family
in its root session first. Context suffixes such as `[1m]` and pi provider
paths are removed before grouping and pricing. Price entries can carry
`kind`, `note`, `source`, `checked`, `dated` and `suffixes` metadata.
For example, a user override can set `"suffixes":["-x1"]` on a
`public API equivalent` row to accept `acme-host/orgname-glm-5.3-flash-x1`;
shipped rows deliberately carry no deployment suffixes.

Claude and pi record each response's model in `message.model`. Codex reads
active rollouts under `sessions/` and flat `archived_sessions/rollout-*.jsonl`
files. It counts each native `(thread_id, response_id)` once in its owning
rollout, using the request model or the preceding `turn_context` model.
Legacy turns without request records contribute increases in the thread's
cumulative counters. A count without a model appears under `unknown model`.
A Codex thread that is resumed after a login switch stays counted to the
account that created it.

A request whose prompt is over an entry's `over_prompt_tokens` is
priced whole at the entry's `over` rates. If a Codex legacy increase exceeds
the threshold and its individual prompt sizes are unknown, or if a fork's
legacy overlap cannot be established, the model retains the unpriced tokens.
The account detail reports `N usage events with unresolved request cost`.
Cache writes Claude Code and pi record
as 1-hour writes are priced at `cache_write_1h`; the rest at
`cache_write`. A cost pi recorded keeps its own kind in
`cost_usd` and `cost_kind`, unchanged. `list_price_usd` and
`list_price_kind` carry the independent public table figure for every
priced event, including pi events with a recorded amount. Estimated
model and seat rows show the public figure separately; metered figures
keep the recorded amount. Roster chips retain one recorded-cost figure.
Fleet list-price totals, their shares and turn figures use only the public
table pair. `unpriced_tokens`, `doorbell_unpriced_tokens`, and
`owner_unpriced_tokens` retain their native unresolved-cost meaning.
`list_price_unpriced_tokens` counts tokens without a table row even when a
recorded amount exists; the prefixed `doorbell_` and `owner_` variants carry
the same public coverage for turns and shares. `doorbell_list_price_cost`,
`owner_list_price_cost`, and `doorbell_list_price_median_cost` supplement the
existing native turn fields. Public turn figures and their shares use these
fields and the public unpriced counts; metered figures retain native costs
and counts. A recorded amount never suppresses a table lookup or substitutes
for a missing price. The override
accepts entries shaped `{"match":"<id>","input":0,"cache_read":0,
"cache_write":0,"output":0}`; every class except `cache_write_1h`
(default `cache_write`) needs a price from 0 to 1,000,000. A refused
entry, a later entry with a match already listed, or a family without a
name and fallback logs a warning and is ignored.

Cost is shown per model and per seat over 7 d, with a 5 h and 7 d row
each. Every usage row keeps total `cache_write` intact and exposes its
recorded lifetime split through seven optional JSON fields:
`cache_write_5m` (explicitly recorded 5-minute cache writes),
`cache_write_1h` (explicitly recorded 1-hour cache writes),
`cache_write_unknown_ttl` (cache writes whose lifetime was not recorded),
`cache_write_5m_list_price_usd`, `cache_write_1h_list_price_usd`
(independent table list-price costs for the explicit 5m and 1h subsets),
`cache_write_5m_unpriced_tokens`, and `cache_write_1h_unpriced_tokens`.
An absent token key means zero. An absent `_list_price_usd` key means that
bucket has no table price, and its tokens are counted in the matching
`_unpriced_tokens` field. Unknown-TTL writes include Codex transcripts,
legacy snapshots, and the non-1h remainder of pi records that report only
`cacheWrite1h`, so `cache_write_5m + cache_write_1h +
cache_write_unknown_ttl` always equals `cache_write` on counted rows. The
Usage text view prints a `cache writes by seat` line beside the seat cost
block, the Cost web table renders a `Cache writes (5m / 1h)` column, and
seat tooltips show the token split beside total cache writes without
folding cache reads into `fresh` or altering recorded provider costs.
On a seat with two account kinds, money, shares and medians stay
within a kind or are withheld when attribution is not established. Each model has a trailing row per billing kind. Shared models keep
subscription estimates, metered amounts, internal tokens and unknown-kind
estimates separate. Inactive cap facts remain on account detail
without floor alerts. The quota headline names each active subscription and
its current windows, or its spend caps and credit balances when it has no
current window. The smallest reported remaining percentage comes first.
Percentages are rounded to whole numbers. A balance without a reported
limit or reset appears on its own. A past reset stays in
account detail as a historical reading.
Tokens of a model with no price are never priced at zero; the
figure that leaves them out says so through the public and native counts
above. A
plan window half used and used faster than its clock reads, for
example, `5 h 62% used at 40% of the window: on pace to reach the limit
before it resets`.

Claude Code's native `session-owner` record identifies subsequent usage in
that session. The first dated record under an owner establishes the earliest
observed time for joining a status-line reading. A home with no identified
sessions has one account keyed by `provider@<canonical-home>`. When a home
also has identified sessions, spend without an owner uses the separate
`#unattributed` key. A declaration can spell a home under `~`.

For an identified Claude account, the board uses the declared billing kind
first, then a current five-hour or weekly status-line window from its
transcript, then a matching organization from the login status. A complete
native home read showing one owner can also use that home's consistent
login kind and plan. After a login switch, the board shows the home's login
kind on the previous sole owner until the new login records its first turn.
The JSON field `kind_source` identifies these sources as `declared`,
`statusline`, `harness`, or `home-login`.

AMQ `claude-print` records `rate_limit_event` stream readings for its pinned
Claude config home. An owner with another worker can instead relay documented
status-line JSON or one stream-event line into `amq-board statusline`; the
stream path uses `CLAUDE_CONFIG_DIR`, or `~/.claude`, to identify the home.
These feeders read only the documented home attribution, plan windows and
reset times, never the transcript, credentials or Claude settings. The relay
always exits 0 without output. Current live Claude windows print the percent
left, reset time, reading age and, for a stream reading, `from Claude stream`.
The newest reading wins across sources, and a partial stream event preserves
the other known window. Without one, Claude shows
`No pre-limit quota reading (terminal status line not wired; use AMQ
claude-print or pipe Claude rate_limit_event lines to amq-board statusline)`;
saved post-rejection resets still display separately. A turn mixing priced
and unpriced responses marks its priced cost as a lower bound and does
not claim the whole seat or fleet share.

Reported kinds are subscription limits, metered dollars, internal tokens,
and unknown tokens with a labeled estimate. The combined fleet never shows
one dollar total across kinds; subscription figures explicitly say
`Estimated list-price equivalent · not billed`. When a new read is less
complete than the last full read, or the watch's reads fail or are late, the
Cost face keeps the last complete figures and names their reading time.

Accounts group under their provider. Current logins list first with their
active harness home; after a login switch the retained account reads
`inactive` with its reading age and reset detail. Each account prints its
key for use under `usage.accounts` in `~/.amq/board.json`. Homes under the
user's home print as `provider@~/relative`; other homes print as
`provider@container:<opaque>`. The board falls back to the opaque alias when
the home-relative form does not round-trip through settings. Both forms are
accepted and declare the same account without publishing its absolute path.
Opaque aliases are scoped to this install's `board-label-key`. An alias from
an older, pre-keyed board version is ignored with a non-fatal migration notice
that names the current replacement. A declared
internal account reports tokens rather than a public-price total. A
subscription's dollar estimate is explicitly not billed. A session without
a structural login identity is labeled unattributed instead of being merged
into the current login, and never alone raises an active-account near-cap
alert.

`sync --watch` reads transcripts in a short-lived child process, so their
memory goes back to the system after each read. It starts one with a pass when
the last start is at least five minutes ago, runs one at a time, and publishes
the figures when the read is done; the child then merges the machine history.
A usage figure on a busy board can therefore get about five to seven minutes
old, plus the time of one read: a child starts with a pass, a pass publishes its
figures, and passes on a busy board are at least one minute apart. On an idle
board the ten-minute pass starts the next read. A new plan limit also reaches
the board with the next read. Before the first read is done, the board says that
it is not finished yet. A read that fails, or a child that takes longer than
four minutes, leaves the last figures, writes one log line, and is tried again
at the next interval. The child ends with its watch. Its budget is at least one
minute and 4 GiB, or `usage.budget` when that is larger; the time has a limit of
three minutes. Model stops of Pi seats are not part of this: each pass reads
them from the new end of the session files. One-shot `amq-board sync` reads
transcripts itself.

The child is the same release as its watch. On Linux it starts from the running
program, so an upgrade of the file on disk does not matter. When a watch runs
directly from a file that was replaced, on Windows or on macOS without its
private copy, the log says that the watch must be restarted.

### Usage of several computers

The Cost view can count the usage of all your computers. On each other
computer, keep `amq-board sync --watch` running: it collects the usage history
that `amq-board usage-snapshot --json` prints. On this computer, list the
command that gets that output in `~/.amq/board.json`:

```json
{
  "usage": {
    "hosts": [
      {
        "name": "laptop",
        "command": ["ssh", "-o", "BatchMode=yes", "laptop", "amq-board", "usage-snapshot", "--json"]
      }
    ]
  }
}
```

`amq-board sync` runs the command without a shell and stores the reading for all
boards of this computer. A command that asks a question gets no answer, and one
that takes more than 15 seconds is stopped. A watch reads each computer at most
every five minutes, also after a failure; an `amq-board sync` that you start
tries a failed one again at once. A view runs no command.
A project's `.amq/board.json` cannot name computers.

A snapshot has the token counts and list prices of each hour, model, session and
project. It names a session by a hash and a project by its label, and has no
message text and no path. It covers 30 days; `--window` changes that.

"By computer" shows the part of the total that each computer gives. A session
that was copied to a second computer counts once, on the computer with the
larger count for that hour; a session that continues on both computers in the
same hour counts the larger copy. The total says `at least`, and names both
computers, whenever they share a session bucket: unequal cumulative counts do
not prove that one copy contains the other, and work done on both can be left
out. It also says `at least`, and names the computer, when this computer or
another gave no reading, its reading is more than 30 minutes old or not
complete, or the window starts before the time that
its snapshot covers. A failed read keeps the last good reading. So does a new
reading that does not fit: all readings together can have 64 MiB. The page shows
a fixed reason and the exit code; run the command by hand to see its own error.

The login lines come from this computer only: a login that several computers use
counts only this computer's part there.

## Status

`amq-board --view status` joins one publication's check problems, declared team
and coder activity, source coverage, open requests and lead-turn shares. Text,
HTML and selected JSON share the same projection. Exact sessions and seats join
role and problem evidence; an unset session does not absorb an ambiguous owner.

Missing readings, optional absent tool homes and unmeasured checks stay distinct.
Unavailable totals are withheld rather than printed as zero. Partial request
history reads `at least N open`, and costs or lower bounds follow the same usage
records as Cost. Status does not infer provider or local-process health, running
models, or facts outside the publication.

The `Computer load` line covers the whole computer, with the programs of all
projects, not only this board's agents. Each sync pass reads the 1 and 5 minute
load averages, the number of cores and the available memory, which is the memory
that programs can get without swap. On macOS that is free memory plus cached
files; on Linux it is `MemAvailable`. JSON has them in `status.machine` with
`read_at` and a `state`: `current`, `old` after 20 minutes (two idle passes of
the watch), or `unknown`. A value that was not read is `unknown` in text and
`null` in JSON, never 0. Windows has no reading. The board makes no decision
from these numbers.

## Requests

Every recorded `question`, `review_request` and `todo` in AMQ history
is a request, outside task and work counts. The board keeps facts and
observations apart.

A direct reply is a message whose last ref is the request, sent by a
recipient. Later thread activity is secondary context. Neither means
answered or finished.

When a scoped recipient sends a nonclosing `status` directly referencing the
request, Requests shows that recipient's latest partial handback
(`latest_progress` in JSON: source seat, time, and the safe summary or a
non-consuming local read command when available) beside the bound task's
recorded tracker state and the obligation state (`open`, `closed`,
`out of window`, or `unknown`). A partial status leaves an open request open,
and an older update, another seat's same-thread chatter, a closing status, or
an unbound bead never overwrites it. Expired requests outside
`obligation_max_age` never claim closure, a closed bead beside an open request
shows both facts, and incomplete history or tracker reads preserve unknown
source state.

A recipient's scope comes from the AMQ record (`reply_to`,
`reply_project`, and `amq thread list` per copy root). The board never
guesses a session from a bare handle.

Requests from the last 14 days are Recent; the rest are Older, or
Undated when the time is missing, unreadable or in the future. The
Requests headline counts the Inbox items, so it always equals Needs
you. The section also reports requests to agents with no direct reply
("N recent requests to agents have no direct reply observed") as request
coverage, not owner-waiting work. Open agent todos and review requests are
counted separately in Flow and named on the Floor.

An unclosed request older than `obligation_max_age` expires, as in
`amq thread open`, and leaves both Needs you and the overdue check. It stays
visible in Older with obligation state `expired` and the words "open before
the obligation window"; eligible owner withdrawal uses the existing settle
path. The folded Inbox retains the same unresolved records for action.

## Standing orders

Open **Rules** on the live board to add, withdraw or change
an active order. An order can address all project seats, one role, or one
session. Text, JSON and HTML show the audience; legacy orders remain
project-wide. Scope controls delivery, not authorization. Read the same orders
with `amq-board --view orders` or `amq-board --view orders --json`.

An order is a local decision message from the reserved owner handle `user`
with the label `standing-order`. To withdraw one, the owner sends a decision
labeled `standing-order-withdrawn` whose `refs` includes the order's message
ID. Change writes that withdrawal and a linked replacement whose `refs`
includes the withdrawn order's ID, preserving the original audience. The live
board keeps the canonical records in the owner's base mailbox and sends a
passive status notice to every matching seat in the `standing-orders` thread.
If a notice fails, the saved record keeps its ID and the action names the
recipients without delivery. Optional `order_audience_role` or
`order_audience_session` context records the audience.

The coop SessionStart preamble lists each active order for the seat's session
and managed-launch role. This read uses the canonical base records, so a seat
created after an order also receives it at startup. Notices and the SessionStart
list are advisory context; agents decide how to act on the orders.

## Work dispatch

The board has no dispatch controls. Assign, move and finish beads with
`amq dispatch assign|move|finish` in a terminal; AMQ's `dispatch` authority
rules remain the sole authority.

## Models

Open **Usage → Models** to compare delivered-task quality and cost by model,
team and task size for the report's window. The table shows first-pass rate,
mean rework rounds, takeover rate, escapes, false done, and cost per accepted
task. `tasks.delivered` is the delivery cohort; `tasks.awaiting_review` counts
its tasks whose last verdict is absent or fix. Text shows these counts as
`n=<delivered> (<k> awaiting review)`. Only settled tasks, whose last verdict
is pass or takeover, enter rates and miss counts. All findings from all their
review rounds count, including reviews recorded after the report window.
A miss rate is findings divided by settled tasks, not the percentage of tasks
with findings. It can exceed 100%: 31 findings over 30 settled tasks is 103.3%.
Text shows the finding and settled-task counts beside each quality-change rate.
Each model's top miss types
open inline with task, commit, verdict, severity, and brief-coverage examples.
Repository examples show only the directory label, never a machine-local path.
The window's coverage and the unmatched-message rate stay visible above the
table. A null rate or unavailable cost displays **unavailable**, or **not read
yet** for usage that the next pass reads, never zero; a partial cost is marked
as a lower bound.

Task JSON carries these facts in `cost`; aggregate rows carry them in
`cost_per_accepted`. Both have `status`, `usd`, `reason`, `priced_rows`,
`accepted_rows`, and optional `cost_kind`. Task cost adds `tokens`,
`token_status`, `token_rows` (the rows with a token count), and
`active_seconds`. With the reason `unpriced_rows`, `usd` leaves out usage rows
that have no price, while `tokens` still counts them. Aggregates add
`covered_tasks` and `accepted_tasks`. Status is `ok`, `partial`, or `unavailable`. Reason codes are
`no_rows`, `unpriced_rows`, `worker_only`, `not_exclusive`, `partial_coverage`,
`usage_history_incomplete`, `not_read_yet`, `start_unknown`, `end_unknown`,
`takeover_unmeasured`, and `lead_history_unavailable`. Cost kind distinguishes `provider-billed`, `catalog
estimate`, and `mixed estimates and billed`. A mixed sum is labeled wherever
it is displayed. An exact-cost read failure makes only cost unavailable; a
valid published Usage history view remains available. The watch stores the
responses of the settled tasks in each history pass. A report uses this stored
answer at any age, prices it with the current table, and prints one line such
as "The usage history is 4 min old; usage of 2 conversations is not read yet."
A task whose usage is not read yet has the reason `not_read_yet` until the next
history pass; the other tasks keep their cost. A project without a stored
answer gets its report at once: each cost displays **not read yet**, and one
line says that the next usage pass of `amq-board sync --watch` fills it. The
report never reads the whole history itself. Open work stays
overlapping until a close proves it ended. A later assignment never proves
abandonment, so later close evidence cannot change an earlier `ok` answer.
An idle lead needs a mapped conversation on a harness the history reader
supports. Other lead mappings report `lead_history_unavailable`, not `ok`.
A self-addressed dispatch-land delivery is participant evidence, not a close.

Task evidence joins only within its native session root and actual message
copies. Equal task and message IDs in another session stay separate. Reviews
and audits use the same scoped join. An audit also requires an exact SHA and
marks at most one delivery. Unmatched in-window evidence keeps a canonical
order diagnosis. An unmatched review retains reviewer evidence but verifies
no commit. A `fix-of` resolves only within its own scope. If the original has no
earlier delivery there, a scoped placeholder retains the escape and
`original_delivery_missing`; it never changes another session. Session roots
and reviewer owner roots never enter public JSON.

Use `amq-board --view models` for the same data as text or add `--json` for
the typed report nested under `models`, with the report schema preserved.
Empty lists remain `[]`. The HTML view uses the report attached by the
model-quality collector and states when a snapshot has no report.

The report's `unattributed` object counts delivered tasks without usable
attribution in `delivered_tasks` and groups their reason codes in `reasons`.
Text and HTML also state this count, so missing model evidence does not look
like no work. A row counts its tasks by source: `confirmed_n`, `observed_n`
(omitted at zero), and `declared_unconfirmed_n`. No model is inferred.

`amq-board models --json` emits the report itself (schema `1`). Add `--tasks`
to emit the history's report, tasks, and findings; empty findings are `[]`. Only this
task face includes
the machine-local repository path for the audit worker; board and report faces
use the repository label. Tasks are filtered to the report window. Add
`--sample N` for a deterministic, duplicate-free sample of at least 20 tasks,
preserving audited flags and evenly spreading pass/fix and size rows. An
`--auditor MODEL` excludes the auditor's own model, including its approved
alias/native ID pair. The default window is 7 days; `--since` selects another
duration. Tasks and audit gates measure the last complete period, aligned
with `time.Duration.Truncate` in UTC. Their sample seed and audit completion
stay fixed throughout that period. Reports and tuner gates use the current
trailing duration. An invalid flag combination exits 2; an unavailable history
or insufficient valid sample exits 1. If a report has unknown code
`invalid_event`, stderr names at most three malformed message IDs. These IDs
are diagnostic only; stdout remains valid JSON when requested. `models --gate tuner`
exits 0 when a model has at least 30 findings of one miss type and no template
change is in flight, otherwise it exits 3. The output names the highest-count
model and miss, preserving report order on a tie. An open `quality-change`
todo or `quality-proposal` question holds the gate. A `Leave unchanged` answer
holds the same model and miss for 14 days. `models --gate audit` uses the same fixed-window deterministic sample. It
exits 0 while an eligible sampled task remains unaudited, or 3 after all 20
are audited. `--gate audit --auditor MODEL` applies the same self-audit
exclusion. An incomplete history or fewer than 20 eligible tasks leaves the
gate not due. Gate JSON includes the decision and reason, plus tuner model,
miss, and count when due.

One open todo labelled `quality-change` tracks the approved template edit. Its
flat context carries `event`, `model`, `miss`, `template`, `edit`,
`baseline_rate`, `baseline_n`, `baseline_since`, `baseline_until`, `started`
and `window_seconds`. The baseline ends exactly at `started`; `window_seconds`
records the baseline duration. The current measurement covers
`[started, started+window_seconds)`, so it has the same length as the baseline.
Thirty settled tasks or `started+14d` makes `review_due` true; neither closes
the fixed window. Record a rate only when `current.verified` is true, with
`n = current.n` settled tasks. The report's `quality_change` shows the baseline
and current miss rate. At verification time the baseline is recomputed over
`[baseline_since, baseline_until)` from observed history. The todo's original
values are shown only as the recorded baseline; missing baseline history makes
the recomputed baseline unknown. Baseline and current rates use settled tasks,
whose last verdict is `pass` or `takeover`, and all findings from every round
on those tasks. A later review still joins its task's delivery cohort. Both
sides use one review rule: until 72 hours after that side's window closes,
unsettled tasks leave its rate in progress. After 72 hours, at most 10% of its
delivered tasks may be excluded as unsettled; text shows the settled count and
the excluded count. More than 10% makes that side unknown. While the current
window is open, text shows settled-task progress and `unknown`. `pending_reviews`
counts selected tasks that have not settled. The lead decides and closes the todo.
The board never edits the template.

## Check the floor

`amq-board check` reads the published snapshot, not sources. After
`amq-board sync`:

- `seat_model_error`: the last message in the ready Pi seat's session file is an
  assistant model error. Rows that are not messages do not clear it. The floor and check show the first line (up to 120
  characters) and the remedy `retry or pick another model in the seat`. A new
  turn clears the stop, and an open prompt takes precedence. A connection,
  timeout, or upstream 408/5xx failure receives automatic ordinary-wake retries
  after 2, 4, 8, and 16 minutes, then every 30 minutes. The retry schedule
  persists per session, seat, and conversation across later failed assistant
  events. A queued or running doorbell holds the next floor retry; a completed
  turn, a terminal auth/quota/content error, or a conversation change clears it.
  Retrying sends one status message through `amq send`; it never restarts or
  reconfigures the harness. The floor notice says when these retries are on.
  The notice lists known open requests for that session and handle, the seat's last direct
  status on each, and its assigned cards. Inspection commands read the request
  or card. Partial source coverage leaves additional assignments unknown.
  A provider error alone does not identify which request failed or prove that
  the seat exited.
- `seat_stalled`: a seat has unread mail and shows no activity since it
  arrived. The notice includes the doorbell state and its measured age when available.
- `seat_wake_dead`: a seat that holds open work or unread mail lost its wake
  and shows no evidence inside `liveness_window`. One dead seat names its own
  `amq --session <session> wake check --me <handle> --json` remedy; several
  dead seats of one session aggregate into a single fleet-wide problem naming
  every dark seat, so a simultaneous drop reads as a fleet event, not seat
  churn. Sessions never aggregate together. A quiet seat with recent
  evidence, a live wake, a parked doorbell, a fresh start, or an idle seat
  with no work and no mail raises nothing. But a managed seat launched with a
  wake that runs without one, also one restarted on purpose with
  `coop exec --no-wake`, raises `seat_wake_dead` at once, because doctor
  reports its doorbell as `no_wake`. A seat already carrying a silence
  or stall problem keeps that single notice with the wake-check remedy
  appended: silence guidance alone never says the seat cannot drain until
  its wake is restored. Model-error, limit and dialog seats keep their own
  alert untouched. Detection only: the board never restarts a wake, and
  `restart_capability=agent_safe` stays the wake layer's contract.
- `seat_silent_on_work`: a seat holds an open `todo` or `review_request` (or
  an `in_progress` bead whose `bd` `lease_expires_at` has passed) and shows no
  mail or usage past `liveness_window`, or holds an open request / expired
  bead lease while wake-eligible unread mail waits past `liveness_window`
  without a drain. A local request for a closed Beads card no longer counts
  as active work. The closed-bead link is the request's `context.task_ref`
  or a full bead id mentioned in its subject, labels, or thread name,
  verified against a fully-read Beads source; a reopened, unlinked, or
  partially-covered request keeps normal silence detection. The Requests
  view offers the `amq thread settle` remedy for the verified-closed row. A recipient's latest direct status with label `blocked` or
  `blocked-*` holds only that request's silence reminders; the request stays
  open and other notices continue. Later direct non-blocked status re-arms
  them. Each open request has its own incident and owner-only
  `amq thread settle --me user ...` remedy.
- `seat_at_limit`: a seat is at its plan limit and owns current work. The
  notice gives the reset time when the harness reports one.
- `account_near_cap`: an active harness account's freshest cap or
  weekly-or-longer current window shows 90 percent or more used. The newest
  fact for each cap/window decides before the threshold: an older 95-percent
  reading beside a newer half-used one raises nothing. A future reset keeps
  that reading current. Each recipient gets one notice for that account until
  its known reset, even if the account disappears from an intermediate read.
  Accounts with different keys keep separate notices. A rolling plan window needs its reset; a cap without
  one uses the 15-minute limit bound. Retained inactive identities do not
  raise rolling-window alerts; legacy cap snapshots keep their cap rule.
  Claude Code reads percent-left windows from the owner-wired terminal status line;
  when that relay is off, its account explicitly says so.
- `ready_not_started`: a seat with nothing in progress is idle or off
  and has ready work assigned, past `ready_grace` (default 15 m). A linked
  open PR places the work in review, or in progress for a draft. For an
  assignment naming only a handle, recent activity in any of its sessions
  counts toward the grace period.
- `idle_seat_ready_work`: a live seat is idle (`Quiet` or `Not measured`,
  no unread wake-eligible mail, no in-progress or ready card, and no open
  `todo` or `review_request`) while an unassigned ready bead waits to be claimed.
- `ready_queue_low`: zero unassigned ready beads remain (with a healthy
  `beads` source) while at least one live seat sits idle with no active card
  or open `todo` or `review_request`.
- `merged_pr_open_bead` alerts the configured lead when a bead is still in
  progress more than ten minutes after a linked default-branch merge and has
  no open linked PR. The notice lists the candidate PRs so the lead can verify
  acceptance, finish the bead, or track a repair. Both Beads and GitHub must
  have fresh, complete readings.
- `in_progress_not_worked`: a card has been in progress longer than
  `liveness_window`. The owner has measured usage and shows no activity
  during that window. Sent mail and read receipts count as activity. For
  a handle-only assignment, the check includes all sessions of that handle.
- `seat_waits_on_dialog`: a seat's terminal holds a prompt marker a
  person must answer. The prompt markers are the Claude Code and
  agy permission and question dialogs, the Codex permission requests,
  the pi prompts, and the coop exec Startup markers of Claude Code,
  Codex and Cursor. A request that Codex is set to review itself
  (`approvals_reviewer = "auto_review"`) counts only when the Codex
  session shows no progress for two minutes, and the notice says so.

The Floor and plain-text `amq-board check` group `seat_silent_on_work`
incidents into one bounded dormant summary when the obligation itself and the
seat's newest mail, usage, presence, or recorded start are all more than 48
hours old and no wake is live. It omits an unconfirmed prompt marker only
when that marker itself is more than 48 hours old. Confirmed `state=open`
dialogs, recent or undated unconfirmed markers, and live or recently active
seats stay active. Dormancy also requires a fresh complete AMQ read and a
fresh, complete, non-held usage read mapped to the seat; missing, partial,
stale, disabled, or unlisted measurements stay active. A missing live wake
alone never proves dormancy. `amq-board check --json` is the complete
drill-down: it retains every known open obligation, owning session, and
owner-only withdrawal remedy. Both text and JSON exit 6 when any underlying
problem exists. Plain check, the Floor, the health count, and notification
routing share one active row per live session/handle: its first silent-work
request. JSON still contains every request. Dormant incidents are not re-sent,
but their notification history is retained until the incident resolves.
- `reply_overdue`: an overdue agent reply, owner question or ruling
  is past its time; the sender reads the thread, follows up on an
  unanswered question, or takes the stated default for an unanswered
  ruling. Set `owner_question_reminder` (for example `48h`) to give owner
  questions without an explicit deadline a reminder time. Unset leaves
  reminder times off, and `0s` disables a user-file setting in a project
  file. The notice goes to the `--notify` recipients; `user` must be in that
  list to remind the owner. The question still has no default answer, and
  explicit clocks, rulings, and permission-learning questions are unchanged.
  A reminder at or above `obligation_max_age` (default 14 d) never fires
  because the request expires first. The first enablement sends one notice
  for each open question already past the limit.
- `news_overdue`: a request's first-news clock passed without news
  from its owner. The floor skips a local request whose task reference names
  a closed Beads card.
- `instruction_overdue`: an explicitly promoted instruction or decision has
  had no progress for at least 24 hours. The alert is generic and never includes
  the owner words; details stay in the owner-only view. The clock starts at
  promotion and resets to newer scoped status progress from the assignee seat in
  the instruction's canonical session (the base root), on dispatch requests whose
  refs contain the instruction ID or promotion ID. Other seats, session roots,
  queues and todos without those refs do not reset it. Standing orders, plain legacy owner mail,
  unpromoted, resolved, conflicted, future, and invalid-time records do not
  raise this problem. Plain owner mail keeps the existing `reply_overdue` and
  `news_overdue` rules.
- `promise_overdue`: an open promise on a promoted instruction has reached its
  due time. `PROMISE OVERDUE` shows only the instruction ID, promise number and
  due time; promise text and re-date reasons stay in the owner-only instruction
  view. The incident key is instruction ID, promise number and due. A re-date
  produces one new notice, and a future re-date or close clears the problem.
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
listed recipients are distinct and validated live before the first send.
If a listed recipient is itself the affected seat in the routed session, the
owner mailbox (`user`) also receives `seat_waits_on_dialog`, `seat_stalled`,
`seat_at_limit`, and `in_progress_not_worked` notices once per incident.
When a prompt in the routed session has waited 15 minutes, the owner receives
one notice for that prompt, including its recorded tool or prompt name when
available. When an open, posted, remotely answerable dialog exists for that
exact prompt, the owner's notice also offers a one-step answer: the Buzz
channel name, the remote dialog id, and the exact answer hint, alongside the
`--locate-seat` inspection command. Notices to the other listed recipients, and
prompts without that explicit dialog linkage, keep `--locate-seat` only.
Each `seat_waits_on_dialog` notice names its prompt in `context.floor_incident`.
The configured `dialog_wait` still controls notices to the listed recipients.
- `fleet_stalled`: at least three counted seats whose last activity is past
  `liveness_window` stop inside a two-minute window. Their separate
  `seat_stalled`, `seat_silent_on_work` and `in_progress_not_worked` problems
  become one incident naming each seat's reason and last activity. These seats
  must be a strict majority of the session's counted seats. At least three
  seats with the same normalized model error inside the same window also form
  one incident; each individual error still feeds the bounded retry planner.
  Dead wakes, dialogs and plan limits keep their own findings. The check reads
  available bytes on the queue root's volume live; below 1 GiB free it states
  that fact. A failed disk read leaves the shared-activity incident without a
  disk claim. The disk value is not published. No seat or wake is restarted by
  this check.

  Two or more counted seats of one session whose last turn ended on a model
  connection failure also form one `fleet_stalled` incident, whatever the exact
  error text and time of each failure. The incident names the cause and lists
  the seats. It replaces their `seat_model_error`, `seat_stalled`,
  `seat_silent_on_work` and `in_progress_not_worked` problems; the floor still
  shows the state of each seat. Only the observer's session gets this notice.
  - A session sends one notice for each outage. A seat that joins changes the
    list on the board and sends no new notice.
  - A seat leaves the list when the model answers it. A seat also leaves when
    its failure is more than 45 minutes old and another seat of the session
    completed a turn after that failure; its own problems are then reported.
  - The next outage sends a new notice after no seat is left in the list and a
    seat completed a turn after the last notice.

When the watch resumes after a pause of three passes or more, for example after
the computer slept, its first pass sends no `seat_stalled`,
`seat_silent_on_work`, `in_progress_not_worked`, `ready_not_started`,
`seat_wake_dead` or `source_failed` notice, and no `fleet_stalled` notice for
quiet seats. The seats get one pass to resume their work, and the sources get
one more read. A problem that still holds on the next pass, about a minute
later, is sent then. A `fleet_stalled` notice for a shared model error is sent
at once.

A `seat_wake_dead` incident goes to the listed recipients with the owner
mailbox (`user`) always included: the dark seats cannot read mail with their
wakes dead. One incident per affected handle set stays deduplicated while the
same set stays dead; a seat returning or joining the drop re-notifies once.
For `ready_not_started`, `idle_seat_ready_work`, and `seat_silent_on_work`, an eligible seat in the observer's session gets the
notice first (`ready_not_started` at `ready_grace`; `idle_seat_ready_work` with `run amq dispatch next` when the project config names a registered `dispatch.lead` and Beads reports ready, unassigned work labeled `fleet`; otherwise the listed recipients receive the incident; `seat_silent_on_work` once when silence or undrained mail past `liveness_window` is observed). The listed recipients get the same incident one
`ready_grace` after the seat notice was sent if the incident still exists. The
age of the work does not decide escalation. No seat receives a second notice,
the same delivered pair suppresses it. For `ready_not_started` and `seat_silent_on_work`, an owing seat that is absent from the
live roster, is the observer, or is already a listed recipient goes directly to
the existing recipients; for `idle_seat_ready_work` and `ready_queue_low`, listed recipients are never treated as idle builders. If a seat send fails, the lead gets the incident in
that pass. Seat notices stay scoped to the notifier's routed session (and base-root seats) while the read-only floor check still reports all sessions. `news_overdue` omits any recipient who is the request's local sender, because AMQ's own `--news-within` follow-up already notifies them for the same deadline. Other problem kinds go directly to the listed recipients.
Each recipient sees the observer's original problem read, with the seat
addressed directly about its ready card. The observer receives no notice copy.

Set `daily_digest` to a host-local `HH:MM` time and start the existing watch
with `--as`, for example `daily_digest: "06:30"` with
`amq-board sync --watch --session review --as observer`. With no `--notify`,
the unique published seat whose role is `coordinator` receives the digest in
its named session. Inferred routing requires a named observer session; from
the base session, use `--session <name>` or pass `--notify <handle>` registered
there. The watch evaluates a due digest's floor without sending floor notices. An explicit
`--notify lead --as observer` keeps floor notices and sends both those notices
and the digest to `lead`. The unset default is off. One-shot sync ignores the
key. A watch with a digest time but no observer logs that the digest is off and
keeps running. A missing, ambiguous, stale, or degraded inferred route refuses
the digest with `keep the board fresh, or pass --notify <handle>`; it never guesses a recipient.
After a successful floor pass at
or after that time, the watch sends one normal-priority wake `status` named
`Daily owner digest YYYY-MM-DD`. A restarted watch catches up later that day.
The first pass at or after the time decides: a healthy result marks that day
done in memory, so a later problem does not produce a late morning digest; a
restart evaluates once again. A skipped local time can fire before its nominal
wall time. A doubled local time sends once.
The sent message is the dedupe record: before sending, the watch reads only
same-day timestamped observer outbox files for the day label. Inferred routes
dedupe on that label even if the coordinator changes; explicit `--notify` routes
also require the exact recipient set. A restart therefore sends no duplicate.
The check reads the current observer session's outbox: moving a watch to
another session on the same day can send a second digest. The observer outbox copy
is written after delivery, so a crash after delivery and before that copy is
written can send that day's digest once more. A healthy floor sends nothing. Sent, healthy, already-sent, and failed decisions
are logged; a failed send retries on a later pass, with the same failure logged
at most once per day. `amq-board service install --json` reports a
`daily_digest` object. A resolved route has `recipients`, an optional `session`,
and `source` (`flag` or `published_role`). An unresolved route has an `error`
with the reason; install still installs the service and text output reports the
same unresolved reason. The digest's own decision line names the resolved
recipient and source and is logged once per day per
decision; the runner's own error line can still appear on each attempt.

The digest uses the existing check output once. Its complete kind table is:

| Group | Included problem kinds |
| --- | --- |
| `PROMISE OVERDUE` | `promise_overdue` |
| `OVERDUE` | `reply_overdue`, `news_overdue`, and `instruction_overdue` |
| `WAITING ON OWNER` | `decision_without_options`, `door_without_go`, `seat_waits_on_dialog` |
| `ORPHANED` | `in_progress_not_worked`, `seat_silent_on_work` |

Every other kind stays in the lead's ordinary floor flow. Each group shows at
most five safe check lines plus `+N more`; the whole body is capped at 3400
bytes for the phone mirror. Promise text and owner instruction text stay out of
the body. Reply, news, and silent-work rows can carry a cleaned message subject.
A user-wide key produces one digest per project watch; set the key in the project
file when exactly one project digest is wanted.

Eligible model-connection retries use label `model-retry` and the ordinary
wake default. Their schedules live in `extensions/board/model-retries.json`
under the notification lock. It reserves the next attempt before `amq send`:
a crash or failed state write cannot put a possible submission back at the
initial two-minute delay. A successful `amq send` proves inbox submission,
not wake acknowledgment. Intermediate user/tool rows and missing or
in-flight evidence retain the schedule; only affirmative completion,
a terminal error, or a concrete conversation replacement clears it.
A later completed turn on the same model from another seat in the same
session makes a waiting retry due on the next floor check. The floor
uses the model and timestamp from the completed assistant message.
An uncertain `send` result retries at bounded 6, 12, and 24 minute slots
after the previous reservation, with at most three reconciliation attempts. A later observed
mailbox drain resolves that possible submission without another injection.
The file holds the seat, the conversation and the retry/error times,
not provider error text or message content.
A crash between send and record may repeat one attempt.

PR check, mergeable, and `reviewDecision` fields come from fetched GitHub
data, not PR prose. AMQ review verdicts (GO, hold, changes-requested) supply
the exact-head fleet approval and suppression described below; they are read
from AMQ review messages, not from GitHub.
`pr_ready_to_merge` and `pr_ci_failed` have one incident per repo, PR, and
head. Merge readiness needs a green rollup, MERGEABLE state, and linked work,
plus approval on the current head: either the GitHub `reviewDecision` is
APPROVED or an exact-head AMQ GO approves it. A current-head AMQ hold or
changes-requested verdict suppresses readiness until a later GO on that head.
A new head gets
a new incident; approval on old work is not reused. GitHub authors use one
account for their own seats' PRs and reviews, so those usually show no
recorded approval. When there is no GitHub APPROVED and no exact-head AMQ GO,
green work then gets `pr_green_needs_approval`, with the decision state and a
request for the exact-head reviewer to assess approval before the authorized
merger acts, instead of claiming readiness.

Before delivering either readiness notice, the notifier makes one bounded
`gh pr view` read and requires the PR still to be OPEN at that exact head.
This prevents a delayed floor pass from turning a cached pre-merge card into
a merge request after the PR merged or moved. A terminal, moved or unreadable
head withholds the notice without consuming its deduplication entry. Repeated
refusals on unchanged source evidence retry after one minute; a new source
observation retries immediately. Quiet passes, already-delivered incidents,
other floor notices and read-only checks do not make this extra read.

Red CI names the failed check and its HTTPS URL. Its assigned bead agent is
the builder, not the forge login. The builder gets the first notice, with
lead escalation after the usual grace. An unmapped author or unlinked PR
stays with the configured lead. `pr_unreviewed` flags every open non-draft
PR whose created time is over an hour old and whose review-request and
submitted-review counts are both zero, unless a live AMQ seat holds an open
review request for the linked PR. The handoff can name the PR directly, or
the request can be attached to a task with a single open PR. The card shows
the AMQ request separately from the GitHub approval decision.

`pr_review_rounds` alerts the configured lead after three or more
changes-requested verdicts on one AMQ review thread. The incident key includes
the review thread and round count, so a later round produces one new notice. A
subsequent GO settles the alert. This is a request for a lead ruling or a fresh
reviewer; it does not reassign work automatically.

When the PR author and reviewer share one GitHub login, the reviewer may
write `exact-head review by \`seat\`` (or `re-check by \`seat\``) in the
review body. An exact-head review with that attribution counts as review
routing evidence, names the seat and its commit, and suppresses
`pr_unreviewed`. An unattributed author comment does not count as a review.
This convention never changes GitHub `reviewDecision` or approval. It also
does not by itself make a PR merge-ready: readiness still requires GitHub
APPROVED or an exact-head AMQ GO, not a GitHub review-body comment.

To request reviews for unassigned contributor PRs, set a route in the user's
`~/.amq/board.json` (one lowercase repository name per entry):

```json
{"forges":{"github":{"review_routes":{"example/project":"team/reviewer"}}}}
```

Run the normal notifying check or watch in session `team`. A plain check is
read-only. A fresh, non-draft contributor PR with no review requests or
submitted reviews by someone other than the author becomes eligible after one hour. A push following an older
submitted review is eligible as soon as the new head is observed. Each
`review_request` names the full commit, the PR and any previous candidate.
An existing review of the current head suppresses dispatch. The source reads
the latest 20 reviews; a cut result without a matching head leaves the
decision with the lead. A missing, unavailable or ambiguous reviewer also
leaves a floor notice for the lead. Project files cannot redirect reviews.

The notifier serializes requests and records a reservation before sending.
After an interrupted send it reconciles the reviewer's inbox, including
drained messages. If delivery cannot be established, inspect the named
review thread before assigning the work manually. This route only sends
AMQ mail. It requires neither a forge review assignment nor a forge write.

To follow the issues and pull requests that your own GitHub account opened in
public repositories outside the board, name one project in the user's
`~/.amq/board.json`:

```json
{"forges":{"github":{"follow_own_items_in":"/path/to/project"}}}
```

The items belong to the account and not to a project, so only the watch of the
named project reads and reports them. The setting is off by default; then the
watch makes no extra request. It needs `--as` and `--notify`. A project file
cannot set it, and `sources.github: false` also turns it off.

The watch makes one read-only GitHub call for up to 50 open and 50 recently
closed items. It waits at least ten minutes between two calls, or
`forges.github.ttl` when that is longer. With the default, news arrives about 10
to 20 minutes after the event; a longer TTL delays it too. The call excludes
private repositories, the account's own ones and those of the board, and each
result is checked again. It asks for no title, comment text or review text.

The `--notify` handles get one passive `status` message labeled `followed` with
each new reply or review, and each close or merge: who, when and a link. It asks
for no action. One item is always reported whole. Another item that would bring
the message above 20 events waits for the next one. These items never become
cards, and no floor rule reads them. Your own activity is not reported. Bot
replies and reviews alone cause no message; a close or merge by a bot does.
Automation that uses a normal user account looks like a person. Activity from
before the first read is not listed, and replies after an item closed can be
missed.

A read that takes longer than ten seconds counts as failed, and the next try
comes after the same wait as after a good read. A failed read is never shown as
no news. After three failed reads in a row one message says so, and the next
good read lists what happened since. A message also says when a cut list or a
long history can hide news. `followed.json` in the board's store keeps
repository names, identities and times, without logins or text. When it cannot
be written, the watch makes no request. The outcome is stored after the message
is sent, so a crash between the two can repeat one message. The record of a
closed or missing item is kept for 30 days. Switching the setting off removes
the file.

Next and Shipped show one unreleased summary per repository with the count
of known default-branch merges since GitHub's latest published release, its
tag, and the age of the oldest such merge. The release owner chooses when
to release. Check contexts cover up to 50 nodes and merged history covers
up to 100 nodes.

Delivered pairs are scoped by incident, recipient and that root's
session, under the board directory. Each successful send records its time;
older delivery records without a time remain readable. A stale or unusable
snapshot sends `board_stale` once per recipient and retains every record; the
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

Retro JSON also has an `owner_audits` list. Each row identifies a retained
review finding by `reviewed_event` and zero-based `index`. A decided row has
`disposition` and `decision_message_id`; an unknown row has `reason_code`:
`unaudited`, `missing_ref`, `duplicate`, `not_owner`, or `conflict`. Only the
owner's exact `user/outbox/sent` decision qualifies. Review and decision IDs
join only within the decision's proved session root, including when one base
root contains identical IDs from two sessions. A matching reviewed event and
task are required, and multiple conflicting decisions stay unknown. The
list contains no message bodies. Text retro does not add these rows.

### Ask routes

`ask_routes` counts owner questions sent through AMQ and retained, resolved
question dialogs left in chat, per session and seat. `amq_questions` uses the question's
creation time and the sender's routing evidence, not a recipient copy's session;
`dialog_questions` uses the dialog's resolution time. New history records have a
typed `question` or `permission` kind. Pi Buzz action-gate dialogs and the trust
prompt declare permission. Terminal prompts mirrored to Buzz, including terminal
action-gate and granted-task approvals, stay untyped. Permissions are excluded. Older records
without a kind, including pre-upgrade free-text-only evidence, add to
`unknown_kind_dialogs`, never questions. History readers replace unrecognized kinds
with unknown.
Exact bindings and ready conversation records join a dialog to its seat. Pi uses
its seat root before endpoint filtering. An ambiguous, reused, or proven on-board
retired binding keeps its count with `seat_unresolved: true`, even when its old
seat is live again. AMQ never guesses from display text. Dialogs outside the
board roots are skipped. Invalid names and names without usable root evidence
are reported only as `invalid binding` or `binding unavailable`.
Unreadable history leaves the rest of retro intact and sets `dialog_unavailable`
with a fixed, path-free `dialog_unavailable_cause`.
`ask_route_facts` reports unavailable counts, dialog retention lower bounds,
`amq_lower_bound` for incomplete, pruned, or absent AMQ history, malformed lines,
and undated or unattributed AMQ questions. Any rotated dialog history makes dialog
counts lower bounds. Text prints `at least` on each lower-bound count and cleans
terminal control characters from seat labels. The report contains counts and typed identities
only, never message bodies or dialog prompts. Comparison JSON names the rows
`current_ask_routes` and `previous_ask_routes` and reads history once.

### Delivery outcomes

Retro JSON includes a versioned `delivery` report. Its `since` and `until`
bounds select deliveries by their delivered event in `[since, until)`; later
CI and reviews remain attached to that delivery. Comparison embeds the same
report in each covered `retro` view. Text names the delivery cohort and its
row count without printing message evidence. Incomplete history prints
`unknown (history_reason)` instead of a zero row count.

Each row has the native task ID, delivery event ID, session and seat,
repository label, canonical `owner/repo` when known, full SHA, size, delivery
time, and reason codes. A review must have the same base namespace and an
actual copy in the delivery's session root. Session names must also match
when both records provide them. Equal `task:<id>` labels and `context.task`
and a strictly later review timestamp are required. One copied review joins
only one delivery: canonical scope first, then copies in root/session order.
A later delivery starts a new review cohort. Identical claims at one
timestamp, seat, and SHA count once; conflicting same-time SHAs or review
verdicts stay unknown. Missing or malformed verdicts never become passes.
Message bodies, native task namespaces, and checkout paths are not included.

`ready_at` is the earliest exact dispatch `task_ref` opener in the delivery's
root; `started_at` is unambiguous Beads `started_at` evidence.
`first_review_at`, `last_review_at`, and `review_rounds` join direct review
responses to their exact request IDs in that root. A response without a typed
verdict can establish these times, but never a verdict or approval.
`merged_at` comes from the delivered record or an exact forge merge join.
Missing or conflicting evidence stays null; delivery time is not a substitute.
`released_at` is the publication time of the first stable release published
strictly after the merge whose target contains the merge commit in local
origin history. Adding a newer release does not move this attribution. Drafts,
prereleases, and nodes without a publication time do not participate. A Git
ancestry exit of 1 means that release does not contain the change; every other
Git error keeps the time unknown. A shallow clone also keeps every unresolved
attribution unknown instead of returning a false negative. The repository's
latest release is never a substitute. Fresh and cached GitHub reads carry the
same derived evidence. A proven first release is reused without new Git calls;
unknown and negative answers are recomputed. One fresh fetch runs at most 100
Git commands, including its single shallow-clone check, and defers the rest.
GitHub returns the newest 100 merged pull requests, so an older delivery has
`release_unavailable` until its release time is stored with the task.

A merged row without a release time has `released_at: null` and one explicit
`release_reason`: `non_default_branch`, `local_history_unavailable`,
`no_containing_release`, `release_page_incomplete`,
`release_check_budget_exhausted`,
`default_branch_unavailable`, `merge_commit_unavailable`,
`merge_time_unavailable`, `release_history_unavailable`,
`release_time_unavailable`, `release_time_invalid`, `release_unavailable`, or
`released_after_window`.
`release_page_incomplete` means another release page exists and the merge is
not newer than the oldest fetched stable publication (or no stable publication
was fetched). `released_after_window` means the containing release was
published after the comparison report's `through` time, so that window does
not claim it. Text prints the same timestamp or `released=- (reason)`.

`model`, `model_status`, and `model_reason` name the model that did the task and
the source of that fact. The Models report uses the same rule, and the text
report prints the source after the model:

- `confirmed`: the native usage records and the declaration name the same model.
- `observed`: the native usage records name one model, and no declaration
  confirms it. It wins over a different declaration, which the row does not
  repeat.
- `declared_unconfirmed`: only the declaration names a model.
- `unknown`: neither does, and `model_reason` says why:
  - `mixed_models`: the seat used more than one model. `models` lists each one
    that has a public name, and none is weighted or preferred.
  - `no_use_recorded`: the seat's conversation is known, but no use of it is
    recorded in the task's time.
  - `conversation_unknown`: no record says which conversation the seat had in the
    task's time.

A task's time runs from its dispatch to its delivery, and a review's time from
the review request to the verdict. Without the first time, the model in use at
the second one counts. `helper_models` lists the models that the seat's
subagents used in that time; they never make a row `mixed_models`. For the
reviewer, `reviewer_models` and `reviewer_helper_models` hold the same lists.

`sync --watch` records which model each seat used, and when. Every five minutes
or more it reads the uses of each conversation that an AMQ record ties to a
seat, also the last conversation of a stopped Pi seat. Claude Code and Pi uses
come from the usage history, so they go back to the start of the conversation;
Codex and Antigravity uses come from the last seven days of transcripts. Uses of
one model that are at most 30 minutes apart are one interval. The record stays in
the published board as long as the task history, also when the conversation is no
longer listed. A conversation that starts and ends between two reads is not
recorded, and an account whose transcripts were read only in part adds nothing.

Malformed typed task events are excluded. `omitted_tasks` and
`omitted_reasons` count them by `invalid_task_id`, `invalid_sha`,
`invalid_timestamp`, or `invalid_event` without hiding other valid rows.
Source gaps still set `history_covered=false`. This salvage does not weaken
the strict Models report or its frozen JSON envelopes.

`ci` comes only from the published GitHub projection at the same canonical
repository and full SHA. `SUCCESS`, `FAILURE`, `ERROR`, and `PENDING` remain
distinct; GitHub `EXPECTED` maps to `PENDING`. `retries` counts extra runs of
the same check by native run ID and start time. It is null when native IDs or
the complete check set are unavailable. A failed GitHub read marks cached
evidence `ci_stale`; a SHA absent from that failed read is `ci_unavailable`,
not `sha_not_observed`. Legacy deliveries without a recorded repository or an
active seat declaration use `repo_not_declared`; a declaration outside its
recorded team interval uses `repo_history_missing`. Team read failures remain
distinct as `team_record_unavailable` and `team_record_unreadable`. Other CI
reasons include `repo_ambiguous`, `repo_not_tracked`, `sha_unavailable`,
`sha_not_observed`, `no_checks`, `checks_truncated`, `check_run_id_unavailable`, and
`ambiguous_checks`.

`review` contains the latest accepted verdict, round, reviewer, timestamp,
and event IDs. `reviewer_model`, `reviewer_model_status`,
`reviewer_model_reason`, and `reviewer_models` name the reviewer's model by the
same rule, at `approved_at`, else at `reviewed_at`.
`reviewed_at` is when the review was recorded at land.
`approved_at`, when known, is the actual final-GO approval time, which
precedes the merge and the land-time record; it separates the approval-to-merge
wait from the landing record. It is sourced from the real typed `review_verdict`
GO message bound to the delivery's task, namespace, reviewer and exact pre-merge
head — never from a self-reported field on the landing record, and never from
delivery or merge time. It is null when that typed evidence is missing,
conflicting, ambiguous, or after `reviewed_at`, and never zero or a passing
value. Review reasons include
`not_reviewed`, `ambiguous_review`,
`ambiguous_delivery`, `task_link_unavailable`, and
`task_namespace_unavailable`. Unknown CI or review objects are JSON null,
never zero or passing values. Per-seat `ci` and `reviews` coverage objects
contain `matched`, `total`, and a reason-to-count map. `history_covered`,
`history_reason`, and each seat's `history_reason` expose incomplete source
history explicitly. Each row's `changes_requested` counts distinct review requests whose typed
`changes_requested` reply binds to the delivered task and namespace within that
delivery's chronological review window (0 when reviewed with none). A final
model-history `pass` does not erase those replies, and `round - 1` is not used. The count is null when
review data is unknown. The report-level `change_requests`
object gives `count` (the sum over covered rows, null when none are covered),
`covered` (rows with known review data) and `total` (all rows). This projection does not change the
Models view or its `cost_per_accepted` rendering.

### Propose an owner review audit

This is opt-in through the user's `~/.amq/board.json`, not project config:

```json
{"owner_audit":{"enabled":false,"max_findings":5}}
```

The cap is 1–10; an invalid value retains the off-by-default settings with a
warning. `amq-board retro --gate owner-audit --json` returns 0 when due, 3
when not due, and 1 when the publication or its evidence cannot be read.
Incomplete history returns 3 with `history_incomplete`. A not-due JSON
object gives `disabled`, `history_incomplete`, `open_quality_question`,
`open_batch`, `cooldown`, `declined_batch`, or `no_findings` as its reason.

When due, `amq-board retro --owner-audit-batch --json` deterministically
selects unaudited findings from one reviewed event and emits its
`amq/board-owner-audit-batch/v1` batch, subject, context, and exact question text.
The first batch prefers pass reviews; later batches alternate preference
using the previous batch's reviewed verdict. It includes finding metadata,
not review prose. Its public `session` and `context.owner_audit.session`
carry the same session handle, empty for the base root and never a filesystem
path. These commands only read the published board; `sync` never proposes
or sends a batch. The lead sends from that session to the session containing
`user`, preserving the subject, context, and exact question text through
`amq send --from-session '<batch session>' --session '<owner session>' --to user --kind question --labels owner-audit --follow-up 48h --subject '<subject>'`.
Omit `--from-session` for the base root, and `--session` for a base-root owner.

An audit question requires the `owner-audit` label, valid batch context, the
unique declared lead as its sender, and a retained question and review copy
for the emitted session. Context alone does not create audit controls. A
coder, missing lead declaration, or foreign-session review fails closed.
The exact owner sent record proves an owner decision. An audit answer then
follows its exact question reference back to the batch's review root, and
the question must have an owner copy in the proved sent root. Unlinked
decisions keep their sent-root join. Retained copies of one evidence record
produce one ledger row; equal IDs under a shared base do not join sessions.
New proposals require a unique declared lead in the batch session. A later
roster change never rewrites a proved decision. Every recognized open or
closed audit question still suppresses a duplicate proposal, even when its
session no longer has a unique lead.

Harness markers stop confused agents, not a hostile same-user process;
`env -i` can remove them. An owner-only credential is the upgrade path if
that stronger boundary is required. Never strip the markers.

Inbox numbers findings from 1 and shows each finding's severity and the
miss name from the task-tag reference, not the bare miss code. A finding's
optional plain-text summary appears below that metadata; an absent summary
adds no paragraph. Its link
opens the exact retained review with `GET /<token>/review?event=<id>`,
HTML-escaped with whitespace preserved. Only a unique source matching the
current batch's task and findings qualifies; otherwise the route is 404.

The Inbox then presents `agree`, `false_alarm`, and `not_worth_it` for every
sampled finding and sends one a1 `review_disposition` decision with only
schema fields. The question
text provides the equivalent typed CLI reply. Declining is a typed decision
with labels `owner-audit-declined,done`, without a disposition payload. An
open audit or quality-loop question suppresses proposal. A completed,
answered, or declined batch retains a seven-day cooldown; expiry drops the
declined state and selects remaining findings normally.

Run it weekly with `--since 7d`, or after a bad day. The lead takes the worst
number and assigns one fix to an owner. A rule nobody needed in the
period is a candidate for removal.

### Escaped-fix lineage

The `escapes` JSON object counts unique `fix-of:<task>` tasks, not messages.
A fix joins a lead only when its message namespace and task ID resolve to one
accepted `reviewed` event with verdict `pass`. That review's `[since, until)`
cohort owns the escape, including a later fix. Repeated fix messages do not
inflate the count. In a `fix-of` chain, each fix is attributed once to the lead
who accepted the fix it repairs. `leads` contains each matched lead and their source event
IDs. `unresolved` keeps missing, non-pass, ambiguous, conflicting, and
time-unknown origins outside lead totals with reason codes. `matched`,
`total`, and `unknown` expose the coverage; no message bodies are included.
Text prints one fleet-wide matched/unknown coverage line, then one line per
lead and the unresolved reason codes.

### Compare two periods

```sh
amq-board retro --compare
amq-board retro --since 7d --compare --json
```

`--compare` shows the current cohort `[now-period, now)` and the adjacent
previous cohort `[now-2*period, now-period)`. A request belongs to exactly
one cohort according to its opening time. Both views otherwise use the same
published snapshot. Later replies and closures remain attached to the
request's opening cohort. Each owner-wait period stops at its cohort's
`until`; `waiting_now` appears only in the current cohort and is measured
against the common current clock. `amq/board-retro/v1` exposes this as
`owner_wait.max_seconds` when nonzero. Assignable `owner_wait_max` is the largest
per-request wait after clipping each request to its cohort, not a current age.
Text prints both exact bounds and
current-minus-previous changes. A duration whose doubled length cannot fit
`time.Duration` is refused before the command reads a publication.

Comparison adds no measurements beyond those in the default retro. Comparison JSON uses
`amq/board-retro-comparison/v1`; it includes both `RetroView` measurements,
their exact bounds and coverage, and the first complete-history baseline
when known.
The `deltas` object has these numeric fields, using `_seconds` for durations:

- `requests`, `open`, `follow_ups`, `rework_rounds`, `rework_rounds_max`;
- `first_reply_median_seconds`, `first_reply_max_seconds`;
- `done_median_seconds`, `done_max_seconds`.

A zero count means no recorded activity in complete history. Medians and
maxima have `null` deltas if either cohort has no samples. A seat present in
only one cohort has `presence: new` or `presence: gone`, and all its delta
fields are `null`; comparison never fabricates a zero for its absent cohort.
Seats in both cohorts have `presence: both`.

If complete history cannot cover the whole cohort, its `retro` field is
absent, `covered` is false, and `unknown_code` gives the reason:
`history_unavailable`, `history_incomplete`, `history_pruned`,
`history_baseline_unknown`, or `history_before_baseline`. No window is treated as zero merely because its
older history is unavailable. If either cohort is unknown, `seats` is `null`
and text reports unknown changes. An invalid internal interval uses
`invalid_window`; normal CLI input is validated before the comparison.

### Review cycles

`amq-board retro --reviews` adds an opt-in report from typed message history.
It does not inspect or infer verdicts from message prose. Each row aggregates
one exact session and reviewing seat, including passes that have no findings.
A cycle uses a task, review round and verified SHA as its identity. If no SHA
can be verified, the same task and round still deduplicate into one cycle.
Message IDs do not split a cycle into additional counts.

The mapping is `pass = go`, `fix = changes_requested`, `takeover = hold`.
`n` counts deduplicated review cycles. `commits` counts distinct verified
SHAs. Only an unambiguous latest preceding delivery can verify a commit, and
its timestamp must be strictly before the review. Unknown or conflicting
candidates contribute no commit. Conflicting verdicts increment
`verdict_conflicts` and none of the three verdict buckets.

Reviewer model attribution resolves the reviewer's model between the latest
review's request and its verdict. Never substitute the worker's finding metadata. `unknown` counts
unknown reviewer attribution; `declared_unconfirmed` remains a separate
counter, and the text marks an `observed` model as such. Model identity belongs
to the latest review; counts are not partitioned by model or presented as a
model-quality score.

A cycle belongs to the half-open `[since, until)` cohort of its first review.
Verdicts at or after until are not read. A later verdict never opens a cycle
in the next window. `--compare --reviews` attaches a
report to both exact windows. JSON adds `reviews` to ordinary output and to
`current` and `previous` in comparison output. Each report contains its own
`window` and `seats`. Default text and JSON do not
change. Uncovered model-history input leaves `reviews.seats` null and text
explains that review data is unknown instead of reporting a measured zero.

### Assign a measured fix

```sh
amq-board retro --assign closed --target 2 --owner worker
amq-board retro --assign seat_done_median --target 3600 --seat coder/worker --window 14d
amq-board retro --assign owner_wait_max --target 7200 --owner worker
```

The assignment refreshes the published snapshot and refreshes history again
inside the send lock before checking duplicates, then sends one ordinary AMQ
todo labelled `retro-fix`. It requires `--target` and `--owner`. `--window`
defaults to `14d` and uses whole seconds or a duration such as `14d`. Supported
metrics are `closed`, `seat_done_median`, `seat_done_max`, `owner_wait_total`,
and `owner_wait_max`. Wait targets are seconds and lower is better. The closed
target is an integer and higher is better. Seat waits require `--seat`; owner
waits are fleet-wide and refuse it. `--seat` accepts the retro label
`session/handle`, `/handle` for a base-root seat, or `you` for the owner.

The todo's typed context records the exact baseline, target, start and baseline
window. No second task store exists. `retro-fix` todos are excluded from retro
measurements so closing a fix cannot pass its own target. They remain ordinary
requests in the follow-through list. Unknown or partial baseline history, a
missing wait sample, or a duplicate open todo for the same metric and seat
refuses the assignment. Sending retains the existing owner-action journal,
pinned identity and base-roster checks. A sender must use the owner terminal.

Default retro stays read-only. It lists an open fix with its status. After a
normal request close, it lists the fix only if the close falls in the selected
retro window; a later window omits it. The reported metric is always the
board's own measurement over `[started, started+window)`, never a number from
the closer's message. An incomplete window or unknown history is `unknown`.
With complete history, matching the metric direction and target is `verified`;
a measured miss is `not yet`. A complete window with no requests for a closed
metric's selected seat is a real zero. A closed obligation with another
closing sender is `closed_by_other` and unknown. The ordinary todo close by
the assigned handle is sufficient; no extra result message or human-only
proof is required. Retro never closes a todo or infers a result from prose.

## Tasks

A supported native task and an explicitly admitted AMQ outcome have a
permanent project-local task ID. Each admitted task has one card.
Native references and exact AMQ messages are evidence on the card.
Delivery copies share one logical message key: canonical base
namespace plus message ID. A title match, thread membership or
mentioned bead ID does not merge tasks or admit new work. Public keys replace
the base with an opaque reference before `#`, so delivery copies share one
ref. Message namespaces, roots and copy roots use opaque references too.
Owner attach, detach, dismiss, undismiss, cancel, reopen, answer, overrule and
standing-order withdrawal actions resolve these public keys against the
private exact keys; exact private raw keys still work. A retired unsalted
public key is refused with a command that prints its current keyed form.
Source anchors use their own
source path's basename, such as `beads:beads.db:task-1`, and resolve through
`--task`. Printed thread and settlement commands route through
`amq env --session` and the project identity check, not a raw queue root;
they are built before public message projection.

To move a retained attachment, use `detach` on its source and `attach` on
its destination. Stored redirects, aliases, attachments and the read-only
withdrawal adoptions described below are not migrated or discarded.

Stored admitted tasks and task-level owner cancellations remain readable as
stored card fields, though `amq-board` has no `admit` or task-scope
`cancel`/`reopen` writer (those invocations exit 2).
Source trackers still deliver native tasks (Beads, codex-goals, claude-tasks),
and native task admissions remain owned by the configured binding. To end a
tracked outcome, update the owning tracker, not the board.

```sh
amq-board attach --task task-ID --message '0123456789ab#message-id'
amq-board detach --task task-ID --message '0123456789ab#message-id'
amq-board dismiss --message '0123456789ab#message-id'
amq-board undismiss --message '0123456789ab#message-id'
amq-board cancel --scope action --message '0123456789ab#message-id'
amq-board reopen --scope action --message '0123456789ab#message-id'
```

Attach adds that exact message to the named task without changing other bindings.
Detach removes only the named binding.
Dismiss takes any message, a request too: a dismissed request leaves the Inbox
and the overdue checks. Undismiss clears that mark and changes nothing else.

`amq-board catalogue` inspects current, completed, cancelled, and historical
tasks together. `--task ID` resolves a stored ID after an old consolidation.
Stored alias redirects and their exact source references remain readable; catalogues
and current projections keep the historical owner authority of each outcome.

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
files. A Codex home that holds no goals store is a source that is not
set up, not a failed read. Active status records source progress, never observed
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
amq-board bind-claude-list --home container:0123456789ab --list container:0123456789ab
amq-board unbind-claude-list --home /absolute/claude-home --list native-list
amq-board unbind-claude-list --binding-key '<printed-public-key>'
```

An unbound-list remedy prints opaque home and list references. Its
project-routed bind command resolves both to exact raw values only from the
private snapshot and refuses an unknown, ambiguous or foreign reference.
Neither the native UUID nor its home enters public coverage text or the copy
command. Binding changes share the serialized owner path. Bind and unbind
print a public key with a home label and opaque list reference. `--binding-key`
accepts that printed key or the exact stored key. An ambiguous public key
changes nothing. Revocation accepts the exact stored key even when the native
home or its path alias has disappeared. Acquisition with a removed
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
Native acquisition does not use model inference.

Configuration uses `~/.amq/board.json` and `.amq/board.json`. Settings
include `sources`, `humans`, `forges`, `providers`, `liveness_window`,
`stale_after`, `ready_grace` (default `15m`), `dialog_wait` (default
`3m`), `shipped_window` (default `7d`), `retro_mail` (default `false`),
`owner_question_reminder` (default
unset), `answer_hold` (default `15s`,
`0s` sends at once), `obligation_max_age` (default 14 d),
`decided_window` (default 24 h), and user-only
`usage`. Sync and serve reload configuration; a refused edit keeps
the last good value. Source identity is restart-only. Usage
collection can be disabled with `{"usage":{"enabled":false}}`.

The user-only `title` key controls the visible page name without changing
project identity or routes. The board uses one light theme and has no saved
theme choice.

The optional `pages` and `landing_view` keys control the view registry. For example,
`{"pages":["inbox","team","orders"],"landing_view":"inbox"}`
renders only those three HTML pages, in that flat navigation order, and
lands on Inbox. `landing_view` must name a listed HTML view. The `nav_layout`
key is ignored as an unknown key, with no warning or stored behavior. Retired
`pages` and `landing_view` IDs migrate silently while reading.
`amq-board team roots add` writes the current IDs to the user file and prints
one line when it changes them: `home`,
`decisions`, and `requests` become `inbox`; `coders` and `floor` become `team`;
`projects`, `roadmap`, and `history` become `flow`; `instructions` becomes
`orders`; `models` becomes `cost`; `sources` becomes `status`. Duplicate mapped IDs are removed in their original
order. Every width uses the same sidebar; at 860px and below it sits above
the page.
`pages` accepts only IDs with an HTML page. Unknown, duplicate, or empty
IDs are refused with a key-specific warning. A CLI-only ID, such as `next`, is
dropped with a warning and the rest applies. The page emits no
links to unrendered sections. `pages` is a display and navigation filter,
not an access boundary: `model.json`, `pane.json`, and `/actions` keep the
full snapshot. The HTML selection does not limit `--view`, selected text, or
selected JSON; those machine faces keep every registered view, including
CLI-only IDs. These faces redact native session IDs used by usage, hooks and retry,
transcript paths, per-file model stops, usage-listing IDs and raw roster working
directories; the private board snapshot retains the evidence needed for Floor
attribution, retry decisions and launch identity joins.
Native container IDs in items, source facts, catalogue facts and related records
are `container:<12 hex>` references. Random native UUID container references
and usage account keys retain their source-qualified SHA-256 form.
Path-derived Codex and Claude home/list namespaces, AMQ roots, message keys,
duplicate-worktree suffixes and machine-history project IDs use HMAC-SHA-256
with domain separation instead. The key is 32 random bytes in
`~/.amq/board-label-key`, created once under a lock with mode `0600` and a
private `0700` parent on Unix. It never enters public output or bridge
payloads, and labels are scoped to one install. A corrupt, unsafe, unreadable
or replaced key stops the board; there is no unsalted fallback. Losing the key
rotates labels. Raw private records remain readable, but old HMAC values
cannot be recovered. Native namespaces become
`<source>:<opaque ID>`, without a config home. Claude namespace hashes cover
the complete home/list key, so equal list IDs in different homes stay distinct;
the container reference still hashes the raw list ID. Aliases and admission
anchors have the form `<source>:<opaque ID>:<task ID>`. Alias slices are copied before projection;
private task joins and source evidence stay raw.
The work-item ID itself is unchanged. A previously saved Claude alias with a
raw list ID or Codex alias with a raw goal namespace reports `task not found`
from `--task`. A retired unsalted public alias reports the exact `amq-board
catalogue` command for finding its current keyed form. Use the
`task-...` card ID or the new public alias printed by the board. Without these keys, the
registry and Inbox landing stay unchanged. The sidebar has one flat
list of pages, then one row per open team. Inbox and Teams show their real
waiting or needs-a-look counts. The
sidebar is a sticky full-height column on wide screens and sits above the page
at 860px and below. Its footer shows publication freshness and update failures.

Codex plan limits use its installed app-server interface and the
existing bounded collector cache; Claude Code, pi and agy publish no
pre-limit figures. `amq presence set` and `amq presence list` read
freshness but never write a source-pinned fact. `usage.homes` adds a
harness home for a harness that writes no record; for example
`{"usage":{"homes":{"pi":["~/other-home"]}}}`.

## The page

The live server binds 127.0.0.1 and [::1] on the same port, which is a free port
unless `--port` fixes it. It publishes the page as `http://localhost:<port>`
and redirects the page from `127.0.0.1` to that address. It
uses a random token on every route except the
tokenless `/loopback-proof` nonce challenge and a static help page at the bare
`/`. Host checks refuse DNS rebinding: they accept only the same-port localhost
and 127.0.0.1 aliases and the exact `--proxy-origin` host (see
[Private HTTPS proxy](#private-https-proxy)). Existing
`http://127.0.0.1:<port>` pages keep ordinary actions with their matching Host
and Origin; signoff routes require localhost or the exact proxy address.
One-time `/passkey/` links, and the `/open/` sign-in pages with their two
`/open-link/` POST routes, are the other tokenless routes. A `/passkey/` link
works only while `amq-board passkey add --address` waits. The page opens on
Inbox. Its HTML routes are Inbox, Work, Teams, Rules, Health,
and Usage. Rules contains
standing rules and owner instructions. Usage contains
cost and model outcomes. Every figure comes from the published model. The page shows publication freshness and
each source not fully read. An unanswered copy action falls back to a
selectable command field. The live page polls `pane.json` every
15 seconds and applies a newer publication or confirmed read-clock
projection in place when the page is idle. It keeps the current view,
drafts, delivery state, focus and scroll position. Replacement waits for
held answers, running actions, focused controls, open dialogs,
dirty inputs, selections and recent pointer, wheel or keyboard activity.
A deferred publication waits and applies after the interaction ends. A hidden tab keeps only the newest publication and
applies it when visible. Visible changes use at most one polite
announcement per minute. Try again performs the same normal bounded read as
automatic polling and adds no source read. A failed poll keeps the existing
snapshot with a visible source error.

Every view is one `ViewSpec`: a model projection, a text writer, and JSON
fields. HTML views also name a `web/views/<id>.html` template. CLI-only views
keep their text and JSON faces without an HTML section. Projections read the
same published model and acquire no source. The server renders every HTML
partial into the page, so an update replaces every section together.

In the served Inbox, choosing an option or opening "Answer in your
own words" sends up to 64 KiB as `user` through a per-start token. When
text exceeds that limit, the refusal reports the answer's byte size and
the limit; the textarea keeps the unsubmitted text. The server checks
the obligation and runs `amq reply` in the owner mailbox. Concurrent
board submissions serialize across tabs and servers on the same project;
an ordinary CLI answer between the final check and send can produce a
duplicate. Two concurrent legacy publications that interrupt one sync
commit leave the failing command printing
`another writer published during this commit; run the command again`;
no publication is lost.

The served history windows are `5h`, `7d`, `30d` and `all`; an omitted or
invalid `history_window` selects `7d`. The header uses ordinary document
links and marks the selected window with `aria-current`; it needs neither
JavaScript nor a form. Each completed HTML, model and pane
render retains its own window variant, bounded to those four windows for the
current publication. A request receives a copy of its selected render, so
another reader cannot replace it. Refreshes use one completion signal per
refresh; successive readers cannot reuse a wait group that is still waking.

The machine card follows the reference order: total, Teams and sessions,
then By model. Its figures and their sources are:

| Field | Source and meaning |
| --- | --- |
| List-price dollars and tokens | The selected window of the locally merged transcript history. Dollars are a list-price equivalent, not billed spend; priced zero stays zero, unknown price stays unknown, and unpriced tokens remain visible. |
| Prices as of | The existing `UsageView.PricesAsOf`, not the history collection clock. The cost basis does not change by billing provider. |
| Team, seat, role and program | The shared `TeamSeat` metadata for an exact session/handle. Role underscores become spaces; program is its harness. No role is inferred from a transcript. Team and seat rows sort by descending known cost, then name. |
| This project, not a team seat | Buckets outside declared teams whose CWD is the loaded project directory or its descendant. These are lexical comparisons against the loaded model; rendering resolves or reads no paths. |
| Other on this machine | The other buckets, including other unmapped sessions. A count and up to ten cost-sorted safe project IDs are shown; the total still includes every selected other bucket. |
| Subagent cost | The labelled share of matching subagent rows inside the inclusive seat and team costs. It is never added a second time. |
| Models and no-price labels | Token totals by model/harness. `No price` means tokens exist without a current price. It never means `$0.00`. |

Team and group totals are nullable when no bucket was recorded; metadata-only
seats don't acquire zero usage. Publication age and normalized failures use
the history journal as described for collection. Component counters, scan
limits and capacity diagnostics stay under the closed History status details.
Raw transcript paths and native history IDs don't enter HTML, text or JSON;
project labels and the other-session IDs are safe labels and deterministic
opaque IDs.

A base-roster seat's Floor plate also has a Message form. Message sends
`todo`; Request sends `question`, with text limited to 64 KiB. The server
revalidates the recipient in the current roster and always dispatches
`amq send` as `user`. A Floor message keeps the authenticated base root; a
Team message resolves its selected child session by name through the
authenticated pinned-root selection, validates that session in the published
roster, and validates the recipient in the child roster. The command supplies
the canonical direct thread and reads literal text on stdin. It requires an
owner-unpinned serve process, under the same guard as browser answers.
The close-team handoff uses the same authenticated route to a declared lead
in the pinned named session. Other named-session plates keep their copy-only
send commands; no session field can select a cross-project or fanout send.

Every Close/Resume preview and command resolves and validates the selected
session's authenticated context. The board's base identity cannot substitute
for that session.

A close preview with `binding: absent` does not alone make a session a
closed managed launch. The Team page withholds launch controls when such a
session has a live seat, or has neither reboot eligibility nor a saved
launch conversation. When the launch has a durable `closed_at`, presence
activity at or before it does not count as live; later activity does. A live
notifier still blocks Resume. Closes without that timestamp retain the usual
presence-age rule. The action route requires the same published managed
launch classification before permitting Close team or Resume team.

For a managed launch, the Team page offers Close team only for a vacant or exited
team, then runs `amq launch close --session NAME --if-generation GENERATION
--json` after confirmation. This preserves mail and conversation records. It
does not pass `--stop` or signal a live seat. If the team is live or cannot be
verified, the page waits for the team to exit. Exactly one published `lead`
identity enables "Ask the team lead to close the team"; its handoff asks the lead to let
every coder exit, confirm their exits, exit itself, and report back. Zero or
multiple published leads disable the handoff; the board does not guess.
Confirmed Close and Resume, or a publication outside the waiting state, clear
the stored close-request wait before the next team generation.

Resume uses `amq launch --session NAME --resume-only --json` for a closed session only after
every configured non-human seat has a ready saved launch conversation, and
requires every returned conversation disposition to be `resumed`, or `fresh`
or `disabled` for a seat declared with that resume policy. An eligible
previous-boot launch instead uses `amq launch resume --session NAME
--if-generation GENERATION --json`. Both paths execute only for the selected
session; the board never asks for a fresh start of a seat that resumes. Stale or unavailable
previews disable the action. A failed reboot-resume preview is a refusal even
when its decoded row says `eligible`; a typed ineligible row supplies its
reason. Before dispatch, a fresh preview checks the
saved state and exact generation. An execution whose result cannot be
confirmed is indeterminate, logged by action id and session, and never
retried automatically; the page tells the owner to inspect the selected
session's state.

Each owner-action attempt (`send.handle`, and the `instruction.*` actions on Rules) carries an
`A-<8 hex UTC creation minute>-<12 hex random
digits>` action id and runs through one typed allowlisted runner as `--me user`
with no shell. Before execution, the
board atomically reserves `<board>/owner-actions/<id>.json` (mode `0600`)
under the owner action lock with a request fingerprint. An identical retry
replays the saved terminal result without running again; a different
request with the same id is refused. A reservation whose outcome is
uncertain stays pending/indeterminate and refuses another execution, including
after a crash between reservation and dispatch. Unknown outcome never becomes
an automatic retry. The file holds no message or brief text. Completed attempt
records expire with the history prune; pending and unreadable records
remain so retention cannot hide an uncertain execution. An action id carries
its creation minute. Once retention could have removed its record, a missing
record is refused with a thread-check command instead of allowing a second
execution; a still-present saved result can always replay. An id from a future
minute is refused before dispatch.

Text and HTML withhold request bodies; `--json` and the served
`model.json` carry the full published model, including request bodies.
Inspect the original thread when you need the text of a reply
referenced by key.

`~/.amq/board/serve.json` (mode 0600) lets local clients find the
view; shutdown removes its own record. A tokenless GET of the server's bare
`/` returns a short static page that names this file and `amq-board serve`;
it never returns the token or board data. Other tokenless board-data routes
stay unavailable. The optional Claude Code panel
reads `amq/board-pane/v1` from `pane.json` or `--pane-json`; both
transports cap at 4 MiB. The panel starts no acquisition, no
initialization and no worker. Run `amq-board sync --watch` separately
for updates.

The running watch and the running page each move to a strictly newer
installed release on their own at a quiet moment: the watch between
passes when no acquisition or notification is in flight; the page when
no HTTP handler is admitted. A refresh is the normal stop, then the
new image with the listener descriptor carried through
`AMQ_BOARD_SERVE_LISTENER_FD` only — the sealed `serve.<pid>.json`
record lets the next image adopt the same address, the URL secret and
the action token, so an open browser page keeps its URL without
reload. Either switch off (`--no-self-upgrade`, `AMQ_NO_SELF_UPGRADE`
or `~/.amq/self-upgrade.json`) keeps the running release and
`amq-board service status` names `amq-board service restart` as the
explicit restart command.

## Serve and login service

`amq-board serve` follows `pane.json` on its existing polls. The page
has one STALE banner; an old loaded page stays old between polls. No
poll reads a source or retries a failed provider.

`sync --watch` holds `<board dir>/watch.lock` for its lifetime and refuses to
start when another watcher already holds it, naming the other pid when
available. It reacts to queue directories and explicit refresh requests. Its
worker acquires sources serially, combines ordinary bursts with five-second
debounce, and spaces event-driven passes at least 60 seconds apart. It also
waits those 60 seconds after the first pass that follows a service gap. A change
in a validated human inbox's `new` or `cur` directory keeps the five-second
debounce but skips that 60-second gap, so owner mail appears in the next one
or two debounce passes. Other directories retain the gap.
New-seat/root discovery bypasses debounce and rebuilds the watch set. A new
publication directory is inspected by its parent watch. The base queue and
published named sessions are watched. Removing a watched directory reconciles
the directory set immediately. Overflow or another lost watch uses a
sixty-second convergence fallback; it is never treated as proof that nothing
changed. After a clean hour, a successful rebuild clears a retained degraded
watch fact and logs the recovery. A slow complete acquisition runs after ten
quiet minutes. On watch passes, the directory check skips only the history
listing. Both the fast path and the ten-minute reconciliation reuse immutable
envelopes after admission. An in-place edit to an admitted mailbox file is
therefore not reread. An inbox rename or newly delivered message changes the
directory and triggers the normal listing. An open page never requests a pass: sources with no local event can appear
up to ten minutes older.
With notifications enabled, minute-timer floor checks
project held state only: they do not read sources or make the evidence newer.
A failed pass prints once and the loop continues.

### Blocking-question popup

On macOS, set `"notifications":{"popup":"blocking"}` in the user file
`~/.amq/board.json` to show one modal popup at a time for new blocking owner
questions. The default is `off`. A question gets one popup while the watch
runs, including when the dialog closes without a pick. The dialog gives up
after 10 minutes; the question stays open on the board and the phone.
Turning the setting off cancels the active dialog and clears pending popups.

| Question | Buttons |
| --- | --- |
| One or two options, no one-way door | `Open board`, then the exact option labels |
| More than two options, no options, or a one-way door | `Open board` only |

`Open board` is always the default button, so Return cannot accidentally
answer a question. It opens the live board for this project and sends no
reply. An option pick uses the same freshness, owner-environment, route and
current-option checks as a board answer. The popup does not bypass one-way
door sign-off or any mailbox guard. Popup failures are logged and do not stop
source refreshes.

Reads never fork a source pass. A command read whose
confirmation is older than a minute writes `refresh-requests/refresh.json` in the existing board store. The watch's
added directory watch reacts to it while the root is reachable. This request
file is evidence-free and does not change the viability contract. A fatal
read-only error on a command still exits nonzero. The page meanwhile probes the written generation and renders
the current view. The panel retains its existing `pane.json` polls and runs
no acquisition, initialization or worker. Cost and model reads give an
installed watch up to two seconds to publish the requested pass; they never
acquire sources themselves. A publication that remains stale names the
missing or stopped service, or the last failed source, and its repair command.
Their JSON `refresh` object carries the same `state`, `reason` and `repair`.

### Private HTTPS proxy

To open the page from another device on a private network, put a local HTTPS
reverse proxy in front of it and name its exact origin:

```sh
amq-board serve --port 8765 --proxy-origin https://my-mac.example.ts.net
tailscale serve --bg 8765                                       # second terminal
amq-board passkey add --address https://my-mac.example.ts.net   # prints a QR code
```

1. Scan the code with the phone, tap **Create passkey**, and confirm with Face ID.
2. Type the 6-digit code of the phone in the terminal.
3. On the phone, open `https://my-mac.example.ts.net/<token>/`, with the token of the
   localhost link from `amq-board serve` or `amq-board service status`.
4. Tap the answer of a one-way question, tap **Confirm … with your passkey**,
   and confirm with Face ID.

The board still listens on localhost only, and AMQ does not run or configure
the proxy. The proxy must keep the original `Host` header. `--proxy-origin`
takes one `https://host[:port]` with a full domain name; every other `Host`
is still refused against DNS rebinding. `--port` refuses a port in use.

Everyone who can reach the proxy and has the token URL has the authority of
the page, which includes ordinary answers and owner messages. Keep the proxy
private: do not publish it with `tailscale funnel`. A one-way answer there
needs a passkey of that address. A cold start changes the token, so a saved
link stops working; a self-refresh keeps it. The passkey stays.

#### Owner link

`https://my-mac.example.ts.net/open/<request id>` opens that request's card
after passkey sign-in when the fresh board view has exactly one matching
card. Duplicate matches open the Inbox. A closed or unknown request, or one
the fresh board view does not show, opens the Inbox with a short notice. `/open/`
opens the Inbox. These links carry no page token and read no board data
before sign-in.

The proxy origin must serve only the board. A passkey for that address now
opens the whole page, including from devices where it syncs. Removing a
passkey stops new sign-ins, but pages already open keep their token until a
cold start. `amq-board passkey remove NAME` prints this reminder. Run
`amq-board service restart`, or stop and start `amq-board serve`, to end that
access; a self-refresh is not a cold start.

### Login service

After initializing the board with `amq-board sync --init`, run the following
from the project directory to react to directory events, send floor notices, or send the daily digest.

```sh
amq-board service install --session review --notify lead,alt --as floor
amq-board service install --session review --as observer  # digest only, to the published coordinator
amq-board service install --session review --serve  # also start the page
amq-board service status --json
amq-board service restart  # restart the installed watch and page units
amq-board service uninstall
```

From the project directory, `amq-board service status` shows the configured
reviewer route for each repository in the board's GitHub scope. JSON lists
these under `review_routes`. The diagnostic checks the watch's store,
working directory, session, notice settings and running state. A missing
service leaves an externally supervised notifier unverified. To enable notices,
substitute registered lead and observer handles in the displayed install
command. The observer must be distinct from the reviewer. Initial contributor
review requires a PR older than one hour. A new head after a prior review
can qualify earlier. A running notifier alone does not establish eligibility
or delivery for a particular PR.

Use `--as` without `--notify` for a digest-only watch. It sends no floor notices.
Omit both notice flags to publish without sending notices. Install starts
`amq-board sync --watch` and configures it to start at login. If macOS has no
GUI login session, the service starts at the next login. Each canonical board store has one service, named by the first eight hex digits
of its path's SHA-256 digest; reinstalling from another directory using the
same store replaces the service and updates its working directory.
Before changing a login unit, install verifies the full published history.
Large histories can take longer than a board view's ten-second read budget.
Interrupting this verification leaves the login unit untouched.
Install resolves the login route without the shell's AMQ pins, prints the
session and project, and checks every notice handle against that session's
roster. Select a named session with `--session NAME`. An invalid name exits 2
and a missing session exits 3. Install looks up `amq` on the service PATH.
The service PATH is the install command's PATH, with the installed binary's
directory first and duplicate directories removed. Reinstalling refreshes it.

`--serve` installs a second unit running `amq-board serve` with the same
working directory and session. A plain reinstall refreshes an existing
second unit without enabling a missing one; only `--serve=false` removes it.
Uninstall removes both units. Each process
start chooses a new token, and a new loopback port unless `--port` fixes it.
`--port` and `--proxy-origin` need `--serve`, and a plain reinstall keeps
them; `--port 0` and `--proxy-origin=` clear them. Run `amq-board service status`
for the current URL. Install JSON carries `store_digest`; direct serve prints
the token URL only on a terminal. Service and piped output name the mode-0600
serve discovery record instead. Self-upgrade keeps the existing URL through
its listener handover.

- On macOS the agents end in `amq-board.HASH.plist` and
  `amq-board.HASH.serve.plist` under `~/Library/LaunchAgents/`.
  `HASH` remains the unsalted store digest, so the service identity does not
  rotate when `board-label-key` is lost. The installed `BASE_ROOT/extensions/board/watch.log` receives startup errors
  and watch output; the page uses `serve.log` beside it. Each has one rotated
  copy and holds at most 1 MiB.
- On Linux the units end in `amq-board-HASH.service` and
  `amq-board-HASH-serve.service` under `$XDG_CONFIG_HOME/systemd/user/`.
  The default configuration directory is `~/.config`. Read the logs with
  `journalctl --user -u amq-board-HASH.service -u amq-board-HASH-serve.service`.

Status reports whether each installed unit is current, stale or missing,
whether it is running, its executable and version, and its notice recipients
and observer. For a running unit it also compares the manager-owned process
image with the installed image, including a macOS version-store copy. The
running release and self-refresh capability come from each unit's own process
image, not from the published view. When self-refresh is ready to take a
strictly newer installed release, a mismatch says `refresh pending: running
binary differs from disk` and needs no action. Otherwise it says `restart
needed: running binary differs from disk` and names `amq-board service
restart`. An unreadable PID or image says `running binary unknown` and always
names `amq-board service restart`. Neither case is reported as current. A
stale unit definition keeps `amq-board service install` as its remedy. On
macOS, reinstalling also associates the unit with the signed `AMQ.app` used
for the Login Items label; upgrades do not rewrite installed units. Text
status prints the token URL only after resolving the
project store, matching its digest to the record and manager-owned PID, and
verifying process-start identity. The stored address is exactly
`http://127.0.0.1:<port>` (or `http://localhost:<port>` from a transitional
serve), with a numeric port from 1 to 65535 and no user info,
path, query or fragment. Status presents localhost only after a fresh 32-byte
nonce to `/loopback-proof` returns the expected HMAC-SHA256 for the listener's
local address, or when the computer has no IPv6. The token keys the proof but is
never sent. An IPv4-only,
foreign, relayed, or otherwise unproven listener uses the IPv4 link, including
for a transitional localhost record.
An unresolved store withholds the URL. Otherwise,
status names the expanded discovery path. JSON never prints that token and
carries `store_digest`. Status and uninstall work after the board store is
removed.
After pointing a project at another store, run `amq-board service install` again.
Uninstall before moving a project. On macOS uninstall also removes the watch
log, rotated copy and lock. A refused stop leaves the unit in place for a retry.
Serve log files are removed the same way.

When status names `amq-board service restart`, run it from the project
directory. A refresh-pending status needs no action; the running process takes
the release at its next quiet pass. Restart reloads each owned installed unit
without rewriting its definition and requires a new manager-owned PID with a
verified image.
For the page it also waits for a discovery record that matches that PID, then
prints status with the new URL. Reinstalling with the desired
notice flags and `--serve` choice also restarts the services. A failed start
or verification prints status and exits 6. On macOS the previous page process
has 5 seconds to stop, so a long owner answer in flight can be cut. The first
text look names an older publisher and tells you to restart the watch or
reinstall the service.

## Publication and recovery

The board resolves `base_root` and `base_root_id` through `amq env --json` and
binds that identity for the process lifetime. Sessions with the same canonical
base share `<base>/extensions/board/`. The extension contains a versioned JSON
snapshot with its journal, a recovery copy, immutable hash-addressed evidence,
and a writer lock.
The persistent host identity lives at `~/.amq/board-host-id` and is shared across
projects. A host mismatch requires recovery. Back up the whole extension and
keep it on one host's local filesystem.

Initialization is explicit. A read of a project with no board directory
names `amq-board sync --init` in its error. `amq-board sync --init` makes a
board, the owner's `amq setup --coordinator` makes one for a new hub queue, and
the owner's run of `amq team new` makes one after a question. A new board
names `amq-board serve` and, without a registered passkey, `amq-board passkey
add`. An
existing directory, missing initialized state, invalid identity, or
interrupted publication requires recovery. The board never
allocates replacement IDs from a cache miss or automatically restores a backup.
Restore a known complete extension only after reconciling acknowledged owner
corrections; an older backup can lack cancellations.

Source acquisition runs outside the lock. The watch compares each complete
source read against the published facts. If they are equal, only the atomic
`freshness.json` stamp advances: it is mode `0600` and contains
`{"generation":N,"at":"RFC3339","machine":{...}}`, naming the confirmed
generation, the pass time and the computer load that the pass read. Unchanged requests, beads files and stopped-goal journals retain their
published facts. Read views use the stamp to confirm viability and advance
request ages and Floor deadlines. `published_at` and `observed_at` date the
publication and the source measurement. JSON model and pane `confirmed_at`
names the latest matching confirmation. When doctor supplies exact unread
and presence timestamps, the board derives their ages at projection time.
Older readings count forward from the time AMQ measured them. A missing or
mismatched stamp leaves the publication time visible as stale. Source read
failures retain the last successful observation.

A watch holds the decoded state and a content hash of the committed snapshot
and journal. It reads the pair under the shared publication lock. An exact
match reuses the validated state. A changed pair is replayed and validated
before use, even if the generation is the same.

Publication reloads the latest state and retains owner corrections. Evidence
is written and synchronized before the snapshot references it. The snapshot
is synchronized, renamed, and its directory synchronized. The exclusive
publication lock covers the swap. An abandoned publication marker
after lock acquisition requires recovery. An uncertain publication stops writes.
Each publication appends its changes to `journal.jsonl` beside the snapshot, so
a refresh writes what changed, not the whole history. When the journal reaches
a quarter of the snapshot, the next publication writes a new snapshot: the
old snapshot and its journal are kept as `snapshot.backup.json` and
`snapshot.backup.journal.jsonl`, which together are the last generation before
the new snapshot, and `journal.jsonl` is removed once the new snapshot is
durable. Readers replay the journal over the snapshot; a journal that does not
continue the snapshot's generation one by one requires recovery.

An interrupted publication leaves `write-pending`. Run `amq-board recover`
from the project directory. It validates the marker and published files under
the publication lock, then prints the planned recovery without changing files.
Run `amq-board recover --yes` to apply that plan; add `--json` for machine
output. The plan names whether the journal is kept, truncated or removed.
An unknown marker, unreadable file, invalid identity, or journal that does
not continue the snapshot refuses unchanged with a typed reason.

For `journal append pending`, recovery accepts a verified missing, empty or
complete journal and removes only a trailing partial line. For
`new base pending: generation N`, it validates the installed snapshot alone.
Before removing a nonempty old journal, it requires the same bytes in the
recovery copy, replays that copy through the ordinary journal reader, and
requires its validated generation to be N-1. Without the installed base the
retained primary pair is itself validated through the ordinary reader and
kept only when its effective generation is exactly N-1. Invalid operations,
an unrelated journal, or missing provenance refuse unchanged. Every recovery path validates the retained
result's schema, identity and replayed state, checks the directory before
taking the writer lock and the live store identity under it. Retained
snapshot and journal files are synchronized before the directory is
synchronized and the marker is removed.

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

Existing snapshots retain withdrawal adoptions read-only. Exact adopted keys
stay cancelled and their withdrawal evidence remains available. There is no
new import command and no migration of the existing state.

## Local suggestions and on-demand classification

Local-model suggestions and on-demand request classification are not
supported; `amq-board suggest`, `amq-board suggestions`,
`amq-board adopt-suggestion`, `amq-board ignore-suggestion`, and
`amq-board classify` exit 2 with the named reason. The deterministic `amq thread settle` plus the configured
task trackers carry the same facts without a model calling into the board
state. Old published snapshots that still carry `suggestions` or
`request_labels` fields read with the same keys ignored; a board.json
that still names a `suggestions.endpoint`, `suggestions.model`, or
`suggestions.digest` block warns once and applies the rest of the
configuration.
