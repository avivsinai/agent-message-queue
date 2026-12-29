#!/usr/bin/env bash
set -euo pipefail

# Happy path + regressions (PR #2379 review findings, no network): exercises
# scripts/verify-release.sh read-only against mock gh, brew, binaries, ps, and
# lsof without executing discovered watcher paths or mutating anything.
ROOT="$(git rev-parse --show-toplevel)"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT

mkdir -p "$scratch/bin" "$scratch/watcher-v1" "$scratch/watcher-v0"

cat > "$scratch/bin/amq" <<'SH'
#!/usr/bin/env bash
echo "1.2.3"
SH
cat > "$scratch/bin/amq-zap" <<'SH'
#!/usr/bin/env bash
echo "amq-zap 1.2.3"
SH
cat > "$scratch/bin/amq-link" <<'SH'
#!/usr/bin/env bash
echo "amq-link 1.2.3"
SH
cat > "$scratch/bin/amq-board" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$0" >> "$FIXTURE_BOARD_EXEC_LOG"
echo "1.2.3"
SH
# Exact byte copy simulating a self-upgraded live watcher binary on disk.
cp "$scratch/bin/amq-board" "$scratch/watcher-v1/amq-board"

# Distinct untrusted/stale binary that records a tripwire if ever executed.
cat > "$scratch/watcher-v0/amq-board" <<'SH'
#!/usr/bin/env bash
touch "$FIXTURE_UNTRUSTED_EXECUTED"
echo "1.2.3"
SH
chmod +x "$scratch/bin/amq" "$scratch/bin/amq-board" "$scratch/bin/amq-zap" "$scratch/bin/amq-link" \
  "$scratch/watcher-v1/amq-board" "$scratch/watcher-v0/amq-board"

# Real device + inode of fixture binaries for lsof -FfinD responses.
v1_dev_ino="$(python3 -c 'import os,sys; st=os.stat(sys.argv[1]); print(f"0x{st.st_dev:x} {st.st_ino}")' "$scratch/watcher-v1/amq-board")"
v1_dev="${v1_dev_ino%% *}"
v1_ino="${v1_dev_ino#* }"
v0_dev_ino="$(python3 -c 'import os,sys; st=os.stat(sys.argv[1]); print(f"0x{st.st_dev:x} {st.st_ino}")' "$scratch/watcher-v0/amq-board")"
v0_dev="${v0_dev_ino%% *}"
v0_ino="${v0_dev_ino#* }"

cat > "$scratch/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  'api repos/example/amq/git/ref/tags/v1.2.3')
    cat "$FIXTURE_TAG_REF"
    ;;
  'api repos/example/amq/git/tags/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb')
    cat "$FIXTURE_ANNOTATED_TAG"
    ;;
  'api repos/example/amq/releases/tags/v1.2.3')
    echo '{"tag_name":"v1.2.3","draft":false,"prerelease":false,"published_at":"2026-12-12T20:00:00Z","assets":[{"name":"checksums.txt"},{"name":"amq_1.2.3_darwin_arm64.tar.gz"},{"name":"amq-board_1.2.3_darwin_arm64.tar.gz"},{"name": "amq-zap_1.2.3_linux_arm64.tar.gz"},{"name": "amq-zap_1.2.3_linux_amd64.tar.gz"},{"name": "amq-zap_1.2.3_darwin_arm64.tar.gz"},{"name": "amq-zap_1.2.3_darwin_amd64.tar.gz"},{"name": "amq-door_1.2.3_linux_arm64.tar.gz"},{"name": "amq-door_1.2.3_linux_amd64.tar.gz"},{"name": "amq-door_1.2.3_darwin_arm64.tar.gz"},{"name": "amq-door_1.2.3_darwin_amd64.tar.gz"},{"name": "amq-link_1.2.3_linux_arm64.tar.gz"},{"name": "amq-link_1.2.3_linux_amd64.tar.gz"},{"name": "amq-link_1.2.3_darwin_arm64.tar.gz"},{"name": "amq-link_1.2.3_darwin_amd64.tar.gz"}]}'
    ;;
  *)
    echo "Unexpected gh invocation: $*" >&2
    exit 1
    ;;
esac
GH

