# Claude Code

Guide for `amq-remote`. Return to the [companion start page](../../cmd/amq-remote/README.md).

## Claude Code

Submit writes one frame to the target session's cross-session socket. The
socket answers nothing, so progress comes from the session's transcript:
the entry that delivers the frame is `submitted`, the next assistant entry
in that turn is admitted, and a Stop event ends the run with the turn's final
text as the result: the text Claude Code gives the hook, or, from an older
Claude Code without it, the last assistant text in the transcript. The Stop
event needs the hook:

```text
amq-remote claude install-stop-hook     # adds a Stop hook to ~/.claude/settings.json
amq-remote claude uninstall-stop-hook   # removes only that hook
```

Without the hook a request is admitted but never completes. Install edits
`~/.claude/settings.json` (`$CLAUDE_CONFIG_DIR/settings.json` when that is
set; the same applies to every settings path below) in place and keeps every
other byte. Every AMQ writer of a settings or hooks file (these installers,
`doctor --fix`, the wake dialog guard, the keepalive SessionStart hook and
the machine agent) takes one lock per file under `~/.amq/locks/` and reads
the file again before it replaces it; when another program changed it in
between, the edit is applied again to what that program wrote. A command
waits at most 10 seconds for the lock and then names the lock file; the
machine agent waits at most 50 ms and checks a busy file again on its next
tick. Uninstall
removes only the AMQ hook and leaves any empty `Stop` or `hooks` container
behind. The hook command itself always exits 0, so a broken bridge never
blocks Claude Code. After an endpoint restart, a request that was in flight
reads `uncertain`.

When the API refuses a turn of a link task (a usage limit, for example), the
task stays `running` while Claude Code can still continue that turn itself.
A command typed at the prompt, such as `/rate-limit-options`, does not end
it. When Claude Code continues the turn, the task completes with that
answer. When a person's prompt or another delivery starts a new turn first,
the task ends `failed` with code `native_error` and the reason "the turn
ended in an API error and the session moved on", and the session takes link
tasks again.

### Session grants and the prompt hook

A Claude Code session shows its permission mode only in a hook's input, at
a prompt. AMQ's prompt hook reads it there:

```text
amq-remote claude install-prompt-hook     # adds a UserPromptSubmit hook to ~/.claude/settings.json
amq-remote claude uninstall-prompt-hook   # removes only that hook
amq-remote claude prompt-hook             # the receiver the installed hook runs
```

The hook runs at each prompt of each Claude Code session on the machine,
but its command starts `amq-remote` only when an attachment or a binding
exists, as the Stop hook's command does. The receiver decides nothing: it
reports the session id and the `permission_mode` of its input, and the
stub's id when the prompt is a granted task's stub, to each endpoint that
serves the session. When an endpoint gives the stub's task text, the
receiver prints it as the prompt's added context, after one line that
names the request and the text's SHA-256; for any other prompt it prints
nothing. Its timeout is 10 seconds, and it always exits 0. A receiver
that cannot finish, for example on a filesystem that does not answer,
delays that one prompt by at most those 10 seconds; the prompt then goes
on with no added context, and a granted task whose text was not given
ends `rejected` at its deadline.

With the hook installed, a session takes a link session grant while the
latest prompt the hook reported is in a mode that asks, or refuses, before
an action that is not allowed in advance (`default`, `acceptEdits` or
`dontAsk`): a granted task from the linked server runs in that session with
no signature per task. The endpoint keeps that report in memory only, so
after an endpoint restart the session takes no grant until its next prompt.
The mode of the prompt that the task's stub raises decides again: in
another mode the task ends `rejected` (`grant_needs_signature: <mode>`).
A session whose working directory holds, or is inside, the endpoint's state
directory, the AMQ home or `~/.claude/sessions` takes no grant
(`state_in_workspace`): a granted task for it, before the send or at the
prompt its stub raises, is refused with
`grant_unsupported: state_in_workspace: ...`. A session in a turn answers
`busy`. A granted
task's text is at most 8192 bytes. A session in `plan`, `auto` or
`bypassPermissions`, and every
session on a machine without the hook, takes no grant: each link task needs
a signature, as it does with no grant. Nothing changes for a signed task.

