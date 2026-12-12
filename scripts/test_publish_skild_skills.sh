#!/usr/bin/env bash

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$REPO_ROOT/scripts/publish-skild-skills.sh"

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

run_case() {
  local name="$1"
  local scenario="$2"
  local publish_mode="$3"
  local expect="$4"
  local alias_from="${5:-}"
  local expected_curl_calls="${6:-}"
  local case_dir="$TEST_ROOT/$name"
  local status=0

  mkdir -p "$case_dir/bin" "$case_dir/home/.skild" "$case_dir/skills/amq-spec"
  printf '%s\n' '---' 'name: amq-spec' 'description: test' '---' >"$case_dir/skills/amq-spec/SKILL.md"
  printf '%s\n' '{"registryUrl":"https://registry.test","token":"test-secret"}' >"$case_dir/home/.skild/registry-auth.json"
  cp "$FAKE_NPX" "$case_dir/bin/npx"
  cp "$FAKE_CURL" "$case_dir/bin/curl"
  chmod +x "$case_dir/bin/npx" "$case_dir/bin/curl"

  # Advance fake time through request durations and sleeps, never real delays.
  if [[ "$scenario" == delayed-visibility || "$scenario" == not-found || "$scenario" == late-success ]]; then
    cp "$FAKE_DATE" "$case_dir/bin/date"
    cp "$FAKE_SLEEP" "$case_dir/bin/sleep"
    chmod +x "$case_dir/bin/date" "$case_dir/bin/sleep"
  fi
  if [[ "$name" == late_success_after_deadline ]]; then
    mkdir -p "$case_dir/state"
    printf '1' >"$case_dir/state/elapsed"
  fi
  if env \
    HOME="$case_dir/home" \
    PATH="$case_dir/bin:$PATH" \
    SKILD_SKILLS_DIR="$case_dir/skills" \
    FAKE_SCENARIO="$scenario" \
    FAKE_PUBLISH_MODE="$publish_mode" \
    FAKE_STATE_DIR="$case_dir/state" \
    FAKE_CASE="$name" \
    /bin/bash "$SCRIPT" 0.57.0 "$alias_from" >"$case_dir/stdout" 2>"$case_dir/stderr"; then
    status=0
  else
    status=$?
  fi

  if [[ "$expect" == success && "$status" -ne 0 ]]; then
    sed -n '1,160p' "$case_dir/stderr" >&2
    fail "$name returned $status, expected success"
  fi
  if [[ "$expect" == failure && "$status" -eq 0 ]]; then
    fail "$name succeeded, expected failure"
  fi
  if grep -Fq 'test-secret' "$case_dir/stdout" "$case_dir/stderr"; then
    fail "$name leaked the auth token"
  fi
  if grep -Fq -- '--alias' "$case_dir/state/npx.log"; then
    fail "$name passed an alias to skild publish"
  fi
  [[ "$(wc -l <"$case_dir/state/npx.log" | tr -d ' ')" == "1" ]] ||
    fail "$name did not call skild publish exactly once"
  if [[ -n "$expected_curl_calls" ]]; then
    curl_calls=0
    [[ ! -f "$case_dir/state/curl.log" ]] || curl_calls="$(wc -l <"$case_dir/state/curl.log" | tr -d ' ')"
    [[ "$curl_calls" == "$expected_curl_calls" ]] ||
      fail "$name made an unexpected number of registry calls"
  fi
}

TEST_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/amq-skild-test.XXXXXX")"
trap 'rm -rf "$TEST_ROOT"' EXIT
FAKE_NPX="$TEST_ROOT/fake-npx"
FAKE_CURL="$TEST_ROOT/fake-curl"
FAKE_DATE="$TEST_ROOT/fake-date"
FAKE_SLEEP="$TEST_ROOT/fake-sleep"

cat >"$FAKE_NPX" <<'FAKE'
#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$FAKE_STATE_DIR"
printf '%q ' "$@" >>"$FAKE_STATE_DIR/npx.log"
printf '\n' >>"$FAKE_STATE_DIR/npx.log"
case "$FAKE_PUBLISH_MODE" in
  fresh)
    echo '- Publishing @avivsinai/amq-spec@0.57.0...' >&2
    echo '{"ok":true,"name":"@avivsinai/amq-spec","version":"0.57.0","integrity":"sha256:test"}'
    ;;
  unconfirmed)
    echo '{"ok":true,"status":"pending"}'
    ;;
  multiple)
    echo '{"ok":true,"status":"pending"}'
    echo '{"ok":true,"name":"@avivsinai/amq-spec","version":"0.57.0","integrity":"sha256:test"}'
    ;;
  exists)
    echo "Publish failed (409)" >&2
    echo '{"ok":false,"error":"Version already exists."}' >&2
    exit 1
    ;;
  *) echo "unexpected publish failure" >&2; exit 1 ;;
