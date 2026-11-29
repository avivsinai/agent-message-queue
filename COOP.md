# Co-op mode

Co-op mode lets agents work in parallel and coordinate through AMQ. AMQ is the
messaging layer; the initiator or external orchestrator owns the task plan.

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
  agent a short preamble: its handle, session and peers, its unread count, and
  whether a wake rings the terminal (so it must not run `watch`, `monitor`, or
  a polling loop).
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

The hooks run `amq` only in sessions that take part: sessions with `AM_ME`
set, which `amq coop exec` and `amq launch` do, and sessions bound with
`amq coop join`. A plain `claude` that did neither gets no preamble and no
Stop guard, and other Claude Code sessions start no `amq`. Running the command
again replaces the entries in place; `amq coop uninstall-hooks` removes them.
Project hook entries that run `scripts/claude-session-start.sh`,
`scripts/amq-stop-hook.sh` or `scripts/claude-amq-user-prompt-submit.py` name
scripts AMQ does not ship; the install command and `amq doctor` list such
entries so you can remove them.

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
  refuses a handle that another running Claude session holds or that has a
  running wake, and a session that has `AM_*` variables. It takes the handle
  of a session that does not run, such as a chat with no process, and says
  so. That session's next `amq` command is refused with the reason, and it
  joins with `--me`.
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
- The wait hook runs in desktop-app sessions on Claude Code 2.1.321 and
  later, and in opted-in terminal sessions on 2.1.330 and later. Live proof
  covers macOS. Print mode (`claude -p`) exits the hook immediately.
- A session has a doorbell only while its Claude Code process runs and the
  session has ended a turn after the join. Claude Code ends the hook after
  its timeout of 7 days, so a session with no turn for 7 days has no doorbell
  until its next turn.
- `/clear` in the desktop app ends the chat's Claude Code process, and the
  next prompt starts one. Mail that arrives in between waits unread; the new
  session reports it at its start and the wait hook rings for it. The chat
  keeping its handle across `/clear` is proven with the desktop app's Claude
  Code 2.1.321 run outside the app; inside the app only the chat id staying
  the same was measured.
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
# approve the AMQ_COOP_HOOK and AMQ_COOP_STOP_HOOK entries in Codex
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

- It needs Codex 0.148 or newer; an older Codex skips an async hook with a
  warning.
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

Each session has isolated inboxes and threads. Relative roots resolve separately
in separate Git worktrees. To share a mailbox intentionally, use the same
absolute `.amqrc` root or configure one absolute `AMQ_GLOBAL_ROOT`; remove or
replace a conflicting relative project `.amqrc` before relying on the global
root. Do not rely on a parent worktree's queue being discovered. Use
`amq doctor --ops` when a delivery receipt times out and the sessions may have
diverged.

Participating commands refuse a conflicting session pin. Prefer named routing:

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

Provider arguments follow `--`. Permission-bypass arguments are operator-only
and are rejected from committed `.amq/launch.json`; use the committed safe
provider settings or consult `amq coop exec --help` before using a bypass.

Seat naming of the Cursor CLI creates the chat first: `coop exec` runs
`create-chat` and starts the CLI with `--resume <id>`, so the name is set on
that chat. `--named=false`, or any chat-selecting argument of your own, starts
the CLI unchanged.

For scripts without `exec`:

```sh
amq coop init
amq_context="$(amq env --me claude)" && eval "$amq_context"
```

`amq env` replaces the complete shell context. Route explicitly with
`--session` or `--project` when the current pin is not the intended queue.

## External orchestrators

Integrations use the same queue primitives. If an orchestrator needs a global
root for spawned agents:

```sh
export AMQ_GLOBAL_ROOT="$HOME/.agent-mail"
amq integration symphony init --me codex
amq integration kanban bridge --me codex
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
amq coop init --root .agent-mail --agents lead,builder,reviewer
amq session create factory
```

For a hands-on run, open three terminals in that directory and run one line in
each. These are ordinary shells with the AMQ identity of their seat. You
drain them explicitly at the handoffs below.

Use `--notify wake` when the recipient needs to act. Use `--notify passive`
for informational mail they can read on their next turn and `amq presence set`
for availability. Upgrade live wake and hook binaries before sending passive
mail. A handoff wakes the reviewer and sends the requester a passive update.
An agent reads its mail with `amq drain --for-turn` once in a turn that
already runs, also one a native message or a finished background task
started: urgent and other wake-eligible mail in full, passive mail as a
digest. Do not keep a turn open to read passive mail.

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

### Brief the builder and check the floor

