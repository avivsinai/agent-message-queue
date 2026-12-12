package instruction

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestCaptureLockTimeoutStagesAndNextCaptureIngests(t *testing.T) {
	root, _, _, input := captureFixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	held := make(chan error, 1)
	go func() {
		held <- WithOwnerEvidenceLock(root, func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	input.EventID = "staged-after-lock-timeout"
	input.Words = "exact staged owner words\r\n"
	result, err := CaptureTerminal(root, input)
	if err != nil || !result.Captured || result.Reason != "capture_staged" {
		t.Fatalf("lock-timeout capture = %#v, %v", result, err)
	}
	if _, err := lookupCaptureRecord(root, input.EventID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("staged capture became visible before ingestion: %v", err)
	}
	close(release)
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	next := input
	next.EventID = "capture-after-lock-timeout"
	next.Words = "next owner words"
	next.ObservedAt = next.ObservedAt.Add(time.Second)
	nextResult, err := CaptureTerminal(root, next)
	if err != nil || !nextResult.Captured {
		t.Fatalf("next capture = %#v, %v", nextResult, err)
	}
	for _, tc := range []struct {
		id    string
		words string
	}{{input.EventID, input.Words}, {next.EventID, next.Words}} {
		record, err := lookupCaptureRecord(root, tc.id)
		if err != nil || record.Words != tc.words || !record.Verify().OwnerVerified {
			t.Fatalf("ingested capture %s = %#v, %v", tc.id, record, err)
		}
	}
	entries, err := root.ReadDir(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if len(entry.Name()) >= len(stagedCapturePrefix) && entry.Name()[:len(stagedCapturePrefix)] == stagedCapturePrefix {
			t.Fatalf("staged file remains after successful ingestion: %s", entry.Name())
		}
	}
}

func TestStagedCaptureIngestionRechecksEnabledBinding(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	input.EventID = "staged-binding-recheck"
	input.Words = "binding-checked owner words"
	input.SourceBodySHA256 = Digest(input.Words)
	_, data, reason, err := prepareCaptureMessage(root, cfg, input)
	if err != nil || reason != "" {
		t.Fatalf("prepare capture = %q, %v", reason, err)
	}
	if err := stageCaptureMessage(root, input.EventID, data); err != nil {
		t.Fatal(err)
	}
	writeConfig := func() {
		t.Helper()
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := root.WriteFileAtomic("agents/lead/extensions/instructions", "capture.json", append(raw, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Enabled = false
	writeConfig()
	if err := WithOwnerEvidenceLock(root, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := lookupCaptureRecord(root, input.EventID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled binding ingested staged evidence: %v", err)
	}
	cfg.Enabled = true
	writeConfig()
	if err := WithOwnerEvidenceLock(root, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	record, err := lookupCaptureRecord(root, input.EventID)
	if err != nil || record.Words != input.Words || !record.Verify().OwnerVerified {
		t.Fatalf("re-enabled binding did not ingest exact evidence: %#v, %v", record, err)
	}
}

func TestPublicCleanupKeepsConcurrentCaptureBurst(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 60
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		writeExpiredPruneRecord(t, root, cfg, fmt.Sprintf("cleanup-burst-expired-%03d", i), input.ObservedAt.Add(-time.Hour))
	}
	cleanupDone := make(chan error, 1)
	go func() {
		_, err := PruneCaptures(root, input.ObservedAt, false)
		cleanupDone <- err
	}()
	time.Sleep(50 * time.Millisecond)
	var ids []string
	staged := 0
	for i := 0; i < 20; i++ {
		input.EventID = fmt.Sprintf("cleanup-burst-capture-%02d", i)
		input.Words = "burst owner words " + input.EventID
		input.ObservedAt = input.ObservedAt.Add(time.Millisecond)
		result, err := CaptureTerminal(root, input)
		if err != nil || !result.Captured {
			t.Fatalf("capture %d during cleanup = %#v, %v", i, result, err)
		}
		if result.Reason == "capture_staged" {
			staged++
		}
		ids = append(ids, input.EventID)
	}
	if staged == 0 {
		t.Fatal("captures competed with active cleanup instead of staging")
	}
	if err := <-cleanupDone; err != nil {
		t.Fatal(err)
	}
	input.EventID = "cleanup-burst-final-capture"
	input.ObservedAt = input.ObservedAt.Add(time.Millisecond)
	if _, err := CaptureTerminal(root, input); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := lookupCaptureRecord(root, id); err != nil {
			t.Fatalf("capture %s was lost during cleanup: %v", id, err)
		}
	}
	for i := 0; i < 200; i++ {
		id := fmt.Sprintf("cleanup-burst-expired-%03d", i)
		if _, err := lookupCaptureRecord(root, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expired record %s remains after cleanup: %v", id, err)
		}
	}
}
