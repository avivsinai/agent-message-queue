# Start and state

Guide for `amq-remote`. Return to the [companion start page](../../cmd/amq-remote/README.md).

## Install

Homebrew's `amq` formula installs `amq-remote` and the owner signer
`amq-owner-sign`. Each also has a
`<name>_*_{linux,darwin}_{amd64,arm64}.tar.gz` release asset; verify its
checksum. See [INSTALL.md](../../INSTALL.md). `amq upgrade` leaves these
binaries unchanged; update them with `brew upgrade amq` or from the release
asset.

A running endpoint self-upgrades from its installed release when its live work is
quiet. It completes normal shutdown before `up` replaces itself, in the same
supervisor so its PID and terminal survive; direct `serve` replaces itself.
Install updates with `brew upgrade amq` or the release asset. Disable this with
`--no-self-upgrade`, `AMQ_NO_SELF_UPGRADE=1`, or `self_upgrade=false` in
`~/.amq/self-upgrade.json`. `amq-remote doctor` reports disabled, held, or old
refresh state and the command that restarts `up` or the login service.

A command that requires an older endpoint's new features says to restart
`amq-remote up`; self-refresh does not introduce a new admission protocol.

`make build` also produces a local `amq-remote` and `amq-owner-sign` next to
`amq`.

## Where state lives

The endpoint owns `<root>/extensions/remote/`. `amq cleanup` does not remove
extension data. The IPC socket is `<root>/extensions/remote/endpoint.sock`.
Adapter declarations are `<root>/extensions/remote/manifest.json` unless
`--manifest` points somewhere else.

`--root` is required for every command that opens that directory, except the
link commands. It defaults to `AM_ROOT`. A relative `--root` starts at the
current folder; every record holds the absolute path. A missing root or a
relative `AM_ROOT` is exit 2. A link command without `--root` finds its link in the
machine root, `~/.amq/remote/root`, or in `AM_ROOT`.

`up`, `serve`, `service install`, `link add` and an `attach` that starts the
endpoint need a queue at the root. A folder that does not exist, is empty, or
has no `agents` folder is exit 6: nothing is made there, and the refusal names
the folder and, where a queue can be made, the `amq init` command that makes
it. A folder that waits for a queue from `amq-zap` must stay as it is until the
queue arrives. The command omits the `amq init` advice there and below it.
The search up the path stops at the first registered folder or normal queue
(with `meta/config.json`), whichever comes first.
A queue that lost its `agents` folder but still has `meta/config.json` is
completed. Only the machine root is made when it is missing.

## Owner capture configuration

For each native prompt, `serve` and `up` select the one enabled configuration
under `agents/*/extensions/instructions/capture.json` that exactly matches the
live binding. A new seat works without an endpoint restart. Configure capture
with `amq instruction configure`; a second seat cannot enable the same terminal.
Use the endpoint's own `remote` handle. Running with `--me lead` makes the
endpoint import lead's mailbox, including ordinary mail.

On macOS, `amq-remote instruction capture setup --root ROOT --seat SEAT`
proves the seat's managed wake owner against the live Claude process, attaches
without a phone binding, and writes capture configuration from the live
attachment. It never installs a hook. Another seat with its own terminal needs
no endpoint restart. A terminal already enabled for another seat is refused.
After an endpoint restart changes the Claude attachment instance, rerun setup
to refresh it. A new session ID (`/clear`, `/resume`) also ends capture. Run
setup again. Setup leaves the tab attached; there is no owner undo command
for this manifest attachment. The printed disable command stops capture only.
When no endpoint runs, setup starts `amq-remote up --root ROOT` in the
background. Stop that supervisor with `pkill -TERM -f 'amq-remote up --root ROOT$'`.
Use the resolved root path, such as setup's printed root namespace or `realpath`
output. The command shuts down the supervisor's `serve` child. Setup installs no login service.
