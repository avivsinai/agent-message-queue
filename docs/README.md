# Documentation

Start with the [README walkthrough](../README.md#quick-start) to connect two
agents in one repository. Command and flag syntax lives in the generated
[CLI reference](cli.md).

## Teach your agents

Install AMQ skills so your coding agents know the commands and role rules:

- [amq-cli](../skills/amq-cli/SKILL.md) — core messaging, inboxes, receipts,
  sessions, wake delivery, cross-project routing, and diagnostics.
- [amq-lead](../skills/amq-lead/SKILL.md) — lead a fleet: assign work, check
  stalled seats, review results, decide merges, and coordinate team lifecycle.
- [amq-builder](../skills/amq-builder/SKILL.md) — work as a builder seat:
  implement a scoped brief, hand the commit to a reviewer, and report results.
- [amq-reviewer](../skills/amq-reviewer/SKILL.md) — work as a reviewer seat:
  review a change you did not build and return exact-head findings.
- [amq-board](../skills/amq-board/SKILL.md) — read the fleet board for current
  work, stalled seats, and retrospective measurements.
- [amq-remote](../skills/amq-remote/SKILL.md) — bind, inspect, mirror, or
  disconnect a session's owner remote channel (`/amq-remote` / `$amq-remote`).
- [amq-spec](../skills/amq-spec/SKILL.md) — run two agents in parallel to
  research a design and converge on one specification.
- [amq-quality-audit](../skills/amq-quality-audit/SKILL.md) — opt-in audit of
  delivered task diffs against lead verdicts when the board audit gate is due.
- [amq-quality-tuner](../skills/amq-quality-tuner/SKILL.md) — opt-in
  coder-template proposal from reviewed audit misses when the tuner gate is due.

## Use AMQ alone

- [Install and update](../INSTALL.md) — binary and skill installation,
  platform support, and companion binaries.
- [Configuration](configuration.md) — configuration scopes, precedence, and
  the hot-reload contract.
- [Session routing](session-routing.md) — identities, roots, cross-session
  access, and worktree isolation.
- [Wake operations](wake-operations.md) — start, inspect, and choose the
  owning wake topic.
- Operate wakes: [inspection and recovery](wake/inspection.md),
  [doorbell delivery](wake/delivery.md), and
  [settings and self-upgrade](wake/settings.md).
- Harness dialog guards: [Claude Code](wake/claude-code.md),
  [Codex](wake/codex.md), [Cursor](wake/cursor.md), [agy](wake/agy.md),
  [Grok](wake/grok.md), and [pi](wake/pi.md).
- [Keepalive](amq-keepalive.md) — attach wake notifications to terminal
  targets and manage reattachment.
- [Trace a message](trace.md) — delivery evidence and its limits.
- [One-way actions](one-way-actions.md) — policy rules and approval workflow
  for irreversible tool calls.
- [Permission learning](permission-learning.md) — sanitized permission-prompt
  grouping and owner-consented `autoMode.allow` rules.
- [Security](../SECURITY.md) — local trust model and vulnerability reporting.

## Run a team

- [Co-op operations](../COOP.md) — start a fleet ([run a fleet](../COOP.md#run-a-fleet)),
  work items, session isolation, and desktop-app workflows.
- [Hub folder for a coordinator](coordinator-home.md) — one coordinator seat
  managing teams across several repositories.
- [Fleet board](../cmd/amq-board/README.md) — start the board, choose a view,
  and find its limits.
- Operate the board: [views](board/views.md), [live page](board/page.md),
  [teams](board/teams.md), [owner requests](board/owner-requests.md),
  [owner passkeys](board/owner-access.md), and [services](board/service.md).
- Inspect board data: [fleet health](board/fleet-health.md),
  [exports](board/exports.md), [usage and models](board/usage.md),
  [history](board/history.md), [sources and configuration](board/sources.md),
  [state and publication](board/publication.md), and
  [legacy compatibility](board/compatibility.md).
- [Team records](../internal/team/README.md) — persist completed launch
  declarations for board team views.
- [Owner notifications](../cmd/amq-push/README.md) — subscribe a browser or
  phone to waiting owner request counts.
- [Outside channels](owner-channels.md) — show waiting owner request counts and
  followed results in a menu bar, chat, or ntfy without answering them.
- [Owner instruction evidence](owner-instructions.md) — native terminal
  capture, immutable provenance, lifecycle, and retention.

## Connect computers

- [Bridge companion](../cmd/amq-bridge/README.md) — exchange messages between
  hosts and [onboard an intermittent host](../cmd/amq-bridge/README.md#intermittent-host-onboarding).
- [Link companion](../cmd/amq-link/README.md) — carry exchanges between paired
  hosts directly or through a private relay.
- [Zap companion](../cmd/amq-zap/README.md#move-a-project-to-another-host) —
  move a project queue and its Git worktrees between hosts.
- [Door companion](../cmd/amq-door/README.md) — give a mailbox to an agent
  that can only call a web address.

## Reach agents from outside

- [Remote companion](../cmd/amq-remote/README.md) — attach to a running
  harness session from Buzz, a linked server, or another client. Start with
  [installation and state](remote/start.md), then choose
  [relay connection rules](remote/relay.md#relay-connection-rules) or
  [approvals from Buzz](remote/approvals.md).
- [ACP companion](../cmd/amq-acp/README.md) — drive an AMQ handle or remote
  session from an ACP client, or run an ACP agent as an AMQ participant.
- [pi extension](../integrations/pi/README.md) — reach a live pi session from
  `amq-remote`; wire contract in [pi bridge protocol](pi-bridge-protocol.md).
- [Server link](remote-link-protocol.md) — `amq.remote.link/1` wire contract
  between `amq-remote` and a linked server, with
  [frame schema](../schemas/remote-link-v1.schema.json) and
  [golden fixtures](../testdata/link/README.md).
- [Chat watch companion](../cmd/amq-chatwatch/README.md) — deliver selected
  chat replies into a mailbox through a read-only external command.

## Integrate a tool

- [Adapter contract](adapter-contract.md) — convert external events into AMQ
  messages.
- [Launch API](launch-api.md) — version negotiation and prepare/apply
  integration for external launchers.
- [Extension metadata](adr-layer-extensions.md) — store layer-owned data
  without changing the mailbox format.

## Understand the design

- **Overview:** [Architecture](architecture.md) — philosophy, layers, context
  map, seams, and non-goals.
- **Boundaries:** [factory layer](adr-factory-layer.md) and
  [bounded contexts](adr-bounded-contexts.md).
- **Flow planning:** [flow planner](flow-planner.md) — facts/plan/act
  separation, index heuristic, unknown handling, laws, and `dispatch.plan`
  modes.
- **Routing:** [session routing and guard decisions](session-routing.md#session-guard).
- **Reviews:** [reviewer verdict field specification](review-verdict.md).
- **Launch:** [recovery and ownership](launch-recovery.md).
- **Wake:** [state invariants and lifecycle](wake-state-invariants.md),
  [doorbell acknowledgement](wake-doorbell-acknowledgement.md), and
  [adapter capabilities](adr-wake-capability-vector.md).
- **Cross-host delivery:** [two-host fleets](adr-two-host-fleets.md) and
  [bridge protocol](adr-bridge-protocol.md).
- **Remote sessions:** [remote-control design](adr-remote-control.md) and
  [compatibility evidence](remote-compat.md). Point-in-time research records
  under [research/](research/) (such as
  [Claude Code socket capture](research/r0-03-cc-socket-wire-capture.md)) grade
  evidence at capture time and are not current-truth statements.

## Contribute

- [Contributing](../CONTRIBUTING.md) — development workflow, live proofs, and
  review expectations.
- [Release procedures](release.md) — tagging, signing, and Homebrew
  verification.
- [CLAUDE.md](../CLAUDE.md) — repository contract for coding agents.
- [Release notes](../CHANGELOG.md) — version history.
