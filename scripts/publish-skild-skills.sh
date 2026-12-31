#!/usr/bin/env bash

set -euo pipefail

die() {
  echo "ERROR: $*" >&2
  exit 1
}

VERSION="${1:-}"
ALIAS_FROM_SKILL="${2:-}"
if [[ -n "${SKILD_SKILLS_DIR:-}" ]]; then
  SKILLS_DIR="$SKILD_SKILLS_DIR"
elif [[ -d "plugins/amq-cli/skills" ]]; then
  SKILLS_DIR="plugins/amq-cli/skills"
else
  SKILLS_DIR="skills"
fi
PUBLISHER="${SKILD_PUBLISHER:-avivsinai}"
REGISTRY_URL="${SKILD_REGISTRY_URL:-}"
AUTH_FILE="${SKILD_AUTH_FILE:-${HOME}/.skild/registry-auth.json}"
CURL_BIN="${CURL_BIN:-curl}"
NPX_BIN="${NPX_BIN:-npx}"

[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.]+)?$ ]] ||
  die "version '$VERSION' is not semver"
[[ "$PUBLISHER" =~ ^[a-z0-9][a-z0-9-]{1,31}$ ]] ||
  die "publisher '$PUBLISHER' is invalid"
if [[ -n "$ALIAS_FROM_SKILL" && ! "$ALIAS_FROM_SKILL" =~ ^[a-z0-9][a-z0-9-]{1,63}$ ]]; then
  die "alias source skill '$ALIAS_FROM_SKILL' is invalid"
fi
[[ -d "$SKILLS_DIR" ]] || die "skills directory '$SKILLS_DIR' does not exist"
command -v jq >/dev/null 2>&1 || die "jq is required"
command -v "$CURL_BIN" >/dev/null 2>&1 || die "$CURL_BIN is required"
command -v "$NPX_BIN" >/dev/null 2>&1 || die "$NPX_BIN is required"

TOKEN="${SKILD_TOKEN:-}"
if [[ -z "$TOKEN" || -z "$REGISTRY_URL" ]]; then
  [[ -r "$AUTH_FILE" ]] || die "Skild auth file '$AUTH_FILE' is not readable"
  if [[ -z "$TOKEN" ]]; then
    TOKEN="$(jq -er '.token | select(type == "string" and length > 0)' "$AUTH_FILE")" ||
      die "Skild auth file does not contain a token"
  fi
  if [[ -z "$REGISTRY_URL" ]]; then
    REGISTRY_URL="$(jq -er '.registryUrl | select(type == "string" and length > 0)' "$AUTH_FILE")" ||
      die "Skild auth file does not contain a registry URL"
  fi
