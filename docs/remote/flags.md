# Flags and exit codes

Reference for `amq-remote`. Return to the [companion start page](../../cmd/amq-remote/README.md).

## Flags

Flags may appear before or after the positional argument.
`amq-remote COMMAND --help` prints the flags and exits 0 for the client
commands, `serve`, `up`, `instruction capture setup`, `share`, `requests`,
`attach`, `detach`, `bindings`, `dialogs`, `channel reset`, `mirror`, the
`link` commands, `mcp`, `service install|uninstall|status`, and `doctor`.
`machine request --help` and `machine enroll --help` print their usage summary
and exit 0 (`machine --help` and `service --help` exit 2). `statusline --help`
prints nothing and exits 0; `version --help` prints the version and exits 0;
the `claude` and `agy` install/uninstall commands and `pi bridge-path` print
no flag list and exit 2.

### Common

| Flag | Default | Commands |
| --- | --- | --- |
| `--root DIR` | `AM_ROOT`; link commands and `mcp`: the link's root; `service`: the machine root | every command except `machine request`, `machine enroll`, `dialogs`, `statusline`, `version`, `pi bridge-path`, and the `claude` and `agy` subcommands |
| `--json` | false | `instruction capture setup`, `sessions`, `inspect`, `submit`, `status`, `wait`, `cancel`, `requests`, `requests release`, `attach`, `detach`, `bindings`, `dialogs`, `channel reset`, `mirror`, the `link` commands, `service`, `doctor`, and `mcp` (errors only; `mcp` always speaks JSON-RPC on stdout) |

### `serve` and `up`

`up` forwards these to the `serve` child and adds its own flags below.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--me HANDLE` | `remote` | Endpoint mailbox handle registered in the root. |
| `--fake` | false | Append the fake runtime as target `fake` (test builds only; a release binary refuses it). |
| `--codex-socket PATH` | empty | Unix socket of a running Codex app-server. |
| `--codex-thread ID` | empty | With `--codex-socket`, attach only this thread. |
| `--manifest PATH` | `<root>/extensions/remote/manifest.json` | Adapter manifest path. |
| `--discover` | false | List candidates and exit. |
| `--poll DURATION` | `500ms` | Import and reconciliation interval. |

### `up` only

| Flag | Default | Meaning |
| --- | --- | --- |
| `--registry PATH` | keepalive companion registry | Registry file for this supervisor. |
| `--max-restarts N` | `0` | Respawns before giving up. `0` means unlimited. |
| `--self PATH` | this executable | `amq-remote` binary used to spawn `serve`. An explicit path is the incumbent and disables automatic refresh for this run. |

`up` takes no positional arguments. A flag `serve` does not define, other
than `--self`, `--registry`, and `--max-restarts`, is exit 2.

### Endpoint log

When the output of `up` and its `serve` child is `up.log` in the state
directory (the login service on macOS, or an endpoint that attach starts),
each line starts with the UTC time. A link logs one line when its state
changes (online, or a new failure), not one per redial. Before a write would
take `up.log` past 1 MiB, its content moves to `up.log.1` and `up.log` starts
empty, so the log keeps at most 2 MiB. Other destinations, such as a terminal
or the systemd journal, get the lines unchanged.

### `submit TARGET`

Exactly one of `--text`, `--text-file`, or `--stdin` is required. An empty
prompt is exit 2.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--text STRING` | empty | Prompt text. |
| `--text-file PATH` | empty | Read the prompt from a file. |
| `--stdin` | false | Read the prompt from stdin. |
| `--busy reject\|queue` | `reject` | Accepted values. `queue` is disabled in v1: the endpoint returns `unsupported` (exit 6) before any durable write. |
| `--deliver turn\|steer` | `turn` | Accepted values. `steer` is disabled in v1: the endpoint returns `unsupported` (exit 6) before any durable write. |
| `--request-id UUID` | new UUID | Retry identity. A repeat reconciles instead of submitting twice. |
| `--admit-within DURATION` | `2m` | Latest admission time relative to now. Must be inside `(0, 24h]`. |
| `--min-evidence admitted\|submitted` | omitted | Minimum submit evidence. Omitted sets no floor: any evidence is accepted. |
| `--epoch EPOCH` | live inspect | Previously verified epoch. Required to enqueue while the endpoint is down. |

