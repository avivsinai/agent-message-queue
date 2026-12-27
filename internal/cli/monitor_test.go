package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/receipt"
	"github.com/fsnotify/fsnotify"
)

func TestMonitor_ExistingMessages(t *testing.T) {
	root := t.TempDir()
	agent := "alice"

	// Initialize mailbox
	if err := fsq.EnsureAgentDirs(root, agent); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}

	// Create a test message with co-op fields
	now := time.Now()
	id, _ := format.NewMessageID(now)
	msg := format.Message{
		Header: format.Header{
			Schema:   format.CurrentSchema,
			ID:       id,
			From:     "bob",
			To:       []string{agent},
			Thread:   "p2p/alice__bob",
			Subject:  "Test review",
			Created:  now.UTC().Format(time.RFC3339Nano),
			Priority: format.PriorityUrgent,
			Kind:     format.KindReviewRequest,
			Labels:   []string{"test", "urgent"},
		},
		Body: "Please review this.",
	}
	data, _ := msg.Marshal()
	filename := id + ".md"
	if _, err := deliverToInboxesForTest(t, root, []string{agent}, filename, data); err != nil {
		t.Fatalf("DeliverToInboxes: %v", err)
	}

	// Run monitor (should drain existing and exit)
	output, err := captureEnvStdout(t, func() error {
		return runMonitor([]string{
			"--me", agent,
			"--root", root,
			"--json",
			"--timeout", "1s",
			"--include-body",
		})
	})
	if err != nil {
		t.Fatalf("runMonitor: %v", err)
	}

	// Review found monitor inherited the drain command's presence refresh.
	if _, err := os.Stat(filepath.Join(fsq.AgentBase(root, agent), "presence.json")); !os.IsNotExist(err) {
		t.Fatalf("monitor changed presence or failed to inspect it: %v", err)
	}
	// Parse JSON
	var result monitorResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("parse output: %v\noutput: %s", err, output)
	}

	// Verify result
	if result.Event != "messages" {
		t.Errorf("expected event=messages, got %s", result.Event)
	}
	if result.WatchEvent != "existing" {
		t.Errorf("expected watch_event=existing, got %s", result.WatchEvent)
	}
	if result.Count != 1 {
		t.Errorf("expected count=1, got %d", result.Count)
	}
	if len(result.Drained) != 1 {
		t.Fatalf("expected 1 drained item, got %d", len(result.Drained))
	}

	item := result.Drained[0]
	if item.Priority != format.PriorityUrgent {
		t.Errorf("expected priority=urgent, got %s", item.Priority)
	}
	if item.Kind != format.KindReviewRequest {
		t.Errorf("expected kind=review_request, got %s", item.Kind)
	}
	if len(item.Labels) != 2 {
		t.Errorf("expected 2 labels, got %d", len(item.Labels))
	}
	if item.Body != "Please review this.\n" {
		t.Errorf("unexpected body: %q", item.Body)
	}

	// Verify message moved to cur
	curPath := filepath.Join(fsq.AgentInboxCur(root, agent), filename)
	if _, err := os.Stat(curPath); os.IsNotExist(err) {
		t.Error("message not moved to cur")
	}

	receipts, err := receipt.List(root, agent, receipt.ListFilter{
		MsgID: id,
		Stage: receipt.StageDrained,
	})
	if err != nil {
		t.Fatalf("receipt.List: %v", err)
	}
	if len(receipts) != 1 {
		t.Fatalf("expected 1 drained receipt, got %d", len(receipts))
	}
}

func TestMonitor_PeekDoesNotDrain(t *testing.T) {
	root := t.TempDir()
	agent := "alice"

	// Initialize mailbox
	if err := fsq.EnsureAgentDirs(root, agent); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}

	// Create a test message
	now := time.Now()
	id, _ := format.NewMessageID(now)
	msg := format.Message{
		Header: format.Header{
			Schema:  format.CurrentSchema,
			ID:      id,
			From:    "bob",
			To:      []string{agent},
			Thread:  "p2p/alice__bob",
			Subject: "Peek test",
			Created: now.UTC().Format(time.RFC3339Nano),
		},
		Body: "Peek only.",
	}
	data, _ := msg.Marshal()
	filename := id + ".md"
	if _, err := deliverToInboxesForTest(t, root, []string{agent}, filename, data); err != nil {
		t.Fatalf("DeliverToInboxes: %v", err)
	}

	// Run monitor in peek mode (should NOT drain)
	output, err := captureEnvStdout(t, func() error {
		return runMonitor([]string{
			"--me", agent,
			"--root", root,
			"--json",
			"--include-body",
			"--peek",
		})
	})
	if err != nil {
		t.Fatalf("runMonitor: %v", err)
	}

	// Parse JSON
	var result monitorResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("parse output: %v\noutput: %s", err, output)
	}

	if result.Event != "messages" {
		t.Errorf("expected event=messages, got %s", result.Event)
	}
	if result.Mode != "peek" {
		t.Errorf("expected mode=peek, got %s", result.Mode)
	}
	if len(result.Drained) != 1 {
		t.Fatalf("expected 1 item, got %d", len(result.Drained))
	}
	item := result.Drained[0]
	if item.MovedToCur {
		t.Errorf("expected moved_to_cur=false in peek mode")
	}
	// Verify message still in new
	newPath := filepath.Join(fsq.AgentInboxNew(root, agent), filename)
	if _, err := os.Stat(newPath); os.IsNotExist(err) {
		t.Error("message not found in new after peek")
	}

	// Verify message not moved to cur
	curPath := filepath.Join(fsq.AgentInboxCur(root, agent), filename)
	if _, err := os.Stat(curPath); err == nil {
		t.Error("message should not be moved to cur in peek mode")
	}

	receipts, err := receipt.List(root, agent, receipt.ListFilter{MsgID: id})
	if err != nil {
		t.Fatalf("receipt.List: %v", err)
	}
	if len(receipts) != 0 {
		t.Fatalf("expected no receipts in peek mode, got %d", len(receipts))
	}
}

