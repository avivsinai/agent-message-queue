#!/bin/sh
find_dir() {
  if [ -n "${BEADS_DIR:-}" ]; then printf '%s\n' "$BEADS_DIR"; return 0; fi
  d=$(pwd -P); [ -n "$d" ] || return 1
  while :; do
    if [ -d "$d/.beads" ]; then printf '%s\n' "$d/.beads"; return 0; fi
    [ "$d" = "/" ] && return 1
    d=$(dirname "$d")
  done
}
case "$*" in
  *" where --json"*) dir=$(find_dir) || exit 1; printf '{"path":"%s"}\n' "$dir"; exit 0;;
  *" info --json"*) dir=$(find_dir) || exit 1; printf '{"database_path":"%s/beads.db"}\n' "$dir"; exit 0;;
  *" list --json --all --limit 0"*) dir=$(find_dir) || exit 1; cat "$dir/issues.json"; exit 0;;
  *" list --all --id "*) printf '[]\n'; exit 0;;
esac
printf 'RUN cwd=%s db=%s\n' "$(pwd -P)" "$(find_dir)" >> "$FAKEBD_LOG"
printf 'actor=%s\n' "${AM_ME-}" >> "$FAKEBD_LOG"
