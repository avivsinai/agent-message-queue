# Prepare project integrations for a move

Use the relevant sections before the [project move](move.md): Beads, a
tracker broker, local command transport, Pi conversations, and host-owned
gateway profiles.

### Share open Beads work

Skip this step if the project does not use Beads. For open Beads
work, set `"tracker": {"kind": "beads", "remote": "shared"}` in the
scope on both hosts. Install `bd` on both, including on B's noninteractive
SSH path. Use the same dedicated, credential-free Git-backed Dolt remote
URL as `tracker_url` on both hosts. Keep authentication outside the URL.

From A's workspace with its existing Beads database, register the remote
if missing and publish the tracker changes.

```sh
bd dolt remote list
bd dolt remote add shared "$tracker_url"   # only if shared is absent
bd dolt push shared
```

On B, use `bd init --remote "$tracker_url"` only for a new local database.
Check `bd dolt remote list`. If `shared` is missing, add it as
above. Verify that `shared` points to the same database on both hosts.
Pull the changes on B.

```sh
bd dolt pull shared
bd list
```

Check that the expected open items appear. Repeat the tracker push and
pull in the direction of each move. Zap does no tracker sync. Its
[tracker checks](../../cmd/amq-zap/plan_tracker.go) require a local `.beads` directory in
the registered workspace, inspect `bd --readonly --sandbox --json dolt remote list`
and check the receiving host's [noninteractive Git access](../../internal/zapworktree/zap_plan.go).
Use `git+ssh://`, `ssh://` or `https://` with no password, query or
fragment. A successful probe alone cannot prove both databases agree.

`TRACKER_SCHEMA_MISMATCH` means that host's `bd` is older than the local
tracker schema. Upgrade `bd` on the named source or destination host. A
probe and a pull refusal name that host. Other tracker configuration,
command and Git transport failures remain `TRACKER_UNAVAILABLE`.

### Tracker through a host broker

A sandbox without outbound network access cannot reach the tracker
remote directly. Give the tracker a credential-free HTTPS URL that each
host resolves to its own loopback smart-HTTP broker. The broker owns
authentication upstream; the sandbox owns egress to the broker.

Configure the same HTTPS tracker URL on both hosts. Each host runs a
local broker that proxies to the real remote. The broker terminates TLS
with a certificate the host's Git installation already trusts. No Git
configuration changes, environment overrides, or protocol relaxation
are needed.

The zap tracker probe uses `git ls-remote` with the host's scrubbed
environment (`GIT_ALLOW_PROTOCOL=ssh:https`). The broker must serve
HTTPS; plain HTTP is not permitted. A broker refusal (403, timeout)
stops the tracker check with `TRACKER_UNAVAILABLE`.

Each host uses its own broker for both push and pull. In each direction
the receiving host probes the tracker before any work moves: B on push,
A on pull. A broker refusal on either path stops the transfer with
`TRACKER_UNAVAILABLE`; the slot gates and journal are unchanged.

### Local command transport (no SSH)

The saved dial is any operator command, not only `ssh`. `amq-bridge peer
pair` and `amq-bridge dial set` both accept any trailing `-- ARGV`. The
transport appends the remote binary and its arguments to that saved
command: `amq-bridge peer line` and `amq-bridge peer add` during
pairing, and the sibling `amq-zap serve --stdio` during a transfer. The
command must execute the appended binary and argv unmodified and
preserve stdin/stdout as a binary stream with no banner, no echo and no
pseudo-terminal. A container exec or a small wrapper script that
switches into the sandbox root both satisfy this.

Use this path when the destination sandbox has no SSH daemon (for
example, a container scheduled by an external orchestrator). The
operator pre-stages the destination before pairing: one checkout, one
empty queue, one durable control directory, and one registered slot.
Automatic provisioning, trust enrollment, and live surrender are out of
scope for this recipe.

