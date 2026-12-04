#!/bin/sh
# Verify that a signed bridge envelope can move from a source host to a receiver
# through an operator-managed file transfer. This is evidence only, not an AMQ
# transport, mailbox, or public locker.
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH='' cd -- "$script_dir/.." && pwd)
source_root=${AMQ_BOT_ENVELOPE_HOP_G_ROOT:-$repo_root}
source_dir=${AMQ_BOT_ENVELOPE_HOP_G_DIR:-$repo_root/dist/amq-envelope-hop-probe/source}
receiver_dir=${AMQ_BOT_ENVELOPE_HOP_MAC_DIR:-$repo_root/dist/amq-envelope-hop-probe/receiver}
receiver_root=${AMQ_BOT_ENVELOPE_HOP_MAC_ROOT:-}
source_host=${AMQ_BOT_ENVELOPE_HOP_SOURCE_HOST:-source-a}
source_handle=${AMQ_BOT_ENVELOPE_HOP_SOURCE_HANDLE:-sender}
dest_alias=${AMQ_BOT_ENVELOPE_HOP_DEST_ALIAS:-receiver-b/recipient}
thread_id=${AMQ_BOT_ENVELOPE_HOP_THREAD:-}

usage() {
	cat >&2 <<'EOF'
usage:
  amq-bot-envelope-hop-probe.sh write
  amq-bot-envelope-hop-probe.sh check <transfer-id>

write runs on the source host. It signs one complete internal/bridge.Envelope
with the source bridge identity and writes it in local staging. Move the
reported envelope file to the receiver without pasting its contents.

check runs on the receiver. Set AMQ_BOT_ENVELOPE_HOP_MAC_ROOT to a throwaway
AMQ root whose bridge/host-id matches the destination alias host and whose
bridge/trusted/<source-host> contains the source's public identity record.
The command copies the moved envelope into bridge/drop, runs amq-bridge
apply-file, and checks the destination receipt and inbox/new payload.
AMQ_BOT_ENVELOPE_HOP_G_* and AMQ_BOT_ENVELOPE_HOP_MAC_* are legacy variable
names for source and receiver settings, retained for compatibility.
EOF
}

unproven() {
	printf 'BOT_ENVELOPE_HOP_UNPROVEN: %s\n' "$*"
	exit 1
}

valid_transfer_id() {
	id=$1
	[ -n "$id" ] || return 1
	case "$id" in
		-*) return 1 ;;
		*[!a-z0-9_-]*) return 1 ;;
		.*|*..*) return 1 ;;
		*) return 0 ;;
	esac
}

valid_xfer_id() {
	id=$1
	[ ${#id} -eq 52 ] || return 1
	case "$id" in
		*[!a-z2-7]*) return 1 ;;
		*) return 0 ;;
	esac
}

validate_config() {
	valid_transfer_id "$source_host" || unproven "invalid source host: $source_host"
	case "$dest_alias" in
		*/*) ;;
		*) unproven "invalid destination alias: $dest_alias" ;;
	esac
	case "$dest_alias" in
		*/|*/*/*|/*) unproven "invalid destination alias: $dest_alias" ;;
	esac
	dest_host_config=${dest_alias%%/*}
	dest_agent_config=${dest_alias#*/}
	valid_transfer_id "$dest_host_config" || unproven "invalid destination host: $dest_host_config"
	valid_transfer_id "$dest_agent_config" || unproven "invalid destination agent: $dest_agent_config"
}

file_mode() {
	path=$1
	if mode=$(stat -c '%a' "$path" 2>/dev/null); then
		printf '%s\n' "$mode"
		return 0
	fi
	if mode=$(stat -f '%Lp' "$path" 2>/dev/null); then
		printf '%s\n' "$mode"
		return 0
	fi
	return 1
}

run_writer() {
	(cd "$repo_root" && go run ./scripts/amq-bot-envelope-hop-probe-tool write "$@")
}

