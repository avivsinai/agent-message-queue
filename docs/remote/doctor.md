# Doctor and repair

Guide for `amq-remote`. Return to the [companion start page](../../cmd/amq-remote/README.md).

## Doctor

`amq-remote doctor --root ROOT` checks every link between the
owner and the sessions of this machine; without `--root` or `AM_ROOT` it
checks the machine root. It runs these checks with or without an endpoint
state directory:

- The Claude hooks in each settings file the machine's sessions read: the
  one the environment names (`$CLAUDE_CONFIG_DIR/settings.json`, else
  `~/.claude/settings.json`), `~/.claude/settings.json` when it is another
  file, and the file of each `config_dir` a manifest entry or the binding
  of a live session records. Each needs the approval hook and the wake
  dialog guard in the form their installers write now, and the Stop hook
  when native mode is in use. While no binding and no machine agent exists,
  nothing can reach Buzz yet, so a missing approval hook or guard is a
  note. The prompt hook is the owner's choice: a file without it gets the
  note "the AMQ prompt hook (UserPromptSubmit) is not installed, so a
  Claude Code session takes no link session grant and each link task needs
  a signature; to install it: amq-remote claude install-prompt-hook", and
  an installed one is checked for its form (`prompt` and `prompt_form` in
  the `hooks` row). Doctor runs the installed
  approval command through `sh -c` with `AMQ_HOOK_PROBE=1`, an empty stdin
  and `AMQ_REMOTE_BINDING` set to an existing binding, so its gate opens;
  the receiver then prints its version and binds and posts nothing. A
  receiver with a payload on stdin is a real dialog and ignores
  `AMQ_HOOK_PROBE`. A command
  that prints nothing did not reach amq-remote (`probe` `closed`). A file
  that sets `disableAllHooks` is a note.
- The machine agent inside `amq-remote serve`: doctor reads its enrolled key
  and status file, fails with the status line while `serve` does not run it
  or refuses it, fails when its relay has not been authenticated for more
  than a minute, and notes a grant that ends within 14 days, with the renew
  commands. A machine with no machine agent gets a note with the
  [one-time setup](machine-agent.md#machine-agent). The `machine_agent` row adds `agent`
  and `owner` (the first 8 characters of each key), `relay`, `relay_state`,
  `grant_end` and `refusal`.
- The channel of each binding the machine agent serves is `active`.
- Each mailbox binding: its handle is registered, and `amq wake check`
  reports a live wake on the current image.

No state directory means the endpoint has never been started. That fails
only when a native binding names this root; a mailbox binding needs no
endpoint. `amq-remote up` starts the same `serve` child. With a state
directory, doctor also reports the socket path, whether the endpoint
answered `session.list`, record counts by state, and any persisted adapter
refusals.

With a relay configured, doctor also reports each share's connection state
as `serve` last wrote it (`auth_pending`, `authenticated` or `unavailable`),
its DM surface under `commands`, and its `presence` and `discovery`.

A Codex target whose thread runs Codex's automatic approvals
reviewer (`approvals_reviewer` `auto_review` or `guardian_subagent`) is
listed under `approval_reviewer`: that reviewer answers the thread's
approvals before a remote client sees them. It is the owner's setting, so
doctor reports it and does not fail. A new thread started with
`approvals_reviewer = "user"` sends its approvals to Buzz.

`failing` lists each broken link with a subject, the detail, and a remedy;
`notes` lists advice in the same shape. Doctor exits 6 exactly when
`failing` is not empty. The text output prints one line per entry,
`FAIL <link> <subject>: <detail>; fix: <remedy>`, then each note as `NOTE`,
then each reported value as `INFO <key>: <value>` (such as
`approval_reviewer`), then `OK: no failing link` when nothing fails.
`--json` prints the report with its rows: `hooks`, `machine_agent`,
`channels`, `left_channels` and `mailboxes`. `left_channels` lists the
agent key, label and channel ID for each channel recorded as unarchived
under an earlier key. For a Claude target of the endpoint, the
`native_capability` rows and the `claude_stop_hook` and
`claude_approval_hook` keys stay beside the `hooks` rows for clients that
read them.

### Repair

`amq-remote doctor --fix` repairs what it can before it checks, and prints
one `FIXED <link> <subject>: <what>` line per change (`fixed` in JSON). Each
step is idempotent: a second run changes nothing.

- In every settings file the hook check reads (the one the environment names
  only when its directory exists), it installs or migrates what the check
  flags: the approval hook, the Stop hook (where native mode needs it, or to
  migrate an installed one), the prompt hook (only in a file where the owner
  installed it with `install-prompt-hook`, never because another hook is
  installed there) and the wake dialog guard. It never installs a
  hook the owner removed with its uninstall command. A repair keeps the
  installed binary unless it is the versioned target of the stable path it
  would write. The hooks run the `amq-remote` and `amq` on PATH when those
  are the installed binaries, so an upgrade keeps them working.
- While no login service is installed, it installs the one that runs
  `amq-remote up` for the machine root.

An approval or Stop hook that `--fix` installs or keeps records the owner's
opt-in (see the approval hook below). `--fix` never restarts amq-acp or a wake or deletes a request record.

| Link | Fails when |
| --- | --- |
| `hooks` | A settings file lacks the approval hook or the wake dialog guard, holds one in a stale form, cannot be read, or its approval command does not reach amq-remote. It also fails without the Stop hook when a native binding or an endpoint manifest entry exists; on a mailbox-only machine that is a note. A missing prompt hook is always a note; a prompt hook in a stale form fails. The subject is the settings file; the remedy names its `CLAUDE_CONFIG_DIR`. |
| `machine_agent` | The machine agent does not serve, or its relay has not been authenticated for more than a minute. |
| `channel` | A binding's channel is `uncertain` or `failed`. |
| `mailbox` | A mailbox binding's handle is unregistered, or its wake is not live or runs another image. |
| `stale_harness` | A running amq-acp runs an executable that an upgrade deleted. |
| `endpoint` | No state directory while a native binding names this root, or the endpoint does not answer `session.list`. |
| `amq_route` | The endpoint handle (`--me`, default `remote`) is not listed in the root's `config.json`, so other agents cannot route to it. |
| `registration` | An adapter was refused at startup, or `refusals.json` is unreadable. |
| `body_key` | A share's body key or enrolled generation cannot be used. |
| `tag_expiry` | A share's enrolled grants have expired. |
| `relay_auth` | A share is not `authenticated`. |
| `dm_surface` | A commands share's DM surface is not `subscription_active`. |
| `publication` | Owed DM output could not be sent yet. |
| `presence` | A presence share has not published `online` or `away`. |
| `activity` | An activity share is not `exporting`. |
| `discovery` | The owner has not published the kind 30177 policy for the body. |

`authenticated` means the relay accepted this body's AUTH. It does not prove
that the relay materialized the owner binding or that any viewer is ready.

`publication_refused` is advice, not a failure: it names each owed DM
output whose last attempt the relay refused, with the relay's reason, the
number of refused attempts and the next try. The output stays owed and is
retried with a backoff, in order per request. Do not send the message again
from Buzz: that starts a new request.

`stale_harness` is advice when the executable still exists: it is reported
under `notes`. It names each running amq-acp process whose executable
differs from the installed one, with the installed path, and asks the
operator to decide, since a different identity can also be a
byte-identical copy. A process whose executable an upgrade deleted runs a
version no file holds, so it fails. A process whose executable cannot be
read within the probe deadline is reported as unknown, never as current.
