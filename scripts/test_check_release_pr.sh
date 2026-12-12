#!/usr/bin/env bash
set -euo pipefail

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
cp "$ROOT/scripts/release_changelog_section.py" "$work/scripts/release_changelog_section.py"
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
    printf '{"number":42,"state":"open","draft":false,"title":"chore(release): v1.1.0","changed_files":%s,"base":{"ref":"main","sha":"%s"},"head":{"sha":"%s"}}\n' "$FIXTURE_CHANGED_FILES" "$FIXTURE_BASE" "$FIXTURE_HEAD"
    ;;
  "api --paginate --slurp repos/example/amq/actions/workflows/ci.yml/runs?event=push&branch=main&head_sha=${FIXTURE_BASE}&per_page=100")
    cat "$FIXTURE_RUNS"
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

out="$(PATH="$scratch/bin:$PATH" FIXTURE_BASE="$base_sha" FIXTURE_HEAD="$head_sha" \
  FIXTURE_CHANGED_FILES=4 FIXTURE_RUNS="$scratch/runs.json" FIXTURE_FILES="$scratch/files-ok.json" \
  bash "$work/scripts/check-release-pr.sh" 42 1.1.0)"
case "$out" in
  "release-pr-check: PASS pr=#42 version=1.1.0 base=${base_sha} head=${head_sha} main_ci=https://example.test/runs/11 files=4") ;;
  *) echo "unexpected PASS output: $out" >&2; exit 1 ;;
esac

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

echo "check-release-pr test ok"
