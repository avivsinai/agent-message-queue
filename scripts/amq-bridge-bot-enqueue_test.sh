#!/usr/bin/env bash
# Regression tests for the fixed Bot-chat submit wrapper.
set -euo pipefail

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/.." && pwd)
wrapper="$script_dir/amq-bridge-bot-enqueue.sh"
chmod +x "$wrapper"

tmp_dir=$(mktemp -d "${TMPDIR:-/tmp}/amq-bridge-bot-enqueue-test.XXXXXX")
tmp_dir=$(CDPATH= cd -- "$tmp_dir" && pwd)
trap 'rm -rf "$tmp_dir"' EXIT
amq_bridge_bin="$tmp_dir/amq-bridge"
(cd "$repo_root" && go build -o "$amq_bridge_bin" ./cmd/amq-bridge)
chmod +x "$amq_bridge_bin"

bridge_root="$tmp_dir/root"
mkdir -p "$bridge_root"
bridge_root=$(CDPATH= cd -- "$bridge_root" && pwd)
config="$tmp_dir/config.json"
cat >"$config" <<EOF
{
  "root": "$bridge_root",
  "source_host": "mac",
  "source_handle": "codex",
  "allowed_dest_aliases": ["grok/claude"]
}
EOF
chmod 0600 "$config"
body_marker="do-not-print-this-body-$$"

fail() { printf 'FAIL: %s\n' "$1" >&2; exit 1; }
make_message() {
  id_file=$(mktemp "$tmp_dir/msgid.XXXXXXXX")
  message_id="msg-$(basename "$id_file")"
  rm -f "$id_file"
  cat <<EOF
---json
{
  "schema": 1,
  "id": "$message_id",
  "from": "codex",
  "to": ["claude"],
  "thread": "p2p/claude__codex",
  "created": "2026-08-20T00:00:00Z"
}
---
$body_marker
EOF
}
run_refused() {
  local desc=$1 status out
  shift
  out=$(AMQ_BRIDGE_ENQUEUE_CONFIG="${ENQUEUE_CONFIG-$config}" PATH="$tmp_dir:$PATH" \
    "$wrapper" "$@" <<<"$(make_message)" 2>&1) && status=0 || status=$?
  [[ "$status" -ne 0 ]] || fail "$desc: expected refusal"
  [[ "$out" != *"$body_marker"* ]] || fail "$desc: refusal leaked message body"
}
count_pinned() {
  find "$bridge_root/bridge/tx/grok" -type f 2>/dev/null | wc -l | tr -d ' '
}

env -u AMQ_BRIDGE_ENQUEUE_CONFIG PATH="$tmp_dir:$PATH" "$wrapper" --dest-alias grok/claude \
  <<<"$(make_message)" >"$tmp_dir/unset-config.out" 2>&1 && status=0 || status=$?
[[ "$status" -ne 0 ]] || fail "unset config: expected refusal"
grep -Fq "$body_marker" "$tmp_dir/unset-config.out" && fail "unset config leaked body"
ENQUEUE_CONFIG="$tmp_dir/does-not-exist.json" run_refused "missing config file" --dest-alias grok/claude
symlink_config="$tmp_dir/symlink-config.json"
ln -s "$config" "$symlink_config"
ENQUEUE_CONFIG="$symlink_config" run_refused "symlink config" --dest-alias grok/claude
loose_config="$tmp_dir/loose-config.json"
cp "$config" "$loose_config"
chmod 0644 "$loose_config"
loose_out=$(AMQ_BRIDGE_ENQUEUE_CONFIG="$loose_config" PATH="$tmp_dir:$PATH" \
  "$wrapper" --dest-alias grok/claude <<<"$(make_message)" 2>&1) && status=0 || status=$?
[[ "$status" -ne 0 ]] || fail "mode-0644 config: expected refusal"
printf '%s\n' "$loose_out" | grep -Fq 'AMQ_BRIDGE_ENQUEUE_CONFIG mode is 644, want 600' \
  || fail "mode-0644 config: expected numeric mode error, got: $loose_out"
[[ "$loose_out" != *"$body_marker"* ]] || fail "mode-0644 config leaked body"

