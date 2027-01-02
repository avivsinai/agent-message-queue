# amq-door

`amq-door` gives one AMQ mailbox to an agent that can only call a web address.
The agent gets five MCP tools over HTTPS: `who`, `send`, `read`, `reply` and
`done`. Each tool runs the installed `amq`, so the rules for messages, routes
and receipts stay in one place. The door runs on Linux and macOS.

Use a door for a hosted agent that cannot run `amq` locally. A local agent
uses `amq` directly and needs no door.

## Install

The door needs an `amq` whose `amq list` has the option `--include-body`.
Install the `amq-door_*_{linux,darwin}_{amd64,arm64}.tar.gz` release asset with
the verified download steps in
[companion binaries](../../INSTALL.md#companion-binaries). No package manager
carries it. Install it as the account of the door: a door takes a newer release
only from a file that this account owns (see [Upgrade](#upgrade)).

You can also build the door from this repository:

```sh
go build -o amq-door ./cmd/amq-door
```

Run the door under its own OS account. This account owns the queue root and
`~/.amq/door/`. A door that exchanges mail with other computers also runs
`amq-link up` and `amq-bridge up` under this account; see
[pair two computers](../amq-bridge/README.md#pair-two-computers). A door with
only local agents needs neither program. Run a relay under a different account,
so that neither can read the private files of the other.

## Start a door

Write `~/.amq/door/config.json` as the door account. This example ends TLS in
the door; use a loopback `listen` address instead when a local proxy ends TLS.

```json
{
  "origin": "https://door.example.com",
  "listen": ":443",
  "tls_cert": "/etc/door/fullchain.pem",
  "tls_key": "/etc/door/key.pem",
  "root": "/srv/fleet/.agent-mail",
  "amq": "/usr/local/bin/amq"
}
```

The queue at `root` must already be initialized. Then add one mailbox and
start the server:

```sh
amq-door add writer
amq-door up
```

`add` prints the address and a login code. Give the address to the hosted
agent and type the code on its login page. For a client without a browser,
use `amq-door add writer --token` and give it the fixed token instead. The
door shows either secret once.

On Linux, an ordinary account may not open port 443 by default: let the service
manager grant it, for example with `AmbientCapabilities=CAP_NET_BIND_SERVICE` in
a systemd unit. With any proxy, test one login before you depend on it.

## Settings

The complete configuration fields, pre-registered OAuth clients, dynamic
registration control, and reload rules moved to
[Operate amq-door](../../docs/door/operation.md#settings).

### Behind a proxy

The loopback configuration, `Host` and `X-Forwarded-For` requirements, and
Caddy, Cloudflare Tunnel, and Tailscale Serve examples moved to
[Behind a proxy](../../docs/door/operation.md#behind-a-proxy).

## Commands

Declarative onboarding and read-only health checks:

```sh
amq-door init --out edge.json --origin https://door.example.com [--relay https://relay.example.com] [--transport ssh|gcloud-iap|local] [--target HOST] [--tunnel cloudflare|caddy|tailscale|none]
amq-door setup --config edge.json --dry-run --json
amq-door setup --config edge.json --apply --json
amq-door doctor --config edge.json --json
amq-door doctor --origin https://door.example.com --json
```

`edge.json` stores no secrets (plaintext secret fields and secret values are
rejected). `setup` defaults to `--dry-run`, streams tunnel credentials over
stdin, never logs secrets, and exits `6` with `status: "auth_required"` or
`"peer_action_required"` when human authentication or owner-terminal approval
is needed.

Doctor and the final setup check require TLS 1.3 with `X25519MLKEM768` on
each public discovery, MCP and relay probe. A failure exits with code 6.
Each result describes the connection to the public TLS terminator. It cannot
certify a proxy's upstream connection or rule out fallback for other clients.
Doctor also warns when one AMQ executable shadows another on PATH.

Mailbox creation, fixed tokens, paired-host write access, removal, and login
recovery moved to [Commands](../../docs/door/operation.md#commands).

## Tools

The five MCP tools, their inputs, delivery states, and refusal behavior moved
to [Tools](../../docs/door/operation.md#tools).

### Repeated calls

Repeat results, retention, uncertain delivery, and duplicate-delivery limits
moved to [Repeated calls](../../docs/door/operation.md#repeated-calls).

### Limits

Waiting-mail, request-size, concurrency, execution-time, and OAuth rate limits
moved to [Limits](../../docs/door/operation.md#limits).

## Webhook

The webhook delivery schedule and destination restrictions moved to
[Webhook](../../docs/door/operation.md#webhook).

## Operation

Hot reload, restart-only settings, log contents, OAuth token lifetimes, and
refresh-token reuse rules moved to
[Operation](../../docs/door/operation.md#operation).

## Upgrade

Release replacement, file ownership, and `--no-self-upgrade` moved to
[Upgrade](../../docs/door/operation.md#upgrade). `amq upgrade --all` does not
replace the door.
