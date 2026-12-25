#!/bin/sh
# Shared cleanup for the per-run test home in the caller's `scratch` variable.
# Each invocation owns exactly one mktemp directory; never sweep sibling homes.
amq_test_scratch_home_cleanup() {
  # A user can interrupt again, and make forwards a TERM to its shell: a second
  # signal must not end the cleanup before the home is gone.
  trap '' INT TERM
  trap - EXIT
  if [ -n "${scratch:-}" ]; then
    chmod -R u+rwX "$scratch" || :
    rm -rf "$scratch" || :
  fi
  exit "$1"
}

# A signal must not turn the interrupted test step into a successful one. Each
# trap runs the cleanup itself: a signal can arrive while the EXIT trap starts.
trap 'amq_test_scratch_home_cleanup 130' INT
trap 'amq_test_scratch_home_cleanup 143' TERM
trap 'amq_test_scratch_home_cleanup "$?"' EXIT
