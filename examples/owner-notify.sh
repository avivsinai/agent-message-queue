#!/bin/sh
# Read owner watch and send one-way notices. The secret file is a curl config
# fragment (url and, when needed, an Authorization header), never a shell file.

set -u
umask 077

notify_service=${1:-}
case $notify_service in
	telegram|slack|ntfy) ;;
	*) echo "usage: owner-notify.sh telegram|slack|ntfy" >&2; exit 2 ;;
esac

: "${AMQ_NOTIFY_STATE_DIR:?set AMQ_NOTIFY_STATE_DIR to a private state folder}"
: "${AMQ_NOTIFY_SECRET_FILE:?set AMQ_NOTIFY_SECRET_FILE to a mode-0600 curl config file}"
command -v amq >/dev/null 2>&1 || { echo "owner-notify: amq is required" >&2; exit 1; }
command -v jq >/dev/null 2>&1 || { echo "owner-notify: jq is required" >&2; exit 1; }
command -v curl >/dev/null 2>&1 || { echo "owner-notify: curl is required" >&2; exit 1; }

secret_regular_0600=$(find "$AMQ_NOTIFY_SECRET_FILE" -type f -perm 600 -print 2>/dev/null)
if [ "$secret_regular_0600" != "$AMQ_NOTIFY_SECRET_FILE" ]; then
	echo "owner-notify: the secret must be a regular mode-0600 file" >&2
	exit 1
fi
mkdir -p "$AMQ_NOTIFY_STATE_DIR" || exit 1
chmod 700 "$AMQ_NOTIFY_STATE_DIR" || exit 1

sent_file=$AMQ_NOTIFY_STATE_DIR/sent-results
count_file=$AMQ_NOTIFY_STATE_DIR/last-open
payload=$AMQ_NOTIFY_STATE_DIR/payload.$$
response=$AMQ_NOTIFY_STATE_DIR/response.$$
count_tmp=$AMQ_NOTIFY_STATE_DIR/last-open.$$
trap 'rm -f "$payload" "$response" "$count_tmp"' 0 HUP INT TERM
: >>"$sent_file" || exit 1
chmod 600 "$sent_file" || exit 1

write_count() {
	printf '%s\n' "$last_count" >"$count_tmp" && chmod 600 "$count_tmp" && mv "$count_tmp" "$count_file"
}

if [ -e "$count_file" ]; then
	IFS= read -r last_count <"$count_file" || last_count=
	case $last_count in
		''|*[!0-9]*) echo "owner-notify: $count_file is not a nonnegative count" >&2; exit 1 ;;
	esac
	chmod 600 "$count_file" || exit 1
else
	last_count=0
	write_count || exit 1
fi

notify_post() {
	# Only the file's name is an argument. Its URL, token and headers stay in
	# curl's standard input, so ps and the process table never carry the secret.
	if ! notify_http_code=$(cat "$AMQ_NOTIFY_SECRET_FILE" | curl -fsS --config - \
		--output "$response" --data-binary "@$payload" --write-out '%{http_code}' \
		--header "Content-Type: $1" 2>/dev/null); then
		echo "owner-notify: $notify_service send failed" >&2
		return 1
	fi
	case $notify_http_code in
		2??) ;;
		*) echo "owner-notify: $notify_service did not accept the send" >&2; return 1 ;;
	esac
}

notify_json_post() {
	notify_post application/json && jq -e '.ok == true' "$response" >/dev/null 2>&1
}

send_telegram() {
	: "${AMQ_TELEGRAM_CHAT_ID:?set AMQ_TELEGRAM_CHAT_ID}" || return 1
	jq -n --arg chat_id "$AMQ_TELEGRAM_CHAT_ID" --arg text "$1" \
		'{chat_id: $chat_id, text: $text}' >"$payload" || return 1
	notify_json_post
}

send_slack() {
	: "${AMQ_SLACK_CHANNEL:?set AMQ_SLACK_CHANNEL}" || return 1
	jq -n --arg channel "$AMQ_SLACK_CHANNEL" --arg text "$1" \
		'{channel: $channel, text: $text}' >"$payload" || return 1
	notify_json_post
}

send_ntfy() {
	printf '%s' "$1" >"$payload" || return 1
	notify_post text/plain
}

notify_send() {
	notify_text=$1
	if [ "${AMQ_NOTIFY_SUBJECTS:-0}" = 1 ] && [ -n "${2:-}" ]; then
		notify_text="$notify_text
Subject: $2"
	fi
	if [ -n "${AMQ_BOARD_URL:-}" ]; then
		notify_text="$notify_text $AMQ_BOARD_URL"
	fi
	case $notify_service in
		telegram) send_telegram "$notify_text" ;;
		slack) send_slack "$notify_text" ;;
		ntfy) send_ntfy "$notify_text" ;;
	esac
}

# A failed send leaves its ID or old count untouched. The next followed or
# heartbeat line therefore tries it again. EOF is never a quiet success.
amq owner watch --json | while IFS= read -r line; do
	open=$(printf '%s\n' "$line" | jq -er '.open // 0 | if type == "number" and . >= 0 and floor == . then . else empty end') || continue
	complete=$(printf '%s\n' "$line" | jq -er 'if (.coverage? | type) == "object" and (.coverage | has("complete")) then .coverage.complete elif has("complete") then .complete else true end | if type == "boolean" then tostring else empty end') || continue

	printf '%s\n' "$line" | jq -c '.follows[]? | select(.state == "result" and .result != null) | {id: .record.id, subject: (.result.subject // "")}' |
	while IFS= read -r follow; do
		follow_id=$(printf '%s\n' "$follow" | jq -er '.id | select(type == "string" and length > 0)') || continue
		grep -F -x -q "$follow_id" "$sent_file" && continue
		follow_subject=$(printf '%s\n' "$follow" | jq -r '.subject')
		if notify_send "AMQ: a result you asked for is ready." "$follow_subject"; then
			printf '%s\n' "$follow_id" >>"$sent_file" || exit 1
		fi
	done

	# A lower count is real after a closed request, on a complete list, or on a
	# first list that read every file. An unread file can hide a request.
	lower=$(printf '%s\n' "$line" | jq -r '.event == "closed" or (.event == "snapshot" and .coverage.skipped == [] and .coverage.unresolved_lineage == [])')
	if [ "$open" -lt "$last_count" ] && { [ "$complete" = true ] || [ "$lower" = true ]; }; then
		last_count=$open
		write_count || exit 1
	fi
	if [ "$open" -gt "$last_count" ]; then
		if [ "$open" = 1 ]; then
			notify_text="AMQ: 1 request waiting."
		else
			notify_text="AMQ: $open requests waiting."
		fi
		if [ "$complete" != true ]; then
			if [ "$open" = 1 ]; then
				notify_text="AMQ: at least 1 request waiting (the list is incomplete)."
			else
				notify_text="AMQ: at least $open requests waiting (the list is incomplete)."
			fi
		fi
		request_subject=$(printf '%s\n' "$line" | jq -r 'if (.request? | type) == "object" and (.request | has("subject")) then .request.subject elif (.requests? | type) == "array" and (.requests | length) == 1 then .requests[0].subject else "" end | . // ""')
		if notify_send "$notify_text" "$request_subject"; then
			last_count=$open
			write_count || exit 1
		fi
	fi
done

notify_send "AMQ notices stopped. Restart the notifier." || :
echo "owner-notify: amq owner watch stopped; restart the notifier" >&2
exit 1
