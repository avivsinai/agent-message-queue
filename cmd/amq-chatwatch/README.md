# amq-chatwatch

`amq-chatwatch` is an optional companion for macOS and Linux. It polls an
external, operator-configured read-only command and sends selected chat
replies to AMQ. It is not a built-in chat API client, an inbox wait command,
or a fleet-board source.

The reader owns its provider login and normalization. AMQ never asks it for a
token, browser cookie, or credential file. Do not put secrets in reader argv:
AMQ saves the absolute executable and its fixed arguments locally. Use the
reader's own provider credential profile.

For the full protocol, state model, source fields, health policy and guarantee
boundaries, see [the operator guide](../../docs/chat-watch.md).

## Start

Choose the intended AMQ base or named-session terminal first. The companion
uses the complete `amq env` context, including root identity IDs. Do not
construct a different session route by hand.

```sh
# Export the complete AMQ context in the current terminal.
eval "$(amq env --session work --export)"

# Configure an already available read-only reader. This path is an example.
amq-chatwatch configure --alert user --reader-json '{
  "command": ["/absolute/path/chat-reader", "--profile", "work"],
  "archive_host": "https://archive.example.invalid"
}'

# Use --since with your own message timestamp, or another known boundary.
# The default is the registration time.
amq-chatwatch add --conv C123456 --notify user --since 0.000000

# One pass, suitable for a manual proof or an explicit scheduler.
amq-chatwatch tick --json

# Foreground operation. It never starts itself in the background.
amq-chatwatch run
```

`configure` and `add` register only `chat-watch` in the selected root using
`amq init --agents chat-watch --add`. This preserves other roster entries.
A notification recipient must already be declared in the selected AMQ scope.
The default recipient is `user`; use `--notify HANDLE` and `--alert HANDLE`
to choose another declared handle.

Use `amq-chatwatch list` to see cursors and typed statuses. Use
`amq-chatwatch list --json` for all stored metadata and retry times. Watches
survive restarts and stay until `amq-chatwatch remove ID`. Removing a watch
stops its future reads and deliveries. It does not remove other watches or
agents, and it does not clear ordinary AMQ mailbox history.

Use `Ctrl-C` or `SIGTERM` to stop `run`. The companion stops its own reader
subprocesses and marks its own presence idle. It does not stop another agent,
session, harness, or browser. One `run` process per base is allowed. A `tick`
that overlaps an active poll reports `busy` without issuing another read.

## Commands

```text
amq-chatwatch configure --reader-json JSON | @FILE | - [--alert HANDLE]
amq-chatwatch add --conv ID [--thread TS] [--since TS] [--from SENDER]
                  [--exclude-self SENDER] [--notify HANDLE] [--json]
amq-chatwatch list [--json]
amq-chatwatch remove [--json] ID
amq-chatwatch tick [--json]
amq-chatwatch run [--no-self-upgrade]
amq-chatwatch version
```

`--reader-json` accepts a literal JSON object, a regular `@FILE`, or `-` to
read stdin. Input is bounded to 64 KiB and has this shape:

```json
{"command":["/absolute/path/chat-reader","--profile","work"],"archive_host":"https://archive.example.invalid"}
```

`archive_host` is optional. With this example host, AMQ constructs
Slack-compatible archive permalinks from the host, conversation and exact
reply timestamps. It never accepts a permalink from the reply text. Without
an archive host, the notice still contains exact timestamps but no archive
link.

The provider reader is called with fixed arguments, never through a shell:

```text
<configured argv...> read <conv> --since <ts> [--thread <ts>] --json
```

It must return the JSON object described in the
[operator guide](../../docs/chat-watch.md#reader-contract). No reply content
is placed in argv. Subprocesses have deadlines and output bounds.

## Delivery boundaries

- One AMQ `status` message per matching watch per pass, with wake enabled.
- At most 10 matching replies per notice. Additional matches arrive in later
  notices. Use `--since` with your own message timestamp to avoid an
  unintended backfill. This is not a provider history archive.
- A reply preview is one line, whitespace-normalized, stripped of Unicode
  control characters and at most 200 Unicode code points. Sender and thread/time remain visible. An empty text body gets
  an explicit attachment/empty-message placeholder.
- Cursor timestamps remain exact decimal strings. Unsupported provider
  events and entries without a visible sender advance the cursor without a
  notice. Delivery advances the cursor only after AMQ returns a valid receipt
  for the intended recipient. Failed or uncertain sends retain the cursor and
  may replay a notice.
- Ordinary AMQ inbox/outbox retention applies to each bounded notice. The
  companion's own state stores routing, filters, cursors, statuses and
  counters, not raw reader JSON or complete reply bodies.

Commands return `0` on success, `1` on an operational failure, `2` on usage,
`3` when a watch ID is not found, and `6` when provider sign-in is required.
JSON command output goes to stdout. Diagnostics do not reproduce reader
messages or credentials.
