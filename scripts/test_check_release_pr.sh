#!/usr/bin/env bash
set -euo pipefail

# Isolate from GitHub Actions' GITHUB_REPOSITORY and inherited GIT_* vars
# (observed failure: ci/build run 49033749512).
unset GITHUB_REPOSITORY GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE \
  GIT_OBJECT_DIRECTORY GIT_COMMON_DIR GIT_ALTERNATE_OBJECT_DIRECTORIES \
  GIT_NAMESPACE 2>/dev/null || true

# Happy path (no network): exercises scripts/check-release-pr.sh end-to-end
# against a local fixture repo with paginated PR file lists, main CI success,
# and trusted-base check-release-version.sh execution on candidate data only.
ROOT="$(git rev-parse --show-toplevel)"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT

# Build a minimal local fixture repo + bare origin remote with one release PR.
origin="$scratch/origin.git"
work="$scratch/work"
git init --bare --quiet "$origin"
git init --quiet "$work"
git -C "$work" config user.name "Test"
git -C "$work" config user.email "test@example.com"
git -C "$work" remote add origin "$origin"

mkdir -p "$work/scripts" "$work/.claude-plugin" "$work/skills/amq-cli"
cp "$ROOT/scripts/check-release-pr.sh" "$work/scripts/check-release-pr.sh"
cp "$ROOT/scripts/check-release-version.sh" "$work/scripts/check-release-version.sh"
cp "$ROOT/scripts/"release_*.py "$work/scripts/"
chmod +x "$work/scripts/check-release-pr.sh" "$work/scripts/check-release-version.sh"

cat > "$work/release-please-config.json" <<'JSON'
{
  "packages": {
    ".": {
      "extra-files": [
        {"type": "json", "path": ".claude-plugin/plugin.json", "jsonpath": "$.version"},
        {"type": "generic", "path": "skills/amq-cli/SKILL.md"}
      ]
    }
  }
}
JSON
printf '{\n  ".": "1.0.0"\n}\n' > "$work/.release-please-manifest.json"
printf '{\n  "version": "1.0.0"\n}\n' > "$work/.claude-plugin/plugin.json"
cat > "$work/skills/amq-cli/SKILL.md" <<'MD'
---
name: amq-cli
version: 1.0.0 # x-release-please-version
---
MD
cat > "$work/CHANGELOG.md" <<'MD'
# Changelog

## [1.0.0](https://example.test/compare/v0.9.0...v1.0.0) (2026-12-12)

### Features

* initial
MD

git -C "$work" add -A
git -C "$work" commit --quiet -m "base"
base_sha="$(git -C "$work" rev-parse HEAD)"
git -C "$work" push --quiet origin HEAD:refs/heads/main

# Create the release PR commit in a separate clone and push only to origin's
# refs/pull/42/head so the base checkout does not already have head_sha.
cand="$scratch/cand"
git clone -b main --quiet "$origin" "$cand"
git -C "$cand" config user.name "Test"
git -C "$cand" config user.email "test@example.com"
printf '{\n  ".": "1.1.0"\n}\n' > "$cand/.release-please-manifest.json"
printf '{\n  "version": "1.1.0"\n}\n' > "$cand/.claude-plugin/plugin.json"
cat > "$cand/skills/amq-cli/SKILL.md" <<'MD'
---
name: amq-cli
version: 1.1.0 # x-release-please-version
---
MD
cat > "$cand/CHANGELOG.md" <<'MD'
# Changelog

## [1.1.0](https://example.test/compare/v1.0.0...v1.1.0) (2026-12-12)

### Features

* add release check

## [1.0.0](https://example.test/compare/v0.9.0...v1.0.0) (2026-12-12)

### Features

* initial
MD
git -C "$cand" add -A
git -C "$cand" commit --quiet -m "chore(release): v1.1.0"
head_sha="$(git -C "$cand" rev-parse HEAD)"
git -C "$cand" push --quiet origin "HEAD:refs/pull/42/head"

# Mock gh returning pinned PR metadata, main CI success, and two-page file list.
mkdir -p "$scratch/bin"
cat > "$scratch/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  'repo view --json nameWithOwner --jq .nameWithOwner')
    echo "example/amq"
    ;;
  'api repos/example/amq/pulls/42')
    printf '{"number":42,"state":"open","draft":false,"title":"chore(release): v%s","changed_files":%s,"base":{"ref":"main","sha":"%s"},"head":{"sha":"%s"}}\n' "${FIXTURE_VERSION:-1.1.0}" "$FIXTURE_CHANGED_FILES" "$FIXTURE_BASE" "$FIXTURE_HEAD"
    ;;
  "api --paginate --slurp repos/example/amq/actions/workflows/ci.yml/runs?event=push&branch=main&head_sha=${FIXTURE_BASE}&per_page=100")
    cat "$FIXTURE_RUNS"
    ;;
  "api --paginate --slurp repos/example/amq/actions/workflows/ci.yml/runs?event=pull_request&head_sha=${FIXTURE_HEAD}&per_page=100")
    cat <<JSON
