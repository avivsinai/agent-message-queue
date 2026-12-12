#!/usr/bin/env bash
set -euo pipefail

fail() {
  echo "handoff-check: $*" >&2
  exit 1
}

base="$(git merge-base HEAD origin/main)" || fail "cannot find the merge base with origin/main"
packages=()

add_package() {
  local path="$1" dir package existing
  dir="${path%/*}"
  if [[ "$dir" == "$path" ]]; then
    package="."
  else
    package="./$dir"
  fi
  for existing in "${packages[@]}"; do
    [[ "$existing" == "$package" ]] && return
  done
  packages+=("$package")
}

while IFS= read -r -d '' path; do
  add_package "$path"
done < <(
  {
    git diff --name-only --diff-filter=ACMR -z "$base" -- '*.go'
    git ls-files --others --exclude-standard -z -- '*.go'
  } | sort -zu
)

if ((${#packages[@]})); then
  echo "handoff-check: changed packages: ${packages[*]}"
  for goos in linux windows darwin; do
    echo "handoff-check: GOOS=$goos go vet"
    GOOS="$goos" go vet "${packages[@]}"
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
    HOME="$scratch" USERPROFILE="$scratch" go test "${packages[@]}"
  )
else
  echo "handoff-check: no changed Go packages; skipping vet and tests"
fi

echo "handoff-check: make check"
make check

branch="$(git symbolic-ref --quiet --short HEAD)" || fail "detach HEAD is not a handoff branch; push a branch first"
remote="$(git config --get "branch.$branch.remote")" || fail "branch $branch has no upstream; run git push -u origin $branch"
merge_ref="$(git config --get "branch.$branch.merge")" || fail "branch $branch has no upstream merge ref; run git push -u origin $branch"
[[ "$merge_ref" == refs/heads/* ]] || fail "upstream $merge_ref is not a branch"

remote_line="$(git ls-remote --exit-code "$remote" "$merge_ref")" || fail "cannot read $merge_ref on $remote"
IFS=$'\t' read -r remote_head _ <<< "$remote_line"
local_head="$(git rev-parse HEAD)"
[[ "$local_head" == "$remote_head" ]] || fail "local HEAD $local_head differs from $remote/$merge_ref at $remote_head"

printf 'handoff-check: PASS %s %s/%s\n' "$local_head" "$remote" "${merge_ref#refs/heads/}"
