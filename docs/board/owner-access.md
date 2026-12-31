# Register owner passkeys

*Guide.*

## Passkey setup

A passkey signs one-way answers and signed Allow on the page. Register it once
per computer account, on any operating system: every board of the account, in
every project, uses the same keys.

```bash
amq-board passkey add [--name NAME]   # create a key in the browser on this computer
amq-board passkey add --address https://my-mac.example.ts.net   # a key for the phone
amq-board passkey list                # name, host, short fingerprint, creation time
amq-board passkey remove NAME
amq-board passkey status [--json]
```

`add` prints a one-time link on a random `localhost` port. The page creates the
key and shows a 6-digit code. Type the code in the terminal: the code comes from
the challenge and the new public key, so a key that another browser made with
the link gives another code. One wrong code, a closed terminal, or two minutes
without a key or a code ends the command and stores nothing. A link takes one
valid key. An invalid attempt does not use the link up. Without `--name`, the
key gets a free name such as `passkey-1`. Add a second key on another device or
a security key as a spare.

`add` and `remove` need an owner terminal: they refuse an agent session, a seat
identity, and input or output that is not a terminal. `list` and `status` only
read. A running board reads the keys for each signature, so a new key works and
a removed key stops without a restart. When no key is registered, the page
names `amq-board passkey add`, and a one-way card says so before the owner
chooses: in the place of its send button it shows the setup command, the
terminal command of the chosen answer, and `Check again`, which reads the
passkey state from the board. Deny and terminal answers work without a key.

The keys are in `~/.amq/passkeys.json` with mode 0600. The file holds public
data only: name, host, credential ID, public key, algorithm, backup-eligibility
flag and creation time. The authenticator keeps the private key. A damaged
file, a symlink, another owner or an open mode is an error that names the path
in the terminal and the board log; it never reads as "no key", and no command
replaces it. Any program that runs as you can change this file. The passkey
protects against accidents and confused agents, not against a program that runs
as you.

The accepted algorithms are ES256, Ed25519 and RS256 with 2048 to 8192 bits. A
key signs only on the page host that created it: `localhost`, or the host of a
private HTTPS address. `list` and `status` show the host of each key.
A passkey in the macOS Keychain from an earlier release is not used: register
once again. AMQ does not read or delete that item.

The registration page and the board use `127.0.0.1` and `[::1]` on one port. A
computer without IPv6 has only the first address, and signed answers work there
too. When another program holds the `[::1]` port, `amq-board serve` and
`amq-board passkey add` refuse to start. After a self-update that gets no IPv6
listener on a computer with IPv6, the board continues and refuses signed
answers until you restart it: one-way cards show the reason and keep their
terminal answer commands, and a gated permission dialog hides its signed Allow
control and keeps a working Deny.

`--address` takes the exact `--proxy-origin` address of a running board of this
account (see [Private HTTPS proxy](service.md#private-https-proxy)); it refuses another
address and names the command to run. The terminal prints the one-time link and
its QR code. The board forwards only that link, and only from its own address,
to the waiting command; it does not store the key. The code, the time limits
and the owner terminal are the same as on this computer. After `add` without
`--address`, the terminal names the command for the phone when a running board
has an address. When a page opens inside another app that has no passkeys, open
the link in Safari or Chrome.

A named option on a one-way-door question needs a passkey assertion. The
passkey prompt is the confirmation: there is no Undo hold after it. One request
carries the signed answer; the server consumes the challenge, verifies the
assertion, and delivers the answer at once, also when the page closes or the
phone locks after the request. Live refresh keeps the row visible while the
prompt is open. The final dispatch checks the current
question, options, route, one-way mark, and key. The signature also covers the
queue, so a signature for one project is refused in another. The server reads
the key again at owner-lock entry and immediately before delivery while still
holding that lock. The board log names the key and its short fingerprint. An
answer is refused when 60 seconds have passed since the challenge was issued:
the passkey prompt and the wait for the lock both count. Wrong origins, relying parties, assertions, digests, replays, and
expired or concurrent challenges write nothing. A repeated request and a lost
connection show as unconfirmed, because the first request can be delivered.
One-way free text is signed as exact bytes.
Ordinary two-way answers, Deny, terminal, and phone paths do not change. This
protects against accidents and page mistakes, not against a hostile process
that runs as you.

The installed `amq` must support `amq thread list --all-sessions --json`. The
board does not scan mailboxes itself or fall back to another source.
