# Architecture

AMQ coordinates coding agents through plain files, small commands, and strict
package boundaries. This page shows how a request flows through the system,
how user-facing parts map to bounded contexts and layers, what seams connect
external tools, and what AMQ intentionally leaves out. Detailed decisions live
in the ADRs linked at the bottom.

## How a request moves through AMQ

1. **Assign:** The lead runs `amq dispatch assign` (`amq`), which records the
   assignment on a local `work/<key>` thread and updates the tracker card.
2. **Queue:** `amq` writes the message into the builder's
   `agents/<builder>/inbox/tmp/`, syncs it, and renames it into `inbox/new/`.
3. **Wake:** `amq wake` / `amq-keepalive` watches the inbox and rings the
   builder's terminal target, recording the attempt in wake state.
4. **Build and hand off:** The builder runs `amq drain` (moving the file from
   `new/` to `cur/` and writing a `drained` receipt in `receipts/`), pushes a
   branch, and runs `amq handoff` with the exact commit SHA to the reviewer.
5. **Review:** The reviewer drains the handoff, inspects the commit, and sends
   a `review_response` verdict (`GO` or `NO-GO`) naming the exact head commit.
6. **Land:** The merge seat runs `amq dispatch land`, which checks the `GO`
   verdict for that head and green required checks before merging the PR and
   recording the finish on `work/<key>`.
7. **Observe:** `amq-board` projects the mailboxes, `work/*` threads, tracker
   items, and Git/PR state into a live read-only snapshot (`snapshot.json`) and
   web/terminal views.

## Parts and bounded contexts

Users choose from four parts. Each part maps to a set of bounded contexts:

| Part | Bounded contexts |
| --- | --- |
| **Messages** | Messaging, Chat watch |
| **Seats** | Seat launch, Wake and keepalive, Remote control, ACP companion, Action policy, Owner instructions, Host services, Workspace |
| **Team work** | Board, Flow planning, Dispatch and team, Usage, Owner notifications, Swarm bridge |
| **Several computers** | Host bridge, Host move (plus `amq-door` in Messaging) |

## Philosophy

- **Unix-like tools.** Small commands compose through files, exit codes, and
  JSON. The local queue has no broker or daemon, and AMQ never owns another
  tool's lifecycle.
  - Forbids: A queue broker or daemon, hidden control of another tool's lifecycle, and commands that cannot compose through files, exit codes, or JSON.
  - Held by: File delivery: `TestDeliverToInbox`. No harness start during preview: `TestGhosttyLaunchPreviewStartsNoGhostty`. No broker or daemon and command composition through exit codes or JSON: review only.
- **Robust.** Delivery uses Maildir-style `tmp -> new -> cur` atomic writes
  and syncs. Uncertain state fails closed with a typed refusal naming the
  reason; there is no silent fallback.
  - Forbids: Non-atomic queue writes, silent fallback, and guesses when delivery or ownership state is uncertain.
  - Held by: Atomic delivery: `TestDeliverToInbox`. Exclusive claims without replacement: `TestMoveNewToCurConcurrentClaimsSingleWinner` and `TestUnixNoReplacePublicationAndClaimPreservesCollision`. Post-rename sync failure: `TestMoveNewToCurPostRenameSyncFailureReportsCommittedClaim`. Unknown process state fails closed with a typed refusal: `TestCheckWriters`.
- **Harness-agnostic.** AMQ works across harnesses and terminals through the
  seams they expose. It starts a harness only on an explicit launch command,
  never restarts a user's harness, and modifies harness settings only on an
  explicit command or recorded opt-in—touching only its own marked hooks and
  owner-consented `autoMode.allow` entries. AMQ never sets or changes a
  harness permission mode on its own, and never adds a permission mode or
  bypass flag that the user did not choose; the only mode change it relays is
  session-scoped when the owner chooses that option in a remote permission
  dialog. When a capability is missing, AMQ falls back and prints a one-line
  reason.
  - Forbids: Implicit harness starts or restarts, edits to foreign hooks, unapproved permission or bypass changes, and silent capability fallback.
  - Held by: Explicit launch: `TestGhosttyLaunchPreviewStartsNoGhostty`. Owned hooks: `TestInstallPrunesStaleAMQHooksAndPreservesForeign`. Consented auto-mode rules: `TestAutoAllowRuleMustMatchDeliveredSummary`. Exact permission and bypass arguments: `TestClaudePlansUseExactMintAndResumeShapes` and `TestCommittedTrustAndBypassFlagsMatchSetupAndLaunch`. One capability refusal reason: `TestSetupCursorRefusalReportsTheSingleProbeReason`. Cross-harness operation, automatic harness restarts, and session-scoped remote mode relay: review only.
