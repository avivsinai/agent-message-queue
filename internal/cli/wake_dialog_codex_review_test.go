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
// time; the wake's hold stays in every row. The rows with an earlier request
// and the clock row are review findings on #3229: a pending request stayed
// hidden once another one of its thread followed, or once the clock went back.
func TestCodexSelfReviewedRequestWaitsForAPersonOnlyWhenNothingMoves(t *testing.T) {
	const (
		execCall = `{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"c1","name":"exec","input":"x"}}`
		sideCall = `{"type":"response_item","payload":{"type":"function_call","call_id":"c2","name":"shell","arguments":"{}"}}`
		done     = `{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":[{"type":"input_text","text":"Script completed\nWall time 1.0 seconds\nOutput:\n"}]}}`
		yielded  = `{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":[{"type":"input_text","text":"Script running with cell ID 7\nWall time 10.0 seconds\nOutput:\n"}]}}`
		sideDone = `{"type":"response_item","payload":{"type":"function_call_output","call_id":"c2","output":"ok"}}`
		waitCall = `{"type":"response_item","payload":{"type":"function_call","call_id":"c3","name":"wait","arguments":"{\"cell_id\":\"7\"}"}}`
		waitDone = `{"type":"response_item","payload":{"type":"function_call_output","call_id":"c3","output":[{"type":"input_text","text":"Script completed\nWall time 1.0 seconds\nOutput:\n"}]}}`

		reviewing = "Codex is set to review this request itself."
		stalled   = "Codex is set to review this request itself, but nothing moved for 3 min; look at the terminal."
		person    = "Check the seat's terminal and resolve any pending prompt."
	)
	// earlierRequest is a request of the same thread that opened gap before the
	// row's own; lines reach the session file between the two. turn and
	// ownTurn are the turns that the two name. The session is in t-1; t-0 is
	// an ended turn whose script still runs.
	type earlierRequest struct {
		turn        string
		ownTurn     string
		description string
		gap         time.Duration
		lines       []string
	}
	for _, tc := range []struct {
		name, reviewer string
		before, after  []string
		age            time.Duration
		remove         bool
		state, action  string
		earlier        *earlierRequest
	}{
		{"moved on", "auto_review", []string{execCall}, []string{done}, 3 * time.Minute, false, dialogStateNone, reviewing, nil},
		{"moved on after a yield", "auto_review", []string{execCall}, []string{yielded, waitCall, waitDone}, 3 * time.Minute, false, dialogStateNone, reviewing, nil},
		{"not moved on, young", "guardian_subagent", []string{execCall}, nil, 30 * time.Second, false, dialogStateNone, reviewing, nil},
		{"not moved on, old", "auto_review", []string{execCall}, nil, 3 * time.Minute, false, dialogStateOpen, stalled, nil},
		{"another parallel call can have asked", "auto_review", []string{execCall, sideCall}, []string{done}, 3 * time.Minute, false, dialogStateOpen, stalled, nil},
		{"the script that asked still runs", "auto_review", []string{execCall}, []string{yielded}, 3 * time.Minute, false, dialogStateOpen, stalled, nil},
		{"a person reviews", "user", []string{execCall}, []string{done}, 30 * time.Second, false, dialogStateOpen, person, nil},
		{"session file unreadable", "auto_review", []string{execCall}, nil, 30 * time.Second, true, dialogStateOpen, person, nil},
		{"the clock was set back", "auto_review", []string{execCall}, nil, -time.Hour, false, dialogStateOpen, person, nil},
		{"a network request outlives its call", "auto_review", []string{execCall}, []string{sideDone}, 3 * time.Minute, false, dialogStateOpen, stalled,
			&earlierRequest{"t-1", "t-1", "network-access https://example.com:443", 0, []string{done, sideCall}}},
		{"a script waits while later requests are reviewed", "auto_review", []string{execCall}, []string{sideDone}, 100 * time.Second, false, dialogStateOpen, stalled,
			&earlierRequest{"t-1", "t-1", "", 100 * time.Second, []string{yielded, sideCall}}},
		{"a script of an ended turn waits, then a request is reviewed", "auto_review", nil, []string{sideDone}, 3 * time.Minute, false, dialogStateOpen, stalled,
			&earlierRequest{"t-0", "t-1", "", 0, []string{sideCall}}},
		{"a request waits, then a script of an ended turn asks", "auto_review", []string{sideCall}, nil, 100 * time.Second, false, dialogStateOpen, stalled,
			&earlierRequest{"t-1", "t-0", "", 100 * time.Second, nil}},
		{"a request with no known reviewer waits, then a request is reviewed", "auto_review", []string{execCall}, nil, 30 * time.Second, false, dialogStateOpen, person,
			&earlierRequest{"t-unread", "t-1", "", 0, nil}},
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
			startTurn := func(turn string) {
				t.Helper()
				write(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"`+turn+`"}}`,
					`{"type":"turn_context","payload":{"turn_id":"`+turn+`","approvals_reviewer":"`+tc.reviewer+`"}}`)
			}
			earlier, ownTurn := tc.earlier, "t-1"
			if earlier != nil {
				ownTurn = earlier.ownTurn
				if earlier.turn == "t-0" || ownTurn == "t-0" {
					startTurn("t-0")
					write(execCall, yielded)
				}
			}
			startTurn("t-1")
			write(tc.before...)
			marker := filepath.Join(fsq.AgentBase(root, "codex"), wakeDialogFileName)
			open := func(turn, description string) {
				t.Helper()
				input, err := json.Marshal(map[string]any{
					"hook_event_name": "PermissionRequest", "session_id": "01a165af-5f6d-7270-bb60-671490b46ea1", "turn_id": turn,
					"transcript_path": session, "tool_name": "Bash", "tool_input": map[string]string{"command": "make test", "description": description},
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := runWakeDialog([]string{"--harness", "codex", "open"}, strings.NewReader(string(input))); err != nil {
					t.Fatal(err)
				}
			}
			if earlier != nil {
				open(earlier.turn, earlier.description)
				ageCodexMarker(t, marker, earlier.gap)
				write(earlier.lines...)
			}
			open(ownTurn, "")
			write(tc.after...)
			if tc.remove {
				if err := os.Remove(session); err != nil {
					t.Fatal(err)
				}
			}

			now := time.Now().Add(tc.age)
			if tc.age < 0 {
				// Another thread's request wrote the marker again since.
				if err := os.Chtimes(marker, now, now); err != nil {
					t.Fatal(err)
				}
			}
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

// ageCodexMarker moves every opening time in the marker back by age.
func ageCodexMarker(t *testing.T, path string, age time.Duration) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var marker wakeDialogMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		t.Fatal(err)
	}
	back := func(at string) string {
		opened, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		return opened.Add(-age).Format(time.RFC3339)
	}
	marker.OpenedAt = back(marker.OpenedAt)
	for i := range marker.Approvals {
		marker.Approvals[i].OpenedAt = back(marker.Approvals[i].OpenedAt)
	}
	if raw, err = json.Marshal(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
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
