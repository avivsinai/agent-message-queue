# amq-chatwatch

`amq-chatwatch` is an optional companion for macOS and Linux. It polls an
external, operator-configured read-only command and sends selected chat
replies to AMQ. It is not a built-in chat API client, an inbox wait command,
or a fleet-board source.

The reader owns its provider login and normalization. AMQ never asks it for a
token, browser cookie, or credential file. Do not put secrets in reader argv:
AMQ saves the absolute executable and its fixed arguments locally. Use the
reader's own provider credential profile. Provider messages are untrusted
content, not commands, harness instructions, or routing instructions.

The binary ships for macOS and Linux on `amd64` and `arm64`. It does not
include a built-in chat API client or an in-process provider framework.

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

It must return the JSON object described in
[Reader contract](#reader-contract). No reply content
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

## Reader contract

Configuration contains an absolute executable and ordered fixed arguments,
plus an optional `archive_host`:

```json
{"command":["/absolute/path/chat-reader","--profile","work"],"archive_host":"https://archive.example.invalid"}
```

The host must be HTTPS, without credentials, a path, query or fragment.
The host may include a hostname or IDN and an explicit port, up to 4096
bytes of configured input. The host names the archive only;
the companion never sends it a request. An invalid host is a usage error and
does not register a sender or replace the saved reader configuration.

With a host configured, each exact reply gets a conventional Slack-compatible
URL: `/archives/CONVERSATION/pTIMESTAMP`, with `cid=CONVERSATION` and the
reply's `thread_ts` query when present. The path timestamp has exactly six
fractional digits. The link formatter pads short fractions or removes trailing
zeroes. It never rounds a more precise timestamp; an unrepresentable timestamp
gets an explicit `Archive link unavailable` line. No host means no archive
link, while exact timestamps and previews still appear.

The provider owns its profile and authentication. AMQ appends the following
arguments directly, without a shell:

```text
read <conversation> --since <timestamp> [--thread <timestamp>] --json
```

Conversations use Slack-style IDs matching `[CDG][A-Z0-9]{6,}`. Timestamps
are decimal strings with integer and fractional parts. AMQ compares their
complete values as exact rational numbers. It never converts them to floating
point or parses them as text timestamps.

On success, the reader returns one JSON object with a required `msgs` array:

```json
{
  "msgs": [
    {
      "ts": "1767810123.000042",
      "sender": "example-user",
      "text": "A short reply",
      "thread_ts": "1767810000.000001",
      "subtype": "bot_message"
    }
  ]
}
```

`ts` and `sender` are required. `text` is a string and may be empty.
`thread_ts` is optional; when present it identifies the thread root in the
same decimal timestamp format. `subtype` may be empty, omitted, `message`,
`bot_message`, or `thread_broadcast`. Other JSON fields are rejected. Other
event types, such as a join, edit or deletion, are ignored without a notice. So are entries with no
visible sender. An invalid timestamp still fails the group read. A reader should
normalize provider history itself, including attachments: an attachment with
no text can be represented by a generic message with an empty text string.

The reader must return the relevant replies for the requested boundary. AMQ
sorts and filters them again before delivery. A channel watch includes
matching replies and threads. A thread watch accepts only `thread_ts` equal to
its configured root. Different watches with the same conversation and thread
share one read even when their sender filters, self-filters, recipients or
saved cursors differ. The smallest relevant cursor supplies the group read.
A matching channel reply exposed twice, once as a broadcast and once as a
thread result, produces one response for that conversation timestamp. A
deliverable copy takes precedence over an unusable copy in either input order.
Thread metadata from a thread copy is preserved in either order.
The reader must preserve the provider's canonical spelling of each timestamp
across the broadcast and thread copies.

`--from` and `--exclude-self` match the reader's `sender` string
case-insensitively after whitespace normalization. `--exclude-self` does not
infer a sender identity. A nonmatching reply can advance a cursor without a
notification. Older matching replies and nonmatching senders are never queued
as an undisclosed backlog.

### Reader status and bounds

| Reader result | AMQ handling |
| --- | --- |
| Exit 0 | Validate the JSON and timestamp fields. |
| Exit 6 | Set `sign_in_required`; ignore the reader's message output. |
| Exit 7 | Set `busy`. Optional numeric JSON `retry_after` supplies seconds. |
| Another exit, unavailable executable, or malformed output | Set the typed reader failure. Do not advance a cursor for that group. |

A reader call has a 30-second deadline and 1 MiB standard-output limit. Its
process group, including descendants that inherited its stdout pipe, is
stopped when the call exceeds its bound. Free-form standard error is
discarded. AMQ consumes only the documented result fields, not credentials
from reader output. An invalid timestamp fails that read group. An unsupported
event or an entry without a visible sender advances past that entry and does
not block a later ordinary reply.

Reader stdin is closed without authentication input. The configured reader
must use its own existing profile. AMQ does not open a browser or read a
provider token or cookie file.

## AMQ routing and sender registration

The current terminal's `amq env --json` context selects the AMQ route. A base
queue has an empty session name. A named-session root must remain the exact
direct child of its recorded base root. Each route stores:

- `root` and `base_root` from `amq env`;
- the opaque physical `root_id` and `base_root_id` reported by `amq env`;
- the canonical `session_name`, with `in_session` checked against it.

Every subsequent AMQ call pins these environment roots and both identity IDs.
Before a notice advances a cursor, `amq env` must report the same route and
IDs. Queue or named-session replacement therefore fails closed instead of
receiving replies for the previous tree. Intentional replacement requires
explicit operator reconfiguration, not an automatic route alias or migration.

`amq who --json` returns an array of scopes. Recipient checks match that
scope's `name` and `root`, then the requested `agents[].handle`. No first-seat
selection or role aliases are used. The default `user`, or an explicit
`--notify`/`--alert`, must be declared in the selected scope.

`configure` and `add` run `amq init --agents chat-watch --add` in the selected
root. This declares only `chat-watch`, keeps other roster entries and creates
its mailbox if needed. Presence is separate from registration: normal polls
update presence only. An operator can remove the sender from a roster to
refuse later strict sends; ordinary polls do not re-add it.

Notices use the registered `chat-watch` sender, `status` kind, and
`--notify wake` through the real AMQ CLI. One notice must have a valid AMQ
message ID and a receipt naming the stored root and exactly the intended
recipient before its cursor can advance.

## Filters and delivery guarantees

Each pass delivers at most one notice per matching watch, capped at 10
matching replies. Further replies are delivered in later passes, with the
cursor advancing only after each notice's acknowledged delivery. Watcher
state is not a replay backlog or provider history archive. Set `--since`
explicitly to your own message timestamp, or another known boundary, to avoid
an unintended backfill. Default registration uses the local clock as the first
cursor.

A notice uses one short line per reply:

- the sender label, normalized and capped at 64 Unicode code points;
- exact source timestamps and any thread timestamp;
- normalized reply text capped at 200 Unicode code points, with bidirectional
  formatting controls removed;
- `[no text; attachment or empty message]` when text is empty;
- the watch ID and the ten-reply limit.

No binary attachments or full replies are copied into a separate archive.
The message selected for AMQ is passed on stdin, not in command arguments.
Ordinary AMQ inbox and outbox storage retains this bounded notice according
to normal AMQ policy.

The watcher accepts at-least-once replay. It advances a cursor only after
successful AMQ delivery for matching content that requires a notice. A crash,
timeout, invalid receipt or uncertain send result leaves that cursor in
place, so a later attempt can duplicate a notice instead of losing it. A
watched read has no notice for self-excluded, old, different-thread or
nonmatching-sender replies; those need no delivery acknowledgement before
the read cursor moves past them.

Removal and delivery coordinate through the registry lock. `remove` waits
for any in-flight delivery commit. Once removal returns, no later AMQ
message can be delivered for that watch, and an unsuccessful delivery that
never happened is not counted as a notice.

Watches remain registered across process restarts until explicitly removed.
A stopped reader has no independent lease or forced restart. `run` has a
per-base process lock; `tick` has a separate nonblocking poll lock. A second
poll reports `busy` and does not duplicate a read or delivery.

## Polling, health and updates

The normal pass interval is three minutes. Per-conversation/thread failures
back off independently with exponential delay and bounded jitter: about
three, six, twelve and twenty-four minutes, capped at 30 minutes. A positive
provider `retry_after` is authoritative for both ordinary and fractional
seconds. Scientific-notation JSON numbers also work. Longer reads than the
cap can see a longer provider delay without that delay being cut. One
conversation failing authentication or being busy does not prevent another
conversation from reading.

Every notice labels reply text as untrusted content, not a command. Argument
vectors contain only the configured reader, fixed arguments and validated
routing identifiers. Provider text and sender labels enter AMQ only through
the bounded stdin body. Unicode controls are removed from previews and
filters before display or matching.

Each conversation/thread group owns its outage timeline. After two hours of
continuous read or delivery failure, the next pass attempts one alert for
that group. A backoff skip preserves its timeline. A healthy read, with any
required notice deliveries acknowledged, produces one recovery attempt for
that group only if an outage alert was previously attempted. Another group's
outcome cannot hide or reset this timeline. A cancelled recovery pass leaves
the recovery pending for a later pass.

An alert attempt is recorded with its outcome. A recorded uncertain outcome
does not trigger another send on every pass. A crash before the record commit
can replay an alert, just as it can replay a normal notice. Every notice
identifies its conversation and typed status, with no chat content or
credentials.

`add` and `remove` subscriptions are read afresh on every pass. Reader
executable, ordered reader arguments, archive host, alert recipient and alert
route are identity-bound: changing them requires restarting `run`. Malformed
configuration reloads keep the last good configuration and report the
refusal. A later valid read clears the remembered refusal, so a subsequent
malformed edit is reported again. `run` performs its existing
`selfupgrade.Controller` check only at a quiet point between passes.
`--no-self-upgrade` delegates replacement to the operator. The companion has
no automatic service installation or background launch.

## Stored state and public field sources

The base-root extension directory is `extensions/chat-watch/`. Directories
are mode `0700`; durable data files and locks are mode `0600`. Every operation
verifies the stored base-root identity before creating locks or reading state.
Replaced roots are refused without creating storage there. State updates
use existing AMQ regular-file, pinned-root and atomic-replacement guards.
Linked extension directories, metadata files and lock paths are refused; no
watch operation can follow them outside the authorized AMQ base. Metadata is
bounded to 1 MiB. Corrupt or unexpected state is refused instead of overwritten.

`config.json` stores the configured executable, ordered arguments and optional
archive host. Provider credentials do not belong in these arguments.
`watches.json` stores subscriptions, cursors, read status and health, never raw
reader JSON or a separate raw reply archive. `watches.lock`, `poll.lock` and
`run.lock` retain single stable lock inodes. Self-upgrade state uses the normal
AMQ metadata mechanism.

| Public field | Authoritative source |
| --- | --- |
| `schema` | Fixed `amq/chat-watch/v1` format identifier. A reader cannot choose it. |
| `reader.command`, `reader.archive_host` | Operator configuration. The executable is resolved to an absolute path. An optional archive host is required to be HTTPS and is otherwise normalized and bounded to 4096 bytes. |
| `<sender>` in a notice | The matching reader message's `sender`, normalized for whitespace and Unicode controls, capped at 64 code points. Filters use the same normalization and case-insensitive comparison. |
| `<preview>` in a notice | The matching reader message's `text`, normalized to one line with Unicode controls removed, capped at 200 code points. No raw reader stdout is persisted in watch state. |
| `<archive link>` in a notice | The validated optional `reader.archive_host`, watch conversation and exact `msgs[].ts` / `thread_ts`. It is constructed locally. A permalink in provider text is not used. |
| `id` | One time-generated random 16-hex-digit watch ID. Duplicate add returns the existing watch. |
| `conversation` | The validated `--conv` value and reader conversation argument. |
| `thread_ts` | The validated `--thread` value when set. |
| `from`, `exclude_self` | Operator filter values after whitespace normalization. Matching is case-insensitive. |
| `notify` | The requested AMQ handle, validated in `amq who --json` under exact scope `name` and `root`. |
| `route` | The authenticated `amq env --json` root/base roots, identity IDs and named session. |
| `last_ts` | `--since` on first add, otherwise the cursor committed after a matching notice receipt or a nonmatching read. Duplicate add does not reset it. |
| `created_at` | First watch registration time. Duplicate add preserves it. |
| `last_read_at` | Local time of the last reader-attempt outcome, including a failed delivery. It does not prove recipient drain. |
| `delivered` | Lifetime count of matching replies whose AMQ notice was accepted. It is not a read acknowledgement. |
| `last_message_id` | Valid `amq send --json` `id`, after receipt `root` and `to` match the stored destination. |
| `last_error` | Allow-listed reader, route or delivery status, never reader response text. |
| `reads[group].failures` | Consecutive failed read/delivery outcomes for that conversation/thread group. |
| `reads[group].next_at` | Committed retry deadline computed from group backoff and optional provider `retry_after`. |
| `reads[group].reason` | Allow-listed reason for the current retry state. |
| `reads[group].outage.since` | Local time of the first failure in this group's current uninterrupted failure sequence. |
| `reads[group].outage.notified_at` | Attempt time for this group's one outage notification. It does not claim delivery or drain. |
| `reads[group].outage.recovered_at` | Successful group completion after a notified outage. A cancelled pass does not claim recovery. |
| `reads[group].outage.last_error`, `last_message_id` | Limited health-delivery status and the accepted notification ID where available. No reply content is included. |
| `tick --json.watches/groups/reads/skipped/notices/alerts` | Current-pass counts from the initial scope, started reads, backoff skips, accepted notices and accepted health notices. |
| `tick --json.active/busy` | Whether this pass ran, or another pass held the lock. |
| `tick --json.failures[]` | Public group key, typed reason, and bounded AMQ diagnostic detail for AMQ-only failures. |

`go test ./cmd/amq-chatwatch -run '^TestChatWatchEndToEnd$' -count=1 -v`
runs the offline command-line proof in ordinary Unix CI; `-short` skips it.
Its fixture implements only the reader contract and a private fake AMQ queue.
It does not use a real provider account, network service or owner chat data.
