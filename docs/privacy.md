# Privacy Policy

Agent Message Queue (AMQ) and its official skill plugins (`amq-cli` and
`amq-board`) are open-source local software.

## Data collected

- **No telemetry or analytics.** AMQ binaries and plugins do not collect
  telemetry, usage metrics, crash reports, or personal data, and do not phone
  home to the project maintainers.
- **Local storage only by default.** Mailboxes, messages, receipts, threads,
  logs, and board snapshots stay on your own computers under the project's
  `.agent-mail/` directory and `~/.amq/`.

## Optional network connections

Optional companions transmit data only to endpoints you explicitly configure:

- `amq-remote`: connects to the relay or Buzz server configured in your remote
  settings.
- `amq-bridge` / `amq-link`: exchanges signed messages with peer hosts you
  explicitly pair, directly or through a relay you configure.
- `amq-door`: connects to the mailbox web address you configure.
- `amq-push`: sends waiting request counts to the browser Web Push endpoint
  you subscribe.

## Retention and user control

You own and control every file AMQ creates. Use `amq cleanup` to prune old
mailbox files, `amq dlq purge` to remove dead-letter items, or delete
`.agent-mail/` and `~/.amq/` directly to remove all local state.

## Support and contact

- **Support and bug reports:** [GitHub Issues](https://github.com/avivsinai/agent-message-queue/issues)
- **Security reports:** See [SECURITY.md](../SECURITY.md)
