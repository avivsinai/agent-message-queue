# Co-op mode

Guide for **Messages**, **Seats**, and **Team work** in one AMQ session. Co-op
lets agents work in parallel and coordinate through AMQ. The initiator or
external orchestrator owns the task plan. See
[Architecture](docs/architecture.md#parts-and-bounded-contexts) for the product
parts and their boundaries.

## Swarm vs co-op

- **Co-op** is peer-to-peer messaging between agents in one AMQ session.
- **Swarm** bridges Claude Code Agent Teams task notifications into AMQ.
- **Two-host work** uses the signed `amq-bridge` companion. A same-machine
  co-op root is not a cross-host transport.

Swarm notifications do not provide direct external-to-teammate DMs. External
messages go to the team leader's AMQ inbox, and the leader forwards them through
the team mechanism.

## Co-op workflow

The [Getting started guide](README.md#getting-started) covers installation and
declared launch. To start a lead, builder and reviewer, follow
[Run a fleet](#run-a-fleet). With a configured `commands` launcher, run each
complete command it emits in its own terminal. The launcher returns 6 while
operator action is required. Managed launchers create their own panes or windows.

### Running co-op mode

When the `commands` backend is selected, paste every emitted command into its
own terminal exactly as printed. The command carries the session, launch nonce,
execution ticket, and provider command from `.amq/launch.json`; do not rebuild it
from an example.

Each agent runs under its handle from `.amq/launch.json`. To name an agent
apart from its harness, configure it with `amq setup --agents reviewer=claude`;
for a direct run, use `amq coop exec --me reviewer claude`.

Start both agents before sending a first message. A newly started wake can
baseline messages already waiting, leaving them unread without notifying. If a
message was sent first, run `amq drain --for-turn` in the target agent.

Disable wake when the environment has no usable terminal:

```sh
amq coop exec --no-wake claude
```

### Claude Code hooks

```sh
amq coop install-hooks
```

This adds four hooks to `$CLAUDE_CONFIG_DIR/settings.json` (default
`~/.claude/settings.json`):

- **SessionStart.** On startup, resume, `/clear`, and compaction it gives the
  agent a short preamble: its handle, session and peers, its unread count, the
  command that lists the requests it still owes an answer
  (`amq thread open --owed-by <handle>`), active standing orders for its role
  and session, any active claimed bead from the local Beads tracker
  (`bd --actor <handle> heartbeat <id>`), and whether a wake rings the
  terminal (so it must not run `monitor` or a polling loop).
- **Stop.** It blocks a stop once for unread mail it has not reported yet, so
  the agent drains before it ends its turn. Under a live wake it counts only
  mail that the wake will not ring for (see
  [Wake operations](docs/wake-operations.md)). After 5 blocks in one chain it
  allows the stop with a notice.
- **UserPromptSubmit.** It adds one line of context when unread mail waits,
  so the user's own submit tells the model. It prints nothing for the wake's
  own doorbell. Reinstall to add this entry to an earlier hook installation.
- **Wait** (on SessionStart and Stop). It is the doorbell of a session that no
  wake rings; see [Claude Code desktop app](#claude-code-desktop-app).

The owner's next standing-order action creates the cache after an upgrade or
deletion. Orders made before the upgrade appear after that action. Seats do
not scan the owner mailbox when the cache is missing.

`amq launch resume --all` starts seats through this same SessionStart path.
Every startup, resume, `/clear`, and compaction renders the current
session-scoped standing orders. Restore adds no `resume_input` carrier for
team rules.

The hooks run `amq` only in sessions that take part: sessions with `AM_ME`
set, which `amq coop exec` and `amq launch` do, and sessions bound with
`amq coop join`. A plain `claude` that did neither gets no preamble and no
Stop guard, and other Claude Code sessions start no `amq`. Running the command
again replaces the entries in place; `amq coop uninstall-hooks` removes them.
Project hook entries that run `scripts/claude-session-start.sh`,
`scripts/amq-stop-hook.sh` or `scripts/claude-amq-user-prompt-submit.py` name
scripts AMQ does not ship; the install command and `amq doctor` list such
entries so you can remove them. `amq doctor` reports a missing or old co-op
hook entry; reinstall to repair it.

### Claude Code desktop app

A session of the Claude Code desktop app is not started by `amq coop exec`,
so it has no `AM_ME` and no wake. In a project that is set up (`amq setup`,
or `amq coop init`, which asks no questions), it takes part in two steps.
The agent can run every command here through its shell tool, so no terminal
is needed:

```sh
amq coop install-hooks        # once per user and machine
amq coop join                 # once per session, inside the session
```

- **Identity is per chat.** `amq coop join` binds the session to one handle
  in `~/.amq/claude-sessions/`. After it, `amq` commands and the co-op hooks
  of that session use the handle with no `--me`. Two sessions in one project
  join with two handles. Under the desktop app the binding belongs to the
  chat, by the chat id that Claude Code keeps in its session record: it
  survives a resume, a compaction and `/clear`. In a Claude Code session with
  no host application it belongs to the Claude session id: it survives a
  resume and a compaction, and a session after `/clear` joins again.
  `amq coop leave` releases the handle.
  `join` must run through the session's own shell tool: it requires the
  session record that Claude Code keeps for the process it runs under. It
  refuses a handle that another running Claude session holds, a handle bound to
  a Codex thread (until that thread leaves), a handle with a running wake, and
  a session that has `AM_*` variables. It takes the handle of a Claude session
  that does not run, such as a chat with no process, and says so. That
  session's next `amq` command is refused with the reason, and it joins with
  `--me`.
- **Optional history adoption.** A live-bound Claude source also records
  source evidence at `<selected-root>/agents/<handle>/extensions/claude-adoption/`
  for an exact native conversation ID. After the source exits, a committed
  launch declaration can use that ID as `adopt_conversation` and take the normal
  launch path. Record proof before exit: the source registry entry can disappear
  then. A capture failure warns without undoing the identity binding; repair the
  provider metadata or transcript and join again before exit. See
  [Claude native source proof](docs/launch-api.md#claude-native-source-proof).
- **The handle has a default.** `amq coop join --me reviewer` names it.
  Without `--me`, a session that holds a handle keeps it. A session that
  holds none takes the name its user gave it in Claude Code
  (`/rename reviewer`), in lower case, when that is a handle, and otherwise
  `claude`. A name that Claude Code derived, a title that is a sentence, and
  the human's handle `user` are not used. `join` prints which one it took. When another running
  session holds that handle, the join is refused and the session names its
  own with `--me`.
- **The wait hook is the doorbell.** Claude Code keeps it in the background
  (`asyncRewake`). When mail arrives it prints the doorbell and the session
  starts a turn, also when the session is idle or not on screen. It rings
  once per message, and the Stop guard still reports that message once if it
  is unread at the next turn end, so a ring is an attempt, not proof that the
  agent read anything. `join` prints whether the hook will wake the session,
  or why not. While the hook waits, `amq who` shows the agent as
  `active (hook_live)`. In a Claude Code terminal with the hooks installed,
  `amq wake config --hook-doorbell=true` lets mail wake a fresh session
  while a draft stays in the editor. While a Claude permission request holds
  terminal input, an armed waiter can ring without typing, or the main Stop
  hook can ring at turn end. On an unheld seat, the wake types the doorbell
  for eligible unread mail that no waiter will ring and that no hook
  announced in the last two minutes.
- **Policy is the wake settings.** The wait hook obeys `hold_normal`,
  `hold_low` and `debounce` from `~/.amq/wake.settings` and the agent's
  `.wake.settings` (`amq wake config`; `--machine` changes the user's file),
  and applies a change while it waits. For a joined handle the command prints
  `wake: no running wake`; the wait hook still reads both files.
  The doorbell carries no sender or subject, so `preview_len` does not apply.
- **Permission is yours.** Add the rule `Bash(amq *)` to `permissions.allow`
  in `~/.claude/settings.json` so that a doorbell's `amq drain` does not stop
  at a permission dialog. AMQ does not write permission rules.

Limits:

- `amq coop join` and `amq coop leave` run on macOS and Linux. Native Windows
  refuses them.
- The wait hook has version-specific support and evidence; see
  [Claude wake seams](docs/remote-compat.md#claude-code-wake-seams). Print mode
  (`claude -p`) exits the hook immediately.
- A session has a doorbell only while its Claude Code process runs and the
  session has ended a turn after the join. Claude Code ends the hook after
  its timeout of 7 days, so a session with no turn for 7 days has no doorbell
  until its next turn.
- `/clear` in the desktop app ends the chat's Claude Code process, and the
  next prompt starts one. Mail that arrives in between waits unread; the new
  session reports it at its start and the wait hook rings for it. Handle
  persistence evidence is in
  [Claude identity compatibility](docs/remote-compat.md#claude-identity-compatibility).
- A chat that joined with amq 0.141.0 has no handle after an upgrade, because
  that release bound the Claude session id. Join again.
- The hook entries must be the ones the `amq` on the session's `PATH`
  installs. `join` reports entries of another binary or of an older release;
  run `amq coop install-hooks` again.

### Codex desktop app

A chat of the Codex desktop app is not started by `amq coop exec`, so it has
no `AM_ME`. Its shell tool sees `CODEX_THREAD_ID`, and the same commands bind
and release it:

```sh
amq coop install-hooks --harness codex   # once per user and machine
# approve "AMQ mail notice" and "AMQ mail check at stop" in Codex
# (Settings > Hooks, /hooks in the CLI)
amq coop join                            # once per chat, in a new chat
amq coop leave                           # release the handle
```

- **Identity is per chat.** `join` binds the thread to one handle in
  `~/.amq/codex-threads/`, by its thread id. After it, `amq` commands of that
  chat use the handle with no `--me`. The default handle is `codex`;
  `--me reviewer` names another. A thread that holds a handle keeps it.
- **A loaded thread holds its handle.** Codex holds
  `<CODEX_HOME>/thread-writer-locks/<thread>.lock` while a thread is loaded.
  `join` requires that lock for its own thread, refuses a handle whose holder
  still has it, and takes the handle of a thread that no longer has it, and
  says so. A handle bound to a Claude Code session is refused until that
  session leaves.
- **The wait hook is the doorbell.** `install-hooks --harness codex` writes
  an async hook on `SessionStart` and `Stop` to `$CODEX_HOME/hooks.json`.
  Codex runs it in the background for the thread. When mail is due under the
  wake settings (`hold_normal`, `hold_low`, `debounce`), it queues the
  doorbell to the thread with `codex queue` (the app's own binary, named by
  `CODEX_APP_RUNTIME_CLI_PATH` in the hook environment), which starts a turn
  in an idle chat; that turn's `Stop` arms the next waiter. The doorbell
  carries no sender or subject. A ring that fails shows a warning at the next
  turn and is rung again by the next waiter. While a waiter runs, `amq who`
  shows the agent as `active (hook_live)`. `join` prints whether the hook
  will wake the chat, or why not. Without it, run `amq drain --for-turn`
  between tasks. An attended seat does not receive this ring; the synchronous
  Stop hook instead shows new unread mail at a turn end.
- **The prompt hook tells the model at a submit.** The same install writes a
  `UserPromptSubmit` hook. When you submit a prompt in a joined chat and
  unread mail waits, it adds one line of context with the unread count. It
  prints nothing for the doorbell. Reinstall and approve it to add this entry
  to an earlier hook installation.
- **The attended-stop hook reports a turn end.** The same install writes a
  synchronous `Stop` hook. On a seat with `attended` on it shows new unread
  mail as a warning in the Codex window, without input, a block or another
  turn. It reports the same mail only once. On any other seat it prints
  nothing. Reinstall and approve it to add it to an earlier hook installation.

Limits of the Codex wait hook:

- Support starts at the release recorded in
  [Codex wake wait-hook support](docs/remote-compat.md#codex-wake-wait-hook-support).
- Codex runs a hook only after you approve it, and only in a chat opened
  after that. A changed entry (another `amq` path, a new release that changes
  the command) needs approval again.
- Codex ends the hook when it unloads the chat, so such a chat has no
  doorbell until its next turn. It also ends the hook after 7 days without a
  turn.

`join` refuses a shell that has both `CLAUDE_CODE_SESSION_ID` and
`CODEX_THREAD_ID`, since it cannot tell which session it runs in.

### Multiple pairs (isolated sessions)

Create each named session before launching it:

```sh
amq session create auth
amq launch --session auth

amq session create api
amq launch --session api
```

With an enrolled AMQ Remote machine-agent credential, launch and resume also
bind each live seat to its owner Buzz channel. Owner messages arrive through
`buzz`, and the seat answers with `amq reply --id <id>`. Without the
credential, launch makes no phone changes. `/amq-remote off` remains
authoritative. A launch-written binding records the proven live seat process
holder so end detection works, and session mirroring works after `mirror on`
(the mirror finds the record through the proven holder or the Pi bridge); run
`amq-remote attach --self` when launch reports `unavailable` or when the mirror
has no record for the session.

Each session has isolated inboxes and threads. Relative roots resolve separately
in separate Git worktrees. To share a mailbox intentionally, use the same
absolute `.amqrc` root or configure one absolute `AMQ_GLOBAL_ROOT`; remove or
replace a conflicting relative project `.amqrc` before relying on the global
root. Do not rely on a parent worktree's queue being discovered. Use
`amq doctor --ops` when a delivery receipt times out and the sessions may have
diverged.

Participating commands refuse a conflicting session pin. Prefer named routing.
Both commands run inside a seat; supply `--me <handle>` to run them from
outside one:

```sh
amq list --session auth --new
amq drain --session auth --include-body
```

Intentional raw-root access can use an explicit root. Add
`--ignore-session-pin` only when deliberately overriding a conflicting active
pin. See [session routing and safety](docs/session-routing.md).

### Low-level provisioning

`amq coop init` provisions a queue for scripts and direct flows. Direct
`coop exec` remains available for deliberate launches and scripts; it
is not a second project-onboarding flow. Without an eligible root, it can create
`.amqrc` and `.agent-mail` in the worktree after it asks; `-y` answers yes for a
caller with no terminal, and `--no-init` turns that into an error.

For a renamed harness, declare its executable basename in your [user harness
configuration](docs/configuration.md#renamed-harness-executables). On a direct
launch, `coop exec` prints which harness the alias selects. `amq who --json`
shows the observed harness and its original basename in `identity.user_alias`.

Provider arguments follow `--`. The command comes first:
`amq coop exec [options] <command> [-- <command-flags>]`. An exact
adapter-listed permission-bypass flag in committed `.amq/launch.json` is
admitted only through trust confirmation of the exact launch subject: an
interactive terminal answer or a `trust_exact_subject` Apply decision, both
from the owner's terminal outside an agent session. Any
change to the bypass set changes the trust digest and asks again. Resume and
seat replacement never confirm trust on their own. Unknown or suffixed bypass
forms fail the adapter grammar. Use the committed safe provider settings or
consult `amq coop exec --help` before using a bypass.

Seat naming of the Cursor CLI creates the chat first: `coop exec` runs
`create-chat` and starts the CLI with `--resume <id>`, so the name is set on
that chat. `--named=false`, or any chat-selecting argument of your own, starts
the CLI unchanged.

For scripts without `exec`:

```sh
amq coop init
amq_context="$(amq env --me claude)" && eval "$amq_context"
```

`amq env` replaces the complete shell context; repin with
`amq env --session <name>` or `amq env --root <path>`, or route messages
explicitly with `--session` or `--project` when the current pin is not the
intended queue.

## External orchestrators

External orchestrators use the same queue primitives (`amq send` and
`amq doctor --ops`). `AMQ_GLOBAL_ROOT` is a fallback for spawned agents
outside a project-local `.amqrc`; an active `AM_ROOT` or nearer `.amqrc` takes
precedence, so confirm the selected queue with `amq env --json` (or bind
`AM_ROOT` explicitly to target one specific queue):

```sh
export AMQ_GLOBAL_ROOT="$HOME/.agent-mail"
amq env --json
# With both handles registered in the selected queue (or pass --allow-self for self-delivery):
amq send --me orchestrator --to codex --subject "Task ready" --body "Review task-42"
amq doctor --ops
```

See the public launch contract for typed launch requests and placement values:
[docs/launch-api.md](docs/launch-api.md).

### Notify-hook fallback

`amq wake` may be unavailable on hardened Linux systems and is unavailable
natively on Windows. Use an explicit desktop notify hook when terminal input
injection is not available:

```toml
notify = ["python3", "/path/to/repo/scripts/codex-amq-notify.py"]
```

Codex runs it after each turn. It reads the mailbox named by `AM_ROOT` and
`AM_ME`, which `amq coop exec codex` sets, and does nothing without them. It
raises one desktop notification for a set of unread messages, and another
only when that set changes.

## Run a fleet

Start with three seats in one Git project. The lead assigns the work and names
who may merge. The builder returns a tested commit. A different seat reviews
that commit. Install `amq` and `amq-board` on your PATH first
([Install](INSTALL.md)).

### Start three seats

For a fresh project, run these commands once in the project directory:

```sh
amq coop init --root .agent-mail --agents lead,builder,reviewer,floor
amq session create factory
```

For a hands-on run, open three terminals in that directory and run one line in
each. These are ordinary shells with the AMQ identity of their seat. You
drain them explicitly at the handoffs below.

Use `--notify wake` when the recipient needs to act. Use `--notify passive`
for informational mail they can read on their next turn and `amq presence set`
for availability. A `--kind status` send or reply must carry an explicit
`--notify`; omitted, it is refused (exit 2). Upgrade live wake and hook
binaries before sending passive
mail. A handoff wakes the reviewer and sends the requester a passive update.
An agent reads its mail with `amq drain --for-turn` once in a turn that
already runs, also one a native message or a finished background task
started: urgent and other wake-eligible mail in full, passive mail as a
digest. Do not keep a turn open to read passive mail.

The cost of fleet mail is the turn a doorbell starts, not its text. Pick
`--priority` by what the receiver must do: `urgent` to act now (a blocker, a
red build on main, a stop), `normal` when a decision is needed before work
continues, and `low` for a completed result or informational copy (`--kind
status` defaults to `low`). Urgent mail bypasses these priority holds.

```sh
amq coop exec --session factory --me lead --no-wake sh
amq coop exec --session factory --me builder --no-wake sh
amq coop exec --session factory --me reviewer --no-wake sh
```

For coding agents, use the installed harness command in place of `sh` and
omit `--no-wake` for doorbell delivery. If a launcher already starts your
seats, declare the three handles there and follow [Running co-op mode](#running-co-op-mode).
In each seat, run `amq env --json` and check `me` and `session_name`, then
run `amq drain --for-turn` once.

### Work items

For a queue configured in a Git repository, run dispatch commands from any
worktree of that repository. Dispatch refuses a different repository before
it changes the assignment, tracker card, or pull request.

`amq dispatch plan` shows what limits the project now and the next step of each
free seat, with the reason. `--why <item>` says who takes one item and why the
other seats do not. It is advice: it claims and sends nothing. The background
sync `amq-board sync --watch` writes the plan.

The plan names a release when merged changes still wait for publication.
When the history shows Release Please, the plan counts merged pull requests
whose title starts with `feat`, `fix`, `perf`, `deps` or `revert`, marks a
breaking change with `!`, or has no recognized conventional type.
It counts a release as running from the merge of its Release Please pull
request to publication. It cannot see a workflow run before that merge.
Missing or stale GitHub evidence leaves the release status unknown.

The plan asks the lead to check a build, review or repair that takes longer
than the 95th percentile for its size and stage. With fewer than 20 measured
durations it uses three times their mean. The threshold is at least one hour.
Without measurements it makes no such request. The current worker keeps
the task. Only one seat with the declared role `release` or `lead` can
receive the corresponding move.
Otherwise the reminder appears on a project line. A separate line lists
ready work that has waited more than 72 hours without a recorded start.

Set `dispatch.lead` in the project's `.amqrc` and label ready Beads items `fleet` so idle builders can claim them with `amq dispatch next` and notify the lead. Epics are not offered.

An active build or rejected repair holds its worker. A current exact-head review request hands the work over and frees the worker even if a non-verdict response closes the review thread; a repair verdict makes it held again. `next` admits fewer than two open, non-parked builds per seat, and refuses a third with exit 6 until one merges or is parked. For a wait on the owner, an outside person, or a named outside event, the holder or requester records `amq dispatch park <id> --reason "..."` on the work thread; `amq dispatch park <id> --resume` ends the interval. Parked work consumes no build admission. Review waiting needs no park command.
A seat can take another task when its only Beads items in progress are epics
or tasks with open blockers. If Beads cannot confirm a blocker, the task
counts. A refusal lists the tasks that count, then the excluded items and
their reasons.

The requester runs `amq dispatch assign <item> --to <builder> --body @brief.md`.
The assignment opens a local `work/<key>` thread. The tracker card follows the
thread when a tracker is configured. The builder works in its own worktree
and hands the head commit to an independent reviewer. Repeating `assign` for
the same builder while the assignment is open returns its opener ID. After
completion, use `assign --reopen` to start a new assignment.

On a paired-host queue, `--to <host>/<agent>` queues the assignment for bridge
exchange without creating a local unread obligation for the remote seat. The
result and JSON `routed` field report routing, not a delivery receipt. Supply
`--follow-up` or `--news-within`; the sender retains that clock because no
remote silence detector exists. Retry uses the original opener and repairs
only missing completion or news clocks. An uncertain failure prints the exact
`amq trace` and `amq-bridge status` inspection commands to run before retry.
The original requester or `user` runs `dispatch finish`; the remote assignee
cannot finish its own item. Remote assignments do not support `dispatch move`
or `dispatch land`: merge through the reviewed PR flow, then run finish.

To reassign the item, the original requester or `user` runs
`amq dispatch move <item> --to <new-builder> --reason "<reason>"`. To replace
a request already on the bus, use `amq thread settle --thread <old-thread>
--superseded-by <new-request-id> --reason "<reason>"` after the same requester
has sent the newer request in this queue. Add `--dry-run` to preview the change.

The reviewer records GO on the exact head. When the fleet names a merge seat,
the reviewer sends that seat its GO with the exact head and only the merge
seat runs `amq dispatch land <item> --pr <number> --head <full-commit>`; when
no merge seat is named, a reviewer with merge authority runs it. A builder
never merges its own PR. The command checks the PR association, review and
required checks, merges, and attempts to sync the shared checkout. If the
merge reply is lost, repeat the same land command. It checks the PR and
reviewed head before it resumes sync and finish. If sync fails, the command
reports the reason in `landing.sync_error` and still runs finish. For an already merged PR, a seat other than the assignee can run
`amq dispatch finish <item> --pr <number>`. For a seat other than the requester
or `user`, both commands require the card's `external_ref` to name the PR
(`gh-<number>`) or the PR body to contain a `Bead: <item>` trailer. The requester
or `user` can supply the PR number when neither link exists.
When several PRs name the item, pass the merged PR number to finish. For example,
pass the repair PR number when both the original and its repair name the item.
The requester or `user` can also finish with `--disposition done --reason "<reason>"`
without looking up a PR.
Both land and a successful merged-PR finish record delivery at the verified
merge time for the assignee who built the item. They record review only when
an AMQ GO for the exact merged head passes the land evidence check; finish
still records delivery without one. Repeating either command completes missing
events for that merge commit without duplicating them. A disposition records
no delivery, and event-write failures do not fail completion.
After an owner move, the original requester keeps finish authority for the
moved assignment. When that requester finishes it, the owner receives a
notice on the item thread. If the result says `bus_closed: false`, the
requester or `user` runs finish to close the request.
Use `--expect <opener-id>` on scripted move and finish commands. The board
includes the ID automatically. A stale command that cannot replay its own
result exits with code 6 and identifies the current opener.
Once the work is merged, declined, or closed, the seat that created the
worktree removes it when it is clean.

At SessionStart and on `amq drain --for-turn`, the seat sees up to five owed
requests from the default 14-day window, even when no new mail arrives. Each
line gives the request age and, if a deadline applies, how long until news or
a reply is due, or how long it is overdue.

### Tracker schema upgrade

A new `bd` release can require a newer database schema. Before upgrading any
seat, compare the installed `bd version` with the migration plan from
`bd migrate --dry-run` (or `bd migrate --inspect`). Do not run
`bd migrate schema` as a probe: that subcommand applies pending migrations.

When the plan needs a schema upgrade, keep every other seat on its current
`bd`. Name exactly one seat to back up the tracker, run `bd migrate schema`,
verify reads, and run `bd dolt push`. After the push lands, every other seat
runs `bd dolt pull` before upgrading its binary. Other seats never migrate
their own clones. AMQ never runs a migration. If the floor reports a schema
version mismatch, follow this procedure rather than retrying reads.

### Brief the builder and check the floor

**Lead.** Write the outcome, permitted files and worktree, expected completion
time, and proof to return in `brief.md`. Dispatch one assignment with a
completion clock:

```sh
amq send --to builder --kind todo --follow-up 30m \
  --subject "Build the requested change" --body @brief.md
```

Each assignment keeps its own `--follow-up` timer for completion; closing the
assignment ends it. Reserve `--news-within` for an uncertain handoff where
early contact is genuinely worth a lead turn, not for routine assignments. A
routed request whose recipient is outside the thread view has no obligation or
overdue board card in that view, but its sender still gets the notice.

**Builder.** Run `amq drain --for-turn` and copy the assignment's `ID` into
the shell variable `brief_id`. Do not send an acknowledgement or a "started"
reply: silence acknowledges receipt, and a pure acknowledgement costs the lead
a turn. Send mail mid-task only for a real blocker, a question that needs a
ruling, or a missed ETA (`--notify passive` when the lead does not need to act
now). Once the work passes its checks, put the answer, commit ID, observed
result, any limit, and the next actor in `result.md` and send one low-priority
closing reply:

```sh
amq reply --id "$brief_id" --kind status --priority low --labels done \
  --notify wake --body @result.md
```

The closing reply cancels any armed timer. The drain's `Close with:` line
gives the command for that request kind.

When the brief names the reviewer, the builder hands the candidate off in
one command instead of the closing reply:

```sh
amq handoff --id "$brief_id" --to reviewer --commit "$(git rev-parse HEAD)" \
  --follow-up 30m --body @review.md
```

The reviewer gets a review request for that commit. The lead gets a status
labelled `handed-off` that names the reviewer, the commit and the review
request, and the assignment stays open. The reviewer answers the builder, and
the builder sends the closing reply when the reviewed candidate is ready. If a
leg fails, run the same command again: a leg already sent is not sent again.
An assignment that asks only "send this for review" gets an ordinary closing
reply instead. How the reviewer works is covered by the lead skill's
[How a review works](skills/amq-lead/SKILL.md#how-a-review-works) section.

**Lead.** Drain the result. Run `amq-board sync --init` once to initialize
this project's board. At each later check:

```sh
amq-board sync
amq-board
amq-board check
amq thread open
```

An operator's schedule can notify `lead` about each new incident. The
`floor` mailbox is the dedicated sender for these notices; it is never a
working seat. Initialize once, then check on each board change:

```sh
amq-board sync
amq-board check --notify lead --as floor
```

Listed recipients see each incident with its original observer text, except
`ready_not_started`, which first notifies an eligible idle seat directly and
escalates to the listed recipients after `ready_grace` (or immediately if seat
delivery fails); duplicate handles are refused, and handles resolve before the
first send.
Stale data sends `board_stale` while retaining earlier sends. A send–record
crash can repeat a notice on retry. An unread notice itself affects later
seat activity observations. Plain check's text, JSON and exits are unchanged.

Read the board's source ages and coverage. Exit 6 from `amq-board check`
means there are problems to investigate, 0 means none were detected, and
1 means the snapshot could not answer. `amq thread open` lists obligations
in this seat's current root and age window.

### Review, merge and measure

**Lead.** Put the exact base and proposed head, checkout location, expected
user-visible result and checks in `review.md`:

```sh
amq send --to reviewer --kind review_request --follow-up 30m \
  --subject "Review the proposed head" --body @review.md
```

**Reviewer.** Run `amq drain --for-turn` and set `review_id` to the review
request's ID. Inspect that revision and run the requested checks. Record the
reviewed head, verdict, findings and checks in `verdict.md`:

```sh
amq reply --id "$review_id" --kind review_response --body @verdict.md
```

**Lead.** Drain the verdict. Send findings to the builder and request another
review if the head changes. How each finding is framed, how the next round
reviews and how a decision record covers acting against the owner's words are
covered by the lead skill's
[Review and done](skills/amq-lead/SKILL.md#review-and-done). The
authorized merger compares the current head with the reviewed head, confirms
required checks and approvals on that revision, then merges through the
project's normal process. Record the resulting revision and observed outcome.

At the end of a reporting period, run `amq-board sync` and
`amq-board retro --since 7d`. Read time to first reply, time to closure
and the count still open alongside history coverage. Give any follow-up
improvement an owner. For a decision or a reversible ruling, follow
[Ask the owner without stopping](skills/amq-cli/SKILL.md#ask-the-owner-without-stopping).
When the session is connected with `/amq-remote`, the owner can answer in the
request's Buzz thread while the agent continues working.

### Tell the owner on another channel

A request addressed to `user` goes to that queue root's `user` mailbox. The
board lists open requests from the past 14 days under **Needs you**. When
the sender's mailbox is connected with `/amq-remote`, its Buzz channel also
shows the request.

For a desktop notification or chat webhook, set `queue_root` to the absolute
path of that root. Run one wake for `user` with a local program you trust.
See the [wake command's trust boundary](docs/cli.md#amq-wake).

```sh
amq wake --root "$queue_root" --me user --inject-via /path/to/notify-owner \
  --inject-arg "$queue_root" --retry-until injected
```

The program receives just two arguments, the queue root and the doorbell
text. To get the open requests, it runs
`amq thread open --root "$1" --me user --owed-by user --json`. After sending
its notice, it prints `AMQ_INJECT_PROGRESS=accepted` to stderr and exits 0.
The wake then stops ringing for that group of mail. It drains nothing, so
the request stays open until someone answers or closes it.

## CLI commands

The concise command, flag, message-kind, and priority reference is
[docs/cli.md](docs/cli.md). The examples below cover the co-op loop.

### Send and receive

```sh
amq send --to codex --subject "Review: parser" --kind review_request --body "..."
amq drain --include-body
amq list --new
amq reply --id "<message-id>" --kind review_response --body "LGTM with comments"
```

`list` peeks without consuming. `drain` moves messages to `cur` and emits
receipts. Use `send --wait-for drained` when delivery consumption proof matters.
Replace `<message-id>` with the ID returned by `list` or `drain`. When a live
wake is already running, drain after its notification rather than blocking in a
second consumer.

Use `--follow-up 30m` on a send or reply to arm a reminder clock. The
[`--follow-up` semantics](skills/amq-cli/references/message-format.md#follow-up-and-news-clocks)
live under the message format reference, including when the clock cancels and
who watches it. `--reminder-notify passive` makes the notice an advisory one
that never starts a turn; the default `wake` suits a deadline that needs the
sender to act.

Use `monitor --peek` only when no live wake is delivering notifications:

```sh
amq monitor --peek --timeout 60s
```

## Remote endpoint

A remote endpoint is optional and does not replace co-op messaging. The
[amq-remote companion](cmd/amq-remote/README.md) attaches to a running harness
session; its manifest, commands, flags, and exit codes are in that README.

## Wake command (optional)

Co-op works without wake. Before replacing or repairing one, inspect it:

```sh
amq wake check --me codex --json
```

Read [Wake operations](docs/wake-operations.md) before any wake mutation.

For zero synthetic terminal input, choose one of these alternatives:

```sh
# Alternative A: start a notify-only wake yourself.
amq wake --me claude --inject-mode none --bell &

# Alternative B: let coop exec start and check its managed wake.
amq coop exec --require-wake --wake-inject-mode none claude
```

`none` never writes terminal input. Doorbell behavior, attended seats, the
macOS input guard, and the opt-in dialog guards live in
[Doorbell delivery](docs/wake/delivery.md#plain-doorbell-and-the-opt-in-dialog-guard).
`amq coop exec` prints which dialog guard a seat uses; choose `none` when no
synthetic input is permitted.

A revision-10 pi bridge steers only the wake's urgent mail at pi's next tool
boundary; it never interrupts a running command or grants task authority.
See [pi bridge protocol](docs/pi-bridge-protocol.md#bridge-revision-10-urgent-wake-steering).

COOP does not duplicate harness-version limits or command flags. The
[compatibility manifest](docs/remote-compat.md) states the tested seams;
the generated [CLI reference](docs/cli.md) and
[wake settings](docs/configuration.md#hot-reload) own the commands and configuration.

### Supervisor recipes

See [Wake settings: supervisor recipes](docs/wake/settings.md#supervisor-recipes).

## Message format and spec workflow

The message body and header schema are documented in
[skills/amq-cli/references/message-format.md](skills/amq-cli/references/message-format.md).
When `--priority` is omitted, `--kind status` defaults to `low`; other kinds
default to `normal`. For a status, ask: "Will the receiver do something now
because of this?" Choose `--notify wake` for yes and `--notify passive` for
no, or do not send. An omitted intent retains wake delivery for compatibility
but prints this question and the choice warning on stderr, including for a
status inferred by `reply`; a later release refuses it.
The `amq-spec` skill owns the collaborative specification workflow:
Research -> Discuss -> Draft -> Review -> Present -> Execute. Use ordinary AMQ
messages and preserve the `spec/<topic>` thread.

## Troubleshooting

Inspect routing, unread messages, and wake state before changing anything;
each command runs inside a seat. Outside one, pass `--me <handle>` (and
`--root <path>` for commands that need a root):

```sh
amq doctor --ops
amq list --new --json
amq wake check --json
```

Follow [wake operations](docs/wake-operations.md) for recovery.
