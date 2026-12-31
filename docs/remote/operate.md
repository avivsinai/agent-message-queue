# Commands and status

Reference for `amq-remote`. Return to the [companion start page](../../cmd/amq-remote/README.md).

## Commands

```text
amq-remote serve
amq-remote up
amq-remote instruction capture setup
amq-remote sessions
amq-remote inspect TARGET
amq-remote submit TARGET
amq-remote status REQUEST_REF
amq-remote wait REQUEST_REF
amq-remote cancel REQUEST_REF
amq-remote requests
amq-remote requests release REQUEST_REF [--yes]
amq-remote share --session ID
amq-remote machine request [--valid-for DURATION] [--name NAME] [--agent PUBKEY]
amq-remote machine enroll --grant FILE
amq-remote attach --self [--native | --link NAME]
amq-remote detach --self | --name NAME | --all
amq-remote bindings
amq-remote dialogs [--days N | --open] [--json]
amq-remote channel reset NAME
amq-remote mirror on|off|status --self | --name NAME
amq-remote link add NAME URL --code CODE
amq-remote link keys add NAME --code CODE
amq-remote link local-key NAME
amq-remote link confirm ID
amq-remote link grant revoke NAME [BINDING]
amq-remote link remove NAME
amq-remote link status
amq-remote link tools [--link NAME]
amq-remote link call TOOL --args JSON [--link NAME]
amq-remote mcp --link NAME
amq-remote service install|uninstall|status [--root ROOT]
amq-remote doctor [--fix] [--root ROOT]
amq-remote version
amq-remote claude install-stop-hook | uninstall-stop-hook
amq-remote claude install-approval-hook | uninstall-approval-hook
amq-remote claude install-gate-hook | uninstall-gate-hook
amq-remote claude install-prompt-hook | uninstall-prompt-hook
amq-remote pi bridge-path
amq-remote statusline [--session ID] [--plain]
```

The gate command is an explicit owner opt-in. It installs `PreToolUse`,
`PostToolUse` and `PostToolUseFailure` together. Upgrade and repair restore all
three entries in one atomic settings write. Uninstall removes only AMQ's marked
entries. Enable the separate shared or root policy to use Claude's own terminal
dialog, with optional Buzz mirroring. Approval and audit state are stored under
`extensions/actiongate/state.json`; success spends approval and a proven
started failure has a bounded retry. See [One-way action
gate](../../docs/one-way-actions.md) for its exact lifecycle and limits.

`serve` runs the endpoint in the foreground. `up` supervises `serve`: it
respawns a crashed child with backoff and stops when the child exits 0. A
child exit 6 (action required: its configuration is refused, or another
endpoint holds the root) is not respawned; any other exit, a crash included,
is. A refusal that may pass, such as `storage_full`, `store_closed` or
`draining`, makes `serve` exit 1. A second `up` for the
same root exits 6 (`endpoint_already_running`) while the first supervisor
holds the lifetime lock. A quiet 30-second refresh check persists one armed
image before the ordinary stop; serve returns 75 only when supervised, and `up`
replaces itself before the normal respawn loop. Read/no-handoff failures follow
ordinary crash accounting. `--no-self-upgrade` disables that stop on both
commands. The two commands share the `remote` Controller record.

`sessions`, `inspect`, `submit`, `status`, `wait`, `cancel`,
`requests release`, and `doctor` talk to a running endpoint. `status` also reads the local sender spool when
the endpoint has no record yet. `requests` does not use that socket: it reads
the local request store and the sender spool directly, including while the
endpoint is down.
`share` mints or enrolls a session body key and does not start the endpoint.
`machine request` makes the machine agent's key under
`~/.amq/remote/machine/<agent pubkey>/`, or reuses the one key there (pass
`--agent` when there is more than one), and prints a grant request for
`amq-owner-sign --machine FILE --out FILE --relay URL`, which the owner runs in
their own terminal. `--valid-for` is 1h to 8760h (one year); the default is 2160h (90 days).
`machine enroll --grant FILE` checks the signed grant against the agent key
and stores it with the relay URL the owner named when signing; it prints the
agent key, the owner key, the relay and the end date. The
grant lets the agent key act as the owner's Buzz agent for every event kind,
and it ends at the printed date. See [Machine agent](machine-agent.md#machine-agent).
`version` prints `amq-remote <version>`. The `claude` commands install and
remove the Claude Code hooks (see [Claude Code](claude-code.md#claude-code)); the usage
banner does not list them.

`--json` prints the result as JSON on stdout, with diagnostics on stderr. The
commands that take it are listed under [Common flags](flags.md#common). `serve` and
`up` accept `--json` and print no JSON result. `share` has no `--json`.

## Status line

`amq-remote statusline` prints one status-line segment for a session bound
to Buzz: `📡 buzz` for the default agent-to-human mode (mirror off) or
`📡 buzz (mirror on)` for remote control. It prints nothing for an unknown session,
an ended or detached binding,
or any error, and always exits 0, so a status line never shows an error. It
reads only the binding files: no network, no process scan, no lock, no write.
`--plain` prints `buzz` without the emoji.

The session is `session_id` from the Claude Code status-line JSON on stdin,
else the file stem of its `transcript_path`; `--session ID` names it for any
other harness that runs a command in its status line. The binding of that
session is the one whose recorded session id matches.

AMQ never edits the user's `statusLine` setting. Add one line to your own
Claude Code status-line script, where `$input` holds the JSON it read from
stdin and `$out` is the line it prints:

```bash
seg=$(amq-remote statusline <<<"$input" 2>/dev/null); [ -n "$seg" ] && out+=" | $seg"
```

Elsewhere: `amq-remote statusline --session <id>`.
