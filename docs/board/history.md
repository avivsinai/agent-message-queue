# Inspect task history

*Reference.*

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
root. `started_at` is unambiguous Beads `started_at` evidence when retained;
otherwise it is the latest assignment to the delivering seat, never the first
dispatch to another seat. `start_source` distinguishes `recorded` from
`assigned`. `first_review_at`, `last_review_at`, and `review_rounds` join direct review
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

`delivery.flow` measures released work without inventing missing timestamps.
`actual.mean_seconds` is the mean ready-to-release time over rows with both
timestamps. `no_wait.mean_seconds` holds each row's recorded operations fixed
and removes only time between them: ready-to-start, final-review-to-merge, and
merge-to-release. Build is start to first review request; one review round is
the span from its first request to its last response, so parallel reviewers
are not summed. Untyped direct responses use their handoff sequence, not a
shared zero round. Land-time verdicts without request times add no operation
interval; repair is the span between review rounds. Complete evidence
for every stage is required. `covered` and `total` accompany each mean, and an
uncovered mean is null, never zero.

`stages` divides the same covered timelines into scheduling, build, review,
repair, merge, and release. `share_of_wait` is the stage's share of the
between-operation wait; it is null when that wait is zero. This is a no-queue
bound for the same recorded operations, not a claim that another policy is
optimal or that all recorded waiting is removable. `scheduling` totals the
ready-to-start interval and the part that does not overlap another recorded
build or repair by that seat. This is evidence of recorded availability, not
proof that a process was idle. `repair` totals repair intervals and their
overlap with another build or repair by the same seat. Unknown builder
identity makes `seat_available_seconds` and `builder_busy_seconds` null.

`reviewers` counts a non-strict author paired with a strict final reviewer.
A direct final GO and its land-time public record count as one verdict.
Strictness is the upper half by raw typed changes-requested rate among seats
with at least eight verdicts in the cohort. The author must be qualified and
outside that half, and every final reviewer must be qualified; otherwise the
row is not covered and `share` remains null when no row qualifies. This raw
pairing measure does not claim that strictness proves defect detection.
`post_delivery_findings` counts delivered `fix-of` tasks after the source
task's delivery. Unresolved lineage, missing review evidence, or missing
chronology increments `unknown`, not a zero finding count. Incomplete
history makes the whole `post_delivery_findings` value null.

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
