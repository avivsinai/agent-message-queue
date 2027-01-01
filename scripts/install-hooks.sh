#!/bin/sh
# Install git hooks for this repository.
# An existing pre-push hook is left in place unless it is already this
# script's hook, or the caller passes --force.

# The common dir holds the hooks for the main checkout and every linked
# worktree. core.hooksPath is not followed: it may name a directory that
# other repositories share.
HOOK_DIR="$(git rev-parse --git-common-dir)/hooks" || exit 1
HOOK="$HOOK_DIR/pre-push"
force=0
if [ "${1:-}" = "--force" ]; then
  force=1
elif [ -n "${1:-}" ]; then
  echo "usage: scripts/install-hooks.sh [--force]" >&2
  exit 2
fi

hook_body() {
  cat << 'EOF'
#!/bin/sh
# Pre-push hook: runs the gate that CI cannot run, and the format check.
# CI runs every other static gate and the tests on each pull request.

# The local ref of a deletion is "(delete)". Read all rows to distinguish a
# mixed push, and keep the checks for an empty or malformed input.
has_ref=0
has_new_ref=0
while read -r local_ref local_sha remote_ref remote_sha; do
  has_ref=1
  if [ "$local_ref" != "(delete)" ]; then
    has_new_ref=1
  fi
done
if [ "$has_ref" -eq 1 ] && [ "$has_new_ref" -eq 0 ]; then
  echo "pre-push: deletion-only push: no build checks required"
  exit 0
fi

# git exports repo-selection variables into hooks; an inherited GIT_DIR
# would point the checks' git commands at this repository itself.
# Config-injection variables are scrubbed too so hook-launched git sees
# only on-disk configuration.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_COMMON_DIR \
  GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_NAMESPACE \
  GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS GIT_CONFIG_NOSYSTEM 2>/dev/null || true

echo "Running pre-push checks..."

if ! make check-public-source fmt-check; then
    echo ""
    echo "❌ Pre-push checks failed. Fix the issues above before pushing."
    exit 1
fi

echo "✓ Pre-push checks passed"
EOF
}

if [ -e "$HOOK" ] || [ -L "$HOOK" ]; then
  if [ "$force" -eq 0 ]; then
    if [ -L "$HOOK" ] || ! hook_body | cmp -s - "$HOOK"; then
      echo "refusing to replace existing pre-push hook: $HOOK (pass --force to replace it)" >&2
      exit 1
    fi
  elif [ -L "$HOOK" ]; then
    rm "$HOOK"
  fi
fi

mkdir -p "$HOOK_DIR" || exit 1
hook_body > "$HOOK" || exit 1
chmod +x "$HOOK" || exit 1
echo "✓ Installed pre-push hook"
