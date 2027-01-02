---
name: amq-hosts
version: 0.350.0 # x-release-please-version
description: "Connect AMQ queues across more than one computer. Use when pairing hosts with amq-bridge and amq-link, moving a project queue and Git worktrees with amq-zap, or giving a hosted HTTPS agent a mailbox with amq-door. Not for local single-host messaging (use amq-cli) or remote phone/Buzz session control (use amq-remote)."
metadata:
  short-description: Multi-host AMQ companions (bridge, link, zap, door)
  compatibility: claude-code, codex-cli, grok-cli, antigravity-cli
---

# AMQ across several computers

Choose the companion that matches your multi-host task. Each host keeps
control of its own local queue.

| Task | Program | Guide |
| --- | --- | --- |
| Exchange AMQ mail between paired hosts | `amq-bridge` + `amq-link` | [amq-bridge](https://github.com/avivsinai/agent-message-queue/blob/main/cmd/amq-bridge/README.md), [amq-link](https://github.com/avivsinai/agent-message-queue/blob/main/cmd/amq-link/README.md) |
| Move a project queue and Git worktrees to another host | `amq-zap` | [amq-zap](https://github.com/avivsinai/agent-message-queue/blob/main/cmd/amq-zap/README.md) |
| Give a hosted HTTPS/MCP agent a local AMQ mailbox | `amq-door` | [amq-door](https://github.com/avivsinai/agent-message-queue/blob/main/cmd/amq-door/README.md) |

## 1. Exchange mail between hosts (`amq-bridge` and `amq-link`)

1. Start the link companion on each host:
   ```bash
   amq-link up
   ```
   To run a private relay on a server:
   ```bash
   amq-link relay --config /path/to/relay.json
   ```
2. Pair two hosts interactively or through a relay invite:
   ```bash
   amq-bridge link setup
   # or relay pairing:
   amq-bridge link invite --project <project> --allow <bot> --laptop <agent>
   amq-bridge link join
   ```
3. Allow specific recipients and run continuous sync over the link companion:
   ```bash
   amq-bridge link allow --root <root> --peer <host> <handle>
   amq-bridge up --link
   ```
   Use `amq-bridge sync --link --all` (or `--peer <host>`) for a one-shot pass
   and `amq-bridge status` to inspect trust and delivery state.

## 2. Move a project queue and worktrees (`amq-zap`)

1. Register each host's slot once:
   ```bash
   amq-zap slot add <env> --root <root> --workspace <dir> --control <control> --peer <host>
   amq-zap slot list --json
   ```
2. Preview, then move the project to or from a peer:
   ```bash
   amq-zap plan <env> --to <host>
   amq-zap push <env> --to <host>
   # or pull from a peer:
   amq-zap pull <env> --from <host>
   ```
3. Inspect or recover an interrupted transfer:
   ```bash
   amq-zap status --root <root>
   amq-zap recover --slot <env> <tx>
   ```
   Reclaim, fork, and reconciliation require typed terminal confirmations.

## 3. Give a hosted agent a mailbox (`amq-door`)

1. Create a login for mailbox `<name>` (optional `--webhook` for mail notices,
   `--token` for a fixed bearer token):
   ```bash
   amq-door add <name>
   ```
2. Serve the HTTPS MCP tools as the account that owns the queue:
   ```bash
   amq-door up
   ```
3. Revoke a login immediately without deleting mail:
   ```bash
   amq-door remove <name>
   ```

## Guardrails

- Never copy `.agent-mail/` raw across hosts with `rsync` or `scp` while seats
  are active; use `amq-bridge` for mail exchange or `amq-zap` for fenced moves.
- Never print bearer tokens, pairing invites, or private keys into shared mail
  or logs.
