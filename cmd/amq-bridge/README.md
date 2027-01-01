# amq-bridge

`amq-bridge` is the companion cross-host courier. It is separate from the
local `amq` binary and does not open a listener or synchronise Maildirs.

The signed envelope and local Maildir apply path are
[the bridge protocol ADR](../../docs/adr-bridge-protocol.md). Every hop uses
the same `ApplyEnvelope` commit. Install the binary from the matching
`amq-bridge_*_{linux,darwin}_{amd64,arm64}.tar.gz` release asset, or from
the Homebrew `amq` formula. See [INSTALL.md](../../INSTALL.md).

AMQ Core stays local and daemon-free on each host. Cross-host delivery uses
receiver-owned `host/agent` aliases. Project, session, labels, remote paths,
and prompt text never select a queue root, executable, argv, or environment.

The two companion binaries are independent: `amq-bridge` keeps mail identity,
outbox state, recipient access, and delivery receipts. `amq-link` keeps transport
identity, sockets, peer paths, and service bindings. The link never opens a
queue or reads a bridge private key.

## Pair two computers

Install `amq`, `amq-bridge`, and `amq-link` on both computers. On each
computer, run setup from your own terminal rather than an agent chat:

```sh
amq-bridge link setup
```

The wizard asks each operator to exchange one public line over a trusted
channel and confirm the same fingerprint. For a server that invites a laptop,
use the invitation flow below instead.

Setup starts neither service. Start `amq-link up` and
`amq-bridge up --link --root "$HOME/q"` under the account that owns the queue
on each computer. To let the peer write to an additional local agent, grant
that agent explicitly. For example, on the server:

```sh
amq-bridge link allow --root "$HOME/q" --peer laptop writer
```

A local sender can then address `laptop/writer`. `queued_for_exchange` means
the bridge accepted the message for a later exchange, not that the remote
agent consumed it.

Choose [Pair two computers](../../docs/bridge/pair.md#pair-two-computers) for
the complete direct-or-relay path, or
[Pair a laptop through a relay](../../docs/bridge/pair.md#pair-a-laptop-through-a-relay)
when the laptop has no public address. The relay forwards encrypted bytes and
cannot read the signed mail or agent list.

### What each operator enters

The prompt-by-prompt direct and relay choices moved to
[What each operator enters](../../docs/bridge/pair.md#what-each-operator-enters).

## Pair a laptop through a relay

The full invitation flow, relay requirements, and recovery from a failed setup
moved to [Pair a laptop through a relay](../../docs/bridge/pair.md#pair-a-laptop-through-a-relay).

### What each side enters

The host, project, recipient, relay, TLS, and identity prompts moved to
[What each side enters](../../docs/bridge/pair.md#what-each-operator-enters).

### Let the laptop write to a new agent

Recipient grants and retry behavior moved to
[Let the laptop write to a new agent](../../docs/bridge/pair.md#let-a-paired-computer-write-to-another-mailbox).

### Let a paired computer write to another mailbox

The general recipient-grant procedure moved to
[Let a paired computer write to another mailbox](../../docs/bridge/pair.md#let-a-paired-computer-write-to-another-mailbox).

## Identity initialization

Manual `identity init` and `trust add` recovery steps moved to
[Identity initialization](../../docs/bridge/manual.md#identity-initialization).
Interactive link setup normally performs this work for you.

## Manual file apply (recovery)

Signed envelope files, `bridge/drop/`, destination receipts, and `apply-file`
moved to [Manual file apply](../../docs/bridge/manual.md#manual-file-apply-recovery).

## Peer exchange

Operator-provided pipes, `enqueue`, `put`, `listen --stdio`, and `sync` moved
to [Peer exchange](../../docs/bridge/manual.md#peer-exchange).

### Manual link setup

The noninteractive link configuration for direct addresses and relays moved
to [Manual link setup](../../docs/bridge/manual.md#manual-link-reference).

### Manual link reference

The complete member and binding field reference moved to
[Manual link reference](../../docs/bridge/manual.md#manual-link-reference).

#### Check a link or change transport

Link inspection and transport-change commands moved to
[Check a link or change transport](../../docs/bridge/manual.md#check-a-link-or-change-transport).

### Configured command dial

Operator-owned `sync --dial` configuration and its execution limits moved to
[Configured command dial](../../docs/bridge/manual.md#configured-command-dial).

## Intermittent host onboarding

The saved-envelope path for a computer that is not continuously connected
moved to [Intermittent host onboarding](../../docs/bridge/intermittent.md#intermittent-host-onboarding).

## Removed commands

Commands and envelope versions that no longer ship, with their replacements,
moved to [Removed commands](../../docs/bridge/intermittent.md#removed-commands).

## Architecture and limits

The authority boundary is in
[ADR: Two-Host Fleets](../../docs/adr-two-host-fleets.md); envelope formats,
signed receipts, the transfer ledger, and the link wire are in
[ADR: Companion bridge protocol](../../docs/adr-bridge-protocol.md).
