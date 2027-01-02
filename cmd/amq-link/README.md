# amq-link

`amq-link` is an optional companion that carries exchanges between two paired
AMQ hosts. An exchange is one two-way byte stream between a local adapter on
one host and a local adapter on the other. The companion connects the hosts
directly, or through a private relay that you run, and encrypts from host to
host in both cases. Both the outer relay WebSocket and the inner libp2p peer
channel always use TLS 1.3 with hybrid post-quantum `X25519MLKEM768` key
exchange. Every computer, the relay included, needs `amq-link` 0.322.0 or
later. An older one is refused. A current computer that reaches it logs the
reason. A current relay refuses an older member without a log line, and a caller
then sees only that the relay has no reservation for it.

It moves opaque bytes. It opens no queue, loads no AMQ bridge key, chooses no
recipient, and starts no program. Messages stay signed and checked by the
[bridge protocol](../../docs/adr-bridge-protocol.md) inside the exchange.
SSH dials work without it. Interactive bridge setup can run the local
identity command. Only the operator starts the companion service.

The Homebrew `amq` formula installs it. Without Homebrew, install the
`amq-link_*_{linux,darwin}_{amd64,arm64}.tar.gz` release asset; see
[companion binaries](../../INSTALL.md#companion-binaries).
`amq upgrade --all` does not replace a direct install. After each upgrade,
restart `amq-link up`. On other systems it builds, and each command refuses to
run.

The transport connection is not proof that a message arrived. The bridge
still signs every message and every outcome. See
[ADR: Two-Host Fleets](../../docs/adr-two-host-fleets.md) for that boundary.

For a queue move, a one-seat export, or a Git-only worktree transfer, use
[amq-zap](../amq-zap/README.md). Those workflows have their own pairing and
transport guide.

## Pair two computers

Install `amq`, `amq-bridge`, and `amq-link` on both computers. On each
computer, start the interactive setup from your own terminal, not from an
agent chat:

```sh
amq-bridge link setup
```

The wizard creates or reuses the link identity, configures direct paths or a
relay, and exchanges verified identities. Setup starts neither the companion
nor the bridge courier. For a server that invites a laptop through a relay,
configure [invitations](../../docs/link/relay.md#allow-invitations) first and
use the invitation flow in [Pair AMQ hosts](../../docs/bridge/pair.md).

The complete manual member setup is in
[Run an amq-link member](../../docs/link/member.md). Its short sequence is:

```sh
mkdir -p -m 700 ~/.amq/link
amq-link identity --new
amq-bridge link setup
amq-link up
amq-bridge up --link --root "$HOME/q"
```

`amq-link up` is separate from the bridge courier. Both programs must run
under the account that owns the queue and companion files. Keep the link
identity and bindings private.

## Set up a member

Socket permissions, link configuration, direct and relay paths, TLS names,
custom CA files, and service bindings moved to
[Set up a member](../../docs/link/member.md#set-up-a-member).

### Run a companion

Hot reload, trust withdrawal, identity changes, and companion limits moved to
[Run a companion](../../docs/link/member.md#run-a-companion).

## How an exchange finds its path

Direct-versus-relay connection timing, per-exchange behavior, proxy support,
reconnects, and limits moved to
[How an exchange finds its path](../../docs/link/member.md#how-an-exchange-finds-its-path).

## Run a relay

The relay configuration, file ownership, resource limits, proxy requirements,
and live reload behavior moved to
[Run a relay](../../docs/link/relay.md#run-a-relay). Run the relay under an OS
account that holds no member identity, queue, or unrelated service tokens.

### Allow invitations

Relay `pairing_issuers`, temporary guests, version requirements, and revocation
moved to [Allow invitations](../../docs/link/relay.md#allow-invitations).
Upgrade `amq`, `amq-bridge`, and `amq-link` together.

## For adapter authors

The local socket API, binding IDs, network handshake, refusal codes, and link
ID derivation moved to
[For adapter authors](../../docs/link/adapter.md#for-adapter-authors).
