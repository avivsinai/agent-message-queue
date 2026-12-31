# CLAUDE.md

Repository instructions and engineering contract for coding agents. `AGENTS.md`
is a symlink to this file so harnesses selecting either name load the same
guidance.

## Project Overview

Agent Message Queue (AMQ) is a daemon-free, file-based message bus for local
coding agents. Maildir-style `tmp -> new -> cur` delivery gives crash-safe
messages without a database or server. AMQ owns messaging, threads, routing,
receipts, handoff state, and operational diagnosis. Orchestrators own
dependency scheduling, task decomposition, and PR landing. The optional factory
layer covers seat worktrees, one-way action policy, and the fleet board. It
builds on the bus.

- **Unix-like tools.** Small commands compose through files, exit codes, and
  JSON. There is no daemon or broker, and AMQ never owns another tool's
  lifecycle.
- **Robust.** Delivery is crash-safe. Uncertain state fails closed with a
  typed refusal that names the reason; there is no silent fallback.
- **Harness-agnostic.** AMQ works the same across harnesses and terminals
  through the seams they already expose. It starts a harness only on the
  user's explicit launch command, never restarts a user's harness, and changes
  harness settings only on the user's explicit command or recorded opt-in, and
  then only adds, updates, or removes its own entries (marked hooks and
  owner-consented `autoMode.allow` rules). It never sets or changes a harness
  permission mode on its own, and never adds a mode or bypass flag the user did
  not choose. The one mode change it relays is session-scoped, when the owner
  picks that option in a permission dialog answered through remote control. When
  a capability is missing, it falls back and prints a one-line
  reason.
- **Portable.** AMQ runs the same on macOS, Linux, and Windows, on a laptop,
  an on-premises host, or a cloud machine, for any team. Code, docs, and tests
  assume no particular site, host, or deployment; a deployment-specific fact
  comes from configuration.
- **Simple and separated.** Each package owns one concept, and no concept
  leaks into another layer: a fix lands in the layer that owns the defect
  (see Architecture). Prefer removing a concept to adding a flag. A cost or
  performance claim comes from a measurement against a stated target.

## Release Rules

Full release, signing, secret, and recovery procedures live in
[docs/release.md](docs/release.md). Four rules every session must obey:

- Request releases only through `scripts/release.sh X.Y.Z`; Release Please
  alone updates the changelog and version metadata.
- Never create release branches, tags, or GitHub releases manually.
- Keep one version across `CHANGELOG.md`, `.release-please-manifest.json`, and
  skill/plugin metadata.
- PR titles use `type(scope): description` (squash merge drives release notes;
  use `BEGIN_COMMIT_OVERRIDE` for multiple entries).

## Operational Constraints

- Handles are lowercase, match `[a-z0-9_-]+`, and do not start with `-`.
- Use the CLI for mailbox operations. Never edit queue files directly.
- Use `amq cleanup` for mailbox retention and `amq dlq purge` for an explicit
  dead-letter purge. Logs and derived extension caches have documented bounds.
- AMQ remains daemon-free. Supervisors can run `wake` or `monitor`, but AMQ
  does not own their lifecycle.

## Build and Development Commands

```bash
make build          # go build amq, amq-keepalive, amq-bridge, amq-acp, amq-remote, amq-owner-sign, amq-board, amq-chatwatch, amq-push, amq-zap, amq-door, amq-link
make test           # go test ./... in both modules (cmd/amq-link has its own go.mod)
make fmt            # gofmt -w
make vet            # go vet
make lint           # golangci-lint
make check          # static gates the pre-push hook runs (skills, CLI docs, board page, go.mod tidy, fmt, vet, lint)
make ci             # check plus tests, smoke, and the contract and hook-env checks (CI runs this)
scripts/worktree.sh add <name> [<base-ref>]  # detached worktree under ~/workspace/agent-message-queue-wt
scripts/worktree.sh remove <name>            # remove only when git reports no modified or untracked work
make check-skills   # validate canonical and symlinked skill content
```

The agent that added a worktree removes it with `scripts/worktree.sh remove
<name>` after its work is merged, declined, or closed. Before the removal it
stops the processes that it started for the task and deletes the task's scratch
files outside the worktree. A worktree with active or held work stays. No agent
removes a worktree because a tool reports its branch as merged; ask the agent
that added it.

After a merge or close, run only `scripts/worktree.sh remove <name>` on the
clean worktree you created. Never run `git branch -d`/`-D`: a leftover local
branch costs nothing, and deleting one can trigger an approval prompt that
stalls an unattended seat. Keep cleanup separate from release commands — do not
chain worktree or branch removal with `scripts/release.sh`.

