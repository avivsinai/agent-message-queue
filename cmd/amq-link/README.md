# amq-link

`amq-link` is an optional companion that carries exchanges between two paired
AMQ hosts. An exchange is one two-way byte stream between a local adapter on
one host and a local adapter on the other. The companion connects the hosts
directly, or through a private relay that you run, and encrypts from host to
host in both cases. Both the outer relay WebSocket and the inner libp2p peer
channel use TLS 1.3 with hybrid post-quantum `X25519MLKEM768` key exchange
(falling back to Noise only when talking to an older Noise-only peer).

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

## Set up a member

For a paired mail route, use [amq-bridge link setup](../amq-bridge/README.md#pair-two-computers)
on both computers or [pair by invitation](../amq-bridge/README.md#pair-a-laptop-through-a-relay).
The instructions below describe the manual settings.

Each user of each host runs one companion, which keeps everything in
`~/.amq/link/`. The directory has mode `0700` and belongs to the user. Each file
has mode `0600` and is not a symlink. Anything else is refused.

1. Create the transport identity and give its public ID to the other operator
   over a channel that you trust:

   ```sh
   amq-link identity --new
   ```

   The key names the host on the link and signs no message. `identity.pem` is
   an Ed25519 key in PKCS #8 PEM form, so you can also supply your own. The
   companion never replaces a missing or refused key: a new key is a new host
   to every peer.

2. Write `link.json`:

   ```json
   {
     "version": 1,
     "listen": ["192.0.2.10:4710"],
     "direct": {"12D3KooW...member": ["peer.example.com:4710"]},
     "relay": {
       "url": "wss://relay.example.com",
       "tls_name": "relay.example.com",
       "transport_id": "12D3KooW...relay",
       "ca_file": "relay-ca.pem"
     },
     "relay_only": false
   }
   ```

   | Field | Meaning |
   | --- | --- |
   | `listen` | Up to 4 IP addresses with a port for direct connections. Empty means none. |
   | `share` | Up to 4 public addresses that setup proposes for the next project. These do not change the listener. |
   | `direct` | Up to 4 `host:port` addresses for each transport ID. |
   | `relay` | The certificate must cover `tls_name`. The relay identity must match `transport_id`. The optional `ca_file` in the same directory replaces the system's certificate authorities. |
   | `relay_only` | No listener and no direct dial. Needs a relay, and refuses `listen` and `direct`. |

3. Run `amq-bridge link setup` or use `amq-bridge link add` for an existing
   pairing. Both write `bindings.json`. Only a host with an entry can
   connect. Each entry lists the services the host can use.

   ```json
   {
     "version": 1,
     "pairs": [{
       "transport_id": "12D3KooW...member",
       "host": "buildbox",
       "root": "/srv/project/.agent-mail",
       "root_id": "v1:linux:fd01:2a4c",
       "pairing": "<SHA-256 of the pairing record, 64 hex digits>",
       "scope": "project",
       "services": ["mail", "who"]
     }]
   }
   ```

   The names `zap` and `slot` are reserved. No program serves them yet.
   The companion never opens `root`. It passes a digest of the entry to the local
   adapter, which compares the root, its identity, the pairing and the scope
   with its own state. A changed field is another binding. The third part of
   `root_id` is the device number of the volume, which a mount can change.
   `amq-bridge up --link` then records the new number for the same directory.

   Use one entry per queue and peer. A second project can reuse the same
   transport ID and host name in another queue. For a given peer, the agreed
   project and optional session select one queue for each service. Use
   `project` for a base queue and `project/session` for a session queue.
   Limits per peer apply across all these entries.

4. Run `amq-link up` below a service manager. It logs one line for each
   exchange with the service, the peer, the path, the times and the reason for
   its end, and no payload.

   Pair before starting the companion. `amq-link up` exits with status 1 when
   `identity.pem`, `link.json` or the `ca_file` that it names is missing, so a
   service manager that starts the companion before pairing restarts it in a
   loop. Without `bindings.json` the companion starts with 0 bound peers. Run
   `amq-bridge link setup` first, then start the companion.

Replace a file by writing a new one and renaming it. The companion follows
`link.json`, `bindings.json` and `ca_file` within a second. A malformed edit of a
trusted file keeps the last good value. In a companion that already runs, a
missing file, or one that others can use, withdraws what depends on it until it
is good again: without `link.json` or `bindings.json` nothing is allowed, and
without `ca_file` the relay is not used.
An exchange whose binding or path is no longer allowed ends at once. An edit of
the relay setting or of `ca_file` ends the open exchanges through the relay, also
when the same relay stays allowed. The member that made the edit can call
at once. Other members can call it through the relay after it reserves a
place again, usually in about a second. An identity change takes effect at
the next start.

## How an exchange finds its path

Direct addresses start first and at the same time. The relay follows after
250 ms, or as soon as every direct address has failed. The first authenticated
connection wins, and the others are closed before the service opens. All of
this, with both local adapters, has to fit in five seconds.

Each exchange has its own connection, so one that fails or stalls does not
touch another. An exchange never moves to another path: when its connection is
lost, both adapters see a failure and the adapter decides about a new one. A
clean end of file means that the other side has sent everything. It does not
say that the other side has used what you sent, so the adapters confirm that
themselves.

The companion has no discovery, no hole punching and no port mapping, and it
never tells a peer or the relay an address. A relay sees the address that a
member connects from. A relay-only member shows a peer nothing but the relay.

The connection to the relay honours `HTTPS_PROXY` and `NO_PROXY` from the
environment of the companion. The log names the proxy's refusal.

A companion that loses its relay waits 1 s before trying again. The wait
doubles after each failure up to 8 s. An outgoing call can wake it sooner.
An idle member also needs a new reservation before it can receive calls.

| Limit of one companion | Value |
| --- | --- |
| Opening | 5 s |
| Open exchanges | 32, and 8 with one peer |
| Unread data of one direction of one exchange | 4 MiB |
| Pairs | 256 |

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
`127.0.0.1:8443`. The relay then lets one address use the totals, because every
member comes from that address. The proxy must limit new connections for each
client, because the relay cannot see the client address.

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
[invite a laptop](../amq-bridge/README.md#pair-a-laptop-through-a-relay),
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

## For adapter authors

The local side is `internal/bridge/linkipc`. Look up the service, queue path
and host with `ReadBindings` and `Table.Find`, or keep a `Registry` that
revokes its grants. `DialCompanion` calls the account's `~/.amq/link/link.sock`.
`ListenService` takes the service and the physical queue ID. Its socket in
the same directory is named `<service>-<tag>`, where the tag is the first
16 hexadecimal digits of SHA-256 of the queue ID. Both ends check that the
other runs as the same user. `Pending.Open` gives the adapter the full local
binding ID to check before it accepts. The resulting `net.Conn` supports
`CloseWrite` and `Reset`. Only an end of file is a complete exchange.

On the network the protocol is `/amq/<service>/1`. The caller sends version
1 and flags 0 (one byte each), length 32 (two bytes, big endian) and a
32-byte link ID. The receiver checks the service, authenticated peer and
link ID against the current map. It answers with one byte, 0 after the
local adapter accepts or a `linkipc.Refusal` code. Only 0 opens the caller's
stream for application data. All steps share the opening deadline.

Every nonzero byte is a refusal. Codes are 1 for an unsupported version,
2 for a malformed or truncated request, 3 for an unsupported service,
4 for an unknown binding, 5 for an expired request, 6 for an unavailable
service and 7 for a busy peer. The courier retries a busy peer without
counting a failure. For any other code, log its number, pass the byte to
the caller as `refused, unknown code N` and retry as for an unavailable
service.

The companions compute the link ID in memory. Hash these UTF-8 fields with
SHA-256, each preceded by its byte count as a four-byte big-endian integer.
Use `amq link id 1`, the two transport IDs in lexical order, the kind
(`project` or `session`), the project name and the session name (empty for
a base queue). The ID selects a link and grants no access on its own.
