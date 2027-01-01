# Export and import Git worktrees

Use these commands for Git-only transfer, registered slots, and recovery
artifacts. Queue transfer is in [Move a project to another host](move.md).

## Worktree commands

```sh
amq-zap worktree export --repo DIR [--worktree PATH ...] FILE
amq-zap worktree import --repo DIR [--worktree ID ...] --at ID=PATH [--at ID=PATH ...] FILE
```

Both commands accept `--json` (manifest on stdout). Flags come before the
artifact path. Without `--worktree`, [export](../../internal/zapworktree/zap_export.go)
includes the main checkout and every registered worktree. It carries each
selected checkout's committed HEAD, staged index, and working files, including
non-ignored untracked files. Working-file export excludes untracked `.amqrc`
and `.amq/launch.json` (tracked copies move), root `meta/zap-*` paths,
`.agent-mail` paths at any depth, and AMQ root subtrees (directories containing
`meta/config.json` and `agents/`). Selecting `--worktree PATH` limits export to
the named checkout; repeat the flag to select more than one. The source
checkouts stay in place. Export prints each worktree's ID and path.

Without `--worktree`, [import](../../internal/zapworktree/zap_import.go)
processes every entry in the manifest. Select entries by ID or recorded path
and specify `--at ID=PATH` for **each** selected worktree. The summary prints
the actual repository-relative destination paths. These standalone commands
transfer the selected Git checkouts, not a queue or an environment. The
whole-environment `amq-zap plan` and push/pull flow remains limited to the
linked worktrees declared in `.amq/zap.json`; its main checkout is the anchor.

`amq-zap --version` prints the build version and exits 0. A usage error —
unknown command, missing flag, or a malformed `--at` value — prints the
usage text and exits 2.

## Registered slots

```sh
amq-zap slot add ENV --root R --workspace DIR --control C --peer HOST
amq-zap slot list [--json]
amq-zap slot remove ENV [--json]
```

A slot records the queue root, workspace, private control directory, and
pinned peer host. The host-local index is `~/.amq/zap/slots/ENV.json`; the
full record is `C/slot.json`. The root, control, and workspace paths are
canonicalized at registration. The control directory and the queue cannot be
inside one another: `slot add` refuses that and creates nothing. Adding an
existing environment returns
`SLOT_EXISTS`, which names the queue that holds the name and the next step;
loading a slot whose root identity changed returns `SLOT_MOVED`.

Removal requires an open gate and no transaction in flight. It removes only
the index and slot record. The queue root, gate binding, and completed
transaction history remain. To register the queue again, run `slot add` with
the same name, root, and control directory while the gate is open. The slot
keeps its incarnation and its transfer epoch. The workspace can change. The
peer can change unless the last completed transfer was with another host. A
different name, root or control directory is refused, and the refusal names the
difference. If the control directory is lost, `slot add` creates nothing: put
the directory back from a copy made after the last transfer or recovery, then
run it again.
An older copy can hold an open gate for a queue that the peer owns now, and
`slot add` cannot see that. A removed queue keeps its name. If another queue
takes that name, remove the slot of that queue first. If you renamed the queue
directory, move it back to its registered path.

When a slot cannot be loaded, `slot add`, `slot list` and `slot remove` name
the cause and the step, such as a directory to put back, or the
`amq-zap reclaim` or `amq-zap fork` command of a recovery that did not finish.
Keep the control directory: it holds the transfer history. Move it away only
when the refusal says that it holds the gate of another queue. Slot commands are
supported on macOS and Linux.

## Artifact

One tar file, three member kinds:

- `manifest.json` — the table of contents; its digests bind the bundle and
  every sidecar byte;
- `bundle.pack` — a Git bundle carrying transaction-private
  `refs/amq-zap/<tx>/<id>/{head,index}` refs (export deletes them from the
  source on a best-effort basis and ignores deletion errors, so cleanup
  failure or interruption can leave them behind);
- `sidecar/<id>/<path>` — the working bytes, with one symlink entry per
  symlink.

## What worktree export omits

