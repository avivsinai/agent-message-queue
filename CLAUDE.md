# CLAUDE.md

Repository contract for coding agents. `AGENTS.md` symlinks to this file so
harnesses selecting either name load the same rules.

AMQ runs a team of coding agents on your own computers through small programs
and Maildir-style files. AMQ never sets or changes a harness permission mode
on its own, and never adds a permission mode or bypass flag that the user did
not choose. See [docs/architecture.md](docs/architecture.md) for the
philosophy, layers, bounded contexts, and seams, and
[docs/README.md](docs/README.md) for the full documentation index.

## Release Contract

Full release, signing, secret, and recovery procedures live in
[docs/release.md](docs/release.md). Every session obeys four rules:

- Request releases only through `scripts/release.sh X.Y.Z`; Release Please
  alone updates the changelog and version metadata.
- Never create release branches, tags, or GitHub releases manually.
- Keep one version across `CHANGELOG.md`, `.release-please-manifest.json`, and
  skill/plugin metadata.
- PR titles use `type(scope): description` (squash merge drives release notes;
  use `BEGIN_COMMIT_OVERRIDE` for multiple entries).

## Build, Check, and Worktrees

```bash
make build          # build all AMQ binaries (amq + companions)
make test           # go test ./... in both modules (cmd/amq-link has its own go.mod)
make fmt            # gofmt -w
make vet            # go vet
make lint           # golangci-lint
make check          # all static gates; the pre-push hook runs two, CI the rest
make ci             # check plus tests, smoke, contract, and hook-env checks
make check-skills   # validate canonical and symlinked skill content
scripts/worktree.sh add <name> [<base-ref>]  # detached worktree under ~/workspace/agent-message-queue-wt
scripts/worktree.sh remove <name>            # remove only when clean
```

- Formatting and lint require the Go toolchain pinned in `go.mod` and the
  `golangci-lint` version pinned in `Makefile`; other versions are refused.
- The agent that added a worktree removes it with
  `scripts/worktree.sh remove <name>` after its work is merged, declined, or
  closed—stopping any processes it started and deleting external scratch files
  first. A worktree with active or held work stays. Never remove another
  agent's worktree because a tool reports its branch as merged; ask the agent
  that added it.
- Never run `git branch -d`/`-D` after merge or close: leftover local branches
  cost nothing and deleting them can trigger approval prompts. Keep worktree
  cleanup separate from `scripts/release.sh`.

## Architecture Boundaries

Dependencies point inward: `bus` ← `workspace` ← `runtime` ← `factory` ←
`entry`. `internal/archtest` enforces every layer and bounded-context rule
across all build targets ([docs/adr-factory-layer.md](docs/adr-factory-layer.md),
[docs/adr-bounded-contexts.md](docs/adr-bounded-contexts.md),
[docs/architecture.md](docs/architecture.md)). A new package gets a layer and
a bounded context.

- Fixes land in the layer that owns the defect.
- The bus keeps the dispatch obligation-reducer primitives
  (`format/dispatch.go`, `thread/dispatch_finish.go`) and `route.Amqrc`'s
  `dispatch` field (see [docs/adr-factory-layer.md](docs/adr-factory-layer.md)).
- One-way-action policy (`internal/{gate,gateconfig,gatefacts,gatelog}`),
  approval state (`internal/actiongate`), permission learning
  (`internal/permlearn`), and owner-consented `autoMode.allow` updates
  (`internal/remote/claude`) belong to seat runtime. `internal/gate` stays
  free of filesystem, process, and remote-session imports; fact discovery
  delegates Git reads to `internal/workspace`.

Mailbox layout:

```text
<root>/agents/<agent>/{inbox/{tmp,new,cur},outbox/sent,receipts,receipts-pending,follow-ups,dlq/{tmp,new,cur}}/
<root>/bridge/{host-id,identity,trusted/<host>,outbox,drop,receipts}/
```

## Core Contracts

