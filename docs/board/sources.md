# Configure board sources

*Reference.*

## Sources and configuration

Sync reads AMQ through read-only CLI commands. Historical metadata
comes from `amq thread list --all-sessions --json`; full bodies come
from `amq thread --id THREAD --agents HANDLES --include-body --json
--root ROOT`. Missing bodies, conflicting message content and read
bounds are coverage gaps. Beads comes from `bd --readonly --sandbox
list --json --all --limit 0`; an open bead's description and notes
show in its details; every bead shows a one-sentence summary of its
description. The namespace is the canonical `database_path` returned
by `bd --readonly --sandbox info --json`, checked before and after
acquisition. The board never changes source records.

Roster, usage, GitHub and configured provider coverage are secondary
facts. Codex goals are read with `sqlite3` read-only, without writing
to the Codex home; a live WAL database needs its `-wal` and `-shm`
files. A Codex home that holds no goals store is a source that is not
set up, not a failed read. Active status records source progress, never observed
execution. Codex goal aliases combine the canonical `CODEX_HOME` and
the native goal UUID; the thread UUID is container context, never
identity. A replacement goal keeps a distinct permanent task.

Claude filesystem tasks are read from any Claude Code version; a task file
without the expected id, subject, description, status, blocks and blockedBy
fields is refused. Their identity includes canonical home, list ID and task ID. Default UUID lists need
a matching session transcript in that exact home with a project cwd. Team and
custom lists need an explicit project-local snapshot binding:

```sh
amq-board bind-claude-list --home /absolute/claude-home --list native-list
amq-board bind-claude-list --home container:0123456789ab --list container:0123456789ab
amq-board unbind-claude-list --home /absolute/claude-home --list native-list
amq-board unbind-claude-list --binding-key '<printed-public-key>'
```

An unbound-list remedy prints opaque home and list references. Its
project-routed bind command resolves both to exact raw values only from the
private snapshot and refuses an unknown, ambiguous or foreign reference.
Neither the native UUID nor its home enters public coverage text or the copy
command. Binding changes share the serialized owner path. Bind and unbind
print a public key with a home label and opaque list reference. `--binding-key`
accepts that printed key or the exact stored key. An ambiguous public key
changes nothing. Revocation accepts the exact stored key even when the native
home or its path alias has disappeared. Acquisition with a removed
or replaced binding cannot admit tasks at commit. Native task owners remain
separate from AMQ container attribution. The source reads filesystem task
lists and states that storageV5 is not read as its scope. A list with no task
file is no tasks. Unbound lists and unreadable or unsupported files are
incomplete coverage; only a read that cannot run (the Claude home or its
task directory unreadable, or the project worktrees unknown) degrades the
source, and a degraded source always states its reason.
A single 16 MiB acquisition byte budget covers task payloads and session scope
reads across all homes. A stopped or incomplete scope preserves prior facts.
The filesystem adapter cannot certify other backends are empty. Native file
absence retains the prior task fact; it does not complete or cancel a task.
Native acquisition does not use model inference.

Configuration uses `~/.amq/board.json` and `.amq/board.json`. Settings
include `sources`, `humans`, `forges`, `providers`, `liveness_window`,
`stale_after`, `ready_grace` (default `15m`), `dialog_wait` (default
`3m`), `shipped_window` (default `7d`), `retro_mail` (default `false`),
`owner_question_reminder` (default
unset), user-only `open.enabled` (default `true`), `answer_hold` (default `15s`,
`0s` sends at once), `obligation_max_age` (default 14 d),
`decided_window` (default 24 h), and user-only
`usage`. Sync and serve reload configuration; a refused edit keeps
the last good value. Source identity is restart-only. Usage
collection can be disabled with `{"usage":{"enabled":false}}`.

The user-only `title` key controls the visible page name without changing
project identity or routes. The board uses one light theme and has no saved
theme choice.

The optional `pages` and `landing_view` keys control the view registry. For example,
`{"pages":["inbox","team","orders"],"landing_view":"inbox"}`
renders only those three HTML pages, in that flat navigation order, and
lands on Inbox. `landing_view` must name a listed HTML view. The `nav_layout`
key is ignored as an unknown key, with no warning or stored behavior. Retired
`pages` and `landing_view` IDs migrate silently while reading.
`amq-board team roots add` writes the current IDs to the user file and prints
one line when it changes them: `home`,
`decisions`, and `requests` become `inbox`; `coders` and `floor` become `team`;
`projects`, `roadmap`, and `history` become `flow`; `instructions` becomes
`orders`; `models` becomes `cost`; `sources` becomes `status`. Duplicate mapped IDs are removed in their original
order. Every width uses the same sidebar; at 860px and below it sits above
the page.
`pages` accepts only IDs with an HTML page. Unknown, duplicate, or empty
IDs are refused with a key-specific warning. A CLI-only ID, such as `next`, is
dropped with a warning and the rest applies. The page emits no
links to unrendered sections. `pages` is a display and navigation filter,
not an access boundary: `model.json`, `pane.json`, and `/actions` keep the
full snapshot. The HTML selection does not limit `--view`, selected text, or
selected JSON; those machine faces keep every registered view, including
CLI-only IDs. These faces redact native session IDs used by usage, hooks and retry,
transcript paths, per-file model stops, usage-listing IDs and raw roster working
directories; the private board snapshot retains the evidence needed for Floor
attribution, retry decisions and launch identity joins.
Native container IDs in items, source facts, catalogue facts and related records
are `container:<12 hex>` references. Random native UUID container references
and usage account keys retain their source-qualified SHA-256 form.
Path-derived Codex and Claude home/list namespaces, AMQ roots, message keys,
duplicate-worktree suffixes and machine-history project IDs use HMAC-SHA-256
with domain separation instead. The key is 32 random bytes in
`~/.amq/board-label-key`, created once under a lock with mode `0600` and a
private `0700` parent on Unix. It never enters public output or bridge
payloads, and labels are scoped to one install. A corrupt, unsafe, unreadable
or replaced key stops the board; there is no unsalted fallback. Losing the key
rotates labels. Raw private records remain readable, but old HMAC values
cannot be recovered. Native namespaces become
`<source>:<opaque ID>`, without a config home. Claude namespace hashes cover
the complete home/list key, so equal list IDs in different homes stay distinct;
the container reference still hashes the raw list ID. Aliases and admission
anchors have the form `<source>:<opaque ID>:<task ID>`. Alias slices are copied before projection;
private task joins and source evidence stay raw.
The work-item ID itself is unchanged. A previously saved Claude alias with a
raw list ID or Codex alias with a raw goal namespace reports `task not found`
from `--task`. A retired unsalted public alias reports the exact `amq-board
catalogue` command for finding its current keyed form. Use the
`task-...` card ID or the new public alias printed by the board. Without these keys, the
registry and Inbox landing stay unchanged. The sidebar has one flat
list of pages, then one row per open team. Inbox and Teams show their real
waiting or needs-a-look counts. The
sidebar is a sticky full-height column on wide screens and sits above the page
at 860px and below. Its footer shows publication freshness and update failures.

Codex plan limits use its installed app-server interface and the
existing bounded collector cache; Claude Code, pi and agy publish no
pre-limit figures. `amq presence set` and `amq presence list` read
freshness but never write a source-pinned fact. `usage.homes` adds a
harness home for a harness that writes no record; for example
`{"usage":{"homes":{"pi":["~/other-home"]}}}`.