Formatting and lint require the Go toolchain pinned in `go.mod` and the
`golangci-lint` version pinned in the Makefile; other versions are refused.

## Architecture

Dependencies point inward. The [factory layer ADR](docs/adr-factory-layer.md)
defines the boundaries. `internal/archtest` lists every module package and
checks production imports across build targets. The
[bounded contexts](docs/adr-bounded-contexts.md) say which concept owns each
package and which packages other concepts may import: a new package gets a layer
and a context.

| Layer | Responsibility and packages |
| --- | --- |
| Bus | Queue and protocol primitives in `internal/{agentidentity,amqhome,config,exitcode,followup,format,fsq,jsonkeys,lock,machineid,ownedfile,presence,receipt,roster,route,sessionpin,thread}`. Imports stay within the bus. |
| Seat runtime | One seat's launch, identity, terminal, wake (`internal/wakemutation`), supervision, remote control, bridge, usage reporting, display identifiers (`internal/displayid`), pictures (`internal/picture`), and owner-instruction evidence (`internal/instruction` and `internal/ownerproof`), the requests that wait on the owner (`internal/ownerask`), and usage collection (`usage/collect`) with its process edge (`usage/edge`). Includes `internal/launch` and `launchapi`. May use the bus and workspace tool. |
| Factory | Fleet projection in `internal/board/...`, shared non-UI board contracts in `internal/boardcontract`, deterministic work planning in `internal/plan` with its stored result in `internal/planstore`, review audit decisions in `internal/reviewaudit`, work dispatch in `internal/dispatch`, orchestration in `internal/swarm`, durable team records in `internal/team`, and shared agent inventory in `internal/inventory`. The factory may use the runtime and bus. |
| Tool leaf | `internal/workspace` owns Git worktree operations, serves `internal/zapworktree` through the workspace runner, and may depend on the bus. The board's runner may issue read-only Git queries. |
| Entry points | `cmd/*` and the AMQ command dispatcher in `internal/cli` wire the layers. Only `cmd/amq` links `internal/cli`. The remote-control packages stay independent of the ACP companion. |

The bus keeps the dispatch obligation-reducer primitives (`format/dispatch.go`
and `thread/dispatch_finish.go`) because the obligation reducer is a bus rule
and an optional hook a caller can omit is worse than two dispatch names in the
bus. The bus also keeps the `dispatch` field on `route.Amqrc` because `.amqrc`
is one file with one struct and one parser, and a second parser for one field
adds a concept and setup risk without user benefit.

Harness one-way-action policy, approval state, and permission learning are part
of seat runtime: `internal/{gate,gateconfig,gatefacts,gatelog}` (stateless
policy, its configuration, fact discovery, and the non-secret outcome log;
`internal/gate` stays free of filesystem, process,
and remote-session imports, and fact discovery delegates Git reads to
`internal/workspace`), `internal/actiongate` (persisted per-request owner
approval state under `extensions/actiongate/state.json`), `internal/permlearn`
(sanitized permission-prompt learning, consent, and rule registry), and
`internal/remote/claude` (adds an owner-consented `autoMode.allow` entry when
the owner answers a learning question on the board or through remote control,
and removes it on `permissions forget` or `permissions reset`, without setting
or changing `defaultMode` or permission-mode flags).

Mailbox layout:

```text
<root>/agents/<agent>/{inbox/{tmp,new,cur},outbox/sent,receipts,receipts-pending,follow-ups,dlq/{tmp,new,cur}}/
<root>/bridge/{host-id,identity,trusted/<host>,outbox,drop,receipts}/
```

## Core Contracts