[{"workflow_runs":[{"id":53163447736,"event":"pull_request","head_sha":"$FIXTURE_HEAD","status":"completed","conclusion":"success",
  "pull_requests":[{"number":42,"head":{"sha":"$FIXTURE_HEAD"},"base":{"ref":"main","sha":"$FIXTURE_BASE"}}]}]}]
JSON
    ;;
  "api --paginate --slurp repos/example/amq/actions/runs/53163447736/jobs?per_page=100")
    # Release PR #3346, reduced to the fields used by the check.
    cat <<JSON
[{"jobs":[
  {"name":"macos_rest","head_sha":"$FIXTURE_HEAD","status":"completed","conclusion":"success","run_id":53163447736},
  {"name":"macos_cli","head_sha":"$FIXTURE_HEAD","status":"completed","conclusion":"${FIXTURE_CLI:-success}","run_id":53163447736},
  {"name":"macos_board_launch","head_sha":"$FIXTURE_HEAD","status":"completed","conclusion":"success","run_id":53163447736}
]}]
JSON
    ;;
  'api --paginate --slurp repos/example/amq/pulls/42/files?per_page=100')
    cat "$FIXTURE_FILES"
    ;;
  *)
    echo "Unexpected gh invocation: $*" >&2
    exit 1
    ;;
esac
GH
chmod +x "$scratch/bin/gh"

cat > "$scratch/runs.json" <<JSON
[{"workflow_runs":[
  {"id":10,"event":"push","head_branch":"main","head_sha":"${base_sha}","status":"completed","conclusion":"cancelled","html_url":"https://example.test/runs/10"},
  {"id":11,"event":"push","head_branch":"main","head_sha":"${base_sha}","status":"completed","conclusion":"success","html_url":"https://example.test/runs/11"}
]}]
JSON

cat > "$scratch/files-ok.json" <<'JSON'
[
  [
    {"filename":"CHANGELOG.md","status":"modified"},
    {"filename":".release-please-manifest.json","status":"modified"}
  ],
  [
    {"filename":".claude-plugin/plugin.json","status":"modified"},
    {"filename":"skills/amq-cli/SKILL.md","status":"modified"}
  ]
]
JSON

