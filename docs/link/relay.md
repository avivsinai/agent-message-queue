# Run an amq-link relay

A relay connects listed members without reading their encrypted exchanges.
The member and pairing prerequisites are in [Run an amq-link member](member.md).

## Run a relay

A relay is a server that members connect to over TLS on one port. It forwards
encrypted circuits between the listed members and cannot read them.

```sh
amq-link identity --new --file /etc/amq-link/identity.pem
amq-link relay --config /etc/amq-link/relay.json
```

```json
{
  "version": 1,
  "identity": "identity.pem",
  "certificate": "cert.pem",
  "key": "key.pem",
  "listen": "0.0.0.0:443",
  "members": ["12D3KooW...a", "12D3KooW...b"],
  "limits": {"circuit_bytes": 4294967296}
}
```

The files lie beside `relay.json` in a directory of mode `0700` that belongs to
the relay's user. `relay.json`, the identity and the certificate key have mode
`0600`. None is a symlink, so copy a renewed certificate instead of linking to
it.

Run the relay as an operating system account of its own. On Linux, the
service manager must allow that account to bind port 443 when using the
example address. The relay needs no AMQ installation, home directory or
member key. It reads only the files above.
Never run it as a user who holds a member identity, an AMQ queue or the
tokens of another service on that server.

| Limit | Default | Meaning |
| --- | --- | --- |
| `reservation_seconds` | 3600 | Life of a member's reservation; the member renews it at half time. |
| `reservations`, `reservations_per_ip` | 128, 32 | Members that can be reachable at one time. |
| `circuits`, `circuits_per_member` | 64, 16 | Open circuits of all members, and of one member as the caller or the called one. |
| `circuit_seconds` | 3600 | Longest life of one circuit. |
| `circuit_bytes` | 4 GiB | Most bytes in each direction of one circuit, encryption included. |
| `memory_bytes` | 512 MiB | Memory for all buffers. |

Behind a proxy on the same computer, listen on the loopback address, such as
`127.0.0.1:8443`. One address may then hold all `reservations`, because every
member comes from that address. The proxy must limit new connections for each
client, because the relay cannot see the client address. A proxy that ends TLS
itself must use TLS 1.3 with `X25519MLKEM768` toward the members and toward the
relay. A proxy that forwards TCP needs nothing.

A circuit that reaches a limit is cut without a warning, and both adapters see
a lost connection, never a clean end. Set `circuit_bytes` and `circuit_seconds`
above your largest transfer.

A circuit counts for the called member before that member accepts it. Listed
members can therefore use up each other's circuits, even without a binding
between them. List only members that you trust to share the relay.

The relay follows its configuration and its certificate within a second. A
removed member loses its connection and its circuits. A malformed edit of a
trusted file keeps the last good value. While the configuration, the certificate
or its key is missing or untrusted, the relay serves nobody and cuts every
circuit. So renew a certificate by writing the new files under other names in the
same directory and renaming them over the old ones. A changed listen address
or limit restarts the server inside the process, which cuts every circuit. The
identity applies at the next start.

### Allow invitations

Upgrade `amq`, `amq-bridge` and `amq-link` together and restart any
running companion. Invitation bindings require `amq-link` 0.325.0 or
later. Setup refuses to publish them while an older companion holds the
socket. Older adapters can report the new companion as offline.
The bridge runs `amq-link pair` over private pipes during setup.

The default relay admits only listed members. To let a server
[invite a laptop](../../cmd/amq-bridge/README.md#pair-a-laptop-through-a-relay),
add its transport ID to both `members` and `pairing_issuers` in
`relay.json`. Use `amq-link identity` on the server to obtain the ID,
or `amq-link identity --new` once if the server has no identity.
For example, using abbreviated IDs, the two fields are

```json
{
  "members": ["12D3KooW...a", "12D3KooW...b"],
  "pairing_issuers": ["12D3KooW...a"]
}
```

Each issuer must be a distinct listed member. Give this role only to
servers you trust to admit their own guests. A temporary key can reach
one pending invitation for up to five minutes. It cannot reserve or open a
circuit. The peers exchange identities over an authenticated TLS stream.
The relay receives neither the invitation secret nor the mailbox lists.

The issuer's companion holds a stream open for its current guest IDs.
Guests may reserve and exchange traffic with their issuer. Existing static
membership remains independent. The relay stores no guest file. Losing
the stream withdraws the grant. The companion republishes its bindings
after reconnecting. Remove an issuer from `pairing_issuers` to end its
invitations and guest access while keeping ordinary membership. Enabling
it again restores access for bindings still on the server. Remove unwanted
bindings there before enabling it again.

## Check status

Inspect a running relay or member locally without any AMQ root or network probe:

```sh
amq-link status --config /etc/amq-link/relay.json [--json] [--require-pqc]
amq-link status [--json] [--require-pqc]
```

A running `relay` writes `<config>.status.json` beside its configuration file
(for example, `relay.json.status.json`); a running `up` writes `status.json` in
`~/.amq/link/`. Each state file is mode `0600` in a `0700` directory owned by
the process user and is updated atomically. Live status refreshes on startup,
on configuration reload, and on the one-second reload tick (never on individual
inbound connections). It
carries the schema version, process generation, configuration generation,
observation timestamp, live connections with their negotiated security protocol
and TLS version and curve, and typed `{used, limit, unit, headroom}` resource
counts (`circuits`, `reservations`, `circuit_bytes` on a relay;
`open_exchanges` and `reservations` on a member). Unmeasured resources leave
`used` and `headroom` as `null`. Counters and generations reset when a new
process starts.

A relay observes only the member-to-relay hop and cannot certify the inner
member-to-member channel. `status` exits `0` when healthy and `6` when
unhealthy or unknown. Missing, stale, malformed, or older-generation state
files always fail closed with exit `6`. `--require-pqc` fails with exit `6`
unless at least one live connection is present and every live connection
negotiated post-quantum TLS 1.3. The process refuses every other connection, so
the check fails on a classical `X25519` or `/noise` connection only while an
`amq-link` from before that rule still runs.
