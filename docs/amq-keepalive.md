# AMQ keepalive

Reference for the **Seats** keepalive companion: terminal targets, injection,
reattachment, supervision, and platform limits. See
[Architecture](architecture.md#parts-and-bounded-contexts).

`amq-keepalive` keeps an AMQ wake bound to a terminal adapter target that an
operator explicitly registers. It is a companion binary, not a daemon and not
part of the core `amq` process. Wake state is created and retired through the
public AMQ CLI. The private registry of `amq-keepalive` lives in the keepalive
home: `~/.amq/keepalive/` on a new install, or an existing `~/.amq-keepalive/`.
If both exist, keepalive refuses until you remove the one that it names. See
[Configuration](configuration.md#keepalive-home).

## Build and version

`make build` creates `amq-keepalive` with the release version. Releases include
separate macOS and native Windows archives.

```sh
make build
./amq-keepalive --version
```

## Adapters and targets

Supported target forms include:

- `cmux:surface:<uuid>` for an exact cmux surface;
- `ghostty:terminal:<id>` for an exact Ghostty terminal;
- `codex-queue:thread:<uuid>` for a live Codex thread with an active writer;
- `claude-print:session:<uuid>` for an existing Claude Code session; and
- `file` targets for deterministic development and tests.

On native Windows, the supported contract is direct `inject` through
`codex-queue` or `claude-print`. `wake`, `coop exec`, `attach`, `reattach`, and
`supervise` remain outside the Windows contract. Use `inject` directly:

```powershell
amq-keepalive.exe inject codex-queue "codex-queue:thread:$env:CODEX_THREAD_ID" "check the AMQ inbox"
amq-keepalive.exe inject claude-print "claude-print:session:<uuid>" "check the AMQ inbox"
```

cmux short references such as `surface:2` are rejected because they can drift.
Targets are canonicalized and ambiguous or missing identity fails closed. The
cmux CLI is resolved from `AMQ_KEEPALIVE_CMUX`, `CMUX_BUNDLED_CLI_PATH`, `PATH`,
or standard application locations.

## Attach and reattach

Register without starting a wake when another owner will create it:

```sh
amq-keepalive reattach --adapter cmux --no-start
```

Register and start or reuse the exact wake directly:

```sh
amq-keepalive reattach --adapter cmux
```

`attach` adds a registration. `reattach` replaces registrations for the same
root and agent. Discovery and target validation run first: a differing,
ambiguous, or unavailable target leaves the old registration unchanged. Then
the new registration replaces the old ones as an inactive reservation, and
`reattach` waits for wake readiness. A matching live wake is reused only when
its injector and fixed target arguments match. When the wake fails to become
ready, the old registration is restored. When readiness is uncertain, the old
registration stays removed and the new reservation is kept for the supervisor
to converge. With `--no-start`, the new registration replaces the old one and
no readiness check runs.

Common identity flags are `--adapter`, `--target`, `--root`, `--base-root`,
`--session`, `--me`, `--amq`, `--self`, `--wake-ready-timeout`, and `--no-start`.
Omitted AMQ identity fields are resolved with `amq env --json`.

`--retire-detached` may retire a previous wake only after its saved target is
proven absent and AMQ rechecks process, injector, adapter, and target identity.
It never retargets a live wake.

## Supervisor and diagnostics

Run one reconciliation pass or a foreground loop:

```sh
amq-keepalive supervise --once
amq-keepalive supervise --interval 1m
amq-keepalive install-launchd
```

On macOS, `install-launchd` associates the unit with the signed `AMQ.app`
used for the Login Items label. Upgrades do not rewrite an installed unit;
rerun `install-launchd` to refresh an older definition.

The supervisor probes saved targets, starts or verifies exact wakes, and records
transition state. `doctor` prints the registry as JSON. `gc` is dry-run by
default; `gc --apply` forgets only entries detached for the requested age after
the target is proven absent and AMQ confirms exact wake retirement.

### Self-upgrade and rollback

The continuous supervisor checks the executable path named by its launch
arguments. It replaces the running image only with a strictly newer semantic
version that passes ownership, mode, identity, and hash checks. It does not
replace an equal or older image. The running process keeps its PID and command
arguments across `execve`.

Use release binaries for self-upgrade. Candidate discovery reads the recorded
`-X main.version` linker assignment without running the candidate. Versioned
`go install` and `-trimpath` builds do not provide the required candidate
metadata. Unknown metadata defers replacement. On macOS, the staged candidate
must also pass `/usr/bin/codesign --verify --strict`.

AMQ does not retain the previous image or roll back a successful replacement.
Recover a bad image by reinstalling or selecting a known-good package version.
An older rollback, an equal-version replacement, or a supervisor started with
`--no-self-upgrade` requires a service-manager restart. A corrupt or unsafe
upgrade state file disables self-upgrade and defers refresh.

To stop self-upgrade without a restart, write `settings.json` in the keepalive
home, beside `registry.json` (`~/.amq/keepalive/settings.json` on a new
install):

```json
{"schema":1,"settings":{"self_upgrade":false}}
```

The supervisor reads the file once per supervise pass and starts no
replacement while it says `false`. `true` does not enable a supervisor started
with `--no-self-upgrade`; it logs that a restart is needed. A refused file
(bad JSON, unknown key, newer schema, symlink) keeps the last good value and is
logged once; a supervisor that starts with a refused file runs without it.
`amq-keepalive doctor` shows the file's value under `self_upgrade`.
`AMQ_NO_SELF_UPGRADE=1` or `self_upgrade: false` in
`~/.amq/self-upgrade.json` also turns off replacement; the shared file
applies live and a refused edit retains its last good value.

Before replacement, keepalive's shared self-upgrade controller records a
bounded unsettled attempt and durable refusal memory across supervisor
restarts. A fresh matching unsettled attempt is refused until a healthy pass
settles it. This prevents immediate repeated replacement but cannot recover an
image that dies before its replacement process reaches maintenance.

### Detached wake diagnostics

The short-lived launcher uses a private detached stderr drain so it does not
leave a wake writing to a dead pipe. Pre-readiness capture is bounded to 16 KiB
of wake stderr and 4 KiB of helper diagnostics; temporary files are mode `0600`
and removed after readiness inspection. The wake's private
`agents/<agent>/.wake.log` remains the full runtime log. A failed diagnostic
channel aborts before AMQ starts rather than launching an undiagnosable wake.

Keepalive removes ambient `AMQ_WAKE_OWNER` when it creates a managed wake. The
resulting wake is intentionally ownerless. An owner-bound wake is never silently
taken over.

## Injection contract

AMQ starts the wake with this binary as `--inject-via` and appends the payload as
the final argument:

```text
amq-keepalive inject <adapter> <target> <payload>
```

Message text is not interpreted by a shell. cmux sends text and Enter as
separate JSON-RPC calls.

## SessionStart hook

Install the supported wrapper into Claude Code, Codex, or both:

```sh
amq-keepalive install-hook --agent both
amq-keepalive install-hook --agent both --dry-run
```

The installer edits configuration in place under a lock and writes it
atomically, keeping all other content, and keeps exactly one SessionStart
registration per script: a rerun changes nothing when the
entry is current and replaces an older or duplicated entry. `amq doctor`
reports an older form or a duplicate with this command as the remedy.

The registration matches `startup`, `resume`, and `fork`; `clear` and
`compact` keep the same terminal and wake, so they start nothing. Claude Code
runs it async, so a session start never waits for reattach. Codex runs it
synchronously, bounded by the hook timeout. Codex skips a hook whose
definition changed until you trust it again in `/hooks`, so after an upgrade
that rewrites the entry, Codex asks for one review.

The command tests the environment in `sh` before it starts the wrapper: with
no terminal target (`CMUX_SURFACE_ID` or `AMQ_KEEPALIVE_TARGET`) or no handle
(`AM_ME` or `AMQ_KEEPALIVE_ME`), it prints `{}` and starts nothing else. The
wrapper selects cmux when `CMUX_SURFACE_ID` is present and otherwise selects
Ghostty. Discovery and reattach are bounded; failures are logged and do not
prevent agent startup. Read `session-start.log` in the keepalive home for
hook failures; past 1 MiB it moves to `session-start.log.1`.
`AMQ_KEEPALIVE_LOG` changes the log path.

Remove the registration again with:

```sh
amq-keepalive uninstall-hook --agent both
amq-keepalive uninstall-hook --agent claude --dry-run
```

The uninstaller removes only the AMQ-owned SessionStart entries — current,
legacy, stale, or duplicated forms. It then removes an empty SessionStart list
and an empty `hooks` object, even if either was already empty before install.
Other entries, keys, and bytes of each config file stay unchanged. All selected
files are checked before the first edit, so
`--agent both` never stops half way on a file it cannot parse. A missing
file, or one without an AMQ entry, is left untouched. With `--dry-run`,
`changed` means would change, and nothing is written. The hook script under the keepalive home stays on
disk, because another agent's or a custom config may still reference it;
remove it only when no config references it.

Useful overrides include `AMQ_KEEPALIVE_BIN`, `AMQ_KEEPALIVE_ADAPTER`,
`AMQ_KEEPALIVE_TARGET`, `AMQ_KEEPALIVE_CMUX`, `AMQ_KEEPALIVE_REGISTRY`,
`AMQ_KEEPALIVE_AMQ`, `AMQ_KEEPALIVE_ROOT`, `AMQ_KEEPALIVE_SESSION`,
`AMQ_KEEPALIVE_ME`, `AMQ_KEEPALIVE_TIMEOUT_SECONDS`, and
`AMQ_KEEPALIVE_WAKE_TIMEOUT_MILLISECONDS`.

Keepalive runtime and hook environment variables:

- `AMQ_KEEPALIVE_CACHE_DIR` moves keepalive readiness files; without it, the
  platform cache directory is used (separate from `AMQ_CACHE_DIR`, which moves
  only `amq`'s update-check cache and requires an absolute path).
- `AMQ_KEEPALIVE_NO_START=1` makes the SessionStart hook pass `--no-start` to
  `amq-keepalive reattach`.
- `AMQ_KEEPALIVE_SELF` makes the SessionStart hook pass `--self <path>` to
  `amq-keepalive reattach`.
- `AMQ_KEEPALIVE_BASELINE_EXISTING=1` (also `true`/`yes`/`on`) suppresses inbox
  mail that was already queued before a replacement wake starts.
- `AMQ_NO_SELF_UPGRADE=1` disables automatic self-upgrade at process start.

For a launcher that will immediately run `amq coop exec --require-wake`, use
`reattach --no-start`; the owner-bound launch must not encounter an ownerless
wake. Initialize a new AMQ root before registering a wake.

## Retirement and recovery

Retire a deleted cmux workspace only after all registered surfaces are gone:

```sh
amq-keepalive retire-session \
  --root "$HOME/.agent-mail/example" \
  --adapter cmux \
  --agents codex,claude
```

The command requires one registry entry per requested agent, proves every target
absent, and asks `amq wake retire` to revalidate process and injector identity.
Only confirmed retired or already-absent wakes are forgotten. Mailboxes and the
session root are preserved.

Owner recovery is operator-driven. If retirement reports an owner-bound claim,
verify that the owner process is dead, run `amq wake recover-owner` for that
exact root and agent, then retry retirement. Keepalive cannot safely perform
that transition itself.

The supervisor does not call `amq wake repair` before target-aware startup: the
registry target is authoritative, and repair could resurrect an obsolete target.
`forget --id <registry-id>` removes only a registry row; it does not retire its
wake.

## LaunchAgent removal

```sh
amq-keepalive uninstall
```

`install-launchd` preserves the install command's `PATH`, puts the installed
binary's directory first, and removes duplicate directories. Reinstalling
refreshes the `PATH` so the service finds the same tools as the installer.

`install-launchd` and `uninstall` refuse to overwrite or remove an unrelated
plist. Custom registry parent permissions are preserved.

## Safety boundaries

- Keepalive never launches or resurrects terminal sessions.
- A workspace ID, surface UUID, or TTY alone is insufficient when identity is
  ambiguous.
- A live differing target is never retargeted automatically.
- Missing or ambiguous evidence fails closed and preserves the registry row.
- Reboot survival comes from reattaching a recreated session, not assuming
  terminal identifiers survive a restart.
