# Wake settings and self-upgrade

Reference for `amq wake`. Live settings, hot reload, and self-upgrade. Return to [Wake operations](../wake-operations.md).

## Live settings

A running wake reads its policy values each time it uses them: `debounce`,
`re_ring_after`, `hold_normal`, `hold_low`, `preview_len`, `bell`, `defer_while_input`,
`input_quiet_for`, `input_guard`, `input_stale_for`, `input_poll_interval`,
`input_max_hold`, `interrupt`, `interrupt_label`, `interrupt_priority`,
`interrupt_notice`, `interrupt_cooldown`, `inject_timeout`, `self_upgrade`,
`held_notice`, `hook_doorbell`, and `attended`. Each policy key has a flag
with `-` in
place of `_`.

`re_ring_after` (flag `--re-ring-after`) defaults to `3m`. After a terminal
write to a bridgeless pi seat, an undrained message gets one full doorbell at
that delay, then the cohort parks. Draining the message cancels the re-ring.
Set it to `0` to disable the re-ring. Editing the delay re-times a pending
re-ring without a restart.

[Wake settings files](../configuration.md#wake-settings-files) owns file format,
trust, precedence, identity exceptions, reload timing, and start/resume
behavior. Use [amq wake config](../cli.md#amq-wake-config) for flags and examples.
There is no list of wakes, so machine-scope `--wait` checks only the resolved
agent's wake.

The `wake config` status is `applied`, `pending`, `refused: <error>`,
`unreported`, or `no running wake`. Refused-file rows show defaults, not the
running wake's values. On a refused file, set and `--unset` exit 1 and point at
`--reset`. A bad value or a restart-only flag exits 2 and writes nothing. If a
missing agent file leaves the wake `unreported` for 5 seconds, set and unset
exit 6. Restart the wake to seed its settings flags, or use `--reset` with the
full set. `--wait` exits 4 on timeout, 1 when the wake refuses the changed
file, and 6 after the same unreported grace. It exits 0 at once with no wake.
A refusal of the other file is a warning with exit 0.

## Self-upgrade

A resume-eligible wake started by `coop exec` follows the stable AMQ launch
path (for example the Homebrew `bin/amq` symlink). When an installer points
that path at a strictly newer release image, the wake waits for a quiescent
delivery boundary and replaces its running image in place: the PID, terminal
ownership, and unread work stay. On Darwin, a running wake whose mapped
executable still has the recorded device and inode counts as the same image
after the package manager removes the old path. When that removal deletes the
last name of the running file, macOS reports no executable path for the
process; AMQ then selects the mapped executable by the recorded device and
inode, and treats a process that does not map exactly that file as unproven.
The wake's identity (lock, generation, process start, and owner) is proven
separately and does not depend on its image path. On Homebrew or Scoop installs,
`amq upgrade` delegates to the package manager. A managed seat running a release
that pinned its resolved Homebrew image needs one restart into a release with
stable-locator recovery. Later `brew` upgrades follow the stable path without
another restart.

- **Candidates.** The wake reads the candidate's version from the recorded
  `-X main.version` linker assignment and never runs the candidate to discover
  it. A build with any linker flag other than `-s`, `-w`, and
  `-X main.version`, a versioned `go install`, a `-trimpath` build, or an image
  whose build metadata cannot be read is deferred. An incumbent without a
  parsable version does not self-upgrade. On Darwin, the staged image must pass
  `/usr/bin/codesign --verify --strict`.
- **Preflights.** After the image is bound and verified, the wake runs it
  twice before the exec: `--version` must print the version read from the
  metadata, and a launch-contract preflight must confirm the exact wake argv
  and bootstrap. Each probe runs in its own process group with a timeout and
  is killed with that group. A descendant that calls `setsid` or `setpgid`
  leaves the group and escapes this cleanup.
- **Not eligible.** Pinned binaries, ownerless and keepalive wakes, repair
  flows, destructive interrupts, and `--inject-cmd` wakes never self-upgrade.
- **Disable.** Start the wake with `--no-self-upgrade`,
  `AMQ_NO_SELF_UPGRADE=1` (or legacy alias `AMQ_WAKE_NO_SELF_UPGRADE=1`), or
  set the live `self_upgrade` setting to `false` (see
  [Live settings](#live-settings)).
- **Failure guard.** A failed candidate is tried at most once per wake
  generation, with memory of the 8 most recent candidates. Before the exec,
  the wake writes a private `.wake.selfupgrade.attempt` record; a later wake
  that reaches maintenance refuses the same image while that attempt is fresh.
  The guard cannot help when the new image dies before any wake reaches
  maintenance. A wake built without the guard ignores the record, so a mixed
  pair of old and new images has no crash-loop protection.
- **No rollback.** AMQ does not write or keep the executable. Recover from a
  bad image by reinstalling or selecting a known-good package version.

Schema-2 `wake check` and `doctor` JSON report the latest decision under
`self_upgrade`. The `amq-keepalive` supervisor has its own contract in
[the keepalive reference](../amq-keepalive.md#self-upgrade-and-rollback).

## Supervisor recipes

AMQ stays daemon-free, and notification and consumption stay separate:
`wake` notifies; `monitor` drains and emits receipts. Supervise the two
processes separately, with an absolute queue root and owner-only logs:

```ini
# systemd -- the monitor unit changes only ExecStart.
[Service]
Environment=AM_ROOT=/absolute/path/to/shared/.agent-mail/collab
ExecStart=/usr/local/bin/amq wake --me claude --inject-mode none --bell
Restart=always
RestartSec=2
# ExecStart=/usr/local/bin/amq monitor --me claude --timeout 0 --include-body --json
```

For launchd, use the same absolute arguments in `ProgramArguments`, one
plist for `wake` and one for `monitor`, enable `KeepAlive`, and throttle
restarts. On macOS, supervise Ghostty or cmux seats with `amq-keepalive`;
see [the companion install and operations guide](../amq-keepalive.md).
Platform limits live in the [capability matrix](../../INSTALL.md#platform-capability-matrix).