The hook is the owner's own choice. `install-prompt-hook` records the
owner's opt-in for that settings file; no other hook's opt-in installs it.
`doctor --fix` puts it back only in a file where the owner installed it,
and never after `uninstall-prompt-hook`; the machine agent posts about it
only for such a file.

### agy owner-input plugin

```text
amq-remote agy install-prompt-hook     # installs ~/.gemini/config/plugins/amq-owner
amq-remote agy uninstall-prompt-hook   # removes only that AMQ plugin
amq-remote agy prompt-hook             # the receiver the plugin runs
```

Capture supports macOS only; installation and `amq instruction configure
--enable` refuse other platforms. The agy service controls plugin-loading
flags, so some accounts do not load this plugin. Do not set those service flags
yourself. The explicit command writes the Agent Plugins 1.1.0 manifest and `hooks.json`
under `~/.gemini/config/plugins/amq-owner` in agy's configuration folder.
The portable `UserPromptSubmit` handler runs `./amq-owner-hook` from the
plugin root. The wrapper requires POSIX `/bin/sh` and executes the stable
installed `amq-remote` by absolute path. Before that `exec`, the wrapper
probes the command with empty stdin and exits 0 if it is unsupported, so an
older binary cannot return exit 2 to agy. A missing stable binary also exits 0
with no output. Empty stdout is no opinion; `{}` is not a valid no-op response.
The receiver has a four-second budget for the whole local capture attempt.
It records owner evidence only when the direct parent is the seat's live wake
owner and the payload's conversation is that seat's current, certain agy
binding. OSC relay mode (`AGY_CLI_OSC7501=on`) is unsupported; use a direct
launch without that setting. Capture remains subject to the explicit
`amq instruction configure` consent and exact binding described in
`docs/owner-instructions.md`. A process without a current AMQ launch record
saves nothing: start agy again in the seat. agy does not show the messages of
this hook: if a prompt is not saved, nothing appears in agy. Check with
`amq instruction list --root ROOT --json`, with the queue root of the seat, and
with `amq-remote doctor`.

With agy 1.6.3 and Google Cloud sign-in, agy loads and runs this hook as a
direct child of the seat's process. Saving a typed prompt from a real agy
session is not yet verified; check that your first prompt appears in
that list.

In agy 1.6.3, background and subagent results did not fire the hook. Text
injected by another terminal program is indistinguishable from owner typing;
AMQ refuses only its own recognized wake and injection lines.
A queued prompt is captured once when agy submits it, and a continuation after
a Stop hook is not captured. Install and uninstall also accept a plugin folder
that a stopped install or uninstall left. Installation never changes repository plugins,
launch declarations, or setup digests. Doctor probes an installed receiver,
reports service-controlled plugin-loading uncertainty, and shows an enabled
conversation that is not the seat's current one. A missing-plugin note
appears only when an enabled agy capture binding opts in. Before downgrading to an `amq-remote` without the `agy` subcommand, run
the uninstall command while the newer binary is still installed.

### Claude Code approval hook