`submit` does not spool until it has an epoch. With no `--epoch` it inspects
the live target first, and a failed inspect writes nothing. With a previously
verified `--epoch`, an unreachable endpoint still exits 0 and returns the
spool receipt. Restart dispatches that envelope only while its admission
window is still open; a closed window expires it without dispatch. Only an
unreachable endpoint queues a submit. A refusal (`busy`, `draining`,
`storage_full` or any other code, exit 6) settles the envelope, and nothing
sends it later: to run the prompt, submit it again.

### `status`, `wait`, `cancel`, `requests`

`status`, `wait`, and `cancel` each take one `REQUEST_REF`. `status` also
accepts a bare request id that is still in the sender spool.

| Flag | Command | Default | Meaning |
| --- | --- | --- | --- |
| `--timeout DURATION` | `wait` | `0` | Give up after this long. The work continues. `0` means no limit. |
| `--limit N` | `requests` | `20` | Most recent request-store records to show. |

`wait` interrupted by SIGINT exits 130. The request keeps running.

### `requests release`

An `uncertain` request keeps its target busy: every new submit to that
target is refused `busy` (exit 6), also after a restart. A Claude Code
request becomes `uncertain` (code `attachment_lost`) when no turn of it
started within its window: its frame never showed in the session, or the
session showed it and then moved on, for example to a new prompt or
`/clear`. Either can still run later and must not mix with a newer run. `cancel` cannot end it when the harness has no interrupt.
`requests release REQUEST_REF` is the owner's way out on this machine. It
ends the record `failed` with code `released_by_owner`, and the target
admits new work again. It stops nothing in the session: before it acts it
prints a warning that the request's input may still arrive and run there as
a turn that no request owns. The adapter forgets the run first, so such a
late turn never completes the released request or a newer one, and later
native evidence never reopens the record.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--yes` | false | Release without asking. Required when stdin is not a terminal; with a terminal, the command asks once. |

The command goes through the running endpoint, like `cancel`; with no
endpoint it exits 6 (`endpoint_unreachable`) and changes nothing. A request
that is not `uncertain` is refused with exit 6 and stays as it is, and so is
one whose target is not attached. Only the Claude Code adapter can forget a
run, so only Claude Code targets support it; Codex, pi and every other
adapter refuse it with `unsupported`. It acts on a request of any origin, a Buzz or link
request included. Buzz has no release command; `/cancel` stays as it is. A
released Buzz request's result row reads `failed (released_by_owner)` and
says that the prompt may still run in the session with no reply. A
successful release exits 0.

### `attach`, `detach`, `bindings`, `channel reset`

| Flag | Command | Default | Meaning |
| --- | --- | --- | --- |
| `--self` | `attach`, `detach` | false | `attach`: bind the session this command runs in. `detach`: remove the binding that names this session. |
| `--native` | `attach` | false | Drive the exact native session through the endpoint, not the AMQ mailbox. |
| `--link NAME` | `attach` | empty | Share this session with linked server `NAME`. Implies `--native`. |
| `--consent passkey\|local` | `attach` | `passkey` | With `--link`: `local` also holds each signed task for a confirmation on this machine. |
| `--tools PROFILE` | `attach` | server default, else `read` | With `--link`: the server tool profile agents in this session may call. Defaults to the server's `default_tool_profile`, else `read`. Empty for none. |
| `--approvals terminal\|link` | `attach` | `terminal` | With `--link`: `terminal` keeps tool dialogs on the machine; `link` shows eligible dialogs on the task's card (requires `--consent passkey`). |
| `--me HANDLE` | `attach` | `AM_ME` | AMQ handle of this session. |
| `--name NAME` | `attach`, `detach` | see below | `attach`: the binding name. `detach`: remove only the binding with this name. |
| `--all` | `detach` | false | Remove every binding. |

`amq-remote attach --self` binds this session's AMQ handle, `AM_ME` under
`AM_ROOT`, to the machine agent. Each owner message in the session's channel
then arrives as an AMQ message from `buzz`, and the handle's `amq reply` is the
answer; a `kind: status` reply is progress. No endpoint, hook, or wake is
needed; noticing the message is the handle owner's business. A session that
is not on AMQ is refused and pointed at `--native`.

A committed-declaration `amq launch`, `amq launch --session <name> --resume-only`, reboot resume, or
`amq team new` creates a mailbox binding for each live successful seat
that lacks one when the machine has an enrolled machine-agent credential. Launch
never changes a binding whose session process is proven live. It replaces an
ended one under the same name. When it cannot tell, it keeps the binding only
for the same conversation. A seat with an `unsupported` conversation disposition
is not linked. Without that
credential, these paths write no binding or Buzz roster entry. An explicit
`/amq-remote off` stays off across later launches; an explicit `attach --self`
can attach the session again.

A launch-written binding carries owner messages, replies, and supported
approval dialogs. Reporting `linked` means the binding is written; messages flow
while `amq-remote serve` runs. It records the proven live seat process holder
for end detection; session mirroring works after `mirror on` because the mirror
finds the record through the proven holder or the Pi bridge. Run
`amq-remote attach --self` when launch reports `unavailable` (because it cannot
prove a live seat process holder, in which case launch writes no binding) or
when the mirror has no record for the session.

The answer is posted once, as one signed event. When the relay does not
confirm the post (outcome unknown), `amq-remote serve` sends the same event
again, with the same event id, while the outcome is unknown. The machine
agent then asks the relay for the event: found, the post is confirmed. Not
found, or the check failed, it waits, and logs one line with the ids on each
check. When the
post is still not confirmed after 10 minutes, or the relay refused it, the
machine agent sends the handle one message from `amq-remote` labelled
`post-uncertain`. An answer of unknown outcome may still arrive late; a refused
one will not.

For a Codex mailbox session, attach first checks whether the app-server daemon
has its thread loaded. Otherwise it records the nearest invoking ancestor whose
kernel executable is Codex, with its process start identity checked against the
current ancestry. An ancestor with an `app-server` argument cannot prove one
session. This supports a TUI with an embedded app-server. If
neither path proves the session is live, its binding stays unknown.

For a mailbox session in any other harness, such as pi, started under `amq
coop exec` with a live `amq wake`, attach reads the owner that the wake
recorded in `agents/<handle>/.wake.lock` for this root and handle: the
process `coop exec` became, with its pid, start time and boot id. Attach
records that process as the holder only when it still has that identity and
attach runs under it, checked parent by parent. The binding is then live
while that process runs and ended when it exits. A harness that `coop exec`
runs directly, as pi does, is itself the holder; a wrapper that forks the
harness is the holder instead, and the binding follows the wrapper's
lifetime. The lock is trusted as written by the same user, like the binding
files: attach refuses a lock owned by another user or writable by others,
but nothing proves that `coop exec` wrote it. The lock records no pid
namespace, so this proof works on macOS only. On Linux, and when the lock
records no owner (for example an `--inject-cmd` or interrupt-key wake, a wake
after `amq wake repair`, or a wake that could not record its process), the
binding stays unknown.

`amq-remote attach --self --native` binds the exact native session instead. Typing it is the sharing choice, so
the session is found exactly and never guessed from a discovery list. (A
resumed session may get that same share back by itself; see below.) Claude
is found by the command's process ancestry. A pi chat is found the
same way: its tools run under the pi process whose pid the chat's bridge
publishes in `bridge.liveness`, with the chat's session id. Codex is found by
`CODEX_THREAD_ID` among the threads loaded in the app-server daemon. Attach
registers the target in the running endpoint without a restart and adds it
to `manifest.json`. When no endpoint runs, it starts `amq-remote up` in the
background (log: `up.log` in the state directory; see
[Endpoint log](#endpoint-log)). Claude needs the
[Stop hook](claude-code.md#claude-code) on this path: without it a task never finishes, so
attach of a Claude session (`--native` or `--link`) whose
`~/.claude/settings.json` has no AMQ Stop hook exits 6 and names
`amq-remote claude install-stop-hook`. When that file sets
`disableAllHooks`, attach goes ahead and warns (JSON `warning`), because a
project or managed setting decides whether the hook runs. Attach never edits
`~/.claude/settings.json` itself.

Each attach writes a named binding, `~/.amq/remote/bindings/<name>.json`
(default `<handle>-<project>-<session>` for a root
`<project>/.agent-mail/<session>`; for a native session `<kind>-<project>`,
from the session's own working directory, or the native target when that
directory is unknown or the session is shared with a link; `--name`
overrides),
and removes any other binding for the same session. A session keeps the name
it already holds; when another session holds its default name, it takes the
first free `<name>-2`, `<name>-3`, and so on, and never replaces the other
session's binding. Under `attach --self --link`, when the name pins the same
root and target and the target now runs a new native session, the name moves
to it. The bindings live
in `$AMQ_REMOTE_BINDING`'s directory when that is set; its missing directories
are created 0700 below an existing ancestor that has no symlink on its path,
is owned by you, and is not group- or world-writable. Several sessions can be
connected at once. The machine agent inside `amq-remote serve` makes a private
channel for each live session, adds the owner and mentions them, and runs
each owner message in that channel in that session only. Attach writes only
the binding and holds no Buzz key.

A session connected through its AMQ mailbox and also shared with a link has
one channel, the one of its mailbox binding; `amq-remote bindings` shows
`channel with <name>` on the other binding.

When a shared session's process ends and the same session comes back in a
new process (for example a resumed conversation), its share comes back
without a new `/amq-remote`, and never after `/amq-remote off`:

- A pi session (mailbox or native): the machine agent binds it again and
  restores its channel within about 35 s when the pi bridge of the same root
  and handle (`bridge.liveness`) names the session id the ended binding
  recorded.
- A Claude mailbox seat on macOS whose wake owner is the Claude process
  itself (a direct `amq coop exec claude`): the machine agent binds it again
  and restores its channel within about 35 s when that process's Claude
  session registry entry (`sessions/<pid>.json` under the binding's Claude
  config dir, not written before the process started) names the recorded
  session id and transcript.
- Any other Claude session, mailbox or native, and every Claude session on
  Linux: the approval hook binds it again on the session's first approval
  dialog, from the Claude process that runs the hook, and the machine agent
  then restores its channel.
- A Codex session is not restored, because Codex publishes no record of a
  resumed thread; run `$amq-remote` in it again.

The machine agent looks at sessions that ended within the last 7 days.

Attach tells the owner only what is still needed. It prints `Connected:
<label>`, the session's label (`<handle> · <project>/<session> @
<machine>` for an AMQ seat, so two seats of one harness in one session have
distinct channels; `<harness> · <directory> @ <machine>` for a native
session), then one line from the [machine agent](machine-agent.md#machine-agent)'s enrolled
key, its marker under `~/.amq/remote/acp/agents/_machine/`, its status file
and its channel record. While the machine agent runs and serves the session,
and the session is proven live, attach waits up to 15 s for the channel to
become active. The line is the first that applies:

- the channel is suspended: why, that nothing is sent there until that
  changes in Buzz, and `amq-remote channel reset <name>` for a new channel;
- the machine agent serves and the channel is active: open that channel in
  Buzz;
- the machine agent serves and the channel is being made:
  `AMQ Remote is making the channel; it appears in Buzz within a minute.`;
- the machine agent does not serve: `The machine agent runs inside
  amq-remote serve and is not running: <line>`, where the line is its status
  line, else the refusal of a grant that does not load, else
  `run amq-remote up.`;
- the session is not proven live and has no channel: the machine agent makes
  a channel only for a session proven live, with the liveness evidence (JSON
  `unproven`);
- the channel is uncertain: Buzz did not confirm the create; AMQ keeps
  looking for it and never makes a second one, and `amq-remote channel reset
  <name>` gives it up;
- the channel failed: the error, and that AMQ tries again in 10 minutes, or,
  after the third refusal, `amq-remote channel reset <name>`;
- there is no machine agent: the [one-time setup](machine-agent.md#machine-agent).

A Codex thread is proven live while its app-server daemon has it loaded, as
the machine agent judges it. When the thread runs Codex's automatic approvals
reviewer, attach adds `Buzz gets no Codex approvals: Codex's automatic reviewer
answers them (approvals_reviewer = <reviewer>).` and `--json` reports
`approval_reviewer`; it is the owner's setting, and AMQ does not change it.
`amq launch` prints the same line for a Codex daemon seat.

`--json` reports `name`, `label`, `reused` (this session already held the
name, as a binding or a tombstone, so its channel comes back), `machine`
(`running`, `offline` or `missing`) and, whenever there is a machine agent,
`machine_name`, `machine_refusal` (the status code while `serve` refuses it)
and, while it does not serve, `machine_line` (the line above). An enrolled
machine key with no marker yet reads `machine` `offline`. It also reports
`channel` (`active`, `creating`, `uncertain`, `failed` or `suspended`),
`channel_name`, and, when uncertain, failed or suspended, `channel_error` and
`channel_retry` (AMQ creates again by itself). For a Claude session it reports `approval_hook`, the AMQ approval hook in
the session's own settings file: `ok`, `missing`, `stale` (not the form the
installer writes now), `disabled` (the file sets `disableAllHooks`) or
`unreadable`. The binding records the session's Claude `config_dir`, so
doctor checks that file. A link share prints its own lines; a link has no
Buzz agent.

`amq-remote channel reset <name>` gives up the machine agent's channel of
session `<name>`. It is the only way to allow a new create after one that
Buzz never confirmed. The machine agent applies it on its next scan: the old
record is retired, a channel that create made is still looked for and
archived, and a new channel is made. A lost channel may be left over in
Buzz; the owner can archive it there.

`amq-remote bindings` (`/amq-remote status`) prunes the sessions proven
ended, then lists the machine agent and each binding with its label, `live`
or `unknown`, its name and its channel, with `amq-remote detach --name
<name>` for the unknown ones. The machine agent is listed as `Machine agent:
<name> (running in amq-remote serve)`, or `(not running: <line>)` with its
status line. A session with a permission dialog not yet resolved shows it at
the end of its line, for example `dialog open 13m (Bash)`: the phase, the time
since it opened and the tool. `--json` reports `bindings` (with `channel`,
`channel_name`, and `dialogs`: each permission dialog not yet resolved, with
its `id`, `tool`, `phase` (`open` or `answered`), `posted` (the machine agent
posted it) and `opened_at`), `pruned` and `machine`.

`amq-remote detach` needs one scope: `--self` removes the binding that names
this session, `--name <name>` removes the binding of that name, and `--all`
removes every binding. The session and the endpoint keep running. A session
the machine agent serves stops taking messages in its channel at once, and
the machine agent archives the channel; attaching the same session again
brings the channel back. Detach of a native session also removes its target's
entry from `manifest.json`; a running endpoint keeps the target until it
restarts. At its next start, `serve` removes the entry of a Claude session
whose process ended.

A defaulted name that another session holds, or held before it was detached
or ended, is never taken: the session gets the next free `<name>-N`.
Attaching the same session again keeps its name. An explicit `--name`
replaces the binding of that name.

### Dialog history

`amq-remote dialogs` shows the last 14 days of resolved approval dialogs,
grouped by session and ranked by time held. Each row shows the count, total,
median and longest wait, where the dialogs were answered, and the three
tools with the most time held. Use `--days N` to change the window or `--json` to see every tool and the
durations in seconds. Use `--open` (read-only, mutually exclusive with `--days`)
to list currently open, unanswered, posted mailbox dialogs ready for an owner
answer (`schema: "amq/remote-open-dialogs/v1"` when combined with `--json`),
without pruning bindings or exposing prompt text.

Each history line holds the dialog ID, binding, harness, tool name, opening
and resolution times, outcome and answer source, and the chosen option's
label when the answer was one of the request's own choices. Dialog text,
tool inputs, the owner's typed answers and expiry reasons are never recorded
in history. A dialog appears about an
hour after resolution, or when the machine agent removes a departed session's
dialogs. With the request already gone, the resolution counts toward the
session's dialog count only. The dialogs directory retains up to two files of
1 MiB each, `history.jsonl` and `history.1.jsonl`.

### `link`, `mcp`

| Flag | Command | Default | Meaning |
| --- | --- | --- | --- |
| `--code CODE` | `link add`, `link keys add` | empty | The single-use code the server shows. |
| `--device-name NAME` | `link add` | the host name | This machine's name as the server shows it. |
| `--link NAME` | `link confirm`, `link tools`, `link call`, `mcp` | the only link | The link to use. |
| `--args JSON` | `link call` | `{}` | The tool's arguments as a JSON object. |
| `--idempotency-key KEY` | `link call` | a new key, printed first | The call's durable key. Run the call again with the same key to resume after a lost answer. |
| `--wait` | `link call` | false | Wait for the call's final state. |

### `share`

| Flag | Default | Meaning |
| --- | --- | --- |
| `--root DIR` | `AM_ROOT` | AMQ root whose state directory holds the session's keys. |
| `--session ID` | empty | Shared session id. Required. |
| `--renew` | false | Reprint preimages for a fresh attestation window, for every kind. |
| `--days N` | `30` | Attestation window in days. Range `1..90`. An explicit `0` is exit 2. On `--renew`, an explicit `--days` that would not exceed the current window bounds is refused. |
| `--tag-file PATH` | empty | JSON file with one owner-signed tag: `kind`, `owner_pubkey`, `conditions`, `sig`. Enrolls that tag. |
| `--bundle PATH` | empty | JSON array of those tags, one file for the whole window. Enrolls every tag. Not combined with `--tag-file`. |
| `--target ID` | empty | Adapter target written into the manifest relay block. Set with `--relay`. |
| `--relay URL` | empty | Relay `wss://` URL written into the manifest relay block. Set with `--target`. The owner public key is copied from the enrolled tags. |
| `--dm-channel ID` | empty | The owner's Buzz DM channel id. Set with `--native-session` and `--target`. Writes `dm_channel_id`, `native_session_id` and `"commands": true` into the share. Refused unless the tags hold the buzz-dm kinds. |
| `--native-session ID` | empty | The native session id approved for sharing. Set with `--dm-channel`. |
| `--min-evidence CLASS` | empty | Submit evidence floor for owner commands: `admitted` (the default when unset) or `submitted`. Writes `min_evidence` into the share. Set with `--target`. |
| `--presence NAME` | empty | Display name for the body's Buzz profile and status; turns on [presence](relay.md#presence-in-buzz-desktop). Set with `--target`. |
| `--enable SURFACE` | empty | Request the kinds of `buzz-dm` (9, 40003) or `buzz-profile` (0) in the new window. Repeatable. |
| `--dry-run` | false | Print what a real run would do. Writes nothing. |

