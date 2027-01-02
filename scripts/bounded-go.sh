#!/usr/bin/env bash
set -euo pipefail

# Wrapper installed as `go` ahead of the real Go binary in PATH during parallel
# GoReleaser runs. Bounds concurrent `go build` processes to AMQ_GO_BUILD_SLOTS
# (typically hw.ncpu) while letting non-build subcommands pass straight through.

real_go="${AMQ_REAL_GO:?AMQ_REAL_GO must be set}"
if [[ ! -x "$real_go" ]]; then
  echo "error: AMQ_REAL_GO is not executable: $real_go" >&2
  exit 1
fi

if [[ "${1:-}" != "build" ]]; then
  exec "$real_go" "$@"
fi

slot_dir="${AMQ_GO_BUILD_SLOT_DIR:?AMQ_GO_BUILD_SLOT_DIR must be set}"
slots="${AMQ_GO_BUILD_SLOTS:-4}"
if ! [[ "$slots" =~ ^[1-9][0-9]*$ ]]; then
  echo "error: AMQ_GO_BUILD_SLOTS must be a positive integer (got '$slots')" >&2
  exit 1
fi
if [[ ! -d "$slot_dir" ]]; then
  echo "error: AMQ_GO_BUILD_SLOT_DIR not found: $slot_dir" >&2
  exit 1
fi

held_slot=""
cleanup() {
  if [[ -n "$held_slot" ]]; then
    rmdir "$held_slot" 2>/dev/null || true
    held_slot=""
  fi
}
trap cleanup EXIT
trap 'cleanup; exit 130' INT
trap 'cleanup; exit 143' TERM

while [[ -z "$held_slot" ]]; do
  i=1
  while (( i <= slots )); do
    candidate="$slot_dir/slot-$i.lock"
    if mkdir "$candidate" 2>/dev/null; then
      held_slot="$candidate"
      break
    fi
    i=$((i + 1))
  done
  if [[ -z "$held_slot" ]]; then
    sleep 0.1
  fi
done

"$real_go" "$@"
