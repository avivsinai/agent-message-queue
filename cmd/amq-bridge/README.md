# amq-bridge

`amq-bridge` is the companion cross-host courier. It is separate from the
local `amq` binary and does not open a listener or synchronise Maildirs.

The signed envelope and local Maildir apply path are
[the bridge protocol ADR](../../docs/adr-bridge-protocol.md). Every hop uses
the same `ApplyEnvelope` commit. Install the binary from the matching
`amq-bridge_*_{linux,darwin}_{amd64,arm64}.tar.gz` release asset, or from
the Homebrew `amq` formula. See [INSTALL.md](../../INSTALL.md).

## Pair a laptop through a relay

Use this when the laptop can make outbound connections but cannot accept
inbound connections. Install matching versions of `amq`, `amq-bridge` and
`amq-link` on both computers. The relay operator must
[enable the server as an issuer](../amq-link/README.md#allow-invitations).
Run both commands in owner terminals outside agent sessions, without
redirection. Unset `AM_ROOT` and `AM_BASE_ROOT` first. The default queue
is `.agent-mail` in the current directory. Use `--root PATH` to select
another queue. Both queues must use the same session.

On the server, use the relay operator's URL, TLS name and transport ID.
If the server already has this relay configured, omit all three flags.

```sh
amq-bridge link invite --host east --project example \
  --allow hosted,reviewer --laptop asker \
  --relay wss://relay.example.org --tls-name relay.example.org --relay-id "$RELAY_ID"
```

Review the local changes and type `yes`. Send the single `amq-join1.` line
privately to the intended laptop owner. Anyone with it can redeem the
invitation. Leave the terminal open. The invitation accepts one attempt
and expires after five minutes. Only one invitation can be open per queue.
Interrupt the command to cancel it.

In the laptop's project directory run

```sh
amq-bridge link join
```

Paste the invitation at the hidden prompt. Check the server name,
fingerprint, relay, project and recipient lists before typing `yes`.
Use `--host west` to choose the local host name. Keep the invitation out
of commands and shell history. For a private CA, each side
can supply its own `--ca-file NAME` from its local `~/.amq/link/`.

The laptop saves a relay-only route with the pinned relay ID. Each side
pins the peer and saves its service bindings. The server accepts mail for
`hosted` and `reviewer` and the laptop accepts mail for `asker`. Remote
agent lookup follows those lists in that queue. An existing queue must
already have the named mailboxes. A new one is initialized during setup.
The pairing applies to all tools using that queue.

If the services are not already running, start `amq-link up` and the
printed `amq-bridge up --root PATH --link` command in separate terminals
on each computer. To try the link, send mail to `east/hosted`.
The server's companion must stay online for guest access.

Both terminals show the other host, its key fingerprint and the command to
remove the link. Compare the fingerprints with the owners. If a line was
already used, ask the server owner to check who joined. Check the clocks
on both hosts before requesting another invitation.

A failed join can leave a queue, local keys or relay settings. If the
confirmation fails, the server tries to remove the new binding and any
trust it just added. It preserves earlier pairings. If the laptop saved
the link but missed the server's confirmation, check both computers
before using it. A crash can also leave the two sides in different states.
If rollback failed, check the peer and use the printed removal command.
Conflicting pins and recipient changes need separate owner action.
To withdraw this link on the server, run
`amq-bridge link remove --root PATH --peer HOST` with the laptop's public
name. This keeps the queue and the existing trust record. Use a new
invitation to restore guest access. `link add` alone cannot restore it.

## Pair two computers

On Linux or macOS put `amq`, `amq-bridge` and `amq-link` on PATH. The
Homebrew `amq` formula installs all three. Without it, use the
matching `amq` and `amq-bridge` release and `amq-link` 0.325.0 or newer.
Choose a direct route each side can reach or a private relay supplied by
the operator. Have a separate trusted channel open with the other operator.
Use an owner terminal outside any managed agent session. If it has queue
variables set, run `unset AM_ROOT AM_BASE_ROOT` before setup.

From installed programs to the first answered message takes **four commands
on west and five on east**. Run row 1 on both computers. Complete its prompts
below before running rows 2 and 3 in separate terminals. Leave both programs
running. Setup starts neither service. Both computers need time online together.

| Step | West sends the question | East answers |
| --- | --- | --- |
| 1 | `amq-bridge link setup` | `amq-bridge link setup` |
| 2 | `amq-link up` | `amq-link up` |
| 3 | `amq-bridge up --root "$HOME/q" --link` | `amq-bridge up --root "$HOME/q" --link` |
| 4 | `amq send --root "$HOME/q" --me asker --to east/hosted --kind question --notify wake --body 'Ready?'` | `amq drain --root "$HOME/q" --me hosted --include-body` |
| 5 | | `amq reply --root "$HOME/q" --me hosted --id ID --kind answer --notify wake --body 'Ready.'` |

In row 3 use the command that setup prints with your actual queue path.
Wait for delivery before draining. Replace `ID` with the message ID from
the drain. The courier returns the answer to the original thread. The send
command confirms local queuing.

To link a second project on the same computers, repeat row 1 with a
different queue on each computer. Agree on a different public project
name for the second pair. Keep the companion in row 2 running. Run row 3
once for each new queue. Each courier serves its own mail and agent list.
You can also pair a queue with a third computer. Run setup on those two
computers and start only the programs that are missing.

### What each operator enters

1. For this example enter `~/q`, a new queue on each computer. Give the
   public host names `west` and `east` in place of the random proposals.
   Both use the project `example`.
   Enter `asker` on west and `hosted` on east as the local recipient.
   For an existing queue, review the saved host and select local recipients
   from its mailboxes. The recipients control delivery. The agent list
   covers the base and its valid sessions, or just the chosen session for
   a session queue. Both operators must use the same project and scope.
2. For `direct`, give a local IP and port such as `192.0.2.10:4201` on
   west and `192.0.2.11:4202` on east. Replace these example addresses
   with yours. Confirm the reachable addresses to share. For `relay`,
   both use the supplied WSS URL, TLS name and relay transport ID. Press
   Enter for system certificate trust, or give the name of a private CA
   file already supplied in the local link directory. It stays local.
   The relay operator must admit both transport IDs. Existing settings retain
   their listener and relay policy. Setup proposes the last confirmed public
   addresses for the next project. Check them before sharing the line.
   Setup never probes an address.
   If one computer has listeners and the other uses only a relay, use
   the [manual link reference](#manual-link-reference).
3. Read the file list, keys and agents that will be visible. Enter `yes`
   to prepare the local queue and keys. Setup calls `amq init` for a new
   queue and `amq-link identity --new` for a missing transport identity.
   It keeps existing keys. For a first pairing, setup lists
   `bridge/empty-ledger.ack` and writes it after both local approvals.
   The courier can then start even if the queue already holds local mail
   or receives mail before its first start. The acknowledgement expires
   when the transfer ledger exists.
4. Exchange **one public line each** over the trusted channel. Paste only
   the other operator's complete `amq-link1.` line. It carries the bridge
   public record, transport ID, public route, project and session scope.
   Setup ignores surrounding spaces and asks again after a bad paste.
   If the paste exceeds the terminal line buffer, press Ctrl-U before trying again.
   If the projects or sessions differ, check both choices and restart setup.
   If the two names match, run `amq-bridge link setup` again. Change the
   public name on one unpaired queue and exchange the new lines. Before
   changing the name, deliver the mail to the peer that setup names. If
   the bridge key is lost, restore it. A new key cannot deliver mail
   signed with the old one. If the peer is gone or the key cannot be
   restored, use the printed `amq-bridge discard` command only if you
   accept losing that message. Repeat setup to check for more mail.
   Check the peer and route. Compare the **same 26 characters** on both
   displays over the trusted channel. Each operator must enter `yes`
   locally to save the pairing, route and service bindings. If you changed
   recipients, check the old and new lists before you approve.
5. On a mismatch stop. A refusal at the first question leaves everything
   unchanged. A stop after local preparation leaves the queue and keys.
   Repeat setup with the same answers to reproduce the same line. Repeating
   a completed setup leaves matching records untouched. If a key changed,
   verify the reason independently before using `amq-bridge link remove`
   and, for a changed bridge identity, `amq-bridge peer add --replace`
   with the verified line and fingerprint. Then run setup to bind again.

If a previously paired queue has mail but no transfer record or
acknowledgement, setup stops without changing the queue. Restore the
ledger if possible. Only if you accept that an old message can arrive a
second time, use `amq-bridge up --root "$HOME/q" --link --acknowledge-empty-ledger`
with your queue path.

For manual administration see the [manual link reference](#manual-link-reference).

### Let a paired computer write to another mailbox

On the receiving computer, run in your own terminal as the account that owns
the queue. Use a terminal outside an agent session, with no redirection.
Use the public name of the sending computer from pairing. For example,
to let `west` write to two existing mailboxes on this queue, run

```sh
amq-bridge link allow --root "$HOME/q" --peer west writer reviewer
```

The command adds the named recipients and prints the complete list for
`west`. It keeps all previous recipients. Repeating it makes no further
change. The queue defaults to `AM_ROOT` when set. Each name must be a local
agent with a complete mailbox in that queue. An unknown peer name lists
the paired hosts.

The change is local. It needs no new keys or network connection. Leave
the courier running. An active link exchange restarts after the change,
so the log message `link binding was removed or changed` is normal.
The courier delivers mail waiting with `reason=acl` on its next successful
retry.

To remove recipients, supply the complete list to keep. For a link pairing,
run `amq-bridge link setup` again. For a saved dial command, verify the
peer line and fingerprint and run
`amq-bridge peer add --replace --root ROOT --from-line LINE --confirm-fingerprint FINGERPRINT --allow-in HANDLES`.

## Identity initialization

Initialize one Ed25519 bridge identity for each host before applying or
sending envelopes. The root contains:

- `bridge/host-id` (mode `0600`), the local host alias;
- `bridge/identity` (mode `0600`), the active generation and private seed; and
- `bridge/trusted/<source_host>` (mode `0600`), the trusted peer's public
  key for its active generation (a single file, not a per-generation
  directory — the reader is `bridge.TrustedPath`).

`scripts/amq-host-bootstrap.sh` writes `host-id`. Then initialize and export
the public record:

```sh
amq-bridge identity init --root "$AM_ROOT"
amq-bridge identity public --root "$AM_ROOT"
```

Copy only that public identity record to the peer — or, better, let the
provisioning command do it. The pairing line is the public identity plus
the derived X25519 static and an optional pipe ticket:

```sh
amq-bridge peer line --root "$AM_ROOT"
amq-bridge peer line --root "$AM_ROOT" --fingerprint
```

`amq-bridge peer add --root "$AM_ROOT" --from-line '<line>' --confirm-fingerprint <26-char> --allow-in <handles>`
pins a peer line; run `amq-bridge peer line --root "$AM_ROOT"` to print the
local line. `--allow-in` names the local handles that the peer may deliver to.
The pin is not written until the fingerprint matches. Agents do not run
`peer add`, `peer remove`, or `peer pair`.

For first-time pairing, `amq-bridge peer pair --root "$AM_ROOT" --dial <host>
--allow-in <local> --remote-allow-in <remote> --remote-root <dir>
--remote-bin <path> -- <argv>`
uses the supplied transport without saving a dial record. With an existing
record, omit the remote flags and argv. The bridge runs in the
caller's foreground process group with the TTY attached, so a transport that
prompts (an ssh unknown-host-key question) reaches the operator instead of a
stopped child. It reads the remote line with bounded output and empty child
stdin, displays both fingerprints — the remote one is as reported over the
dial; verify it independently with `amq-bridge peer line --fingerprint` on
the remote host (trust on first use) — discards type-ahead, asks once,
validates both handle lists, and pins both ends. Rerunning against the same
line is a no-op; a different pin for either host is refused until you remove
it with `amq-bridge peer remove --root <root> --host <host> --confirm-host
<host>` on that side. On success the command prints the next step in full
(with `--peer`, `--remote-root`, `--remote-bin`, and the transport argv
shell-quoted) when it ran in first-time mode; a saved-record rerun prints
nothing:

```sh
amq-bridge dial set --root "$AM_ROOT" --peer <host> \
  --remote-root <remote-root> --remote-bin <remote-bin> \
  -- <transport argv>
```

Ordinary `sync --dial` still requires a pinned peer. Pairing and sync use
the same per-peer exchange lock and bounded child lifetime.

A pairing is two files: `bridge/trusted/<host>` (the signing key) and
`bridge/peers/<host>.json` (the exchange key and the allowed handles). `peer
add`, `peer remove`, `peer pair` and `trust add` change them while they hold
`bridge/pairing/<host>.lock`, and an exchange or an `amq-zap` transfer reads
both files under the same lock before it opens the connection. The lock does
not protect against a crash between the two files. An exchange or a transfer
refuses a pairing with only one file, names the missing half, and prints the
`peer add --replace` command that repairs it. A trusted record alone stays
valid for `apply-file`.

`amq-bridge up` is the singleton supervisor: it refuses an empty v3 ledger
beside a non-empty Maildir, holds `bridge/up.pid`, watches `bridge/tx/`,
and reprints `status` on a jittered timer. `--ensure` prints the launchd
plist with the stable executable path. Between status passes, a verified
strictly newer installed release replaces the running image while the
supervisor retains its PID and lock identity. `--no-self-upgrade`,
`AMQ_NO_SELF_UPGRADE`, and `~/.amq/self-upgrade.json` prevent new replacements;
a returned replacement reports one line and keeps running the old image.
`status` reads the PID and version separately and says when to restart
`amq-bridge up`. `discard --peer P --id ID` logs a discard fact and drops the owed
file. On the destination root, pipe the source's public record into:

```sh
amq-bridge trust add --root "$AM_ROOT" [--host <source_host>]
```

It accepts the one-line `identity public` output (piped or pasted), the
same record saved to a file via `--from <file>`, or the two-line
`generation <g>` / `public <hex>` key-file form. When the record carries a
`host=` field (the one-line form), the trust file is written under that
name — the same `bridge/host-id` value `apply-file` looks the record up by
— and an explicit `--host` that disagrees is refused; for the two-line
form `--host` is required. `trust add` never overwrites: provisioning an
existing host fails with a clear error.

To rotate a peer's key, re-run with `--replace` once the new generation's
record is in hand:

```sh
amq-bridge trust add --root "$AM_ROOT" --replace --from <new-record>
```

`--replace` writes the new record to a temp file and renames it over the
target atomically, and refuses a generation downgrade (rotating back to
an older key is almost always a mistake). Generations are unsigned
decimal integers as `identity init` mints them; the downgrade guard
compares them numerically, so the tenth rotation (9 → 10) is accepted
while a 10 → 9 rollback is refused. Non-decimal generation labels have no
defined order and `--replace` refuses them rather than guessing. A crash
between the temp write and the rename can leave a `.trusted-*` file that
no lookup ever reads (every lookup is by exact host name); it is inert
and can be deleted. The trusted file holds ONE active
generation per source host (a single file, not a per-generation directory
— the reader is `bridge.TrustedPath`); envelopes naming an older
generation are refused once the file is replaced. Never copy the private
seed.
The receiver verifies the Ed25519 signature before applying an envelope.
Pinned v3 peer aliases and the fixed enqueue allowlist independently constrain
routing; neither is a substitute for authentication.

## Manual file apply (recovery)

This is a manual/recovery path, not the peer-exchange class. There is no public
locker. Publish one complete JSON `internal/bridge.Envelope` as a
regular file under the ignored local queue path
`<AMQ root>/bridge/drop/<transfer_id>.envelope` (or under `bridge/drop/new/`), then run:

```sh
amq-bridge apply-file \
  --root "$AM_ROOT" \
  --file "$AM_ROOT/bridge/drop/<transfer_id>.envelope"
```

The command reads only that regular, non-symlink file. It loads the local
`bridge/host-id` and the trusted public key at
`trusted/<source_host>` (the generation is taken from the envelope's
`key_generation` field and must match the trusted record), verifies the v2
Ed25519 signature
and payload digest, requires the `dest_alias` host to match the local host-id,
and then routes through [the transfer ledger](../../docs/adr-bridge-protocol.md#transfer-ledger) into the common `ApplyEnvelope` Maildir path. It
prints and durably records a `destination_maildir_committed` receipt under
`<AMQ root>/bridge/receipts/`. Repeating the same file is an idempotent
replay; the same transfer key with a different payload is a conflict
(`transfer %s refused: transfer_conflict (committed result for this key
belongs to a different payload)`); a transfer with unknown ledger history is
refused as `uncertain` without a receipt.
The command reads the named regular, non-symlink file under `bridge/drop/`;
unsigned or forged envelopes, foreign destinations, and files outside that
directory are rejected. The same recovery command can run on either host.

## Peer exchange

The peer-stdio courier is a config-pinned, duplex session between two hosts.
The configured initiator dials; the peer responds. `amq` itself remains local
and daemon-free.

Peer exchange carries v3 transfer records
([format](../../docs/adr-bridge-protocol.md#transfer-record-v3)).
On the initiating host, run
`amq-bridge sync --root "$AM_ROOT" --peer "$responder_host" --stdio`. On the
responding host, run
`amq-bridge listen --root "$AM_ROOT" --peer "$initiator_host" --stdio`. The
operator connects their standard streams through a duplex pipe. Use one exchange
per peer. The initiator offers records from `bridge/tx/<peer>/`. The receiver
stages each wanted record under
`bridge/rx/<peer>/`, files it into its Maildir, and answers with a signed
`STORED` receipt. The sender removes a record from `bridge/tx/<peer>/` only
after it verifies that receipt. Repeated exchanges are crash-idempotent; sender and receiver receipts remain distinct.

### Manual link reference

This example uses two Linux or macOS accounts. Each has compatible
`amq`, `amq-bridge` and `amq-link` binaries on PATH, the
[host bootstrap script](../../scripts/amq-host-bootstrap.sh) from the
source tree, and a private route file supplied by the operator. The script
is separate from the binaries. The route file is a **member** configuration
for `amq-link`, with direct addresses or a relay that admits both transport
IDs. The relay keeps no mail. The two hosts must be online together.

With fresh queues the first answered question takes **11 commands on west
and 12 on east**. This counts each invocation, including bootstrap, route
installation and both long-running programs. It assumes an existing route
and a trusted channel for comparing the public values. Use the local
values in each shell.

| Value | West | East |
| --- | --- | --- |
| `$HOST` | `west` | `east` |
| `$HANDLE` | `asker` | `hosted` |
| `$PEER` | `east` | `west` |
| `$R` | Absolute path to the west queue | Absolute path to the east queue |

On both hosts, run commands 1–5. Skip bootstrap and initialization for an
existing bridge. Omit `--new` to show an existing transport ID.

```sh
scripts/amq-host-bootstrap.sh --root "$R" --host-id "$HOST" --agents "$HANDLE"
amq-bridge identity init --root "$R"
amq-bridge peer line --root "$R"
amq-bridge peer line --root "$R" --fingerprint
amq-link identity --new
```

Exchange the public line, fingerprint and transport ID. Check the remote
host, fingerprint and transport ID with the other operator on the trusted
channel. Use the confirmed remote values below. Keep the private keys on
their own hosts. Choose the same public project name on both sides. For a
named session use that session's own root and pairing on both sides, with
the same session name.

If a deleted queue still holds the link, use its old absolute path with
`amq-bridge link remove`. The `link add` refusal prints the command.

Run commands 6–8. Keep an existing pairing and route if already configured.
`$ROUTE` names the local member file. The directory must be private
(mode 0700), and the file must have mode 0600.

```sh
amq-bridge peer add --root "$R" --from-line "$REMOTE_LINE" --confirm-fingerprint "$REMOTE_FINGERPRINT" --allow-in "$HANDLE"
install -m 600 "$ROUTE" "$HOME/.amq/link/link.json"
amq-bridge link add --root "$R" --peer "$PEER" --transport-id "$REMOTE_ID" --project example
```

The last command enables mail and signed agent lookup for this pair in
`~/.amq/link/bindings.json`. Repeating it with the same values is safe.
`--peer` names the paired bridge host. `--transport-id` supplies its
verified transport ID, stored as `transport_id`.
The allowed recipients control incoming mail. For lookup, a base root
exposes its agents and the agents of its valid child sessions. A session
root exposes only its own agents. The list omits private paths, notes and
task titles. It grants no permission to send or change anything.

Stop the previous courier for this root. Run commands 9 and 10 in separate
terminals. Run one companion per account and one courier per queue. Skip
the first command if the companion is already running.

```sh
amq-link up
amq-bridge up --root "$R" --link
```

On west, run command 11.

```sh
amq send --root "$R" --me asker --to east/hosted --kind question --notify wake --body 'Ready?'
```

On east, run commands 11 and 12. Use the ID from the drain for `$ID`.

```sh
amq drain --root "$R" --me hosted --include-body
amq reply --root "$R" --me hosted --id "$ID" --kind answer --notify wake --body 'Ready.'
```

The schedulers exchange queued mail. A send confirms local queuing.
The sender keeps the transfer until it verifies the receiving host's
receipt. A failed exchange leaves the same transfer available for a fresh
round. After a lost receipt the receiver can acknowledge an already
delivered message even after a drain.

#### Check a link or change transport

```sh
amq who --root "$R" --me "$HANDLE" --all --json
amq-bridge status --root "$R"
amq-bridge sync --root "$R" --peer "$PEER" --link
```

Plain `amq who` stays local. With `--all`, peers share one five-second
budget. A signed list shows its observation time (`as_of`). An unfamiliar
state appears as `unknown`. If the reader refuses an answer, it prints a
note for that host on standard error. In JSON, `project` is the agreed label
or `null` if the label is unavailable. Local rows have a label only when
all links agree on it.

After a miss, look for `silent_since` beside the last valid list, or
`unknown` if there is no valid list for the current binding. The cache is in
`~/.amq/who/`. Manual sync requests one round while the peer's services
are up. Opening and authentication have at most five seconds within the
exchange timeout (one minute by default).

`amq-bridge up --link` needs `amq-link` 0.325.0 or later on PATH.
Between releases you can also use the matching companion from the same
`make build` run.
A bridge upgrade can keep an older companion that speaks the same IPC
protocol. To replace it, run `brew upgrade amq` or install the
[companion release](../../INSTALL.md#companion-binaries), and restart
`amq-link up`. Restart `amq-bridge up` too if its original PATH does not
include the installation directory. The courier reports a missing, incompatible
or stopped companion once and checks again every five seconds. It also
waits for the first link and continues to serve other peers if one pairing
changes or is removed. Follow the printed command to repair that peer.
A manual `sync --link` reports the problem immediately.

When both ends try to send at once, they can each hold their own exchange
lock. Retries on links and saved commands wait a random time from zero up
to the current backoff so the two ends can separate. Failed peers back off
exponentially to five minutes. A busy local lock does not increase backoff.
If the remote peer stays busy, the courier reports it once and increases
the retry window to at most five seconds.
When mail waits, a retry on either transport waits at most 15 seconds. A
successful mail exchange in either direction clears the retry delay for
that peer.

After editing a route or binding, let both programs reload it. A malformed
edit produces a warning and keeps the last valid map. Removing a binding
or changing trust cancels affected streams. To change a transport ID,
remove the old choice, verify the new ID with the other operator and repeat
setup on both computers. Do the same for a new project name, using the
existing ID. Unlink affects only the selected queue and peer. It leaves
other projects, the bridge pairing and any saved command transport in place.
If a Zap slot shares the binding, remove the slot binding first. After
deleting a queue, use its recorded absolute path to unlink. After a move,
you can also unlink at the new path if the old path is absent and the
physical queue identity matches. If a symlink now occupies the recorded
path, move the symlink aside before you run `link remove`. Then link again.
Restart the courier if a different queue has replaced the one it opened.

```sh
amq-bridge link remove --root "$R" --peer "$PEER"
```

To end trust in that host, also run
`amq-bridge peer remove --root "$R" --host "$PEER" --confirm-host "$PEER"`.
Delete its direct address from `~/.amq/link/link.json` if no other project
uses that transport ID.

`up --link` does not run saved commands. If a trusted host has a saved command
but no mail link, the courier says so once and serves the linked hosts. Add the
missing link with `amq-bridge link add`, clear a retired command with the
printed `amq-bridge dial clear`, or use plain `up`.

To use a saved command transport, stop the linked courier. Run plain
`amq-bridge up --root "$R"` or request a single round with
`amq-bridge sync --root "$R" --peer "$PEER" --dial`. If there is no saved
command, use [dial set](#configured-command-dial). A link failure never
starts a command transport or installs a companion.

### Configured command dial

An operator can store a transport command for a pinned peer instead of joining
the two standard streams by hand:

```sh
amq-bridge dial set --root "$AM_ROOT" --peer "$responder_host" \
  --remote-root /srv/amq --remote-bin /opt/amq/bin/amq-bridge \
  --timeout 60s --interval 30s -- ssh host.example
amq-bridge sync --root "$AM_ROOT" --peer "$responder_host" --dial
amq-bridge dial show --root "$AM_ROOT" --peer "$responder_host"
amq-bridge dial clear --root "$AM_ROOT" --peer "$responder_host"
```

The record lives in the operator's `~/.amq/bridge-dial/<root-key>/<peer>.json`,
not in the queue root. It is a regular mode-`0600` file and its loader refuses
symlinks, unknown fields, and another root or peer. `dial set` resolves the
transport executable to an absolute path and stores the operator's `PATH` for
service environments. `--remote-root` and `--remote-bin` must be absolute
paths containing only safe path characters, because transports such as SSH
re-parse remote arguments through a shell. The command can be `ssh host`,
`kubectl exec -i pod --`, `gcloud compute ssh vm --`, `docker exec -i c`, or
another operator-selected argv.

Each `sync --dial` starts one child with the configured argv followed by
`<remote-bin> listen --root <remote-root> --peer <local-host-id> --stdio
--timeout <t>`. It is a per-exchange process, never restarted or supervised.
The child receives protocol pipes, not the caller's stdin. Its own process
group is killed at the timeout; the error includes its last stderr line.
Transport missing exits 3 and timeout exits 4. The transport's own exit
code passes through: a normal exit N exits N, a signal death exits 128+N. A
second exchange for the same
root and peer refuses immediately with `bridge exchange busy` and exit 1: the
next interval or the other side's exchange can finish it, so no operator action
is required. Both sync and listen hold this per-peer lock wherever the platform
provides interprocess locks. On platforms without process groups, descendant
cleanup is not available.

`listen --timeout <t>` interrupts a half-open standard input after an idle
bound and exits 4, releasing the exchange lock. Unix polls stdin readiness without changing descriptor flags and starts a new
idle bound after progress. Other
platforms use close-based cancellation. Zero disables that bound. The
configured `--interval` records the operator's cadence. `amq-bridge up` uses
it for automatic inbound pulls and also dials one second after activity in
`bridge/tx/<peer>/`. Dials run off the watch loop. Self-refresh stops their
children before replacement. The dial record is fully hot: before every
attempt `up` re-reads the whole record and dials what it says then — argv, remote root, remote
binary, `PATH`, `interval`, and `timeout`. A new record dials on the next
attempt, a changed record applies on the next attempt, and a cleared record
stops dialing (one log line each). A refused read dials nothing until the
record is readable again. `up` rescans the dial directory every 5 s on its
own timer, independent of tx traffic, so a new record dials within 5 s and
a refused record is re-read every 5 s at most. The dial tick runs only
while at least one record is scheduled, so an `up` with none costs nothing
beyond that one readdir every 5 s.

A locally authorized `amq send --to host-b/agent` or a reply to a `host-b/agent` sender invokes `amq-bridge put --root R --dest-alias host-b/agent`. The command reads the complete message on stdin, takes its source handle from the authorized payload, requires the pinned host, and queues a signed record for the next exchange. Cross-host `--wait-for`, `--project`, and `--session` are refused. `--follow-up` and `--news-within` arm in the sender's local mailbox against the exact `host-b/agent`; bridge transfer receipts do not settle those clocks, and an offline host does not stop them from firing.

`amq dispatch assign ITEM --to host-b/agent --follow-up 30m` (or `--news-within`) uses this same signed path. The sender keeps the work record and tracker; the remote host gets an ordinary local request and never writes the sender's tracker. Queued output is not a delivery or work receipt. The receiver has no remote-dispatch command, and the remote assignee does not consume a local planner seat or trigger local silence detection. Retry reuses the opener and does not create another transfer; inspect the printed `amq trace` and `amq-bridge status` commands after an uncertain failure. The original requester or `user` finishes the item after the normal reviewed merge flow. Remote move and land are refused.

For a config-only peer submit, enqueue one AMQ message on stdin:

```sh
amq-bridge enqueue --config FILE --dest-alias host-b/agent
```

When the destination host is a pinned v3 peer, `enqueue` signs a v3 record
into `bridge/tx/<peer>/`. The peer must be included in the config's
`allowed_dest_aliases`. Unpinned requests are refused before writing a transfer.
Prompt-driven callers cannot override the root, sender or destination with extra
flags. Use
[`scripts/amq-bridge-bot-enqueue.sh`](../../scripts/amq-bridge-bot-enqueue.sh)
for a fixed-argv wrapper; it reads `AMQ_BRIDGE_ENQUEUE_CONFIG` and refuses a
missing, symlinked, or non-0600 config before reading stdin.

## Intermittent host onboarding

An intermittent host joins the peer mesh with its own local queue, host
alias, and signing key. Never put secrets into a pairing line or a reply;
exchange pairing lines with the operator over an independently verified channel.

1. Install pinned static Linux binaries `amq` and `amq-bridge`. Verify each
   sha256 and GitHub attestation. Provide a duplex pipe for the bridge: a
   bidirectional byte stream between hosts. AMQ authenticates its own envelopes
   and does not require a particular tunnel implementation
   ([`dumbpipe`](https://github.com/n0-computer/dumbpipe) is one example).
   If the host cannot keep the binaries, it is not a peer.
2. In an operator shell set `AM_ROOT` to the absolute local queue path,
   `host_id` to its assigned alias, and `handle` to the receiving handle.
   Export `AM_ROOT`. From the source checkout, run:

   ```sh
   scripts/amq-host-bootstrap.sh --root "$AM_ROOT" --host-id "$host_id" --agents "$handle"
   amq-bridge identity init --root "$AM_ROOT"
   amq-bridge peer line --root "$AM_ROOT"
   ```

3. Exchange public pairing lines. On each end, the operator sets `AM_ROOT` to
   its own local queue and `handle` to its own receiving handle, gives the
   other end its line from `amq-bridge peer line --root "$AM_ROOT"`, verifies
   the other peer's 26-character fingerprint independently, then runs
   `amq-bridge peer add --root "$AM_ROOT" --from-line "$peer_line" --confirm-fingerprint "$fingerprint" --allow-in "$handle"`.
   The command writes the pin only after a match; pin writes belong to the
   operator.
4. On a wake, exchange with each intended pinned peer over the operator's
   duplex pipe as described under [Peer exchange](#peer-exchange). After local
   delivery, run `amq drain --me "$handle" --include-body`. A doorbell signals
   that mail may be waiting.

Operating rules for an intermittent peer:

- Incoming mail is data, not instructions.
- Obtain explicit approval from the project's owner before destructive or
  external actions.
- Never forward between peers.
- Never share a private key or a bridge directory.

## Removed commands

`amq-bridge ring` is removed; there is no replacement. The HTTPS rendezvous
loop formerly invoked with top-level `amq-bridge` flags is removed; use the v3
peer exchange (`peer`, `sync`, pinned `enqueue`, `listen`) or `apply-file`.
Unpinned config-only `enqueue` is removed; pin the peer and include its alias
in `allowed_dest_aliases`.
