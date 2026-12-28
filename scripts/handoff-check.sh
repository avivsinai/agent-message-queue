#!/usr/bin/env bash
set -euo pipefail

fail() {
  echo "handoff-check: $*" >&2
  exit 1
}

listing="$(mktemp ./.amq-handoff-files.XXXXXX)"
analyzer_scratch=""
trap 'rm -f "$listing"; [[ -z "$analyzer_scratch" ]] || rm -rf "$analyzer_scratch"' EXIT

entry_head="$(git rev-parse HEAD)" || fail "cannot resolve HEAD"
git diff --quiet HEAD -- || fail "tracked changes differ from HEAD; commit and push the exact tree first"
base="$(git merge-base HEAD origin/main)" || fail "cannot find the merge base with origin/main"

git diff --name-only --diff-filter=ACM --no-renames -z "$base" HEAD -- '*.sh' '*.bash' >"$listing" ||
  fail "git diff of changed shell scripts failed"
if [[ -s "$listing" ]]; then
  python3 "$(dirname "$0")/check_handoff_shell.py" <"$listing" ||
    fail "unsafe shell commands (see lines above)"
fi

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

# go_package runs one go subcommand on a package from the module that owns it.
# The root module does not reach a package of a nested module.
go_package() {
  local verb="$1" package="$2" module="$2"
  while [[ "$module" != "." && ! -f "$module/go.mod" ]]; do
    module="${module%/*}"
  done
  if [[ "$module" == "." ]]; then
    go "$verb" "$package"
  else
    go -C "$module" "$verb" ".${package#"$module"}"
  fi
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

# A parallel test that itself mutates process-wide state (t.Setenv, the default
# logger, the process environment) races with sibling parallel tests. Run this
# cheap static check before the expensive vet/test/make phases. The file list is
# filtered once from the checked, NUL-delimited $listing above; deleted files
# are skipped and paths are passed NUL-delimited on stdin, never split or
# glob-expanded. The analyzer binary lives in a scratch dir removed on exit.
echo "handoff-check: parallel tests do not mutate process-wide state"
test_inputs=""
analyzer_listing="$(mktemp ./.amq-handoff-tests.XXXXXX)"
trap 'rm -f "$listing" "$analyzer_listing"; [[ -z "$analyzer_scratch" ]] || rm -rf "$analyzer_scratch"' EXIT
while IFS= read -r -d '' path; do
  case "$path" in
    *_test.go) ;; # only test files
    *) continue ;;
  esac
  [[ -f "$path" ]] || continue # skip files deleted since the merge base
  printf '%s\0' "$path"
  test_inputs=1
done <"$listing" >"$analyzer_listing"
if [[ -n "$test_inputs" ]]; then
  analyzer_scratch="$(mktemp -d "$HOME/.amq-pc.XXXXXX")"
  go build -o "$analyzer_scratch/check-parallel-global" ./scripts/check-parallel-global || fail "could not build the parallel-state analyzer"
  "$analyzer_scratch/check-parallel-global" -z <"$analyzer_listing" || fail "parallel tests mutate process-wide state (see lines above)"
fi

if [[ -n "$packages" ]]; then
  echo "handoff-check: changed packages:$packages"
  for goos in linux windows darwin; do
    echo "handoff-check: GOOS=$goos go vet"
    while IFS= read -r package; do
      [[ -n "$package" ]] || continue
      GOOS="$goos" go_package vet "$package"
    done <<<"$packages"
  done

  echo "handoff-check: go test changed packages"
  (
    GOCACHE="$(go env GOCACHE)"
    GOMODCACHE="$(go env GOMODCACHE)"
    GOPATH="$(go env GOPATH)"
    GOENV="$(go env GOENV)"
    export GOCACHE GOMODCACHE GOPATH GOENV
    . "$(dirname "$0")/test-scratch-home.sh"
    scratch="$(mktemp -d "$HOME/.amq-th.XXXXXX")"
    unset CLAUDE_CONFIG_DIR CODEX_HOME
    while IFS= read -r package; do
      [[ -n "$package" ]] || continue
      HOME="$scratch" USERPROFILE="$scratch" go_package test "$package"
    done <<<"$packages"
  )
else
  echo "handoff-check: no changed Go packages; skipping vet and tests"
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