# Release review found that a successful workflow can omit a macOS job.
# A release behind main also missed two changes in v0.306.1.
for scenario in current skipped moved; do
  cli=success
  case "$scenario" in
    skipped) cli=skipped ;;
    moved)
      later="$scratch/later"
      git clone -b main --quiet "$origin" "$later"
      git -C "$later" -c user.name=Test -c user.email=test@example.com commit --quiet --allow-empty -m "feat: later change"
      git -C "$later" push --quiet origin HEAD:refs/heads/main
      ;;
  esac
  rc=0
  out="$(PATH="$scratch/bin:$PATH" FIXTURE_BASE="$base_sha" FIXTURE_HEAD="$head_sha" FIXTURE_CLI="$cli" \
    FIXTURE_CHANGED_FILES=4 FIXTURE_RUNS="$scratch/runs.json" FIXTURE_FILES="$scratch/files-ok.json" \
    bash "$work/scripts/check-release-pr.sh" 42 1.1.0 2>&1)" || rc=$?
  case "$scenario/$rc/$out" in
    "current/0/release-pr-check: PASS pr=#42 version=1.1.0 base=${base_sha} head=${head_sha} main_ci=https://example.test/runs/11 files=4") ;;
    skipped/1/*"53163447736"*"macos_cli"*"skipped"*) ;;
    moved/1/*"feat: later change"*"run scripts/release.sh 1.1.0 again"*) ;;
    *) echo "unexpected $scenario result ($rc): $out" >&2; exit 1 ;;
  esac
done

# Confirm read-only: base checkout did not acquire head_sha or dirty files.
if git -C "$work" cat-file -e "${head_sha}^{commit}" 2>/dev/null; then
  echo "expected base checkout git store to remain unmodified" >&2
  exit 1
fi

# Extra file must fail closed and direct to ordinary review.
cat > "$scratch/files-extra.json" <<'JSON'
[[{"filename":"CHANGELOG.md","status":"modified"},{"filename":"cmd/amq/main.go","status":"modified"}]]
JSON
if err="$(PATH="$scratch/bin:$PATH" FIXTURE_BASE="$base_sha" FIXTURE_HEAD="$head_sha" \
  FIXTURE_CHANGED_FILES=2 FIXTURE_RUNS="$scratch/runs.json" FIXTURE_FILES="$scratch/files-extra.json" \
  bash "$work/scripts/check-release-pr.sh" 42 1.1.0 2>&1)"; then
  echo "expected extra file to fail" >&2
  exit 1
fi
case "$err" in
  *"cmd/amq/main.go"*"ordinary exact-head review"*) ;;
  *) echo "unexpected extra-file error: $err" >&2; exit 1 ;;
esac

# Regression (PR #2377 review finding): when the caller checkout differs from
# the pinned base_sha, allowlist config and checker scripts must come from
# base_sha rather than the caller's working tree.
base_narrow_work="$scratch/work-narrow"
git clone -b main --quiet "$origin" "$base_narrow_work"
git -C "$base_narrow_work" config user.name "Test"
git -C "$base_narrow_work" config user.email "test@example.com"
cat > "$base_narrow_work/release-please-config.json" <<'JSON'
{
  "packages": {
    ".": {
      "extra-files": [
        {"type": "json", "path": ".claude-plugin/plugin.json", "jsonpath": "$.version"}
      ]
    }
  }
}
JSON
git -C "$base_narrow_work" commit -qam "narrow base allowlist"
narrow_base_sha="$(git -C "$base_narrow_work" rev-parse HEAD)"
git -C "$base_narrow_work" push --quiet origin HEAD:refs/heads/main

# Restore the broader config and tamper with the caller's local checker script
# in a newer local commit so only reading from pinned narrow_base_sha rejects it.
cp "$work/release-please-config.json" "$base_narrow_work/release-please-config.json"
printf '#!/usr/bin/env bash\nexit 0\n' > "$base_narrow_work/scripts/check-release-version.sh"
chmod +x "$base_narrow_work/scripts/check-release-version.sh"
git -C "$base_narrow_work" commit -qam "caller checkout differs from pinned base"

cat > "$scratch/runs-narrow.json" <<JSON
[{"workflow_runs":[
  {"id":12,"event":"push","head_branch":"main","head_sha":"${narrow_base_sha}","status":"completed","conclusion":"success","html_url":"https://example.test/runs/12"}
]}]
JSON

if err="$(PATH="$scratch/bin:$PATH" FIXTURE_BASE="$narrow_base_sha" FIXTURE_HEAD="$head_sha" \
  FIXTURE_CHANGED_FILES=4 FIXTURE_RUNS="$scratch/runs-narrow.json" FIXTURE_FILES="$scratch/files-ok.json" \
  bash "$base_narrow_work/scripts/check-release-pr.sh" 42 1.1.0 2>&1)"; then
  echo "expected pinned base_sha allowlist to reject file only allowlisted in caller checkout" >&2
  exit 1
fi
case "$err" in
  *"skills/amq-cli/SKILL.md"*"ordinary exact-head review"*) ;;
  *) echo "unexpected base-drift error: $err" >&2; exit 1 ;;
esac

# Also prove the checker script comes from pinned base_sha, not the caller checkout:
# with base_sha's real checker and a tampered no-op caller checker, a mismatched
# version request must still fail.
tampered_work="$scratch/work-tampered-checker"
git clone -b main --quiet "$origin" "$tampered_work"
git -C "$tampered_work" config user.name "Test"
git -C "$tampered_work" config user.email "test@example.com"
git -C "$tampered_work" checkout --quiet -B main "$base_sha"
printf '#!/usr/bin/env bash\nexit 0\n' > "$tampered_work/scripts/check-release-version.sh"
chmod +x "$tampered_work/scripts/check-release-version.sh"
git -C "$tampered_work" commit -qam "tampered caller checker"

if err="$(PATH="$scratch/bin:$PATH" FIXTURE_VERSION=1.2.0 FIXTURE_CHANGED_FILES=4 FIXTURE_BASE="$base_sha" FIXTURE_HEAD="$head_sha" \
  FIXTURE_RUNS="$scratch/runs.json" FIXTURE_FILES="$scratch/files-ok.json" \
  bash "$tampered_work/scripts/check-release-pr.sh" 42 1.2.0 2>&1)"; then
  echo "expected pinned base_sha checker to reject version mismatch despite tampered caller script" >&2
  exit 1
fi
case "$err" in
  *"release metadata version mismatch for 1.2.0"*) ;;
  *) echo "unexpected checker-drift error: $err" >&2; exit 1 ;;
esac

echo "check-release-pr test ok"
