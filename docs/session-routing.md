# Session routing and safety

AMQ keeps each named session in its own queue root. A participating shell is
pinned by `AM_ROOT`, `AM_BASE_ROOT`, and `AM_SESSION`; identity-aware shells
also carry AMQ-managed root identity tokens. For a named session,
`AM_BASE_ROOT` is the authorized parent. For a sessionless context, it is the
exact root and `AM_SESSION` is empty. Do not set the identity tokens manually.

A Claude Code session or Codex thread bound with `amq coop join` has none of
these variables. Each `amq` command in it finds the bound context by the
session's key (for Claude Code, the chat id in its session record under a
host application such as the desktop app, else `CLAUDE_CODE_SESSION_ID`; for
Codex, `CODEX_THREAD_ID`) and then runs as in a pinned shell; a binding that
cannot be used is a context mismatch. See
[Claude Code desktop app](../COOP.md#claude-code-desktop-app) and
[Codex desktop app](../COOP.md#codex-desktop-app).

## Root selection

Root precedence is explicit `--root`, `AM_ROOT`, project `.amqrc`,
`AMQ_GLOBAL_ROOT`, then eligible implicit fallbacks. Within a Git checkout,
only repo-local implicit state is eligible. A nested or linked Git worktree
is its own discovery ceiling: a parent checkout's `.amqrc` or `.agent-mail`
is not adopted. An unreadable or invalid project `.amqrc` blocks
lower-precedence fallback; an explicit `--root` or `AM_ROOT` can override it
intentionally. Status displays (`amq who`, `amq doctor`) keep the working
directory's configured `.amqrc` root as its own base even when a sibling
directory beside it also contains a queue.

A direct `--root` selects a queue. It is not a federation route. A session
directory is a session for a direct root only with session evidence: an active
session pin, a `.agent-mail` parent, or an `.amqrc` above the root that names
its base. Without that evidence it is a plain queue, and a session with no
roster of its own is refused as not initialized: run the command through
`amq coop exec --session <name>` from the project directory, or give the
session a roster with `amq init --root <session-root> --agents <agents>`.
`send` refuses
an explicit root in a different base tree when the caller has an active
session and supplies no `--project`, `--session`, or `--from-session`. Use
`--project` or `--session` for replyable routing because these options add the
sender-origin metadata that `reply` needs. Bare-root scripts without session
evidence keep direct-root behavior and can create an unreplyable message.

## Session guard

`read`, `drain`, `monitor`, and DLQ commands compare their target with
the active pin before reading or moving mailbox state. `monitor` repeats this
check while it waits. `send` and `reply` apply the same guard to
their local source. A mismatch exits with code 5. Target routing does not
authorize a mismatched source.

An implicit participating command also refuses when its pin conflicts with an
initialized queue in the current project. A live identity-bound sessionless
pin is the narrow exception: when both identity tokens authenticate its exact
root, that explicit context outranks ambient project discovery. Named, legacy,
incomplete, stale, and mismatched pins still refuse.

`amq wake dialog` also gives a live identity-bound named pin that
authenticates its exact root precedence over the folder's queue, because the
hook changes only a hold marker in its own seat's mailbox. The hook checks the
pin before the folder, so when the pin's root identity is not this root, the
refusal names that mismatch. A pin with no identity tokens still gets the
folder check. A dialog hook that the session guard refuses writes nothing,
exits 0, and says why on stderr.

When amq commands typed in a new seat will refuse in the folder where the seat
works, `amq coop exec` prints one warning at launch. For Codex that folder is
the `-C`/`--cd` folder, with links resolved. The check reads the pin and
`AM_ROOT` from the seat's environment. The warning names that folder, the
seat's queue, the folder's queue and the
`.amqrc` that selected it when one did, and it says to pass `--root` with the
seat's queue.

Use a named `--session` or `--project` route when possible. For intentional
raw-root access, `--ignore-session-pin` requires a non-empty explicit `--root`.
Explicitly empty root or session values are usage errors. `--base-root` gives
`doctor` configuration authority only; it does not bypass the guard.

`list`, `team list`, and `doctor --root` remain read-only inspection paths on
a mismatch and report a warning. Doctor repairs are allowed for the
authenticated pinned base root or with an explicit `--root` plus
`--ignore-session-pin`. Other mismatch
repairs are skipped and reported as structured doctor errors while the doctor
process continues with exit 0.

`doctor --fix-mailboxes` creates only missing required directories for the
configured roster and reserved `user` handle. It reports discovered mailboxes
outside that roster but never repairs them. It does not edit, move, overwrite,
or delete message files; unsafe types, symlinks, unreadable paths, and
concurrent layout changes fail closed. `--base-root` must name the target or
its direct parent.

Message publication uses a unique attempt file in `inbox/tmp` and a
no-replace `tmp -> new` commit. An existing same-name `new` file is never
overwritten: identical bytes are an idempotent success, while different bytes
preserve both copies and return a collision. Claiming `new -> cur` also refuses
to replace a retained same-name message.

`send --from-session` is deliberately double-explicit and resolves its source
from the supplied raw base; callers must verify that base before sending.

### Session-pin decision table

This table is the behavior-preserving contract for session-pin policy. Rows are
policy decisions, not call sites. The pure implementation is
[`internal/sessionguard/session_guard_table.go`](../internal/sessionguard/session_guard_table.go),
and the existing handlers feed their normalized evaluator facts through it.

#### Dimensions

- Policy: `Mailbox`, `Source`, `List`, `Env`, or `DoctorRepair`. Route explain
  is `Source` with the JSON error channel.
- Pin: absent, valid legacy, valid identity, or invalid (malformed,
  incomplete, stale, or unauthenticated).
- Relation: `Unbound` (no pin/tree conflict), `Match`, `Mismatch` (pin or CWD
  conflict after evaluator normalization), or `OwnPinnedBase`.
- Flags: routed mailbox target, ignore pin, explicit root,
  cross-project source route, and from-session source route. Explicit
  root/cross-project only affect the pre-table CWD check; they never waive a
  pin mismatch.

The evaluator normalizes the target relation before this table runs. An absent
pin with no established conflicting tree is `Unbound`; a valid pin with a
matching target is `Match`; a pin or CWD conflict is `Mismatch`; and the
explicit pinned base-root inspection/repair case is `OwnPinnedBase`. Filesystem
resolution, identity authentication, preflight validation, and CWD conflict
detection remain outside the pure table.

The four non-success channels are first-class verdicts: exit-5 refusal,
warning-and-continue, structured doctor error with process exit 0, and route
JSON error with process exit 0.

#### Canonical 15 rows

| Row | Policy/input condition | Verdict |
|---|---|---|
| R01 | Any policy; unbound relation (including explicit env repin) | Allow |
| R02 | Any policy; valid pin and matching target | Allow |
| R03 | Mailbox; routed `--session` after route preflight | Allow |
| R04 | Mailbox/source/doctor; validated `--ignore-session-pin` early bypass | Allow |
| R05 | Source; `--from-session` after separate source identity preflight | Allow |
| R06 | List; own pinned base with explicit root | Allow; suppress warning |
| R07 | Doctor repair; own pinned base | Allow repair |
| R08 | Mailbox/source/env; valid pin or established tree mismatch | Refuse, exit 5 |
| R09 | Mailbox/source/env; invalid pin | Refuse, exit 5 |
| R10 | List; valid pin/tree mismatch | Warn and continue |
| R11 | List; invalid pin | Warn and continue |
| R12 | Doctor repair; valid pin/tree mismatch | Structured error, continue, exit 0 |
| R13 | Doctor repair; invalid pin | Structured error, continue, exit 0 |
| R14 | Source with JSON channel (route explain); valid mismatch | JSON error, exit 0 |
| R15 | Source with JSON channel (route explain); invalid pin | JSON error, exit 0 |

`IgnorePin` and `Routed` are early policy rows only after the existing caller
preflight. `send --from-session` has a separate source identity preflight.
`CrossProject` never turns a source pin
mismatch into an allow.

#### Site-to-row mapping

| Source site | Policy/phase | Rows consulted |
|---|---|---|
| `internal/cli/read.go` (`runRead`) | Mailbox entry | R01, R02, R03, R04, R08, R09 |
| `internal/cli/drain.go` (`runDrain`) | Mailbox entry | R01, R02, R03, R04, R08, R09 |
| `internal/cli/monitor.go` (`runMonitor` and revalidation) | Mailbox entry/revalidation | R01, R02, R03, R04, R08, R09 |
| `internal/cli/list.go` (`runList`) | CWD and warning inspection | R01, R02, R06, R10, R11 |
| `internal/cli/dlq.go` (`runDLQ*`) | Mailbox entry | R01, R02, R03, R04, R08, R09 |
| `internal/cli/launch.go` (`runLaunchEngine`) | Mailbox entry | R01, R02, R03, R08, R09 |
| `internal/cli/launch_public_api.go` (`resolvePublicLaunchTarget`) | Mailbox entry | R01, R02, R03, R08, R09 |
| `internal/cli/cleanup_launch_execution.go` (`cleanupLaunchExecution`) | Mailbox entry and recheck before removal | R01, R02, R04, R08, R09 |
| `internal/cli/wake_dialog_unix.go` (`runWakeDialog`) | Mailbox entry; a refusal makes the hook do nothing | R01, R02, R08, R09 |
| `internal/cli/send.go` (`runSendStep`, also called by `handoff`) | Source branches | R01, R02, R04, R05, R08, R09 |
| `internal/cli/reply.go` (`runReplyStep`, also called by `handoff`) | Source entry | R01, R02, R04, R08, R09 |
| `internal/cli/route.go` (`explainRoute`) | Source JSON probe | R01, R02, R14, R15 |
| `internal/cli/env.go` (`runEnv`) | Ambient env resolution | R01, R02, R08, R09 |
| `internal/cli/doctor.go` (repair gates) | Wake-lock and mailbox repair | R01, R02, R04, R07, R12, R13 |
| `internal/cli/doctor.go` (identity diagnostic) | Evaluator-only diagnostic | no decision row |

Monitor revalidation must abort on a
mid-wait repin and uses the same refusal row as entry. Doctor’s pinned-base
exception and structured-error/exit-0 reporting are contract behavior. Route
explain’s mismatch remains a JSON error with exit 0 so it stays a probing
surface.

The table receives normalized evaluator facts. An explicit `amq env` repin is
represented as `PinAbsent`/`Unbound` because that path deliberately bypasses
the ambient pin check; an invalid pin remains `R09` unless the caller’s
validated ignore bypass is reached. `send` loads the pin before its guard, so
its `R04` replay uses a valid pin while malformed input is a preflight `R09`.

#### Scope boundary

The pure table remains side-effect-free: filesystem pin loading, CWD discovery,
identity authentication, `validatePinOverride`, send foreign-root usage checks,
route planning, doctor rendering, and command error formatting stay at their
own layers. Each caller feeds evaluated facts into the table and owns its
error construction, warning/JSON rendering, and process-exit behavior. The
table does not resolve paths, check capabilities, or perform delivery.


## Environment replacement

Every shell-mode `amq env` result replaces `AM_ROOT`, `AM_ME`, `AM_BASE_ROOT`,
and `AM_SESSION` as one context. Sessionless output pins the exact root and
emits an empty session. An ambient root that conflicts with an existing pin is
rejected unless a non-empty `--root` or `--session` explicitly repins it.
`amq env --session` routes from a valid pinned base before it checks project
configuration.

When `amq env`, `send`, `reply`, `drain`, `read`, or `monitor` acts as a
handle other than `AM_ME` in the root that `AM_ROOT` pins, it writes one line
to stderr that names both handles; stdout and the exit code do not change.
Nothing reads mail for the pinned handle in that command, so a seat that names
a remembered handle sees the mismatch at its first command.

Exported and persisted roots are absolute and clean. A root that the
discovery walk finds is a physical path (for example, macOS `/private/var`). An
explicit `--root`, `AM_ROOT`, `.amqrc` root, or `AMQ_GLOBAL_ROOT` keeps its
symlinks; pins compare tree identity, not path strings.

## Creation and backlog discovery

Create named sessions explicitly with `amq session create <name>`. `coop exec`
uses the declared default session, or `collab` when no default is declared.
The `.amqrc` of a launched team selects its session folder. `coop exec`, `coop
join` and `amq launch close` then use the base of that session, and `coop exec`
never makes a session below it. The selected root is the session folder of a team
when the queue above it has a team record of that name. It is also one when that
queue exists, the project declares the name as its default session, and the
folder holds no session of that name. Each other root is itself the base, also
one below `.agent-mail`, such as `.agent-mail/work`.

The missing-session bootstrap of `coop exec` is deprecated except for
zero-configuration `collab`; scripts must use `session create` or `init --root`.
Bare repositories cannot host implicit bootstrap, and `coop exec --no-init`
keeps the refusal.

An empty `drain` or `list --new` performs a shallow sibling-session scan and
prints exact inspection commands. `doctor --ops` reports the same state as
`sibling_backlog`. When the active session differs from the base queue,
`doctor --ops` can also report `base_backlog`; JSON output includes the target,
session, agent, pending count, and exact inspection command.

Git worktree diagnostics remain in `doctor --ops`, not the send path. Relative
and auto-detected roots belong to one worktree; deliberate sharing requires an
absolute `.amqrc` root or `AMQ_GLOBAL_ROOT`.

## Removal

`amq session remove <name>` archives a finished session from an unpinned
owner terminal. Every live or unverifiable seat refuses removal. A seat is
`never_started`, `exited`, or `unknown`; `unknown` needs the owner to repeat
`--confirm-exited <handles>` after inspecting the evidence. Dry-run writes
nothing and marks `need_confirmation`. Removal is not supported on native
Windows, because the seat checks need the tree identity of the session; run it
in WSL.

Removal withdraws local requests before the rename. Open dispatch work and
open sibling requests must be settled first, and session companions must be
stopped. The archive is `<base>/meta/session-archive/<name>/<UTC timestamp>`.
Removal then closes the team record of the session, declared or launched, and a
retry after a crash closes it without repeating completed withdrawals. The name
of the ended team stays reserved. `amq launch close` alone keeps a launched team
open, because its layout can be resumed.

The declaration of an ended team does not block its project. The next `amq team
new` there replaces `.amq/launch.json` and the `.amqrc` root that selects the
removed session, and the preview says so before the trust step. A declaration
without a closed team record of this project is never replaced. The refusal then
names another project root. When the team has a record in this project, the
refusal also names the commands that end it. When it has no record, or the record
belongs to another project, the refusal names the files that keep the project.
Without a record it names the end commands too, but only when the `.amqrc` of the
project selects that session. An `.amqrc` that also has other fields is kept, and
the refusal names the change that its root needs.

`amq session restore <name>` brings an archived session back from the same kind
of terminal. It restores the newest archive, or the one that
`--archive <UTC timestamp>` names. The archive moves back to `<base>/<name>` as
the same folder, so its mail, seats and saved conversations are there again. The
team record opens again, unless it was already closed when the session was
archived. No seat starts: the output names the next command, for a launched team
`amq launch --session <name> --resume-only` in its project. Requests that the
removal withdrew stay withdrawn, and the output counts them.

A restore refuses before it changes anything when a session of that name exists,
when the archive is older than the team record or on another filesystem, and,
for a launched team, when another open launched team holds the project or its
`.amq/launch.json` declares another team. It opens the record before it moves
the folder. A stop between the two leaves an open record without a folder, as a
stopped removal does: a second restore finishes the restore, and a removal
finishes the removal.

The result of a removal counts dead letters, armed follow-ups, user unread mail, and late
activity. A sender whose pinned root moved into the archive gets a typed
`DeliveredToArchiveError`, not a false delivery success.