- **Portable.** AMQ runs on macOS, Linux, and Windows, on a laptop, an
  on-premises host, or a cloud machine. Code, docs, and tests assume no
  particular site, host, or deployment; deployment facts come from
  configuration.
  - Forbids: OS-only assumptions in shared code and hardcoded site, host, or deployment facts.
  - Held by: Linux, Windows, and macOS vet checks for changed packages: `make handoff-check`. Site, host, and deployment independence: review only.
- **Simple and separated.** Each package owns one concept and fixes land in
  the layer that owns the defect. Prefer removing a concept to adding a flag.
  Cost or performance claims come from measurements against a stated target.
  - Forbids: Outward or private cross-context imports, fixes in the wrong layer, avoidable flags, and unsupported cost or performance claims.
  - Held by: Inward imports: `TestBusImportsOnlyBus`, `TestRuntimeImportsOnlyInnerLayers`, `TestFactoryImportsOnlyInnerLayers`, and `TestWorkspaceImportsOnlyBus`. Bounded contexts: `TestContextsImportOnlyPublishedPackages`. Git mutations in their owning layer: `TestGitCommandsBelongToWorkspace`. Concept removal, flag avoidance, and measured claims: review only.

## Layers

Dependencies point inward. `internal/archtest` enforces every layer and
bounded-context rule across all build targets in CI.

| Layer | Responsibility | May import |
| --- | --- | --- |
| **Bus** | Queue files, atomic delivery, message format, threads, receipts, follow-ups, routing, presence, roster, session pins, and locks. | Bus only. |
| **Workspace** | Git worktree creation, removal, and inspection (`internal/workspace`). | Bus. |
| **Seat runtime** | Launching and supervising one seat, wake delivery, remote control, action policy, permission learning, owner instructions, usage collection, host bridge, host move, push notices, chat watch, and ACP. | Bus, workspace, runtime. |
| **Factory** | Fleet board projection, deterministic work planning, work dispatch, review audits, durable team records, shared agent inventory, and swarm bridge. | Bus, workspace, runtime, factory. |
| **Entry points** | `cmd/*` binaries and the `internal/cli` command dispatcher. | Any inward layer (subject to per-binary isolation rules). |

Key isolation invariants to keep in mind when adding imports:

- Only `cmd/amq` links `internal/cli`.
- `cmd/amq`, `internal/cli`, and `internal/dispatch` never link
  `internal/board/...`.
- Remote-control packages stay independent of `internal/acp`.
- Non-relay binaries never link `internal/relay`, Nostr, or WebSocket
  packages; `cmd/amq-link` keeps `libp2p` in its own `cmd/amq-link/go.mod`.
- Git mutations belong to `internal/workspace`; only allowlisted read-only
  Git queries for board inspection run outside it.
- Every binary that reaches `internal/fsq` (except `cmd/amq-owner-sign`)
  registers the host-move write fence (`zapfence.Register()`) at startup.

See `internal/archtest` for the complete enforced rule set.

## Context map

Each package below `entry` belongs to one bounded context with published and
private borders. The enforced Go table lives in
`internal/archtest/contexts_test.go`, and the rationale lives in
[docs/adr-bounded-contexts.md](adr-bounded-contexts.md).