func TestMonitor_Timeout(t *testing.T) {
	root := t.TempDir()
	agent := "alice"

	if err := fsq.EnsureAgentDirs(root, agent); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}

	// Run monitor with short timeout (no messages)
	output, err := captureEnvStdout(t, func() error {
		return runMonitor([]string{
			"--me", agent,
			"--root", root,
			"--json",
			"--timeout", "100ms",
			"--poll",
		})
	})

	// Timeout now returns an error with ExitTimeout code
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if GetExitCode(err) != ExitTimeout {
		t.Errorf("expected ExitTimeout (%d), got %d", ExitTimeout, GetExitCode(err))
	}

	// Parse JSON
	var result monitorResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("parse output: %v\noutput: %s", err, output)
	}

	// Verify timeout result
	if result.Event != "timeout" {
		t.Errorf("expected event=timeout, got %s", result.Event)
	}
	if result.Count != 0 {
		t.Errorf("expected count=0, got %d", result.Count)
	}
}

// Regression moved from deleted watch_test.go (PR #2844 r1 finding 5):
// monitor's fsnotify and poll idle loops must reject a delivery root swapped
// out while idle instead of accepting messages from the replacement root.
func TestMonitorWaitRejectsReplacementRootWhileIdle(t *testing.T) {
	for _, poll := range []bool{true, false} {
		name := "fsnotify"
		if poll {
			name = "poll"
		}
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			active := filepath.Join(parent, "active")
			replacement := filepath.Join(parent, "replacement")
			displaced := filepath.Join(parent, "displaced")
			for _, root := range []string{active, replacement} {
				for _, agent := range []string{"alice", "bob"} {
					if err := fsq.EnsureAgentDirs(root, agent); err != nil {
						t.Fatalf("EnsureAgentDirs(%s,%s): %v", root, agent, err)
					}
				}
			}
			deliverGuardMessage(t, replacement, "alice", "replacement-message")

			identity, err := fsq.SnapshotDeliveryRoot(active)
			if err != nil {
				t.Fatalf("SnapshotDeliveryRoot: %v", err)
			}
			deliveryRoot, err := fsq.OpenDeliveryRoot(active, identity)
			if err != nil {
				t.Fatalf("OpenDeliveryRoot: %v", err)
			}
			defer func() { _ = deliveryRoot.Close() }()

			inboxNew := fsq.MailboxRootRelativePath("alice", fsq.MailboxInboxNew)
			ready := make(chan struct{})
			resume := make(chan struct{})
			var once sync.Once
			hasMessages := func() (bool, error) {
				found, err := hasMessageFilesDeliveryRoot(deliveryRoot, inboxNew)
				once.Do(func() {
					close(ready)
					<-resume
				})
				return found, err
			}
			revalidate := func() error {
				return deliveryRoot.VerifyBase()
			}

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			errCh := make(chan error, 1)
			go func() {
				var watchErr error
				if poll {
					_, watchErr = monitorWithPollingProbe(ctx, hasMessages, revalidate)
				} else {
					_, watchErr = monitorWithFsnotifyProbe(ctx, deliveryRoot.DisplayPath(inboxNew), hasMessages, revalidate, 0, subscribeMonitor)
				}
				errCh <- watchErr
			}()

			select {
			case <-ready:
			case monitorErr := <-errCh:
				t.Fatalf("monitor returned before idle swap: %v", monitorErr)
			case <-time.After(2 * time.Second):
				t.Fatal("monitor did not finish its initial empty scan")
			}
			if err := os.Rename(active, displaced); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(replacement, active); err != nil {
				t.Fatal(err)
			}
			close(resume)

			var monitorErr error
			select {
			case monitorErr = <-errCh:
			case <-time.After(3 * time.Second):
				t.Fatal("monitor did not detect replacement root")
			}
			if monitorErr == nil || !strings.Contains(monitorErr.Error(), "delivery root changed after authorization") {
				t.Fatalf("monitor error = %v, want replacement-root refusal", monitorErr)
			}
		})
	}
}