run_bridge() {
	if [ -n "${AMQ_BOT_ENVELOPE_HOP_BRIDGE_BIN:-}" ]; then
		"$AMQ_BOT_ENVELOPE_HOP_BRIDGE_BIN" "$@"
		return
	fi
	if command -v amq-bridge >/dev/null 2>&1; then
		amq-bridge "$@"
		return
	fi
	if [ -x "$repo_root/amq-bridge" ]; then
		"$repo_root/amq-bridge" "$@"
		return
	fi
	(cd "$repo_root" && go run ./cmd/amq-bridge "$@")
}

write_probe() {
	[ -d "$source_root" ] || unproven "source root is missing: $source_root"
	[ ! -L "$source_root" ] || unproven "source root must not be a symlink: $source_root"
	if ! mkdir -p "$source_dir" 2>/dev/null; then
		unproven "cannot create required source staging directory $source_dir"
	fi
	if ! chmod 700 "$source_dir" 2>/dev/null; then
		unproven "cannot set source staging directory mode on $source_dir"
	fi

	target=$source_dir/envelope-pending.json
	if [ -n "$thread_id" ]; then
		output=$(run_writer \
			--root "$source_root" \
			--output "$target" \
			--source-host "$source_host" \
			--source-handle "$source_handle" \
			--dest-alias "$dest_alias" \
			--thread "$thread_id") ||
			unproven "cannot create signed envelope $target"
	else
		output=$(run_writer \
			--root "$source_root" \
			--output "$target" \
			--source-host "$source_host" \
			--source-handle "$source_handle" \
			--dest-alias "$dest_alias") ||
			unproven "cannot create signed envelope $target"
	fi
	transfer_id=$(printf '%s\n' "$output" | sed -n 's/^BOT_ENVELOPE_HOP_TRANSFER_ID=//p')
	valid_xfer_id "$transfer_id" || unproven 'writer printed an invalid transfer id'
	final=$source_dir/envelope-$transfer_id.json
	mv "$target" "$final" || unproven "cannot publish $final"
	output=$(printf '%s\n' "$output" | sed "s|^BOT_ENVELOPE_HOP_SOURCE=.*|BOT_ENVELOPE_HOP_SOURCE=$final|")
	target=$final
	mode=$(file_mode "$target") || unproven "cannot inspect mode on $target"
	case "$mode" in
		600|0600) ;;
		*) unproven "source envelope $target has mode $mode, want 0600" ;;
	esac
	[ -s "$target" ] || unproven "source envelope $target is empty"
	printf '%s\n' "$output"
	printf 'BOT_ENVELOPE_HOP_G_ROOT=%s\n' "$source_root"
	printf 'BOT_ENVELOPE_HOP_G_DIR=%s\n' "$source_dir"
}

check_host_files() {
	expected_host=$1
	[ -n "$receiver_root" ] || unproven 'AMQ_BOT_ENVELOPE_HOP_MAC_ROOT must name a throwaway root'
	[ -d "$receiver_root" ] || unproven "receiver root is missing: $receiver_root"
	[ ! -L "$receiver_root" ] || unproven "receiver root must not be a symlink: $receiver_root"
	receiver_root=$(CDPATH='' cd -- "$receiver_root" && pwd) || unproven "cannot resolve receiver root: $receiver_root"
	host_file=$receiver_root/bridge/host-id
	trusted_file=$receiver_root/bridge/trusted/$source_host
	[ -f "$host_file" ] || unproven "receiver host-id is missing: $host_file"
	[ ! -L "$host_file" ] || unproven "receiver host-id must not be a symlink: $host_file"
	[ -f "$trusted_file" ] || unproven "trusted source record is missing: $trusted_file"
	[ ! -L "$trusted_file" ] || unproven "trusted source record must not be a symlink: $trusted_file"
	actual_host=$(cat "$host_file") || unproven "cannot read receiver host-id: $host_file"
	actual_host=$(printf '%s' "$actual_host" | tr -d '\r\n')
	[ "$actual_host" = "$expected_host" ] ||
		unproven "receiver host-id is $actual_host, want $expected_host"
}

digest_file() {
	path=$1
	if command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$path" | awk '{print $1}'
		return
	fi
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$path" | awk '{print $1}'
		return
	fi
	return 1
}