```mermaid
flowchart TD
  subgraph Entry["Entry points (cmd/* & internal/cli)"]
    E_AMQ["amq · amq-door"]
    E_SEAT["amq-keepalive · amq-remote · amq-owner-sign · amq-acp"]
    E_TEAM["amq-board · amq-push · amq-chatwatch"]
    E_HOST["amq-bridge · amq-link · amq-zap"]
  end

  subgraph Factory["Factory layer"]
    F_BOARD["Board"]
    F_PLAN["Flow planning"]
    F_DISP["Dispatch & team"]
    F_SWARM["Swarm bridge"]
  end

  subgraph Runtime["Seat runtime layer"]
    R_LAUNCH["Seat launch"]
    R_WAKE["Wake & keepalive"]
    R_REMOTE["Remote control"]
    R_ACP["ACP companion"]
    R_POLICY["Action policy"]
    R_OWNER["Owner instructions"]
    R_USAGE["Usage"]
    R_PUSH["Owner notifications"]
    R_CHAT["Chat watch"]
    R_BRIDGE["Host bridge"]
    R_ZAP["Host move"]
    R_HOST["Host services"]
  end

  subgraph Tool["Tool leaf"]
    W_WS["Workspace (Git worktrees)"]
  end

  subgraph Bus["Bus layer"]
    B_MSG["Messaging (maildir, threads, receipts, routing, pins)"]
  end

  Entry --> Factory
  Entry --> Runtime
  Factory --> Runtime
  Factory --> W_WS
  Factory --> B_MSG
  Runtime --> W_WS
  Runtime --> B_MSG
  W_WS --> B_MSG
```

## Seams

AMQ separates core contracts from external tools through explicit seams:

| Seam | Interface / boundary | Built-in implementations |
| --- | --- | --- |
| **Harness adapters** | `internal/harness` (discovery), `launch.HarnessAdapter` (launch planning), `remote/core.Attachment` (live remote session), and pre-tool hooks (action policy). | Launch: `claude`, `codex`, `cursor-agent`, `grok`, `pi`, `agy`, `opencode`, `acp`. Remote: Claude, Codex, Pi, Agy, ACP host. Pre-tool gate: Claude `PreToolUse`, Pi `tool_call`. |
| **Launchers** | `launch.Backend` (with optional focus, reclaim, recovery, restart-adoption, and exit-observation interfaces). | `commands` (plan-only), `tmux`, `cmux`, `ghostty`, `rex`. |
| **Injectors** | `keepalive/adapter.Adapter` (with capability and inventory interfaces), plus `amq wake` direct targets. | `claudeprint`, `codexqueue`, `file`, `ghostty`, `cmux`, `claudedesktop`, `codexapp`, `tmux`, `--inject-cmd`, and Pi bridge. |
| **Transports** | `bridge/link` (local IPC to `amq-link`), `commanddial` (operator dial command), `bridge/xferv3` (signed transfer envelopes), and `internal/relay` (remote Nostr/WebSocket relay). | Local socket to `amq-link` (direct or private relay), custom dial command, and Nostr relays for `amq-remote`. |
| **Trackers** | `dispatch.Tracker` (`Resolve`, `Assign`, `Move`, `Close`) and read-only board sources in `internal/board/source`. | Beads (`--tracker beads`) or disabled (`--tracker none`); board reads Beads, GitHub, Claude tasks, Codex goals, and AMQ. |

## What AMQ does not do

- **No central broker or database.** Local queues are plain Maildir directories;
  each host owns its own queue.
- **No orchestrator policy.** AMQ records dispatch threads, review verdicts,
  and merge-gate checks; your lead seat or orchestrator decides task breakdown,
  scheduling, and when to land work.
- **No lifecycle ownership of user tools.** AMQ never restarts a user's
  harness or runs a hidden background supervisor on its own.
- **No silent permission escalation.** Missing policy leaves the one-way-action
  gate disabled; enabling or loosening harness permissions requires explicit
  owner action.

## Architecture decision records

- [Factory layer boundaries](adr-factory-layer.md)
- [Bounded contexts](adr-bounded-contexts.md)
- [Layer extension metadata](adr-layer-extensions.md)
- [Two-host fleets](adr-two-host-fleets.md)
- [Bridge protocol](adr-bridge-protocol.md)
- [Remote control design](adr-remote-control.md)
- [Wake capability vector](adr-wake-capability-vector.md)