**Lead.** Write the outcome, permitted files and worktree, expected completion
time, and proof to return in `brief.md`. Dispatch one assignment:

```sh
amq send --to builder --kind todo --news-within 10m --follow-up 30m \
  --subject "Build the requested change" --body @brief.md
```

`--news-within` gives one notice unless the builder sends the lead a message
after the assignment. Any message counts, also a report on other work: the
clock asks whether the builder is heard from.
Each assignment keeps its own `--follow-up` timer for completion. When the lead closes an assignment, both timers end. A routed
request whose recipient is outside the thread view has no obligation or
overdue board card in that view, but its sender still gets the notice.

**Builder.** Run `amq drain --for-turn` and copy the assignment's `ID`
into the shell variable `brief_id`. Acknowledge with an ETA. Once the work
passes its checks, put the commit ID and observed result in `result.md` and
send the closing reply.

```sh
amq reply --id "$brief_id" --kind status --body "Started. ETA 15 minutes."
# After the build and its checks:
amq reply --id "$brief_id" --kind status --labels done --body @result.md
```

A progress reply keeps the completion timer armed and ends the news clock. The
closing reply cancels both. The drain's `Close with:` line gives the command
for that request kind.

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
reply instead.

**Lead.** Drain the result. Run `amq-board sync --init` once to initialize
this project's board. At each later check:

```sh
amq-board sync
amq-board
amq-board check
amq thread open
```

An operator's schedule can notify both `lead` and `alt` about each new
incident. The dedicated `floor` mailbox must be in the live board session;
never use a working seat as the sender:

```sh
amq-board sync && amq-board check --notify lead,alt --as floor
```

Both listed recipients see every incident with its original observer text;
there is no rotation. Same handles are refused and all handles resolve before
the first send. A failed pair retries after the other sends, and stale data
sends `board_stale` while retaining earlier pairs. A send–record crash can
repeat one notice on retry. An unread notice itself affects later seat
activity observations. Plain check's text, JSON and exits are unchanged.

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
review if the head changes. Each finding names its origin (new, there before
the change, or brought in by a fix) and the size of its remedy; a remedy
larger than the change it protects is a design question, not a finding. The
next round reviews only the fix diff and attacks what the fix changed; after
two rounds of fixes, a third round never starts — the lead decides between
shipping with a named known limit, a smaller scope, or a decision record or
question by the door rule. When the lead will act against the owner's words,
it writes the decision record first, then acts. The authorized merger
compares the current head with the reviewed head, confirms required checks
and approvals on that revision, then merges through the project's normal
process. Record the resulting revision and observed outcome.

At the end of a reporting period, run `amq-board sync` and
`amq-board retro --since 14d`. Read time to first reply, time to closure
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

Use `--follow-up 30m` on a send or reply to get one notice in the sender's
inbox when the time passes. A follow-up needs one recipient. For a todo,
question or review request, the reply that closes it cancels the timer. A
progress reply leaves it armed. For any other message, any reply from the
recipient cancels it. A live wake, the wait hook, or the next `drain`,
`read` or `monitor` checks the timer. The recipient sees the due time in
drain output as `Reply by:`. `--reminder-notify passive` makes the notice an
advisory one that never starts a turn; the default `wake` suits a deadline
that needs the sender to act.

Use `watch` only when no live wake is delivering notifications:

