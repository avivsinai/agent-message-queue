#!/bin/sh
# Shared cleanup for the per-run test home in the caller's `scratch` variable.
# Each invocation owns exactly one mktemp directory; never sweep sibling homes.
amq_test_scratch_home_cleanup() {
  status=$?
  # make forwards a group signal to its shell: a second one must not end the
  # cleanup before the home is gone.
  trap '' INT TERM
  trap - EXIT
  if [ -n "${scratch:-}" ]; then
    chmod -R u+rwX "$scratch" || :
    rm -rf "$scratch" || :
  fi
  exit "$status"
}

# A signal must not turn the interrupted test step into a successful one.
trap 'trap "" INT TERM; exit 130' INT
trap 'trap "" INT TERM; exit 143' TERM
trap 'amq_test_scratch_home_cleanup' EXIT
