#!/usr/bin/env bash
set -euo pipefail

# Resolve only the immutable main merge event, then bind it to its merged PR.
outputs="${GITHUB_OUTPUT:?GITHUB_OUTPUT is required}"
./scripts/resolve-release-metadata.sh
tag="$(sed -n 's/^tag=//p' "$outputs")"
[[ -n "$tag" ]] || exit 0
sha="${GITHUB_SHA:?GITHUB_SHA is required}"
[[ "$(git rev-parse 'HEAD^{commit}')" == "$sha" ]]
pulls_url="repos/${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is required}/commits/${sha}/pulls?per_page=100"
deadline=$((SECONDS + 120))
while :; do
  pulls="$(gh api --paginate --slurp "$pulls_url")"
  # GitHub can briefly return empty pages before it links a merge to its PR.
  if ! jq -e 'type == "array" and all(.[]; . == [])' >/dev/null <<<"$pulls"; then
    break
  fi
  (( SECONDS + 10 <= deadline )) || break
  sleep 10
  (( SECONDS <= deadline )) || break
done
jq -e --arg sha "$sha" --arg title "chore(release): ${tag}" '
  if type == "array" and all(.[]; type == "array") then
    [.[][]] as $pulls |
    ($pulls | length) == 1 and
    ($pulls[0] | .merged_at != null and .base.ref == "main" and
      .title == $title and .merge_commit_sha == $sha and
      (.number | type == "number" and . > 0 and floor == .))
  else false end
' >/dev/null <<<"$pulls" || {
  echo "::error::Release tag requires exactly one matching merged main release PR."
  exit 1
}

# A concurrent merge can change the tree after the release PR passed CI.
# The squash commit then needs its own complete macOS run before tagging.
head="$(jq -er 'add[0].head.sha | select(test("^[0-9a-f]{40}$"))' <<<"$pulls")"
tested_tree="$(gh api "repos/${GITHUB_REPOSITORY}/git/commits/${head}" --jq '.tree.sha')"
if [[ "$tested_tree" != "$(git rev-parse "${sha}^{tree}")" ]]; then
  echo "The merge changed the release tree. Checking CI on $sha."
  python3 ./scripts/release_ci.py tag "$GITHUB_REPOSITORY" "$sha"
fi
