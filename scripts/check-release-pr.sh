#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: scripts/check-release-pr.sh [--repo owner/name] <pr-number> <X.Y.Z>" >&2
  exit 2
}

repository=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --repo)
      [[ $# -ge 2 ]] || usage
      repository="$2"
      shift 2
      ;;
    -h|--help)
      usage
      ;;
    --)
      shift
      break
      ;;
    -*)
      usage
      ;;
    *)
      break
      ;;
  esac
done

[[ $# -eq 2 ]] || usage
pr="$1"
raw_version="$2"
version="${raw_version#v}"

if [[ ! "$pr" =~ ^[1-9][0-9]*$ ]]; then
  echo "error: pr-number must be a positive integer, got: $pr" >&2
  exit 2
fi
if [[ ! "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  echo "error: version must be X.Y.Z, got: $raw_version" >&2
  exit 2
fi

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd -- "${script_dir}/.." && pwd)"

if [[ -z "$repository" ]]; then
  repository="${GITHUB_REPOSITORY:-}"
fi
if [[ -z "$repository" ]]; then
  origin_remote="$(git -C "$repo_root" remote get-url origin 2>/dev/null || true)"
  case "$origin_remote" in
    git@github.com:*/*)
      repository="${origin_remote#git@github.com:}"
      repository="${repository%.git}"
      ;;
    https://github.com/*/*)
      repository="${origin_remote#https://github.com/}"
      repository="${repository%.git}"
      ;;
    ssh://git@github.com/*/*)
      repository="${origin_remote#ssh://git@github.com/}"
      repository="${repository%.git}"
      ;;
  esac
fi
if [[ -z "$repository" ]]; then
  repository="$(cd -- "$repo_root" && gh repo view --json nameWithOwner --jq .nameWithOwner)"
fi
if [[ ! "$repository" =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]]; then
  echo "error: invalid repository slug: $repository" >&2
  exit 2
fi

scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT

# 1. Read and pin PR metadata.
gh api "repos/${repository}/pulls/${pr}" > "$scratch/pr.json"

pr_fields="$(python3 - "$scratch/pr.json" "$version" <<'PY'
import json, re, sys

pr = json.load(open(sys.argv[1], encoding="utf-8"))
version = sys.argv[2]
oid_re = re.compile(r"^[0-9a-f]{40}$")

state = pr.get("state")
draft = bool(pr.get("draft"))
title = pr.get("title")
want_title = f"chore(release): v{version}"
base = pr.get("base") or {}
head = pr.get("head") or {}
base_ref = base.get("ref")
base_sha = base.get("sha") or ""
head_sha = head.get("sha") or ""

errors = []
if state != "open":
    errors.append(f"PR state is {state!r}, want 'open'")
if draft:
    errors.append("PR is a draft")
if base_ref != "main":
    errors.append(f"PR base ref is {base_ref!r}, want 'main'")
if title != want_title:
    errors.append(f"PR title is {title!r}, want {want_title!r}")
if not oid_re.match(base_sha):
    errors.append(f"invalid PR base sha: {base_sha!r}")
if not oid_re.match(head_sha):
    errors.append(f"invalid PR head sha: {head_sha!r}")

if errors:
    for msg in errors:
        print(f"release-pr-check: FAIL pr=#{pr.get('number')} ({msg})", file=sys.stderr)
    raise SystemExit(1)

print(base_sha)
print(head_sha)
PY
)"
base_sha="$(printf '%s\n' "$pr_fields" | sed -n '1p')"
head_sha="$(printf '%s\n' "$pr_fields" | sed -n '2p')"

# 2. Verify a completed main push CI success run (not cancelled) on the exact PR base SHA.
gh api --paginate --slurp \
  "repos/${repository}/actions/workflows/ci.yml/runs?event=push&branch=main&head_sha=${base_sha}&per_page=100" \
  > "$scratch/runs.json"

main_ci_url="$(python3 - "$scratch/runs.json" "$base_sha" <<'PY'
import json, sys

pages = json.load(open(sys.argv[1], encoding="utf-8"))
base_sha = sys.argv[2]
runs = []
for page in pages:
    if isinstance(page, dict):
        runs.extend(page.get("workflow_runs") or [])

seen = []
for run in runs:
    if run.get("event") != "push" or run.get("head_branch") != "main" or run.get("head_sha") != base_sha:
        continue
    status = run.get("status") or ""
    conclusion = run.get("conclusion") or ""
    seen.append(f"{run.get('id')}:{status}/{conclusion or 'pending'}")
    if status == "completed" and conclusion == "success":
        print(run.get("html_url") or str(run.get("id")))
        raise SystemExit(0)

detail = ", ".join(seen) if seen else "no main push ci.yml runs found"
print(f"release-pr-check: FAIL main CI has no completed success run on base {base_sha} ({detail})", file=sys.stderr)
raise SystemExit(1)
PY
)"

