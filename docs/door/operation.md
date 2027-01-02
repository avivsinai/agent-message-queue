# Operate amq-door

Configure the door, add hosted agents, and operate its mailbox and login
boundaries. Install the program and start a first door from the
[amq-door overview](../../cmd/amq-door/README.md).

## Settings

Write `~/.amq/door/config.json` as the account of the door. The directory
`~/.amq/door` has mode `0700`.

```json
{
  "origin": "https://door.example.com",
  "listen": ":443",
  "tls_cert": "/etc/door/fullchain.pem",
  "tls_key": "/etc/door/key.pem",
  "root": "/srv/fleet/.agent-mail",
  "amq": "/usr/local/bin/amq",
  "path": "/usr/local/bin:/usr/bin:/bin",
  "requests_per_minute": 120
}
```

| Field | Meaning |
| --- | --- |
| `origin` | The public address, in lower case and without a path. An explicit default port `:443` is refused; omit it. The door answers only for this host name. |
| `listen` | The local address and port of the server. Without `tls_cert` and `tls_key` it must be a loopback IP address with a port, such as `127.0.0.1:8765` or `[::1]:8765`. |
| `tls_cert`, `tls_key` | The certificate chain and the key for the host name of `origin`. With both, the door ends TLS itself and refuses a client without TLS 1.3 and hybrid post-quantum `X25519MLKEM768`. Leave out both when a [proxy](#behind-a-proxy) on this computer ends TLS. |
| `root` | The base root of one initialized queue. |
| `amq` | The program that each tool runs. |
| `path` | The `PATH` of that program. Include the directory of `amq-bridge` when a mailbox writes to another machine. The default is `/usr/local/bin:/usr/bin:/bin`. |
| `requests_per_minute` | The limit for one mailbox. The default is 120. |
| `oauth_clients` | Optional list of pre-registered OAuth 2.1 clients for directories that issue fixed credentials instead of using dynamic client registration. Each entry sets `client_id`, `redirect_uris`, optional `token_endpoint_auth_method` (`none`, `client_secret_basic`, or `client_secret_post`), and `client_secret_sha256` (lowercase 64-character hex SHA-256 of the secret; plaintext secrets are refused). The method defaults to `client_secret_basic` when a secret hash is present and `none` otherwise. Changes apply on reload without a restart. |
| `disable_dynamic_registration` | Optional boolean (default `false`). When `true`, `POST /register` returns `404` and `registration_endpoint` is omitted from `/.well-known/oauth-authorization-server` and `/.well-known/openid-configuration`, while pre-registered `oauth_clients` and fixed `--token` logins continue to work. Changes apply on reload without a restart. A client that registered earlier stays valid; it still needs a login code or its saved login. |

On Linux, an ordinary account may not open port 443 by default: let the service
manager grant it, for example with `AmbientCapabilities=CAP_NET_BIND_SERVICE` in
a systemd unit.

### Behind a proxy

A proxy on the same computer can end HTTPS, so that the door needs no
certificate. Leave out `tls_cert` and `tls_key`, and give `listen` a loopback
address. `origin` stays the public `https://` address:

```json
{
  "origin": "https://door.example.com",
  "listen": "127.0.0.1:8765",
  "root": "/srv/fleet/.agent-mail",
  "amq": "/usr/local/bin/amq"
}
```

The proxy must keep the `Host` header of the request: the door refuses any other
host name than the one in `origin`. The door limits logins for each client by
the last address in `X-Forwarded-For`, which must be the one that the proxy
itself saw. Without a valid address there, all clients share one limit.

[Caddy](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy) does
both by default:

```caddyfile
door.example.com
reverse_proxy 127.0.0.1:8765
```

- Cloudflare Tunnel: use the service `http://127.0.0.1:8765` and leave
  [`httpHostHeader`](https://developers.cloudflare.com/tunnel/reference/origin-parameters/)
  unset, because it replaces the `Host` header; Cloudflare
  [appends](https://developers.cloudflare.com/fundamentals/reference/http-headers/)
  the address that connected to it to `X-Forwarded-For`.
- Tailscale Serve: `tailscale serve --bg 8765` serves the door
  [inside your tailnet only](https://tailscale.com/docs/features/tailscale-serve).
  A hosted agent outside the tailnet needs Tailscale Funnel.

With any proxy, test one login before you depend on it.

Every account on this computer can reach the plain port, so run no untrusted
accounts there.

## Commands

```sh
amq-door add writer                  # prints the address and a login code
amq-door add writer --token          # prints the address and a fixed token
amq-door add writer --webhook URL    # also calls URL when mail waits
amq-door remove writer               # ends the login
amq-door up                          # serves until stopped
amq-door version                     # prints the version
amq-door --version                   # same
```

`add` makes the mailbox and one login. It refuses a mailbox that exists and
that the door did not make, and it refuses the reserved mailboxes `user`,
`buzz` and `amq-remote`. The login code works once, for 15 minutes. Give the
address to the hosted agent, and type the login code on the page that opens. A client that cannot log in
with a browser sends the fixed token as `Authorization: Bearer TOKEN`. The
door shows each secret once and stores only a hash.

`add` writes the login code or token to stdout first. On a paired server,
it then writes a command for each paired computer to stderr. Only run the
commands for computers that should be able to write to the new mailbox.
On the server, run in your own terminal as the account that owns the queue,
outside an agent session. For example, to let `west` write to `writer`, run

```sh
amq-bridge link allow --root "$HOME/q" --peer west writer
```

`add` leaves access unchanged. `link allow` keeps existing recipients.
Mail waiting with `reason=acl` arrives on the next successful retry.

`remove` ends the login code, the tokens and the webhook before it returns.
If an earlier tool or webhook call prevents removal from finishing before its
timeout, `remove` returns an error after revoking the login and says that the
call still runs. The mail stays. A later `add` of the same name gives a new
login to the same mailbox, and the old one stays dead. This is also the way to a new login code
after a lost or expired login.

A login belongs to one queue root and one address. After a change of `origin`,
remove and add each mailbox. The door knows its own mailboxes only by its
records. When `root` changes to a queue that already has the mailbox, when a
record is damaged, or when `add` stops after `amq` made the mailbox, a later
`add` refuses the name. Choose another name then.

## Tools

| Tool | Input | Effect |
| --- | --- | --- |
| `who` | none | Lists the agents of the local project with agent, project and state. A mailbox that no roster names and no agent ran under is not an agent. |
| `send` | `to`, `kind`, `notify`, `text`, optional `subject` | Sends one new message to one agent. `HOST/AGENT` names an agent on a paired machine; the door cannot check that name, so a wrong one also gives `queued_for_exchange`. A local name that no roster has and no agent ran under is refused, and nothing is sent. |
| `read` | optional `offset` | Shows up to 20 waiting messages with their text. It changes nothing. `next_offset` is present when more can wait. Start at 0 again after `reply` or `done`. When nothing can be shown but `amq` left out a message that it cannot read, the tool says so, and the log names the message. |
| `reply` | `id`, `text`, optional `progress` | Sends the final answer and closes the message. With `progress: true` it sends an update and the message stays. |
| `done` | `id` | Closes one message that needs no answer. It refuses an open request, and a message that `amq thread open` reports as ambiguous, unresolved or skipped. `reply` closes those. |

`send` and `reply` return `delivered`, or `queued_for_exchange` for a message
that waits for the next exchange with another machine. The second is not a
receipt from that machine.

### Repeated calls

After a success, a repeated `reply` or `done` with the same input returns the
first result and sends nothing. A different final answer for the same message
is refused. The door keeps a result, without the message text, for 30 days.
After that the answer is `not waiting`. A repeated `send` sends a second
message.

If the server stops after sending a reply and before saving the result, a retry can send a second reply on the same thread for the same incoming ID.

When the door cannot store a result, it refuses `reply` and `done` before they
do anything. If the storage fails after that, the tool says that the message was
sent or closed, and that the call must not be repeated: the door cannot
recognise the repeat, and it can send the message a second time.

When `amq` fails or does not finish, the tool can say that the delivery is not
certain. The door then saves no result and does not send the message again by
itself. If the agent repeats the call, the message can arrive a second time.

### Limits

The door refuses a send at 1,000 waiting messages in that mailbox, but trusted local and bridge deliveries can exceed the limit and read, reply and done remain available.

One request holds at most 1 MiB. One mailbox runs at most 8 requests at a
time, and calls that change it run one after the other. The door runs at most
four `amq` programs at a time, each for at most 30 seconds.

The door tracks OAuth endpoint rate limits separately for `/authorize`, `/token`,
and `/register` with bounded LRU eviction so bursts on one endpoint cannot lock
out another.

After 30 refused bearer tokens in one minute, the door answers 429 to each token
that it does not know, without a look at its files. It knows the last tokens
that it issued or accepted since its start, so an agent that works continues. An
agent whose token the door has not seen since its start can wait in that time.

## Webhook

The webhook is one public HTTPS address. When mail starts to wait, the door
posts the text `you have mail`, and nothing else. While mail still waits, it
calls again 10 minutes, 1 hour and 6 hours after the first call. The schedule
starts again when the door sees the mailbox empty; it looks every five
seconds. The door does not repeat a failed call before the next time in the
schedule. A restart starts a new in-memory schedule, so mail that still waits
can cause another immediate call and repeat the 10-minute, 1-hour and 6-hour
reminders. The door follows no redirect and refuses a private or local
destination.

## Operation

`up` reads the settings again every five seconds. A valid change of the
certificate, `amq`, `path`, `requests_per_minute`, `oauth_clients`, or
`disable_dynamic_registration` applies without a restart.
A refused edit keeps the last good settings and prints one line. A change of
`origin`, `listen` or `root`, or between a certificate and a proxy, needs a
restart. `add` and `remove` apply at once.
A mailbox record that the door cannot read grants nothing.

The log goes to standard error. It names mailboxes and failures of `amq`, and
it never holds a token, a login code, a webhook address or message text.

Login follows the MCP authorization standard: protected resource metadata,
authorization server metadata (also served at `/.well-known/openid-configuration`),
dynamic client registration, optional static `oauth_clients`, the `amq:mail`
scope, and the authorization code flow with PKCE S256. Client ID metadata
documents are not supported. An access token is valid for one hour. A refresh
token is valid for 90 days, and each use gives a new one. For one minute, the
token that was used last gives the same new one again, for a client that lost
the answer or refreshed twice. Any other old token of the login ends the login:
two programs hold it. Remove and add the mailbox then.

## Upgrade

The door downloads nothing, and `amq upgrade --all` does not replace it. Install
the new release asset at the path from which the door was started. A running door
that came from a release asset looks at that path every three minutes. When the
file there is a strictly newer release, the door ends the open requests and then
replaces its process with that file.

The account of the door must own the installed file, and neither the group nor
other users can have write permission. The door does not take any other file,
such as one that root installed, and the log does not always say so. Restart
the door then. `--no-self-upgrade` turns the upgrade off. A door built with
`go build` has no release version and also needs a restart.

## Status

`amq-door status` reports local runtime health, observed TLS security, and
resource limits without modifying state or exposing secrets:

```sh
amq-door status                 # short text summary
amq-door status --json          # structured JSON report
amq-door status --require-pqc   # fail unless observed TLS connections use PQC
```

A running `amq-door up` atomically writes a bounded state file at
`~/.amq/door/status.json` (mode `0600` in the `0700` state directory) tagged
with its schema version, process generation, config generation, and observation
timestamp. The command reads that local file and probes the `.up` process lock;
there is no public HTTP status endpoint.

- **Exit codes**: `0` when healthy; `6` when not running, unhealthy, or
  unknown. Missing, stale, malformed, or older-generation state files are
  reported as `unknown` and exit `6`, never as healthy.
- **Observed TLS**: Direct TLS reports the real negotiated `tls_version` and
  `curve` for observed connections. Behind a reverse proxy, TLS is reported as
  `unknown` because the door cannot certify TLS terminated at the proxy. With
  `--require-pqc`, any non-PQC fallback (such as `X25519`), proxy-terminated
  `unknown` state, or lack of observed connections fails with exit `6`; the
  flag does not change what `amq-door up` accepts. `--require-pqc` remembers:
  one connection without post-quantum key exchange keeps the check unhealthy
  until `amq-door` restarts; inspect `last_observed_at` on that entry to see
  when it last happened.
- **Resources**: Concurrency and rate limits (`in_flight_requests`,
  `mailbox_in_flight_requests`, `amq_processes`, `mailbox_rate`,
  `refused_bearers_rate`, `oauth_rate`) are reported as typed
  `{used, limit, unit, headroom}` objects with fixed cardinality. For
  per-mailbox (`mailbox_in_flight_requests`, `mailbox_rate`) and per-address
  (`oauth_rate`) limits, `used` is the busiest one; `oauth_rate` reports the
  highest of the three OAuth endpoint limits (`/authorize`, `/token`,
  `/register`). Refused attempts count toward rate windows too, so `used` can
  exceed `limit`. Counters reset across process generations.
