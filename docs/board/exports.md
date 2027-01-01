# Export board data

*Reference.*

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
  relaunched or by a seat that left the roster. These tasks are left out of
  per-model ratio, mean and cost rows. Every known model keeps its own rows.
  The unattributed count stays visible. It does not count a task whose event
  order is unclear, also when the model of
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
