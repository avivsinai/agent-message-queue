#!/usr/bin/env bash
set -euo pipefail

fail() {
  echo "handoff-check: $*" >&2
  exit 1
}

listing="$(mktemp ./.amq-handoff-files.XXXXXX)"
trap 'rm -f "$listing"' EXIT

entry_head="$(git rev-parse HEAD)" || fail "cannot resolve HEAD"
git diff --quiet HEAD -- || fail "tracked changes differ from HEAD; commit and push the exact tree first"
base="$(git merge-base HEAD origin/main)" || fail "cannot find the merge base with origin/main"

# Newline-delimited package list: Bash 3.2 treats an empty array as unbound
# under set -u, so packages never live in an array. The inputs list remembers
# untracked or ignored Go sources in selected packages for final certification.
packages=""
inputs=""
add_package() {
  local package="$1"
  case "$packages
" in
    *"
$package
"*) return ;;
  esac
  packages="$packages
$package"
}

# Deleted and renamed-away paths select their directory only when Go files
# survive there. Each enumeration writes to the listing with its own status;
# a failed Git command cannot turn into a false empty package set.
git diff --name-only --diff-filter=ACMRD --no-renames -z "$base" -- '*.go' >"$listing" ||
  fail "git diff of changed Go files failed"
git ls-files --others --exclude-standard -z -- '*.go' >>"$listing" ||
  fail "git ls-files of untracked Go files failed"
while IFS= read -r -d '' path; do
  dir="${path%/*}"
  package="./$dir"
  if [[ "$dir" == "$path" ]]; then
    dir="."
    package="."
  fi
  compgen -G "$dir/*.go" >/dev/null || continue
  add_package "$package"
  package_inputs="$({
    git ls-files --others --exclude-standard -- "$dir/*.go"
    git ls-files --others --ignored --exclude-standard -- "$dir/*.go"
  })" || fail "git ls-files of Go inputs in $dir failed"
  if [[ -n "$package_inputs" ]]; then
    inputs="$inputs
$package_inputs"
  fi
done <"$listing"

if [[ -n "$packages" ]]; then
  echo "handoff-check: changed packages:$packages"
  for goos in linux windows darwin; do
    echo "handoff-check: GOOS=$goos go vet"
    while IFS= read -r package; do
      [[ -n "$package" ]] || continue
      GOOS="$goos" go vet "$package"
    done <<<"$packages"
  done

  echo "handoff-check: go test changed packages"
  (
    GOCACHE="$(go env GOCACHE)"
    GOMODCACHE="$(go env GOMODCACHE)"
    GOPATH="$(go env GOPATH)"
    GOENV="$(go env GOENV)"
    export GOCACHE GOMODCACHE GOPATH GOENV
    scratch="$(mktemp -d "$HOME/.amq-th.XXXXXX")"
    trap 'rm -rf "$scratch"' EXIT
    while IFS= read -r package; do
      [[ -n "$package" ]] || continue
      HOME="$scratch" USERPROFILE="$scratch" go test "$package"
    done <<<"$packages"
  )
else
  echo "handoff-check: no changed Go packages; skipping vet and tests"
fi

# A parallel test that itself mutates process-wide state (t.Setenv, the default
# logger, the process environment) races with sibling parallel tests. Run this
# cheap static check before the expensive vet/test/make phases. The file list
# reuses the same checked, NUL-delimited Git enumerations as the package scan;
# deleted files are skipped and paths are passed NUL-delimited on stdin, never
# split or glob-expanded. The analyzer binary is built into a scratch dir that
# is removed on every exit.
echo "handoff-check: parallel tests do not mutate process-wide state"
test_listing="$(mktemp ./.amq-handoff-tests.XXXXXX)"
analyzer_scratch="$(mktemp -d "$HOME/.amq-pc.XXXXXX")"
trap 'rm -f "$listing" "$test_listing" "$test_listing.filter"; rm -rf "$analyzer_scratch"' EXIT
{
  git diff --name-only --diff-filter=ACMR --no-renames -z "$base" -- '*_test.go' || fail "git diff of changed test files failed"
  git ls-files --others --exclude-standard -z -- '*_test.go' || fail "git ls-files of untracked test files failed"
} >"$test_listing"
test_inputs=""
while IFS= read -r -d '' path; do
  # Skip paths removed since the merge base; only existing files parse.
  [[ -f "$path" ]] || continue
  printf '%s\0' "$path"
  test_inputs=1
done <"$test_listing" >"$test_listing.filter"
if [[ -n "$test_inputs" ]]; then
  go build -o "$analyzer_scratch/check-parallel-global" ./scripts/check-parallel-global || fail "could not build the parallel-state analyzer"
  "$analyzer_scratch/check-parallel-global" -z <"$test_listing.filter" || fail "parallel tests mutate process-wide state (see lines above)"
fi

echo "handoff-check: make check"
make check

# Untracked Go files may demonstrate failures during vet, but they are not
# part of the pushed tree and must never contribute to a passing certification.
[[ -z "$inputs" ]] || fail "untracked or ignored Go inputs were present in changed packages; commit or remove them before PASS"
[[ "$(git rev-parse HEAD)" == "$entry_head" ]] || fail "HEAD changed during handoff-check"
git diff --quiet HEAD -- || fail "tracked worktree changed during handoff-check"

branch="$(git symbolic-ref --quiet --short HEAD)" || fail "detached HEAD is not a handoff branch; push a branch first"
remote="$(git config --get "branch.$branch.remote")" || fail "branch $branch has no upstream; run git push -u origin $branch"
merge_ref="$(git config --get "branch.$branch.merge")" || fail "branch $branch has no upstream merge ref; run git push -u origin $branch"
[[ "$merge_ref" == refs/heads/* ]] || fail "upstream $merge_ref is not a branch"

remote_line="$(git ls-remote --exit-code "$remote" "$merge_ref")" || fail "cannot read $merge_ref on $remote"
IFS=$'\t' read -r remote_head _ <<<"$remote_line"
local_head="$(git rev-parse HEAD)"
[[ "$local_head" == "$remote_head" ]] || fail "local HEAD $local_head differs from $remote/$merge_ref at $remote_head"

printf 'handoff-check: PASS %s %s/%s\n' "$local_head" "$remote" "${merge_ref#refs/heads/}"