esac
FAKE

cat >"$FAKE_DATE" <<'FAKE'
#!/usr/bin/env bash
set -euo pipefail
if [[ ! -r "$FAKE_STATE_DIR/elapsed" ]]; then
  printf '0' >"$FAKE_STATE_DIR/elapsed"
fi
printf '%s' "$(<"$FAKE_STATE_DIR/elapsed")"
FAKE

cat >"$FAKE_SLEEP" <<'FAKE'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$1" >>"$FAKE_STATE_DIR/sleep.log"
elapsed="$(<"$FAKE_STATE_DIR/elapsed")"
printf '%s' "$((elapsed + $1))" >"$FAKE_STATE_DIR/elapsed"
FAKE

cat >"$FAKE_CURL" <<'FAKE'
#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$FAKE_STATE_DIR"
method=GET
output=""
headers_output=""
data=""
url=""
headers=()
max_time=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --request) method="$2"; shift 2 ;;
    --output) output="$2"; shift 2 ;;
    --dump-header) headers_output="$2"; shift 2 ;;
    --data) data="$2"; shift 2 ;;
    --header) headers+=("$2"); shift 2 ;;
    --max-time) max_time="$2"; shift 2 ;;
    --write-out) shift 2 ;;
    --silent|--show-error) shift ;;
    *) url="$1"; shift ;;
  esac
done
printf '%s\t%s\t%s\n' "$method" "$url" "$data" >>"$FAKE_STATE_DIR/curl.log"
printf '%s\t%s\t%s\n' "$method" "$url" "${headers[*]}" >>"$FAKE_STATE_DIR/headers.log"
printf '%s\n' "$max_time" >>"$FAKE_STATE_DIR/timeouts.log"
count="$(wc -l <"$FAKE_STATE_DIR/curl.log" | tr -d ' ')"
request_duration=0
case "$FAKE_SCENARIO" in
  delayed-visibility) request_duration=5 ;;
  late-success)
    if [[ "$FAKE_CASE" == late_success_at_deadline ]]; then
      if [[ "$count" == "6" ]]; then
        request_duration=11
      elif [[ "$count" == "7" ]]; then
        request_duration=4
      else
        request_duration=15
      fi
    else
      request_duration=15
    fi
    ;;
esac
if (( request_duration > max_time )); then
  request_duration="$max_time"
fi
elapsed=0
if [[ -r "$FAKE_STATE_DIR/elapsed" ]]; then
  elapsed="$(<"$FAKE_STATE_DIR/elapsed")"
fi
printf '%s' "$((elapsed + request_duration))" >"$FAKE_STATE_DIR/elapsed"
status=200
body='{}'

case "$FAKE_SCENARIO:$count" in
  fresh:1|exists:1|wrong-alias:1|wrong-conflict:1|target-alias:1|malformed:1|migration:1|rollback:1|delayed-visibility:3|late-success:7)
    body='{"ok":true,"name":"@avivsinai/amq-spec","version":"0.57.0","integrity":"sha256","tarballUrl":"/tarball"}'
    ;;
  network:1)
    exit 7
    ;;
  forbidden:1)
    status=403
    body='{"ok":false,"error":"Forbidden."}'
    ;;
  not-found:*|delayed-visibility:1|delayed-visibility:2|late-success:1|late-success:2|late-success:3|late-success:4|late-success:5|late-success:6)
    status=404
    body='{"ok":false,"error":"Skill not found."}'
    printf '%s\r\n' 'age: 120' 'cf-cache-status: HIT' >"$headers_output"
    ;;
  fresh:2|exists:2|delayed-visibility:4)
    body='{"ok":true,"name":"@avivsinai/amq-spec","alias":"amq-spec"}'
    ;;
  fresh:3|exists:3|migration:7|delayed-visibility:5)
    body='{"ok":true,"alias":"amq-spec","type":"registry","spec":"@avivsinai/amq-spec"}'
    ;;
  wrong-alias:2|target-alias:2|migration:2|rollback:2)
    status=409
    body='{"ok":false,"error":"Alias already in use."}'
    ;;
  wrong-conflict:2)
    status=409
    body='{"ok":false,"error":"Different conflict."}'
    ;;
  malformed:2)
    body='{"ok":true,"name":42,"alias":"amq-spec"}'
    ;;
  target-alias:3|migration:3|rollback:3)
    body='{"ok":true,"alias":"amq-spec","type":"registry","spec":"@avivsinai/spec"}'
    ;;
  migration:4|rollback:4)
    body='{"ok":true,"skill":{"name":"@avivsinai/amq-spec","alias":null}}'
    ;;
  target-alias:4)
    body='{"ok":true,"skill":{"name":"@avivsinai/amq-spec","alias":"other-alias"}}'
    ;;
  migration:5|rollback:5)
    body='{"ok":true,"name":"@avivsinai/spec","alias":null}'
    ;;
  migration:6)
    body='{"ok":true,"name":"@avivsinai/amq-spec","alias":"amq-spec"}'
    ;;
  rollback:6)
    status=500
    body='{"ok":false,"error":"temporary failure"}'
    ;;
  rollback:7)
    body='{"ok":true,"name":"@avivsinai/spec","alias":"amq-spec"}'
    ;;
  *)
    status=500
    body='{"ok":false,"error":"unexpected request"}'
    ;;
