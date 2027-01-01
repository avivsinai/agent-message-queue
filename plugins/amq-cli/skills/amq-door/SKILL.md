---
name: amq-door
version: 0.347.0 # x-release-please-version
description: "Set up and verify a public AMQ Door and optional Relay edge, onboard hosted HTTPS/MCP assistants, and plan peer bridge pairings. Use for amq-door init, doctor, setup, hosted assistant onboarding, or diagnosing Door/Relay health. Not for local single-host messaging (use amq-cli) or phone/Buzz session control (use amq-remote)."
metadata:
  short-description: One-step AMQ Door, Relay, tunnel, and hosted MCP onboarding
  compatibility: claude-code, codex-cli, grok-cli, antigravity-cli
---

# AMQ Door onboarding and health

Use `amq-door` to turn a declarative, secret-free edge manifest into a verified
public HTTPS/MCP mailbox edge (with optional `amq-link` relay and reverse proxy
or tunnel). Configuration and operational reference live in
`cmd/amq-door/README.md` and `docs/door/operation.md`.

## Security boundaries

- **No hardcoded deployment facts.** Supply domains, hostnames, users, cloud
  project IDs, zones, and queue paths only through the edge manifest JSON or
  CLI flags.
- **No secrets in manifests or logs.** Never store bearer tokens, OAuth client
  secrets, tunnel credentials, private keys, or login codes in `edge.json`,
  tickets, shared mail, or command arguments. `oauth_clients` entries hold only
  `client_secret_sha256` digests.
- **Respect human auth gates.** When `setup` or `doctor` returns exit `6` with
  `status: "auth_required"`, stop and ask the owner to complete the single
  exact interactive command printed in `next_step` (such as `ssh`,
  `gcloud auth login`, `gcloud compute ssh`, or `cloudflared tunnel login`),
  then rerun `setup`. Never bypass 2FA, CAPTCHA, or browser login gates.
- **Explicit consent for inbound access.** Never grant a hosted assistant
  mailbox inbound `amq-bridge link allow` access to an autonomous local coding
  agent loop. Route hosted clients only to owner-approved, non-autonomous
  triage mailboxes after the owner confirms each grant in an interactive
  terminal.

## Workflow

1. **Generate the declarative manifest (`init`).**
   ```bash
   amq-door init --out edge.json --origin https://door.example.com --relay https://relay.example.com --transport ssh --target edge-host --tunnel cloudflare --json
   ```
   For `gcloud-iap`, pass `--transport gcloud-iap --target <instance> --project <project> --zone <zone>`.
   Edit `edge.json` only with non-secret values (`clients`, `peers`,
   `oauth_clients` hashes, `disable_dynamic_registration`).

2. **Preview the plan (`setup --dry-run`, the default).**
   ```bash
   amq-door setup --config edge.json --dry-run --json
   ```
   Review every planned stage before applying changes.

3. **Apply idempotently (`setup --apply`).**
   ```bash
   amq-door setup --config edge.json --apply --json
   ```
   Stages run in order:
   - **Stage 1 (`preflight`)**: checks local tools, non-interactive transport
     reachability, and tunnel origin cert presence. Exits `6` with
     `auth_required` on interactive 2FA or missing login.
   - **Stage 2 (`host_bootstrap`)**: verifies installed `amq`, `amq-door`,
     `amq-link`, and `amq-bridge`, initializes the queue root, writes
     `config.json` (`0600`, loopback-only behind a proxy), generates relay
     identity and loopback CA/leaf certificates when `relay_origin` is set, and
     validates/enables systemd units.
   - **Stage 3 (`tunnel`)**: for `cloudflare`, creates or reuses the tunnel,
     streams credentials over stdin without logging secrets, validates ingress,
     and routes DNS. For `caddy` or `tailscale`, prints exact ingress steps.
   - **Stage 4 (`clients`)**: creates missing mailboxes via `amq-door add`,
     leaves existing active logins untouched, and prints MCP URLs and one-time
     login codes or bearer tokens only on stdout at creation.
   - **Stage 5 (`peers`)**: outputs owner-terminal `amq-bridge link` pairing
     and explicit `link allow` commands, then runs `doctor`.

4. **Verify health (`doctor`).**
   ```bash
   amq-door doctor --config edge.json --json
   # or probe a public origin directly without a manifest:
   amq-door doctor --origin https://door.example.com --json
   ```
   Checks local prerequisites, transport reachability, public HTTPS TLS,
   `/.well-known/oauth-authorization-server` issuer and PKCE `S256`,
   `/.well-known/oauth-protected-resource`, unauthenticated `/mcp` returning
   HTTP `401`, and optional relay WebSocket reachability.

## Revocation and recovery

- Remove a hosted client login without deleting mail:
  ```bash
  amq-door remove <name>
  ```
- Inspect local door runtime health and rate/concurrency headroom:
  ```bash
  amq-door status --json
  ```
- If `setup` pauses with exit `6` (`auth_required` or `peer_action_required`),
  complete the reported interactive step and rerun `amq-door setup --config edge.json --apply --json`.
