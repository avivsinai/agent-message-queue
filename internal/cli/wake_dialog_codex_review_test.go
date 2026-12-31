//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// Regression for #3229: a Codex seat that reviews its own permission
// requests was reported as waiting for a person until the turn ended. The
// report now needs a request that did not move on inside the reviewer's
// time; the wake's hold stays in every row.
func TestCodexSelfReviewedRequestWaitsForAPersonOnlyWhenNothingMoves(t *testing.T) {
	const (
		execCall = `{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"c1","name":"exec","input":"x"}}`
		sideCall = `{"type":"response_item","payload":{"type":"function_call","call_id":"c2","name":"shell","arguments":"{}"}}`
		done     = `{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":[{"type":"input_text","text":"Script completed\nWall time 1.0 seconds\nOutput:\n"}]}}`
		yielded  = `{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":[{"type":"input_text","text":"Script running with cell ID 7\nWall time 10.0 seconds\nOutput:\n"}]}}`
		waitCall = `{"type":"response_item","payload":{"type":"function_call","call_id":"c3","name":"wait","arguments":"{\"cell_id\":\"7\"}"}}`
		waitDone = `{"type":"response_item","payload":{"type":"function_call_output","call_id":"c3","output":[{"type":"input_text","text":"Script completed\nWall time 1.0 seconds\nOutput:\n"}]}}`

		reviewing = "Codex is set to review this request itself."
		stalled   = "Codex is set to review this request itself, but nothing moved for 3 min; look at the terminal."
		person    = "Check the seat's terminal and resolve any pending prompt."
	)
	for _, tc := range []struct {
		name, reviewer string
		before, after  []string
		age            time.Duration
		remove         bool
		state, action  string
	}{
		{"moved on", "auto_review", []string{execCall}, []string{done}, 3 * time.Minute, false, dialogStateNone, reviewing},
		{"moved on after a yield", "auto_review", []string{execCall}, []string{yielded, waitCall, waitDone}, 3 * time.Minute, false, dialogStateNone, reviewing},
		{"not moved on, young", "guardian_subagent", []string{execCall}, nil, 30 * time.Second, false, dialogStateNone, reviewing},
		{"not moved on, old", "auto_review", []string{execCall}, nil, 3 * time.Minute, false, dialogStateOpen, stalled},
		{"another parallel call can have asked", "auto_review", []string{execCall, sideCall}, []string{done}, 3 * time.Minute, false, dialogStateOpen, stalled},
		{"the script that asked still runs", "auto_review", []string{execCall}, []string{yielded}, 3 * time.Minute, false, dialogStateOpen, stalled},
		{"a person reviews", "user", []string{execCall}, []string{done}, 30 * time.Second, false, dialogStateOpen, person},
		{"session file unreadable", "auto_review", []string{execCall}, nil, 30 * time.Second, true, dialogStateOpen, person},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			setOptionalEnv(t, "CODEX_THREAD_ID", "", false)
			root := filepath.Join(t.TempDir(), "root")
			if err := os.MkdirAll(fsq.AgentBase(root, "codex"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv(envMe, "codex")
			t.Setenv(envRoot, root)
			session := filepath.Join(t.TempDir(), "rollout.jsonl")
			write := func(lines ...string) {
				t.Helper()
				file, err := os.OpenFile(session, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				for _, line := range lines {
					if _, err := file.WriteString(line + "\n"); err != nil {
						t.Fatal(err)
					}
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			}
			write(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t-1"}}`,
				`{"type":"turn_context","payload":{"turn_id":"t-1","approvals_reviewer":"`+tc.reviewer+`"}}`)
			write(tc.before...)
			input, err := json.Marshal(map[string]any{
				"hook_event_name": "PermissionRequest", "session_id": "01a165af-5f6d-7270-bb60-671490b46ea1", "turn_id": "t-1",
				"transcript_path": session, "tool_name": "Bash", "tool_input": map[string]string{"command": "make test"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := runWakeDialog([]string{"--harness", "codex", "open"}, strings.NewReader(string(input))); err != nil {
				t.Fatal(err)
			}
			write(tc.after...)
			if tc.remove {
				if err := os.Remove(session); err != nil {
					t.Fatal(err)
				}
			}

			now := time.Now().Add(tc.age)
			if got := agentDialogState(root, "codex", harness.Codex, now); got.State != tc.state {
				t.Errorf("doctor dialog state = %q, want %q", got.State, tc.state)
			}
			agentDir, err := openExistingWakeAgentDir(root, "codex")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = agentDir.Close() }()
			entries, err := readWakeDialogEntriesInDir(agentDir)
			if err != nil {
				t.Fatal(err)
			}
			hold := inspectWakeDialogEntries(entries, harness.Codex, root, "codex", now, recipientHoldView).delivery
			if hold == nil {
				t.Fatal("the request holds no doorbell")
			}
			if !strings.HasPrefix(hold.Remedy, tc.action+" ") {
				t.Errorf("wake check remedy = %q, want it to start with %q", hold.Remedy, tc.action)
			}
		})
	}
}

// Regression for a review finding on #3229: two threads of one Codex seat
// that asked at the same instant both read the marker before either wrote
// it, and the second write dropped the first thread's request.
func TestCodexApprovalKeepsTheRequestAnotherThreadWritesMeanwhile(t *testing.T) {
	clearSendMailboxTestEnv(t)
	setOptionalEnv(t, "CODEX_THREAD_ID", "", false)
	root := filepath.Join(t.TempDir(), "root")
	base := fsq.AgentBase(root, "codex")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "codex")
	t.Setenv(envRoot, root)
	sessions := t.TempDir()
	open := func(thread, reviewer string) error {
		session := filepath.Join(sessions, thread+".jsonl")
		if err := os.WriteFile(session, []byte(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"`+thread+`"}}
{"type":"turn_context","payload":{"turn_id":"`+thread+`","approvals_reviewer":"`+reviewer+`"}}
`), 0o600); err != nil {
			return err
		}
		input, err := json.Marshal(map[string]any{
			"hook_event_name": "PermissionRequest", "session_id": "01a165af-5f6d-7270-bb60-671490b46ea1", "turn_id": thread,
			"transcript_path": session, "tool_name": "Bash", "tool_input": map[string]string{"command": "make test"},
		})
		if err != nil {
			return err
		}
		return runWakeDialog([]string{"--harness", "codex", "open"}, strings.NewReader(string(input)))
	}

	// The first thread's marker, installed again below while the second waits.
	marker := filepath.Join(base, wakeDialogFileName)
	if err := open("asks-a-person", "user"); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	agentDir, err := openExistingWakeAgentDir(root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	second := make(chan error, 1)
	if err := agentDir.withFD(func(dirfd int) error {
		return withWakeDialogMarkerLock(dirfd, func() error {
			go func() { second <- open("reviews-itself", "auto_review") }()
			// Its temp file shows that the second hook is at the marker lock.
			for deadline := time.Now().Add(4 * time.Second); ; time.Sleep(time.Millisecond) {
				temps, err := filepath.Glob(marker + ".tmp.*")
				if err != nil {
					return err
				}
				if len(temps) > 0 {
					return os.WriteFile(marker, first, 0o600)
				}
				if time.Now().After(deadline) {
					return errors.New("the second hook did not reach the marker lock")
				}
			}
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if got := agentDialogState(root, "codex", harness.Codex, time.Now()); got.State != dialogStateOpen {
		t.Fatalf("doctor dialog state = %q, want %q: the first thread waits for a person", got.State, dialogStateOpen)
	}
}