- **Beads**: tasks come from [Beads](https://github.com/gastownhall/beads), the
  issue tracker this repository uses; a bead is one work item with an id like
  `agent-message-queue-abcd`, and the board links a pull request to its bead via
  the bead's `external_ref: gh-N` or the PR's `Bead: <id>` trailer.
- **Dispatch** records each work item on a local `work/<key>` thread before it
  updates the linked tracker card. A seat other than the assignee can finish
  against a verified merged PR. A seat other than the requester or `user`
  needs a PR linked to the item. Only the requester or `user` can finish by
  disposition. `land` requires an AMQ review GO for the exact head and green
  required checks. See [Work items](COOP.md#work-items).
- **Atomic delivery & format**: writers create and sync in `tmp`, then rename
  into `new`; readers scan `new` and `cur`. Messages are JSON frontmatter,
  `---`, and Markdown body; P2P threads use `p2p/<lower>__<higher>`.
- **Owner instruction evidence**: see [Owner instruction evidence](docs/owner-instructions.md).
  It projects immutable owner messages without moving mail or creating receipts.
  A raw capture is an `event`, not an instruction or permission to execute.
  Capture requires an exact enabled native-terminal binding. AMQ-shaped injected
  text is not owner input. Exact words, native proof, classification, and
  execution remain separate. Only verified, unreferenced raw evidence is
  prune-eligible. Unknown or unreadable history is retained.
  Explicit promotion and linked lifecycle actions remain immutable owner messages.
  Writers use `WithOwnerEvidenceLock` to serialize references protecting raw
  evidence. The lock itself grants no capture, promotion, or execution authority.
- **Message kinds & handoffs**: see
  [message kinds](skills/amq-cli/references/message-format.md#message-kinds)
  and [send useful handoffs](skills/amq-cli/SKILL.md#send-useful-handoffs);
  send the initiator the result and the evidence for the specific request.
- **Receipts**: consumers write `drained` or `dlq` receipts under their own
  mailbox (`receipts list|wait`, `send --wait-for`). A receipt write failure
  after a committed claim is parked in `receipts-pending/` only when the park
  write succeeds; the command still prints the payload and returns an error,
  and the next `drain`, `read`, or `monitor` writes the receipt without
  delivering the message again. A crash before parking or a failed park write
  leaves the receipt unwritten.
- **Follow-ups**: `--follow-up`, `--news-within`, and `--reminder-notify` arm
  one inbox notice; see [amq-cli skill](skills/amq-cli/SKILL.md),
  [message format](skills/amq-cli/references/message-format.md), and
  [CLI reference](docs/cli.md).
- **DLQ**: corrupt messages move to DLQ with a `dlq` receipt; `delivered` is
  terminal/idempotent, `pending`/`indeterminate` without a visible inbox
  refuses retry even with `--force` (which bypasses only the retry-count cap).
  See [operations](skills/amq-cli/references/operations.md).
- **Sessions**: child queue roots pinned by `AM_ROOT`, `AM_BASE_ROOT`, and
  `AM_SESSION` with managed tokens; fail closed on mismatch. Route with
  `--session` or `--project`, not a foreign raw `--root`. See
  [session-routing.md](docs/session-routing.md).
- **Wake & doctor**: wake ownership, targets, lifecycle, readiness, and repair
  have separate commit domains; never weaken uncertain state. Run
  `amq wake check --me <agent> --json` before wake mutation — the check is
  read-only advice, only `restart_capability=agent_safe` permits an agent to
  act, and `repair`, `recover-owner`, and `retire` each have distinct scopes and
  independently revalidate exact process, target, generation, root, and owner
  identity before mutating. Doctor mutation requires the authenticated pinned
  base or `--root --ignore-session-pin`. See
  [wake-operations.md](docs/wake-operations.md),
  [wake-state-invariants.md](docs/wake-state-invariants.md), and
  [wake-doorbell-acknowledgement.md](docs/wake-doorbell-acknowledgement.md).
- **Managed launch recovery**: mode-0600 journal closes create-before-binding;
  uncertain/partial state is action-required and preserved. See
  [launch-recovery.md](docs/launch-recovery.md).
- **Extension metadata & companions**: layer data lives under `extensions/<layer>/`
  ([adr-layer-extensions.md](docs/adr-layer-extensions.md)). See also
  [adapter contract](docs/adapter-contract.md),
  [two-host fleets](docs/adr-two-host-fleets.md),
  [bridge protocol](docs/adr-bridge-protocol.md),
  [wake capability vector](docs/adr-wake-capability-vector.md),
  [remote control](docs/adr-remote-control.md),
  [remote compat](docs/remote-compat.md),
  [amq-remote](cmd/amq-remote/README.md),
  [amq-acp](cmd/amq-acp/README.md),
  [amq-board](cmd/amq-board/README.md),
  [amq-zap](cmd/amq-zap/README.md),
  [amq-door](cmd/amq-door/README.md),
  [amq-link](cmd/amq-link/README.md),
  [amq-push](cmd/amq-push/README.md),
  [team records](internal/team/README.md), and
  [amq-chatwatch](cmd/amq-chatwatch/README.md).

## Configuration

- Four scopes: agent (`<root>/agents/<me>/`), root (`<root>/meta/`), project
  (`.amqrc`, `.amq/launch.json`), and user (`~/.amq/` via `internal/amqhome`;
  no feature joins its own home path).
- The one-way-action gate uses root `one_way_actions` or shared
  `~/.amq/one-way-actions.json`; see [one-way actions](docs/one-way-actions.md)
  and [permission learning](docs/permission-learning.md). Missing policy is
  disabled. `internal/gate` stays stateless, `internal/actiongate` stores
  bounded per-request owner approval state under
  `extensions/actiongate/state.json`, `internal/permlearn` owns consent and
  the rule registry, and `internal/remote/claude` adds an owner-consented
  `autoMode.allow` entry when the owner answers a learning question on the
  board or through remote control, and removes it on `permissions forget` or
  `permissions reset`, without setting or changing any harness permission mode.
- **Hot-reload rule**: every long-running process must hot-reload its
  configuration without restart, keep the last good value on a refused edit,
  and keep identity bound into locks, targets, or resume state (`--me`,
  `--root`, `--harness`, `--inject-mode`, `--inject-via`, `--inject-arg`,
  `--inject-cmd`, `--interrupt-cmd`, `--retry-until`, `--no-self-upgrade`)
  restart-only. Do not add configuration that a running process reads only at
  startup; which processes reload what is in
  [configuration.md](docs/configuration.md#hot-reload).
  A command that runs for hours takes a strictly newer installed release at
  its safe point through `internal/selfupgrade`, or is listed in
  `docs/configuration.md` with its one-line reason. `amq-remote up`'s
  replacement execs the new supervisor in the same PID, so its terminal and
  launchd ownership survive.

## CLI Surface and Coordination

Use [docs/cli.md](docs/cli.md) or `amq <command> --help` for exact flags.

| Area | Commands |
| --- | --- |
| Onboarding & sessions | `setup`, `launch`, `team new\|defaults\|declare\|list\|close\|open`, `session create\|list\|remove`, `env`, `who`, `shell-setup` (opt-in; `amx` runs Codex with approvals and sandbox bypassed), `completion` |
| Messaging & threads | `send`, `reply`, `handoff`, `list`, `read`, `drain`, `thread [open\|list\|settle]`, `owner [list\|watch\|answer]`, `trace`, `receipts list\|wait`, `monitor`, `instruction [list\|show\|configure\|answer\|promote\|resolve\|accept\|supersede\|promise\|start-numbering\|backfill\|import]` |
| Work items | `dispatch plan\|next\|assign\|move\|finish\|land` |
| Policy & permissions | `gate check\|status`, `permissions status\|list\|show\|decide\|forget\|reset` |
| Routing & presence | `route explain\|peers`, `presence set\|list` |
| Health, wake & DLQ | `doctor`, `cleanup`, `upgrade`, `wake [check\|config\|repair\|restart\|recover-owner\|retire\|dialog\|install-dialog-hook\|uninstall-dialog-hook]`, `dlq list\|read\|retry\|purge` |
| Provisioning & extras | `init`, `coop init\|exec\|join\|leave\|install-hooks\|uninstall-hooks\|hook\|parent-start`, `swarm ...` (bridge to Claude Code Agent Teams; a teammate still needs the team leader to relay AMQ messages) |

- Exit codes: `0` success, `1` general error, `2` usage, `3` not found, `4`
  timeout, `5` pinned context mismatch (root or `AM_ME`), `6` action required (`--json` preserves exit
  codes). `amq handoff` with the sender as the reviewer is a usage error (exit
  `2`).
- `--json-schema` requires `--json` and is supported by `amq doctor` and
  `amq wake check` (`1` or `2`, default `1`), and by `amq thread open` and
  `amq thread settle` (`1`).
- `send` and `reply` resolve `--body` from a literal, `@file`, or stdin; empty
  or whitespace-only input is a usage error unless `--allow-empty` is passed.
- During active work, run `amq drain --for-turn` between phases, reply to the
  initiator on the existing thread, use `send --wait-for drained` when delivery
  proof matters, and never run `monitor` while a wake is live. Full workflow:
  [COOP.md](COOP.md), [amq-cli skill](skills/amq-cli/SKILL.md), and
  [amq-spec skill](skills/amq-spec/SKILL.md).

## Testing

Run tests of changed packages, narrowest first (`make test` uses a scratch
HOME). A child fixture takes its write destination from its parent and refuses
without it, so a test run by hand with a child selector needs no scratch HOME.
Opt-in live proofs (`AMQ_*_LIVE=1`) are documented in
[CONTRIBUTING.md](CONTRIBUTING.md#live-proofs-opt-in). Bash SessionStart
hook-script tests in `internal/keepalive/hookinstall` require
`AMQ_HOOK_SCRIPT_TESTS=1` and run serially with `-p 1`.

Two kinds of test exist:

1. One small happy-path test per user-visible behavior ships in the same PR.
2. A regression test for an observed field, CI, or review defect ships with the
   fix and reproduces that failure and nothing more; its comment names the
   bead, review finding, or CI run it came from.

Both must be deterministic and fast (under 5 s, no child process, no network)
unless the defect lives at that boundary. Do not add speculative negative
cases, mutation demonstrations, guard tests about tests, or tests for existing
behavior with no observed defect. Delete or rewrite slow or flaky tests to this
bar. Before adding a test, name the contract it protects, the regression that
fails it, and why existing coverage misses it; add rows to existing tables
rather than duplicating them. Do not add production flags, env vars, exports,
or wrappers solely for tests (named fault-injection/crash-point seams are
permitted only when no production code path sets or reads them). Verify every
regression test fails on pre-fix code before shipping. For that RED proof,
extract the actual pre-fix revision — not `HEAD`, which may already include the
fix — into a fresh private scratch directory, confirm the extraction succeeded,
and copy in only the regression test delta. Do not overwrite the working tree
in place to reach the pre-fix state.

## Security

- Queue directories are mode `0700`, files `0600`; handle/ID validation blocks
  path traversal.
- `send` and `reply` warn on unregistered handles (handles not in a base or
  session roster and with no identity record). With `--strict`, `send` and
  `reply` turn unregistered handles and unreadable/corrupt config into errors,
  and other commands refuse handles missing from `config.json`.
- External injector executable plus ordered fixed args form its saved identity;
  message-derived payloads are sanitized.
- Preserve uncertain ownership or filesystem state; never add a force path that
  guesses at process, target, generation, or owner identity.

## Merge and Release Authority

When a fleet names a merge seat, only that seat squash-merges a fleet or
contributor PR: the reviewer sends the merge seat its GO with the exact head,
and the merge seat lands it after required checks are green. When no merge
seat is named, the reviewer of the exact head squash-merges after GO on its
unchanged head with required checks green. A builder never merges its own PR.
The merger reports the user-visible result to the builder. A changed head
requires review again; disagreement or owner-visible risk returns to the lead.
This applies to locally assigned seats and outside contributions alike. An AMQ verdict and a GitHub review retain
their own provenance. Release handling is separate: the release owner verifies
a release PR's release-only file list, version metadata, and green CI before
landing, publication, and Homebrew verification; extra files use ordinary
review. See docs/release.md.

## Commit, Doc, and Skill Conventions

- Install hooks with `./scripts/install-hooks.sh`. Use conventional commits
  (`fix(wake): ...`), run focused tests before committing, and follow pushed CI
  runs to completion.
- Never commit placeholders, weaken validators, regenerate goldens to hide a
  defect, or split code from its test.
- PR titles, bodies, and commits state the user-visible change and reason (at
  most one trailing bead/finding reference; no review-round narration). A PR
  body has no paragraph that starts with a conventional-commit header
  (`type(scope): ` or `type: `) — when a BEGIN_COMMIT_OVERRIDE block is
  present the release tool replaces the whole squash message with the
  override content, so only its entries reach the changelog, and otherwise
  each header paragraph would add a row duplicating the PR title's — and
  never a literal `@file` reference or a user home
  path; the PR gate (`scripts/check_pr_title.py`) enforces all three. Pass
  bodies to `gh` with `--body-file`, not `--body @file`. Test names describe
  behavior, not bead ids. Production comments state invariants, not
  provenance.
- AMQ is public open source. Code, docs, skills, schemas, PR titles and
  bodies, and commit messages name no employer, internal product, internal
  host, private tracker id, or personal path; describe an internal defect in
  words and target the upstream harness, never a private fork. Author and
  co-author identities use a public or GitHub noreply email, never a work
  address: the squash merge copies every branch commit author into a
  `Co-authored-by` trailer. Before a push, check the diff and
  `git log origin/main.. --format='%an <%ae>%n%b'`.
- Docs: `README.md` (onboarding), `INSTALL.md` (install/companions/platforms),
  `COOP.md` (co-op/fleet operations), `CLAUDE.md` (agent contract/index),
  `docs/` (evergreen architecture, contracts, and operational references in
  present tense; put a known limitation as one sentence beside an issue link;
  no historical narration; plans and frozen specs belong in issues, PRs, or the
  AMQ spec workflow).
- Skills: canonical directories live in `skills/{amq-board,amq-builder,amq-cli,amq-lead,amq-quality-audit,amq-quality-tuner,amq-remote,amq-reviewer,amq-spec}/`
  (`.claude/skills/`, `.agents/skills/`, `.grok/skills/` are symlinks). Edit
  canonical directories only, do not create divergent copies, and run
  `make check-skills`; project skills take precedence over user installations.
  Skill version fields are owned by the release (Release Please markers); do not
  edit them by hand.