1. On the destination, prepare the checkout, the empty queue root, the
   control directory and the slot (see [Register the
   slots](move.md#register-the-slots)). Note the absolute queue root and the
   absolute path to `amq-bridge` inside the sandbox.
2. On A, pair with a command that executes the appended remote binary
   inside the prepared sandbox. The example uses a generic wrapper;
   replace it with your container exec or equivalent. Compare the
   destination fingerprint with the one obtained directly on the
   destination before answering `y`.

   ```sh
   amq-bridge peer pair --root "$root" --dial hostb \
     --allow-in builder --remote-allow-in builder \
     --remote-root "$b_root" --remote-bin "$b_bridge" -- \
     /usr/local/bin/sandbox-exec --sandbox demo
   ```

3. Save the dial with the same command. Pairing does not save it.

   ```sh
   amq-bridge dial set --root "$root" --peer hostb \
     --remote-root "$b_root" --remote-bin "$b_bridge" -- \
     /usr/local/bin/sandbox-exec --sandbox demo
   ```

Reconnects reuse the same saved dial, the same slot, the same identity
and the same journal. A new allocation with a different identity cannot
continue a move: the pinned Noise handshake refuses a remote key that
does not match the stored pin.

#### Prepare a destination volume from a scheduler job

When an orchestrator (not the operator) starts the destination, put the
checkout, the queue root, the control directory and the home directory
on one durable volume. The orchestrator mounts that volume on whatever
node it picks; the operator pairs once and later reschedules reuse the
same pairing.

**Bootstrap (one job, one mount):**

Run the full bootstrap in a single job on a single mount before any
rescheduling. Before the pairing, an interrupted bootstrap holds nothing
that you must keep: empty the new volume and run the block again. After
the pairing, never run the block again.

Mount the volume at the same absolute path on every node. The slot
stores absolute paths; a different path fails with a missing-file
error for that slot.json. Mount the same volume; never copy it. A
file copy at the registered path gets new inodes and the slot returns
`SLOT_MOVED`. A block-level clone can keep the inodes and is not
detected. The identity check compares platform and inode, ignoring
the device number that a remount changes.

Use a private HOME on the volume for the bootstrap job, for every later
job, and for the wrapper command that runs `amq-bridge` and `amq-zap
serve`. HOME is the only input that selects the slot index.

```sh
# On the volume, as the bootstrap job:
(
set -e
export HOME=/mnt/zap-vol/home
volume=/mnt/zap-vol
workspace="$volume/workspace"
root="$workspace/.agent-mail"
control="$volume/control/demo"
origin="https://example.com/repo.git"  # the anchor repository
commit="$anchor_commit"                 # the commit that holds .amq/zap.json
local_id=hostb    # this host's bridge identity
peer=hosta        # the other host

# 1. Clone the anchor at the commit that holds .amq/zap.json.
git clone --no-checkout "$origin" "$workspace"
git -C "$workspace" checkout --detach "$commit"

# 2. Create the empty queue root. Do not run amq init.
mkdir -m 700 "$root"

# 3. Provision the bridge host ID (once) and generate the key pair.
(umask 077 && mkdir -p "$root/bridge" && set -C &&
  printf '%s\n' "$local_id" > "$root/bridge/host-id") &&
  amq-bridge identity init --root "$root"

# 4. Create the control directory and register the slot.
mkdir -m 700 -p "$control"
amq-zap slot add demo --root "$root" --workspace "$workspace" \
  --control "$control" --peer "$peer"

# 5. Verify. Empty output means the volume or HOME is not mounted.
amq-zap slot list --json
)
```

**First start:** the operator pairs through the wrapper command (see
above), once. The pairing and the slot are on the volume.

Before the first push, verify the plan on the source host:

```sh
amq-zap plan demo --to hostb
```

**Reschedule:** the orchestrator mounts the volume at the same absolute
path on another node. The slot, the gate, the bridge identity and the
pinned peer all survive: every stored-vs-live identity comparison on the
zap path ignores the device number. No new pairing is needed.

After a reschedule, verify the slot on the destination:

```sh
amq-zap slot list
# SLOT_MOVED means the root identity changed. Mount the original volume
# at its registered path; do not use a copy.
```

**One writer:** the scheduler must never mount the volume in two running
jobs.

### Carry a Pi conversation across the move

Zap does not move a harness conversation. These steps resume a Pi session on
the receiving host with stock Pi and no adapter.

1. Before the move, find the exact session file. With the AMQ Pi extension
   loaded, read `session_file` from
   `<root>/agents/<handle>/extensions/pi-bridge/bridge.liveness` while Pi runs
   ([format](../pi-bridge-protocol.md#bridgeliveness)). Without it, or
   if `session_file` is omitted, open the file in Pi's session folder whose
   header holds the session id Pi shows. Do not guess by newest file. Then stop
   Pi.
2. Move the environment as above and wait until it is active on the
   destination host.
3. Copy the session file over a private channel to a stable path outside Pi's
   own session folder, mode `0600`, and compare the `sha256` on both hosts so
   the copy is exact. Set `copied_session` to that path.
4. A plain `pi --fork` starts without the seat's identity, so first bind the
   terminal with the `amq env` lines above, then fork under a fresh id and
   print it:

   ```sh
   id="$(uuidgen | tr 'A-Z' 'a-z')" && echo "$id"
   pi --fork "$copied_session" --session-id "$id"
   ```

   Pi saves a new conversation with this id. If you run the second line
   again, Pi refuses, because the id exists. To continue later, run
   `pi --session-id "$id"`. The new session points to the copied file as its
   parent, so keep that file.
5. The way back is the same using the destination's new session file; the old
   file on the first host stays as history.

Warnings: the transcript can hold private text and old absolute paths, so
screen it before sharing; finished tool calls do not run again on resume.

### Launch through a host-owned gateway profile

This optional recipe starts one declared Claude or Codex seat through an external
provider gateway after the project has moved. It uses the existing
[role](../../internal/launch/role.go), [wrapper](../../internal/launch/wrapper.go)
and [managed launcher](../../internal/cli/launch.go). AMQ owns the seat,
exact provider argv, terminal and wake. The host-owned gateway and wrapper own
provider connectivity. There is no scheduler, launch on message arrival,
credential store, or new AMQ launch flag.

The files in [`examples/host-launch-profile`](../../cmd/amq-zap/examples/host-launch-profile/)
are a starting point, not a gateway implementation. The default wrapper
configures Claude through `ANTHROPIC_BASE_URL` and `ANTHROPIC_MODEL`, using
the Claude [environment-variable
settings](https://code.claude.com/docs/en/env-vars). The gateway and its
Claude version must support those settings.

For Codex, install `gateway-codex.json` instead. Its command and adapter are
`codex`, so AMQ supplies Codex argv while preserving the same external
wrapper boundary. Configure the model and endpoint in the **user-scope**
`~/.codex/config.toml`. Project config cannot choose the provider or its
endpoint:

```toml
model = "team-default"
openai_base_url = "https://gateway.example.invalid/v1"
```

This is the current [built-in provider
override](https://learn.chatgpt.com/docs/config-file/config-advanced).
For a separate provider entry, use `model_provider`,
`model_providers.<id>.base_url` and `wire_api = "responses"`. Codex does
not read `OPENAI_BASE_URL` as its provider endpoint. The user-config base
URL must name the same gateway as the wrapper's health endpoint; otherwise
the probe proves the wrong host. Check `<base_url>/health` when the base
URL ends in `/v1` and that is the gateway's health contract. Do not put a
token in this file or in provider argv; the external adapter owns
authentication. For OpenCode or agy, keep the same role and wrapper
boundary but consult the installed provider's own settings: AMQ does not
translate Claude or Codex settings for another provider. The `acp` adapter
reserves its own wrapper and does not permit this wrapper.

When the host uses a local auth adapter, the example requires its literal
`AUTH_ADAPTER_SOCK` path to name an existing Unix socket. Replace the
example-only `/opt/amq-host-profiles/run/auth-adapter.sock` on the host;
delete the check when the gateway needs no local adapter. A missing path
or a non-socket file exits with one error before the health probe and
before the provider starts. Only the check reads this variable. This
proves the socket file exists, not that its service can authenticate.

The wrapper also has a commented `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_n`
and `GIT_CONFIG_VALUE_n` group for a host-supplied HTTP Git proxy. These
are zero-indexed runtime configuration pairs, not credentials. Uncomment
and replace both example values only if the host adapter implements that
Git proxy contract. For a local SOCKS5 proxy, Git also accepts a value
such as `socks5h://localhost/opt/amq-host-profiles/run/git-proxy.sock`.
Git's [environment settings](https://git-scm.com/docs/git-config#ENVIRONMENT)
define the format.

On B, keep the role in the **user** scope and the wrapper outside the
project. These example paths are literal, not variables that a seat can
change:

```sh
install -d -m 700 "$HOME/.amq/roles"
install -m 600 examples/host-launch-profile/gateway-worker.json \
  "$HOME/.amq/roles/gateway-worker.json"
install -d -m 755 /opt/amq-host-profiles/bin
install -m 755 examples/host-launch-profile/provider-gateway \
  /opt/amq-host-profiles/bin/provider-gateway
# Optional Codex role; use "role": "gateway-codex" below to select it.
install -m 600 examples/host-launch-profile/gateway-codex.json \
  "$HOME/.amq/roles/gateway-codex.json"
```

The role installs above install **both** roles. The declaration below
selects `gateway-worker` (Claude). For Codex, use
`"role": "gateway-codex"` and its matching role path throughout.

Replace the fixed example values `gateway.example.invalid`,
`team-default`, the auth-socket path and any uncommented Git proxy values
with values supplied by the host operator. The `team-gateway` name is
non-secret configuration. The gateway supplies authentication; no API key
or token belongs in the project, role, wrapper, provider argv or seat
environment. Use a clean worker account with no stored provider login,
credential helper or inherited provider credentials. The operator must
verify separately that the provider accepts the gateway without a local
key. A successful health response or socket file does not prove provider
authentication.

Check the real gateway endpoint from the host **before** running `amq
launch`. Adapter capability probes can run before the wrapper; the wrapper's
check protects provider execution, not those earlier probes. It checks
`<endpoint>/health` with `curl`, without following redirects or printing
response bodies, and only then uses `exec` on the provider argv AMQ
supplied. `curl -q` disables curlrc, the response body is discarded, and
only an HTTP 200 response from the endpoint itself is healthy; a redirect
refuses provider execution. The host operator must install `curl` and adapt
the health check and its timeout to the real gateway contract. For this
Claude example the wrapper clears inherited raw API-key, authorization and
OAuth-token variables before the health check, then sets the non-secret
endpoint and model.

Declare exactly one runnable seat in the moved project's committed
`.amq/launch.json`, using the destination session that Zap transferred:

```json
{
  "schema": 1,
  "default_session": "collab",
  "agents": [{"handle": "builder", "role": "gateway-worker"}]
}
```

Keep the provider wrapper outside the project. Do not copy the example role
into `.amq/roles/`: a project role with the same name shadows the user role.
From the moved project, inspect both the scope and the dry-run plan before
starting anything:

```sh
cd "$workspace"
amq setup --preview --json
amq launch --session collab --launcher tmux --dry-run
```

The setup preview must list `gateway-worker` with `"scope": "user"` and the
installed role path. If it says `"project"`, stop and resolve the shadow; the
user role is not the one AMQ will use. In the launch trust review, confirm
that `builder` is the only runnable seat, `role_file` is the same installed
role, and `wrapper` is exactly
`/opt/amq-host-profiles/bin/provider-gateway --profile team-gateway`. The
provider argv shown there is information, not a shell command to execute.
Stop on any mismatch.

Only after that inspection, have the **operator run the first launch from
a terminal** in the project:

```sh
amq launch --session collab --launcher tmux
```

The dry run does not grant trust or start a seat. Inspect the trust
question's fields again and reject any mismatch. A new declaration has no
matching grant, so a headless first launch with stdin closed refuses with
`untrusted_config_digest`; it does not start the conversation or wake.
After the operator accepts, a matching grant permits the same command
from a headless supervisor with stdin closed. It starts tmux, resumes the
saved conversation and attaches wake. A changed declaration requires
another terminal trust decision.

The launch prepares the seat and starts its wake. The wrapper checks the
gateway beside the provider execution boundary; if the dependency or
endpoint is unavailable, it exits nonzero and does not start Claude. AMQ's
executable and ticket checks do not prove that an external gateway is
reachable. Neither Zap nor AMQ transfers the user role, wrapper, provider
gateway or its authentication: provision those separately on each host and
repeat this inspection after a move.
