# amq-zap

`amq-zap` moves dirty Git worktrees between directories or hosts. One
artifact file carries, for each exported worktree: the committed HEAD, the
index snapshot as a tree object, and the byte sidecar of every working file —
staged, unstaged, untracked, symlinks, and paths that are absent on disk.

The workspace codec design (membership, refusal list, artifact shape) is the
worktree section of the AMQ workspace spec.

## Commands

```sh
amq-zap worktree export --repo DIR [--worktree PATH ...] FILE
amq-zap worktree import --repo DIR [--at PATH ...] FILE
```

Both commands accept `--json` (manifest on stdout). Flags come before the
artifact path. An empty selection selects every registered worktree;
`--worktree`/`--at` take repository-relative or absolute paths (import also
accepts an entry id from the manifest).

## Artifact

One tar file, three member kinds:

- `manifest.json` — the table of contents; its digests bind the bundle and
  every sidecar byte;
- `bundle.pack` — a Git bundle carrying transaction-private
  `refs/amq-zap/<tx>/<id>/{head,index}` refs (removed from the source again
  before the export finishes);
- `sidecar/<id>/<path>` — the working bytes, with one symlink entry per
  symlink.

## What does not move

Stashes, upstream settings, non-sample hooks, ignored paths, and anything
outside the selected worktrees stay behind. The export lists them in the
manifest's `omitted` array.

## Refusals

The codec fails closed before any artifact is written or any byte lands.
Each refusal is one typed line and exit 6 (`AMQ_ZAP_*`):

| Code | Condition |
| --- | --- |
| `NOT_A_REPOSITORY` | path is not a Git repository, or is a linked worktree rather than a root |
| `NOT_A_WORKTREE` | selected path is not a registered worktree |
| `DUPLICATE_WORKTREE` | path selected twice |
| `MEMBERSHIP` | the export scope holds an AMQ root, `.amqrc`, or `.amq/launch.json` |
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
| `DEST_EXISTS` / `BRANCH_CONFLICT` | the destination already holds that worktree path, or the branch head differs |
| `DIGEST_MISMATCH` | manifest digest does not match the bundle or a sidecar byte |
| `SECRET_MATERIAL` | the bundled history contains a bridge identity or host id file |

## Environment

The export never writes the user's index, branches, or user refs. The import
creates worktrees detached at the bundled HEAD, restores the index through a
temporary index file, and writes the sidecar bytes with digest and size
verification.
