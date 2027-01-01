# Run an amq-link member

Set up and run the transport companion for one account. Pair the AMQ hosts
from the [amq-bridge overview](../../cmd/amq-bridge/README.md).

## Set up a member

For a paired mail route, use [amq-bridge link setup](../../cmd/amq-bridge/README.md#pair-two-computers)
on both computers or [pair by invitation](../../cmd/amq-bridge/README.md#pair-a-laptop-through-a-relay).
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

   `zap` is a reserved service with a required `slot` name and incarnation.
   No shipped adapter serves it yet: `amq-bridge up --link` listens only for
   `mail` and `who` (see [the service listener](../../cmd/amq-bridge/link_service.go)).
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

### Run a companion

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

Use `amq-link status` to inspect a running companion's live connections,
negotiated security, and open-exchange headroom (see
[Check status](relay.md#check-status)).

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
