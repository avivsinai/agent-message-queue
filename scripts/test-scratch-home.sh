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
