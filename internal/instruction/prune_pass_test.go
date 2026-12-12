package instruction

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func writeExpiredPruneRecord(t *testing.T, root *fsq.DeliveryRoot, cfg CaptureConfig, id string, at time.Time) {
	t.Helper()
	words := "expired owner words " + id
	proof := Capture{Schema: CaptureSchema, Type: captureType, CapturedAt: at.UTC().Format(time.RFC3339Nano), BodySHA256: Digest(words),
		Source: Source{Channel: ChannelTerminal, Harness: "pi", NativeSession: cfg.NativeSession, Seat: cfg.Seat,
			RootNamespace: root.Base(), TargetID: cfg.TargetID, Instance: cfg.Instance, EventID: id, Method: "input.interactive"}}
	msg := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: thread.HumanHandle,
		To: []string{thread.HumanHandle}, Thread: CaptureThread, Created: proof.CapturedAt, Kind: format.KindEvent,
		Priority: format.PriorityLow, Context: map[string]any{CaptureContext: proof}}, Body: words}
	data, err := msg.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), id+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCapturePrunePassConvergesExpiredBacklog(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 60
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("expired-%02d", i)
		writeExpiredPruneRecord(t, root, cfg, id, input.ObservedAt.Add(-time.Hour))
	}
	input.EventID = "new-capture-after-backlog"
	input.Words = "new owner words"
	input.ObservedAt = input.ObservedAt.Add(time.Second)
	result, err := CaptureTerminal(root, input)
	if err != nil || !result.Captured {
		t.Fatalf("capture after backlog = %#v, %v", result, err)
	}
	// Complete the pass without a wall-clock budget. This assertion must kill
	// a stop-after-one mutant deterministically on fast and loaded machines.
	if _, err := pruneEvidenceBatch(root, input.Seat, input.ObservedAt, "", false, false, nil, 0, func(commit func() error) error {
		return withOwnerEvidenceReadLock(root, captureLockWait, commit)
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := Lookup(root, root.Base(), fmt.Sprintf("expired-%02d", i)); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expired record %d survived one capture pass: %v", i, err)
		}
	}
	if _, err := Lookup(root, root.Base(), input.EventID); err != nil {
		t.Fatalf("new capture missing after convergence: %v", err)
	}
}

func TestCaptureHousekeepingBudgetDefersPruning(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 60
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("budget-expired-%02d", i)
		writeExpiredPruneRecord(t, root, cfg, id, input.ObservedAt.Add(-time.Hour))
	}
	input.EventID = "new-capture-with-spent-budget"
	input.Words = "durable owner words"
	result, err := captureTerminalWithPruneBudget(root, input, time.Nanosecond)
	if err != nil || !result.Captured || result.Pruned != 0 {
		t.Fatalf("capture with spent budget = %#v, %v", result, err)
	}
	if _, err := lookupCaptureRecord(root, input.EventID); err != nil {
		t.Fatalf("durable capture is missing: %v", err)
	}
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("budget-expired-%02d", i)
		if _, err := lookupCaptureRecord(root, id); err != nil {
			t.Fatalf("expired record %s was pruned after the budget: %v", id, err)
		}
	}
}

