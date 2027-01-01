# Pair AMQ hosts

Pair a server and laptop through a relay or connect two computers directly.
For the transport companion and relay configuration, see
[amq-link](../../cmd/amq-link/README.md).

## Pair a laptop through a relay

Use this when the laptop can make outbound connections but cannot accept
inbound connections. Install matching versions of `amq`, `amq-bridge` and
`amq-link` on both computers. The relay operator must
[enable the server as an issuer](../../cmd/amq-link/README.md#allow-invitations).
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
   the [manual link reference](manual.md#manual-link-reference).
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

For manual administration see the [manual link reference](manual.md#manual-link-reference).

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