- **Handles & CLI**: Handles are lowercase `[a-z0-9_-]+` (never starting with
  `-`). Use the CLI for mailbox operations—never edit queue files directly.
  Use `amq cleanup` for retention and `amq dlq purge` for explicit DLQ purges.
  Exact command syntax lives in [docs/cli.md](docs/cli.md).
- **Exit codes**: `0` success, `1` general error, `2` usage, `3` not found,
  `4` timeout, `5` pinned context mismatch (root or `AM_ME`), `6` action
  required (`--json` preserves exit codes). `amq handoff` with the sender as
  reviewer exits `2`. `--json-schema` requires `--json` (`doctor`,
  `wake check`: `1` or `2`; `thread open`, `thread settle`: `1`). `send` and
  `reply` reject empty/whitespace `--body` unless `--allow-empty` is passed.
- **Atomic delivery & receipts**: Writers create and sync in `tmp`, then
  rename into `new`; readers scan `new` and `cur`. P2P threads use
  `p2p/<lower>__<higher>`. Consumers write `drained` or `dlq` receipts under
  their own mailbox; a post-claim receipt write failure parks in
  `receipts-pending/` when the park write succeeds and retries on the next
  `drain`, `read`, or `monitor` without redelivering. A crash before parking
  or a failed park write leaves the receipt unwritten.
- **DLQ**: Corrupt messages move to DLQ with a `dlq` receipt. `delivered` is
  terminal/idempotent; `pending`/`indeterminate` without a visible inbox
  refuses retry even with `--force` (which bypasses only the retry-count cap).
- **Sessions & wake**: Child roots pinned by `AM_ROOT`, `AM_BASE_ROOT`, and
  `AM_SESSION` fail closed on mismatch; route with `--session` or `--project`,
  never a foreign raw `--root`. Run `amq wake check --me <agent> --json`
  before wake mutation—only `restart_capability=agent_safe` permits an agent
  to act, and `repair`, `recover-owner`, and `retire` independently revalidate
  exact process, target, generation, root, and owner identity. Doctor mutation
  requires the authenticated pinned base or `--root --ignore-session-pin`.
  Managed launch uses a mode-0600 journal and preserves uncertain/partial state.
- **Owner instruction evidence**: Raw captures are `event` records, not
  instructions or execution permission; capture requires an exact enabled
  native-terminal binding, and AMQ-shaped injected text is never owner input.
  Writers serialize evidence references with `WithOwnerEvidenceLock`, which
  grants no capture, promotion, or execution authority. See
  [docs/owner-instructions.md](docs/owner-instructions.md).
