# amq-bridge

`amq-bridge` is the companion cross-host courier. It is separate from the
local `amq` binary and does not open a listener or synchronise Maildirs.

The signed envelope and local Maildir apply path are
[the bridge protocol ADR](../../docs/adr-bridge-protocol.md). Every hop uses
the same `ApplyEnvelope` commit. Install the binary from the matching
`amq-bridge_*_{linux,darwin}_{amd64,arm64}.tar.gz` release asset, or from
the Homebrew `amq` formula. See [INSTALL.md](../../INSTALL.md).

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

`amq peer pair --confirm-fingerprint <26-char> --allow-in <handles> '<line>'`
execs `amq-bridge peer add` and prints the local line. The pin is not
written until the fingerprint matches. Agents do not run `peer add`,
`peer remove`, or `peer pair`.

`amq-bridge up` is the singleton supervisor: it refuses an empty v3 ledger
beside a non-empty Maildir, holds `bridge/up.pid`, watches `bridge/tx/`,
and reprints `status` on a jittered timer. `--ensure` prints the launchd
plist. `discard --peer P --id ID` logs a discard fact and drops the owed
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
`--allow-source-host` is only an exact routing allowlist and does not
authenticate the peer. The receiver verifies the Ed25519 signature before
applying an envelope.

## Manual file apply (recovery)

This is a manual/recovery path, not the peer-exchange class. There is no public
locker. Publish one complete JSON `internal/bridge.Envelope` as a
hash-named regular file under the ignored local queue path
`<AMQ root>/bridge/drop/new/<object_sha256>.envelope`, then run:

```sh
amq-bridge apply-file \
  --root "$AM_ROOT" \
  --file "$AM_ROOT/bridge/drop/new/<object_sha256>.envelope"
```

The command reads only that regular, non-symlink file. It loads the local
`bridge/host-id` and the trusted public key at
`trusted/<source_host>` (the generation is taken from the envelope's
`key_generation` field and must match the trusted record), verifies the v2
Ed25519 signature
and payload digest, requires the `dest_alias` host to match the local host-id,
and then routes through [the transfer ledger](../../docs/adr-bridge-protocol.md#transfer-ledger) into the same `ApplyEnvelope` Maildir path the courier uses. It
prints and durably records a `destination_maildir_committed` receipt under
`<AMQ root>/bridge/receipts/`. Repeating the same file is an idempotent
replay; the same transfer key with a different payload is a conflict
(`transfer %s refused: transfer_conflict (committed result for this key
belongs to a different payload)`); a transfer with unknown ledger history is
refused as `uncertain` without a receipt.
The command consumes only files directly under `bridge/drop/new/`.
`bridge/drop/tmp/`, `*.part` files, symlinks, unsigned or forged envelopes,
foreign destinations, and files outside `bridge/drop/new/` are rejected. The
same recovery command can run on either host. Run
`scripts/amq-bot-envelope-hop-probe.sh` to sign a drop file; set
`AMQ_BOT_ENVELOPE_HOP_THREAD` when the payload must keep an existing opaque
thread id.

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
after it verifies that receipt. Peer exchange never uses `sent/`; that
directory is HTTPS-only.

For a config-only peer submit, enqueue one AMQ message on stdin:

```sh
amq-bridge enqueue --config FILE --dest-alias host-b/agent
```

When the destination host is a pinned v3 peer, `enqueue` signs a v3 record
into `bridge/tx/<peer>/`. An unpinned destination falls back to the HTTPS spool
`bridge/outbox/<handle>/new/`, which is deprecated and will be removed; pin the peer
with `amq-bridge peer add` to keep using v3 peer exchange. Prompt-driven callers must not pass
`--root`, `--rendezvous`, `--me`, `--spool`, or any extra argument. Use
[`scripts/amq-bridge-bot-enqueue.sh`](../../scripts/amq-bridge-bot-enqueue.sh)
for a fixed-argv wrapper; it reads `AMQ_BRIDGE_ENQUEUE_CONFIG` and refuses a
missing, symlinked, or non-0600 config before reading stdin.

## Wake ring

`amq-bridge ring` is deprecated and will be removed; there is no replacement.

It is a content-free doorbell. The contract is
`adapter <handle> <pending>`: exit 0 accepted, nonzero deferred. The
adapters never receive message bytes.

- `grokbot` POSTs `{"handle","pending"}` to the URL in a mode-0600 JSON
  file `{"url","key"}`. The key is sent as `Authorization: Bearer <key>`
  and as `X-AMQ-Ring-Key`.
- `slack` POSTs `{"text":"AMQ mail waiting."}` to the URL in a mode-0600
  JSON file `{"url"}`. The body does not name the handle or the peer.

The adapters decide nothing about timing: the caller, such as `amq wake`
through `--inject-via`, owns when a ring fires. These adapters do not
change TTY `--baseline-existing`.

## Optional HTTPS courier

The top-level `amq-bridge --rendezvous` loop and the unpinned
`amq-bridge enqueue` HTTPS-spool fallback are deprecated and will be removed. Use the v3
peer exchange (`amq-bridge peer add`, pinned `enqueue`, `sync`, `listen`) or
manual `amq-bridge apply-file` instead.

AMQ does not ship a hosted relay. Its outbound spool is:

```
<AMQ root>/bridge/outbox/<source-handle>/new/
```

Place complete AMQ message files there. `amq-bridge enqueue --dest-alias` writes
a sibling `.dest` sidecar next to the spool `.md`, and the courier stamps that
`dest_alias` on the wire (not `--dest-alias` on the courier if a sidecar exists).
After the rendezvous returns the exact `transport_accepted` receipt, this
HTTPS-only spool may archive the file in the sibling `sent/` directory and
write a typed receipt under `<AMQ root>/bridge/receipts/`. This legacy HTTPS
archive rule does not apply to peer-exchange `tx` objects, which wait for a
terminal destination outcome.

One bounded bidirectional cycle on a host uses a **local** receive alias and
a **remote** send alias. Do not poll a foreign dest alias into this root:

```sh
# `relay.example` is an operator-provided placeholder rendezvous URL.
amq-bridge --root "$AM_ROOT" \
  --rendezvous https://relay.example \
  --source-host host-a \
  --source-handle codex \
  --dest-alias host-b/claude \
  --receive-alias host-a/codex \
  --allow-dest host-b/claude,host-a/codex \
  --allow-source-host host-b \
  --mode both --once
```

The rendezvous contract is:

- `POST /v1/transfers` with one `internal/bridge.Envelope`; the response is
  `{"receipt":{"stage":"transport_accepted",...}}`.
- `GET /v1/transfers?dest_alias=<alias>&limit=<n>` with an `envelopes` array.
- `POST /v1/transfers/<transfer_id>/ack` after local apply; the response must
  carry `destination_maildir_committed`.

The receiver allowlist is exact. A polled envelope for another alias, an
unknown envelope field, a digest conflict, or an ACK before local Maildir
commit is rejected. Use v3 peer exchange or `amq-bridge apply-file` instead of
this HTTPS loop.
