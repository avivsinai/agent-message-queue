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
# Pre-push hook: removes no refs itself; CI runs tests

# A push that only removes refs sends no new objects. Other pushes, including
# an empty invocation, retain the complete static gates.
zero=0000000000000000000000000000000000000000
has_ref=0
has_new_ref=0
while read -r local_ref local_sha remote_ref remote_sha; do
  has_ref=1
  if [ "$local_sha" != "$zero" ]; then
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

if ! make check; then
    echo ""
    echo "❌ Pre-push checks failed. Fix the issues above before pushing."
    exit 1
fi

echo "✓ Pre-push checks passed"
EOF
}

# The complete previous payload is also ours. Anything else stays foreign.
legacy_hook_body() {
  cat << 'EOF'
#!/bin/sh
# Pre-push hook: runs the static gates before allowing push; CI runs tests

# git exports repo-selection variables into hooks; an inherited GIT_DIR
# would point the checks' git commands at this repository itself.
# Config-injection variables are scrubbed too so hook-launched git sees
# only on-disk configuration.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_COMMON_DIR \
  GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_NAMESPACE \
  GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS GIT_CONFIG_NOSYSTEM 2>/dev/null || true

echo "Running pre-push checks..."

if ! make check; then
    echo ""
    echo "❌ Pre-push checks failed. Fix the issues above before pushing."
    exit 1
fi

echo "✓ Pre-push checks passed"
EOF
}

our_hook_installed() {
  hook_body | cmp -s - "$HOOK" || legacy_hook_body | cmp -s - "$HOOK"
}

if [ -e "$HOOK" ] || [ -L "$HOOK" ]; then
  if [ "$force" -eq 0 ]; then
    if [ -L "$HOOK" ] || ! our_hook_installed; then
      echo "refusing to replace existing pre-push hook: $HOOK" >&2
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