esac

printf '%s' "$body" >"$output"
printf '%s' "$status"
FAKE

run_case fresh fresh fresh success "" 3
# The unscoped v0.250.0 publish failed when the registry omitted its publisher handle.
grep -Fq -- '--name @avivsinai/amq-spec ' "$TEST_ROOT/fresh/state/npx.log" ||
  fail "publish did not specify the canonical skill name"
grep -Fq -- '--registry https://registry.test ' "$TEST_ROOT/fresh/state/npx.log" ||
  fail "publish did not use the verification registry base"
grep -Fq 'Publishing @avivsinai/amq-spec@0.57.0 to https://registry.test' "$TEST_ROOT/fresh/stdout" ||
  fail "publish did not print its registry base"
run_case version_exists exists exists success "" 3
# Live run 48819715366 hid the registry body and verified an unconfirmed publish.
run_case unconfirmed_publish delayed-visibility unconfirmed failure "" 0
grep -Fq '{"ok":true,"status":"pending"}' "$TEST_ROOT/unconfirmed_publish/stdout" ||
  fail "unconfirmed publish hid the registry response"
grep -Fq 'publish did not report a stored version' "$TEST_ROOT/unconfirmed_publish/stderr" ||
  fail "unconfirmed publish did not fail before verification"
run_case multiple_responses delayed-visibility multiple failure "" 0
grep -Fq 'publish did not report a stored version' "$TEST_ROOT/multiple_responses/stderr" ||
  fail "multiple publish responses did not fail before verification"
run_case wrong_alias_409 wrong-alias exists failure "" 2
run_case wrong_conflict_409 wrong-conflict exists failure spec 2
run_case target_has_other_alias target-alias exists failure spec 4
run_case malformed malformed fresh failure "" 2
run_case network network fresh failure "" 1
run_case forbidden forbidden fresh failure "" 1
run_case migration migration exists success spec 7
run_case rollback rollback exists failure spec 7
# Registry read-after-write lag must not abort the first release attempt.
run_case delayed_visibility delayed-visibility fresh success "" 5
# PR #2260 review: a GET and the following sleep must fit the wall deadline.
run_case late_success_at_deadline late-success fresh failure "" 7
grep -Fq 'late HTTP 200 arrived after 120s' "$TEST_ROOT/late_success_at_deadline/stderr" ||
  fail "a version response at the deadline was accepted"
[[ "$(tail -1 "$TEST_ROOT/late_success_at_deadline/state/timeouts.log")" == "4" ]] ||
  fail "the last GET was not bounded to the remaining deadline"
[[ "$(tail -1 "$TEST_ROOT/late_success_at_deadline/state/sleep.log")" == "5" ]] ||
  fail "the deadline scenario used an unexpected retry interval"
run_case late_success_after_deadline late-success fresh failure "" 6
grep -Fq '(HTTP 404); waited 120s' "$TEST_ROOT/late_success_after_deadline/stderr" ||
  fail "a new GET started after the verification deadline"
[[ "$(wc -l <"$TEST_ROOT/late_success_after_deadline/state/curl.log" | tr -d ' ')" == "6" ]] ||
  fail "the all-404 scenario started an extra GET after the deadline"
run_case not_found not-found fresh failure "" 24
[[ "$(wc -l <"$TEST_ROOT/delayed_visibility/state/sleep.log" | tr -d ' ')" == "2" ]] ||
  fail "delayed version did not wait twice"
grep -Fxq '5' "$TEST_ROOT/delayed_visibility/state/sleep.log" ||
  fail "version verification used the wrong retry interval"
grep -Fq 'canonical version verification failed for @avivsinai/amq-spec@0.57.0 (HTTP 404); waited 120s' \
  "$TEST_ROOT/not_found/stderr" || fail "version timeout omitted its elapsed wait"

assert_curl_line() {
  local case_name="$1"
  local line_number="$2"
  local expected="$3"
  local actual

  actual="$(sed -n "${line_number}p" "$TEST_ROOT/$case_name/state/curl.log")"
  [[ "$actual" == "$expected" ]] ||
    fail "$case_name registry call $line_number was '$actual', want '$expected'"
}

