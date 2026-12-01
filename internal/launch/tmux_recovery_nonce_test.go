package launch

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTmuxRecoveryRequiresAuthoritativeSessionMarkers covers
// agent-message-queue-2arr and its review findings on 0cc39b28: a changed
// session name retains its launch marker, a missing socket is proven absence,
// and a matching marker cannot make a row without a session ID valid.
func TestTmuxRecoveryRequiresAuthoritativeSessionMarkers(t *testing.T) {
	for _, tc := range []struct {
		state       string
		wantCode    int
		wantCreates string
		wantStatus  ReclaimStatus
	}{
		{state: "renamed", wantCode: 6, wantCreates: "1", wantStatus: ReclaimUnknown},
		{state: "missing-socket", wantCode: 0, wantCreates: "2", wantStatus: ReclaimAbsent},
		{state: "empty-session-id", wantCode: 6, wantCreates: "1", wantStatus: ReclaimUnknown},
	} {
		t.Run(tc.state, func(t *testing.T) {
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
socket=default
while [ "$#" -gt 0 ]; do case "$1" in -L) socket="$2";shift 2 ;; -S) socket="$2";shift 2 ;; *) break ;; esac; done
cmd="${1:-}"; shift || true
case "$cmd" in
 -V) echo 'tmux 3.4' ;;
 has-session) [ "${2:-}" = "=$(cat .state.handle 2>/dev/null || true)" ] ;;
 new-session)
  session=; nonce=
  while [ "$#" -gt 0 ]; do case "$1" in -s) session="$2";shift 2 ;; -e) nonce="${2#AMQ_LAUNCH_NONCE=}";shift 2 ;; *) shift ;; esac; done
  count=$(($(cat .state.count 2>/dev/null || echo 0)+1))
  echo "$count" > .state.count
  printf '%s' "$session" >.state.handle;printf '%s' "$nonce" >.state.nonce
  if [ "$count" -eq 1 ];then
   exit 42 # server made it, but the caller lost its answer
  fi
  printf '@1|@1|%%1\n'
 ;;
 list-windows)
  if [ "$(cat .state.count)" -gt 1 ];then
   printf '@1|%s|@1|claude\n' "$(cat .state.handle)"
  fi
 ;;
 list-panes)
  if [ "$(cat .state.count)" -gt 1 ];then
   printf '@1|%s|%%1|claude|%s\n' "$(cat .state.handle)" "$(cat .state.nonce)"
  fi
 ;;
 list-sessions)
  case "$(cat .state.handle)" in
   gone) printf 'error connecting to %s (No such file or directory)\n' "$socket" >&2;exit 1 ;;
   malformed) printf '|%s\n' "$(cat .state.nonce)" ;;
   *) printf '$1|%s\n' "$(cat .state.nonce)" ;;
  esac
 ;;
 display-message) printf '12345\n' ;;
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
			name := "user-renamed-session"
			if tc.state != "renamed" {
				name = "malformed"
			}
			if tc.state == "missing-socket" {
				name = "gone"
			}
			if err := os.WriteFile(filepath.Join(dir, ".state.handle"), []byte(name), 0600); err != nil {
				t.Fatal(err)
			}

			second, err := Reconcile(req)
			if err != nil {
				t.Fatal(err)
			}
			count, err := os.ReadFile(filepath.Join(dir, ".state.count"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(string(count)) != tc.wantCreates || second.AggregateCode != tc.wantCode || second.Recovery == nil || second.Recovery.Status != tc.wantStatus {
				t.Fatalf("second reconciliation creates=%q code=%d recovery=%+v, want creates=%q code=%d status=%q", count, second.AggregateCode, second.Recovery, tc.wantCreates, tc.wantCode, tc.wantStatus)
			}
			var after []byte
			if tc.wantStatus != ReclaimAbsent {
				after, err = os.ReadFile(JournalPath(req.Root.Base()))
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.wantStatus != ReclaimAbsent && !bytes.Equal(before, after) {
				t.Fatal("recovery changed the journal while holding the session")
			}
		})
	}
}