cat > "$scratch/bin/brew" <<'BREW'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  'info --json=v2 avivsinai/tap/amq')
    echo '{"formulae":[{"full_name":"avivsinai/tap/amq","versions":{"stable":"1.2.3"},"installed":[{"version":"1.2.3"}]}]}'
    ;;
  *)
    echo "Unexpected brew invocation (must be read-only): $*" >&2
    exit 1
    ;;
esac
BREW

cat > "$scratch/bin/ps" <<'PS'
#!/usr/bin/env bash
if [[ "${FIXTURE_PS_FAIL:-0}" == "1" ]]; then
  echo "ps failed" >&2
  exit 1
fi
printf '%s\n' "$FIXTURE_PS_LINE"
PS

cat > "$scratch/bin/lsof" <<'LSOF'
#!/usr/bin/env bash
printf 'p99999999\nftxt\nD%s\ni%s\nn%s\nftxt\nD0x1\ni2\nn/usr/lib/dyld\n' \
  "$FIXTURE_WATCHER_DEV" "$FIXTURE_WATCHER_INO" "$FIXTURE_WATCHER_BIN"
LSOF

chmod +x "$scratch/bin/gh" "$scratch/bin/brew" "$scratch/bin/ps" "$scratch/bin/lsof"

echo '{"ref":"refs/tags/v1.2.3","object":{"type":"commit","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}' > "$scratch/tag-commit.json"
echo '{"ref":"refs/tags/v1.2.3","object":{"type":"tag","sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}' > "$scratch/tag-annotated.json"
echo '{"object":{"type":"tree","sha":"cccccccccccccccccccccccccccccccccccccccc"}}' > "$scratch/annotated-tree.json"

# 1. Happy path with --watch=true: dev/inode + SHA-256 match trusted installed
#    amq-board without executing the discovered watcher path.
: > "$scratch/board-exec.log"
out="$(PATH="$scratch/bin:$PATH" \
  FIXTURE_TAG_REF="$scratch/tag-commit.json" \
  FIXTURE_ANNOTATED_TAG="$scratch/annotated-tree.json" \
  FIXTURE_PS_LINE=" 99999999 /opt/homebrew/bin/amq-board sync --watch=true --session session1" \
  FIXTURE_WATCHER_DEV="$v1_dev" \
  FIXTURE_WATCHER_INO="$v1_ino" \
  FIXTURE_WATCHER_BIN="$scratch/watcher-v1/amq-board" \
  FIXTURE_BOARD_EXEC_LOG="$scratch/board-exec.log" \
  FIXTURE_UNTRUSTED_EXECUTED="$scratch/untrusted-exec" \
  "$BASH" "$ROOT/scripts/verify-release.sh" --repo example/amq 1.2.3)"
grep -Fq "tag: OK ref=refs/tags/v1.2.3 sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" <<<"$out"
grep -Fq "release: OK published_at=2026-12-12T20:00:00Z assets=15" <<<"$out"
grep -Fq "homebrew: OK formula=avivsinai/tap/amq stable=1.2.3 installed=1.2.3" <<<"$out"
grep -Fq "amq: OK path=${scratch}/bin/amq version=1.2.3" <<<"$out"
grep -Fq "amq-board: OK path=${scratch}/bin/amq-board version=1.2.3" <<<"$out"
grep -Fq "amq-zap: OK path=${scratch}/bin/amq-zap version=1.2.3" <<<"$out"
grep -Fq "amq-link: OK path=${scratch}/bin/amq-link version=1.2.3" <<<"$out"
grep -Fq "watcher: OK pid=99999999 path=${scratch}/watcher-v1/amq-board " <<<"$out"
grep -Fq "verify-release: PASS version=1.2.3 repo=example/amq tag=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" <<<"$out"
if [[ "$(wc -l < "$scratch/board-exec.log" | tr -d ' ')" != "1" ]]; then
  echo "expected only trusted installed amq-board to execute once, got:" >&2
  cat "$scratch/board-exec.log" >&2
  exit 1
fi