func TestMonitorRecoveryBoundsIdleScans(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		var attempts []time.Duration
		start := time.Now()
		scans := 0
		_, err := monitorWithFsnotifyProbe(ctx, "inbox", func() (bool, error) { scans++; return false, nil }, func() error { return nil }, 2*time.Second, func(string) (monitorSubscription, error) {
			attempts = append(attempts, time.Since(start))
			return monitorSubscription{}, os.ErrInvalid
		})
		want := []time.Duration{0, 500 * time.Millisecond, 1500 * time.Millisecond, 3500 * time.Millisecond, 5500 * time.Millisecond, 7500 * time.Millisecond}
		// One scan follows each attempt, and one more precedes the timeout.
		if !errors.Is(err, context.DeadlineExceeded) || scans != len(want)+1 || len(attempts) != len(want) || time.Since(start) != 8*time.Second {
			t.Fatalf("attempts %v scans %d err %v", attempts, scans, err)
		}
		for i, d := range want {
			if attempts[i] != d {
				t.Fatalf("attempts %v want %v", attempts, want)
			}
		}
	})
}

func TestMonitorRecoveryRestoresNotifications(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		opened, closed, scans := 0, 0, 0
		subscribe := func(string) (monitorSubscription, error) {
			if opened != closed {
				t.Fatal("previous watcher still open")
			}
			opened++
			events := make(chan fsnotify.Event, 1)
			failures := make(chan error, 1)
			if opened == 1 {
				failures <- fsnotify.ErrEventOverflow
			} else {
				events <- fsnotify.Event{Name: "inbox/item", Op: fsnotify.Create}
			}
			return monitorSubscription{events, failures, func() error { closed++; return nil }}, nil
		}
		event, err := monitorWithFsnotifyProbe(ctx, "inbox", func() (bool, error) { scans++; return scans == 4, nil }, func() error { return nil }, time.Second, subscribe)
		if err != nil || event != "new_message" || opened != 2 || closed != 2 {
			t.Fatalf("event %q opened %d closed %d err %v", event, opened, closed, err)
		}
	})
}

// Regression (review of PR #2973): the delay kept growing over failures that
// were hours apart, although the watch worked in between.
func TestMonitorRecoveryRestartsBackoffAfterHealthyWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const recoverMax = time.Minute
		lifetimes := []time.Duration{time.Hour, recoverMax, 0, 0}
		want := []time.Duration{500 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second}
		var delays []time.Duration
		var failedAt time.Time
		opened := 0
		subscribe := func(string) (monitorSubscription, error) {
			if opened > 0 {
				delays = append(delays, time.Since(failedAt))
			}
			failures := make(chan error, 1)
			if opened < len(lifetimes) {
				time.AfterFunc(lifetimes[opened], func() {
					failedAt = time.Now()
					failures <- fsnotify.ErrEventOverflow
				})
			}
			opened++
			return monitorSubscription{nil, failures, func() error { return nil }}, nil
		}
		event, err := monitorWithFsnotifyProbe(t.Context(), "inbox", func() (bool, error) { return opened > len(lifetimes), nil }, func() error { return nil }, recoverMax, subscribe)
		if err != nil || event != "existing" || !slices.Equal(delays, want) {
			t.Fatalf("event %q delays %v want %v err %v", event, delays, want, err)
		}
	})
}

// Regression (review of PR #2973): a message that arrived during the last
// delay stayed in the inbox while monitor reported a timeout.
func TestMonitorRecoveryLooksOnceMoreBeforeTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 14*time.Second)
		defer cancel()
		event, err := monitorWithFsnotifyProbe(ctx, "inbox", func() (bool, error) { return time.Since(start) >= 8500*time.Millisecond, nil }, func() error { return nil }, time.Minute, func(string) (monitorSubscription, error) {
			return monitorSubscription{}, os.ErrInvalid
		})
		if err != nil || event != "existing" || time.Since(start) != 14*time.Second {
			t.Fatalf("event %q elapsed %s err %v", event, time.Since(start), err)
		}
	})
}

func TestMonitorRecoveryStopsOnContextChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		attempts := 0
		_, err := monitorWithFsnotifyProbe(t.Context(), "inbox", func() (bool, error) { return false, nil }, func() error {
			if time.Since(start) >= time.Second {
				return os.ErrPermission
			}
			return nil
		}, time.Minute, func(string) (monitorSubscription, error) { attempts++; return monitorSubscription{}, os.ErrPermission })
		if !errors.Is(err, os.ErrPermission) || attempts != 2 || time.Since(start) != time.Second {
			t.Fatalf("attempts %d elapsed %s err %v", attempts, time.Since(start), err)
		}
	})
}