- **Beads & dispatch**: Work items come from Beads (`agent-message-queue-xxxx`);
  the board links a PR to its bead via `external_ref: gh-N` or a `Bead: <id>`
  trailer. Dispatch writes a local `work/<key>` thread before updating the
  tracker card. A seat other than the assignee can finish only against a
  verified merged PR, and only the requester or `user` can finish by
  disposition; `land` requires an AMQ review GO for the exact head and green
  required checks ([COOP.md#work-items](COOP.md#work-items)).
- **Coordination**: During active work, run `amq drain --for-turn` between
  phases, reply to the initiator on the existing thread with evidence for the
  request, use `send --wait-for drained` when delivery proof matters, and never
  run `monitor` while a wake is live.
- **Configuration & hot-reload**: Four scopes—agent, root, project, and user
  (`~/.amq/` via `internal/amqhome`; no feature joins its own home path).
  Every long-running process must hot-reload its configuration without restart,
  keep the last good value on a refused edit, and keep lock/target/resume
  identity flags restart-only (`docs/configuration.md#hot-reload`). Do not add
  configuration that a running process reads only at startup. Long-lived
  commands also self-upgrade at safe points via `internal/selfupgrade` (or
  document their one-line exception in `docs/configuration.md`); `amq-remote
  up`'s replacement execs the new supervisor in the same PID so terminal and
  launchd ownership survive.

## Testing

Run tests of changed packages, narrowest first (`make test` uses a scratch
HOME). A child test fixture takes its write destination from its parent and
refuses without it, so running a child selector by hand needs no scratch HOME.
Opt-in live proofs (`AMQ_*_LIVE=1`) are documented in
[CONTRIBUTING.md](CONTRIBUTING.md#live-proofs-opt-in). Bash SessionStart
hook-script tests in `internal/keepalive/hookinstall` require
`AMQ_HOOK_SCRIPT_TESTS=1` and `-p 1`.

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
fails it, and why existing coverage misses it; extend existing tables rather
than duplicating them. Do not add production flags, env vars, exports, or
wrappers solely for tests (named fault-injection/crash-point seams are
permitted only when no production code path sets or reads them).

Verify every regression test fails on pre-fix code before shipping: extract
the actual pre-fix revision—not `HEAD`, which may already include the fix—into
a fresh private scratch directory, confirm extraction succeeded, and copy in
only the regression test delta. Do not overwrite the working tree in place.

## Security

- Queue directories are mode `0700`, files `0600`; handle and ID validation
  blocks path traversal.
- `send` and `reply` warn on unregistered handles; `--strict` turns
  unregistered handles and corrupt config into errors, and other commands
  refuse handles missing from `config.json`.
- External injector executable plus ordered fixed args form its saved identity;
  message-derived payloads are sanitized.
- Preserve uncertain ownership or filesystem state; never add a force path
  that guesses process, target, generation, or owner identity.

## Merge and Release Authority

When a fleet names a merge seat, only that seat squash-merges a fleet or
contributor PR after receiving the reviewer's GO for the exact head and seeing
green required checks. When no merge seat is named, the reviewer of the exact
head squash-merges on the unchanged head with required checks green. A builder
never merges its own PR. The merger reports the user-visible result to the
builder. A changed head requires review again; disagreement or owner-visible
risk returns to the lead. An AMQ verdict and a GitHub review keep their own
provenance. Release PRs are verified and landed by the release owner
([docs/release.md](docs/release.md)).

## Commit, Doc, and Skill Conventions

- Install hooks with `./scripts/install-hooks.sh`. Use conventional commits
  (`fix(wake): ...`), run focused tests before committing, and follow pushed
  CI runs to completion.
- Never commit placeholders, weaken validators, regenerate goldens to hide a
  defect, or split code from its test.
- PR titles, bodies, and commits state the user-visible change and reason (at
  most one trailing bead/finding reference; no review-round narration). A PR
  body must not contain a paragraph starting with a conventional-commit header
  (`type(scope): ` or `type: `) unless inside a `BEGIN_COMMIT_OVERRIDE` block,
  never a literal `@file` reference, and never a user home path
  (`scripts/check_pr_title.py` enforces all three). Pass bodies to `gh` with
  `--body-file`, not `--body @file`. Test names describe behavior, not bead
  IDs. Production comments state invariants, not provenance.
- **Public open source**: Code, docs, skills, schemas, PRs, and commits name
  no employer, internal product, internal host, private tracker ID, or
  personal path. Describe an internal defect in words and target the upstream
  harness, never a private fork. Author and co-author identities use a public
  or GitHub noreply email, never a work address. Before pushing, inspect the
  diff and `git log origin/main.. --format='%an <%ae>%n%b'`.
- **Docs**: One page owns each fact; others link to it. Write in present
  tense, plain English, short sentences. Put a known limitation as one
  sentence beside an issue link; no historical narration. Plans and frozen
  specs belong in issues, PRs, or the AMQ spec workflow, not in `docs/`.
- **Skills**: Canonical directories live in `plugins/amq-cli/skills/<name>/`
  (`amq-board`, `amq-builder`, `amq-cli`, `amq-door`, `amq-hosts`, `amq-lead`,
  `amq-quality-audit`, `amq-quality-tuner`, `amq-remote`, `amq-reviewer`,
  `amq-spec`; `skills/`, `.claude/skills/`, `.agents/skills/`, and
  `.grok/skills/` are symlinks). Edit canonical directories only, run
  `make check-skills`, and never edit Release Please version fields by hand.