assert_curl_line fresh 1 $'GET\thttps://registry.test/skills/avivsinai/amq-spec/versions/0.57.0\t'
[[ "$(sed -n '1p' "$TEST_ROOT/fresh/state/headers.log")" == $'GET\thttps://registry.test/skills/avivsinai/amq-spec/versions/0.57.0\taccept: application/json authorization: Bearer test-secret cache-control: no-cache pragma: no-cache' ]] ||
  fail "verification did not request fresh registry data"
[[ "$(sed -n '2p' "$TEST_ROOT/fresh/state/headers.log")" != *'cache-control: no-cache'* ]] ||
  fail "alias mutation received verification-only cache headers"
[[ "$(sed -n '1p' "$TEST_ROOT/not_found/state/headers.log")" == *'authorization: Bearer test-secret'* ]] ||
  fail "fake curl did not exercise authenticated verification"
grep -Fq 'age: 120' "$TEST_ROOT/not_found/stderr" ||
  fail "missing age response header diagnostic"
grep -Fq 'cf-cache-status: HIT' "$TEST_ROOT/not_found/stderr" ||
  fail "missing CDN cache response header diagnostic"
[[ "$(grep -Fc 'cache headers:' "$TEST_ROOT/not_found/stderr")" == "1" ]] ||
  fail "cache headers must be printed once per failed skill verification"
! grep -Fqi 'authorization' "$TEST_ROOT/not_found/stderr" ||
  fail "cache diagnostics leaked the authorization header"
! grep -Fq 'retrying in' "$TEST_ROOT/forbidden/stderr" ||
  fail "non-404 verification retried"
assert_curl_line fresh 2 $'POST\thttps://registry.test/publisher/skills/avivsinai/amq-spec/alias\t{"alias":"amq-spec"}'
assert_curl_line fresh 3 $'GET\thttps://registry.test/resolve?alias=amq-spec\t'

assert_curl_line migration 3 $'GET\thttps://registry.test/resolve?alias=amq-spec\t'
assert_curl_line migration 4 $'GET\thttps://registry.test/skills/avivsinai/amq-spec\t'
assert_curl_line migration 5 $'POST\thttps://registry.test/publisher/skills/avivsinai/spec/alias\t{"alias":null}'
assert_curl_line migration 6 $'POST\thttps://registry.test/publisher/skills/avivsinai/amq-spec/alias\t{"alias":"amq-spec"}'
assert_curl_line migration 7 $'GET\thttps://registry.test/resolve?alias=amq-spec\t'

grep -Fq $'POST\thttps://registry.test/publisher/skills/avivsinai/spec/alias\t{"alias":"amq-spec"}' \
  "$TEST_ROOT/rollback/state/curl.log" || fail "rollback did not attempt to restore the old alias"
if grep -Fq '/publisher/skills/avivsinai/spec/alias' "$TEST_ROOT/target_has_other_alias/state/curl.log"; then
  fail "migration cleared the source before proving the target alias was empty"
fi
if grep -Fq '/publisher/skills/avivsinai/spec/alias' "$TEST_ROOT/wrong_conflict_409/state/curl.log"; then
  fail "a non-alias 409 triggered migration"
fi

RELEASE_WORKFLOW="$REPO_ROOT/.github/workflows/release.yml"
MANUAL_WORKFLOW="$REPO_ROOT/.github/workflows/publish-skill.yml"
RELEASE_COMMAND="run: ./scripts/publish-skild-skills.sh \"\$TAG_VERSION\""
WORKFLOW_SHA_REF="ref: \${{ github.workflow_sha }}"
MANUAL_COMMAND="run: ./.skild-publisher/scripts/publish-skild-skills.sh \"\$TAG_VERSION\" \"\$ALIAS_FROM_SKILL\""

grep -Fq "$RELEASE_COMMAND" "$RELEASE_WORKFLOW" ||
  fail "release workflow does not use the hardened publisher"
grep -Fq 'alias-from-skill:' "$MANUAL_WORKFLOW" ||
  fail "manual workflow does not expose explicit alias migration"
grep -Fq "$WORKFLOW_SHA_REF" "$MANUAL_WORKFLOW" ||
  fail "manual workflow does not pin current publisher tooling"
ruby "$REPO_ROOT/scripts/test_publish_skill_workflow_guard.rb" "$MANUAL_WORKFLOW"
grep -Fq 'gh workflow run publish-skill.yml --ref main -f tag=vX.Y.Z' "$REPO_ROOT/docs/release.md" ||
  fail "skill recovery does not select the current workflow independently of its tag"
grep -Fq "$MANUAL_COMMAND" "$MANUAL_WORKFLOW" ||
  fail "manual workflow does not use the hardened publisher"
if grep -Fq 'retrying without alias' "$RELEASE_WORKFLOW" "$MANUAL_WORKFLOW"; then
  fail "a workflow still masks alias conflicts with an aliasless retry"
fi

echo "PASS: Skild publish and alias reconciliation"
