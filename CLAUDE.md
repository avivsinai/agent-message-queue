# CLAUDE.md

This is the repository instruction file for agents. `AGENTS.md` is a symlink
to this file so harnesses that select either name load the same guidance.

## Project Overview

Agent Message Queue (AMQ) is a daemon-free, file-based message bus for local
coding agents. Maildir-style `tmp -> new -> cur` delivery gives crash-safe
messages without a database or server. AMQ owns messaging, threads, routing,
receipts, handoff state, and operational diagnosis. Orchestrators continue to
own worktrees, dependency scheduling, task decomposition, and PR landing.

- **Unix-like tools.** Small commands compose through files, exit codes, and
  JSON. There is no daemon or broker, and AMQ never owns another tool's
  lifecycle.
- **Robust.** Delivery is crash-safe. Uncertain state fails closed with a
  typed refusal that names the reason; there is no silent fallback.
- **Harness-agnostic.** AMQ works the same across harnesses and terminals
  through the seams they already expose. It starts a harness only on the
  user's explicit launch command, and it never restarts or reconfigures a
  user's harness. When a capability is missing, it falls back and prints a
  one-line reason.

## Release Contract

- Run `scripts/release.sh X.Y.Z` to request a release PR on `main`. Release
  Please alone updates the changelog and version metadata from conventional
  squash commits. Push and publication events only reconcile release labels.
  Do not create release branches, tags, or GitHub releases manually.
- A push to `main` updates this repository's entry in the AvivSinai
  marketplace.
- Keep one version across `CHANGELOG.md`, `.release-please-manifest.json`, and
  skill/plugin metadata. After the release PR merges, `release-tag.yml` verifies the exact merged
  release PR, metadata, tests, and embedded versions. A repository-scoped GitHub
  App creates the immutable tag; `release.yml` publishes GitHub, Homebrew, and
  Scoop artifacts from that tag. Existing tags can be dispatched again for
  recovery.
- Configure `RELEASE_APP_CLIENT_ID` as a repository variable and
  `RELEASE_APP_PRIVATE_KEY` as a repository secret. The App needs repository
  contents and pull-request write permissions. PR and tag creation fail
  closed without an App token. The publisher uses the default workflow token
  for the GitHub release and, when `RELEASE_APP_CLIENT_ID` is set, mints an App
  token for the tap and Scoop repositories, falling back to
  `HOMEBREW_TAP_GITHUB_TOKEN`. The `skill-publish` job needs `SKILD_AUTH_JSON`.
  Keep App-only tag protection disabled until an App-created release has been
  verified; then permit App tag creation and prohibit updates and deletion.
