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

# 1. Verify immutable release tag exists on GitHub.
tag_sha=""
if gh api "repos/${repository}/git/ref/tags/${tag}" > "$scratch/tag.json" 2>"$scratch/tag.err"; then
  tag_info="$(python3 - "$scratch/tag.json" "$tag" <<'PY'
import json, sys
ref = json.load(open(sys.argv[1], encoding="utf-8"))
want_ref = f"refs/tags/{sys.argv[2]}"
if ref.get("ref") != want_ref:
    print(f"ERR unexpected ref {ref.get('ref')!r}")
    raise SystemExit(0)
obj = ref.get("object") or {}
otype = obj.get("type") or ""
osha = obj.get("sha") or ""
if not osha or otype not in ("commit", "tag"):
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
      if gh api "repos/${repository}/git/tags/${annotated_sha}" > "$scratch/annotated.json" 2>"$scratch/annotated.err"; then
        tag_sha="$(python3 - "$scratch/annotated.json" <<'PY'
import json, sys
obj = (json.load(open(sys.argv[1], encoding="utf-8")).get("object") or {})
print(obj.get("sha") or "")
PY
)"
      fi
      if [[ -n "$tag_sha" ]]; then
        printf 'tag: OK ref=refs/tags/%s sha=%s\n' "$tag" "$tag_sha"
      else
        printf 'tag: FAIL ref=refs/tags/%s (annotated tag %s did not resolve to commit)\n' "$tag" "$annotated_sha"
        add_failure "tag ${tag} did not resolve to commit"
      fi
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
  else
    printf '%s: FAIL path=%s version=%s want=%s\n' "$name" "$bin_path" "${actual:-empty}" "$version"
    add_failure "${name} version=${actual:-empty} want=${version}"
  fi
}

check_installed_binary "amq"
check_installed_binary "amq-board"

# 5. Verify live amq-board watcher's actual running binary path and version (read-only).
ps -axo pid=,command= > "$scratch/ps.out" 2>/dev/null || : > "$scratch/ps.out"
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
        exe_base = os.path.basename(argv[0])
        if exe_base != "amq-board":
            continue
        if "sync" in argv[1:] and "--watch" in argv[1:]:
            pids.append(pid)

for pid in sorted(set(pids)):
    print(pid)
PY
)"

resolve_pid_binary() {
  local pid="$1"
  local exe=""
  if [[ -r "/proc/${pid}/exe" ]]; then
    exe="$(readlink -f "/proc/${pid}/exe" 2>/dev/null || true)"
  fi
  if [[ -z "$exe" ]] && command -v lsof >/dev/null 2>&1; then
    exe="$(lsof -a -p "$pid" -d txt -Fn 2>/dev/null | python3 -c '
import sys
saw_txt = False
for line in sys.stdin:
    line = line.rstrip("\r\n")
    if line == "ftxt":
        saw_txt = True
    elif saw_txt and line.startswith("n"):
        print(line[1:])
        break
' || true)"
  fi
  printf '%s' "$exe"
}

if [[ -z "$watcher_pids" ]]; then
  printf 'watcher: OK status=none\n'
else
  while IFS= read -r pid; do
    [[ -n "$pid" ]] || continue
    wpath="$(resolve_pid_binary "$pid")"
    if [[ -z "$wpath" ]]; then
      printf 'watcher: FAIL pid=%s (could not resolve running binary path)\n' "$pid"
      add_failure "watcher pid=${pid} binary path unresolved"
      continue
    fi
    if [[ ! -x "$wpath" ]]; then
      printf 'watcher: FAIL pid=%s path=%s (binary not executable)\n' "$pid" "$wpath"
      add_failure "watcher pid=${pid} binary not executable"
      continue
    fi
    wver="$("$wpath" --version 2>/dev/null | head -n 1 | tr -d '\r' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//' || true)"
    wver="${wver#v}"
    if [[ "$wver" == "$version" ]]; then
      printf 'watcher: OK pid=%s path=%s version=%s\n' "$pid" "$wpath" "$wver"
    else
      printf 'watcher: FAIL pid=%s path=%s version=%s want=%s\n' "$pid" "$wpath" "${wver:-empty}" "$version"
      add_failure "watcher pid=${pid} version=${wver:-empty} want=${version}"
    fi
  done <<<"$watcher_pids"
fi

if [[ -n "$failures" ]]; then
  printf 'verify-release: FAIL version=%s (%s)\n' "$version" "$failures" >&2
  exit 1
fi

printf 'verify-release: PASS version=%s repo=%s tag=%s\n' "$version" "$repository" "$tag_sha"
