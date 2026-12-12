#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: scripts/verify-release.sh [--repo owner/name] [--formula tap/name] <X.Y.Z>" >&2
  exit 2
}

repository=""
formula="avivsinai/tap/amq"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --repo)
      [[ $# -ge 2 ]] || usage
      repository="$2"
      shift 2
      ;;
    --formula)
      [[ $# -ge 2 ]] || usage
      formula="$2"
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

[[ $# -eq 1 ]] || usage
raw_version="$1"
version="${raw_version#v}"
if [[ ! "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  echo "error: version must be X.Y.Z, got: $raw_version" >&2
  exit 2
fi
tag="v${version}"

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

failures=""
add_failure() {
  local msg="$1"
  if [[ -z "$failures" ]]; then
    failures="$msg"
  else
    failures="${failures}; ${msg}"
  fi
}

# 1. Verify immutable release tag exists on GitHub and resolves to a commit.
tag_sha=""
if gh api "repos/${repository}/git/ref/tags/${tag}" > "$scratch/tag.json" 2>"$scratch/tag.err"; then
  tag_info="$(python3 - "$scratch/tag.json" "$tag" <<'PY'
import json, re, sys
ref = json.load(open(sys.argv[1], encoding="utf-8"))
want_ref = f"refs/tags/{sys.argv[2]}"
oid_re = re.compile(r"^[0-9a-f]{40}$")
if ref.get("ref") != want_ref:
    print(f"ERR unexpected ref {ref.get('ref')!r}")
    raise SystemExit(0)
obj = ref.get("object") or {}
otype = obj.get("type") or ""
osha = obj.get("sha") or ""
if not oid_re.match(osha) or otype not in ("commit", "tag"):
    print(f"ERR invalid tag object {otype!r}:{osha!r}")
    raise SystemExit(0)
print(f"OK {otype} {osha}")
PY
)"
  case "$tag_info" in
    "OK commit "*)
      tag_sha="${tag_info#OK commit }"
      printf 'tag: OK ref=refs/tags/%s sha=%s\n' "$tag" "$tag_sha"
      ;;
    "OK tag "*)
      annotated_sha="${tag_info#OK tag }"
      annotated_target=""
      if gh api "repos/${repository}/git/tags/${annotated_sha}" > "$scratch/annotated.json" 2>"$scratch/annotated.err"; then
        annotated_target="$(python3 - "$scratch/annotated.json" <<'PY'
import json, re, sys
obj = (json.load(open(sys.argv[1], encoding="utf-8")).get("object") or {})
otype = obj.get("type") or ""
osha = obj.get("sha") or ""
if otype == "commit" and re.match(r"^[0-9a-f]{40}$", osha):
    print(f"OK {osha}")
else:
    print(f"ERR target type={otype!r} sha={osha!r}")
PY
)"
      fi
      case "$annotated_target" in
        "OK "*)
          tag_sha="${annotated_target#OK }"
          printf 'tag: OK ref=refs/tags/%s sha=%s\n' "$tag" "$tag_sha"
          ;;
        *)
          printf 'tag: FAIL ref=refs/tags/%s (annotated tag %s did not resolve to commit: %s)\n' \
            "$tag" "$annotated_sha" "${annotated_target#ERR }"
          add_failure "tag ${tag} did not resolve to commit"
          ;;
      esac
      ;;
    *)
      printf 'tag: FAIL %s\n' "${tag_info#ERR }"
      add_failure "tag ${tag} invalid"
      ;;
  esac
else
  printf 'tag: FAIL ref=refs/tags/%s not found\n' "$tag"
  add_failure "tag ${tag} missing"
fi

# 2. Verify published GitHub release and expected assets.
if gh api "repos/${repository}/releases/tags/${tag}" > "$scratch/release.json" 2>"$scratch/release.err"; then
  release_check="$(python3 - "$scratch/release.json" "$version" "$tag" <<'PY'
import json, sys

rel = json.load(open(sys.argv[1], encoding="utf-8"))
version, tag = sys.argv[2], sys.argv[3]
errors = []
if rel.get("tag_name") != tag:
    errors.append(f"tag_name={rel.get('tag_name')!r}")
if rel.get("draft") is not False:
    errors.append("draft=true")
if rel.get("prerelease") is not False:
    errors.append("prerelease=true")
published_at = rel.get("published_at") or ""
if not published_at:
    errors.append("published_at missing")

