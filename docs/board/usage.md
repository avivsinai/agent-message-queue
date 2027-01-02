# Inspect usage and model outcomes

*Reference.*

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
observed time for joining a quota reading. A home with no identified
sessions has one account keyed by `provider@<canonical-home>`. When a home
also has identified sessions, spend without an owner uses the separate
`#unattributed` key. A declaration can spell a home under `~`.

For an identified Claude account, the board uses the declared billing kind
first, then a current five-hour or weekly quota window from its
transcript, then a matching organization from the login status. A complete
native home read showing one owner can also use that home's consistent
login kind and plan. After a login switch, the board shows the home's login
kind on the previous sole owner until the new login records its first turn.
The JSON field `kind_source` identifies these sources as `declared`,
`statusline`, `harness`, or `home-login`.

AMQ `claude-print` records each observed `rate_limit_event` against the
transcript of the session it resumes. A late reading from the last run
can appear at the next injection if AMQ can confirm the same login.
Other workers can send status-line JSON or one stream event to
`amq-board statusline`. A relayed stream event
identifies only the home (`CLAUDE_CONFIG_DIR` or `~/.claude`). Without a
confirmed transcript the board leaves the login unknown.
The quota relay reads no transcript content, credentials or Claude settings. It
always exits 0 without output. Current live Claude windows print the percent
left, reset time, reading age and, for a stream reading, `from Claude stream`.
Each window keeps its own latest value, time, source and transcript.
A five-hour update leaves the weekly reading intact. Without a reading, Claude shows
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


## Models

Open **Usage → Models** to compare delivered-task quality and cost by model,
team and task size for the report's window. The table shows first-pass rate,
mean rework rounds, brief changes, takeover rate, escapes, false done, and cost
per accepted task. `tasks.delivered` is the delivery cohort.
`tasks.awaiting_review` counts its tasks whose last verdict is absent or fix.
Text shows these counts as `n=<delivered> (<k> awaiting review)`. Only settled
tasks, whose last verdict is pass or takeover, enter rates and miss counts.
All findings from all their review rounds count, including reviews recorded
after the report window. On settled tasks, the Brief changes column and
`brief_changed_rounds` JSON field count unique review rounds with a verified
`brief_changed` message reference. The referenced message must exist in the
history the board reads, carry the same task tag in the same message scope,
and be sent after the later of the delivery message's send time and the
time of the previous review of a different round, and before the current review. A delivery message,
whether typed or a legacy `handoff` or `review_request`, is never a valid
reference. Every ordinary `task:` label on the reference must name the same
task. A referenced message
outside the retained history makes the round count as rework. A message sent
by any seat with a delivery processed before the review also makes the round
count as rework. Each marked message that reaches verification and fails a
check increments `brief_changed_rejected` once on the model row, so a re-sent
rejected review counts again. Marks discarded because the verdict is not fix,
findings are present, `false_done` is true, or the value is not a string do
not count. Task JSON exposes each verified count in `brief_changed_rounds`.
Pruning does not keep the referenced message. Once it is pruned, the round
counts as rework. A brief change after a pass still costs a re-review round:
pass, marked fix, pass gives two rounds and raises `rework_rounds_mean` by 1.
The same change before the first verdict adds no re-review round. Verified
rounds stay in raw review history but do not affect coder rework or findings. A marked fix makes
the task await review until a later pass, and an unmarked round cannot be
marked later by sending the event again. A miss rate
is findings divided by settled tasks, not the percentage
of tasks with findings. It can exceed 100%: 31 findings over 30 settled tasks is 103.3%.
Text shows the finding and settled-task counts beside each quality-change rate.
Each model's top miss types
open inline with task, commit, verdict, severity, and brief-coverage examples.
Repository examples show only the directory label, never a machine-local path.
The window's coverage and the unmatched-message rate stay visible above the
table. Models notes report `untagged_review=N` when in-window review responses
lack `task:<id>` metadata. A null rate or unavailable cost displays **unavailable**, or **not read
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
`baseline_rate`, `baseline_n`, `baseline_since`, `baseline_until`, `started`,
`window_seconds`, `proposal_id` and `keep_bar`. The proposal fixes `keep_bar`:
`history_weeks`, `swing_multiplier`, `weekly_swing`, `required_reduction` and
`history_sufficient`. The gate measures the mean absolute change between
consecutive complete weekly miss rates in four windows before the running
report. Four weeks give three changes. Fewer than four verified weeks leaves
history insufficient. The required reduction is twice that swing. Once the
baseline is verified, the board subtracts it from that measured baseline,
clamped to zero, to report `quality_change.max_miss_rate`. The recorded rate
stays in the todo for the record. The fixed rule requires four weeks,
multiplier two, a reduction of twice the recorded swing, and a seven-day
measurement window when history is sufficient. A tuner report shorter than
72 hours cannot supply complete weekly history. An invalid or changed bar,
missing proposal ID, different proposal model or miss, or reused proposal
reports `verdict: "bar_changed"`. A user answer of `Apply edit` must reference
the proposal before the window start. A missing or declined answer gives the
`answer` cause. A retroactive or non-seven-day window gives the `window` cause.
The start must be after the proposal, no later than the todo creation, and
within one minute before it. A pruned proposal reports
`proposal_pruned`. The baseline ends exactly at `started`, and `window_seconds`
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
counts selected tasks that have not settled. Once review is due and the current
rate is verified, `quality_change.verdict` is `keep` only at or below the
maximum computed from the measured baseline and strictly below that baseline.
Any other verified
rate is `rolled_back`, including an equal rate when the swing is zero. Missing
weekly history or a measurement that never verifies gives
`not_enough_history`, never keep. While review
is not due or verification still waits for the allowed review delay, the
verdict is `pending`. Once the window and that delay pass without a verified
rate, the verdict is `not_enough_history`. A legacy todo with no bar keeps an
empty verdict and the old lead-decision behavior. The lead
applies a computed verdict and closes the todo. The board never edits the
template.