- `scripts/codesign-macos.sh` signs every macOS binary with a Developer ID,
  hardened runtime, and the Apple Events entitlement, then notarizes it, when
  these repository secrets are set: `APPLE_TEAM_ID`,
  `APPLE_DEVELOPER_ID_P12_BASE64` (base64 of a .p12 that holds the "Developer
  ID Application" certificate, its key, and the Developer ID intermediate),
  `APPLE_DEVELOPER_ID_P12_PASSWORD`, `APPLE_NOTARY_ISSUER_ID`,
  `APPLE_NOTARY_KEY_ID`, and `APPLE_NOTARY_KEY_P8_BASE64` (base64 of an App
  Store Connect API .p8). Set all six or none: with none, the release warns and
  signs ad-hoc; with some, it fails. macOS keys privacy grants such as
  Automation to the code identity, which for ad-hoc code changes on every
  build, so users grant again after each upgrade; Developer ID grants survive
  upgrades. Keep the `io.github.avivsinai.<binary>` identifiers: a changed
  identifier or team makes every user grant again. The Homebrew formula only
  installs the binaries; never add a re-sign step there, because it would
  replace the Developer ID signature.
- `make build` and GoReleaser embed the same bare semver (for example `0.63.0`,
  not `v0.63.0`); the Makefile strips one leading `v` from `VERSION`.
- PR titles use `type(scope): description`. Squash merge makes the title the
  conventional commit on `main`. Use `BEGIN_COMMIT_OVERRIDE` in the PR body,
  or edit the release PR, when release notes need multiple entries. Each entry
  is one conventional header of at most 72 characters, separated by a blank
  line.
- `verify-brew-release.yml` runs when `release.yml` actually publishes a
  release, and on demand, to confirm the published release installs from the
  real `avivsinai/tap/amq` formula. It ignores non-release merges (where
  `release.yml` completes but its own `release` job stays skipped) and
  drafts or prereleases. It retries the tap refresh and install for up to 6
  attempts to absorb tap propagation lag, then requires `amq --version` to
  match the released tag and runs an init/send/drain round trip against a
  throwaway queue root to prove the installed binary works end to end. It
  never writes to the tap.

## Operational Constraints

- Handles are lowercase, match `[a-z0-9_-]+`, and do not start with `-`.
- Use the CLI for mailbox operations. Never edit queue files directly.
- Use `amq cleanup` for mailbox retention and `amq dlq purge` for an explicit
  dead-letter purge. Logs and derived extension caches have their own documented
  bounds.
- AMQ remains daemon-free. Supervisors can run `wake` or `monitor`, but AMQ
  does not own their lifecycle.

## Build and Development Commands

```bash
make build          # go build amq, amq-keepalive, amq-bridge, amq-acp, amq-remote, amq-owner-sign, amq-board
make test           # go test ./...
make fmt            # gofmt -w
make vet            # go vet
make lint           # golangci-lint
make check          # static gates the pre-push hook runs (skills, CLI docs, board page, go.mod tidy, fmt, vet, lint)
make ci             # check plus tests, smoke, and the contract and hook-env checks (CI runs this)
scripts/worktree.sh add <name> [<base-ref>]  # create a detached worktree under ~/workspace/agent-message-queue-wt
scripts/worktree.sh remove <name>            # remove it only when git reports no modified or untracked work
make check-skills   # validate canonical and symlinked skill content
```

Formatting and lint use the toolchain pinned in `go.mod` and the golangci-lint
version in the Makefile; other versions are refused.

`make lint` and `make ci` require the linter version pinned in the Makefile.

## Architecture

```text
cmd/amq/                      CLI entry point
cmd/amq-keepalive/            macOS wake supervisor companion
cmd/amq-bridge/               Cross-host courier companion (apply-file + HTTPS, not Core)
cmd/amq-acp/                  Preview ACP v2 stdio companion (not Core)
cmd/amq-remote/               Remote-session companion (not Core)
cmd/amq-owner-sign/           Owner signer for a relay share or the machine grant; the key stays in its process
cmd/amq-board/                Fleet snapshot, source reads, and explicit local board actions
internal/acp/                 ACP v2 sessions, steering, and prompt delivery
internal/agentidentity/       Identity record an agent leaves in its mailbox
internal/amqhome/             The per-user AMQ home, ~/.amq
internal/archtest/            Package layering check on the import graph
internal/board/               Fleet board items, links, column table, and sources
internal/bridge/              Envelope, auth, and crash-idempotent local apply
internal/claudeidentity/      AMQ identity that coop join bound to a Claude Code session
internal/claudepeer/          Claude Code cross-session socket framing
internal/cli/                 Command handlers and routing policy
internal/codexidentity/       AMQ identity of Codex threads, from coop exec or coop join
internal/codexlaunch/         Managed launch tickets on Codex's native daemon
internal/config/              Queue and project configuration
internal/desktopnotice/       One short desktop notice through the platform's own tool
internal/dialogguard/         Wake dialog guard marker, hook command, and Claude guard
internal/execidentity/        AMQ identity of each process coop exec became
internal/exitcode/            Command exit codes and the errors that carry them
internal/followup/            Follow-up timers a sender arms and their one notice
internal/format/              JSON frontmatter plus Markdown message serialization
internal/fsq/                 Maildir delivery, atomic operations, and scans
internal/harness/             Per-harness facts: names, resume flags, wake typing
internal/hookfile/            Byte-surgery hooks-file editor with a per-file lock
internal/integration/         Shared adapter support for Symphony and Kanban
internal/keepalive/           Companion registry, adapters, hooks, and supervision
internal/launch/              Plans, adapters, trust, leases, bindings, and resume state
internal/loginservice/        Neutral login-service unit render, manager calls, and log sink (amq-remote, amq-board)
internal/lock/                Advisory file locks
internal/notificationattempt/ Durable log of wake notification attempts
internal/presence/            Agent presence metadata
internal/receipt/             Consumer-local drained and DLQ receipts
internal/relay/               Nostr relay transport with NIP-42 AUTH
internal/remote/              Endpoint, adapters, and request store for amq-remote
internal/roster/              How a root knows a handle: roster, identity, or neither
internal/route/               Project and Git boundaries a route starts from
internal/selfupgrade/         Image evidence and attempts for in-place upgrades
internal/sessionguard/        Shared fail-closed session decision table
internal/swarm/               Claude Code Agent Teams interoperability
internal/terminalrelay/       Terminal job control across a private PTY
internal/thread/              Cross-mailbox thread collection
internal/update/              Release update check and asset names
internal/usagecache/          Usage collector lock, journal, and fact snapshot
internal/usageformat/         Codex app-server wire format for plan limits
internal/usagehold/           Pure pacing of usage collection
internal/usagenormalize/      Meaning of Codex plan-limit replies
internal/usagetransport/      Bounded child process for one usage command
internal/wakecmd/             Owner slash commands a live wake types
internal/wakelock/            Reads and validates the wake lock
internal/writerlock/          Whether a Codex thread-writer lock is held
```

Mailbox layout:

```text
<root>/agents/<agent>/inbox/{tmp,new,cur}/
<root>/agents/<agent>/outbox/sent/
<root>/agents/<agent>/receipts/
<root>/agents/<agent>/receipts-pending/
<root>/agents/<agent>/follow-ups/
<root>/agents/<agent>/dlq/{tmp,new,cur}/
<root>/bridge/{host-id,identity,trusted/<host>,outbox,drop,receipts}/
```

## Core Concepts

**Beads**: tasks come from [Beads](https://github.com/gastownhall/beads), the
issue tracker this repository uses; a bead is one work item with an id like
`agent-message-queue-abcd`, and the board links a pull request to its bead via
the bead's `external_ref: gh-N` or the PR's `Bead: <id>` trailer.

**Atomic delivery**: Writers create and sync a file under `tmp`, then rename it
atomically into `new`. Readers scan only `new` and `cur`.

**Message format**: JSON frontmatter is followed by `---` and a Markdown body.
The header contains schema, ID, sender, recipients, thread, subject, creation
time, refs, priority, kind, labels, context, and optional reply-routing fields.
P2P thread names use `p2p/<lower_handle>__<higher_handle>`.

**Receipts**: Consumers write `drained` or `dlq` receipts under their own
mailbox. Use `receipts list`, `receipts wait`, or `send --wait-for` to inspect
delivery without treating a wake notification as consumption proof.
A receipt that fails to write after a committed claim is parked in
`receipts-pending/` when the park write succeeds; the command still prints the
payload and fails, and the next `drain`, `read`, or `monitor` writes the
receipt without delivering the message again. A crash between the claim and
the receipt write, or a failed park (for example a full disk), still leaves
that receipt unwritten.

**Follow-ups**: use `--follow-up 30m` on a send or reply to get one notice in the sender's
inbox when the time passes. A follow-up needs one recipient. For a todo,
question or review request, the reply that closes it cancels the timer. A
progress reply leaves it armed. For any other message, any reply from the
recipient cancels it. A live wake, the wait hook, or the next `drain`,
`read` or `monitor` checks the timer. The recipient sees the due time in
drain output as `Reply by:`.
With `--news-within 20m`, the sender gets one notice unless its inbox holds
a message from the recipient that was created after the original or that
references it. The clock asks whether the recipient is heard from: a report
on other work ends it too. Each completion timer still follows its own
request. Closing a request also ends its news clock. The recipient sees `News by:`.
`--reminder-notify wake|passive` sets the notification intent of either notice; the
default is wake.

**Sessions**: Named sessions are child queue roots. A participating shell is
pinned by `AM_ROOT`, `AM_BASE_ROOT`, and `AM_SESSION`; AMQ-managed identity
tokens authenticate roots. Participating commands fail closed on a mismatch.
Use `--session` or `--project` for routing, not a foreign raw `--root`. See
[Session routing and safety](docs/session-routing.md).

**Wake state**: Wake ownership, injector targets, lifecycle serialization,
readiness, and repair continuity have separate commit domains. Never infer one
from another or weaken an uncertain state. See [Wake operations](docs/wake-operations.md),
[wake state invariants](docs/wake-state-invariants.md), and the
[doorbell acknowledgement policy](docs/wake-doorbell-acknowledgement.md).

**Managed launch recovery**: A mode-0600 journal closes the create-before-binding
crash window. A matching binding is authoritative; otherwise the backend must
prove absent or adoptable state. Uncertain or partial state is action-required
and preserved. See [Managed launch recovery](docs/launch-recovery.md).

**Extension metadata**: Higher layers own data below
`<AM_ROOT>/extensions/<layer>/` or
`<AM_ROOT>/agents/<handle>/extensions/<layer>/`. AMQ does not execute extension
code and cleanup does not remove extension data. See
[the layer extension ADR](docs/adr-layer-extensions.md).

Two-host fleets, alias routing, and the v1 kill-list are
[the two-host fleets ADR](docs/adr-two-host-fleets.md). Companion `amq-bridge`
wire format is [the bridge protocol ADR](docs/adr-bridge-protocol.md); the
proven hop is `apply-file`, and HTTPS needs an operator-provided rendezvous.
Wake capability (no silent downgrade) is
[the wake capability-vector ADR](docs/adr-wake-capability-vector.md). Remote
control of a running harness session is
[the remote-control ADR](docs/adr-remote-control.md), with installed seams in
[the compatibility manifest](docs/remote-compat.md). Operator commands are
[the amq-remote companion](cmd/amq-remote/README.md). Preview
ACP v2 is [the amq-acp companion](cmd/amq-acp/README.md).

## Configuration

- Configuration lives in four scopes: agent (`<root>/agents/<me>/`), root
  (`<root>/meta/`), project (`.amqrc`, `.amq/launch.json`), and user
  (`~/.amq/`). New per-user files go under `~/.amq` through `internal/amqhome`;
  no feature joins its own home path.
- Rule: a long-running process must hot-reload its configuration. A change
  applies without a restart, a refused edit keeps the last good value, and
  identity bound into locks, targets, or resume state (`--me`, `--root`,
  `--inject-*`) is restart-only. Do not add configuration that a running
  process reads only at startup. Which processes reload what is in
  [Configuration](docs/configuration.md#hot-reload).

See [Configuration](docs/configuration.md).

## CLI Commands

Use the [generated CLI reference](docs/cli.md) or `amq <command> --help` for
exact flags. This table defines the owning workflow for each surface.

| Area | Commands | Contract |
| --- | --- | --- |
| Onboarding | `setup`, `launch` | Configure once, then reconcile and print or run the declared launch plan. The [README Getting started](README.md#getting-started) is canonical. |
| Sessions | `session create`, `session list`, `session resume` | Create explicitly, inspect available sessions, or resume stored conversations. |
| Shell context | `env`, `who`, `shell-setup`, `completion` | Set or inspect a complete context and configure shell integration. |
| Messaging | `send`, `reply`, `handoff`, `list`, `read`, `drain`, `thread`, `thread open`, `thread list`, `thread settle`, `trace` | Deliver, ingest, inspect, and follow conversations. `handoff` sends a review request for one commit and tells the requester of the request the caller owes, which stays open. `thread open` lists unanswered review requests, questions, and todos without reading bodies or moving messages. `thread settle` closes a requester's older requests to one owner per thread with one decision marker. Prefer `drain --for-turn` for handoffs. |
| Delivery proof | `receipts list`, `receipts wait` | Inspect consumer-local `drained` and `dlq` outcomes. |
| Live waits | `watch`, `monitor` | Wait for arrivals; `monitor` also drains and emits receipts. |
| Routing | `route explain`, `route peers`, `peer pair`, `presence set`, `presence list` | Explain a route, list the project's peers, pair with a peer, and publish or inspect advisory presence. |
| Health | `doctor`, `cleanup`, `upgrade` | Diagnose, perform explicit safe cleanup (including exact stuck launch journals and one empty agent mailbox), or update the binary. |
| Wake | `wake`, `wake check`, `wake config`, `wake repair`, `wake restart`, `wake recover-owner`, `wake retire`, `wake dialog`, `wake install-dialog-hook`, `wake uninstall-dialog-hook` | Notify, inspect capability, change live settings, and make identity-safe lifecycle changes; the dialog commands run and install the wake dialog guard hooks. |
| DLQ | `dlq list`, `dlq read`, `dlq retry`, `dlq purge` | Inspect and explicitly recover or purge corrupt messages. |
| Low-level provisioning | `init`, `coop init`, `coop exec`, `coop join`, `coop leave`, `coop install-hooks`, `coop uninstall-hooks`, `coop hook` | Create raw queues, enter an agent process, bind a running Claude Code session or Codex thread to a handle, or install and run the co-op hooks of Claude Code and Codex. See [COOP.md](COOP.md). |
| Swarm bridge | `swarm list`, `join`, `leave`, `tasks`, `claim`, `complete`, `fail`, `block`, `bridge` | Interoperate with Claude Code Agent Teams. |
| Integrations | `integration symphony`, `integration kanban` | Convert external lifecycle events into AMQ messages. See [the adapter contract](docs/adapter-contract.md). |

Exit codes are `0` success, `1` general error, `2` usage, `3` not found, `4`
timeout, `5` context mismatch, and `6` action required. JSON output does not
change exit codes. `doctor`, `thread open`, `thread settle` and `wake check`
accept `--json-schema`; every other command does not define it. `amq handoff`
with the sender as the reviewer is a usage error (exit 2).

`send` and `reply` resolve `--body` from a literal, `@file`, or stdin. Empty or
whitespace-only input is a usage error unless `--allow-empty` is explicit.

## Message kinds

For kinds and default priorities, see
[message kinds](skills/amq-cli/references/message-format.md#message-kinds). For
progress, completion, cancellation and settlement, follow
[send useful handoffs](skills/amq-cli/SKILL.md#send-useful-handoffs). Send the
initiator the result and the evidence for the specific request.

## Dead Letter Queue

`read`, `drain`, and `monitor` move messages with invalid serialization or
headers to DLQ and emit a `dlq` receipt. The envelope records the parse error,
retry count, and retry state. A successful retry keeps a terminal audit in
`dlq/cur` until explicit purge.

`delivered` is terminal and idempotent. `pending` or legacy `indeterminate`
without a visible inbox destination refuses retry, including with `--force`.
The flag bypasses only the retry-count limit. Bulk JSON separates new retries,
already-delivered records, and skipped records.

## Doctor and Wake Operations

`doctor` checks installation, root selection, permissions, configuration, and
skill setup. `--ops` adds queue depth, sibling backlogs, DLQ age, presence,
wake health, worktree diagnostics, and integration hints.

Mailbox and wake repair preserve existing messages and fail closed on unsafe
paths, symlinks, conflicting session pins, or concurrent replacement. Doctor
can inspect an explicit mismatched root, but mutation requires the
authenticated pinned base or explicit `--root --ignore-session-pin`.

Before wake mutation, run `amq wake check --me <agent> --json`. Only
`restart_capability=agent_safe` permits agent-side action. Repair, owner
recovery, and retirement revalidate exact identity and have distinct scopes.
See [Wake operations](docs/wake-operations.md) for the full contract.

## Coordination Workflows

During active work, run `amq drain --for-turn` between phases. Use
`send --wait-for drained` when delivery proof matters. Use `watch` only when no
wake is live for you; a live wake already delivers a doorbell, and a blocking
wait would hold your turn while the doorbell queues behind it. Reply to the
initiator, preserve the existing thread, send status at start and phase
boundaries, and finish with changes and verification.

The [co-op guide](COOP.md) owns peer roles, phased flow, wake use, supervisor
recipes, and troubleshooting. The `amq-cli` skill owns agent-facing command
mechanics. The `amq-spec` skill owns research-discuss-draft-review workflows
and the human approval gate. Swarm mode is a bridge to Claude Code Agent Teams;
AMQ messages to a teammate still require the team leader to relay them.

## Testing

Run the tests of the packages you changed, narrowest first. The pre-push hook
runs `make check`; CI runs the full `make ci` suite. `make test` runs with a
scratch HOME. A child fixture takes its write destination from its parent and
refuses without it, so a test run by hand with a child selector needs no scratch
HOME. Useful focused commands include:

```bash
go test ./internal/fsq -run TestMaildir
go test ./internal/cli -run '<relevant test>'
go test ./internal/sessionguard
make check-skills
```

Opt-in live proofs (`AMQ_CMUX_LIVE`, `AMQ_GHOSTTY_LIVE`, `AMQ_CLAUDE_LIVE`,
`AMQ_CODEX_LIVE`, `AMQ_TMUX_LIVE`, `AMQ_AGY_LIVE`, `AMQ_WAKE_SELF_UPGRADE_PTY_LIVE`) skip unless the env is `1`. They are not
part of `make ci`. Commands are in
[Contributing: live proofs](CONTRIBUTING.md#live-proofs-opt-in).

SessionStart hook-script tests in `internal/keepalive/hookinstall` run the real
Bash script and skip unless `AMQ_HOOK_SCRIPT_TESTS=1`. Linux and macOS CI run
them with `-p 1` in a separate serial step, outside the parallel package suite.

Two kinds of test exist. One small happy-path test per user-visible behavior
ships in the same PR as the behavior. A regression test for a defect observed
in the field, in CI, or by pre-merge review ships in the same PR as the fix and
reproduces that failure and nothing more; its comment names the bead, review
finding, or CI run it came from.
Both are deterministic and fast (under 5 seconds, no child process, no
network) unless the observed defect lives at exactly that boundary and cannot
be reproduced without it. Do not add speculative negative cases, mutation
demonstrations, guard tests about tests, or tests for existing behavior with
no observed defect. A slow or flaky test is deleted or rewritten to this bar,
not tuned.

Before you add a test, name the contract it protects, the regression that
makes it fail, and why existing coverage misses it. Each contract has one
keeper at its strongest boundary: add a row to that table, not a near
duplicate. A test that needs an export, flag, env var, or wrapper that no
production caller uses belongs at the real boundary instead. A package may
export a named fault-injection or crash-point seam for out-of-package
regression tests only when no production code path sets or reads it. A
regression test must fail on the pre-fix code; check that privately before it
ships.

## Security

- Queue directories use mode 0700 and files use mode 0600.
- Handle and message ID validation prevents path traversal.
- `send` and `reply` warn about an unregistered sender or recipient (in no
  base or session roster and with no identity record); `--strict` makes that
  an error, and on other commands still refuses a handle missing from the
  root's config.json.
- With `--strict`, unreadable or corrupt configuration is also an error.
- External injectors execute local code. Their executable and ordered fixed
  arguments form the saved identity; message-derived payloads are sanitized.
- Preserve uncertain ownership or filesystem state. Never add a force path
  that guesses at process, target, generation, or owner identity.

## Commit Conventions

- Install the repository hooks with `./scripts/install-hooks.sh`.
- Use conventional, descriptive commits such as
  `fix(wake): preserve replacement generation`.
- Run the focused tests before committing and follow every pushed CI run to
  completion.
- Do not commit placeholders, weaken a validator, regenerate goldens to hide a
  defect, or split code from the test that ships with it.
- PR titles, PR bodies, and commit messages state the user-visible change and
  the reason. A bead id or review finding may appear once, at the end, as a
  reference. Do not add review-round labels or narrate rulings. Test names
  describe behavior, not bead ids.
- Production code comments state invariants, not provenance: no bead ids,
  review rounds, or reviewer names. Test comments follow the Testing rule.

## Documentation Policy

- Keep `README.md` as the canonical onboarding path and `INSTALL.md` as the
  one home for install, companion, and platform facts.
- Keep `COOP.md` as the full co-op and supervisor operations guide.
- Keep `CLAUDE.md` as a concise project index and engineering contract.
- Keep `docs/` evergreen: architecture, protocol contracts, and operational
  references only. Plans and frozen specs belong in issues, PRs, or the AMQ
  spec workflow.
- Describe current behavior in present tense. Put one-sentence known
  limitations beside an issue link instead of adding historical narration.

## Skill Development

Canonical skills live in `skills/amq-board/`, `skills/amq-cli/`,
`skills/amq-lead/`, `skills/amq-remote/`, and `skills/amq-spec/`.
`.claude/skills/`, `.agents/skills/`, and `.grok/skills/` are symlinks to those
directories so local runs use repository changes. Project skills take
precedence over user installations.

Edit only the canonical directory, bump skill metadata when publishing, run
`make check-skills`, and test the project-local skill. Do not create divergent
copies. See the [README skill install](README.md#2-install-skill) for
installed-skill commands.