assets = [a.get("name") or "" for a in (rel.get("assets") or []) if isinstance(a, dict)]
asset_set = set(assets)
if "checksums.txt" not in asset_set:
    errors.append("missing checksums.txt")
if not any(name.startswith(f"amq_{version}_") for name in assets):
    errors.append(f"missing amq_{version}_* archive")
if not any(name.startswith(f"amq-board_{version}_") for name in assets):
    errors.append(f"missing amq-board_{version}_* archive")

if errors:
    print("FAIL " + ", ".join(errors))
else:
    print(f"OK published_at={published_at} assets={len(assets)}")
PY
)"
  case "$release_check" in
    OK\ *)
      printf 'release: %s\n' "$release_check"
      ;;
    *)
      printf 'release: %s\n' "$release_check"
      add_failure "release ${tag}: ${release_check#FAIL }"
      ;;
  esac
else
  printf 'release: FAIL %s not found\n' "$tag"
  add_failure "release ${tag} missing"
fi

# 3. Verify Homebrew stable version (strictly read-only: no update/upgrade).
if command -v brew >/dev/null 2>&1; then
  if brew info --json=v2 "$formula" > "$scratch/brew.json" 2>"$scratch/brew.err"; then
    brew_check="$(python3 - "$scratch/brew.json" "$version" "$formula" <<'PY'
import json, sys

doc = json.load(open(sys.argv[1], encoding="utf-8"))
version, formula = sys.argv[2], sys.argv[3]
formulae = doc.get("formulae") or []
if not formulae:
    print(f"FAIL formula {formula} not found")
    raise SystemExit(0)
entry = formulae[0]
stable = ((entry.get("versions") or {}).get("stable")) or ""
installed = [item.get("version") or "" for item in (entry.get("installed") or []) if isinstance(item, dict)]
installed_str = ",".join(installed) if installed else "none"
if stable != version:
    print(f"FAIL formula={formula} stable={stable or 'none'} installed={installed_str} want={version}")
else:
    print(f"OK formula={formula} stable={stable} installed={installed_str}")
PY
)"
    case "$brew_check" in
      OK\ *)
        printf 'homebrew: %s\n' "$brew_check"
        ;;
      *)
        printf 'homebrew: %s\n' "$brew_check"
        add_failure "homebrew: ${brew_check#FAIL }"
        ;;
    esac
  else
    printf 'homebrew: FAIL brew info %s failed\n' "$formula"
    add_failure "homebrew info failed"
  fi
else
  printf 'homebrew: FAIL brew not found on PATH\n'
  add_failure "brew not found"
fi

# 4. Verify installed amq and amq-board --version.
trusted_board_bin=""
trusted_board_ok=0
check_installed_binary() {
  local name="$1"
  local bin_path actual
  if ! bin_path="$(command -v "$name" 2>/dev/null)"; then
    printf '%s: FAIL not found on PATH\n' "$name"
    add_failure "${name} not found"
    return
  fi
  if ! actual="$("$bin_path" --version 2>/dev/null | head -n 1 | tr -d '\r' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')"; then
    printf '%s: FAIL path=%s (--version failed)\n' "$name" "$bin_path"
    add_failure "${name} --version failed"
    return
  fi
  actual="${actual#v}"
  if [[ "$actual" == "$version" ]]; then
    printf '%s: OK path=%s version=%s\n' "$name" "$bin_path" "$actual"
    if [[ "$name" == "amq-board" ]]; then
      trusted_board_bin="$bin_path"
      trusted_board_ok=1
    fi
  else
    printf '%s: FAIL path=%s version=%s want=%s\n' "$name" "$bin_path" "${actual:-empty}" "$version"
    add_failure "${name} version=${actual:-empty} want=${version}"
  fi
}

check_installed_binary "amq"
check_installed_binary "amq-board"

# 5. Verify live current-user amq-board watcher's running executable identity
#    against the trusted installed amq-board binary (read-only; never execute
#    discovered process paths).
resolve_pid_binary() {
  local pid="$1"
  local exe=""
  if [[ -r "/proc/${pid}/exe" ]]; then
    exe="$(readlink -f "/proc/${pid}/exe" 2>/dev/null || true)"
  fi
  if [[ -z "$exe" ]] && command -v lsof >/dev/null 2>&1; then
    if lsof -a -p "$pid" -d txt -Fn > "$scratch/lsof-${pid}.out" 2>/dev/null; then
      exe="$(python3 - "$scratch/lsof-${pid}.out" <<'PY'
import sys
saw_txt = False
with open(sys.argv[1], encoding="utf-8", errors="replace") as fh:
    for line in fh:
        line = line.rstrip("\r\n")
        if line == "ftxt":
            saw_txt = True
        elif saw_txt and line.startswith("n"):
            print(line[1:])
            break
PY
)"
    fi
  fi
  printf '%s' "$exe"
}