Install or remove the Claude Code `PermissionRequest` hook once (see
[Approvals from Buzz](approvals.md#approvals-from-buzz) for answer and binding rules):

```text
amq-remote claude install-approval-hook     # adds a PermissionRequest hook to ~/.claude/settings.json
amq-remote claude uninstall-approval-hook   # removes only that hook
```

The hook runs the `amq-remote` on PATH when that is this binary. Install
also records, under `~/.amq/remote/hooks/`, that the owner wants this hook
in this settings file; `install-stop-hook`, `install-prompt-hook` and
`doctor --fix` record the same for theirs, and the uninstall commands
replace it with the owner's removal.

Claude Code applies a PermissionRequest decision only when every
PermissionRequest hook has ended. A hook of your own that allows or denies
calls therefore has no effect while AMQ's hook waits for your answer;
`amq-remote doctor` and the installer note such a hook. AMQ changes no hook
that is not its own.

The machine agent watches the settings file of each Claude session it
serves (the `config_dir` its binding records); a file that did not change
costs one stat per tick. It never writes the file: only the install
commands and `doctor --fix` change it. When a changed file has lost the
approval hook, the agent posts once per version of the file, across
restarts of the agent, in the session's channel: "Approvals of this session
stay in the terminal: the AMQ approval hook left <path> at <mtime>. Run
`amq-remote doctor --fix`." A native session that lost the Stop hook gets
the same kind of line for its turns, and one that lost the prompt hook,
in a file where the owner installed it, gets one for its link tasks. A hook
that is present in an older
form (for example the approval hook with the 10-minute timeout) gets one
post per version of the file: "The AMQ approval hook in <path> is an older
form (changed <mtime>). Run `amq-remote doctor --fix`." After
`uninstall-approval-hook` (or `uninstall-stop-hook` or
`uninstall-prompt-hook`) it never posts about that hook in that file.

### Requests to the owner

When a connected mailbox session sends a question, ruling, task or review
request to `user`, its Buzz channel mentions the owner and shows the request
and its default or reply time, if set. Reply in the thread of that post to
send the agent an AMQ reply from `user`. The agent can keep working while
the request is open.

When a [followed](../owner-channels.md#follow-results-are-not-requests) item
has a result, the channel of the agent that promised or sent it mentions the
owner once with the result's subject; when that agent is not connected, another
session channel of the project shows only the count. A reply to that post goes
to the session and does not end the follow.

A question with a valid `context.decision` also shows its numbered options,
any summaries, the recommended option, and its reason. Reply with a number or
an option label. Label matching ignores case and Unicode normalization
differences when the match is unique. The AMQ answer carries the exact canonical
label and a digest of the question text shown in the post. Unknown text,
an invalid number, a changed post, or a second pick is refused without an AMQ
answer. Before accepting a pick, the agent rechecks that the original question
is still open and that the saved ordered options and reply destination match
it. Unreadable or ambiguous question state is refused, not treated as session
input. An exact retry of the same signed event writes nothing new. A question
without a valid decision keeps free-text replies. A numeric-looking label,
a summary with a control character, or a decision post over the text bound
uses the plain-question form instead. New sends and replies reject summary
control characters; older messages remain readable. A terminal answer marks
the record `closing` before the post edit, so a later phone reply cannot add
a second answer while the edit is retried.

The post gains one outcome line: `→ Answered (Buzz)` for a thread reply,
`→ Answered` for another AMQ answer from the owner, `→ settled in chat`
when an owner settlement cites a newer owner message, `→ Closed by <handle>`
when the requester closes it, or `→ Expired` after 14 days. A reply to a
closed plain question keeps main's answer-linked closing reply. A closed
decision question stays `Already answered`.
Buzz answers and `amq thread settle` owner withdrawals share one bounded
root lock. Other AMQ replies do not take that lock. The single host-local
`meta/reply.lock` bounds lock files at one per queue root, and lock waits are
bounded at five seconds. Unreadable live question state gets a typed refusal.
An absent question counts as closed, but an unreadable target with no valid
copy refuses without publishing. If the lock is unavailable, a plain reply
falls back to exact ordinary mail, while a decision reply refuses as busy
without a claim or answer.

Pruning an ask or dialog leaves a 30-day tombstone with its event id, kind
and pruning time, but no words. A reply to an unexpired tombstone, a resolved
dialog awaiting pruning, or an unreadable or stale-signed ask record is an orphan. It never runs a command,
answers a dialog, or becomes session input. The owner gets one not-delivered
acknowledgement with an 80-rune excerpt and a reason. The `Owner` handler gives
that acknowledgement even without an active route; machine subscriptions still
include only active routes. The event log records only the event id and reason.
A signed-event retry writes no second acknowledgement. Other thread replies
keep their normal session and command paths. A tombstone older than 30 days,
or a record pruned before this change, also keeps those normal paths.

Reactions do not answer these requests. Each post belongs to the requesting
session's channel. There is no machine-wide channel, and requests from other
projects or sessions stay in their own scope. Requests from disconnected
sessions or native bindings stay on the AMQ board.

### Turns in the session's channel

The machine agent's channel of a Claude, Codex or pi session shows approval
dialogs by default. After `mirror on` it also shows each turn of the session,
wherever it started: the terminal, the desktop app, a Buzz message, a peer
session or a background task. One message shows one
turn. It appears when the model first answers and shows `… running` with the
tools used so far. While the turn runs it is updated at most every 30 s
while what it shows changes (new tools or an interrupt; elapsed time alone is
no change), at most 10 times plus one to show an interrupt, and it shows the
answer as soon as the turn ends:

```text
▶ run the tests and fix the failure
✓ 4 tools (Bash ×2, Read, Edit) · 1m12s
<the turn's final answer>
```

The first line is what started the turn: the first line of a typed prompt (at
most 200 characters, harness markup left out), a slash command's name,
`image`, `pasted text`, `message from a teammate`, `Buzz`, `AMQ message`,
`message from another session`, `background task finished`, `scheduled
task`, `shell command`, or `continued`. A turn that answered a Buzz message
(the message reached the running turn, or the session gave a final reply to
it during the turn) shows `Buzz` in place of `AMQ message` or `background task
finished`, and keeps that label. A status reply alone is progress, not an
answer. The second line is how
the turn ended (`✓`; `✗ interrupted`, `unfinished`, `error` or `refused`;
`■ ended` when the session ended or was cleared), the tools it used by name
and count, and how long it ran. Tool input never leaves the machine. The
answer is all the text of the turn's last message; one longer than 3,500
bytes is cut and says so. A turn that answered Buzz shows the first two
lines only: the answer is the carrier's own post in the same channel. A shell
command typed with `!` shows only
when the model answers it, and never with the command itself; local slash
commands and a subagent's own steps are not shown. A background task's
notification after a turn starts a new turn. When a Stop hook makes the
session go on after a turn, that turn's message shows it running again and
is edited while what it shows changes, at most every 30 s. After 10 edits
it no longer shows the turn running, and from the 11th edit on each wait
doubles, up to 10 minutes; the newest answer is shown at the end of the
wait. The mirror queues at most five changes besides those of a message
that shows its turn running; past that, the oldest waiting change to an
ended message is dropped, and that message keeps the earlier answer it
shows.

The machine agent reads the session's transcript, which Claude Code names in
its session registry and in each approval hook; attach, and the approval hook
when it connects a session, record it in the binding. A session whose transcript cannot be read gets one
message, "This session's activity is not available here". Turns that ended
before the machine agent first saw the session are not shown, and after a
long stop the newest turn is shown with the number of turns left out. Each
turn is posted at most once, as one signed event; a post whose outcome is
unknown is sent again only as that same event.

An owner message in the channel that is exactly `mirror off` or `mirror on`
(case ignored) switches this for that session and is not delivered to it.
The switch counts only as its signed event, fetched from the relay and
signed by the owner's key; with no verified event it does not apply, and the
channel gets one line saying why. A switch signed before the decision that
set the mirror as it is does not apply.
`amq-remote mirror on|off|status --self` (or `--name NAME`) is the same
switch from the session's terminal, and always applies. Agent-to-human is
the default: the mirror is off, so the owner gets the agent's questions,
results and blockers, and approval dialogs, without every turn. `mirror on`
opts into full remote control: every turn is mirrored. While off, turns that
end are not shown later; a turn still running at that switch can post at its
end. A turn that runs when the mirror is turned off ends its message with
`■ ended (mirror off)`, and that message is not updated again.

A binding with no stored mode starts off; an explicit `on` or `off` choice
is kept. A legacy `people` marker reads as off and is removed at the next
mode write. The mode belongs to the binding name: when the session ends or
detaches, its mirror state is removed but its mode is kept, so a session
that attaches again under the same name (a restart) is in the mode it was in.

Codex needs no hook: Codex approvals reach Buzz only for a session on the
Codex app-server (`codex app-server daemon start`, then `codex --remote
unix://`), and a plain `codex` TUI session answers them in the terminal. Managed Codex seats use a running shared daemon without any Codex setting. A hook
never blocks a dialog it cannot show: the terminal decides. [Approvals from Buzz](approvals.md#approvals-from-buzz)
describes the request, answer and resolution files.
