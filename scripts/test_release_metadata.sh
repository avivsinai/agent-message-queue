#!/usr/bin/env bash
set -euo pipefail

unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_COMMON_DIR \
  GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_NAMESPACE 2>/dev/null || true

ROOT="$(git rev-parse --show-toplevel)"
TMPDIR="$(mktemp -d)"
cleanup() {
  rm -rf "$TMPDIR"
}
trap cleanup EXIT

REPO="$TMPDIR/repo"
mkdir -p "$REPO/scripts" "$REPO/skills/amq-cli" "$REPO/skills/amq-spec" \
  "$REPO/.claude-plugin" "$REPO/.codex-plugin"

cp "$ROOT/scripts/resolve-release-metadata.sh" "$REPO/scripts/"
cp "$ROOT/scripts/check-release-version.sh" "$REPO/scripts/"
cp "$ROOT/scripts/prepare-release-tag.sh" "$REPO/scripts/"
cp "$ROOT/scripts/create-release-tag.sh" "$REPO/scripts/"
cp "$ROOT/scripts/"release_*.py "$REPO/scripts/"
chmod +x "$REPO/scripts/resolve-release-metadata.sh" "$REPO/scripts/check-release-version.sh" \
  "$REPO/scripts/release_changelog_section.py"

cat >"$REPO/CHANGELOG.md" <<'EOF'
# Changelog

## [9.9.9](https://example.test/compare/v9.9.8...v9.9.9) (2026-06-22)

### Fixed

- Test release.
EOF

for skill in amq-cli amq-spec; do
  cat >"$REPO/skills/$skill/SKILL.md" <<'EOF'
---
name: test
version: 9.9.9 # x-release-please-version
---

# Test
EOF
done

printf '{".":"9.9.9"}\n' >"$REPO/.release-please-manifest.json"
printf '{"version":"9.9.9"}\n' >"$REPO/.claude-plugin/plugin.json"
printf '{"version":"9.9.9"}\n' >"$REPO/.codex-plugin/plugin.json"

(
  cd "$REPO"
  python3 scripts/release_changelog_section.py 9.9.9 "$TMPDIR/release-notes.md"
)
grep -F "## [9.9.9](https://example.test/compare/v9.9.8...v9.9.9) (2026-06-22)" \
  "$TMPDIR/release-notes.md" >/dev/null

git -C "$REPO" init -q -b main
git -C "$REPO" config user.email test@example.com
git -C "$REPO" config user.name "Release Test"
git -C "$REPO" add .
git -C "$REPO" commit -qm "base"

git -C "$REPO" commit --allow-empty -qm "docs: cleanup (#2)"
feature_squash="$(git -C "$REPO" rev-parse HEAD)"

git -C "$REPO" commit --allow-empty -qm "chore(release): v9.9.9 (#3)"
release_squash="$(git -C "$REPO" rev-parse HEAD)"

run_resolver() {
  local sha="$1"
  local output="$TMPDIR/output"
  local stdout="$TMPDIR/stdout"
  rm -f "$output" "$stdout"
  (
    cd "$REPO"
    EVENT_NAME=push \
      INPUT_TAG= \
      GITHUB_REF=refs/heads/main \
      COMMIT_MESSAGE="$(git log -1 --format=%B "$sha")" \
      GITHUB_SHA="$sha" \
      GITHUB_OUTPUT="$output" \
      ./scripts/resolve-release-metadata.sh
  ) >"$stdout"
}

assert_release_output() {
  local sha="$1"
  local output="$TMPDIR/output"
  grep -Fx "tag=v9.9.9" "$output"
  grep -Fx "version=9.9.9" "$output"
  grep -Fx "release_ref=$sha" "$output"
  grep -Fx "release_sha=$sha" "$output"
}

run_resolver "$release_squash"
assert_release_output "$release_squash" >/dev/null

run_resolver "$feature_squash"
if [[ -s "$TMPDIR/output" ]]; then
  echo "feature commit unexpectedly produced release outputs"
  cat "$TMPDIR/output"
  exit 1
fi
grep -F "No release commit found" "$TMPDIR/stdout" >/dev/null