## Exit codes

The usage banner names `0`, `1`, `2`, `3`, `4`, `6`, and `130`. The mapper
in `internal/remote/protocol` returns those codes. It does not return 5.

| Exit | Meaning |
| --- | --- |
| 0 | Success. A `submit` or `status` snapshot that is still running is also 0. An unreachable endpoint is 0 only after `submit` has spooled an envelope. |
| 1 | The snapshot is `failed` or `cancelled`, or the spool envelope is `failed` or `expired`. An error that is not a typed refusal is 1 when the command did not choose an exit code. |
| 2 | Usage. Includes a bad flag, a relative or missing root, or invalid command arguments. |
| 3 | `not_found`. |
| 4 | `wait` reached `--timeout`, or `wait` is looking at a snapshot that is not `completed`, `failed`, `cancelled`, `rejected`, or `uncertain`. |
| 6 | Action required. Refusal codes: `busy`, `unsupported`, `unshared`, `expired`, `stale_epoch`, `request_conflict`, `storage_full`, `attachment_lost`, `result_expired`, `already_resolved`, `endpoint_already_running`, `endpoint_unreachable`, `store_closed`, `draining`, `session_changed`, `consent_invalid`. `serve` also exits 6 on manifest validation errors and duplicate targets. A snapshot in `rejected` or `uncertain` is also 6. `doctor` uses 6 when any link fails (see Doctor). `share` returns 6 for symlink, key-loading, and mint failures, and that explicit code is kept. |
| 130 | `wait` was interrupted. The request keeps running. |
