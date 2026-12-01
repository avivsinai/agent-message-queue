package launch

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTmuxRenamedSessionAfterAmbiguousCreateDoesNotRecreate covers
// agent-message-queue-2arr: the first reply fails after creation, then the
// user renames that launched session before the next Reconcile.
func TestTmuxRenamedSessionAfterAmbiguousCreateDoesNotRecreate(t *testing.T) {
	binDir := t.TempDir()
	dir := t.TempDir()
	script := filepath.Join(binDir, "tmux")
	backend := NewTmuxBackend(script)
	backend.socketName = "amq-2arr"
	req := reconcileFixture(t, backend)
	req.HostIdentity = backend.Detect().HostIdentity
	req.AMQPath = script

	fake := `#!/bin/sh
cd ` + dir + `
set -eu
while [ "$#" -gt 0 ]; do case "$1" in -L|-S) shift 2 ;; *) break ;; esac; done
cmd="${1:-}"; shift || true
case "$cmd" in
 -V) echo 'tmux 3.4' ;;
 has-session) [ "${2:-}" = "=$(cat .state.handle 2>/dev/null || true)" ] ;;
 new-session)
  session=; nonce=
  while [ "$#" -gt 0 ]; do case "$1" in -s) session="$2";shift 2 ;; -e) nonce="${2#AMQ_LAUNCH_NONCE=}";shift 2 ;; *) shift ;; esac; done
  count=$(($(cat .state.count 2>/dev/null || echo 0)+1))
  echo "$count" > .state.count
  if [ "$count" -eq 1 ];then
   printf '%s' "$session" >.state.handle;printf '%s' "$nonce" >.state.nonce
   exit 42 # server made it, but the caller lost its answer
  fi
  echo second-create-forbidden;exit 90 ;;
 list-sessions) if [ -f .state.nonce ];then printf '$1|%s\n' "$(cat .state.nonce)";fi ;;
 *) exit 0 ;;
esac
`
	if err := os.WriteFile(script, []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	first, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(JournalPath(req.Root.Base()))
	if err != nil {
		t.Fatal(err)
	}
	created, err := os.ReadFile(filepath.Join(dir, ".state.count"))
	if err != nil {
		t.Fatal(err)
	}
	if first.AggregateCode == 0 || strings.TrimSpace(string(created)) != "1" {
		t.Fatalf("first reconciliation did not generate ambiguous server create: result=%+v count=%q", first, created)
	}
	if err := os.WriteFile(filepath.Join(dir, ".state.handle"), []byte("user-renamed-session"), 0600); err != nil {
		t.Fatal(err)
	}

	second, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(JournalPath(req.Root.Base()))
	if err != nil {
		t.Fatal(err)
	}
	count, err := os.ReadFile(filepath.Join(dir, ".state.count"))
	if err != nil {
		t.Fatal(err)
	}
	count = []byte(strings.TrimSpace(string(count)))
	if string(count) != "1" || second.AggregateCode != 6 || second.Recovery == nil || second.Recovery.Status != ReclaimUnknown || !bytes.Equal(before, after) {
		t.Fatalf("renamed live session was recreated: creates=%q outcome=%q code=%d recovery=%+v journal_unchanged=%v", count, second.Outcome, second.AggregateCode, second.Recovery, bytes.Equal(before, after))
	}
}