# 2. Regression (PR #2379 P0 + Go flag form -watch): mismatched/untrusted
#    watcher running with single-dash -watch must be detected and fail closed
#    without ever executing the discovered path.
if err="$(PATH="$scratch/bin:$PATH" \
  FIXTURE_TAG_REF="$scratch/tag-commit.json" \
  FIXTURE_ANNOTATED_TAG="$scratch/annotated-tree.json" \
  FIXTURE_PS_LINE=" 99999999 /opt/homebrew/bin/amq-board sync -watch --session session1" \
  FIXTURE_WATCHER_DEV="$v0_dev" \
  FIXTURE_WATCHER_INO="$v0_ino" \
  FIXTURE_WATCHER_BIN="$scratch/watcher-v0/amq-board" \
  FIXTURE_BOARD_EXEC_LOG="$scratch/board-exec.log" \
  FIXTURE_UNTRUSTED_EXECUTED="$scratch/untrusted-exec" \
  "$BASH" "$ROOT/scripts/verify-release.sh" --repo example/amq 1.2.3 2>&1)"; then
  echo "expected stale -watch watcher identity mismatch to fail" >&2
  exit 1
fi
if [[ -e "$scratch/untrusted-exec" ]]; then
  echo "discovered watcher path was executed!" >&2
  exit 1
fi
grep -Fq "does not match installed amq-board" <<<"$err"
grep -Fq "verify-release: FAIL version=1.2.3" <<<"$err"

# 3. Regression (PR #2379 R2): if the live process's lsof dev/inode does not
#    match the file currently at that path (path replaced by trusted bytes),
#    verify-release must fail closed instead of accepting the replaced path.
if err="$(PATH="$scratch/bin:$PATH" \
  FIXTURE_TAG_REF="$scratch/tag-commit.json" \
  FIXTURE_ANNOTATED_TAG="$scratch/annotated-tree.json" \
  FIXTURE_PS_LINE=" 99999999 /opt/homebrew/bin/amq-board sync -watch=1 --session session1" \
  FIXTURE_WATCHER_DEV="0x1" \
  FIXTURE_WATCHER_INO="1" \
  FIXTURE_WATCHER_BIN="$scratch/watcher-v1/amq-board" \
  FIXTURE_BOARD_EXEC_LOG="$scratch/board-exec.log" \
  FIXTURE_UNTRUSTED_EXECUTED="$scratch/untrusted-exec" \
  "$BASH" "$ROOT/scripts/verify-release.sh" --repo example/amq 1.2.3 2>&1)"; then
  echo "expected replaced path with mismatched dev/inode to fail closed" >&2
  exit 1
fi
grep -Fq "does not match live process" <<<"$err"

# 4. Regression (PR #2379 P1): ps failure must fail closed rather than reporting watcher=none.
if err="$(PATH="$scratch/bin:$PATH" \
  FIXTURE_TAG_REF="$scratch/tag-commit.json" \
  FIXTURE_ANNOTATED_TAG="$scratch/annotated-tree.json" \
  FIXTURE_PS_FAIL=1 \
  FIXTURE_PS_LINE="" \
  FIXTURE_WATCHER_DEV="$v1_dev" \
  FIXTURE_WATCHER_INO="$v1_ino" \
  FIXTURE_WATCHER_BIN="$scratch/watcher-v1/amq-board" \
  FIXTURE_BOARD_EXEC_LOG="$scratch/board-exec.log" \
  FIXTURE_UNTRUSTED_EXECUTED="$scratch/untrusted-exec" \
  "$BASH" "$ROOT/scripts/verify-release.sh" --repo example/amq 1.2.3 2>&1)"; then
  echo "expected ps failure to fail closed" >&2
  exit 1
fi
grep -Fq "watcher: FAIL process enumeration failed" <<<"$err"

# 5. Regression (PR #2379 P1): annotated tag targeting a non-commit must fail closed.
if err="$(PATH="$scratch/bin:$PATH" \
  FIXTURE_TAG_REF="$scratch/tag-annotated.json" \
  FIXTURE_ANNOTATED_TAG="$scratch/annotated-tree.json" \
  FIXTURE_PS_LINE="" \
  FIXTURE_WATCHER_DEV="$v1_dev" \
  FIXTURE_WATCHER_INO="$v1_ino" \
  FIXTURE_WATCHER_BIN="$scratch/watcher-v1/amq-board" \
  FIXTURE_BOARD_EXEC_LOG="$scratch/board-exec.log" \
  FIXTURE_UNTRUSTED_EXECUTED="$scratch/untrusted-exec" \
  "$BASH" "$ROOT/scripts/verify-release.sh" --repo example/amq 1.2.3 2>&1)"; then
  echo "expected non-commit annotated tag to fail closed" >&2
  exit 1
fi
grep -Fq "did not resolve to commit" <<<"$err"

echo "verify-release test ok"