func TestPruneDryRunDoesNotSelectStagedCopy(t *testing.T) {
	root, cfg, input, inbox, sent, data := duplicatePruneFixture(t)
	stage := filepath.Join(filepath.Dir(sent), pruneStageName(filepath.Base(sent)))
	if _, err := root.WriteFileAtomic(filepath.Dir(stage), filepath.Base(stage), data, 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := pruneEvidence(root, cfg, input.ObservedAt.Add(2*time.Second), "", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || paths[0] != inbox || paths[1] != sent {
		t.Fatalf("dry run selected staged evidence: %v", paths)
	}
}

func TestPublicCleanupPrunesEveryRecordID(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 60
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"cleanup-a", "cleanup-b", "cleanup-c"} {
		writeExpiredPruneRecord(t, root, cfg, id, input.ObservedAt.Add(-time.Hour))
	}
	paths, err := PruneCaptures(root, input.ObservedAt, false)
	if err != nil || len(paths) != 3 {
		t.Fatalf("public cleanup = %v, %v", paths, err)
	}
	for _, id := range []string{"cleanup-a", "cleanup-b", "cleanup-c"} {
		if _, err := Lookup(root, root.Base(), id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("cleanup stopped before %s: %v", id, err)
		}
	}
}

func TestPrunePassContinuesAfterRecordFailure(t *testing.T) {
	root, cfg, input, _, _, _ := duplicatePruneFixture(t)
	cfg.MaxAgeSeconds = 60
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	bID := "expired-record-b"
	writeExpiredPruneRecord(t, root, cfg, bID, input.ObservedAt.Add(-time.Hour))
	aID := input.EventID
	injected := errors.New("record A removal failed")
	oldHook := pruneEvidenceRemoveHook
	pruneEvidenceRemoveHook = func(_ *fsq.DeliveryRoot, stagedName string, _ int, remove func() error) error {
		if strings.Contains(stagedName, aID) {
			return injected
		}
		return remove()
	}
	t.Cleanup(func() { pruneEvidenceRemoveHook = oldHook })
	var logs bytes.Buffer
	oldWriter := retentionLogger.Writer()
	retentionLogger.SetOutput(&logs)
	t.Cleanup(func() { retentionLogger.SetOutput(oldWriter) })
	input.EventID = "new-capture-after-record-failure"
	input.Words = "new owner words"
	input.ObservedAt = input.ObservedAt.Add(2 * time.Hour)
	result, err := CaptureTerminal(root, input)
	if err != nil || !result.Captured {
		t.Fatalf("capture after record failure = %#v, %v", result, err)
	}
	if _, err := Lookup(root, root.Base(), bID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("record A blocked record B: %v", err)
	}
	if got := strings.Count(logs.String(), "retention prune of "); got != 1 {
		t.Fatalf("failing record logged %d times, want once", got)
	}
}

func TestPublicCleanupReportsRemovedPathsOnLaterRecordError(t *testing.T) {
	root, cfg, input, _, _, _ := duplicatePruneFixture(t)
	cfg.MaxAgeSeconds = 60
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	failedID := "expired-record-fails-after-another"
	writeExpiredPruneRecord(t, root, cfg, failedID, input.ObservedAt.Add(-time.Hour))
	oldHook := pruneEvidenceRemoveHook
	pruneEvidenceRemoveHook = func(_ *fsq.DeliveryRoot, stagedName string, _ int, remove func() error) error {
		if strings.Contains(stagedName, failedID) {
			return errors.New("injected later record failure")
		}
		return remove()
	}
	t.Cleanup(func() { pruneEvidenceRemoveHook = oldHook })
	paths, err := PruneCaptures(root, input.ObservedAt.Add(2*time.Hour), false)
	if err == nil || !strings.Contains(err.Error(), failedID) {
		t.Fatalf("later record error = %v", err)
	}
	if len(paths) != 2 {
		t.Fatalf("successful record copies were dropped from the result: %v", paths)
	}
	if _, err := lookupCaptureRecord(root, input.EventID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("successful record remains: %v", err)
	}
	if _, err := lookupCaptureRecord(root, failedID); err != nil {
		t.Fatalf("failed record was not retained: %v", err)
	}
}

func TestPrunePassRemovesExpiredParkedConflictWithoutOriginal(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	directory := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	name := ".amq-prune-orphan.md.conflict-0123456789abcdef"
	if _, err := root.WriteFileAtomic(directory, name, []byte("expired owner words"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, name)
	old := input.ObservedAt.Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(root.Base(), path), old, old); err != nil {
		t.Fatal(err)
	}
	paths, err := PruneCaptures(root, input.ObservedAt, false)
	if err != nil || len(paths) != 1 || paths[0] != filepath.Join(root.Base(), path) {
		t.Fatalf("expired conflict cleanup = %v, %v", paths, err)
	}
	if _, err := root.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired conflict remains: %v", err)
	}
}
