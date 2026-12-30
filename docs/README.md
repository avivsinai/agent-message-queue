# Documentation

Start with the [README walkthrough](../README.md#getting-started) to connect
two agents. This index points to the guide for each task; command and flag
syntax comes from the [generated CLI reference](cli.md).

## Use AMQ

- [Install and update](../INSTALL.md) — binary and skill installation,
  platform support, and companion binaries.
- [Run a fleet](../COOP.md#run-a-fleet) — start three seats, dispatch work, review
  it and record the result. [Co-op operations](../COOP.md) covers session and
  notification setup.
- [Configuration](configuration.md) — where configuration lives, per-key
  precedence, and the hot-reload contract.
- [Work limits](wip-limits.md) — opt in to limits on tasks per seat and pull
  requests in review, and read their refusals.
- [One-way actions](one-way-actions.md) — policy rules and approval workflow
  for irreversible tool calls.
- [Permission learning](permission-learning.md) — sanitized permission-prompt
  grouping and owner-consented `autoMode.allow` rules.
- [Outside channels](owner-channels.md) — show the owner, in a menu bar or a
  push app, how many requests wait, without answering them.
- [Owner instruction evidence](owner-instructions.md) — configure native
  terminal capture, inspect immutable message provenance and lifecycle, and
  apply retention without changing instruction permission.
- [Hub folder for a coordinator](coordinator-home.md) — one coordinator seat
  in a hub folder for teams in many repositories.
- [Session routing](session-routing.md) — identities, roots, cross-session
  access, and worktree isolation.
- [Wake operations](wake-operations.md) — inspect, repair, recover, and
  retire notifications safely.
- [Trace a message](trace.md) — delivery evidence and its limits.
- [Keepalive](amq-keepalive.md) — attach notifications to terminal targets
  and manage reattachment.
- [Security](../SECURITY.md) — the local trust model and vulnerability reporting.

## Connect tools and hosts

- [Bridge companion](../cmd/amq-bridge/README.md) — exchange messages between hosts and [onboard an intermittent host](../cmd/amq-bridge/README.md#intermittent-host-onboarding).
- [ACP companion](../cmd/amq-acp/README.md) — drive an AMQ handle or a remote
  session from an ACP client, or run an ACP agent as an AMQ participant.
- [Remote companion](../cmd/amq-remote/README.md) — attach to a running harness
  session from Buzz, a linked server, or another client, including
  [relay connection rules](../cmd/amq-remote/README.md#relay-connection-rules) and
  [approvals from Buzz](../cmd/amq-remote/README.md#approvals-from-buzz).
- [pi extension](../integrations/pi/README.md) — reach a live pi session from
  `amq-remote`; its wire contract is the [pi bridge protocol](pi-bridge-protocol.md).
- [Server link](remote-link-protocol.md) — the `amq.remote.link/1` wire
  contract between `amq-remote` and a linked server, with its
  [frame schema](../schemas/remote-link-v1.schema.json) and
  [golden fixtures](../testdata/link/README.md).
- [Board guide](../cmd/amq-board/README.md) — publish a fleet board, read its
  views, and run the owner's local corrections.
- [Zap guide](../cmd/amq-zap/README.md#move-a-project-to-another-host) — move a queue and Git worktrees between hosts.
- [Door companion](../cmd/amq-door/README.md) — give a mailbox to an agent that can only call a web address.
- [Link companion](../cmd/amq-link/README.md) — carry exchanges between paired hosts
  directly or through a private relay.
- [Team records](../internal/team/README.md) — persist completed launch
  declarations for board team views.
- [Chat watch companion](../cmd/amq-chatwatch/README.md) — deliver selected conversation
  replies through an external read-only command.
- [Adapter contract](adapter-contract.md) — convert external events into messages.
- [Launch API](launch-api.md) — version negotiation and prepare/apply integration.
- [Extension metadata](adr-layer-extensions.md) — store layer-owned data without
  changing AMQ's mailbox format.

## Understand the design

- **Architecture:** [factory layer boundaries](adr-factory-layer.md) and
  [bounded contexts](adr-bounded-contexts.md), which say what each companion owns.
- **Routing:** [session routing and guard decisions](session-routing.md#session-guard).
- **Reviews:** [reviewer verdict field specification](review-verdict.md).
- **Launch:** [recovery and ownership](launch-recovery.md).
- **Wake:** [state invariants and lifecycle](wake-state-invariants.md),
  [doorbell acknowledgement](wake-doorbell-acknowledgement.md), and
  [adapter capabilities](adr-wake-capability-vector.md).
- **Cross-host delivery:** [two-host architecture](adr-two-host-fleets.md) and
  [bridge protocol](adr-bridge-protocol.md).
- **Remote sessions:** [remote-control design](adr-remote-control.md) and
  [compatibility evidence](remote-compat.md). A design describes the contract;
  a capability requires the evidence stated in the compatibility reference.
  Point-in-time research records live under [research/](research/); they grade
  the evidence behind a row and are not current-truth statements.

## Research (point in time)

- [Claude Code socket capture](research/r0-03-cc-socket-wire-capture.md) — what was
  true of Claude Code 2.1.278's cross-session socket; re-verify against the
  installed build before relying on any claim.

## Contribute or configure an agent

[Contributing](../CONTRIBUTING.md) covers development, and
[release procedures](release.md) cover tagging, signing, and Homebrew verification.
[CLAUDE.md](../CLAUDE.md)
contains repository-specific instructions for coding agents, not the public
CLI manual. The published [AMQ skill](../skills/amq-cli/SKILL.md) teaches agents
how to use AMQ; the [spec skill](../skills/amq-spec/SKILL.md) adds a collaborative
design workflow. The [quality-audit skill](../skills/amq-quality-audit/SKILL.md)
adds an opt-in audit of delivered work when its board gate is due. The
[quality-tuner skill](../skills/amq-quality-tuner/SKILL.md) adds an opt-in
coder-template proposal workflow when its board gate is due.
[Release notes](../CHANGELOG.md) record version history.