Stashes, upstream settings, non-sample hooks, ignored paths, excluded paths
(untracked `.amqrc` and `.amq/launch.json`, root `meta/zap-*`, `.agent-mail`
at any depth, and AMQ root subtrees), and anything outside the selected
worktrees stay behind. The manifest's `omitted` array reports only stashes,
upstream settings on selected branches, non-sample hooks, and—within selected
worktrees—AMQ root subtrees, untracked `.amqrc` and `.amq/launch.json`, and
ignored paths. It does not list unselected worktrees or other excluded paths
such as root `meta/zap-*` or non-ignored `.agent-mail` paths.

## Worktree refusals

The standalone worktree commands report typed action refusals with exit
code 6. Usage errors exit 2. A failed host transfer can leave a journal
and a closed gate. Inspect the transaction before taking further action.

| Code | Condition |
| --- | --- |
| `NOT_A_REPOSITORY` | path is not a Git repository, or is a linked worktree rather than a root |
| `NOT_A_WORKTREE` | selected path is not a registered worktree |
| `DUPLICATE_WORKTREE` | path selected twice |
| `MEMBERSHIP` | the worktree is an AMQ root |
| `AT_REQUIRED` | a selected worktree lacks a destination |
| `MERGE_IN_PROGRESS`, `REBASE_IN_PROGRESS`, `CHERRY_PICK_IN_PROGRESS`, `REVERT_IN_PROGRESS`, `BISECT_IN_PROGRESS` | in-progress Git state |
| `SPARSE_CHECKOUT`, `SHALLOW_CLONE`, `PARTIAL_CLONE` | partial working tree or history |
| `CLEAN_SMUDGE_FILTER`, `LFS` | filter drivers (content is not portable through them) |
| `SUBMODULES` | `.gitmodules` present |
| `ASSUME_UNCHANGED`, `SKIP_WORKTREE` | index bits that hide working bytes |
| `INTENT_TO_ADD` | `git add -N` entries; commit or unstage them |
| `NESTED_REPOSITORY` | an embedded repository below the worktree root |
| `UNSUPPORTED_FILE_TYPE` | fifo, socket, device, or Git index mode outside 100644/100755/120000 |
| `TOO_MANY_FILES` | more than 200,000 selected files |
| `WORKTREE_CHANGED` | a file changed while the artifact was written |
| `DEST_EXISTS` | the destination already holds that worktree path, or the path is a registered worktree |
| `BRANCH_CONFLICT` | the recorded branch exists at a different commit or is checked out in another destination worktree |
| `DIGEST_MISMATCH` | manifest digest does not match the bundle or a sidecar byte, or a staged copy differs from what the sender described; in a transfer between hosts, check that both computers run the same `amq-zap` release |
| `SECRET_MATERIAL` | the history, the index or a selected file is a bridge identity, a host id or an AMQ Remote key file, at any depth |
| `IMPORT_IN_PROGRESS` | `.git/amq-zap-import.lock` exists (another import is running, or a prior crash, kill, or cleanup failure left a stale lock) |
| `NAME_COLLISION` | two selected paths the destination filesystem cannot distinguish (case folding or Unicode) |
| `ARTIFACT_CORRUPT` / `ARTIFACT_UNREADABLE` / `ARTIFACT_UNWRITABLE` | the artifact is damaged, unreadable, or its path unwritable |
| `NOT_IN_ARTIFACT` | a selected id or path is not in the artifact |

## Environment

The export never writes the user's index, branches, or user refs. During
staging, the import creates each worktree detached at its bundled HEAD inside a
private staging directory under the destination's git dir, restores the index
through a temporary index file, and writes the sidecar bytes with digest and
size verification, never through a symlink. After staging, it moves each
worktree to its `--at` destination, creates any missing recorded branch at that
HEAD, and reattaches the worktree to it; a worktree exported detached stays
detached. The artifact appears at its path only when complete (written to a
temp file first). Import creates `.git/amq-zap-import.lock` exclusively and
removes it on exit on a best-effort basis; a crash, kill, or cleanup failure
can leave a stale lock file behind, causing later imports to fail with
`IMPORT_IN_PROGRESS` until it is removed.
