package launch

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// agent-message-queue-b1la: a complete binding must not turn a mutable tmux
// display name into permission to create a second generation or act on a
// resource whose name merely matches the old display name.
func TestTmuxCompleteBindingRequiresGenerationBeforeAction(t *testing.T) {
	for _, tc := range []struct {
		name   string
		live   string
		action string
	}{
		{name: "user-renamed-session", live: "session", action: "hold"},
		{name: "genuine-absence", live: "absent", action: "recreate"},
		{name: "foreign-marker-before-matching-id", live: "session", action: "hold"},
		{name: "nonmatching-bound-session-id", live: "session", action: "hold"},
		{name: "marker-inventory-fails", live: "session", action: "hold"},
		{name: "bound-server-epoch-changed", live: "session", action: "hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binDir := t.TempDir()
			stateDir := filepath.Join(binDir, "state with spaces")
			script := filepath.Join(binDir, "tmux")
			if err := os.Mkdir(stateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			socket := filepath.Join(binDir, "private-b1la.sock")
			backend := NewTmuxBackend(script)
			backend.getenv = func(name string) string {
				if name == "TMUX" {
					return socket + ",1,0"
				}
				return ""
			}
			t.Setenv("AMQ_TEST_B1LA_STATE", stateDir)
			t.Setenv("AMQ_TEST_B1LA_MARKERS", tmuxFormat("@amq_pane_agent", "@amq_launch_nonce"))
			t.Setenv("AMQ_TEST_B1LA_EPOCH", "12345")
			if tc.name == "nonmatching-bound-session-id" {
				t.Setenv("AMQ_TEST_B1LA_FOREIGN_ONLY", "1")
			}
			switch tc.name {
			case "foreign-marker-before-matching-id":
				t.Setenv("AMQ_TEST_B1LA_FOREIGN_MARKER", "1")
			case "marker-inventory-fails":
				t.Setenv("AMQ_TEST_B1LA_INVENTORY", "fail")
			}
			req := reconcileFixture(t, backend)
			req.HostIdentity = backend.Detect().HostIdentity
			var err error
			req.AMQPath, err = os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			fake := `#!/bin/sh
set -eu
cd "$AMQ_TEST_B1LA_STATE"
die() { printf 'fake tmux refusal: %s\n' "$1" >&2; exit 99; }
nocheck_cmd() { die "untouched command: $*"; }
while [ "$#" -gt 0 ]; do case "$1" in -L|-S) shift 2 ;; *) break ;; esac; done
cmd="${1:-}"; shift || true
case "$cmd" in
 -V) [ "$#" -eq 0 ] || nocheck_cmd "$cmd" "$@"; echo 'tmux 3.8' ;;
 has-session)
  expected="$(cat .session-name 2>/dev/null || true)"
  [ "$#" -eq 2 ] && [ "$1" = "-t" ] || nocheck_cmd "$cmd" "$@"
  [ "$2" = "=$expected" ]
 ;;
 new-session)
  [ "$#" -ge 4 ] && [ "$1" = "-d" ] && [ "$2" = "-P" ] && [ "$3" = "-F" ] && [ "$4" = "#{session_id}|#{window_id}|#{pane_id}" ] || nocheck_cmd "$cmd" "$@"
  session=; nonce=
  while [ "$#" -gt 0 ]; do case "$1" in
   -s) session="$2"; shift 2 ;;
   -e) nonce="${2#AMQ_LAUNCH_NONCE=}"; shift 2 ;;
   *) shift ;;
  esac; done
  count=$(($(cat .creates 2>/dev/null || echo 0)+1))
  echo "$count" > .creates
  printf '%s' "$session" > .session-name
  printf '%s' "$nonce" > .nonce
  printf '$1|@1|%%1\n'
 ;;
 list-sessions)
  [ "$#" -eq 2 ] && [ "$1" = "-F" ] && [ "$2" = "#{session_id}|#{AMQ_LAUNCH_NONCE}" ] || nocheck_cmd "$cmd" "$@"
  if [ "${AMQ_TEST_B1LA_INVENTORY:-}" = fail ]; then printf 'marker read refused\n' >&2; exit 2; fi
  if [ "${AMQ_TEST_B1LA_FOREIGN_MARKER:-}" = 1 ] || [ "${AMQ_TEST_B1LA_FOREIGN_ONLY:-}" = 1 ]; then printf '$9|'; cat .nonce; printf '\n'; fi
  if [ -s .session-name ] && [ "${AMQ_TEST_B1LA_FOREIGN_ONLY:-}" != 1 ]; then printf '$1|'; cat .nonce; printf '\n'; fi
 ;;
 list-windows)
  expected="$(cat .session-name)"
  [ "$#" -eq 4 ] && [ "$1" = "-t" ] && [ "$2" = "=$expected" ] || nocheck_cmd "$cmd" "$@"
  printf '$1|'; cat .session-name; printf '|@1|claude\n'
 ;;
 show-environment)
  expected="$(cat .session-name)"
  [ "$#" -eq 3 ] && [ "$1" = "-t" ] && [ "$2" = "=$expected" ] && [ "$3" = "AMQ_LAUNCH_NONCE" ] || nocheck_cmd "$cmd" "$@"
  printf 'AMQ_LAUNCH_NONCE='; cat .nonce; printf '\n'
 ;;
 list-panes)
  if [ "$#" -eq 4 ] && [ "$1" = "-t" ] && [ "$2" = "@1" ] && [ "$3" = "-F" ]; then printf '%%1\n'; exit 0; fi
  printf '$1|'; cat .session-name; printf '|%%1|claude|'; cat .nonce; printf '\n' ;;
 display-message)
  if [ "$#" -eq 4 ] && [ "$1" = "-p" ] && [ "$2" = "-t" ] && [ "$3" = '%1' ] && [ "$4" = "$AMQ_TEST_B1LA_MARKERS" ]; then printf 'claude|'; cat .nonce; printf '\n'; exit 0; fi
  if [ "$#" -eq 2 ] && [ "$1" = "-p" ] && [ "$2" = "#{pid}|#{start_time}" ]; then printf '%s|1700000000\n' "$AMQ_TEST_B1LA_EPOCH"; exit 0; fi
  [ "$#" -eq 2 ] && [ "$1" = "-p" ] && [ "$2" = "#{pid}" ] || nocheck_cmd "$cmd" "$@"
  printf '%s\n' "$AMQ_TEST_B1LA_EPOCH"
 ;;
 set-option|select-layout) ;;
 switch-client)
  printf '%s\n' "$*" > .focused
  [ "$#" -eq 2 ] && [ "$1" = "-t" ] && [ "$2" = '$1' ] || nocheck_cmd "$cmd" "$@"
 ;;
 kill-pane|kill-session|kill-window) printf "%s\n" "$*" >> .killed; nocheck_cmd "$cmd" "$@" ;;
 *) nocheck_cmd "$cmd" "$@" ;;
esac
`
			if err := os.WriteFile(script, []byte(fake), 0o700); err != nil {
				t.Fatal(err)
			}
			first, err := Reconcile(req)
			if err != nil || first.AggregateCode != 0 || first.Outcome != OutcomeCreated {
				t.Fatalf("first launch result=%+v err=%v", first, err)
			}
			if _, err := LoadJournal(req.Root); !os.IsNotExist(err) {
				t.Fatalf("completed launch left a journal: %v", err)
			}
			ticket, err := LoadExecutionTicket(req.Root, "claude")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = PrepareExecution(req.Root, "claude", ticket.LaunchNonce, ExecutionEnvelope{
				Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable, ProviderExecutable: ticket.ProviderExecutable,
				TargetArgv: ticket.TargetArgv, Execution: ticket.Execution,
			}); err != nil {
				t.Fatal(err)
			}
			second, err := Reconcile(req)
			if err != nil || second.AggregateCode != 0 || second.Outcome != OutcomeAttached {
				t.Fatalf("second launch did not attach: %+v err=%v", second, err)
			}

			if tc.name == "bound-server-epoch-changed" {
				t.Setenv("AMQ_TEST_B1LA_EPOCH", "67890")
			}
			switch tc.live {
			case "session":
				writeFile(t, filepath.Join(stateDir, ".session-name"), "user-renamed-session")
			case "absent":
				for _, name := range []string{".session-name", ".nonce", ".focused"} {
					if err := os.Remove(filepath.Join(stateDir, name)); err != nil && !os.IsNotExist(err) {
						t.Fatal(err)
					}
				}
			}
			bindingBefore, err := os.ReadFile(BindingPath(req.Root.Base()))
			if err != nil {
				t.Fatal(err)
			}
			record, err := LoadBinding(req.Root)
			if err != nil {
				t.Fatal(err)
			}
			_, recordedName, err := parseTmuxSessionResource(record)
			if err != nil {
				t.Fatal(err)
			}
			result, err := Reconcile(req)
			if err != nil {
				t.Fatal(err)
			}
			count, err := os.ReadFile(filepath.Join(stateDir, ".creates"))
			if err != nil {
				t.Fatal(err)
			}

			if tc.action == "recreate" {
				if result.AggregateCode != 0 || result.Outcome != OutcomeCreated || result.Evidence != "" || result.Recovery != nil {
					t.Fatalf("genuine absence result=%+v creates=%q", result, count)
				}
				if strings.TrimSpace(string(count)) != "2" {
					t.Fatalf("genuine absence did not recreate: creates=%q", count)
				}
				replaced, err := LoadBinding(req.Root)
				if err != nil || replaced.LaunchNonce == record.LaunchNonce || replaced.LaunchNonce == ticket.LaunchNonce {
					t.Fatalf("replacement binding=%+v err=%v old nonce=%s", replaced, err, record.LaunchNonce)
				}
				return
			}
			if result.AggregateCode != 6 || result.Outcome != OutcomeActionRequired || result.Reason != "inspect_unknown" || result.Recovery != nil {
				t.Fatalf("renamed bound launch result=%+v creates=%q", result, count)
			}
			wantEvidence := "tmux session $1 carries this launch under another name; rename it back to " + recordedName + " or close it"
			if tc.name == "nonmatching-bound-session-id" {
				const unresolved = "tmux session identity is unresolved; marker inventory does not contain the bound session ID"
				if result.Evidence != unresolved || strings.Contains(result.Evidence, "rename it back") {
					t.Fatalf("nonmatching markers evidence=%q", result.Evidence)
				}
				if closeResult, err := backend.Close(CloseRequest{Binding: record, Root: req.Root}); err != nil || closeResult.Outcome != OutcomeActionRequired || closeResult.Reason != unresolved {
					t.Fatalf("nonmatching markers close=%+v err=%v", closeResult, err)
				}
				return
			}
			if tc.name == "marker-inventory-fails" {
				if !strings.Contains(result.Evidence, "marker read refused") || strings.Contains(result.Evidence, "rename it back") {
					t.Fatalf("failed inventory evidence=%q", result.Evidence)
				}
				if closeResult, err := backend.Close(CloseRequest{Binding: record, Root: req.Root}); err != nil || closeResult.Outcome != OutcomeActionRequired || !strings.Contains(closeResult.Reason, "marker read refused") {
					t.Fatalf("failed inventory close=%+v err=%v", closeResult, err)
				}
				return
			}
			if tc.name == "bound-server-epoch-changed" {
				if result.Evidence != tmuxServerEpochMismatch {
					t.Fatalf("epoch evidence=%q", result.Evidence)
				}
				if closeResult, err := backend.Close(CloseRequest{Binding: record, Root: req.Root}); err != nil || closeResult.Outcome != OutcomeActionRequired || closeResult.Reason != tmuxServerEpochMismatch {
					t.Fatalf("epoch close=%+v err=%v", closeResult, err)
				}
				return
			}
			if result.Evidence != wantEvidence {
				t.Fatalf("reconcile evidence=%q, want %q", result.Evidence, wantEvidence)
			}
			if strings.TrimSpace(string(count)) != "1" {
				t.Fatalf("renamed bound session created again: creates=%q", count)
			}
			bindingAfter, err := os.ReadFile(BindingPath(req.Root.Base()))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(bindingBefore, bindingAfter) {
				t.Fatal("renamed bound session changed the binding")
			}
			if focus, err := backend.Focus(FocusRequest{Binding: record, Root: req.Root}); err != nil || focus.Outcome != OutcomeActionRequired || focus.Reason != wantEvidence {
				t.Fatalf("renamed focus=%+v err=%v", focus, err)
			}
			if closeResult, err := backend.Close(CloseRequest{Binding: record, Root: req.Root}); err != nil || closeResult.Outcome != OutcomeActionRequired || closeResult.Reason != wantEvidence {
				t.Fatalf("renamed close=%+v err=%v", closeResult, err)
			}
			if _, err := os.Stat(JournalPath(req.Root.Base())); !os.IsNotExist(err) {
				t.Fatalf("changed-name hold retained an unexpected intent journal: %v", err)
			}
		})
	}
}
