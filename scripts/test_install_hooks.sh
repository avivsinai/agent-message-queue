#!/bin/sh
# agent-message-queue-7hr: install-hooks.sh used to truncate an existing
# pre-push hook. A foreign hook must stay, and --force may replace it.
set -eu

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/amq-install-hooks.XXXXXX")"
cleanup() { rm -rf "$WORK"; }
trap cleanup EXIT INT TERM

REPO="$WORK/repo"
mkdir -p "$REPO"
git -C "$REPO" init -q
HOOK="$REPO/.git/hooks/pre-push"
printf 'foreign hook\n' > "$HOOK"

set +e
err="$(cd "$REPO" && sh "$ROOT/scripts/install-hooks.sh" 2>&1)"
code=$?
set -e
named="$(git -C "$REPO" rev-parse --git-dir)/hooks/pre-push"
if [ "$code" -eq 0 ] || ! printf '%s\n' "$err" | grep -F -q "$named"; then
  echo "FAIL: foreign hook was not refused (exit=$code)"
  printf '%s\n' "$err"
  exit 1
fi
if [ "$(cat "$HOOK")" != "foreign hook" ]; then
  echo "FAIL: foreign hook was modified"
  exit 1
fi

(cd "$REPO" && sh "$ROOT/scripts/install-hooks.sh" --force >/dev/null)
if ! grep -q "Running pre-push checks" "$HOOK"; then
  echo "FAIL: --force did not install the repository hook"
  exit 1
fi

(cd "$REPO" && sh "$ROOT/scripts/install-hooks.sh" >/dev/null)
if ! grep -q "Running pre-push checks" "$HOOK"; then
  echo "FAIL: reinstalling the repository hook changed it"
  exit 1
fi

# A linked worktree has no hooks directory of its own; git reads the shared one.
git -C "$REPO" -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m init
git -C "$REPO" worktree add -q --detach "$WORK/linked"
mv "$HOOK" "$HOOK.old"
(cd "$WORK/linked" && sh "$ROOT/scripts/install-hooks.sh" >/dev/null)
if ! grep -q "Running pre-push checks" "$HOOK"; then
  echo "FAIL: install from a linked worktree did not install the hook"
  exit 1
fi

# Replace the real old generated hook, not merely a file labelled 'foreign'.
# It ceases to match hook_body exactly once deletion support is installed.
git -C "$ROOT" show HEAD:scripts/install-hooks.sh |
  sed -n "/cat << 'EOF'/,/^EOF$/p" | sed '1d;$d' > "$HOOK"
(cd "$WORK/linked" && sh "$ROOT/scripts/install-hooks.sh" >/dev/null)
if ! grep -q 'deletion-only push: no build checks required' "$HOOK"; then
  echo "FAIL: existing old generated hook was not upgraded"
  exit 1
fi

echo "install-hooks keeps a foreign pre-push hook and upgrades its old hook"