# Happy path: an exact merged release PR passes pre-tag preparation, then the
# App-authenticated API request creates that commit's immutable release ref.
git init -q --bare "$TMPDIR/origin.git"
git -C "$REPO" remote add origin "$TMPDIR/origin.git"
git -C "$REPO" push -q origin main
mkdir -p "$TMPDIR/bin"
cat > "$TMPDIR/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  "api --paginate --slurp repos/example/amq/commits/${TEST_RELEASE_SHA}/pulls?per_page=100")
    test "$GH_TOKEN" = reader-token
    lookups="$TEST_ORIGIN/lookups"
    if [[ -f "$lookups" ]]; then
      if [[ ! -s "$lookups" ]]; then
        echo empty > "$lookups"
        echo '[[]]'
        exit 0
      fi
      echo linked >> "$lookups"
    fi
    printf '[[{"number":7,"merged_at":"2026-06-22T00:00:00Z","base":{"ref":"main"},"head":{"sha":"%s"},"title":"chore(release): v9.9.9","merge_commit_sha":"%s"}]]\n' "$TEST_RELEASE_HEAD" "$TEST_RELEASE_SHA"
    ;;
  "api repos/example/amq/git/commits/${TEST_RELEASE_HEAD} --jq .tree.sha")
    git rev-parse "${TEST_RELEASE_HEAD}^{tree}"
    ;;
  "api --paginate --slurp repos/example/amq/actions/workflows/ci.yml/runs?event=push&branch=main&head_sha=${TEST_RELEASE_SHA}&per_page=100")
    printf '[{"workflow_runs":[{"id":17,"event":"push","head_branch":"main","head_sha":"%s","status":"completed","conclusion":"success"}]}]\n' "$TEST_RELEASE_SHA"
    ;;
  "api --paginate --slurp repos/example/amq/actions/runs/17/jobs?per_page=100")
    echo '[{"jobs":[]}]'
    ;;
  "api --method POST repos/example/amq/git/refs -f ref=refs/tags/v9.9.9 -f sha=${TEST_RELEASE_SHA}")
    test "$GH_TOKEN" = app-token
    printf '%s\n' "$*" > "$TAG_REQUEST_LOG"
    git --git-dir "$TEST_ORIGIN" update-ref refs/tags/v9.9.9 "$TEST_RELEASE_SHA"
    ;;
  *) echo "Unexpected gh request: $*" >&2; exit 1 ;;
esac
GH
chmod +x "$TMPDIR/bin/gh"
export PATH="$TMPDIR/bin:$PATH"
export TEST_RELEASE_SHA="$release_squash" TEST_RELEASE_HEAD="$feature_squash" TEST_ORIGIN="$TMPDIR/origin.git"
export TAG_REQUEST_LOG="$TMPDIR/tag-request"
: > "$TMPDIR/prepared"
(
  cd "$REPO"
  prepare_release_tag() {
    EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_SHA="$release_squash" \
      COMMIT_MESSAGE="$(git log -1 --format=%B)" GITHUB_REPOSITORY=example/amq \
      GITHUB_OUTPUT="$TMPDIR/prepared" GH_TOKEN=reader-token \
      ./scripts/prepare-release-tag.sh
  }
  prepare_release_tag

  # In #3346 the squash included another PR. Its tree needs separate CI.
  : > "$TMPDIR/prepared"
  other="$(git commit-tree "$(git mktree </dev/null)" -m 'release before the other merge')"
  if result="$(TEST_RELEASE_HEAD="$other" prepare_release_tag 2>&1)"; then
    echo "release tag accepted an untested merge tree" >&2
    exit 1
  fi
  grep -F 'ci run 17 reports macos_cli as missing' <<<"$result"

  # Run 46953134551: the merged PR appeared after the first association lookup.
  ln -s "$(type -P true)" "$TMPDIR/bin/sleep"
  : > "$TMPDIR/prepared"
  : > "$TEST_ORIGIN/lookups"
  prepare_release_tag
  [[ "$(cat "$TEST_ORIGIN/lookups")" == $'empty\nlinked' ]]

  TAG=v9.9.9 RELEASE_SHA="$release_squash" GITHUB_REPOSITORY=example/amq \
    GH_TOKEN=app-token ./scripts/create-release-tag.sh
)
grep -Fx 'tag=v9.9.9' "$TMPDIR/prepared"
grep -Fx "release_sha=$release_squash" "$TMPDIR/prepared"
grep -Fx "api --method POST repos/example/amq/git/refs -f ref=refs/tags/v9.9.9 -f sha=$release_squash" "$TAG_REQUEST_LOG"
test "$(git --git-dir "$TEST_ORIGIN" rev-parse 'refs/tags/v9.9.9^{commit}')" = "$release_squash"

# Tag publication resolves the immutable tag rather than the merge subject.
git -C "$REPO" tag v9.9.9 "$release_squash"
: > "$TMPDIR/tag-output"
(
  cd "$REPO"
  EVENT_NAME=push GITHUB_REF=refs/tags/v9.9.9 GITHUB_SHA="$release_squash" \
    GITHUB_OUTPUT="$TMPDIR/tag-output" ./scripts/resolve-release-metadata.sh
)
grep -Fx 'release_ref=v9.9.9' "$TMPDIR/tag-output"
grep -Fx "release_sha=$release_squash" "$TMPDIR/tag-output"
printf 'release metadata resolver tests ok\n'
