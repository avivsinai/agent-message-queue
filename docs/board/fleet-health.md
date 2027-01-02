# Inspect fleet health

*Reference.*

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
`amq who --json` and `amq doctor --facts --all-sessions --json` at sync.
Older clients use `amq doctor --ops --json` per queue. Board JSON includes
`stations` and `dormant_mailboxes`.

After listing sessions, sync reads mailbox state and open requests in
parallel under one 60-second deadline. If the mailbox command times out,
the Floor reports one warning for the batch. Successful request reads
remain available. Missing mailbox counts and activity times stay unknown
until the next successful read. The private watch log records command
durations on a failed read.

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
  or open `todo` or `review_request`. The notice names only seats of the
  observer's session and base-root seats. It is sent once, and again only
  after an unassigned ready bead was there in between.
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
  the pi prompts, the Grok permission, question and sign-in prompts that
  [its status relay](../wake/grok.md#dialog-guard-grok-prompts) reports, and
  the coop exec Startup markers of Claude Code, Codex and Cursor. A Grok
  prompt marker still on disk after ten minutes reads as unconfirmed unless
  its relay is proven gone. An unreadable Grok marker reads as unconfirmed
  at any age. A Grok seat with no open prompt reads
  `not_assessed`, never `none`: no marker does not prove that Grok reports
  its prompts. After a held Grok prompt, a complete `not_assessed` reading
  ends the notice under the same activity rules as `none`. A request
  that Codex is set to review itself (`approvals_reviewer = "auto_review"`)
  counts only when the Codex session shows no progress for two minutes, and
  the notice says so.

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
repositories outside the board, name one project in the user's
`~/.amq/board.json`:

```json
{"forges":{"github":{"follow_own_items_in":"/path/to/project"}}}
```

The items belong to the account and not to a project, so only the watch and
board page of the named project read, show, and report them. The setting is off
by default; then the watch makes no extra request. Private and internal outside
repositories stay excluded unless you also set
`"follow_own_items_private": true` in `~/.amq/board.json`. Both settings hot-reload
on each refresh and keep the last good value on a refused edit. The watch needs
`--as` and `--notify`. A project file cannot set either key, and
`sources.github: false` also turns it off.

The watch makes one read-only GitHub GraphQL call per cycle for up to 50 open
and 50 recently closed items. It waits at least ten minutes between two calls,
or `forges.github.ttl` when that is longer. With the default, news arrives about
10 to 20 minutes after the event; a longer TTL delays it too. The call excludes
the account's own repositories and those of the board, and excludes private
repositories unless `follow_own_items_private` is true; each result is checked
again. It asks for item titles for the board group, and asks for no issue,
comment, or review body text.

On the board, a quiet **Opened elsewhere** group lists each followed item's
title, repository, newest event (`answered by <login>`, `checks failed`,
`checks passed`, `merged`, `closed`), time, and link. It never counts as waiting
on the owner, never shows `"find a reviewer"` or `"ready to merge"`, and shows
no comment text. Any limit that cuts items or history off is counted and shown;
a failed read says `"not read"`, never `"no news"`.

The `--notify` handles get one passive `status` message labeled `followed` with
each new reply or review, each final check result of the newest head commit, and
each close or merge: who or which head, when, and a link. It asks for no action.
One item is always reported whole. Another item that would bring the message
above 20 events waits for the next one. These items never become cards, and no
floor rule reads them. Your own activity is not reported. Bot replies and
reviews alone cause no message; a close or merge by a bot does. Automation that
uses a normal user account looks like a person. Activity from before the first
read is not listed, and replies after an item closed can be missed.

A read that takes longer than ten seconds counts as failed, and the next try
comes after the same wait as after a good read. A failed read is never shown as
no news. After three failed reads in a row one message says so, and the next
good read lists what happened since. A message also says when a cut list or a
long history can hide news. `followed.json` in the board's store keeps
repository names, titles, event identities, newest-event display summaries, and
times, without comment or review text. When it cannot be written, the watch
makes no request. The outcome is stored after the message is sent, so a crash
between the two can repeat one message. The record of a closed or missing item
is kept for 30 days. Switching the setting off removes the file.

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
