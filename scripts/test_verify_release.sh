#!/usr/bin/env bash
set -euo pipefail

# Happy path + stale-watcher failure (no network): exercises
# scripts/verify-release.sh read-only against mock gh, brew, binaries, ps, and
# lsof without restarting or mutating any process or installation.
ROOT="$(git rev-parse --show-toplevel)"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT

mkdir -p "$scratch/bin" "$scratch/watcher-v1" "$scratch/watcher-v0"

cat > "$scratch/bin/amq" <<'SH'
#!/usr/bin/env bash
echo "1.2.3"
SH
cat > "$scratch/bin/amq-board" <<'SH'
#!/usr/bin/env bash
echo "1.2.3"
SH
cat > "$scratch/watcher-v1/amq-board" <<'SH'
#!/usr/bin/env bash
echo "1.2.3"
SH
cat > "$scratch/watcher-v0/amq-board" <<'SH'
#!/usr/bin/env bash
echo "1.2.2"
SH
chmod +x "$scratch/bin/amq" "$scratch/bin/amq-board" \
  "$scratch/watcher-v1/amq-board" "$scratch/watcher-v0/amq-board"

cat > "$scratch/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  'api repos/example/amq/git/ref/tags/v1.2.3')
    echo '{"ref":"refs/tags/v1.2.3","object":{"type":"commit","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}'
    ;;
  'api repos/example/amq/releases/tags/v1.2.3')
    echo '{"tag_name":"v1.2.3","draft":false,"prerelease":false,"published_at":"2026-12-12T20:00:00Z","assets":[{"name":"checksums.txt"},{"name":"amq_1.2.3_darwin_arm64.tar.gz"},{"name":"amq-board_1.2.3_darwin_arm64.tar.gz"}]}'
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
echo " 99999999 /opt/homebrew/bin/amq-board sync --watch --session session1"
PS

cat > "$scratch/bin/lsof" <<'LSOF'
#!/usr/bin/env bash
printf 'p99999999\nftxt\nn%s\nftxt\nn/usr/lib/dyld\n' "$FIXTURE_WATCHER_BIN"
LSOF

chmod +x "$scratch/bin/gh" "$scratch/bin/brew" "$scratch/bin/ps" "$scratch/bin/lsof"

out="$(PATH="$scratch/bin:$PATH" FIXTURE_WATCHER_BIN="$scratch/watcher-v1/amq-board" \
  bash "$ROOT/scripts/verify-release.sh" --repo example/amq 1.2.3)"
grep -Fq "tag: OK ref=refs/tags/v1.2.3 sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" <<<"$out"
grep -Fq "release: OK published_at=2026-12-12T20:00:00Z assets=3" <<<"$out"
grep -Fq "homebrew: OK formula=avivsinai/tap/amq stable=1.2.3 installed=1.2.3" <<<"$out"
grep -Fq "amq: OK path=${scratch}/bin/amq version=1.2.3" <<<"$out"
grep -Fq "amq-board: OK path=${scratch}/bin/amq-board version=1.2.3" <<<"$out"
grep -Fq "watcher: OK pid=99999999 path=${scratch}/watcher-v1/amq-board version=1.2.3" <<<"$out"
grep -Fq "verify-release: PASS version=1.2.3 repo=example/amq tag=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" <<<"$out"

# Stale live watcher running an older self-upgraded binary must fail closed.
if err="$(PATH="$scratch/bin:$PATH" FIXTURE_WATCHER_BIN="$scratch/watcher-v0/amq-board" \
  bash "$ROOT/scripts/verify-release.sh" --repo example/amq 1.2.3 2>&1)"; then
  echo "expected stale watcher version to fail" >&2
  exit 1
fi
grep -Fq "watcher: FAIL pid=99999999 path=${scratch}/watcher-v0/amq-board version=1.2.2 want=1.2.3" <<<"$err"
grep -Fq "verify-release: FAIL version=1.2.3" <<<"$err"

echo "verify-release test ok"