if ! ps -u "$(id -u)" -o pid=,command= > "$scratch/ps.out" 2>"$scratch/ps.err"; then
  printf 'watcher: FAIL process enumeration failed\n'
  add_failure "watcher process enumeration failed"
else
  watcher_pids="$(python3 - "$scratch/ps.out" "$$" "$PPID" <<'PY'
import os, shlex, sys

self_pids = {int(sys.argv[2]), int(sys.argv[3])}
pids = []
with open(sys.argv[1], encoding="utf-8", errors="replace") as fh:
    for line in fh:
        line = line.strip()
        if not line:
            continue
        parts = line.split(None, 1)
        if len(parts) != 2 or not parts[0].isdigit():
            continue
        pid = int(parts[0])
        if pid in self_pids:
            continue
        cmd = parts[1]
        try:
            argv = shlex.split(cmd)
        except ValueError:
            argv = cmd.split()
        if not argv:
            continue
        if os.path.basename(argv[0]) != "amq-board":
            continue
        args = argv[1:]
        has_watch = "--watch" in args or "--watch=true" in args
        if "sync" in args and has_watch:
            pids.append(pid)

for pid in sorted(set(pids)):
    print(pid)
PY
)"

  if [[ -z "$watcher_pids" ]]; then
    printf 'watcher: OK status=none\n'
  else
    while IFS= read -r pid; do
      [[ -n "$pid" ]] || continue
      if [[ "$trusted_board_ok" -ne 1 || -z "$trusted_board_bin" ]]; then
        printf 'watcher: FAIL pid=%s (trusted installed amq-board version %s not verified)\n' "$pid" "$version"
        add_failure "watcher pid=${pid} trusted amq-board unverified"
        continue
      fi
      wpath="$(resolve_pid_binary "$pid")"
      if [[ -z "$wpath" ]]; then
        printf 'watcher: FAIL pid=%s (could not resolve running binary path)\n' "$pid"
        add_failure "watcher pid=${pid} binary path unresolved"
        continue
      fi
      identity_check="$(python3 - "$trusted_board_bin" "$wpath" <<'PY'
import hashlib, os, stat, sys

def file_sha256(path):
    fd = os.open(path, os.O_RDONLY)
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            return None, "not a regular file"
        h = hashlib.sha256()
        with os.fdopen(fd, "rb", closefd=False) as fh:
            while True:
                chunk = fh.read(65536)
                if not chunk:
                    break
                h.update(chunk)
        return h.hexdigest(), None
    finally:
        os.close(fd)

trusted_path, watcher_path = sys.argv[1], sys.argv[2]
try:
    trusted_sha, terr = file_sha256(trusted_path)
except OSError as exc:
    print(f"FAIL trusted binary unreadable: {exc}")
    raise SystemExit(0)
if terr:
    print(f"FAIL trusted binary {terr}")
    raise SystemExit(0)
try:
    watcher_sha, werr = file_sha256(watcher_path)
except OSError as exc:
    print(f"FAIL running binary unreadable: {exc}")
    raise SystemExit(0)
if werr:
    print(f"FAIL running binary {werr}")
    raise SystemExit(0)
if watcher_sha != trusted_sha:
    print(f"FAIL sha256={watcher_sha[:12]} want={trusted_sha[:12]} (does not match installed amq-board)")
else:
    print(f"OK sha256={watcher_sha[:12]}")
PY
)"
      case "$identity_check" in
        OK\ *)
          printf 'watcher: OK pid=%s path=%s %s version=%s\n' "$pid" "$wpath" "${identity_check#OK }" "$version"
          ;;
        *)
          printf 'watcher: FAIL pid=%s path=%s (%s)\n' "$pid" "$wpath" "${identity_check#FAIL }"
          add_failure "watcher pid=${pid} ${identity_check#FAIL }"
          ;;
      esac
    done <<<"$watcher_pids"
  fi
fi

if [[ -n "$failures" ]]; then
  printf 'verify-release: FAIL version=%s (%s)\n' "$version" "$failures" >&2
  exit 1
fi

printf 'verify-release: PASS version=%s repo=%s tag=%s\n' "$version" "$repository" "$tag_sha"