check_receipt() {
	receipt=$1
	transfer_id=$2
	payload_path=$3
	printf '%s\n' "$receipt" | grep -Fq '"stage":"destination_maildir_committed"' ||
		unproven 'apply-file did not emit destination_maildir_committed'
	printf '%s\n' "$receipt" | grep -Fq "\"transfer_id\":\"$transfer_id\"" ||
		unproven 'destination receipt has the wrong transfer id'
	printf '%s\n' "$receipt" | grep -Fq "\"committed_path\":\"$payload_path\"" ||
		unproven 'destination receipt has the wrong committed path'
	[ -f "$payload_path" ] || unproven "payload is missing from inbox/new: $payload_path"
	[ ! -L "$payload_path" ] || unproven "payload in inbox/new is a symlink: $payload_path"
	[ -s "$payload_path" ] || unproven "payload in inbox/new is empty: $payload_path"
	payload_digest=$(digest_file "$payload_path") ||
		unproven 'no SHA-256 utility is available to verify the committed payload'
	printf '%s\n' "$receipt" | grep -Fq "\"payload_sha256\":\"$payload_digest\"" ||
		unproven 'destination receipt digest does not match the inbox payload'
}

check_probe() {
	transfer_id=$1
	valid_xfer_id "$transfer_id" ||
		unproven 'transfer id must be 52 lowercase RFC 4648 base32 characters'
	check_host_files "${dest_alias%%/*}"
	source=$receiver_dir/envelope-$transfer_id.json
	[ -f "$source" ] || unproven "moved envelope is missing: $source"
	[ ! -L "$source" ] || unproven "moved envelope must not be a symlink: $source"
	mode=$(file_mode "$source") || unproven "cannot inspect mode on $source"
	case "$mode" in
		600|0600|644|0644) ;;
		*) unproven "staged envelope $source has mode $mode, want 0600 or 0644" ;;
	esac
	[ -s "$source" ] || unproven "staged envelope is empty: $source"

	drop_dir=$receiver_root/bridge/drop
	apply_file=$drop_dir/envelope-$transfer_id.json
	if [ "$source" != "$apply_file" ]; then
		if [ -e "$apply_file" ] || [ -L "$apply_file" ]; then
			unproven "apply-file drop already exists: $apply_file"
		fi
		if ! mkdir -p "$drop_dir" 2>/dev/null; then
			unproven "cannot create apply-file drop: $drop_dir"
		fi
		if ! (umask 077 && cp "$source" "$apply_file"); then
			unproven "cannot copy moved envelope into apply-file drop"
		fi
		if ! chmod 600 "$apply_file"; then
			unproven "cannot set apply-file drop mode on $apply_file"
		fi
	fi

	dest_host=${dest_alias%%/*}
	dest_agent=${dest_alias#*/}
	payload_path=$receiver_root/agents/$dest_agent/inbox/new/xfer-$source_host-$transfer_id.md
	err_file=$(mktemp "${TMPDIR:-/tmp}/amq-envelope-hop-error.XXXXXX") ||
		unproven 'cannot create apply-file error capture'
	trap 'rm -f "$err_file"' 0 HUP INT TERM
	if ! receipt=$(run_bridge apply-file --root "$receiver_root" --file "$apply_file" 2>"$err_file"); then
		cat "$err_file" >&2
		unproven "apply-file refused envelope $transfer_id"
	fi
	check_receipt "$receipt" "$transfer_id" "$payload_path"
	printf 'BOT_ENVELOPE_HOP_PROVEN transfer_id=%s receipt=destination_maildir_committed payload=%s\n' \
		"$transfer_id" "$payload_path"
}

[ "$#" -ge 1 ] || { usage; exit 2; }
validate_config
case "$1" in
	write)
		[ "$#" -eq 1 ] || { usage; exit 2; }
		write_probe
		;;
	check)
		[ "$#" -eq 2 ] || { usage; exit 2; }
		check_probe "$2"
		;;
	*)
		usage
		exit 2
		;;
esac
