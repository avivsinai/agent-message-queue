#!/bin/sh
# Shared cleanup for the per-run test home in the caller's `scratch` variable.
# Each invocation owns exactly one mktemp directory; never sweep sibling homes.
amq_test_scratch_home_cleanup() {
  status=$?
  trap - EXIT INT TERM
  if [ -n "${scratch:-}" ]; then
    chmod -R u+rwX "$scratch" || :
    rm -rf "$scratch" || :
  fi
  exit "$status"
}

# A signal must not turn the interrupted test step into a successful one.
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'amq_test_scratch_home_cleanup' EXIT
