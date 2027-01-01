# Contributing

Guide for building, testing, reviewing, and submitting an AMQ change. Release
owners follow [Release](docs/release.md); security reports follow
[Security](SECURITY.md#reporting-a-vulnerability).

AMQ accepts focused fixes, features, and documentation improvements. Read the
principles in CLAUDE.md (Project Overview) before you design or review a change.

## Ground rules

- Be respectful and professional. See the [code of conduct](CODE_OF_CONDUCT.md).
- Keep changes focused and small; prefer incremental PRs.

## Development

Use the Go toolchain in `go.mod`. `make lint` requires the version of
`golangci-lint` pinned in the Makefile. Documentation generation uses Python 3.

Install the pre-push hook from the primary checkout or a linked worktree. The
script writes to their common hooks directory. If `core.hooksPath` is configured,
check which hook Git will invoke.

```bash
./scripts/install-hooks.sh
```

The pre-push hook runs the public source guard and the format check, in a few
seconds. If it fails, fix the issues before pushing and never bypass it with
`--no-verify`. CI runs the other static gates of `make check` (vet, lint,
module, skill, and CLI-doc checks) on each pull request. CI vets and lints on
Linux, so run `make check` yourself before you push a change to a macOS or
Windows file. If you installed an older hook, rerun the script with `--force`
to replace it.

The hook and `make check` run `scripts/check_public_source.py`. CI cannot run
this local guard. It checks the current branch and the staged diff. It scans
added lines in each commit selected by `git log HEAD --not --remotes`, so a
commit on any remote-tracking ref counts as published. It also scans commit
messages and checks author, committer and `Co-authored-by` addresses, and
scans author and committer names for configured terms. Without remote-tracking
refs it refuses to run rather than scanning the whole history. Paths are
scanned only for files added by a commit or the staged diff; deleting or
renaming away a private path is allowed. Every message line is scanned for
work-domain addresses. Binary file contents and files with the `-diff`
attribute are outside this text check. Staged path matching uses Git's fixed
`a/` and `b/` prefixes. An uncommitted merge is refused when the other side
already published a matching path; the check passes after the merge is
committed. The check makes no network requests and runs only locally: CI runs
its synthetic and real-Git merge tests but never the live scan, because only
the local user knows which terms and work domains must stay private.

Set optional multi-valued Git configuration for literal, case-insensitive
private terms and work-email domains. Git config is shared by linked worktrees
and is never committed:

```sh
git config --add amq.publicSource.privateTerm local-project-label
git config --add amq.publicSource.workDomain work-example.invalid
```

A work-domain match includes subdomains. The gate also matches the current
user's resolved home path and login-name path forms. Other contributors' public
email domains are accepted. Empty configured values are errors. Do not put real
private terms in tests or documentation.

Then build and test:

```bash
make build
make fmt
go test ./internal/format  # Example: check the package you changed.
```

`cmd/amq-link` is a Go module of its own, which `go test ./...` does not reach:
test it with `go -C cmd/amq-link test ./...`, also after a change in a package
that it imports, such as `internal/bridge/linkipc`.

Run the tests for the packages you changed. `make ci` runs static checks, the
package suite, smoke, contract and hook-environment checks. Hosted CI runs a
separate race check for `./internal/remote/activity/`, `./cmd/amq-door`,
`./internal/bridge/link`, `./internal/bridge/linkipc` and `cmd/amq-link`. Run
installation and shared-home tests in an isolated environment.

When command help changes, run `make docs-cli` and include the regenerated
[CLI reference](docs/cli.md). Edit canonical agent skills under
`plugins/amq-cli/skills/` and run `make check-skills`; `skills/` and the other
skill paths are symlinks. This target also checks every `amq` and `amq-board`
command and flag in skill Markdown against the built CLI help and reports stale
references by file and line.

Do not change release or skill version fields for an ordinary contribution.
Maintainer release dispatch, tagging, codesigning, and recovery live in
[docs/release.md](docs/release.md). See [CLAUDE.md](CLAUDE.md) for the
engineering contract and testing bar.

## Live proofs (opt-in)

These checks start real provider processes or use a terminal surface. Run only
the relevant check in an operator-approved, isolated environment, not in a
shared agent session. They skip unless their environment switch is `1`.
Provider checks need the matching installed CLI and credentials; terminal
checks need the matching macOS application. The Pi clean-host proof only reads
OS process identity and requires a host with no running Pi; it starts and stops
no process. The chat-watch proof is different:
it starts only a private native fake reader and needs none of those external
providers or credentials. The relay pairing proof builds three binaries and
uses temporary homes, two local terminals and a loopback relay. It requires
no public server or account.

```bash
AMQ_RELAY_PAIR_LIVE=1 go -C cmd/amq-link test -race -run '^TestOneCommandRelayPairing$' -count=1 -v
AMQ_CMUX_LIVE=1 go test ./internal/keepalive/adapter -run '^TestCmuxLiveDiscoverProbe$' -count=1 -v
AMQ_GHOSTTY_LIVE=1 go test ./internal/keepalive/adapter -run '^TestGhosttyLiveDiscoverProbe$' -count=1 -v
AMQ_GHOSTTY_LIVE=1 AMQ_GHOSTTY_LIVE_GITSTATUS="<path-to-gitstatus>" go test ./internal/launch -run '^TestGhosttyLiveInteractiveShellRecovery$' -count=1 -v
AMQ_CLAUDE_LIVE=1 go test ./internal/keepalive/adapter -run '^TestClaudePrintLiveResumeAck$' -count=1 -v
AMQ_CODEX_LIVE=1 AMQ_CODEX_LIVE_THREAD="<scratch-thread-uuid>" go test ./internal/keepalive/adapter -run '^TestCodexQueueLiveEnqueue$' -count=1 -v
AMQ_TMUX_LIVE=1 go test ./internal/launch -run '^TestTmuxBackendLifecycleAndRecovery$' -count=1 -v
AMQ_REX_LIVE=1 go test ./internal/launch -run '^TestRexLiveLifecycle$' -count=1 -v
AMQ_PI_ADOPTION_LIVE=1 go test ./internal/launch/adoption -run '^TestLiveCleanHost' -count=1 -v
AMQ_AGY_LIVE=1 go test ./internal/acp/host -run '^TestAgyLiveRemembersAcrossHostRestart$' -count=1 -v
AMQ_WAKE_SELF_UPGRADE_PTY_LIVE=1 go test ./internal/cli -run '^Test(Darwin|Linux)WakeSelfUpgradeRealPTYStableSymlink$' -count=1 -v
AMQ_WAKE_INPUT_GUARD_PTY_LIVE=1 go test ./internal/cli -run '^TestWakeInputGuardRealPTY$' -count=1 -v
AMQ_CLAUDE_EXIT_LIVE=1 AMQ_CLAUDE_EXIT_LIVE_HOME="$HOME" go test ./internal/cli -run '^TestClaudeExitLiveRefusesHumanDraft$' -count=1 -v
AMQ_ZAP_DEMO_LIVE=1 go test ./cmd/amq-zap -run '^TestDemo(RoundTripWithLocalTransport|PreservesUnexpectedTopLevelFiles|RemoteCleanupRefusesUncertainOwnership)$' -count=1 -v
```

Read the selected test before running it. The tmux proof starts a private
tmux server on its own socket and removes it. The Rex proof runs on macOS
inside a pane of a scratch Rex session; it opens one tab in that session,
starts a stub command in its two panes, renames the tab, adds one pane of its
own, detaches one pane from the tab, and closes every pane it opened. The terminal probes create
and close windows or workspaces; use a dedicated application instance with no concurrent
users. The Claude exit proof uses private tmux servers and temporary Claude
configs with isolated dialog hooks and the existing macOS keychain. Raw and
paste modes each deliver a doorbell before close. A clean raw close types /exit
and the real seat exits. A clean paste close refuses, types nothing, and leaves
the seat alive because its read fact is not clean. In a second seat of each mode,
the test types a human draft after a doorbell, requires close to refuse with the
draft unchanged, then uses Claude's own Ctrl-C and /exit keys and closes the
vacant layout. A seat with no doorbell is not proof of draft detection. The Ghostty interactive shell recovery proof opens one disposable Ghostty
window using a test-owned `ZDOTDIR` and the explicitly supplied `gitstatus`
installation (leaving account dotfiles and existing panes untouched), logs the
helper revision and startup state, proves `seat replace` and `seat remove` on
an idle prompt, and proves exit 6 refusal with zero mutation for an attached
background job, a foreground job, and `exec` replacing the shell; an
unavailable backend or missing helper skips with no live-proof claim. The Claude check creates and resumes a scratch conversation. The agy check
runs the installed `agy` with its own login, in a temporary directory, for two
turns across a host restart. The Codex
check submits to the exact live thread you supply; replace the placeholder
with a disposable thread UUID and keep its writer open. Never omit that UUID:
the test otherwise selects an active thread. A skipped check is not a live result.

The chat-watch proof uses a private scratch HOME and AMQ queue. It builds the
real companion and a native fake reader, requires that reader to be called,
and verifies real scratch-inbox delivery, a constructed archive permalink,
duplicate handling, excluded-sender filtering, a typed authentication failure,
backoff, no credential or message
archive in watcher state, and literal treatment of a command-injection
canary. It pauses one reader and removes its watch, then checks that no
pending notice is delivered. It also checks the run lock, graceful shutdown
to idle presence and deadline cancellation of a reader descendant. No
network, browser, real provider account or real chat content is used.

The zap demo proof builds the real commands and exercises pairing, transfers
and cleanup through a local SSH shim, a PTY and a simulated two-kernel process
table. It uses only temporary homes and no live host or network. Its remote
cleanup cases execute the generated script with the local POSIX shell.

The input-guard proof starts a real `coop exec` and wake on private pseudo
terminals with a raw-mode reader that drains to EAGAIN and logs partial drafts.
It needs no vendor harness or credentials, and takes less than three minutes.

The wake self-upgrade proof replaces a binary through a real PTY-attached
wake daemon and takes about 40 seconds; run it alone in an isolated
environment, never in a shared agent session.

## Pull requests

- Include a clear description of the change and why it matters.
- Use a conventional title such as `feat: add routing` or
  `fix(wake): preserve input` so the squash commit drives release notes.
- Add a small happy-path test for new behavior, or a regression test that
  reproduces an observed defect. Keep tests focused and deterministic.
- Use a separate worktree when other people or agents share the checkout.
- Avoid reformatting unrelated code.

## Reporting issues

Please include:

- OS and AMQ version (and Go version if built from source)
- Exact command(s) run
- Expected vs actual behavior
- Relevant logs, with secrets and private message contents removed
