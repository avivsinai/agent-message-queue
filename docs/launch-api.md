# Public Launch API

Reference for the **Seats** launch API. See
[Architecture](architecture.md#parts-and-bounded-contexts) for the boundary
between seat launch, wake, remote control, and team work.

AMQ exposes a versioned launch contract for tools that must plan and apply a
session without parsing human output. The Go package is `launchapi`. The JSON
contract is [schemas/launch-api-v1.schema.json](../schemas/launch-api-v1.schema.json).

## Negotiation

The build advertises its contract version in `launchapi.ContractSemverV1`. A
caller negotiates its required contract range, intent version, result version,
and features before it depends on them:

```go
negotiated, err := launchapi.Negotiate(launchapi.RequirementV1{
	ContractSemver: ">=0.61.0 <0.62.0", // a 0.61 contract
	IntentVersion:  launchapi.IntentVersionV1,
	ResultVersion:  launchapi.ResultVersionV1,
	Features:       []string{"prepare_apply_v1"},
})
if err != nil {
	return err
}
_ = negotiated
```

`ContractSemver` is either one exact version (`0.61.1`) or space-separated
terms, each an operator (`>=`, `<=`, `>`, `<`, `=`) followed by a full
`major.minor.patch` version. Negotiation fails when the build's
`ContractSemverV1` is outside the range.

A caller must require every feature it uses. Contract semver alone does not
claim that an unadvertised feature is available.

The build derives the advertised feature set from the platform
implementation that the build can call:

| Build platform | Advertised launch features |
| --- | --- |
| macOS, Linux (including WSL) | The full set: `launch_intent_v1`, `prepare_apply_v1`, `managed_tmux_v1`, `plan_only_commands_v1`, `initial_input`, `placement`, `base_root`, `on_live`, `caller_context`, `executable_identity`, `wrapper`, `amq_executable`, `agy_adapter_v1`, and `seat_status_warning_v1`. |
| Native Windows | `launch_intent_v1` and `plan_only_commands_v1` only. Negotiation rejects `prepare_apply_v1` and `managed_tmux_v1`. |

WSL uses the Linux binary and gets the Linux row. Negotiation fails closed for
a feature that is not in the current build's advertised set. A server without
`agy_adapter_v1` refuses an agy participant with `provider "agy" has no adapter`.
Agy previews
use `${conversation_id}`; commands emitted by Apply use
`__AMQ_CONVERSATION_ID__` for the managed wrapper to fill before spawn.

## Decoding

Public JSON decoders run a bounded structural pass before contract decoding.
A structural refusal is a `*launchapi.StrictJSONError`. Inspect its typed
`Code`, not its message:

- `launchapi.StrictJSONDuplicateKey` (`duplicate_json_key`): an object has an
  exact duplicate key.
- `launchapi.StrictJSONDepthExceeded` (`depth_exceeded`): nesting exceeds
  `launchapi.StrictJSONMaxDepth`.

Object keys compare after JSON string decoding, so keys that differ in case or
whitespace are different keys. The error carries the containing `Path` and,
for a duplicate, the `Key`.

The decoder accepts only the underscore placement target enum and the
`columns|rows|tiled|main` layout enum. `main` is available in the project
declaration as `layout.type` and from the public placement enum. The first
declared seat gets a pane across the full window width on top; the other seats
sit below in declaration order, left to right. On Ghostty the followers form
a single flat lower row; after an `equalize_splits` action the lead and the
follower row each take half the window height. A Ghostty team that started
before this version keeps its two lower rows until it is launched again, and
adding a seat to that running team puts the new coder in its second lower row.
On tmux the followers also form
a single flat lower row, with the lead set to exactly half the window through
`main-pane-height 50%` and `main-horizontal`.
On Rex the lead takes the top half and the followers form a single flat lower
row.
cmux does not support it and uses its default columns layout with
`layout_fallback` and one printed warning; the effective placement stays in
the subject digest and the binding. Clients translate their own placement
vocabulary before they prepare a request, for example `current-window` to
`current_window`, `vertical` to `columns`, and `horizontal` to `rows`. These
are client mappings, not decoder aliases.

## Optional consultant seats

A project declaration can add numbered consultants beside the lead. They are
off by default. `program` selects a built-in launch provider and `model` is
checked by that provider's committed launch rule; an unknown program or
invalid model is refused before launch side effects. Optional `effort` is
stored exactly as declared and checked by the same adapter rules. Claude, agy,
and grok receive `--effort`; Codex receives
`-c model_reasoning_effort=<effort>`. Providers without an effort argument
refuse the field clearly.

```json
{
  "schema": 1,
  "default_session": "collab",
  "agents": [{"handle": "collab-lead", "command": ["claude"]}],
  "layout": {"type": "main"},
  "consultants": [
    {"n": 2, "program": "codex", "model": "gpt-5", "effort": "xhigh"}
  ]
}
```

The matching `.amqrc` names the lead used by setup's consultant message rules:

```json
{
  "root": ".agent-mail",
  "dispatch": {"lead": "collab-lead"}
}
```

Existing declarations need this `dispatch.lead`, or exactly one agent with the
explicit `lead` role, before setup can derive their consultant peer rules. The
lead must be a declared non-consultant agent. When both forms exist, they must
name the same handle.

Each entry requires a positive `n`, and its derived launch handle is
`<default_session>-consultant-<n>`. Supported programs are `claude`, `codex`,
`agy`, `pi`, `cursor-agent`, and `grok`. Consultants join the ordinary launch
roster and trust plan, but the serialized declaration retains only the
`consultants` list, not duplicate agent entries. The numbered handle namespace
is reserved against ordinary agent declarations.

On tmux, consultants share 30% of the lead's row and the lead retains 70%. The
first coder split spans the full width below that row. The coder row stays
flat and evenly sized, as in the existing tmux main layout. Ghostty uses the
same lead-row ratio. Cmux, Rex, and commands use their ordinary columns layout
and report `layout_fallback`. Omitting `consultants` or declaring an empty
list preserves the existing declaration, placement, and split plan.

## Providers

`PreviewV1.capabilities` reports the static adapter grammar of the selected
providers without executing a caller-supplied provider.

- `grammar_version` is the adapter-owned version that consumers compare. It
  changes when the allowed argument forms, configuration overrides, or carrier
  support change. `allowed_argument_forms` is derived from the same table that
  validates committed arguments, so the advertised list changes only when what
  validation admits changes, and each such change bumps `grammar_version`
  once. The adapter table in `internal/launch/adapter.go` owns the values.
- `verified_provider_version` is informational. It names the newest provider
  release on which AMQ verified the grammar. It is neither an exact pin nor
  the installed version.

Provider argument grammar. Each form is one argument, followed by one value
when the form takes one. A "safe value" is 1 to 128 characters from
`[A-Za-z0-9_.@+:-]` and does not start with `-`. A "session label" is one or
two `/`-separated parts, each matching `[a-z0-9_][a-z0-9_-]*`.

| Provider | Form | Value |
| --- | --- | --- |
| Claude | `--allowedTools` | comma-separated list, at most 512 bytes, of `name["("spec")"]` entries |
| Claude | `--effort` | `low`, `medium`, `high`, `xhigh`, or `max` |
| Claude | `--model` | safe value |
| Claude | `-n`, `--name` | session label; `--name=<label>` is also accepted |
| Claude | `--no-chrome`, `--safe-mode`, `--verbose` | none |
| Claude | `--permission-mode` | `acceptEdits`, `auto`, `manual`, `dontAsk`, or `plan` |
| Codex | `-c` | `model_reasoning_effort=<value>` with `minimal`, `low`, `medium`, `high`, or `xhigh`, or `approvals_reviewer=<value>` with `user`, `auto_review`, or `guardian_subagent`, where the value may carry one surrounding pair of double quotes; `sandbox_workspace_write.writable_roots=[]` (never a path list), `sandbox_workspace_write.writable_roots=["__AMQ_MAILBOXES__"]` (the one token; AMQ fills in the `agents` directory of the seat's session root at execution time), or `sandbox_workspace_write.network_access=<value>` with `true` or `false`, unquoted; Codex applies these pins above `config.toml`, so a project or user configuration cannot widen a `workspace-write` sandbox; duplicate or unknown keys are rejected |
| Codex | `--ask-for-approval` | `on-request` only; codex-cli refuses `untrusted` at start, and `never` is not admitted |
| Codex | `--model` | safe value |
| Codex | `--sandbox` | `read-only` or `workspace-write` |
| Codex | `--no-alt-screen`, `--search` | none |
| Grok Build | `--tools`, `--disallowed-tools` | opaque Grok tool names, 1 to 256 UTF-8 bytes, no C0 control characters or DEL, no surrounding whitespace, not starting with `-`; the Claude `--allowedTools` validator does not check them |
| Grok Build | `--effort` | `low`, `medium`, `high`, `xhigh`, or `max` |
| Grok Build | `--model`, `--sandbox` | safe value |
| Grok Build | `--no-alt-screen`, `--no-auto-update` | none |
| Cursor CLI | `--model` | safe value |
| pi | `--model` | 1 to 128 characters from `[A-Za-z0-9_.@+:/-]`, not starting with `-` |
| Google CLI (`agy`) | `--effort` | `low`, `medium`, `high`, `xhigh`, or `max` |
| Google CLI (`agy`) | `--mode` | `accept-edits`, `auto`, or `plan` |
| Google CLI (`agy`) | `--model` | safe value |
| Google CLI (`agy`) | `--dangerously-skip-permissions` | none; this exact owner-trusted flag precedes the AMQ-owned conversation argument |

Operator bypass input also accepts the exact two-argument Claude form
`--permission-mode bypassPermissions`. It is not one argv token, and a seat
accepts at most one `--permission-mode` flag so provider values cannot be
reordered.

`amq launch` trust prompts, text dry-runs, and setup previews print an `Authority:`
block before their existing plan or agent details. It names each seat's
permission bypasses, automatic approval reviewers, sandbox and tool grants,
wrappers, and committed initial or resume instructions in plain words. Input
text stays hidden; its digest is shown instead. Only granted authority appears;
restrictive modes print nothing. A plan agent missing from the launch
declaration refuses with action required instead of hiding that seat. JSON
output, setup preview digests, plan digests, and trust digests do not change.

- Every `env_overlay` key matches the POSIX environment grammar
  `[A-Za-z_][A-Za-z0-9_]*`. A key with shell syntax, such as `a;b c`, is
  refused.
- Claude Code, Codex, and pi accept `AMQ_SEAT_STATUS` as `0` or `1`. Every
  provider without a turn-status reporter — agy, Grok, Cursor and ACP —
  refuses either value with `seat_status_unsupported`. Claude managed launches
  add inline `--settings` hooks only when it is `1`. A missing key keeps the
  released no-settings plan and trust digest. Set `AMQ_SEAT_STATUS=1` in
  `env_overlay` to opt in. The JSON contains only AMQ's hooks and does not
  edit Claude's settings files, permissions, model, or permission mode.
  Prepare and Apply use the compiler's admitted provider release without
  executing the provider; Apply's normal capability probe runs only after
  its containment and identity checks. Apply warns when the live Claude is
  too old for the optional events in the authorized plan. Direct Reconcile
  adds optional events when the admitted Claude version supports them.
  Codex uses the existing user-level co-op prompt and Stop hooks. Those hooks
  must already be installed in `$CODEX_HOME/hooks.json` and approved in Codex
  `/hooks`; without them Codex reports no seat status. Launch warns when the
  entries are absent. The switch changes no hook bytes, hook trust, or
  provider argv. Adding it changes `env_overlay` and the plan trust digest,
  so the first unattended launch returns `untrusted_config_digest` until the
  owner confirms the declaration.
- `features` may request `seat_status_warning_v1`. With that feature,
  `observations[].warning` reports a turn-status activation failure. Without
  it, the field is absent so released strict readers keep the same result
  shape.

### Provider identity

Subject schema 2 binds runtime provider identity before Apply executes it.
Prepare records each runnable provider's consulted path (PATH lookup or
absolute) and its on-disk identity tuple, including symlink hops. Subject
schema 1 has no such binding.

- A change to the inode, mtime, symlink hops, or PATH resolution of the same
  path changes `subject_digest`. Apply then returns `subject_changed` with no
  launch mutation.
- If the provider, wrapper, or cwd changes after Apply authorization,
  Reconcile refuses with the typed result `authorized_identity_changed`. It
  refuses before capability probing or ticket creation.
- Plan and trust digests stay stable across these replacements.

### Initial input

The initial-input carrier is typed. Claude, Codex, Grok, and Pi advertise
`argument`: AMQ appends the exact text as the final provider argv element. The
`stdin` and `file` carriers are typed but not advertised, and return
`initial_input_unsupported`, including when a wrapper is present.
Cursor and agy advertise no carrier.

- The content is at most `launchapi.MaxInitialInputBytes` of UTF-8, has no C0
  controls, DEL, CR, or LF, and does not begin with `-`.
- Invalid text returns the validation code `initial_input_control` or
  `initial_input_leading_dash` before Prepare inspects the target.
- The content changes the plan and subject digests, not the legacy exact-plan trust digest. Session-scoped declaration trust includes it in the resolved project config.
- It is a one-time bootstrap carrier: a resume plan never appends it again,
  except when a Claude identity was confirmed never to have received its first
  turn and restarts by `--session-id` under the same recorded ID.
  Bootstrap text belongs here, not in a reconstructed provider command.
- The normalized execution and wake policy enters both the plan and trust
  digests. A non-default execution, wake, or injector policy therefore needs
  fresh trust for that exact policy.

### Resume input

Committed `.amq/launch.json` agents and role files can also declare
`resume_input` with the same `kind`, `value`, and `sha256` fields as
`initial_input`. Only `argument` is supported. A resume plan appends the exact
text after the conversation selector on every actual provider resume. Fresh
plans, including Claude's unsaved-transcript `--session-id` fallback, never
use it, and a live seat that AMQ keeps receives no new argv. The selected
argument uses the same digest, final-argv, plan, ticket, and wrapper checks as
initial input. Omission preserves the existing plan.

| Provider | Resume carrier |
| --- | --- |
| Claude | final prompt after `--resume <id>` |
| pi | final message after `--session-id <id>`; a leading `@` is refused. If no first turn was saved, this creates the session and still uses `resume_input` |
| Codex | final prompt after `resume <id>`, for embedded and daemon resumes |
| Grok Build, Cursor CLI, agy, and acp | unsupported; launch refuses `resume_input` |

`resume_input` requires `resume_policy: "resume"`; fresh and disabled seats,
and providers without the carrier, refuse it during config validation. A
malformed value returns `invalid_resume_input` and never selects fresh
fallback. `resume_input` belongs only to committed seat and role configuration.
Launch intents and setup flags do not expose it.

### Wrapper

An optional participant `wrapper` has a clean absolute `executable` path and
static `args`. The path resolves to one regular file; a resolvable symlink is
accepted.

AMQ executes this argv, without a shell:

```text
wrapper executable + wrapper args + resolved provider executable + provider args
```

A wrapper must `exec` the provider when seat status is enabled. Claude hook
ownership requires the exact provider process. Codex hook ownership requires
the hook shell's parent to be the provider process. Under a Node without
`process.execve`, `codex.js` starts Codex as a child, and seat status stays off
for that seat.

The wrapper path and arguments enter the plan, trust, subject, ticket, and
command preview. An argument-carrier initial input stays the final
inner-provider argument. A wrapper can select a non-secret host-owned
profile, but AMQ does not resolve or validate that profile. It passes the
configured static arguments unchanged. An adapter capability probe can run
before the wrapper; an operator must check the external gateway before
requesting the launch when that earlier access matters.

A wrapper is responsible for rechecking its external dependencies beside
its provider execution. AMQ's executable and ticket checks do not establish
that a gateway is reachable or authenticated. For example, a wrapper can
bind a non-secret profile name to a host-owned endpoint and model, require
an HTTP 200 response from the gateway's health endpoint without following
redirects or printing response bodies, clear inherited raw provider
credentials, and only then `exec` the exact
remaining provider argv. A missing dependency or failed check must exit
nonzero rather than fall back to direct provider access. This profile
convention belongs to the wrapper, not to AMQ's role schema. See the
explicit post-Zap launch recipe in [the zap guide](../cmd/amq-zap/README.md#launch-through-a-host-owned-gateway-profile).

### Executable containment

AMQ checks both the raw path and its resolved target before it plans or
tickets an executable. A path presented from the project returns a typed code:

| Code | Path |
| --- | --- |
| `provider_project_contained` | provider |
| `wrapper_project_contained` | wrapper |
| `amq_launcher_project_contained` | AMQ launcher |

## agy launch identity

`agy` runs as its terminal harness, with its own authentication, sandbox and
permission dialogs. For a fresh seat, the launch wrapper performs one bounded
headless start in the same cwd, saves its `init` provider conversation event,
stops the probe, and starts that exact saved `--conversation` interactively.
No prompt, model content, credential, or shell environment enters evidence.
The seat inherits the environment of the shell that runs `amq launch`.
A fresh seat that cannot report its conversation within 15 seconds refuses with
`Google CLI did not report its conversation within 15s`. On failed acquisition
only, its terminal separately shows `Google CLI said: <first diagnostic line>`;
provider output never enters the returned error, ticket evidence or stored logs.
Declared conversation, resume/continue, print, input/output-format and other
permission-protocol flags are refused. The exact
`--dangerously-skip-permissions` bypass flag and allowed `--model`, `--mode`,
and `--effort` remain passthrough declarations. A version older than 1.5.20 or
one that cannot fulfill the observed identity protocol is refused at Prepare.
A saved interactive conversation is resumed with only `--conversation <id>`;
agy 1.5.20 rejects a nonexistent conversation id with no model turn (rather
than silently selecting a different conversation). After the interactive terminal resumes, AMQ does not observe its reported id or
change the saved conversation. Exited managed tmux seat recovery does not
include `agy`; an exited `agy` seat refuses before respawn with exit `6`
and a single-seat `amq launch seat replace` remedy
([Recover an exited tmux seat](launch-recovery.md#recover-an-exited-tmux-seat)).
The separate `amq-acp host` observes and records a mismatch when it opens agy's
headless session protocol.

## Intent

The intent owns the desired participants. Discovery owns the project root,
default session, session root, and local launcher preference. A public intent
does not replace committed project configuration.

Intent example:

```json
{
  "intent_version": 1,
  "participants": [
    {
      "handle": "claude",
      "runnable": true,
      "executable": "claude",
      "wrapper": {"executable": "/opt/company/bin/seat-wrapper", "args": ["--profile", "lead"]},
      "cwd": {"kind": "relative", "path": "."},
      "resume_policy": "resume",
      "execution": {
        "require_wake": true,
        "no_gitignore": false,
        "wake": {"mode": "enabled"}
      }
    },
    {"handle": "operator", "runnable": false}
  ]
}
```

### Worktrees

A committed agent can declare `worktree` instead of `cwd`:

```json
{"handle":"coder","adapter":"claude","command":["claude","--model","model-id"],"resume_policy":"fresh","worktree":{"path":".worktrees/coder","base":"refs/heads/main"}}
```

`path` is a clean local path below the canonical project worktree. Absolute paths, escapes, symlink escapes, duplicate paths and foreign or unregistered directories are refused. The seat path itself must not be a symlink. `base` accepts a Git ref or commit and applies only to first creation. Omitting it selects the repository's local `origin/HEAD`, falling back to `HEAD` when that symbolic ref is absent. AMQ does not fetch to choose it. A public intent accepts the same `worktree` object and must omit `cwd`. A seat may combine a named role with `worktree`; role files themselves do not carry worktree fields, and a separate `cwd` remains incompatible.

Prepare is read-only. For a missing path it resolves the base to an immutable commit and reports `action: create`, that commit and its date. Apply rechecks the path, repository registration and base commit, then runs `git worktree add --detach` before creating a seat. The provider adapter accepts that exact planned create with its future cwd; otherwise an absent working directory is not converted into a planned mutation. No seat starts when preparation or creation fails.

Worktree Git commands use a native executable outside the project. They drop every inherited `GIT_*` variable and SSH askpass setting, then supply only the null global config, disabled system config and attributes, disabled lazy fetch, disabled terminal prompts, and disabled optional locks. Local hooks, fsmonitor, the untracked cache and commit-signature checks are disabled. Status does not enter submodules, and locally configured checkout filters become byte-preserving conversions; filter discovery accepts at most 64 drivers. A missing promised object is never fetched during creation: AMQ returns `worktree_fetch_required` and leaves any partial checkout for inspection. Materialize the objects outside AMQ and prepare again.

The selected repository's local transport configuration is still trusted.
Shared-checkout fetches can read its remote URL, SSH command, proxy or credential
helper configuration and included files, including executable paths. These are
not inherited-environment overrides and are not blocked by the stable
environment. Configure them only for the same owner and repository boundary as
the launch. AMQ removes inherited `GIT_*` and `SSH_ASKPASS*` overrides.
Ordinary entries such as `HTTP_PROXY` and `HTTPS_PROXY` remain in scope.
It does not make an untrusted repository's transport commands safe to run.

Session trust binds the declared path and optional declared base. The move from create to reuse, a moving resolved base, and later seat commits do not invalidate it. The prepared subject still binds the exact commit required for that creation, and Apply rechecks it before creating Git state. A tree that appears between Prepare and Apply must match that commit or remain untouched with a typed refusal.

An existing, Git-registered worktree of the same repository at the exact declared path reports `action: reuse`. Its branch, current commit and dirty state are observations. Branches, agent commits, dirty files and untracked files are preserved: AMQ never resets, pulls, prunes, force-deletes, creates a branch, or switches the seat back to the main checkout. A branch also checked out in another worktree is refused. The initial base is not imposed on reuse.

Preview reports `git_ignored`. When it is false, `ignore_warning` recommends adding the path to `.git/info/exclude`. AMQ does not write ignore rules itself. These repository observations, including dirty and ignore state, do not change launch trust digests.

If creation fails part way through, the path and its evidence are preserved; clean up or repair the worktree manually rather than requiring a destructive automatic retry. A locked registered worktree is never reused. AMQ reports its lock reason and requires inspection plus an explicit unlock or removal before retrying. A symlink at the seat path likewise requires an explicit path correction; AMQ does not turn the alias into authorization for its target. A worktree changes only the seat's working directory. It does not change the declared hub base or session routing.

### Project root

`amq setup --project-root <dir>` overrides discovery:

- The named directory, with parent components canonicalized, is the project
  root. AMQ writes `.amqrc`, `.amq/launch.json`, `.amq/launch.local.json`, and
  `.gitignore` there.
- Upward base discovery does not redirect writes into a parent repo's live
  base root.
- AMQ refuses a symlinked leaf and follows a symlinked parent component.

Without the flag:

- An existing `.amq/launch.json` in cwd is authority, so a nested directory
  that owns its config is the project root.
- A nested or linked Git worktree is the same ceiling: discovery uses that
  worktree's own config or fails closed, and never adopts the parent live base
  root.
- A parent `.amqrc` above an explicit project root, or above a cwd that owns
  its config, is ignored, so the parent tree stays byte-identical.
- Otherwise AMQ refuses an upward-discovered parent `.amqrc` and names the
  parent path.

### Participants

`resume_policy` accepts exactly `resume`, `fresh`, or `disabled`.

The adapter set supports Claude Code, Codex CLI, Cursor CLI, Grok Build, Google
CLI (`agy`), pi, and OpenCode (`opencode`), plus adapter `acp` for any Agent
Client Protocol agent. Claude, Codex, and pi seats can declare `resume_input`
as described above. The seat's `command[0]` must match `adapter`, except for
Cursor's `agent` and `cursor-agent` names, `acp`, and an `opencode` wrapper.
For a renamed harness, see
[renamed harness executables](configuration.md#renamed-harness-executables).

An `acp` seat in committed `.amq/launch.json` names the agent's ACP command,
for example `{"handle": "grok", "adapter": "acp", "resume_policy": "fresh",
"command": ["grok", "agent", "--no-leader", "stdio"]}`. Its `command` is any
argv, because the plan trust digest binds it byte for byte. Its `env` takes
the common keys only. The plan runs `amq-acp host -- <agent argv>`, using the
`amq-acp` beside `amq` (else from PATH) and the agent executable resolved to
an absolute path outside the project. Launch checks `amq-acp` against the
project before it runs anything. In the plan and the execution ticket the
agent is the provider and `amq-acp` its wrapper, so both identities are bound
and checked again before exec; an acp seat takes no other `wrapper`. The seat runs with wake disabled
(audit reason `amq-acp host consumes its own inbox`), because the host takes
its inbox itself. Launch owns no conversation identity for it: the host loads
its own ACP session again on every start, so `resume_policy` is `fresh` or
`disabled`, and `resume` is refused. `amq setup` never adds an `acp` seat and
keeps one written by hand. A public intent cannot select `acp`.

An `opencode` seat uses the same host, wake, and resume rules with the declared
provider identity `opencode`. `amq setup` and `amq launch seat add --adapter
opencode` write the default command `["opencode", "acp"]`. A configured
command, including a wrapper prefix, must include the `acp` subcommand after
the executable; AMQ never appends it or otherwise rewrites the user's argv.
Before launch trust, AMQ validates the companion and configured executable
against the project and runs only `amq-acp --version`; it does not execute the
configured command. `amq setup` runs `<opencode> --version` for AMQ's default
invocation after project-containment validation, with no ACP handshake.

Each provider owns its conversation identity:

- Claude Code and Grok Build mint a session ID per launch and handle. A retry
  uses the same ID.
- A Claude resume finds a saved conversation by its exact ID in the harness's
  transcript store: `<config dir>/projects/*/<id>.jsonl` must be a regular file,
  using the same config-dir resolver as seat-runtime proof. If the readable store
  has no saved transcript, the plan starts with fresh-command shape under the
  recorded ID, not a new ID, and generates no session label. If the store is absent or unreadable, it uses
  `--resume`. If a Claude release names transcripts differently, a saved
  conversation is started with `--session-id`, and Claude refuses it with
  "already in use".
- pi mints a session ID per seat, a UUID derived from the launch nonce and
  the handle, passed as `--session-id <id>`, and resumes with `--session-id <id>` in the same cwd. pi treats that flag as
  an exact session ID: it reopens the session when it exists and creates it
  under the same ID when it does not, which is the case for a seat that never
  took a turn, because pi writes the session file only after the first turn.
  It never matches a prefix. A session file that was deleted also starts
  fresh under the same ID; AMQ does not scan pi's session store. A pi below `piMinimumVersion` (`1.2.0`,
  `internal/launch/adapter_pi.go`) or a non-release version is refused with
  `provider_version_unsupported`, and a pi whose `--help` does not list
  `--session-id` with `identity_flags_unsupported`. Only `--model` is admitted;
  initial input that begins with `@` is refused, because pi
  reads such an argument as a file to attach.
- Codex CLI reports its thread ID after a completed turn through its `notify`
  hook. Capture accepts codex-cli `codexCaptureMinimumVersion` (`0.147.0`) and
  newer, verified through `codexCaptureVerifiedVersion`
  (`internal/launch/adapter_codex.go`). An older or non-release version is
  refused with `capture_version_unsupported`. Prepare reports that refusal on
  the Codex participant, and Apply refuses only that seat with Code 6; the
  refusal does not block other seats. AMQ adds one static hook override bound to
  the session root, handle, launch nonce, and AMQ executable. The private hook
  validates the exact ticket and payload, persists immutable evidence, and only
  then publishes the conversation identity. Apply leaves the seat `pending`
  with Code 0, because no backend observes the thread at create. Codex also
  sends notify for side threads, such as title generation, in any order, so a
  notify binds only a thread whose own rollout
  (`$CODEX_HOME/sessions/YYYY/MM/DD/rollout-*-<thread-id>.jsonl`, found by the
  exact thread ID) starts with a `session_meta` for the seat's cwd with
  `source` `cli` and, when present, `thread_source` `user`. Any other notify binds nothing
  and leaves the seat as it is. A resumed seat's notify for its captured
  thread is already captured. The hook then forwards the identical
  payload to the operator's configured Codex notify command; a missing command
  is a no-op, and a forwarding failure cannot undo or fail the evidence path. An
  unused Codex launch stays pending and cannot be resumed.
- Cursor CLI acquires its chat ID before process start through `create-chat`.
  Any build whose `--help` and `create-chat --help` carry the contract strings
  (`internal/launch/adapter_cursor.go`) can start a fresh seat. Its provider identity is
  `cursor-agent`. The executable is `agent`, and `cursor-agent` is a supported
  alias, including `.exe` variants. `amq setup` prefers `cursor-agent` when it
  is on PATH and otherwise selects `agent`; `--agents` accepts the harness name
  `cursor` as well as either executable name. A fleet declaration still uses
  the provider identity or an executable alias, not `cursor`.
- Google CLI (`agy`) acquires its conversation ID through a bounded headless
  probe before starting that exact `--conversation` interactively; see
  [agy launch identity](#agy-launch-identity).

### Native conversation adoption core

A Claude, pi, or agy seat may add an optional exact native UUID,
`adopt_conversation: "11111111-1111-4111-8111-111111111111"`, in committed
`.amq/launch.json`. It is part of the participant's ordinary trust subject. A directly declared
seat or a role-based seat can carry it. A shared role file
cannot.

Reuse requires a registered `NativeConversationInspector` for that provider.
Its read-only proof must establish source ownership, source exit, working
directory, and a completed final turn. It must not launch, signal, stop, or
write to a source harness, and it must not emit transcript text. Live,
ambiguous, unreadable, mismatched, or incomplete sources refuse with exit 6.
An unverified provider, or a provider without a registered inspector, refuses
before tickets, launch state, or backends are created. The CLI registers the
Claude, pi, and agy inspectors. A launch API caller without a registered
inspector fails closed. Provider-specific proof types use this interface.
Codex native adoption is a temporary missing-inspector limit and refuses
`adoption_provider_unsupported` until the Codex resume-proof work adds an
inspector.

A successful proof uses the adapter's ordinary `PlanResume`, then the existing
ticket, journal, lease, and acknowledgement lifecycle. The exact native UUID is
preserved and never exchanged for a fresh conversation. Records are pending,
not resumable, until execution acknowledges the native ID. A later launch of
the same ready conversation does not repeat adoption proof.

Source proof is rechecked under the launch lease and before creating a new
backend, so a source resumed elsewhere cannot receive a second process. Replay
accepts absent early claim files only at the journal's nonce. Any present
record or ticket must match the journal's handle, provider, native ID and
nonce. Other seats remain checked. A live backend proved by that same
journal's reclaim supplies process proof, so replay does not mistake AMQ's own
process for a second external source owner. A record acknowledged after a
crash is accepted only with that same nonce and exact native identity.

Join replay rechecks an adopted seat only when it is not listed in `join_kept`
and has no durable `join_deltas` entry. A source that became live elsewhere
refuses before backend creation and retains the journal. Completed join
progress is not treated as a new external source owner.

Ready records, pending native requests, and execution tickets are checked in
the base root and every direct session root under the pinned base root. One
base-root adoption lock covers the final cross-root scan, source revalidation,
and all execution-ticket writes. Lock order is session lease, handle locks,
then the base-root adoption lock. Roots outside that base are not scanned. The
cross-root exclusion guarantee requires every adopter to use the base-locking
version. If a claim has no matching original journal, inspect that journal and
provider execution before deliberately abandoning it. There is no automatic
orphan recovery.

An unacknowledged pending adoption without its original journal cannot be
recovered automatically. The declaration and exact native ID must be retained;
an orphan pending claim is not silently replaced by another conversation.

If a seat already owns a different ready conversation, the declaration is stale.
The refusal names the repair: remove `adopt_conversation` for that seat from
`.amq/launch.json` when intentionally starting another conversation. A fresh
conflict with a pending claim says explicitly that removal abandons that claim.
AMQ never rewrites the declaration itself. `--fresh`, `resume_policy: fresh`
or `disabled`, and a normal fresh seat replacement refuse while this declaration
is present, even after adoption has been consumed. They do not replace the
saved conversation. A model-only `seat replace --keep-conversation` computes
the fresh trust carrier without creating tickets, then uses the ordinary
exact-ID resume plan for a matching consumed adoption.

Use `--dry-run` to inspect the resume plan without persisting trust or launch state.

### Pi native source proof

Pi adoption is limited to a completed conversation whose transcript was last
modified before the current OS boot. The inspector refuses same-boot files and
any running pi process, then rechecks those facts before the launch claim
commits. Stop every pi process before adopting; process-specific exclusion is
not supported because the native all-projects selector can change a process's
active conversation without changing its argv or cwd. On Linux the inspector
also requires the initial PID namespace, an unrestricted procfs, and the
capabilities needed to establish that visibility; otherwise adoption refuses.

### agy native source proof

agy adoption requires installed agy 1.5.32 or newer so AMQ can require the
verified metadata layout. This minimum installed-version floor does not prove
which agy version wrote an existing conversation. The inspector reads the
declared `ANTIGRAVITY_APP_DATA_DIR`,
the launcher process environment's value when the seat does not declare one,
or `~/.gemini/antigravity-cli`. It requires the per-conversation SQLite DB and
transcript to predate the current OS boot. It also requires full host process
visibility and zero agy processes, then repeats the file and process checks
before the claim commits. SQLite opens only a private DB/WAL copy read-write,
including a WAL-mode DB whose clean exit left no sidecars. The DB and WAL each
have a 256 MiB copy limit. The inspector never opens the provider DB in place
or creates provider sidecars. `sqlite3` must be available on `PATH`; a missing
tool refuses with `adoption_source_unreadable`.

The exact cwd comes from the `trajectory_metadata_blob` row `id=main`, not the
summary display name. All workspace URIs must name the same declared
directory and stable directory identity. Only protobuf fields 5 and 6 prove
parent or root links; field 3 is opaque. The transcript must end with a
completed `MODEL / PLANNER_RESPONSE / DONE` or `MODEL / GENERIC / DONE` turn.
Missing or corrupt metadata,
legacy transcripts without the per-conversation DB, multiple workspaces,
subagent or parent-linked conversations, incomplete turns, rollback journals,
and live or same-boot sources refuse with a typed adoption reason.

Cwd proof binds a path and its current directory identity, not the directory's
creation history. Removing and recreating a worktree at the same path is the
same limit as pi. Conversations continued from another device or through agy
remote control are outside this local proof.

### Claude native source proof

To prepare Claude adoption, run the existing `amq coop join --me <source-seat>`
in the selected project and session while the source Claude is live. The source
must have one interactive registry owner for its native ID and the exact live
process ancestor of the joining command. The binding records the selected root
and handle; it does not claim or start the conversation. A second join refreshes
proof for the same native ID. A proof failure warns without undoing the
identity binding; repair the source metadata or transcript and rejoin before
exit. Exit can remove the registry entry (observed with Claude Code 2.1.340), so
a session that was not live-bound before exit is not eligible.

Capture writes bounded, schema-versioned source evidence to
`<selected-root>/agents/<source-seat>/extensions/claude-adoption/<native-ID>.json`
with mode `0600`. It records the pinned root and handle, provider config and cwd,
process identity, and transcript file identity. It does not copy transcript
text, become a conversation claim, or create an ownership registry outside the
selected session root.

After exit, the inspector requires an exactly stale source PID/start token, the
matching config directory and cwd, a completed final turn in a bounded
structured transcript, and unchanged transcript file identity and size at EOF.
It refuses an alive, ambiguous, wrong-kind, duplicate, unreadable, mismatched, or
incomplete source before claims or backend creation. Proof, transcript, and
failure messages contain no transcript text. Resume uses the adapter's normal
`--resume <exact-native-ID>` path. A target seat must not declare `HOME` or
`CLAUDE_CONFIG_DIR` in its environment override: either key can change the
conversation storage used by the target. The inspector refuses both.

Join replay can recognize an AMQ resume that already started but has no durable
join delta. The exact execution ticket's marked pane must match the bound
session, layout nonce, execution nonce, pane identity and live PID/start token.
The current native registry owner must be that pane process or its descendant
with verified process identity. The same saved source proof, cwd, native-ID and
duplicate-owner checks still apply. tmux markers by themselves do not establish
ownership, and any uncertain ancestry or PID reuse refuses before another
backend is created.

In committed `.amq/launch.json`, `agents[].named` overrides the top-level
`named` setting, and naming is on by default. A managed Claude fresh plan
carries `--name <session>/<handle>` in the ticket and trust digest. A managed
Codex launch names its conversation `<session>/<handle>` through the same
naming sidecar `amq coop exec --named` uses, started by the launch wrapper
after the execution ticket is prepared; the name is set only when the
conversation has none, and daemon seats keep daemon-thread naming. A resume
plan never adds or renames a session. Cursor, Grok, Google CLI (`agy`),
and pi are unnamed under managed launch.

### Roles

A seat in committed `.amq/launch.json` can name a role instead of declaring
its command: `{"handle": "reviewer", "role": "reviewer"}`. A role is the
reusable part of a seat, kept in one JSON file:

```json
{
  "schema": 1,
  "command": ["codex", "--model", "gpt-5.6", "-c", "model_reasoning_effort=high"],
  "resume_policy": "resume"
}
```

- AMQ reads `<name>.json` from the project's `.amq/roles/`, else from
  `~/.amq/roles/`. A project role wins over a user role of the same name. The
  name follows the handle rule.
- A role holds `"schema": 1` and any of `command`, `adapter`, `env`,
  `resume_policy`, `initial_input`, `resume_input`, and `wrapper`, spelled and
  defaulted as in a seat entry. The decode is strict: any other field,
  including `handle`, `cwd`, `named`, and `role`, is refused, so a role cannot
  name a role.
- A seat that names a role holds only `handle`, `role`, `launch_role`, `cwd`,
  `named`, and the per-seat `adopt_conversation`.
  A seat that also sets a role field is refused; the reason names the seat and
  the field.
- AMQ resolves roles when it loads the declaration, before it builds the plan.
  The resolved seat passes the checks of a seat written in full and gives the
  same plan, so the plan and trust digests cover the resolved fields, and an
  edited role file changes the plan exactly as the same edit in the seat entry
  would. An edit of only the `initial_input` or `resume_input` text changes the
  plan and session-scoped declaration digests, so a standard project launch
  asks once after the edit on its next fresh or resumed launch. Legacy
  exact-plan trust excludes the input text. Adding either carrier also asks
  once in legacy exact-plan trust because it adds an argv slot; later
  text-only edits keep that grant. Each resume still passes the same
  argument-form, exact-argv, plan,
  ticket, and wrapper checks.
- A role that is not found, a name that fails the handle rule, and a file that
  fails the decode or whose `schema` is not `1` are refused. The reason names
  the role file, or the two paths searched. A resolved seat that fails the
  seat checks names its role file too. A role file that is a symbolic link
  with no target is refused, not skipped for the next scope.
- The plan printed at the trust question gives `role` and `role_file` beside
  each seat that names a role, and `role_file_resolved`, the file AMQ read,
  when a symbolic link in `role_file` leads elsewhere. Its `wrapper` object
  shows the wrapper executable and static arguments from the resolved role or
  seat. Inspect these values before confirming the launch.
- `amq setup` lists the roles a seat can name, each with its scope (`project`
  or `user`) and file, and writes a role seat back with its seat fields only.
  The list omits a user role when a valid project role has the same name.
  `amq setup --preview --json` exposes the winning `scope` and `path`; it
  does not replace inspection of the trust plan. A launch that must use a
  user role therefore has two checks: the setup scope must be `user`, and
  the trust plan's `role_file` and `wrapper` must be the expected values.
  A project shadow requires an operator decision, not an automatic fallback.

A role can point its seat at a skill with one fixed sentence as initial
input. This reviewer role starts a new seat with the `amq-reviewer` skill:

```json
{
  "schema": 1,
  "command": ["codex"],
  "resume_policy": "resume",
  "initial_input": {
    "kind": "argument",
    "value": "Use the amq-reviewer skill for this seat.",
    "sha256": "sha256:9713ae9b0cf7a7562546e390839a66bf84fdce0440d37be3819e0464c27b651d"
  }
}
```

`sha256` is `sha256:` and the lowercase hex SHA-256 of the exact `value`
bytes; a mismatch refuses the plan. A builder role works the same way with
`Use the amq-builder skill for this seat.`
(`sha256:71bfef5cc906cd693fb67f62f473672146db48784c6f485105ddb573ab80ec99`),
and a lead role with `Use the amq-lead skill for this seat.`
(`sha256:65fce97e517b04fac1698b5a0a08852a4abf49ff35fda6b95e21b6a9c1f00342`).
Claude, Codex, Grok, and Pi take the fixed sentence as `initial_input` on a
new launch. Cursor and agy advertise no carrier, so a seat on either gets the
sentence in its first AMQ message. AMQ ships no role file, because a role's
`command` is your own harness and flags.

Roles exist only in `.amq/launch.json`; a public launch intent names no role.
A role carries no authority: messaging, routing, and receipts do not change
because of it. A direct seat can also declare `launch_role` as identity
metadata. Board-created teams set it to `lead` for the lead and `coder` for
each coder. When a seat sets both `role` and `launch_role`, they must match.

A managed start records the seat's `launch_role`, or its `role` when
`launch_role` is absent, plus resolved `cwd` and the last declared `--model`
value under `launch` in its next identity observation. These are declaration
metadata, not provider-effective configuration. The board joins them to its
roster by exact `(session, handle)`. Legacy or manual identity records, and
declarations without a role or model, leave those fields empty. A later start
or attach refreshes the observation.

An older AMQ refuses a declaration that contains `launch_role` as an unknown
field. This applies after a downgrade, or on a second machine with an older
AMQ when the repository commits `.amq/launch.json`.

### External mailboxes

A project can declare `"external": ["mayor"]` alongside `agents`. Setup
includes those handles in the preview digest, roster and mailbox provisioning.
New sessions also provision these mailboxes. A consultant can use an external
handle as its dispatch lead. Changing only the mailbox list preserves launch
trust and recovery records. External handles have no adapter, command or
execution ticket. Launch reports them in
the `external` array in JSON and lists them as skipped in text. An external
consumer owns its own wake and drain. Changing the declaration does not stop
an existing consumer. Stop it before moving its handle between the two lists.

### Saved fleets

A fleet file is a declaration in the format of `.amq/launch.json`, kept
anywhere: another project's `.amq/launch.json` or a shared file works as is.
`amq setup --fleet <file>` writes it as the project's declaration. What the
flag adds over copying the file is that setup checks and previews it before it
writes anything.

- Setup reads the file first, from the directory where the caller ran setup
  and with the path as given, so the operating system resolves it as for any
  other command: a relative path is not read from the project root, and
  `link/..` leads to the parent of the link's target.
- The file is the complete declaration: `agents` in the order of the file,
  `external`, `consultants`, `layout`, `named`, `recover_exited_seats`, and
  `default_session`. Only an
  explicit `--default-session` replaces a field. Nothing is merged with an
  existing declaration; an existing seat with the same handle does not stay.
  `--fleet` with `--agents`, `--external` or `--layout` is a usage error. An interactive
  setup asks for neither the agents nor the session.
- AMQ decodes and validates the file as the project's declaration. A seat that
  names a role resolves in the project, from its `.amq/roles/` first, then
  from `~/.amq/roles/`, never beside the fleet file. The resolved seats pass
  the adapter checks of a committed declaration, and a role seat is written
  back as a role seat. Setup copies no role file, so a seat whose role is
  found only in `~/.amq/roles/` resolves only for a user who has that file;
  the preview gives the scope of each role.
- The queue root and the local launcher preference follow the usual setup
  rules. A first non-interactive setup takes the agents and the session from
  the file and still needs `--launcher-preference`.
- The preview shows the proposed declaration: each seat with its command, or
  its role and role file, and `named` and `recover_exited_seats`. The digest
  that binds `--apply` covers the proposal, not the file's bytes: an edit of
  the file that changes the proposed declaration makes `--apply` refuse, and
  an edit of its formatting only does not.
- The file is read as setup reads the project's declaration: a regular file
  of at most 1 MiB, and a symbolic link as the last path component is
  refused. A file that cannot be read, or that fails the decode or the checks
  of a declaration, is refused before any write; the reason names the fleet
  file as the path was given.
- The fleet path gives no launch trust and is not part of the plan or the
  trust digest.

### Launchers

The registered launcher backends are `commands`, `tmux`, `cmux`, `ghostty`,
and `rex`.

- `--launcher <name>` wins over `--launcher auto`, which walks
  `launcher_preference` from local `.amq/launch.local.json` (gitignored local
  config, not the committed `.amq/launch.json` fleet declaration).
- Under `auto`, `CMUX_SURFACE_ID` prepends `cmux` ahead of `ghostty`;
  otherwise `TERM_PROGRAM=ghostty` prepends `ghostty`, and otherwise
  `TERM_PROGRAM=rex` prepends `rex`.
- Selection still requires Detect Available.
- Reads of Ghostty state do not start a stopped Ghostty: Detect,
  `--dry-run`, the launch preview of the board and `amq team new`, and the
  seat-recovery check before the trust check. Detect reads from the process
  list whether Ghostty runs, and reads the version from the app bundle. Each
  later read first asks the process list, unless the same command already saw
  Ghostty run. When Ghostty does not run, a saved Ghostty layout reads as
  absent. If the process list is empty but the saved Ghostty process (same
  pid, same start time) still runs, the layout, or the journal of an
  interrupted launch, reads as unknown, with a remedy. Only a launch that
  opens terminals starts Ghostty: it sends `launch`, waits up to 30 seconds
  until the process runs and Ghostty answers a window list, and checks the
  version of the copy that runs.
- Rex is a preview backend: its only proof is the opt-in live test, which CI
  does not run. It is available only on macOS, from inside a Rex pane, with
  Rex API revision 24 or later. Outside a pane, `auto` falls through to the
  next preference.
- Rex Create opens one unfocused tab in the caller's Rex session and starts
  each agent as the command of its own pane. One call creates every pane or
  none. A pane stays open, with its output, after its agent exits. Without
  `recover_exited_seats` the launch still reads as running: close those panes
  before you launch the agents again. Rex does not support `stagger_ms`.
- With the target `current_window` and a `launcher_pane` (`block:<id>`, the
  value of `REX_BLOCK` in that pane), Rex Create opens the seats beside that
  pane instead, as `columns` or `rows`. It refuses a pane in a tab that another
  launch opened.
- Cmux Create uses `--focus false` and restores the prior selection. See
  [Managed launch recovery](launch-recovery.md).
- When `amq launch` finds a running tmux team and the run has no terminal for
  a person (an agent, a script, or `--json`), it prints the
  `tmux attach-session` command. With `--iterm-tab`, a run inside an iTerm
  pane asks iTerm instead for a new tab in that pane's window. The tab runs
  the absolute tmux executable with `-S <socket> attach-session -t $<id>`: the
  session ID, server and socket that `amq launch` inspected. Just before the
  request, AMQ reads them again, with the server pid, and compares the pid
  with the one the launch recorded. AMQ prints the command instead when the
  run is not in an iTerm pane, when the session ID, server pid or socket no
  longer matches, when the session ID is not `$<digits>` or the tmux path or
  socket holds a byte outside letters, digits and `/._-`, when iTerm is not
  running, when no iTerm window holds the run's pane, or when `osascript`
  fails or macOS refuses Automation. The script checks that iTerm runs before
  it addresses iTerm, so it does not start iTerm, except when iTerm quits
  between that check and the request. A success reads `requested attach`:
  AMQ does not check that the client attached. When iTerm does not answer
  within the command timeout, for example while a first macOS Automation
  prompt waits, a tab may still open. AMQ says so and does not retry.
  `amq launch` refuses `--iterm-tab` with `--dry-run`, `--plan`, `--prepare`,
  `--apply`, `--placement` or `--request`, with an explicit `--launcher`
  other than tmux, inside tmux, and in a terminal for a person. When no team
  runs yet, when `--launcher auto` picks another launcher, or when the team
  runs in panes of an existing tmux window, `amq launch` works as it does
  without the flag.
- New tmux windows and Ghostty terminals receive a static
  `<session>/<handle>` title, or `<session>/<role>-<handle>` for a role seat.
  A tmux layout window containing several seats uses `<session>` instead.
  Ghostty also names its new tab `<session>`. Labels are bounded to 240
  bytes. New tmux windows disable automatic and application-driven renames.
  AMQ never renames an existing pane, tab, window, or conversation. Title
  protection runs after required resource stamping with its own short
  deadline; failures only log warnings. A persistent Ghostty name override
  takes precedence over later OSC title changes.
- On ordinary `amq launch` reconcile runs, interactive trust confirmation
  requires the owner at a terminal; non-interactive or `--json` reconcile runs
  exit `6` (`untrusted_config_digest`) until the plan is trusted (structured
  `--apply ... --json` callers can instead pass an explicit
  `trust_exact_subject` decision for the prepared subject without a prompt).
  Both routes save trust only from an owner terminal outside an agent
  session: from an agent session or a seat pin, the trust question and a
  `trust_exact_subject` decision exit `5` with the owner-proof message, before
  the plan is shown and before any write. Every route that asks for or
  accepts a new trust confirmation runs the owner check first; a model-only
  seat replacement keeps the trust that the owner already gave. That is
  `amq launch seat replace --model ID` on a declaration that is already
  trusted: it asks no new question.
  The message starts with `saving launch trust:` (`amq launch seat replace`
  prints its reason code `context_mismatch: ` before it). In an agent session
  without a seat pin, it names the first agent-session marker variable that
  the shell sets, such as `CLAUDECODE` (the name, not its value), and says to
  open a new terminal: a shell in a terminal server that an agent started
  keeps those variables.
  Two owner shells also exit `5`: a shell whose `AM_ROOT` names another
  session, and a shell that loaded `amq env` without `--me user`. In both,
  run `unset AM_ROOT AM_ROOT_ID AM_BASE_ROOT AM_BASE_ROOT_ID AM_SESSION AM_ME`,
  or load the session that you launch with `amq env --session NAME --me user`.
  If a terminal is present but reading its confirmation fails or reaches EOF,
  the agent reason is `trust_confirmation_unavailable` and the remedy names
  the same two confirmation routes. An unreadable trust store instead keeps
  `trust_state_unreadable`; it never falls through to the confirmation prompt.

In the project declaration (`.amq/launch.json`), the optional `layout.target`
is a placement target: `current_window`, `new_window`, or `session`. A plain
`amq launch` reads it. `--plan` does not read the declaration: its placement
is the `--placement` it is given, or the backend's default. Without the field,
each backend keeps its default target. `amq setup` keeps the field, from a
fleet file or from the declaration it rewrites.

```json
{"layout": {"type": "columns", "target": "current_window"}}
```

- With `current_window`, tmux and Rex open the seats beside the pane that runs
  `amq launch`: tmux reads `TMUX_PANE`, and Rex reads the pane of `REX_BLOCK`.
  Outside a tmux pane the launch refuses with `placement_unsupported` and
  names the missing value. Rex is not an available launcher outside a Rex
  pane.
- A backend that cannot place the target refuses with `placement_unsupported`
  and exit `6` before it writes a journal or a ticket, opens a terminal, or
  closes a running layout for `--rebind`. A trust confirmation is recorded
  first. The backend does not use another target in its place. With
  `layout.type` `main`, only cmux places `current_window`, in its ordinary
  columns layout. A `--rebind` that closes a Rex layout also refuses before
  close when the launching pane belongs to that layout; launch again from a
  pane outside the team.
- `--dry-run` reports the same refusal, except over a running layout that
  another launcher or profile opened: a preview does not carry out a rebind,
  so with or without `--rebind` it refuses `present_binding_incompatible`.
- The `commands` launcher with consultants ignores the target, as it ignores
  the layout.
- A retry after an interrupted launch stays in the recorded window whichever
  pane runs it. A journal that moved from another host names no pane of this
  host, so that launch finds its own pane.
- A Rex join with `--on-live keep` stays in the bound tab. A tmux or Ghostty
  join refuses any declared target with `placement_unsupported`, and the
  remedy names the field. It refuses a team with consultants the same way,
  and that remedy is to close the layout and launch again.
- `amq launch resume` does not choose a pane. For a `current_window` team on
  tmux or Rex it refuses with `placement_unsupported`; run `amq launch` in
  the pane to open the team beside.

In the project declaration (`.amq/launch.json`), new setup declarations and
board-created teams write the optional top-level boolean `recover_exited_seats`
as true. An existing declaration without the key keeps recovery off; add the
key to opt in and confirm the changed trust subject once per session. The
setting retains new tmux panes after exit. Set it to false for the old close-on-exit behavior. An explicit launch checks retained seats
in declaration order and focuses the layout as usual when all seats are live
and no recovery is pending. Closing a pane does not retire its seat; remove
the seat declaration and use `amq launch seat remove`, or opt out of recovery.
Pi, Claude Code, and (on tmux) embedded Codex seats recover in place;
other exited adapters refuse recovery with exit `6`. Existing layouts still
need execution evidence: the new default cannot backfill a never-replaced
seat. Codex daemon capture and agy exited-seat recovery stay refused before respawn.
Embedded Codex proof binds the ready capture, the identity record's home
(matched to `CODEX_HOME` of the `amq launch` process), working directory,
live provider, one open rollout, and writer lock as described in
[Embedded Codex resume proof](launch-recovery.md#embedded-codex-resume-proof).
See [Recover an exited tmux seat](launch-recovery.md#recover-an-exited-tmux-seat).
For Ghostty with `recover_exited_seats` enabled, an explicit launch resumes a proven-exited Claude Code or Pi seat either in a new split of its original window (when its bound terminal disappeared, updating that one terminal in the binding) or in its existing idle pane (without changing its terminal UUID or binding; a busy or unreadable tty returns `action_required` before key input). Other providers and Codex execution shapes refuse recovery with exit `6` before any split or key input (`ghostty_seat_recovery_unsupported` with a single-seat `amq launch seat replace` command when exited in a present bound terminal). See [Recover an exited Ghostty seat](launch-recovery.md#recover-an-exited-ghostty-seat).
For Rex, on a layout created with the setting, an explicit launch replaces each proven-exited Claude Code or Pi seat's pane with a new pane in the same place that resumes its conversation, and reports the new pane. See [Recover an exited Rex seat](launch-recovery.md#recover-an-exited-rex-seat).
After a Rex server restart, an explicit launch with the setting adopts the restored layout when it is the same tab and panes on the same server (its recorded host id), every seat is Claude Code or Pi with a saved conversation, and every recorded exec is gone; it then replaces each restored pane while it is a login shell at its prompt or its shell has exited. A layout with any other seat stays `foreign_binding`, with evidence naming that seat, and `--rebind` works as before. The idle check does not see a background job started from a restored shell or text typed at its prompt and not entered. See [Recover a Rex layout after a server restart](launch-recovery.md#recover-a-rex-layout-after-a-server-restart).

## Pi process-local project approval

Pi can require project-folder trust before loading project extensions, MCP
servers, packages, or skills. An operator can pass `--approve-pi` to `amq
launch` to add Pi's process-local `--approve` flag to fresh and resumed Pi
seats. Public API callers set `approve_pi` on `PrepareRequestV1`. The flag is
caller input only; committed `.amq/launch.json` and role arguments cannot set
it.

Pi provider arguments may carry only `--no-approve`/`-na`. An `--approve` or
`-a` argument refuses and names `--approve-pi`, whether it comes from committed
`.amq/launch.json`, role arguments, or API participant arguments. Project
approval is operator input only through `--approve-pi`/`approve_pi`.

An explicit denial passes as written, with the same exact-subject trust
confirmation as other bypass flags. `--approve-pi` then adds nothing and logs
that decision. AMQ does not read Pi `trust.json` for that seat on start or
replay. Without a denial flag, the resulting argv is part of the trusted plan
digest, Prepare and Apply must use the same opt-in, and a nearest saved `false`
wins: AMQ omits its automatic `--approve` and logs the checked file and
matching key. An unreadable or invalid trust store fails closed. AMQ only
reads this state and never creates or changes `trust.json`.

AMQ expands `~` and local `file://` values in `PI_CODING_AGENT_DIR` the same
way as Pi. A relative result is refused because AMQ and the seat can have
different working directories. AMQ pins the absolute directory in the seat
environment, so Pi reads the same `trust.json` that AMQ checked. Launch
journals record the opt-in. A replay refuses a changed opt-in and, without a
denial flag, checks the saved denial again before starting the seat. Decision
logs name the file and matching entry only when argv is built for an actual
start, not for Prepare or dry-run.

Pi `--no-approve`/`-na`, Codex `--yolo`, or Claude
`--permission-mode bypassPermissions` needs this AMQ release or later on every
machine that launches the project.
Older releases refuse that seat (code 6) and can start the other seats.

Approval lets project code run before a model turn. Use it only for a folder
the owner chose, never for an unknown clone. It does not change tool
permissions, sandbox settings, Claude Code or Codex folder trust, or agy.
Codex and Pi retain their read-only startup checks and evidence-bounded doorbell hold. Guarded Claude keeps its existing Startup behavior and trust-record release. Native Claude keeps its existing `SessionStart` and prompt-hook release; a trust record does not release it.

## Managed startup hold

A launch with unclear startup state starts the provider and publishes a
Startup hold only when that launch shape has automatic provider-generated
release evidence. This covers Codex trust,
hook-review, update and resume-directory screens, and unclear or denied Pi
trust. Cursor retains its existing hold when its dialog hook is installed.

| Provider | Automatic Startup release |
| --- | --- |
| Guarded Claude | Existing trust-record, `SessionStart`, or prompt-hook release, unchanged |
| Native Claude | Existing launch-local `SessionStart` or prompt-hook release; a trust record does not release it |
| Guarded Codex | Existing dialog-hook release at the first prompt typed, unchanged |
| Fresh Codex 0.178.0+ | Launch-owned `session_meta` at or after the marker's `OpenedAt`, or a later exact root `task_started` |
| Managed Pi 1.8.0+ | Launch-local `session_start` with reason `startup`, `new` or `resume`, or `turn_start` |
| Cursor | The installed session-start or prompt hook, as before |

Provider source ordering makes the unguarded events safe release evidence.
Codex 0.178.0 maps `--yolo` directly to full-access and never-ask policies,
without a separate bypass-onboarding step
(`tui/src/startup_orchestration.rs:89-99`). It awaits directory trust before
`App::run` (`tui/src/lib.rs:2043-2055,2469`) and then starts rollout
persistence (`core/src/session/session.rs:1241`). It also awaits
`maybe_run_startup_hooks_review` before `App::run`
(`tui/src/lib.rs:2412-2419,2469`). Pi 1.8.0 resolves project
trust in `createAgentSessionServices` before `bindExtensions` emits
`_sessionStartEvent` (`dist/main.js.map` `src/main.ts:827-857`;
`dist/core/agent-session-runtime.js.map`
`src/core/agent-session-runtime.ts:3476-3499`).

New unguarded managed Claude launches, daemon Codex, agy, print and other
non-interactive launches, disabled hooks or extensions, missing provider
identity, and reused wakes without Startup semantics do not get a new
unguarded managed hold; guarded markers keep their existing behavior.
Unguarded Codex resume, fork, and ephemeral launches also get no hold because
resume appends no new `session_meta` and ephemeral has no rollout; guarded
Codex keeps its existing prompt-hook evidence. Pi `reload` and `fork` events
do not release the original launch. agy's separate OSC 7501 permission
relay is unchanged and is not a Startup hold.

Managed launches, and hand-started launches outside the agy and Grok OSC 7501
relay, exec the provider in the launch process. Claude Code's native process registry
and wake therefore keep the provider PID, and Codex keeps the PID it uses for
conversation naming. There is no Startup provider relay. Held launches flush
pending terminal input before exec so queued input cannot answer a startup
screen. Plain launches preserve typed-ahead input. A flush failure prints a
warning and still starts the provider.

The initial wake pipe closes only after the Startup marker is durable and
any launch-local signal file is synced. The marker itself then holds input.
Marker replacement uses a private temp file, rename, and directory sync.
Pi receives a private `--extension` with
`session_start` and `turn_start` listeners. These files do not grant trust
or change persistent settings. Signal setup failure prints an error, removes
the Startup marker, and drops the optional provider arguments.

Provider-exit cleanup takes precedence over other evidence. The owner wake
matches the provider PID and process-start identity, removes the exact
marker and signal files, and cannot confuse PID reuse with the original
provider. Guarded holds never release by age. If exact evidence does not
arrive for an unguarded managed Codex hold with rollout evidence or a managed
Pi hold with a launch signal, the wake releases after 120 seconds, logs a
warning, and performs the same cleanup. If a startup screen is still open
then, the next doorbell can reach that screen as it can for an unheld launch. Doctor and sender views report stored hold state without process,
descriptor, or descendant scans. `amq launch close` performs equivalent
cleanup after proving the seats vacant. `amq cleanup --launch-execution`
removes signal files declared by its cleaned ticket.

A late provider hook is a quiet no-op. The operator can close an exact
remaining hold with `amq wake dialog --me SEAT --root ROOT --opened-at
OPENED_AT --kind=KIND close-startup`. The command reads no stdin. A missing
or different marker returns not found; matching evidence that cannot close
returns action required. A later clear launch also removes the marker.

A reused wake that advertises `startup_hold_capability: marker-v1` reads
the marker normally. An older or unknown capability gets no new hold.
`coop exec` never requests a wake restart for Startup. The owner-bound
retire guard is unchanged.

## Claude launch plan trust and preview placeholder

When an upgrade changes a Claude launch plan's template, each saved plan requires trust confirmation again, so an unattended `amq launch` returns action required (`untrusted_config_digest`) until confirmed. Adding `AMQ_SEAT_STATUS=1` and its inline `--settings` document is such a template change; an existing declaration without the key keeps its released digest. Prepare a saved plan again before applying it; `--prepare --json` renders a Claude seat's dynamic `--session-id` or `--resume` slot as `${conversation_id}`.

## Pi launch plan trust and preview placeholder

Saved Pi plans require trust confirmation again after the managed-seat marker is added. Prepare saved results again before applying them. `--prepare --json` renders both the dynamic `--session-id` argv slot and its declared `AMQ_PI_SESSION_ID` environment value as `${conversation_id}`.

## Prepare and Apply

Prepare is read-only. It returns the exact subject schema, subject, plan, and
trust digests, a preview, current observations, and required actions.
`PreviewV1.authority` and each `RequiredActionV1.authority` contain the same
plain-language lines shown before the interactive trust question. They are
informational: they do not change the subject or trust digest and grant no
approval by themselves. Apply still requires an explicit decision for every
required action. Apply and board replay preserve these lines in their results.
Apply accepts the original Prepare request, the returned subject schema and digest,
and one explicit decision for each required action. It recomputes the subject
under that schema and fails closed if state changed. A declared or invalid
launch fact returns `action_required` with reason `launch_lease_unavailable`;
the public result does not include the internal fact diagnostic or remedy.
Direct `amq launch --json` includes optional `trust_areas` on `untrusted_config_digest`: `seats`, `harness`, `models`, or `flags`; it is omitted when linked facts show no differing area or no linked facts exist.
When a closed declaration's child is absent, a durable base-root reservation
returns `action_required` with reason `session_declared` before any replacement
child is published. A reservation published after the early check and found
by `AcquireLease` keeps `session_declared` and the same fixed FailureDetail;
other lease failures retain `launch_lease_unavailable`. Direct Prepare returns
`unsupported` with reason `session_declared` for the same reservation, with or
without the child, before provider execution or filesystem mutation.
When Prepare returns `unsupported` with reason `launcher_not_available`, the
optional `evidence` field names the selected launcher and why it cannot run.

`launchapi.PrepareDetailed` returns the V1 result and launchapi-owned trust
facts derived from the same internal result. The board's owner terminal compares
executable, wrapper, adapter-reported bypass-argument, approvals-reviewer, and
terminal-only facts before trust and Apply. Bypass arguments or an approvals
reviewer select trust-question version 2, which changes the CLI trust token for
those seats. These detailed fields are excluded from subject JSON and do not
change the launchapi contract or its version.

For a capture-mode participant planned fresh, Prepare runs the provider
identity probe after the executable-containment check, and otherwise writes
nothing. Each provider probes with its own arguments: Codex runs `--version`,
`--help`, and `resume --help`; Cursor runs `--version`, `--help`, and
`create-chat --help`; Google CLI (`agy`) runs `--version` and `--help`. Prepare refuses only that seat, with `planned_outcome`
`unsupported`, when the provider is project-contained
(`provider_project_contained`, and the probe never runs) or its version is
outside the capture range (`capture_version_unsupported`: Codex below its
floor, Cursor other than its exact version). The other seats still plan, and a
`stale_conversation` action for the refused seat stays.

Mint-mode adapters do not have a capture probe. If planning a fresh mint-mode
seat encounters project containment, Prepare instead returns a
`provider_project_contained` request error (exit 1, no result JSON); it does
not degrade the phase into a seat-local `unsupported` result.

`SubjectSchemaV2` is the schema for new Prepare calls. A caller copies the
returned schema and never omits the field to select legacy behavior. An Apply
request with no `subject_schema` is read as `SubjectSchemaV1` and reports
`reprepare_recommended` in the result hints. Both constants live in
`internal/launch/prepare.go`.

Schema 1 rules:

- A participant-only Apply stays provisionable.
- If any participant is runnable, Apply returns `action_required` with
  `reason_code=reprepare_required` before launch mutation. Prepare and Apply
  again with schema 2.
- Schema 1 rejects an explicit `placement` and `on_live: keep`.

### Request fields

`placement`: omission keeps the selected backend's default layout, which
still appears in `PreviewV1.placement.effective`. An explicit tuple that the
backend cannot realize returns `outcome: unsupported` and
`reason: placement_unsupported`, with no planned backend mutation. Schema 2
binds the preview into `subject_digest`. One refused seat cohort-blocks the
creation of every missing seat.

`TargetV1.base_root`: omission keeps the exact-root behavior. When present,
only the exact `project_root/.amqrc` authorizes it.

- The value is the configured root or one direct child, and `session_root` is
  the direct child named by `session`.
- Prepare creates no directories. A missing authorized base appears as a
  deterministic `create_base_root` entry in `planned_writes`.
- Apply revalidates the config and parent identity, then creates the base and
  session exclusively with mode `0700`.
- A sibling, nested root, symlink, alternate spelling, or changed authority
  returns a typed refusal with no launch mutation.

`on_live` is `keep` or `refuse`. Omission and `refuse` refuse the whole
binding when a seat is live and stay digest-stable. `keep` on a proven-owned
live seat keeps that process and lets Apply create missing seats in the same
tmux omitted-placement session, or in the bound Rex tab when the requested
placement is omitted or matches it. Hostile live resources refuse even with
`keep`. `amq launch --on-live keep`, alone or with `--plan`, sets `keep` for
every participant.

`caller_context` is an opaque correlation map.

- Limits are the `MaxCallerContext*` constants in
  `internal/launch/caller_context.go`: entries, key bytes (at least 1),
  value bytes, and total bytes for all keys plus values.
- NUL, invalid UTF-8, and duplicate JSON keys are rejected.
- Canonical key ordering enters subject schema 2 and immutable evidence,
  never the plan or trust digest.
- Apply echoes the request map.

`amq_executable` names the AMQ binary that managed panes run as
`<amq_executable> coop exec ...` and that the Codex notify hook calls. A
program that embeds `launchapi` sets it, because its own binary is not `amq`.

- The value is absolute or found on `PATH`. AMQ resolves symlinks and refuses
  a project-contained binary, as it does for a provider executable.
- Omission uses the running executable, as before.
- When present, the resolved path and its file identity enter
  `subject_digest`. Omission adds nothing, so existing digests do not change.
- The execution ticket records the path and identity and checks them again
  when the pane starts.

`execution.integrations.symphony` (`events`, `workspace_key`) is accepted for
compatibility with launch API v1 and has no effect; the orchestrator adapter
it was wired to is gone.

`PrepareRequestV1.RecoverExitedSeats` carries the recovery choice through
Prepare and Apply. It is optional and false when omitted, so an old request
keeps its previous subject digest. Setting it true uses the existing recovery
field in the prepared plan and execution evidence. Apply re-prepares the
embedded request and refuses a changed value as `subject_changed`; it does not
read the current project file as a second source of truth. The intent-only CLI
`--plan` path does not read the declaration's recovery value; a caller sets the
field explicitly in a `--request` document.

Released `amq` binaries up to v0.280.0 refuse the new request field as unknown.
Upgrade the `amq` that reads the request, or leave the field out (false) during
a mixed-version rollout. Released plan and journal readers already
accept the plan's recovery field, and explicit `recover_exited_seats` values in
`.amq/launch.json` remain readable by those releases.

### Go example

```go
request := launchapi.PrepareRequestV1{
	RequestVersion: launchapi.RequestVersionV1,
	Target: launchapi.TargetV1{
		ProjectRoot: "/workspace/project",
		BaseRoot:    "/workspace/project/.agent-mail/profile-a",
		SessionRoot: "/workspace/project/.agent-mail/profile-a/collab",
		Session:     "collab",
	},
	Launcher:           "tmux",
	RecoverExitedSeats: true,
	Placement: &launchapi.PlacementV1{
		Target: launchapi.PlacementCurrentWindow, Layout: launchapi.PlacementColumns, LauncherPane: "%17",
	},
	CallerContext: map[string]string{
		"run_id": "run-42", "task_generation": "3",
	},
	Intent: intent,
}

prepared, err := launchapi.Prepare(ctx, request)
if err != nil {
	return err
}

decisions := make([]launchapi.DecisionV1, 0, len(prepared.RequiredActions))
for _, action := range prepared.RequiredActions {
	choice, ok := reviewedChoiceFor(action)
	if !ok {
		return fmt.Errorf("no reviewed decision for %s", action.ActionID)
	}
	decisions = append(decisions, launchapi.DecisionV1{
		ActionID: action.ActionID,
		Choice:   choice,
	})
}

result, err := launchapi.Apply(ctx, launchapi.ApplyRequestV1{
	RequestVersion: launchapi.RequestVersionV1,
	Prepare:        request,
	SubjectSchema:  prepared.SubjectSchema,
	SubjectDigest:  prepared.SubjectDigest,
	Decisions:      decisions,
})
```

`reviewedChoiceFor` is caller-owned. AMQ does not choose trust,
stale-conversation, rebind, or degraded-capability decisions for the caller.

### Results

Apply results carry a typed mutation disposition
(`not_applied`, `committed`, or `uncertain`) and, after a launch commit, its
binding generation. These fields describe the launch backend binding only, not
session or roster durability. A post-commit failure is an action-required
result with exit code `6`, not a bare error.

Identity is the authorized prepared subject, plan, trust digest and backend,
even when reconciliation is uncertain and the current observations differ. A
pre-prepare refusal such as `subject_changed`, `launch_binding_unreadable`,
or `launch_journal_unreadable` returns `action_required` with `not_applied`, empty
identity strings and empty roster arrays: no prepared identity exists to copy.
`gate_adapter_unavailable` is also a pre-prepare refusal; its stderr failure
detail names the ungated seat and the enabled policy.
The requested subject is not itself a prepared identity. Prepared refusals and
all applied, command and uncertain results keep complete valid digests and a
nonempty backend; partially empty identity is invalid.

## Pane of each seat

For the Rex backend, each agent in the JSON result of `amq launch` that was
created, attached, or recovered has a `terminal` object with `backend`, `tab`
(`window:<id>`), and `pane` (`block:<id>`). The `rex` CLI accepts both ids.
The ids come from the binding that this launch published or attached to.
Other backends and dry runs omit it.

## Add one seat to a running launch

`amq launch seat add` appends one managed seat to the committed
`.amq/launch.json`, then uses the ordinary live-join reconciliation for tmux,
Rex, or Ghostty:

```bash
amq launch seat add --session collab --handle reviewer --adapter claude --model MODEL --dry-run
amq launch seat add --session collab --handle reviewer --adapter claude
amq launch seat add --session collab --handle reviewer --role reviewer
amq launch seat add --root "$AM_ROOT" --handle reviewer --adapter claude
```

Use exactly one of `--adapter` or `--role`. `--root` is the session-root
alternative to `--session`. `--if-generation` requires the current binding
generation. `--model` belongs to a direct adapter entry; role files own role
models. ACP declarations do not accept `--model`. Role entries reject
`--model`. A direct `--fresh` entry persists `resume_policy: fresh`. Role entries
cannot carry that key under the released role grammar, so role `--fresh`
applies to that invocation instead. ACP entries default to fresh. Seat add has
no provider-specific approval flag: Pi seats follow ordinary `amq launch`
without `--approve-pi`. Approval and provider bypass
arguments are never written into the declaration.

Dry-run prints the new session declaration digest and writes no declaration,
mailbox, trust record, ticket, journal, or terminal. Applying a changed
declaration requires the same terminal trust prompt as `amq launch`. Seat add
needs the owner to approve the changed declaration from a terminal outside an
agent session; scripted adds use the launch API `trust_exact_subject` decision
from that terminal. Non-interactive or JSON application of an untrusted digest
refuses before writing and names that API. An agent session that reaches the
trust prompt exits `5` before writing. Dry-run
never changes trust; a new seat's untrusted digest prevents join-admission
preview. Application revalidates admission before writing. An already
trusted digest can be applied with `--json`. Trust is scoped to the project
and session, so copying the edited declaration to another project does not
copy approval.

The command uses the ordinary launch trust decision and holds the session
launch lease across its original-bytes compare, atomic declaration write,
roster registration, reload, and join. Live-join admission is revalidated
under that lease before the declaration write. The byte-span append preserves
unrelated declaration bytes and the file mode. Symlinks and other non-regular
declaration files refuse before the trust prompt. A concurrent edit returns
`declaration_changed`; a generation change returns `generation_mismatch`. Cmux, commands, and declared placements that the bound
backend cannot join refuse before writing. No team record, worktree, numbered
consultant, positional identity, or provider argument list is created.

An exact add of an already declared and launched seat is an idempotent
`no_action` continuation, also when another seat of the session ended. A different definition for that handle refuses. If
the join fails after the declaration write, the result and text say the file
was written, request a git commit for it, and print the exact retry command.
Seat add waits for the new program in the same way as `amq launch`. When that
program does not run, or ends at once, the command returns `action_required`
(exit 6) with the reason `execution_unconfirmed` and the cause in `detail`. The
seat stays declared and keeps its mailbox. If tmux proves the end,
`retry_command` names the command that starts the seat again (see
[managed launch recovery](launch-recovery.md#interrupted-creation)).
A new seat is added also when another seat ended in a pane that is still open;
the result does not name that ended seat. When the pane of an ended seat is
gone, the add refuses before it writes the declaration: the result names the
command for the ended seat, and the add is run again after it.
If no end is proved, the result names no command. A provider that this machine
cannot start is refused with its reason before anything is written.
Retrying the seat add after a failed join does not duplicate the entry or roll back launch
evidence needed by the shared recovery journal. If a crash leaves the seat
declared but not registered, the printed seat-add retry is the remedy: it
registers the roster entry and resumes the join.

The JSON result uses `amq/launch-seat/v1` with `operation: add` and these
fields: `session`, `generation`, `handle`, `backend`, `outcome`, `reason`, `remedy`,
`detail`, `evidence`, `dry_run`, `declaration_path`, `declaration_written`,
`commit_required`, `retry_command`, `declaration_digest`, `minimum_reader`,
`exit_code`, and `action_required`. Empty optional fields are omitted.
`generation` is the current binding token accepted by `--if-generation`. A
successful add returns the new token after the join advances the binding
generation.
`declaration_written` and `commit_required` distinguish a committed-to-disk
edit from a dry-run or continuation; they do not mean the edit was committed
to git. With `--json`, flag-validation errors also emit this object with
`outcome: error` and a nonzero `exit_code`.

Entries use only released declaration keys. These forms have an explicit
minimum reader, printed in text and returned as `minimum_reader`:

| Added form | Minimum released reader |
| --- | --- |
| `--role` | v0.209.0 |
| `--adapter cursor-agent` | v0.63.0 |
| `--adapter agent` | v0.66.0 |
| `--adapter grok` | v0.66.0 |
| Pi user alias | v0.175.0 |
| `--adapter acp` | v0.105.0 |
| `--adapter opencode` | v0.314.0 |
| `--adapter agy` | v0.188.0 |
| `--adapter pi` | v0.108.0 |

Other direct entries add no reader floor beyond their adapter's existing
launch support. Adapter paths and case variants require v0.66.0, or the
adapter's later floor when it is higher.

On tmux, `amq launch seat replace` takes the same look at the new program. A
replacement that ends at once returns `seat_replace_exited_after_ack` (exit 6),
with the cause and the next command in `remedy`.

## Seat replacement conversation retention

`amq launch seat replace --keep-conversation` resumes an exited seat's
validated saved conversation after an adapter-owned model-only declaration
change. For a tmux seat whose program ended, it also accepts an unchanged
declaration. A dead pane that only the tmux options of the user keep open must
be removed first with `tmux kill-pane`; the command that `amq launch` names has
both steps. A living seat refuses with `seat_live_or_unverified`, except for
the Pi model-only stop below. A `cursor-agent` seat refuses, because it cannot
confirm the start of a resumed conversation. A Codex seat that ran without its
app-server daemon refuses too, because its ticket never records a confirmed
start. To keep such a conversation, end the other agents, then run
`amq launch close` and `amq launch`. The option never mints a fallback
ID and never rewrites the saved conversation record. The replacement has fresh
execution authority, nonces, ticket, and terminal holder; the saved
conversation is evidence, not execution authority.
`resume_policy` says how a normal launch starts the seat, so this explicit
request resumes a seat that declares `resume` or `fresh` for this one
replacement, and a seat that declares `disabled` refuses. The declaration keeps
its value, and the next normal launch follows it.

A model-only replacement with `--stop` can stop a live Pi seat through the
same revision-11 bridge used by `launch close --stop`. The exact session
generation, the `--wait` deadline (the board uses 15s), an idle TUI, an empty
editor, and no open extension prompt are required. The bridge checks these
facts again immediately before shutdown, so a wake that starts a turn returns
`seat_busy_in_turn` and does not signal Pi. Before shutdown,
`wake_retire_unsupported` refuses an external inject-via wake or a terminal
wake that does not end with the seat. After the native stop,
replacement requires a dead bound pane and a stale lease for every previous
holder; otherwise it returns `stop_indeterminate` without continuing to a new
generation. Once the stop is proven, failures keep their specific reason and
retain `stop_state: stopped`. If the live, acknowledged execution ticket
already names the requested model, replacement first writes any differing
model declaration and its trust, then returns `model_already_applied` without
planning a stop. Replacement refuses other live providers and live tmux
seats created without `recover_exited_seats: true`. The
[Codex stop for closing a layout](launch-recovery.md#close-a-vacant-layout)
does not apply to seat replacement or removal.

The command and provider remain identical. Only the provider's normal model
argument and agy reasoning effort may differ. Codex also permits its normal
`-c model_reasoning_effort=...` argument. Config, permission, wrapper,
executable, cwd, environment, prompt, initial input, and all other arguments
must remain identical. `--keep-conversation` is incompatible with
`--abandon-failed`, which also settles a failed replacement that was started
with `--keep-conversation` and leaves its saved conversation unchanged. Any
missing, pending, invalid, or provider-mismatched saved identity,
unclassifiable old argv, or non-model change requires action and does not
write trust, wake state, terminal state, tickets, journals, or conversations.
Legacy execution tickets written before `declared_inputs` was recorded remain
readable for ordinary operations, but `--keep-conversation` refuses them when
the provider supports both `initial_input` and `resume_input` (or for resumed
Grok tickets) because equality of the unrecorded prompt cannot be established.
Without this opt-in flag, replacement retains the fresh mint,
`CapturePending`, and evidence-promotion behavior.

## CLI

The CLI runs the same flow:

```bash
amq launch --plan intent.json --prepare --json --launcher commands
amq launch --apply apply-request.json --json
amq launch --request prepare-request.json --json
```

All three commands accept `-` for standard input.

- `--plan` is the intent-only convenience. Discovery resolves the target
  (project root, default session, session root, and local launcher
  preference) from the committed project config, and `--plan` carries only
  the `LaunchIntentV1`.
- `--apply` and `--request` carry the complete target and launcher in the
  document, so `--session`, `--root`, `--launcher`, and `--placement` are not
  valid with either.
- `--request` decodes a full `PrepareRequestV1` through
  `DecodePrepareRequestV1` and runs the same Prepare and Apply path as
  `--plan`. Every field a package caller can set is reachable from the CLI.
  It is mutually exclusive with `--plan`, `--apply`, and `--placement`.
- `--prepare` pairs with `--plan` or `--request` to run Prepare only, with no
  mutation, so a consumer can read the subject digest before Apply.
- An `--apply` document with a `trust_exact_subject` decision saves trust, so
  the CLI first checks for the owner: from an agent session or a seat pin it
  exits `5` with the owner-proof message and writes nothing. Go callers of the
  package check the owner themselves.

Exit code `6` means the JSON result requires an operator action. JSON on
stdout is the machine contract; stderr is for people and is not parseable.

### Dry-run for committed launches

`amq launch --session <session> --dry-run` (with optional `--resume-only`) uses
the committed project declaration. It performs planning and read-only admission checks, then prints
the plan, including each seat's argv and conversation identity. Add `--json`
for a single machine-readable result that includes the same plan. A valid
preview reports `would_create`, `would_attach`, or `would_recover`, according
to the selected backend, existing binding and launch journal. Preview never
focuses a terminal or applies recovery. It also skips seat recovery,
launcher-restart adoption and foreign `--rebind`, so it can refuse or report
`would_attach` where an apply would recover or rebind.

Dry-run exits before acquiring the session lease or writing trust,
journals, tickets, conversation records or backend state. It creates no
backend or seat and does not persist a trust confirmation. An untrusted
changed declaration, unreadable record or failed admission check returns
exit 6; the result includes the available plan and reason. An unfinished
Ghostty or Rex seat journal is preserved and returns its ordinary unfinished
reason instead of settling or clearing recovery. Ordinary launch then
confirms trust through its normal prompt.

This flag is for the committed declaration. It is not valid with `--plan`,
`--prepare`, `--apply`, `--placement` or `--request`, which retain their
separate public-intent contract.
