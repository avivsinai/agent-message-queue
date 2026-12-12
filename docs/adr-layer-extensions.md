# ADR: Layer Extension Surfaces

## Status

Accepted.

## Context

AMQ is the local message transport for agent sessions. Higher-level tools such
as team launchers, task boards, and workflow adapters sit above AMQ and need to
discover routing state, store layer-owned metadata, and show users the command
AMQ would run.

That boundary is important:

- AMQ owns mailbox layout, delivery, session routing, cross-project routing,
  replies, receipts, presence, and operational diagnostics.
- Layers own team composition, roles, task decomposition, launch UX, restore
  UX, project-specific rules, and workflow policy.

Implicit integration points are too fragile for external layers:

- Without a stable machine contract for `amq env --json`, layers parse output
  that can change.
- Layers that write metadata under AMQ-owned mailbox directories can collide
  with AMQ files or cleanup logic.
- Layers that explain routes must reimplement AMQ's root, session, project,
  and peer routing rules.
- A setup terminal has no clean way to stamp the source session on a send
  before the sender process is inside `coop exec`.

## Decision

AMQ provides four small, additive surfaces for layer interoperability:

1. A versioned `amq env --json` v1 contract.
2. Reserved extension metadata directories plus a passive manifest convention.
3. A structured `amq route explain --json` command.
4. Explicit `amq send --from-session` support for pre-boot cross-session sends.

AMQ will not become team-aware. It will not read layer-specific files such as
`team.json`, infer persona rosters, or run extension hooks.