```sh
amq watch --timeout 60s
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

`none` never writes terminal input. The default wake rings a plain doorbell:
text and Enter, with no holds, hooks, or screen reading, on every harness and
terminal, so it can activate a permission or approval dialog; input deferral
reduces collisions but cannot detect an idle dialog. The dialog guard is
opt-in per harness, and `amq coop exec` prints `dialog guard: plain` or
`dialog guard: proper (<harness>)`; see
[Plain doorbell and the opt-in dialog guard](docs/wake-operations.md#plain-doorbell-and-the-opt-in-dialog-guard).
For Claude Code, `amq wake install-dialog-hook` holds the doorbell while
AskUserQuestion, ExitPlanMode, or a permission dialog is open; see
[Dialog guard](docs/wake-operations.md#dialog-guard-claude-code) for the
dialogs it cannot see. Use `none` when zero synthetic input is required.
Removing Enter or sanitizing payload text does not prevent single-key approval
shortcuts. With the input guard on (`amq wake config --input-guard=true`; it
is off by default), every owner-bound raw or paste seat on macOS remembers
the read time after the wake's own write: no subsequent read type at once; later
input shows a notice until the configured stale interval (default 30
seconds, zero to keep holding). The full doorbell, never a bare Enter, is the
reminder after later input. Before the wake's first own write, quiet input
deferral decides. Claude Code's and Cursor CLI's submit hooks add proof that the editor was
emptied. [Input guard](docs/wake-operations.md#input-guard-macos). Urgent
interrupts bypass input deferral; when input remains active through
`--input-max-hold`, wake emits an out-of-band notice instead of injecting.
Unavailable input sampling remains best-effort. On an attended seat
(`amq wake config --attended=true`; it is off by default) the wake never
writes to the terminal's input, whatever transport it would otherwise use:
the person reads the notice, and the model learns of the mail at the
person's next prompt. The input guard is not needed there, because nothing
is typed into the terminal anyway. `attended` needs a wake of this release
or newer: upgrade and restart every wake, then confirm with
`amq wake check --json`.

agy runs no hooks with Google Cloud sign-in, so by default it gets the plain
doorbell: a doorbell can answer its permission prompt, and doorbells typed
during a turn can use up the attempt budget. When you set
`AGY_CLI_OSC7501=on`, `amq coop exec agy` runs agy on a pseudo-terminal,
stays as its terminal, asks for brief status messages
(`AGY_CLI_OSC7501_MESSAGES=brief` unless set), and holds the doorbell while
agy reports a permission or sign-in prompt or a running turn. The doorbell
rings once, within 2 seconds after agy reports the turn done or idle.

For Cursor, `amq wake install-dialog-hook --harness cursor` holds the
doorbell from each tool call of an `amq coop exec cursor-agent` seat to the
end of that turn, so a doorbell never answers "Run this command?" (Enter
selects "Run (once)"). Cursor reads hooks only when a session starts, and it
runs no hook for prompts it shows before any tool call: ask-question, mode
switch, web search, and image approval. A doorbell can answer those; see
[Dialog guard](docs/wake-operations.md#dialog-guard-cursor-approvals). Grok
has no hook for its approval prompt, so `amq coop exec grok` keeps the full
doorbell, and a doorbell that arrives while Grok asks for approval can answer
it. That is a known limit.

### Supervisor recipes

AMQ remains daemon-free. Let the operating system supervise the CLI process.
Keep notification and consumption separate: `wake` notifies; `monitor` drains
and emits receipts.

For systemd, use separate services and an absolute root:

```ini
[Service]
Environment=AM_ROOT=/absolute/path/to/shared/.agent-mail/collab
ExecStart=/usr/local/bin/amq wake --me claude --inject-mode none --bell
Restart=always
RestartSec=2
```

The consumer uses the same environment with:

```ini
ExecStart=/usr/local/bin/amq monitor --me claude --timeout 0 --include-body --json
```

For launchd, put equivalent absolute arguments in `ProgramArguments`, enable
`KeepAlive`, and use separate plists for `wake` and `monitor`:

```xml
<key>ProgramArguments</key>
<array>
  <string>/usr/local/bin/amq</string>
  <string>wake</string>
  <string>--root</string><string>/absolute/path/to/shared/.agent-mail/collab</string>
  <string>--me</string><string>claude</string>
  <string>--inject-mode</string><string>none</string>
</array>
<key>KeepAlive</key><true/>
<key>ThrottleInterval</key><integer>2</integer>
```

For the consumer plist, replace the command arguments after the executable with
`monitor --root <absolute-root> --me claude --timeout 0 --include-body --json`.
Route output to supervisor-managed logs and secure the unit for the mailbox
owner.

On macOS, `amq-keepalive` reattaches wake delivery to registered Ghostty or cmux
targets through a user LaunchAgent. It does not parse mailbox or wake state;
the core `amq` CLI owns those operations. See
[docs/amq-keepalive.md](docs/amq-keepalive.md).

```sh
go build ./cmd/amq-keepalive
./amq-keepalive attach --adapter ghostty --me claude
./amq-keepalive install-launchd
./amq-keepalive doctor
```

Platform limits for `coop exec`, `wake`, and terminal supervision are in the
[platform capability matrix](INSTALL.md#platform-capability-matrix).

## Message format and spec workflow

The message body and header schema are documented in
[skills/amq-cli/references/message-format.md](skills/amq-cli/references/message-format.md).
When `--priority` is omitted, `--kind status` defaults to `low`; other kinds
default to `normal`.
The `amq-spec` skill owns the collaborative specification workflow:
Research -> Discuss -> Draft -> Review -> Present -> Execute. Use ordinary AMQ
messages and preserve the `spec/<topic>` thread.

## Troubleshooting

Inspect routing, unread messages, and wake state before changing anything:

```sh
amq doctor --ops
amq list --new --json
amq wake check --json
```

Follow [wake operations](docs/wake-operations.md) for recovery.
