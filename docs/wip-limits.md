# Work limits for dispatch

By default `amq dispatch next` gives a seat one task at a time, and
`amq dispatch assign` has no limit. A project can opt in to two limits: how
many tasks one seat holds, and how many pull requests wait for review.

## Turn it on

Set a profile in the project's `.amqrc`:

```json
{
  "root": ".agent-mail",
  "dispatch": {"lead": "lead", "wip_profile": "steady"}
}
```

| Profile | Tasks per worker | Days of review |
| --- | ---: | ---: |
| `steady` | 1 | 0.5 |
| `aggressive` | 2 | 1 |
| `max` | 3 | 2 |

Remove the setting to return to the default. The limits also need a board:
`amq-board sync` publishes the facts to `extensions/board/wip.json`, and
`amq-board sync --watch` keeps them fresh. Dispatch reads that file and Beads.
It makes no network call for the limits.

## The two limits

```text
seat limit   = tasks per worker * workers
review limit = max(live builder seats, ceil(merged in 7 days * days of review / 7))
```

- **Seat.** Tasks in progress count, also stale ones. A task with an open pull
  request that is not a draft waits in review and does not count against its
  author. Epics and tasks with an open blocker do not count. AMQ has no evidence
  that a seat runs more than one worker, so workers is 1.
- **Review.** Each open pull request that is not a draft counts once. One pull
  request alone never holds the board.

A seat is a handle in one session. When two sessions use the same handle, a
task counts for the seat whose queue holds its open request.

Dispatch matches tasks by their Beads id. A task that was closed after the last
sync does not count. A task that was claimed after it counts.

## Read a refusal

A refusal exits with code 6 and prints the numbers and the tasks behind them:

```text
HOLD builder 2 >= 2 per worker * 1 worker = 2 [demo-a, demo-b (stale)]
HOLD review 8 >= max(4 live, ceil(56 merged * 1 / 7)) = 8 [demo-c (github.com/acme/demo#12), ...]
```

The first line says that `builder` holds two tasks and that `aggressive` allows
two. `demo-b` shows no change for longer than the board's `stale_after`
(36 hours by default): finish it, move it or close it.

The second line says that eight pull requests wait. The fleet merged 56 in seven
days, which is eight a day, and the profile allows one day of review.

## What is never held

The limits hold only new starts through `next` and `assign`. Review replies,
`land`, `finish`, `move`, and an `assign` of a task that the seat already holds
or that is in review always continue. `next` names an owed review before it
checks a limit.

## Assign over a limit

The lead gives a reason:

```bash
amq dispatch assign demo-d --me lead --to builder --force-wip "release blocker"
```

The assignment message keeps the reason in its `force_wip` context field.
`next` has no such flag; its refusal prints this command for the lead.

## When a limit does not apply

Dispatch prints a warning and keeps the default rule when the setting is not
valid, or when the board facts are missing, older than 30 minutes, or dated in
the future. A sync that could not read AMQ, Beads or GitHub publishes no facts.
A seat that the facts do not name keeps one task at a time.

The review limit needs every merge of the last seven days. It does not apply
when GitHub is off, when `shipped_window` is shorter than seven days, or when
the board's read is cut. The board reads the 100 most recently updated merged
pull requests of each repository, so a busier project has only the seat limit.
With `--tracker none`, or for an item that is not in Beads, only the review
limit applies.
