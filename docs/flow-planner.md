# Flow planner

AMQ reads recorded facts, computes a deterministic plan that a person can
check, and displays it through `amq dispatch plan` and the board's Work view
(HTML and `amq-board --view flow`).

## Facts, plan, and act

The planner separates three responsibilities into plain data and strict
package boundaries:

| Part | Role | Owner | Never does |
| --- | --- | --- | --- |
| **Facts** | Append-only events and readings: starts, hand-overs, verdicts, merges, releases, account readings, and machine load. | Bus and board collectors | Decide |
| **Plan** | Pure value: ordered moves with reasons, stage counts, active constraint, estimates, and missing inputs. | `internal/plan` | Read files, read the clock, start processes, or keep hidden state |
| **Act** | Claims work after re-checking live state; the plan never writes or claims anything on its own. | `internal/dispatch` | Estimate or rank |

`plan.Compute(world) Plan` takes the entire `World` as a value,
including `now`. Live runs, unit tests, and historical replays execute the same
function. Deleting a plan loses nothing: every estimate is recomputed from
recorded facts.

## Moves and policy

`internal/plan` plans moves with a closed set of verbs: `review`, `rework`,
`build`, `release`, `unstick`, and `wait`. Every
move names its seat, item, cause with numbers, and what it supersedes. A `wait`
move always states its cause and the time or event that ends it.

Hard rules are never traded:

- A reviewer is never an author of the change.
- Two reviews require two distinct seats.
- One-way work waits for owner approval.
- A review is never held back by a build admission limit, an account budget, or
  an unknown input.

Ordering runs in two steps:

1. **Combined priority list** of all ready work — reviews, repairs, and new
   builds — sorted by the **index heuristic** (`weight / remaining hours`),
   largest first, breaking ties by longest wait and then item ID. Priority
   weights for P0 through P4 are `8, 4, 2, 1, 0.5`.
2. **Seat selection and admission**:
   - A review goes to a free non-author seat (preferring higher measured
     rejection rate among free seats, then fewer open builds; never waiting for
     a stricter seat).
   - A repair goes to its builder, or to the free seat with the fewest open
     builds when the builder is busy or gone.
   - A new build goes to the free seat with the fewest open builds per live
     worker, only while that seat holds fewer than 2 open builds per live
     worker. Reviews and repairs are never held by this admission limit.

The planner is a tested heuristic, not a proven optimum. When estimates are
equal or unknown, the index reduces to priority, then age. A task waiting on
the owner, an external person, or a named external event is **parked**: it
frees its worker and does not count against build admission limits.

## Unknown stays unknown

Unknown is its own value — never `0`, never "free", and never "empty". Missing
or stale inputs stay neutral and are listed explicitly in the plan:

- Unknown model uses the project average.
- Unknown account budget or machine load applies no limit, and the plan states
  what it did not check.
- Unknown history falls back to priority, then age.
- Time and review-pass estimates disclose their starting values and measured sample counts until at least five samples are available.
- An old reading or a passed reset window is treated as unknown.
- No unknown input refuses a start, blocks a review, or ranks a model last.

## Laws

`plan.Compute` and plan readers enforce ten invariants:

1. **Deterministic:** the same world produces the exact same plan bytes.
2. **Order-independent:** input slice order does not change the plan.
3. **Hard-rule safe:** no move violates a hard rule.
4. **Explicit waits:** `wait` is emitted only for a cause that is true in the
   world (hard rule, account budget, machine load, owner gate, build admission,
   or nothing ready for that seat), and the build admission limit is never `0`.
5. **Single builder, distinct reviewers:** an item gets at most one build or
   rework move; two reviews of one item go to two seats.
6. **Budget fit:** planned builds on one login, together with its unfinished
   tasks, fit within the remaining budget when that budget is known.
7. **Parked frees workers:** a parked item holds no worker and does not count
   against a limit.
8. **No interruption:** a busy worker gets no second move (a seat with a second
   free worker can). Stopping running work is always the lead's act.
9. **Neutral unknowns:** unknown inputs follow the rules above and never block
   a review or rank a model last.
10. **Fresh and project-scoped reads:** readers reject a plan from another
    project or from the future; stale plans are displayed with their age
    (`amq dispatch plan` shows old advice with its age first and `--json`
    returns the record), while claiming (`follow`) falls back to ordinary order
    when the stored plan is stale, and live claim execution—not the plan—decides
    who owns a task.

## Configuration

`dispatch.plan` in `.amqrc` is the only planner setting (`off` or `advise` by
default). There are no numeric tuning knobs. See
[Dispatch plan](configuration.md#dispatch-plan) for syntax, hot-reload, and
refused-edit behavior.

## Following a plan

With `follow`, `amq dispatch next` reads a fresh stored plan for this project
and claims this seat's planned Build item. A non-Build move is a wait: the
command exits `6`, prints the planned reason and ending condition, and claims
nothing. If another actor claims the planned item first, or the plan is missing,
unreadable, stale, foreign, or has no move for this seat, the command says why
and uses the ordinary ready order. `advise` and `off` never change selection.

A known login budget is enforced at the claim boundary, not only in the plan.
After taking the existing seat and item locks, `next` takes a lock keyed by the
login account ID under the base root. It freshly reads every in-progress tracker
card, adds newly started work for this login to the stored-World spend without
double-counting, and applies the same pure budget rule as the planner. Only then
does it write the existing crash/retry pending record and make the single atomic
`bd update --claim`. A budget refusal writes no pending record. Locks stay
ordered seat, item, login, so competing seats do not deadlock. Unknown usage
means no limit and is disclosed; an indeterminate fresh read fails closed.
Work of other projects on the same login is seen only at the next usage reading.

## Where it runs

`amq-board sync --watch` computes the plan after each publish and writes
`{"world": ..., "plan": ...}` atomically (mode `0600`) to
`extensions/plan/plan.json` through `internal/planstore`. It reloads `.amqrc`
`dispatch.plan` on each refresh, keeping the last good value on a refused edit;
when `dispatch.plan` is `off`, it skips computation and removes any stored
`plan.json`, and `amq dispatch plan` reports that the planner is off instead of
showing old advice. The board's Work page (HTML and `amq-board --view flow`)
reads the same stored plan above the Work columns, omits it when missing,
unusable, or `dispatch.plan` is `off`, and shows its age first when stale.
Computation uses no model calls, no network, and no extra
process. A planner failure never fails the sync. When no published plan is
available, `amq dispatch plan` exits `6` with the command to start the sync.
