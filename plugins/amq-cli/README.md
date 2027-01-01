# Agent Message Queue (`amq-cli`)

Skills for running a team of coding agents on your own computers with
[Agent Message Queue (AMQ)](https://github.com/avivsinai/agent-message-queue):
local mailboxes and receipts, seat launch and wake, fleet lead/builder/reviewer
workflows, the fleet board, remote control, collaborative specs, and multi-host
links.

## Install

In Claude Code:

```text
/plugin install amq-cli --marketplace avivsinai/agent-message-queue
```

### Prerequisite: `amq` CLI

This plugin ships Markdown skills only; it does not bundle compiled binaries.
Install the `amq` CLI separately:

```bash
brew install avivsinai/tap/amq
```

For Linux, Windows, or direct release downloads, see
[INSTALL.md](https://github.com/avivsinai/agent-message-queue/blob/main/INSTALL.md).
Verify with `amq --version`.

## What this plugin runs and sends

- **Local commands:** Skills instruct the model to invoke locally installed
  `amq` and `amq-board` CLI commands in the user's workspace (such as
  `amq drain`, `amq send`, `amq reply`, `amq handoff`, `amq wake`,
  `amq dispatch`, and `amq-board`).
- **Local files:** Messages, receipts, threads, and board snapshots are stored
  in the project's local `.agent-mail/` queue directory and `~/.amq/`.
- **Network traffic:** Core messaging and local seats make no outbound network
  calls. Optional companions make network calls only when explicitly configured
  by the user: `amq-remote` (user-configured relay or Buzz server),
  `amq-bridge` / `amq-link` (user-paired peer host or private relay),
  `amq-door` (user-configured mailbox endpoint), and `amq-push` (browser Web
  Push endpoint subscribed by the user).
- **Telemetry:** None. AMQ and this plugin collect no analytics, usage
  telemetry, or crash reports.

## Included skills

- `amq-cli` — messaging, inboxes, receipts, sessions, wake, routing, and diagnostics
- `amq-lead` — fleet lead coordination, work assignment, merge decisions, and team lifecycle
- `amq-builder` — builder seat workflow, scoped implementation, and review handoffs
- `amq-reviewer` — independent exact-head code review and verdicts
- `amq-board` — fleet board inspection, stalled-seat checks, and retrospectives
- `amq-remote` — remote session binding, mirroring, and disconnection
- `amq-hosts` — multi-host mail bridging (`amq-bridge`, `amq-link`), fenced project moves (`amq-zap`), and hosted agent mailboxes (`amq-door`)
- `amq-door` — declarative edge manifest generation, read-only health probing, and staged Door/Relay/tunnel onboarding (`amq-door init|doctor|setup`)
- `amq-spec` — two-agent parallel research and design convergence
- `amq-quality-audit` — opt-in audit of delivered diffs when the board audit gate is due
- `amq-quality-tuner` — opt-in coder-template proposal from reviewed audit misses

## Support and privacy

- **Support:** [GitHub Issues](https://github.com/avivsinai/agent-message-queue/issues)
- **Privacy policy:** [docs/privacy.md](https://github.com/avivsinai/agent-message-queue/blob/main/docs/privacy.md)
- **Security:** [SECURITY.md](https://github.com/avivsinai/agent-message-queue/blob/main/SECURITY.md)
- **License:** [MIT](LICENSE)