A seat in `.amq/launch.json` can name a role, a reusable file that holds the
seat's command, initial input, and resume policy. A role is launch data only:
it resolves to the plan before the trust check, and AMQ gives it no team
meaning. It has no lead, no hierarchy, and no grants, and messaging, routing,
receipts, and presence do not see it. See [Roles](launch-api.md#roles).

## `amq env --json` v1

`amq env --json` is a stable machine-readable contract for scripts and layers.
Existing keys remain compatible. New keys are additive, and consumers must
ignore unknown fields.

A v1 field is always present unless the table below says that it is omitted.
Optional or unconfigured values of the always-present fields render as empty
strings (`""`) for string fields and empty objects (`{}`) for object fields.
`in_session` is always `true` or `false`.

The v1 output includes:

| Field | Type | Meaning |
|------|------|---------|
| `schema_version` | integer | JSON contract version. Value: `1`. |
| `amq_version` | string | AMQ CLI version that produced the response. |
| `root` | string | Resolved active queue root. In a session, this is the session root. |
| `base_root` | string | Base queue root. Equals `root` when `root` is not a session root. |
| `session_name` | string | Current session name when `root` is a session root. Empty outside a session. |
| `in_session` | boolean | True when `root` is classified as a session root. |
| `me` | string | Resolved and validated sender handle. |
| `project` | string | Project identity from `.amqrc`, or its documented fallback when available. |
| `root_source` | string | Source used to resolve `root`, for diagnostics. |
| `peers` | object | Peer project map from `.amqrc`, when configured. Values are resolved absolute base-root paths. |
| `root_id` | string | Opaque identity token of `root`. Omitted when unavailable. |
| `base_root_id` | string | Opaque identity token of `base_root`. Omitted when unavailable. |
| `shell` | string | Shell format that was requested. Omitted when empty. |
| `wake` | boolean | True when `--wake` was passed. Omitted when false. |

Allowed `root_source` values are:

- `flag`
- `env`
- `project_amqrc`
- `global_env`
- `global_amqrc`
- `auto_detect`

Example:

```json
{
  "schema_version": 1,
  "amq_version": "<version>",
  "root": "/repo/.agent-mail/cto",
  "base_root": "/repo/.agent-mail",
  "session_name": "cto",
  "in_session": true,
  "me": "cto",
  "project": "app",
  "root_source": "project_amqrc",
  "peers": {
    "infra": "/work/infra/.agent-mail"
  }
}
```

Layer guidance:

- Use `me` from this response rather than re-validating divergent identity
  rules.
- Use `base_root`, `session_name`, and `in_session` instead of inferring session
  state from path shape.
- Use `peers` directly; relative peer paths from `.amqrc` are resolved against
  the `.amqrc` directory before they appear in this response.

## Extension Metadata Directories

AMQ reserves extension-owned directories so layers can store metadata without
writing into AMQ's own mailbox namespace.

Per-agent metadata:

```text
<AM_ROOT>/agents/<handle>/extensions/<layer>/
```

Root or session metadata:

```text
<AM_ROOT>/extensions/<layer>/
```

The `<layer>` name must be identifier-like: lowercase ASCII letters, digits,
hyphen, underscore, and dot. Reverse-DNS names are allowed, for example
`io.github.example.team-launcher`.
[amq-squad](https://github.com/omriariav/amq-squad), a role-aware agent team
launcher built on AMQ, implements this extension contract.

AMQ guarantees:

- Core AMQ does not create files inside these directories, except under the
  reserved `pi-bridge` layer that the `amq wake` pi bridge owns, the
  board-owned `teams` layer written by the authenticated New team action, the
  `claude-adoption` layer where a live-bound `amq coop join` writes source proof,
  and the owner-controlled `instructions/capture.json` settings file.
- Cleanup does not remove extension directories.
- Doctor commands may inspect manifests, report unknown extension files, and
  warn about malformed extension metadata.

Layer guidance:

- Store layer metadata under the reserved extension namespace, not directly
  beside `inbox`, `outbox`, `receipts`, `dlq`, or future AMQ-owned files.
  Native owner-capture settings use the per-agent `instructions/` layer, with
  `capture.json`; the immutable evidence itself remains an ordinary AMQ owner
  message in the reserved owner's outbox, not an extension-side ledger.
- Use the per-agent directory for launch records, role metadata, restore state,
  and agent-local indexes.
- Use the root or session directory for layer-wide indexes or manifests.

The board writes the shared Team record through `internal/team.EnsureRecord`
at `<hub>/extensions/amq-team/teams/<session>.json`. It holds the schema,
repository, session, state, subject digest, lead, coders, and creation time.
The same action keeps its generated fleet under
`<hub>/<session>/extensions/teams/fleet.json`. Neither file stores Mission.
Mission belongs to the first owner-to-lead message, whose result is retained
by the owner-action journal. A post-launch refusal that proves the lead is
absent closes the exact launch generation and removes this action's generated
fleet and declarations before its terminal `launch undone` result; it does not
create the shared Team record. The closed session name stays reserved. A
refused Apply uses the same exact-file cleanup without a close.

The `claude-adoption` layer stores one schema-1 `<native-UUID>.json` source
record per live-bound source handle, with mode `0600`. It holds source process,
root, cwd, provider configuration and transcript identity metadata, not
transcript text and not a native-conversation claim. Cleanup retains the proof;
the ordinary launch journal owns the resulting claim and acknowledgement.

### Layer Security Expectations

AMQ does not treat arbitrary layer contents as instructions or owner
authority. Its reserved, versioned readers apply their documented checks.
Layers that render other extension data into agent prompts, shell commands,
or UI must validate or escape it. Capture settings are binding and retention
metadata; they are never execution permission.

## Passive Extension Manifest

Extensions may write a passive manifest at:

```text
<AM_ROOT>/extensions/<layer>/manifest.json
```

AMQ may report this manifest in `amq doctor --json`, but AMQ must not execute
extension code or call extension hooks.

Manifest v1:

```json
{
  "schema_version": 1,
  "layer": "io.github.example.team-launcher",
  "version": "<version>",
  "owns": [
    "agents/*/extensions/io.github.example.team-launcher/launch.json",
    "agents/*/extensions/io.github.example.team-launcher/role.md"
  ]
}
```

Fields:

| Field | Type | Meaning |
|------|------|---------|
| `schema_version` | integer | Manifest version. Value: `1`. |
| `layer` | string | Extension layer name. Must match the directory name. |
| `version` | string | Layer version, when known. |
| `owns` | array of strings | Informational relative path patterns owned by the layer. |

This manifest is intentionally passive. It supports diagnostics and provenance,
not lifecycle callbacks.

## Projects companion data

The board reads the `projects` layer from the already validated store's
**base root**, not from a child-session root:

```text
<Store.BaseRoot>/extensions/projects/manifest.json
<Store.BaseRoot>/extensions/projects/<project-key>.json
<Store.BaseRoot>/extensions/projects/_teams.json
```

The companion owns and writes these files. The board never creates,
changes, reorders, or deletes them, and never interprets queue or routing
records as Projects. A stored project is distinct from an AMQ project or
task even when its ID resembles one.

Manifest v1 must contain exactly this layer and ownership declaration:

```json
{
  "schema_version": 1,
  "layer": "projects",
  "owns": ["extensions/projects/*.json"]
}
```

Each project file is one self-contained v1 record. For example:

```json
{
  "schema_version": 1,
  "key": "public-docs",
  "title": "Public documentation",
  "status": "active",
  "lead": "DOCS",
  "order": 1,
  "recorded": true,
  "why": "",
  "areas": [
    {"key": "reference", "title": "Reference", "repo": "examples", "lane": "DOCS"}
  ],
  "pieces": [
    {
      "n": 1,
      "area": "reference",
      "title": "Publish examples",
      "state": "with_reviewers",
      "prs": [{"ref": "examples#17", "url": "https://example.invalid/pull/17"}],
      "waits": []
    }
  ],
  "tasks": [{"id": "T1", "label": "Review examples", "status": "to_do"}],
  "updated_at": "2026-12-08T12:00:00Z"
}
```

The record's `key` must equal its filename without `.json` and match
`[A-Za-z0-9][A-Za-z0-9_-]{0,63}`. `status` is `active`, `paused`, `done`, or
`dropped`; an omitted status defaults to `active`. An optional `order` defaults to zero; records sort by `order`, then
`key`. Areas have unique keys and nullable `repo` and `lane`. Pieces have
positive unique numbers, an existing area, and states `not_started`,
`being_built`, `waiting_on_you`, `with_reviewers`, `done`, or `failed`. PRs
have a ref and an optional HTTPS URL. The `waits` array contains unsatisfied `piece` or `task` references to this
record, or `ticket`, `question`, `ref`, or `build` IDs. A piece cannot wait on
itself. A task wait names a task in the same record. Owner tasks are `to_do`
or `started`.
`lead` is null or a lead lane, and `recorded` and `why` retain the source
availability signals.

The optional `_teams.json` contains `schema_version` and `teams`, where each
entry has `team` and `repo_key`. Teams join an area only when `repo_key`
exactly equals the area's `repo`; a null repo never matches a team. The board
does not expose checkout, current-directory, session, or model fields.
`teams_recorded` distinguishes a validated team list, including a validated
empty list, from absent or unreadable team data. The public `state_labels`
map uses `PR open` for `with_reviewers`; the other labels are the same words
with spaces.

`updated_at` accepts a UTC or offset timestamp, a timestamp without an
offset (interpreted as UTC), or a bare date. Seconds are optional. The board
normalizes it to UTC RFC 3339 text. The board preserves the source piece array order.

The board reads through a pinned root, rejects symlinked directories,
symlinked or other non-regular records, nested paths, unmatched filenames,
duplicate JSON keys, trailing documents, invalid UTF-8,
and control characters in titles. At most 64 projects and 128 directory
entries are accepted. A project file is at
most 256 KiB and its manifest at most 16 KiB. Free-text fields are limited
to 4096 bytes. A known `.<id>.json.tmp-<decimal>` atomic temp name is ignored;
other dot files are not.

Reads are isolated from `Snapshot.Project`. The selected Projects or Roadmap
view, or the complete HTML/JSON model, attaches one typed `ProjectSet` after
the pure projection. The same record set backs both views. Its machine fields are `schema_version`, `state`, `state_labels`, `projects`,
`teams`, `teams_recorded`, and `error_codes`, with normalized UTC
`updated_at` on each source record. An absent optional
directory is `empty`; a complete empty directory is `ready`. Root storage
failures are `refused` or `unavailable`; a malformed record has a keyed,
documented failure beside healthy records. A valid record with `why` retains
its areas, pieces and tasks alongside that message. Errors use stable codes rather
than filesystem paths. These failures do not remove other board views.

The complete model is cached for its publication. A watch publication
compares a digest of the complete meaningful project metadata but stores
only that digest for invalidation, never companion record bodies. Core
snapshot facts and fact-checksum algorithm are unchanged.

## `amq route explain --json`

AMQ owns canonical route explanation because AMQ owns root resolution, session
classification, project identity, peer lookup, and reply routing semantics.

Command shape:

```bash
amq route explain --to <handle> [--project <project>] [--session <session>] --json
```

Optional tooling flags may include:

- `--from-root <path>` (alias `--root`) to explain from an explicit source root.
- `--from-cwd <path>` to resolve `.amqrc` and auto-detection from another
  working directory.
- `--me <handle>` to explain the sender identity used in generated argv.

The JSON output includes:

| Field | Type | Meaning |
|------|------|---------|
| `schema_version` | integer | Route explanation contract version. Value: `1`. |
| `routable` | boolean | True when AMQ can construct a valid route. |
| `argv` | array of strings | Canonical command argv. This is the source of truth. |
| `display_command` | string | Shell-quoted command for humans. Presentation only. |
| `source_root` | string | Resolved source root. |
| `delivery_root` | string | Resolved target delivery root. |
| `source_project` | string | Source project, when known. |
| `target_project` | string | Target project, when known. |
| `source_session` | string | Source session, when known. |
| `target_session` | string | Target session, when set or inferred. |
| `registration` | string | Recipient registration status in the delivery root. Independent of `routable`. Omitted when unknown. |
| `registration_diagnostics` | array of strings | What kept the registration status from being complete. Omitted when empty. |
| `root_source` | string | Where `source_root` came from, using the `amq env --json` `root_source` values. Omitted when unknown. |
| `source_config` | string | The `.amqrc` that decided the route. Omitted when none. |
| `peer_key` | string | The `peers` map key a cross-project route went through. Omitted when none. |
| `error` | string | Human-readable explanation when `routable` is false. |

Example:

```json
{
  "schema_version": 1,
  "routable": true,
  "argv": [
    "amq",
    "send",
    "--to",
    "qa",
    "--project",
    "project-b",
    "--session",
    "qa"
  ],
  "display_command": "amq send --to qa --project project-b --session qa",
  "source_root": "/repo-a/.agent-mail/cto",
  "delivery_root": "/repo-b/.agent-mail/qa",
  "source_project": "project-a",
  "target_project": "project-b",
  "source_session": "cto",
  "target_session": "qa"
}
```

Non-routable example:

```json
{
  "schema_version": 1,
  "routable": false,
  "argv": [],
  "display_command": "",
  "source_root": "/repo-a/.agent-mail/cto",
  "delivery_root": "",
  "source_project": "project-a",
  "target_project": "project-b",
  "source_session": "cto",
  "target_session": "qa",
  "error": "peer project \"project-b\" is not configured"
}
```

Layer guidance:

- Treat `argv` as canonical. Shell strings are for display only.
- Do not reimplement AMQ project, peer, or session routing in layer code.
- Surface non-routable explanations to users instead of generating plausible
  but guessed commands.

## Pre-Boot `--from-session` Sends

AMQ supports explicit source-session stamping from setup terminals:

```bash
amq send \
  --root <base-root> \
  --from-session <source-session> \
  --me <sender> \
  --to <target> \
  --session <target-session> \
  --body "..."
```

Semantics:

- `--root` is the base root for the source and target sessions.
- The `--from-session` and `--session` arguments must resolve under the same
  `--root` base root. AMQ does not accept cross-base-root pre-boot sends in
  this contract.
- `--from-session` is an explicit local-user claim about the source session.
- AMQ validates the source session root exists under the base root.
- AMQ validates the sender handle under the source session using existing
  handle rules.
- AMQ writes the sender outbox copy under the source session.
- AMQ delivers to the target session.
- AMQ stamps `reply_to` as `<sender>@<source-session>` so replies route back to
  the intended source session.

This closes the setup-terminal cross-session case without making AMQ aware of
team rosters or launch tools.

Non-goals:

- AMQ does not create missing source or target sessions as a side effect of
  `send`.
- AMQ does not accept `--from-session` for cross-project peer claims.
- AMQ does not route `--from-session` across distinct base roots.
- AMQ does not read layer metadata to decide the source session.

## Alternatives Considered

### Make AMQ Team-Aware

Rejected. Team composition, roles, launch commands, and workflow policy are
layer responsibilities. Making AMQ read `team.json` or equivalent files would
couple the transport to one orchestrator model.

### Let Layers Keep Reimplementing Routing

Rejected. It creates plausible wrong commands when `.amqrc`, peer config,
custom roots, global roots, or duplicate project basenames are involved.
Routing is already AMQ's domain, so AMQ should expose route explanation.

### Add Active Extension Hooks

Deferred. Hooks around `coop exec`, `doctor`, cleanup, or delivery are easy to
overfit and create execution-order and security problems. Passive manifests and
reserved directories are enough until at least two independent layers need the
same lifecycle event.

### Keep Extension Files in Agent Roots

Rejected. Files directly under `<AM_ROOT>/agents/<handle>/` compete with AMQ's
current and future mailbox namespace. Reserved extension directories give
layers a durable place to write metadata while preserving AMQ's ability to
evolve the mailbox.

## Consequences

- External layers get stable, minimal AMQ-owned APIs for discovery, storage,
  routing explanation, and setup-terminal sends.
- AMQ keeps the product boundary: it remains a message transport, not a task or
  team orchestrator.
- Existing commands remain compatible because all surfaces are additive.
- Layers should move metadata into extension directories and delete duplicated
  AMQ layout or route inference code.
- `amq doctor --json` can report passive extension metadata without executing
  layer code.