# A private bare repository that borrows the caller's objects, so fetches never
# write refs or objects into the caller checkout.
ensure_private_git() {
  [[ -d "$scratch/git" ]] && return 0
  origin_url="$(git -C "$repo_root" remote get-url origin)"
  common_dir="$(git -C "$repo_root" rev-parse --git-common-dir)"
  case "$common_dir" in
    /*) ;;
    *) common_dir="${repo_root}/${common_dir}" ;;
  esac
  git init --bare --quiet "$scratch/git"
  printf '%s/objects\n' "$common_dir" > "$scratch/git/objects/info/alternates"
}

# 3. Make both pinned commits readable without mutating the caller checkout,
#    then extract the trusted allowlist config and version-checker scripts from
#    the pinned base_sha (never from the caller working tree or candidate head).
git_source="$repo_root"
need_head=0
need_base=0
git -C "$repo_root" cat-file -e "${head_sha}^{commit}" 2>/dev/null || need_head=1
git -C "$repo_root" cat-file -e "${base_sha}^{commit}" 2>/dev/null || need_base=1

if [[ "$need_head" -eq 1 || "$need_base" -eq 1 ]]; then
  ensure_private_git
  if [[ "$need_head" -eq 1 ]]; then
    git -C "$scratch/git" fetch --no-tags --quiet "$origin_url" "pull/${pr}/head"
    fetched_sha="$(git -C "$scratch/git" rev-parse --verify 'FETCH_HEAD^{commit}')"
    if [[ "$fetched_sha" != "$head_sha" ]]; then
      echo "release-pr-check: FAIL PR #${pr} head moved during check (pinned ${head_sha}, fetched ${fetched_sha})" >&2
      exit 1
    fi
  fi
  if [[ "$need_base" -eq 1 ]]; then
    git -C "$scratch/git" fetch --no-tags --quiet "$origin_url" "refs/heads/main"
    if ! git -C "$scratch/git" cat-file -e "${base_sha}^{commit}" 2>/dev/null; then
      echo "release-pr-check: FAIL base commit ${base_sha} not found on origin main" >&2
      exit 1
    fi
  fi
  git_source="$scratch/git"
fi

mkdir -p "$scratch/base"
python3 - "$git_source" "$base_sha" "$scratch/base" <<'PY'
import io, pathlib, subprocess, sys, tarfile

git_source, base_sha, dest_root = sys.argv[1:4]
trusted_paths = [
    "release-please-config.json",
    "scripts/check-release-version.sh",
    "scripts/release_changelog_section.py",
]
allowed = set(trusted_paths)

archive = subprocess.run(
    ["git", "-C", git_source, "archive", "--format=tar", base_sha, "--", *trusted_paths],
    check=True,
    stdout=subprocess.PIPE,
)

dest = pathlib.Path(dest_root).resolve()
extracted = set()
with tarfile.open(fileobj=io.BytesIO(archive.stdout), mode="r:") as tf:
    for member in tf.getmembers():
        if member.isdir():
            continue
        name = pathlib.PurePosixPath(member.name).as_posix()
        if not member.isfile() or name not in allowed:
            print(f"release-pr-check: FAIL unexpected base archive entry {member.name!r}", file=sys.stderr)
            raise SystemExit(1)
        target = (dest / name).resolve()
        if dest not in target.parents:
            print(f"release-pr-check: FAIL unsafe base archive path {member.name!r}", file=sys.stderr)
            raise SystemExit(1)
        target.parent.mkdir(parents=True, exist_ok=True)
        src = tf.extractfile(member)
        assert src is not None
        target.write_bytes(src.read())
        extracted.add(name)

missing = sorted(allowed - extracted)
if missing:
    print(
        "release-pr-check: FAIL pinned base is missing trusted release files: " + ", ".join(missing),
        file=sys.stderr,
    )
    raise SystemExit(1)
PY
chmod 0700 "$scratch/base/scripts/check-release-version.sh"

# 4. Verify the paginated PR file list changes only trusted base_sha release metadata.
gh api --paginate --slurp "repos/${repository}/pulls/${pr}/files?per_page=100" > "$scratch/files.json"

changed_count="$(python3 - "$scratch/base/release-please-config.json" "$scratch/pr.json" "$scratch/files.json" "$scratch/allowlist.json" "$scratch/pr-files.json" <<'PY'
import json, pathlib, sys

cfg = json.load(open(sys.argv[1], encoding="utf-8"))
pr = json.load(open(sys.argv[2], encoding="utf-8"))
pages = json.load(open(sys.argv[3], encoding="utf-8"))
allowlist_out = sys.argv[4]
pr_files_out = sys.argv[5]

extra_files = ((cfg.get("packages") or {}).get(".") or {}).get("extra-files") or []
allowlist = {"CHANGELOG.md", ".release-please-manifest.json"}
for entry in extra_files:
    path = entry.get("path") if isinstance(entry, dict) else entry
    if not isinstance(path, str) or not path:
        print("release-pr-check: FAIL invalid extra-files entry in base release-please-config.json", file=sys.stderr)
        raise SystemExit(1)
    p = pathlib.PurePosixPath(path)
    if p.is_absolute() or ".." in p.parts or p.as_posix() != path:
        print(f"release-pr-check: FAIL unsafe extra-files path in base release-please-config.json: {path!r}", file=sys.stderr)
        raise SystemExit(1)
    allowlist.add(path)

files = []
for page in pages:
    if isinstance(page, list):
        files.extend(page)

if not files:
    print("release-pr-check: FAIL PR has no changed files", file=sys.stderr)
    raise SystemExit(1)

expected_count = pr.get("changed_files")
if isinstance(expected_count, int) and len(files) != expected_count:
    print(
        f"release-pr-check: FAIL PR file list length ({len(files)}) does not match pinned PR changed_files ({expected_count})",
        file=sys.stderr,
    )
    raise SystemExit(1)

extras = []
non_modified = []
filenames = []
for item in files:
    filename = item.get("filename") or ""
    prev = item.get("previous_filename") or ""
    status = item.get("status") or ""
    filenames.append(filename)
    if filename not in allowlist:
        extras.append(filename)
    if prev and prev not in allowlist:
        extras.append(prev)
    if status != "modified":
        non_modified.append(f"{filename} ({status})")

if extras or non_modified:
    parts = []
    if extras:
        parts.append("extra files: " + ", ".join(sorted(set(extras))))
    if non_modified:
        parts.append("non-modified files: " + ", ".join(sorted(set(non_modified))))
    print(
        "release-pr-check: FAIL non-release changes detected ("
        + "; ".join(parts)
        + "); route to ordinary exact-head review per docs/release.md",
        file=sys.stderr,
    )
    raise SystemExit(1)

with open(allowlist_out, "w", encoding="utf-8") as fh:
    json.dump(sorted(allowlist), fh)
with open(pr_files_out, "w", encoding="utf-8") as fh:
    json.dump(sorted(set(filenames)), fh)

print(len(files))
PY
)"

# 5. Verify the pinned git diff (base...head), extract only allowlisted candidate
#    files as data into a private scratch dir, and run the trusted base_sha
#    check-release-version.sh against them.
mkdir -p "$scratch/candidate"
python3 - "$git_source" "$base_sha" "$head_sha" "$scratch/allowlist.json" "$scratch/pr-files.json" "$scratch/candidate" <<'PY'
import io, json, pathlib, subprocess, sys, tarfile

git_source, base_sha, head_sha, allowlist_path, pr_files_path, dest_root = sys.argv[1:7]
allowlist = json.load(open(allowlist_path, encoding="utf-8"))
pr_files = json.load(open(pr_files_path, encoding="utf-8"))
allowed = set(allowlist)

# Confirm the immutable git three-dot diff between pinned base and head matches
# the paginated PR file list and stays inside the release-only allowlist.
diff = subprocess.run(
    ["git", "-C", git_source, "diff", "-z", "--name-status", "--no-renames", f"{base_sha}...{head_sha}"],
    check=True,
    stdout=subprocess.PIPE,
)
tokens = [tok.decode("utf-8", errors="surrogateescape") for tok in diff.stdout.split(b"\0") if tok]
if len(tokens) % 2 != 0:
    print("release-pr-check: FAIL unexpected git diff --name-status output", file=sys.stderr)
    raise SystemExit(1)

git_files = []
git_extras = []
git_non_modified = []
for i in range(0, len(tokens), 2):
    status, path = tokens[i], tokens[i + 1]
    git_files.append(path)
    if path not in allowed:
        git_extras.append(path)
    if status != "M":
        git_non_modified.append(f"{path} ({status})")

if git_extras or git_non_modified:
    parts = []
    if git_extras:
        parts.append("extra files: " + ", ".join(sorted(set(git_extras))))
    if git_non_modified:
        parts.append("non-modified files: " + ", ".join(sorted(set(git_non_modified))))
    print(
        "release-pr-check: FAIL pinned git diff has non-release changes ("
        + "; ".join(parts)
        + "); route to ordinary exact-head review per docs/release.md",
        file=sys.stderr,
    )
    raise SystemExit(1)

if sorted(set(git_files)) != pr_files:
    print(
        "release-pr-check: FAIL paginated PR file list does not match pinned git diff "
        f"({base_sha}...{head_sha}); PR may have updated during check",
        file=sys.stderr,
    )
    raise SystemExit(1)

archive = subprocess.run(
    ["git", "-C", git_source, "archive", "--format=tar", head_sha, "--", *allowlist],
    check=True,
    stdout=subprocess.PIPE,
)

dest = pathlib.Path(dest_root).resolve()
extracted = set()
with tarfile.open(fileobj=io.BytesIO(archive.stdout), mode="r:") as tf:
    for member in tf.getmembers():
        if member.isdir():
            continue
        name = pathlib.PurePosixPath(member.name).as_posix()
        if not member.isfile() or name not in allowed:
            print(f"release-pr-check: FAIL unexpected archive entry {member.name!r}", file=sys.stderr)
            raise SystemExit(1)
        target = (dest / name).resolve()
        if dest not in target.parents:
            print(f"release-pr-check: FAIL unsafe archive path {member.name!r}", file=sys.stderr)
            raise SystemExit(1)
        target.parent.mkdir(parents=True, exist_ok=True)
        src = tf.extractfile(member)
        assert src is not None
        target.write_bytes(src.read())
        extracted.add(name)

missing = sorted(allowed - extracted)
if missing:
    print(
        "release-pr-check: FAIL pinned head is missing allowlisted release files: " + ", ".join(missing),
        file=sys.stderr,
    )
    raise SystemExit(1)
PY

if ! (cd "$scratch/candidate" && "$scratch/base/scripts/check-release-version.sh" "$version" >"$scratch/version-check.out" 2>&1); then
  cat "$scratch/version-check.out" >&2
  echo "release-pr-check: FAIL release metadata check failed on pinned head ${head_sha} for ${version}" >&2
  exit 1
fi

# 6. The release must contain the present main: anything missing would ship in
#    the tag without appearing in the release notes.
ensure_private_git
git -C "$scratch/git" fetch --no-tags --quiet "$origin_url" "refs/heads/main"
main_sha="$(git -C "$scratch/git" rev-parse --verify 'FETCH_HEAD^{commit}')"
ancestor_status=0
git -C "$scratch/git" merge-base --is-ancestor "$main_sha" "$head_sha" || ancestor_status=$?
if [[ "$ancestor_status" -eq 1 ]]; then
  missing_count="$(git -C "$scratch/git" rev-list --count "${head_sha}..${main_sha}")"
  echo "release-pr-check: FAIL release PR #${pr} head ${head_sha} does not contain ${missing_count} commit(s) on main:" >&2
  git -C "$scratch/git" log --format=%s --max-count=10 "${head_sha}..${main_sha}" >&2
  echo "run scripts/release.sh ${version} again to refresh the release PR, then check it again" >&2
  exit 1
elif [[ "$ancestor_status" -ne 0 ]]; then
  echo "release-pr-check: FAIL cannot compare main ${main_sha} with release head ${head_sha}" >&2
  exit 1
fi

printf 'release-pr-check: PASS pr=#%s version=%s base=%s head=%s main_ci=%s files=%s\n' \
  "$pr" "$version" "$base_sha" "$head_sha" "$main_ci_url" "$changed_count"