fi
REGISTRY_URL="${REGISTRY_URL%/}"
[[ "$REGISTRY_URL" =~ ^https://[^/[:space:]]+(/[^[:space:]]*)?$ ]] ||
  die "Skild registry URL must use HTTPS"

# Command bodies never contain a temporary path. Local paths with an
# apostrophe or backslash cannot turn into shell source on a later failure.
TEMP_RESPONSE_FILE=""
TEMP_HEADERS_FILE=""
TEMP_OUTPUT_FILE=""
TEMP_ERROR_FILE=""
cleanup_publication() {
    [[ -z $TEMP_RESPONSE_FILE ]] || rm -f -- "$TEMP_RESPONSE_FILE"
    [[ -z $TEMP_HEADERS_FILE ]] || rm -f -- "$TEMP_HEADERS_FILE"
    [[ -z $TEMP_OUTPUT_FILE ]] || rm -f -- "$TEMP_OUTPUT_FILE"
    [[ -z $TEMP_ERROR_FILE ]] || rm -f -- "$TEMP_ERROR_FILE"
}
trap cleanup_publication EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
HTTP_STATUS=""
HTTP_BODY=""
HTTP_CACHE_HEADERS=""
request_json() {
  local method="$1"
  local url="$2"
  local body="${3:-}"
  local max_time="${4:-15}"
  local response_file
  local headers_file
  local status
  local -a args

  response_file="$(mktemp "${TMPDIR:-/tmp}/amq-skild-response.XXXXXX")"
  headers_file="$(mktemp "${TMPDIR:-/tmp}/amq-skild-headers.XXXXXX")"
  TEMP_RESPONSE_FILE=$response_file
  TEMP_HEADERS_FILE=$headers_file
  args=(
    --silent
    --show-error
    --max-time "$max_time"
    --request "$method"
    --header "accept: application/json"
    --header "authorization: Bearer $TOKEN"
    --output "$response_file"
    --dump-header "$headers_file"
    --write-out '%{http_code}'
  )
  if [[ "$method" == "GET" && "$url" == *"/versions/"* ]]; then
    args+=(--header "cache-control: no-cache" --header "pragma: no-cache")
  fi
  if [[ -n "$body" ]]; then
    args+=(--header "content-type: application/json" --data "$body")
  fi

  if ! status="$($CURL_BIN "${args[@]}" "$url")"; then
    rm -f "$response_file" "$headers_file"
    TEMP_RESPONSE_FILE=""
    TEMP_HEADERS_FILE=""
    die "Skild registry request failed"
  fi
  [[ "$status" =~ ^[0-9]{3}$ ]] || {
    rm -f "$response_file" "$headers_file"
    TEMP_RESPONSE_FILE=""
    TEMP_HEADERS_FILE=""
    die "Skild registry returned a malformed HTTP status"
  }
  HTTP_STATUS="$status"
  HTTP_BODY="$(<"$response_file")"
  HTTP_CACHE_HEADERS=""
  while IFS= read -r header; do
    header="${header%$'\r'}"
    case "$header" in
      [Aa][Gg][Ee]:*|[Cc][Aa][Cc][Hh][Ee]-[Cc][Oo][Nn][Tt][Rr][Oo][Ll]:*|[Cc][Ff]-[Cc][Aa][Cc][Hh][Ee]-[Ss][Tt][Aa][Tt][Uu][Ss]:*|[Xx]-[Cc][Aa][Cc][Hh][Ee]:*|[Dd][Aa][Tt][Ee]:*)
        HTTP_CACHE_HEADERS+="${HTTP_CACHE_HEADERS:+$'\n'}$header"
        ;;
    esac
  done < "$headers_file"
  rm -f "$response_file" "$headers_file"
  TEMP_RESPONSE_FILE=""
  TEMP_HEADERS_FILE=""
}

valid_error_response() {
  local expected="$1"
  jq -e --arg expected "$expected" '
    type == "object" and
    keys == ["error", "ok"] and
    .ok == false and
    .error == $expected
  ' >/dev/null 2>&1 <<<"$HTTP_BODY"
}

VERIFY_RETRY_INTERVAL_SECONDS=5
VERIFY_RETRY_LIMIT_SECONDS=120

verify_version() {
  local skill="$1"
  local canonical="@$PUBLISHER/$skill"
  local started_at
  local elapsed
  local remaining
  local request_timeout
  local retry_delay
  local cache_headers_printed=false

  started_at="$(date +%s)"
  while true; do
    elapsed="$(( $(date +%s) - started_at ))"
    remaining="$(( VERIFY_RETRY_LIMIT_SECONDS - elapsed ))"
    if (( remaining <= 0 )); then
      die "canonical version verification failed for $canonical@$VERSION (HTTP 404); waited ${elapsed}s"
    fi
    request_timeout=15
    if (( remaining < request_timeout )); then
      request_timeout="$remaining"
    fi
    request_json GET "$REGISTRY_URL/skills/$PUBLISHER/$skill/versions/$VERSION" "" "$request_timeout"
    elapsed="$(( $(date +%s) - started_at ))"
    if [[ "$HTTP_STATUS" == "200" ]]; then
      if (( elapsed >= VERIFY_RETRY_LIMIT_SECONDS )); then
        die "canonical version verification timed out for $canonical@$VERSION; late HTTP 200 arrived after ${elapsed}s"
      fi
      break
    fi
    if [[ "$cache_headers_printed" == false && -n "$HTTP_CACHE_HEADERS" ]]; then
      printf 'Canonical version verification HTTP %s cache headers:\n%s\n' \
        "$HTTP_STATUS" "$HTTP_CACHE_HEADERS" >&2
      cache_headers_printed=true
    fi
    [[ "$HTTP_STATUS" == "404" ]] ||
      die "canonical version verification failed for $canonical@$VERSION (HTTP $HTTP_STATUS)"
    remaining="$(( VERIFY_RETRY_LIMIT_SECONDS - elapsed ))"
    if (( remaining <= 0 )); then
      die "canonical version verification failed for $canonical@$VERSION (HTTP 404); waited ${elapsed}s"
    fi
    retry_delay="$VERIFY_RETRY_INTERVAL_SECONDS"
    if (( remaining < retry_delay )); then
      retry_delay="$remaining"
    fi
    echo "Canonical version $canonical@$VERSION is not visible yet; retrying in ${retry_delay}s" >&2
    sleep "$retry_delay"
  done
  jq -e --arg canonical "$canonical" --arg version "$VERSION" '
    type == "object" and
    .ok == true and
    .name == $canonical and
    .version == $version and
    (.integrity | type == "string" and length > 0) and
    (.tarballUrl | type == "string" and length > 0)
  ' >/dev/null 2>&1 <<<"$HTTP_BODY" ||
    die "canonical version verification returned malformed or mismatched data for $canonical@$VERSION"
}

alias_success_response() {
  local canonical="$1"
  local alias="$2"
  jq -e --arg canonical "$canonical" --arg alias "$alias" '
    type == "object" and
    .ok == true and
    .name == $canonical and
    .alias == $alias
  ' >/dev/null 2>&1 <<<"$HTTP_BODY"
}

alias_clear_success_response() {
  local canonical="$1"
  jq -e --arg canonical "$canonical" '
    type == "object" and
    .ok == true and
    .name == $canonical and
    .alias == null
  ' >/dev/null 2>&1 <<<"$HTTP_BODY"
}

post_alias() {
  local skill="$1"
  local alias="$2"
  local payload

  if [[ -n "$alias" ]]; then
    payload="$(jq -cn --arg alias "$alias" '{alias: $alias}')"
  else
    payload='{"alias":null}'
  fi
  request_json POST "$REGISTRY_URL/publisher/skills/$PUBLISHER/$skill/alias" "$payload"
}

verify_alias() {
  local skill="$1"
  local canonical="@$PUBLISHER/$skill"

  request_json GET "$REGISTRY_URL/resolve?alias=$skill"
  [[ "$HTTP_STATUS" == "200" ]] ||
    die "alias verification failed for $skill (HTTP $HTTP_STATUS)"
  jq -e --arg alias "$skill" --arg canonical "$canonical" '
    type == "object" and
    .ok == true and
    .alias == $alias and
    .type == "registry" and
    .spec == $canonical
  ' >/dev/null 2>&1 <<<"$HTTP_BODY" ||
    die "alias '$skill' does not resolve exactly to $canonical"
}

verify_target_alias_empty() {
  local skill="$1"
  local canonical="@$PUBLISHER/$skill"

  request_json GET "$REGISTRY_URL/skills/$PUBLISHER/$skill"
  [[ "$HTTP_STATUS" == "200" ]] ||
    die "cannot verify target alias state for $canonical (HTTP $HTTP_STATUS)"
  jq -e --arg canonical "$canonical" '
    type == "object" and
    .ok == true and
    (.skill | type == "object") and
    .skill.name == $canonical and
    .skill.alias == null
  ' >/dev/null 2>&1 <<<"$HTTP_BODY" ||
    die "target $canonical already owns a different alias; refusing migration"
}

rollback_alias() {
  local old_skill="$1"
  local alias="$2"
  local old_canonical="@$PUBLISHER/$old_skill"

  if post_alias "$old_skill" "$alias" &&
      [[ "$HTTP_STATUS" == "200" ]] &&
      alias_success_response "$old_canonical" "$alias"; then
    echo "Restored alias '$alias' to $old_canonical after target assignment failed" >&2
  else
    echo "WARNING: failed to restore alias '$alias' to $old_canonical" >&2
  fi
}

reconcile_alias() {
  local skill="$1"
  local canonical="@$PUBLISHER/$skill"
  local old_canonical
  local failed_status

  post_alias "$skill" "$skill"
  if [[ "$HTTP_STATUS" == "200" ]]; then
    alias_success_response "$canonical" "$skill" ||
      die "alias assignment returned malformed or mismatched data for $canonical"
    verify_alias "$skill"
    echo "Alias '$skill' resolves to $canonical"
    return
  fi

  if [[ "$HTTP_STATUS" != "409" ]] || ! valid_error_response "Alias already in use."; then
    die "alias assignment failed for $canonical (HTTP $HTTP_STATUS)"
  fi
  [[ -n "$ALIAS_FROM_SKILL" ]] ||
    die "alias '$skill' is already in use; no explicit migration source was supplied"
  [[ "$ALIAS_FROM_SKILL" != "$skill" ]] ||
    die "alias migration source and target are both '$skill'"

  old_canonical="@$PUBLISHER/$ALIAS_FROM_SKILL"
  request_json GET "$REGISTRY_URL/resolve?alias=$skill"
  [[ "$HTTP_STATUS" == "200" ]] ||
    die "cannot verify migration source for alias '$skill' (HTTP $HTTP_STATUS)"
  jq -e --arg alias "$skill" --arg canonical "$old_canonical" '
    type == "object" and
    .ok == true and
    .alias == $alias and
    .type == "registry" and
    .spec == $canonical
  ' >/dev/null 2>&1 <<<"$HTTP_BODY" ||
    die "alias '$skill' does not resolve exactly to the approved migration source $old_canonical"

  verify_target_alias_empty "$skill"

  post_alias "$ALIAS_FROM_SKILL" ""
  if [[ "$HTTP_STATUS" != "200" ]] || ! alias_clear_success_response "$old_canonical"; then
    die "failed to clear alias '$skill' from $old_canonical (HTTP $HTTP_STATUS)"
  fi

  post_alias "$skill" "$skill"
  if [[ "$HTTP_STATUS" != "200" ]] || ! alias_success_response "$canonical" "$skill"; then
    failed_status="$HTTP_STATUS"
    rollback_alias "$ALIAS_FROM_SKILL" "$skill"
    die "failed to assign migrated alias '$skill' to $canonical (HTTP $failed_status)"
  fi

  verify_alias "$skill"
  echo "Migrated alias '$skill' from $old_canonical to $canonical"
}

published=0
for dir in "$SKILLS_DIR"/*/; do
  [[ -f "$dir/SKILL.md" ]] || continue
  skill="$(basename "$dir")"
  [[ "$skill" =~ ^[a-z0-9][a-z0-9-]{2,63}$ ]] ||
    die "skill '$skill' cannot be used as a Skild alias"
  canonical="@$PUBLISHER/$skill"
  output_file="$(mktemp "${TMPDIR:-/tmp}/amq-skild-publish.XXXXXX")"
  error_file="$(mktemp "${TMPDIR:-/tmp}/amq-skild-publish-error.XXXXXX")"
  TEMP_OUTPUT_FILE=$output_file
  TEMP_ERROR_FILE=$error_file

  echo "Publishing $canonical@$VERSION to $REGISTRY_URL"
  if "$NPX_BIN" skild publish --json --registry "$REGISTRY_URL" --dir "$dir" --name "$canonical" --skill-version "$VERSION" >"$output_file" 2>"$error_file"; then
    sed -n '1,80p' "$error_file"
    sed -n '1,80p' "$output_file"
    jq -s -e --arg canonical "$canonical" --arg version "$VERSION" '
      length == 1 and
      (.[0] | type == "object" and
        .ok == true and
        .name == $canonical and
        .version == $version and
        (.integrity | type == "string" and length > 0))
    ' >/dev/null 2>&1 <"$output_file" || {
      echo "ERROR: publish did not report a stored version for $canonical@$VERSION" >&2
      exit 1
    }
    echo "Published $canonical@$VERSION"
  elif grep -Fqx '{"ok":false,"error":"Version already exists."}' "$error_file"; then
    echo "$canonical@$VERSION already exists"
  else
    echo "Publish failed for $canonical@$VERSION" >&2
    sed -n '1,80p' "$error_file" >&2
    sed -n '1,80p' "$output_file" >&2
    exit 1
  fi
  rm -f "$output_file" "$error_file"


  verify_version "$skill"
  reconcile_alias "$skill"
  published=$((published + 1))
done

[[ "$published" -gt 0 ]] || die "no publishable skills found in '$SKILLS_DIR'"
echo "Published and verified $published Skild skill(s)"