run_refused "extra positional argument" --dest-alias grok/claude extra
run_refused "wrong flag name" --to grok/claude
run_refused "smuggled --root" --dest-alias grok/claude --root "$tmp_dir/evil-root"
run_refused "smuggled --rendezvous" --rendezvous https://invalid.example --dest-alias grok/claude
run_refused "smuggled --me" --dest-alias grok/claude --me codex
run_refused "smuggled --spool" --dest-alias grok/claude --spool "$tmp_dir/evil-output"
run_refused "smuggled -root" --dest-alias grok/claude -root "$tmp_dir/evil-root"
run_refused "alias value is --root" --dest-alias --root
run_refused "alias value is --rendezvous" --dest-alias --rendezvous
run_refused "dest missing value" --dest-alias
run_refused "no arguments"
run_refused "alias without slash" --dest-alias grokclaude
run_refused "leading dash host" --dest-alias -root/claude
[[ ! -d "$bridge_root/bridge" ]] || fail "an unpinned or refused call wrote bridge state"

# The zero-valued private-test static needs no reachable peer: only the local
# putTx path is exercised. No remote identity or service is created.
mkdir -p "$bridge_root/bridge/peers"
printf 'mac\n' > "$bridge_root/bridge/host-id"
chmod 0600 "$bridge_root/bridge/host-id"
"$amq_bridge_bin" identity init --root "$bridge_root" >/dev/null
printf '{"allow_in":["codex"],"x25519_public":"%064d"}\n' 0 > "$bridge_root/bridge/peers/grok.json"
chmod 0600 "$bridge_root/bridge/peers/grok.json"

out=$(AMQ_BRIDGE_ENQUEUE_CONFIG="$config" PATH="$tmp_dir:$PATH" \
  "$wrapper" --dest-alias grok/claude <<<"$(make_message)" 2>"$tmp_dir/enqueue.err") && status=0 || status=$?
[[ "$status" -eq 0 ]] || fail "mode-600 config refused: $out $(cat "$tmp_dir/enqueue.err")"
[[ -z "$out" ]] || fail "PATH resolution: expected empty stdout: $out"
[[ ! -s "$tmp_dir/enqueue.err" ]] || fail "pinned enqueue printed a warning: $(cat "$tmp_dir/enqueue.err")"
[[ "$(count_pinned)" -eq 1 ]] || fail "PATH resolution: expected one pinned transfer"

sibling_dir="$tmp_dir/sibling"
mkdir -p "$sibling_dir"
cp "$wrapper" "$sibling_dir/amq-bridge-bot-enqueue.sh"
cp "$amq_bridge_bin" "$sibling_dir/amq-bridge"
chmod +x "$sibling_dir/amq-bridge-bot-enqueue.sh" "$sibling_dir/amq-bridge"
out=$(AMQ_BRIDGE_ENQUEUE_CONFIG="$config" PATH="/usr/bin:/bin" \
  "$sibling_dir/amq-bridge-bot-enqueue.sh" --dest-alias grok/claude <<<"$(make_message)")
[[ -z "$out" ]] || fail "sibling resolution: expected no stdout: $out"
[[ "$(count_pinned)" -eq 2 ]] || fail "sibling resolution: expected a second transfer"

# Ambient root and sender variables do not redirect or alter the fixed sender.
ambient_root="$tmp_dir/am-root-decoy"
mkdir -p "$ambient_root"
out=$(AMQ_BRIDGE_ENQUEUE_CONFIG="$config" PATH="$tmp_dir:$PATH" \
  AM_ROOT="$ambient_root" AM_ME=codex AM_BASE_ROOT="$ambient_root" \
  "$wrapper" --dest-alias grok/claude <<<"$(make_message)")
[[ -z "$out" ]] || fail "ambient override: expected no stdout: $out"
[[ ! -e "$ambient_root/bridge" ]] || fail "ambient override wrote into the wrong queue"
[[ "$(count_pinned)" -eq 3 ]] || fail "ambient override: expected a third transfer"

before_unpinned=$(count_pinned)
"$amq_bridge_bin" peer remove --root "$bridge_root" --host grok --confirm-host grok >/dev/null \
  || fail "fixture pin removal failed"
out=$(AMQ_BRIDGE_ENQUEUE_CONFIG="$config" PATH="$tmp_dir:$PATH" \
  "$wrapper" --dest-alias grok/claude <<<"$(make_message)" 2>&1) && status=0 || status=$?
[[ "$status" -eq 2 ]] || fail "unpinned destination: expected exit 2, got $status"
expected='amq-bridge enqueue: an unpinned destination was removed. Pin the peer with "amq-bridge peer add". The CLI exits with code 2.'
[[ "$out" == "$expected" ]] || fail "unpinned line: $out"
[[ "$(count_pinned)" -eq "$before_unpinned" ]] || fail "unpinned request wrote a transfer"
[[ ! -d "$bridge_root/bridge/outbox" ]] || fail "unpinned request wrote an outbox"
printf 'amq-bridge-bot-enqueue regression tests passed\n'
