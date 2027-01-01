# Read board views

*Reference.*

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
When a stored flow plan is available and `dispatch.plan` is `advise`, the Work
page and `amq-board --view flow` show the plan above the stage columns; they
omit it when the plan is missing, unusable, or `dispatch.plan` is `off`, and
show its age first when stale.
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
folded old seats, and unreadable teams. Folded seats count only as old. On the page a seat waits for an open question or review
request; `--view team` and its JSON count questions only. Unreadable teams are excluded from the wait count and named;
incomplete question reads use an at-least count with an explicit read note.
The legend uses recorded state words, and orange connectors
lead to waiting seats. Links use Inbox targets; an omitted Inbox row opens
the Inbox view. Desktop Canvas places the same nested list in a fixed frame.
Drag pans, and arrow keys pan when the frame itself has focus. Control or
Command with the wheel and a trackpad pinch zoom. Plus and minus zoom and zero
fits on the focused frame. Buttons provide the same zoom and Fit actions. On a
phone they are in normal flow below the chart and above the legend. The Teams
header has a Chart and List switch. List is the default, and the browser
remembers the choice for this board address. Desktop List is a flat server-rendered table of the
coordinator, team agents, and non-team stations, with state, current owned
work, last recorded activity, and filters. The Team column links to the team,
also when that team has no chart yet. It says Not on a team only when no agent
of the session has a team role. A row without a chart shows its unread messages.
Rows that share an agent name also show the AMQ session of each agent.
For a card that names only a handle, only the unique seat with the latest
recorded activity in the last 24 hours lists it as current work. A tie or no
recent seat assigns nobody; other matching seats say `assigned to HANDLE,
session not known`. Seats with no recorded activity for seven days fold into
one line only when they have no open question, unread owner mail, current work,
prompt, or needs-attention/waiting state. A seat with no recorded activity also
needs no role or model before it can fold. The summary counts these seats as
old, not in their former state group.
Its panel gives a wake check and one way to message the seat: the message
form for a base-root seat on the live page, else the command with a Copy
button. Such a seat has no second card under the List. With no team chart,
the List still shows the non-team seats. Focus reveals an off-screen card, and
page replacement restores its frame position. Print shows the whole chart without its frame.
The chart adds no execution controls or another data read.
Team panel behavior, interaction, accessibility, and fallbacks follow the
[board product contract](../../internal/board/web/PRODUCT.md).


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


## Work dispatch

The board has no dispatch controls. Assign, move and finish beads with
`amq dispatch assign|move|finish` in a terminal; AMQ's `dispatch` authority
rules remain the sole authority.
