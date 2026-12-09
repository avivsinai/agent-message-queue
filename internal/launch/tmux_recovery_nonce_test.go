package launch

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTmuxRecoveryRequiresAuthoritativeSessionMarkers covers
// agent-message-queue-2arr and its review findings: a mutable session name is
// not absence, a never-created socket is, incomplete markers and connect
// errors are unknown, and the configured socket may contain diagnostic words.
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
		{state: "ambiguous-connect", wantCode: 6, wantCreates: "1", wantStatus: ReclaimUnknown},
	} {
		t.Run(tc.state, func(t *testing.T) {
			binDir := t.TempDir()
			stateDir := filepath.Join(binDir, "state with spaces")
			script := filepath.Join(binDir, "tmux")
			socket := filepath.Join(binDir, "no server running.sock")
			if err := os.Mkdir(stateDir, 0700); err != nil {
				t.Fatal(err)
			}
			backend := NewTmuxBackend(script)
			// Set TMUX, rather than a socket name, so production uses the raw
			// socket path in argv that triggered the review finding.
			backend.getenv = func(name string) string {
				if name == "TMUX" {
					return socket + ",1,0"
				}
				return ""
			}
			t.Setenv("AMQ_TEST_2ARR_STATE", stateDir)
			t.Setenv("AMQ_TEST_2ARR_SOCKET", socket)
			req := reconcileFixture(t, backend)
			req.HostIdentity = backend.Detect().HostIdentity
			req.AMQPath = script
			fake := `#!/bin/sh
set -eu
cd "$AMQ_TEST_2ARR_STATE"
socket="$AMQ_TEST_2ARR_SOCKET"
die() { printf 'fake tmux refusal: %s\n' "$1" >&2;exit 99; }
nocheck_cmd() { die "untouched command: $*"; }
while [ "$#" -gt 0 ]; do case "$1" in -L|-S) shift 2 ;; *) break ;; esac; done
cmd="${1:-}"; shift || true
case "$cmd" in
 -V) [ "$#" -eq 0 ] || nocheck_cmd "$cmd" "$@";echo 'tmux 3.8' ;;
 has-session)
  [ "$#" -eq 2 ] && [ "$1" = "-t" ] || nocheck_cmd "$cmd" "$@"
  if [ -f .probe-error ];then
   cat .probe-error >&2;exit 1
  fi
  [ "$2" = "=$(cat .session-name)" ]
 ;;
 new-session)
  [ "$#" -ge 4 ] && [ "$1" = "-d" ] && [ "$2" = "-P" ] && [ "$3" = "-F" ] && [ "$4" = "#{session_id}|#{window_id}|#{pane_id}" ] || nocheck_cmd "$cmd" "$@"
  session=; nonce=
  while [ "$#" -gt 0 ]; do case "$1" in -s) session="$2";shift 2 ;; -e) nonce="${2#AMQ_LAUNCH_NONCE=}";shift 2 ;; *) shift ;; esac; done
  count=$(($(cat .creates 2>/dev/null || echo 0)+1))
  echo "$count" > .creates
  printf '%s' "$session" >.session-name;printf '%s' "$nonce" >.nonce
  if [ "$count" -eq 1 ];then
   exit 42 # server made it, but the caller lost its answer
  fi
  printf '$1|@1|%%1\n'
 ;;
 list-sessions)
  [ "$#" -eq 2 ] && [ "$1" = "-F" ] && [ "$2" = "#{session_id}|#{AMQ_LAUNCH_NONCE}" ] || nocheck_cmd "$cmd" "$@"
  if [ -f .probe-error ];then cat .probe-error >&2;exit 1;fi
  case "$(cat .session-name)" in
   never-created) printf 'error connecting to %s (No such file or directory)\n' "$socket" >&2;exit 1 ;;
   incomplete-marker) printf '|';cat .nonce;printf '\n' ;;
   *) printf '$1|';cat .nonce;printf '\n' ;;
  esac
 ;;
 list-windows)
  [ "$#" -eq 4 ] && [ "$1" = "-t" ] && [ "$2" = "=$(cat .session-name)" ] || nocheck_cmd "$cmd" "$@"
  printf '$1|';cat .session-name;printf '|@1|claude\n'
 ;;
 list-panes)
  printf '$1|';cat .session-name;printf '|%%1|claude|';cat .nonce;printf '\n'
 ;;
 display-message)
  if [ "$#" -eq 2 ] && [ "$1" = "-p" ] && [ "$2" = "#{pid}|#{start_time}" ]; then printf '%s|1700000000\n' "12345"; exit 0; fi
  [ "$#" -eq 2 ] && [ "$1" = "-p" ] && [ "$2" = "#{pid}" ] || nocheck_cmd "$cmd" "$@"
  printf '12345\n'
 ;;
 set-option|select-layout) ;;
 *) nocheck_cmd "$cmd" "$@" ;;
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
			created, err := os.ReadFile(filepath.Join(stateDir, ".creates"))
			if err != nil {
				t.Fatal(err)
			}
			if first.AggregateCode == 0 || strings.TrimSpace(string(created)) != "1" {
				t.Fatalf("first reconciliation did not generate ambiguous server create: result=%+v count=%q", first, created)
			}
			name := "user-renamed-session"
			switch tc.state {
			case "missing-socket":
				name = "never-created"
				writeFile(t, filepath.Join(stateDir, ".probe-error"), "error connecting to "+socket+" (No such file or directory)")
			case "empty-session-id":
				name = "incomplete-marker"
			case "ambiguous-connect":
				name = "unreadable-socket"
				writeFile(t, filepath.Join(stateDir, ".probe-error"), "error connecting to "+socket+" (Socket operation on non-socket)")
			}
			writeFile(t, filepath.Join(stateDir, ".session-name"), name)

			second, err := Reconcile(req)
			if err != nil {
				t.Fatal(err)
			}
			count, err := os.ReadFile(filepath.Join(stateDir, ".creates"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(string(count)) != tc.wantCreates || second.AggregateCode != tc.wantCode || second.Recovery == nil || second.Recovery.Status != tc.wantStatus {
				t.Fatalf("second reconciliation creates=%q code=%d recovery=%+v, want creates=%q code=%d status=%q", count, second.AggregateCode, second.Recovery, tc.wantCreates, tc.wantCode, tc.wantStatus)
			}
			if tc.wantStatus != ReclaimAbsent {
				after, err := os.ReadFile(JournalPath(req.Root.Base()))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(before, after) {
					t.Fatal("recovery changed the journal while holding the session")
				}
			}
		})
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
