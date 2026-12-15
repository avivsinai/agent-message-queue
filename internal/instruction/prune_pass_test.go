package instruction

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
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
		Source: Source{Channel: ChannelTerminal, Harness: cfg.Harness, NativeSession: cfg.NativeSession, Seat: cfg.Seat,
			RootNamespace: root.Base(), TargetID: cfg.TargetID, Instance: cfg.Instance, EventID: id, Method: "UserPromptSubmit"}}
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

func TestPruneBudgetErrorRemainsTyped(t *testing.T) {
	err := ownerHistoryReadError("agents/user/inbox/new", errPruneBudgetExceeded)
	if !errors.Is(err, errPruneBudgetExceeded) {
		t.Fatalf("budget stop lost its type: %v", err)
	}
}

func TestPrunePlanRejectsOversizeRecordBeforeReadingBody(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	writeExpiredPruneRecord(t, root, cfg, "oversize-capture", input.ObservedAt.Add(-time.Hour))
	path := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "oversize-capture.md")
	if err := os.Truncate(filepath.Join(root.Base(), path), 200<<20); err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	paths, err := pruneEvidence(root, cfg, input.ObservedAt, "", true, nil)
	runtime.ReadMemStats(&after)
	if err != nil || len(paths) != 0 {
		t.Fatalf("oversize retention plan = %v, %v", paths, err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated >= 32<<20 {
		t.Fatalf("oversize record allocated %d bytes before rejection", allocated)
	}
	if _, err := root.Stat(path); err != nil {
		t.Fatalf("oversize record was not retained: %v", err)
	}

	root, cfg, input, inbox, sent, _ := duplicatePruneFixture(t)
	if err := os.Truncate(filepath.Join(root.Base(), inbox), 200<<20); err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	runtime.ReadMemStats(&before)
	paths, err = pruneEvidence(root, cfg, input.ObservedAt.Add(2*time.Second), "", false, nil)
	runtime.ReadMemStats(&after)
	if err == nil || len(paths) != 0 {
		t.Fatalf("oversize copy group = %v, %v", paths, err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated >= 32<<20 {
		t.Fatalf("oversize copy allocated %d bytes", allocated)
	}
	for _, path := range []string{inbox, sent} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("oversize copy group lost %s: %v", path, err)
		}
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

func TestCleanupYieldAdmitsWaitingCaptureLock(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 60
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		writeExpiredPruneRecord(t, root, cfg, fmt.Sprintf("yield-expired-%03d", i), input.ObservedAt.Add(-time.Hour))
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	oldHook := pruneEvidenceRemoveHook
	first := true
	pruneEvidenceRemoveHook = func(_ *fsq.DeliveryRoot, _ string, _ int, remove func() error) error {
		if first {
			first = false
			close(entered)
			<-release
		}
		return remove()
	}
	t.Cleanup(func() { pruneEvidenceRemoveHook = oldHook })
	var yieldCalls atomic.Int32
	cleanupDone := make(chan error, 1)
	go func() {
		_, err := pruneCapturesWithYield(root, input.ObservedAt, false, nil, func() {
			yieldCalls.Add(1)
			time.Sleep(200 * time.Millisecond)
		})
		cleanupDone <- err
	}()
	<-entered
	acquired := make(chan error, 1)
	started := time.Now()
	go func() {
		acquired <- withOwnerEvidenceCaptureLock(root, captureLockWait, func() error { return nil })
	}()
	time.Sleep(10 * time.Millisecond)
	close(release)
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatal(err)
		}
		if yieldCalls.Load() == 0 {
			t.Fatal("capture acquired without the cleanup yield running")
		}
		if elapsed := time.Since(started); elapsed > 300*time.Millisecond {
			t.Fatalf("waiting capture acquired after %v, beyond one cleanup slice and yield", elapsed)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("cleanup did not yield to a waiting capture lock")
	}
	if err := <-cleanupDone; err != nil {
		t.Fatal(err)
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
	input.ObservedAt = input.ObservedAt.Add(2 * time.Hour)
	if _, err := PruneCaptures(root, input.ObservedAt, false); err == nil || !strings.Contains(err.Error(), aID) {
		t.Fatalf("unbounded retention error = %v", err)
	}
	if _, err := Lookup(root, root.Base(), bID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("record A blocked record B: %v", err)
	}
	if got := strings.Count(logs.String(), "retention prune of "); got != 1 {
		t.Fatalf("failing record logged %d times, want once", got)
	}
	input.EventID = "new-capture-after-record-failure"
	input.Words = "new owner words"
	result, err := CaptureTerminal(root, input)
	if err != nil || !result.Captured {
		t.Fatalf("capture after record failure = %#v, %v", result, err)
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

func writeExpiredPruneConflict(t *testing.T, root *fsq.DeliveryRoot, cfg CaptureConfig, id string, at time.Time) string {
	t.Helper()
	return writePruneConflict(t, root, cfg, id, "conflicting owner words "+id, "0123456789abcdef", at)
}

func writePruneOwnerOutboxCopy(t *testing.T, root *fsq.DeliveryRoot, id string, raw []byte) string {
	t.Helper()
	path := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), id+".md")
	if _, err := root.WriteFileAtomic(filepath.Dir(path), filepath.Base(path), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writePruneConflict(t *testing.T, root *fsq.DeliveryRoot, cfg CaptureConfig, id, words, token string, at time.Time) string {
	t.Helper()
	proof := Capture{Schema: CaptureSchema, Type: captureType, CapturedAt: at.UTC().Format(time.RFC3339Nano), BodySHA256: Digest(words),
		Source: Source{Channel: ChannelTerminal, Harness: cfg.Harness, NativeSession: cfg.NativeSession, Seat: cfg.Seat,
			RootNamespace: root.Base(), TargetID: cfg.TargetID, Instance: cfg.Instance, EventID: id, Method: "UserPromptSubmit"}}
	msg := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: thread.HumanHandle,
		To: []string{thread.HumanHandle}, Thread: CaptureThread, Created: proof.CapturedAt, Kind: format.KindEvent,
		Priority: format.PriorityLow, Context: map[string]any{CaptureContext: proof}}, Body: words}
	data, err := msg.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	directory := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	name := pruneStagePrefix + id + ".md.conflict-" + token
	if _, err := root.WriteFileAtomic(directory, name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, name)
	if err := os.Chtimes(filepath.Join(root.Base(), path), at, at); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPruneReferenceProtectsParkedConflict(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	conflict := writeExpiredPruneConflict(t, root, cfg, "referenced-parked-conflict", input.ObservedAt.Add(-time.Hour))
	writePruneReference(t, root, "parked-conflict-reference", "referenced-parked-conflict")
	paths, err := pruneEvidence(root, cfg, input.ObservedAt, "", false, nil)
	if err != nil || len(paths) != 0 {
		t.Fatalf("referenced conflict retention = %v, %v", paths, err)
	}
	if _, err := root.Stat(conflict); err != nil {
		t.Fatalf("reference did not protect parked conflict: %v", err)
	}
}

func TestPruneConflictMustMatchVerifiedRecord(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	old := input.ObservedAt.Add(-time.Hour)
	writeExpiredPruneRecord(t, root, cfg, "verified-with-conflict", old)
	conflict := writeExpiredPruneConflict(t, root, cfg, "verified-with-conflict", old)
	visible := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "verified-with-conflict.md")
	paths, err := pruneEvidence(root, cfg, input.ObservedAt, "", false, nil)
	if err == nil {
		t.Error("conflicting copy was deleted with its verified record")
	}
	if len(paths) != 0 {
		t.Errorf("conflicting group reported deleted paths: %v", paths)
	}
	for _, path := range []string{visible, conflict} {
		if _, err := root.Stat(path); err != nil {
			t.Errorf("conflicting group did not preserve %s: %v", path, err)
		}
	}
}

func TestPruneConflictPreviewRequiresProofAndCapturingSeat(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	own := writeExpiredPruneConflict(t, root, cfg, "preview-own-conflict", old)
	visible := writePruneOwnerOutboxCopy(t, root, "preview-own-conflict", readPruneBytes(t, root, own))
	foreignCfg := cfg
	foreignCfg.Seat = "other-seat"
	foreign := writeExpiredPruneConflict(t, root, foreignCfg, "preview-foreign-conflict", old)
	directory := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	invalid := filepath.Join(directory, pruneStagePrefix+"preview-invalid.md.conflict-0123456789abcdef")
	if _, err := root.WriteFileAtomic(directory, filepath.Base(invalid), []byte("not owner evidence"), 0o600); err != nil {
		t.Fatal(err)
	}
	preview, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(preview) != 2 {
		t.Fatalf("conflict preview = %v, want canonical and parked copies, %v", preview, err)
	}
	for _, path := range []string{own, visible} {
		found := false
		for _, approval := range preview {
			found = found || approval.Path == filepath.Join(root.Base(), path)
		}
		if !found {
			t.Errorf("conflict preview omitted %s", path)
		}
	}
	for _, path := range []string{foreign, invalid} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("preview removed unapproved conflict %s: %v", path, err)
		}
	}
}

func TestPruneSelectedCapturesRejectsCopyAddedAfterPreview(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	writeExpiredPruneRecord(t, root, cfg, "copy-added-after-preview", input.ObservedAt.Add(-time.Hour))
	sent := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "copy-added-after-preview.md")
	preview, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(preview) != 1 {
		t.Fatalf("preview = %v, %v", preview, err)
	}
	data := readPruneBytes(t, root, sent)
	inbox := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew), "copy-added-after-preview.md")
	if _, err := root.WriteFileAtomic(filepath.Dir(inbox), filepath.Base(inbox), data, 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := PruneSelectedCaptures(root, input.ObservedAt, preview)
	if err == nil || len(paths) != 0 {
		t.Fatalf("changed approved group = %v, %v", paths, err)
	}
	for _, path := range []string{inbox, sent} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("changed approved group lost %s: %v", path, err)
		}
	}
}

func TestPruneSelectedCapturesRejectsUnverifiableSiblingAfterPreview(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	writeExpiredPruneRecord(t, root, cfg, "unverifiable-sibling", input.ObservedAt.Add(-time.Hour))
	visible := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "unverifiable-sibling.md")
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 1 {
		t.Fatalf("preview = %v, %v", plan, err)
	}
	conflict := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), pruneStagePrefix+"unverifiable-sibling.md.conflict-0123456789abcdef")
	if _, err := root.WriteFileAtomic(filepath.Dir(conflict), filepath.Base(conflict), []byte("---json\n{"), 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err == nil || len(removed) != 0 {
		t.Fatalf("unverifiable sibling cleanup = %v, %v", removed, err)
	}
	for _, path := range []string{visible, conflict} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("unverifiable sibling group lost %s: %v", path, err)
		}
	}
}

func TestPruneSelectedCapturesAssemblesMixedOrdinaryAndParkedGroup(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	parked := writeExpiredPruneConflict(t, root, cfg, "mixed-complete-group", old)
	raw, err := root.ReadFile(parked)
	if err != nil {
		t.Fatal(err)
	}
	visible := writePruneOwnerOutboxCopy(t, root, "mixed-complete-group", raw)
	ordinary := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew), "mixed-complete-group.md")
	if _, err := root.WriteFileAtomic(filepath.Dir(ordinary), filepath.Base(ordinary), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 3 {
		t.Fatalf("mixed-group preview = %v, %v; want ordinary, canonical, and parked paths", plan, err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err != nil || len(removed) != 3 {
		t.Fatalf("mixed-group cleanup = %v, %v", removed, err)
	}
	for _, path := range []string{ordinary, visible, parked} {
		if _, err := root.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("mixed-group member remains at %s: %v", path, err)
		}
	}
}

func TestPruneSelectedCapturesKeepsParkedOnlyGroupNoLongerSelected(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	first := writePruneConflict(t, root, cfg, "parked-unselected", "same verified words", "0123456789abcdef", old)
	second := writePruneConflict(t, root, cfg, "parked-unselected", "same verified words", "fedcba9876543210", old)
	visible := writePruneOwnerOutboxCopy(t, root, "parked-unselected", readPruneBytes(t, root, first))
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 3 {
		t.Fatalf("preview = %v, %v", plan, err)
	}
	cfg.MaxAgeSeconds = int64(365 * 24 * time.Hour / time.Second)
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err == nil || len(removed) != 0 {
		t.Fatalf("cleanup of a group the settings no longer select = %v, %v", removed, err)
	}
	for _, path := range []string{first, second, visible} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("unselected parked group lost %s: %v", path, err)
		}
	}
}

func TestPruneSelectedCapturesChecksOrdinaryAddedToUnselectedParkedGroup(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	parked := writeExpiredPruneConflict(t, root, cfg, "parked-unselected-added-copy", old)
	visible := writePruneOwnerOutboxCopy(t, root, "parked-unselected-added-copy", readPruneBytes(t, root, parked))
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 2 {
		t.Fatalf("preview = %v, %v", plan, err)
	}
	cfg.MaxAgeSeconds = int64(365 * 24 * time.Hour / time.Second)
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	raw := append(readPruneBytes(t, root, parked), []byte("changed ordinary copy\n")...)
	ordinary := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxCur), "parked-unselected-added-copy.md")
	if _, err := root.WriteFileAtomic(filepath.Dir(ordinary), filepath.Base(ordinary), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err == nil || len(removed) != 0 {
		t.Fatalf("cleanup with an added ordinary sibling = %v, %v", removed, err)
	}
	for _, path := range []string{parked, visible, ordinary} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("group with added ordinary sibling lost %s: %v", path, err)
		}
	}
}

func TestPruneKeepsParkedInboxSingletonWithoutOwnerOutboxProof(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	parked := writeExpiredPruneConflict(t, root, cfg, "parked-inbox-only", input.ObservedAt.Add(-time.Hour))
	inbox := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew), filepath.Base(parked))
	if err := root.RenameNoReplace(parked, inbox); err != nil {
		t.Fatal(err)
	}
	paths, err := PruneCaptures(root, input.ObservedAt, false)
	if err == nil || !strings.Contains(err.Error(), inbox) || len(paths) != 0 {
		t.Fatalf("parked inbox-only cleanup = %v, %v; want copy path %s", paths, err, inbox)
	}
	if _, err := root.Stat(inbox); err != nil {
		t.Fatalf("parked inbox-only evidence is gone: %v", err)
	}
}

func TestPruneRejectsFilenameHeaderIDMismatch(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	writeExpiredPruneRecord(t, root, cfg, "filename-group", old)
	visible := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "filename-group.md")
	message, err := format.ReadMessageFileRoot(root, visible)
	if err != nil {
		t.Fatal(err)
	}
	message.Header.ID = "different-header-record"
	raw, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	mismatch := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew), "filename-group.md")
	if _, err := root.WriteFileAtomic(filepath.Dir(mismatch), filepath.Base(mismatch), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := PruneCaptures(root, input.ObservedAt, false)
	if err == nil || len(paths) != 0 {
		t.Fatalf("filename/header mismatch cleanup = %v, %v", paths, err)
	}
	for _, path := range []string{visible, mismatch} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("filename/header mismatch group lost %s: %v", path, err)
		}
	}
}

func TestPruneDoesNotUseOutboxFileNamedForAnotherRecord(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	writeExpiredPruneRecord(t, root, cfg, "header-record", input.ObservedAt.Add(-time.Hour))
	sent := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	misnamed := filepath.Join(sent, "other-file-name.md")
	if err := root.RenameNoReplace(filepath.Join(sent, "header-record.md"), misnamed); err != nil {
		t.Fatal(err)
	}
	parked := filepath.Join(sent, pruneStagePrefix+"header-record.md.conflict-0123456789abcdef")
	if _, err := root.WriteFileAtomic(sent, filepath.Base(parked), readPruneBytes(t, root, misnamed), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := PruneCaptures(root, input.ObservedAt, false)
	if len(paths) != 0 {
		t.Fatalf("a file named for another record became the canonical source: %v, %v", paths, err)
	}
	for _, path := range []string{misnamed, parked} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("misnamed canonical group lost %s: %v", path, err)
		}
	}
}

func TestPruneKeepsOrdinaryGroupWithForeignProject(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	writeExpiredPruneRecord(t, root, cfg, "ordinary-foreign-project", input.ObservedAt.Add(-time.Hour))
	visible := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "ordinary-foreign-project.md")
	message, err := format.ReadMessageFileRoot(root, visible)
	if err != nil {
		t.Fatal(err)
	}
	message.Header.FromProject = "other"
	raw, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Dir(visible), filepath.Base(visible), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew), "ordinary-foreign-project.md")
	if _, err := root.WriteFileAtomic(filepath.Dir(inbox), filepath.Base(inbox), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := PruneCaptures(root, input.ObservedAt, false)
	if len(paths) != 0 {
		t.Fatalf("foreign-project ordinary group was removed: %v, %v", paths, err)
	}
	for _, path := range []string{visible, inbox} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("foreign-project ordinary group lost %s: %v", path, err)
		}
	}
}

func TestVerifyPruneCaptureRecordRejectsForeignProject(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	parked := writeExpiredPruneConflict(t, root, cfg, "shared-project-check", input.ObservedAt.Add(-time.Hour))
	message, err := format.ReadMessageFileRoot(root, parked)
	if err != nil {
		t.Fatal(err)
	}
	message.Header.FromProject = "other"
	if _, err := verifyPruneCaptureRecord(root, message, message.Header.ID); err == nil {
		t.Fatal("shared parked verifier accepted a foreign FromProject")
	}
}

func TestPruneKeepsParkedSingletonWithForeignProject(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	parked := writeExpiredPruneConflict(t, root, cfg, "parked-foreign-project", input.ObservedAt.Add(-time.Hour))
	message, err := format.ReadMessageFileRoot(root, parked)
	if err != nil {
		t.Fatal(err)
	}
	message.Header.FromProject = "other"
	raw, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Dir(parked), filepath.Base(parked), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := PruneCaptures(root, input.ObservedAt, false)
	if len(paths) != 0 {
		t.Fatalf("foreign-project parked copy was removed: %v, %v", paths, err)
	}
	if _, err := root.Stat(parked); err != nil {
		t.Fatalf("foreign-project parked copy is gone: %v", err)
	}
}

func TestPruneKeepsParkedSingletonThatFailsRecordCheck(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	parked := writeExpiredPruneConflict(t, root, cfg, "parked-bad-proof", input.ObservedAt.Add(-time.Hour))
	data := append(readPruneBytes(t, root, parked), []byte("words outside the proof\n")...)
	if _, err := root.WriteFileAtomic(filepath.Dir(parked), filepath.Base(parked), data, 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := PruneCaptures(root, input.ObservedAt, false)
	if len(paths) != 0 {
		t.Fatalf("parked copy with an invalid proof was removed: %v, %v", paths, err)
	}
	if _, err := root.Stat(parked); err != nil {
		t.Fatalf("parked copy with an invalid proof is gone: %v", err)
	}
}

func TestPrunePreviewRejectsChangedOrdinaryInParkedOnlyGroup(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	parked := writeExpiredPruneConflict(t, root, cfg, "mixed-changed-group", old)
	raw, err := root.ReadFile(parked)
	if err != nil {
		t.Fatal(err)
	}
	visible := writePruneOwnerOutboxCopy(t, root, "mixed-changed-group", raw)
	raw = append(raw, []byte("changed\n")...)
	ordinary := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew), "mixed-changed-group.md")
	if _, err := root.WriteFileAtomic(filepath.Dir(ordinary), filepath.Base(ordinary), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := PruneCaptures(root, input.ObservedAt, true)
	if err == nil {
		t.Fatalf("changed mixed-group preview = %v, %v", paths, err)
	}
	for _, path := range []string{ordinary, visible, parked} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("changed mixed group lost %s: %v", path, err)
		}
	}
}

func TestPrunePreviewRejectsDisagreeingParkedGroup(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reverse=%t", reverse), func(t *testing.T) {
			root, _, cfg, input := captureFixture(t)
			cfg.MaxAgeSeconds = 1
			if err := WriteCaptureConfig(root, cfg); err != nil {
				t.Fatal(err)
			}
			old := input.ObservedAt.Add(-time.Hour)
			firstWords, secondWords := "first verified words", "different verified words"
			if reverse {
				firstWords, secondWords = secondWords, firstWords
			}
			first := writePruneConflict(t, root, cfg, "parked-byte-disagreement", firstWords, "0123456789abcdef", old)
			second := writePruneConflict(t, root, cfg, "parked-byte-disagreement", secondWords, "fedcba9876543210", old)
			visible := writePruneOwnerOutboxCopy(t, root, "parked-byte-disagreement", readPruneBytes(t, root, first))
			paths, err := PruneCaptures(root, input.ObservedAt, true)
			if err == nil {
				t.Fatalf("disagreeing parked-only preview = %v, %v", paths, err)
			}
			for _, path := range []string{first, second, visible} {
				if _, err := root.Stat(path); err != nil {
					t.Fatalf("disagreeing parked-only group lost %s: %v", path, err)
				}
			}
		})
	}
}

func TestPruneSelectedCapturesRejectsUnverifiableParkedOnlyGroup(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	parked := writeExpiredPruneConflict(t, root, cfg, "parked-only-group", old)
	visible := writePruneOwnerOutboxCopy(t, root, "parked-only-group", readPruneBytes(t, root, parked))
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 2 {
		t.Fatalf("parked-only preview = %v, %v", plan, err)
	}
	sibling := filepath.Join(filepath.Dir(parked), pruneStagePrefix+"parked-only-group.md.conflict-fedcba9876543210")
	if _, err := root.WriteFileAtomic(filepath.Dir(sibling), filepath.Base(sibling), []byte("---json\n{"), 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err == nil || len(removed) != 0 {
		t.Fatalf("parked-only sibling cleanup = %v, %v", removed, err)
	}
	for _, path := range []string{parked, visible, sibling} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("parked group lost %s: %v", path, err)
		}
	}
}

func TestPrunePreviewRejectsUnverifiableParkedOnlyGroup(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	parked := writeExpiredPruneConflict(t, root, cfg, "parked-only-preview", old)
	visible := writePruneOwnerOutboxCopy(t, root, "parked-only-preview", readPruneBytes(t, root, parked))
	sibling := filepath.Join(filepath.Dir(parked), pruneStagePrefix+"parked-only-preview.md.conflict-fedcba9876543210")
	if _, err := root.WriteFileAtomic(filepath.Dir(sibling), filepath.Base(sibling), []byte("---json\n{"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := PruneCaptures(root, input.ObservedAt, true)
	if err == nil || !strings.Contains(err.Error(), sibling) || len(paths) != 0 {
		t.Fatalf("parked-only preview = %v, %v; want sibling path %s", paths, err, sibling)
	}
	for _, path := range []string{parked, visible, sibling} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("parked-only preview lost %s: %v", path, err)
		}
	}
}

func TestPruneSelectedCapturesKeepsUnverifiableSiblingOfUnselectedApproval(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	parked := writeExpiredPruneConflict(t, root, cfg, "unselected-approved-group", old)
	writePruneOwnerOutboxCopy(t, root, "unselected-approved-group", readPruneBytes(t, root, parked))
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 2 {
		t.Fatalf("parked-only preview = %v, %v", plan, err)
	}
	// Make the approved readable copy ineligible for selection after preview.
	// Its approved record ID must still pull the unreadable sibling into the group.
	parked = writeExpiredPruneConflict(t, root, cfg, "unselected-approved-group", input.ObservedAt)
	visible := writePruneOwnerOutboxCopy(t, root, "unselected-approved-group", readPruneBytes(t, root, parked))
	sibling := filepath.Join(filepath.Dir(parked), pruneStagePrefix+"unselected-approved-group.md.conflict-fedcba9876543210")
	if _, err := root.WriteFileAtomic(filepath.Dir(sibling), filepath.Base(sibling), []byte("---json\n{"), 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err == nil || !strings.Contains(err.Error(), sibling) || len(removed) != 0 {
		t.Fatalf("unselected approved group cleanup = %v, %v; want sibling path %s", removed, err, sibling)
	}
	for _, path := range []string{parked, visible, sibling} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("unselected approved group lost %s: %v", path, err)
		}
	}
}

func TestPruneSelectedCapturesRejectsOtherSeatConflictAfterPreview(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	writeExpiredPruneRecord(t, root, cfg, "other-seat-conflict", input.ObservedAt.Add(-time.Hour))
	visible := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "other-seat-conflict.md")
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 1 {
		t.Fatalf("preview = %v, %v", plan, err)
	}
	foreign := cfg
	foreign.Seat = "other-seat"
	conflict := writeExpiredPruneConflict(t, root, foreign, "other-seat-conflict", input.ObservedAt)
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err == nil || len(removed) != 0 {
		t.Fatalf("other-seat conflict cleanup = %v, %v", removed, err)
	}
	for _, path := range []string{visible, conflict} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("other-seat conflict group lost %s: %v", path, err)
		}
	}
}

func TestPruneSelectedCapturesRejectsSymlinkSiblingAfterPreview(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	writeExpiredPruneRecord(t, root, cfg, "symlink-sibling", input.ObservedAt.Add(-time.Hour))
	visible := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "symlink-sibling.md")
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 1 {
		t.Fatalf("preview = %v, %v", plan, err)
	}
	conflict := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), pruneStagePrefix+"symlink-sibling.md.conflict-0123456789abcdef")
	if err := os.Symlink(filepath.Join(root.Base(), visible), filepath.Join(root.Base(), conflict)); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err == nil || len(removed) != 0 {
		t.Fatalf("symlink sibling cleanup = %v, %v", removed, err)
	}
	for _, path := range []string{visible, conflict} {
		if _, err := root.Lstat(path); err != nil {
			t.Fatalf("symlink sibling group lost %s: %v", path, err)
		}
	}
}

func TestPrunePreviewReportsUnverifiableSiblingPath(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	writeExpiredPruneRecord(t, root, cfg, "preview-unverifiable", input.ObservedAt.Add(-time.Hour))
	conflict := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), pruneStagePrefix+"preview-unverifiable.md.conflict-0123456789abcdef")
	if _, err := root.WriteFileAtomic(filepath.Dir(conflict), filepath.Base(conflict), []byte("---json\n{"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := PruneCaptures(root, input.ObservedAt, true)
	if err == nil || !strings.Contains(err.Error(), conflict) || len(paths) != 0 {
		t.Fatalf("unverifiable preview = %v, %v; want path %s", paths, err, conflict)
	}
}

func TestPruneSelectedCapturesRejectsReadableSiblingThatDiffers(t *testing.T) {
	for _, change := range []string{"owner", "text"} {
		t.Run(change, func(t *testing.T) {
			root, _, cfg, input := captureFixture(t)
			cfg.MaxAgeSeconds = 1
			if err := WriteCaptureConfig(root, cfg); err != nil {
				t.Fatal(err)
			}
			writeExpiredPruneRecord(t, root, cfg, "readable-changed-sibling", input.ObservedAt.Add(-time.Hour))
			visible := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "readable-changed-sibling.md")
			plan, err := PlanCapturePruning(root, input.ObservedAt)
			if err != nil || len(plan) != 1 {
				t.Fatalf("preview = %v, %v", plan, err)
			}
			message, err := format.ReadMessageFileRoot(root, visible)
			if err != nil {
				t.Fatal(err)
			}
			if change == "owner" {
				message.Header.From = "alice"
			} else {
				var proof Capture
				if err := decodeCapture(message.Header.Context, &proof); err != nil {
					t.Fatal(err)
				}
				message.Body += " different text"
				proof.BodySHA256 = Digest(message.Body)
				message.Header.Context = map[string]any{CaptureContext: proof}
			}
			raw, err := message.MarshalPreserveBody()
			if err != nil {
				t.Fatal(err)
			}
			inbox := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew), "readable-changed-sibling.md")
			if _, err := root.WriteFileAtomic(filepath.Dir(inbox), filepath.Base(inbox), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
			if err == nil || len(removed) != 0 {
				t.Fatalf("changed readable sibling cleanup = %v, %v", removed, err)
			}
			for _, path := range []string{visible, inbox} {
				if _, err := root.Stat(path); err != nil {
					t.Fatalf("changed readable sibling group lost %s: %v", path, err)
				}
			}
		})
	}
}

func TestPruneSelectedCapturesRefusedGroupLeavesIndependentGroup(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	writeExpiredPruneRecord(t, root, cfg, "a-refused-copy-group", old)
	writeExpiredPruneRecord(t, root, cfg, "b-independent-copy-group", old)
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 2 {
		t.Fatalf("preview = %v, %v", plan, err)
	}
	sent := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "a-refused-copy-group.md")
	inbox := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew), "a-refused-copy-group.md")
	if _, err := root.WriteFileAtomic(filepath.Dir(inbox), filepath.Base(inbox), readPruneBytes(t, root, sent), 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err == nil || !strings.Contains(err.Error(), "a-refused-copy-group") {
		t.Fatalf("independent group error = %v, removed = %v", err, removed)
	}
	independent := filepath.Join(root.Base(), fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "b-independent-copy-group.md")
	if len(removed) != 1 || removed[0] != independent {
		t.Fatalf("independent group removal = %v, want %s", removed, independent)
	}
	for _, path := range []string{inbox, sent} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("refused group lost %s: %v", path, err)
		}
	}
	if _, err := root.Stat(filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "b-independent-copy-group.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("independent approved group remains: %v", err)
	}
}

func TestPruneSelectedCapturesDeletesIndependentCaptureSeats(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	coder := cfg
	coder.Seat = "coder"
	coder.TargetID = "cc-coder"
	coder.Instance = "inst-coder"
	if err := WriteCaptureConfig(root, coder); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	writeExpiredPruneRecord(t, root, coder, "coder-rec", old)
	writeExpiredPruneRecord(t, root, cfg, "lead-rec", old)
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 2 {
		t.Fatalf("two-seat preview = %v, %v", plan, err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err != nil || len(removed) != 2 {
		t.Fatalf("two-seat cleanup = %v, %v", removed, err)
	}
	for _, id := range []string{"coder-rec", "lead-rec"} {
		path := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), id+".md")
		if _, err := root.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("approved seat record %s remains: %v", id, err)
		}
	}
}

func TestPruneSelectedCapturesReportsRemovedCaptureSeat(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	coder := cfg
	coder.Seat = "coder"
	coder.TargetID = "cc-coder"
	coder.Instance = "inst-coder"
	if err := WriteCaptureConfig(root, coder); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	writeExpiredPruneRecord(t, root, coder, "coder-removed-seat-rec", old)
	writeExpiredPruneRecord(t, root, cfg, "lead-after-removed-seat", old)
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 2 {
		t.Fatalf("two-seat preview = %v, %v", plan, err)
	}
	if err := os.RemoveAll(filepath.Join(root.Base(), "agents", "coder")); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err == nil || !strings.Contains(err.Error(), "approved capture seat") {
		t.Fatalf("removed seat error = %v, removed = %v", err, removed)
	}
	for _, approval := range plan {
		if approval.Seat != "coder" {
			continue
		}
		path := capturePruneRelativePath(root, approval.Path)
		if count := strings.Count(err.Error(), path); count != 1 {
			t.Fatalf("removed seat reports %s %d times, want once: %v", path, count, err)
		}
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("removed seat lost approved evidence %s: %v", path, err)
		}
	}
	lead := filepath.Join(root.Base(), fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "lead-after-removed-seat.md")
	if len(removed) != 1 || removed[0] != lead {
		t.Fatalf("independent seat removal = %v, want %s", removed, lead)
	}
}

func TestPruneSelectedCapturesRefusedSeatLeavesIndependentSeat(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	coder := cfg
	coder.Seat = "coder"
	coder.TargetID = "cc-coder"
	coder.Instance = "inst-coder"
	if err := WriteCaptureConfig(root, coder); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	writeExpiredPruneRecord(t, root, coder, "coder-refused-rec", old)
	writeExpiredPruneRecord(t, root, cfg, "lead-healthy-rec", old)
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 2 {
		t.Fatalf("two-seat preview = %v, %v", plan, err)
	}
	sent := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "coder-refused-rec.md")
	inbox := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew), "coder-refused-rec.md")
	if _, err := root.WriteFileAtomic(filepath.Dir(inbox), filepath.Base(inbox), readPruneBytes(t, root, sent), 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err == nil || !strings.Contains(err.Error(), "coder-refused-rec") {
		t.Fatalf("refused seat error = %v, removed = %v", err, removed)
	}
	lead := filepath.Join(root.Base(), fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "lead-healthy-rec.md")
	if len(removed) != 1 || removed[0] != lead {
		t.Fatalf("independent seat removal = %v, want %s", removed, lead)
	}
	for _, path := range []string{inbox, sent} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("refused seat lost %s: %v", path, err)
		}
	}
}

func TestPruneSelectedCapturesUnreadableSeatStopsLaterSeat(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	coder := cfg
	coder.Seat = "coder"
	coder.TargetID = "cc-coder"
	coder.Instance = "inst-coder"
	if err := WriteCaptureConfig(root, coder); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	writeExpiredPruneRecord(t, root, coder, "coder-unreadable-rec", old)
	writeExpiredPruneRecord(t, root, cfg, "lead-after-unreadable", old)
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 2 {
		t.Fatalf("two-seat preview = %v, %v", plan, err)
	}
	coderPath := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "coder-unreadable-rec.md")
	if _, err := root.WriteFileAtomic(filepath.Dir(coderPath), filepath.Base(coderPath), []byte("---json\n{"), 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err == nil || !strings.Contains(err.Error(), coderPath) || len(removed) != 0 {
		t.Fatalf("unreadable seat cleanup = %v, %v", removed, err)
	}
	leadPath := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "lead-after-unreadable.md")
	if _, err := root.Stat(leadPath); err != nil {
		t.Fatalf("unreadable seat allowed later deletion: %v", err)
	}
}

func TestPruneSelectedCapturesRejectsApprovedPathReplacedByAnotherRecord(t *testing.T) {
	for _, inPlace := range []bool{false, true} {
		t.Run(fmt.Sprintf("in_place_%t", inPlace), func(t *testing.T) {
			root, _, cfg, input := captureFixture(t)
			cfg.MaxAgeSeconds = 1
			if err := WriteCaptureConfig(root, cfg); err != nil {
				t.Fatal(err)
			}
			old := input.ObservedAt.Add(-time.Hour)
			writeExpiredPruneRecord(t, root, cfg, "a-original-record", old)
			sent := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "a-original-record.md")
			inbox := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew), "a-original-record.md")
			original := readPruneBytes(t, root, sent)
			if _, err := root.WriteFileAtomic(filepath.Dir(inbox), filepath.Base(inbox), original, 0o600); err != nil {
				t.Fatal(err)
			}
			plan, err := PlanCapturePruning(root, input.ObservedAt)
			if err != nil || len(plan) != 2 {
				t.Fatalf("preview = %v, %v", plan, err)
			}
			writeExpiredPruneRecord(t, root, cfg, "c-replacement-record", old)
			replacementPath := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "c-replacement-record.md")
			replacement := readPruneBytes(t, root, replacementPath)
			if inPlace {
				file, err := os.OpenFile(filepath.Join(root.Base(), inbox), os.O_WRONLY|os.O_TRUNC, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := file.Write(replacement); err != nil {
					_ = file.Close()
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			} else if _, err := root.WriteFileAtomic(filepath.Dir(inbox), filepath.Base(inbox), replacement, 0o600); err != nil {
				t.Fatal(err)
			}
			removed, err := PruneSelectedCaptures(root, input.ObservedAt, plan)
			if err == nil || !strings.Contains(err.Error(), "a-original-record") || len(removed) != 0 {
				t.Fatalf("record replacement = %v, %v", removed, err)
			}
			if got := readPruneBytes(t, root, sent); !bytes.Equal(got, original) {
				t.Fatal("remaining original sent copy was deleted")
			}
			if got := readPruneBytes(t, root, inbox); !bytes.Equal(got, replacement) {
				t.Fatal("replacement inbox copy was deleted or altered")
			}
			if got := readPruneBytes(t, root, replacementPath); !bytes.Equal(got, replacement) {
				t.Fatal("replacement sent copy was deleted or altered")
			}
		})
	}
}

func TestPruneSelectedCapturesReportsApprovedRecordThatNoLongerVerifies(t *testing.T) {
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	writeExpiredPruneRecord(t, root, cfg, "independent-after-unverified", input.ObservedAt.Add(-time.Hour))
	plan, err := PlanCapturePruning(root, input.ObservedAt.Add(2*time.Second))
	if err != nil || len(plan) != 3 {
		t.Fatalf("preview = %v, %v", plan, err)
	}
	message, err := format.ReadMessageFileRoot(root, sent)
	if err != nil {
		t.Fatal(err)
	}
	message.Header.From = "alice"
	foreign, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Dir(sent), filepath.Base(sent), foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt.Add(2*time.Second), plan)
	if err == nil || !strings.Contains(err.Error(), input.EventID) || !strings.Contains(err.Error(), "no longer verifies") {
		t.Fatalf("unverified approved group error = %v, removed = %v", err, removed)
	}
	for _, path := range []string{inbox, sent} {
		if count := strings.Count(err.Error(), path); count != 1 {
			t.Fatalf("error reports %s %d times, want once: %v", path, count, err)
		}
	}
	independent := filepath.Join(root.Base(), fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "independent-after-unverified.md")
	if len(removed) != 1 || removed[0] != independent {
		t.Fatalf("independent removal = %v, want %s", removed, independent)
	}
	if got := readPruneBytes(t, root, inbox); !bytes.Equal(got, original) {
		t.Fatal("unverified approved inbox copy was removed or altered")
	}
	if got := readPruneBytes(t, root, sent); !bytes.Equal(got, foreign) {
		t.Fatal("unverified approved sent copy was removed or altered")
	}
	if _, err := root.Stat(filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "independent-after-unverified.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("independent approved group remains: %v", err)
	}
}

func TestPruneSelectedCapturesRejectsChangedApprovedBytes(t *testing.T) {
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	preview, err := PlanCapturePruning(root, input.ObservedAt.Add(2*time.Second))
	if err != nil || len(preview) != 2 {
		t.Fatalf("preview = %v, %v", preview, err)
	}
	message, err := format.ReadMessageFileRoot(root, sent)
	if err != nil {
		t.Fatal(err)
	}
	var proof Capture
	if err := decodeCapture(message.Header.Context, &proof); err != nil {
		t.Fatal(err)
	}
	message.Body = strings.Repeat("y", len(message.Body))
	proof.BodySHA256 = Digest(message.Body)
	message.Header.Context = map[string]any{CaptureContext: proof}
	changed, err := message.MarshalPreserveBody()
	if err != nil || len(changed) != len(original) {
		t.Fatalf("changed record size = %d, original %d, %v", len(changed), len(original), err)
	}
	for _, path := range []string{inbox, sent} {
		if _, err := root.WriteFileAtomic(filepath.Dir(path), filepath.Base(path), changed, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt.Add(2*time.Second), preview)
	if err == nil || len(removed) != 0 {
		t.Fatalf("changed approved group = %v, %v", removed, err)
	}
	for _, path := range []string{inbox, sent} {
		if got := readPruneBytes(t, root, path); !bytes.Equal(got, changed) {
			t.Fatalf("changed approved copy was removed or altered: %s", path)
		}
	}
}

func TestPruneSelectedCapturesRejectsInPlaceChangedApprovedBytes(t *testing.T) {
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	preview, err := PlanCapturePruning(root, input.ObservedAt.Add(2*time.Second))
	if err != nil || len(preview) != 2 {
		t.Fatalf("preview = %v, %v", preview, err)
	}
	message, err := format.ReadMessageFileRoot(root, sent)
	if err != nil {
		t.Fatal(err)
	}
	var proof Capture
	if err := decodeCapture(message.Header.Context, &proof); err != nil {
		t.Fatal(err)
	}
	message.Body = strings.Repeat("y", len(message.Body))
	proof.BodySHA256 = Digest(message.Body)
	message.Header.Context = map[string]any{CaptureContext: proof}
	changed, err := message.MarshalPreserveBody()
	if err != nil || len(changed) != len(original) {
		t.Fatalf("changed record size = %d, original %d, %v", len(changed), len(original), err)
	}
	for _, path := range []string{inbox, sent} {
		absolute := filepath.Join(root.Base(), path)
		before, err := os.Stat(absolute)
		if err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(absolute, os.O_WRONLY|os.O_TRUNC, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(changed); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		after, err := os.Stat(absolute)
		if err != nil || !os.SameFile(before, after) {
			t.Fatalf("in-place rewrite changed file identity: %v", err)
		}
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt.Add(2*time.Second), preview)
	if err == nil || !strings.Contains(err.Error(), "approved retention bytes changed") || len(removed) != 0 {
		t.Fatalf("in-place changed approved group = %v, %v", removed, err)
	}
	for _, path := range []string{inbox, sent} {
		if got := readPruneBytes(t, root, path); !bytes.Equal(got, changed) {
			t.Fatalf("in-place changed approved copy was removed or altered: %s", path)
		}
	}
}

func TestPruneSelectedCapturesRejectsReplacedApprovedFile(t *testing.T) {
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	preview, err := PlanCapturePruning(root, input.ObservedAt.Add(2*time.Second))
	if err != nil || len(preview) != 2 {
		t.Fatalf("preview = %v, %v", preview, err)
	}
	if _, err := root.WriteFileAtomic(filepath.Dir(inbox), filepath.Base(inbox), original, 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneSelectedCaptures(root, input.ObservedAt.Add(2*time.Second), preview)
	if err == nil || len(removed) != 0 {
		t.Fatalf("replaced approved group = %v, %v", removed, err)
	}
	for _, path := range []string{inbox, sent} {
		if got := readPruneBytes(t, root, path); !bytes.Equal(got, original) {
			t.Fatalf("replaced approved copy was removed or altered: %s", path)
		}
	}
}

func TestPruneSelectedCapturesDeletesOnlyApprovedConflicts(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	own := writeExpiredPruneConflict(t, root, cfg, "approved-own-conflict", old)
	visible := writePruneOwnerOutboxCopy(t, root, "approved-own-conflict", readPruneBytes(t, root, own))
	foreignCfg := cfg
	foreignCfg.Seat = "other-seat"
	foreign := writeExpiredPruneConflict(t, root, foreignCfg, "approved-foreign-conflict", old)
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, nil)
	if err != nil || len(removed) != 0 {
		t.Fatalf("empty approval removed conflicts = %v, %v", removed, err)
	}
	for _, path := range []string{own, foreign} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("empty approval removed %s: %v", path, err)
		}
	}
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil || len(plan) != 2 {
		t.Fatalf("conflict approval plan = %v, %v", plan, err)
	}
	removed, err = PruneSelectedCaptures(root, input.ObservedAt, plan)
	if err != nil || len(removed) != 2 {
		t.Fatalf("approved conflict removal = %v, %v", removed, err)
	}
	for _, path := range []string{own, visible} {
		if _, err := root.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("approved group member remains at %s: %v", path, err)
		}
	}
	if _, err := root.Stat(foreign); err != nil {
		t.Fatalf("foreign-seat conflict was removed: %v", err)
	}
}

func TestPruneSelectedVisibleRecordDoesNotApproveItsConflict(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	old := input.ObservedAt.Add(-time.Hour)
	writeExpiredPruneRecord(t, root, cfg, "approved-visible-only", old)
	visible := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), "approved-visible-only.md")
	plan, err := PlanCapturePruning(root, input.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	var visibleApproval []CapturePruneApproval
	for _, approval := range plan {
		if approval.Path == filepath.Join(root.Base(), visible) {
			visibleApproval = append(visibleApproval, approval)
		}
	}
	if len(visibleApproval) != 1 {
		t.Fatalf("visible approval = %v", visibleApproval)
	}
	conflict := writeExpiredPruneConflict(t, root, cfg, "approved-visible-only", input.ObservedAt)
	removed, err := PruneSelectedCaptures(root, input.ObservedAt, visibleApproval)
	if err == nil || len(removed) != 0 {
		t.Fatalf("visible-only approval = %v, %v", removed, err)
	}
	for _, path := range []string{visible, conflict} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("incomplete group approval removed %s: %v", path, err)
		}
	}
}

func TestConflictCrashStageRecoversOriginalName(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	conflict := writeExpiredPruneConflict(t, root, cfg, "crash-conflict-name", input.ObservedAt.Add(-time.Hour))
	staged := filepath.Join(filepath.Dir(conflict), pruneStageName(filepath.Base(conflict)))
	if err := root.RenameNoReplace(conflict, staged); err != nil {
		t.Fatal(err)
	}
	if err := recoverStagedPruneEvidence(root, false); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat(conflict); err != nil {
		t.Fatalf("conflict crash stage was not restored: %v", err)
	}
	if _, err := root.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("conflict crash stage remains: %v", err)
	}
}

func TestCaptureConflictCleanupStopsAtBudget(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 60
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("budget-conflict-%03d", i)
		writeExpiredPruneConflict(t, root, cfg, id, input.ObservedAt.Add(-time.Hour))
	}
	input.EventID = "capture-with-conflict-budget"
	input.Words = "durable owner words"
	result, err := captureTerminalWithPruneBudget(root, input, 10*time.Millisecond)
	if err != nil || !result.Captured {
		t.Fatalf("capture with conflict budget = %#v, %v", result, err)
	}
	if count, err := CountPruneConflicts(root); err != nil || count == 0 {
		t.Fatalf("conflict cleanup ignored its budget: count=%d, %v", count, err)
	}
}

func TestPrunePassKeepsUnexpiredParkedConflict(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 60
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	name := writeExpiredPruneConflict(t, root, cfg, "fresh-conflict", input.ObservedAt)
	if _, err := PruneCaptures(root, input.ObservedAt, false); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat(name); err != nil {
		t.Fatalf("unexpired conflict was removed: %v", err)
	}
}

func TestPrunePassReplanDoesNotRetryFailedRecord(t *testing.T) {
	root, cfg, input, _, _, _ := duplicatePruneFixture(t)
	cfg.MaxAgeSeconds = 60
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	bID := "expired-replan-record-b"
	writeExpiredPruneRecord(t, root, cfg, bID, input.ObservedAt.Add(-time.Hour))
	oldHook := pruneEvidenceRemoveHook
	pruneEvidenceRemoveHook = func(_ *fsq.DeliveryRoot, stagedName string, _ int, remove func() error) error {
		if strings.Contains(stagedName, input.EventID) {
			return errors.New("injected failed record")
		}
		return remove()
	}
	t.Cleanup(func() { pruneEvidenceRemoveHook = oldHook })
	var logs bytes.Buffer
	oldWriter := retentionLogger.Writer()
	retentionLogger.SetOutput(&logs)
	t.Cleanup(func() { retentionLogger.SetOutput(oldWriter) })
	calls := 0
	removed, err := pruneEvidenceBatch(root, input.Seat, input.ObservedAt.Add(2*time.Hour), "", false, false, nil, 0, func(commit func() error) error {
		calls++
		if calls == 2 {
			if err := WithOwnerEvidenceLock(root, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
		}
		return withOwnerEvidenceReadLock(root, captureLockWait, commit)
	})
	if err == nil || len(removed) != 1 {
		t.Fatalf("replan after record failure = %v, %v", removed, err)
	}
	if got := strings.Count(logs.String(), "injected failed record"); got != 1 {
		t.Fatalf("failed record was retried after replan: %d attempts", got)
	}
}

func TestPrunePassKeepsExpiredParkedConflictWithoutOriginal(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	path := writeExpiredPruneConflict(t, root, cfg, "orphan", input.ObservedAt.Add(-time.Hour))
	paths, err := PruneCaptures(root, input.ObservedAt, false)
	if err == nil || len(paths) != 0 {
		t.Fatalf("parked-only conflict cleanup = %v, %v", paths, err)
	}
	if _, err := root.Stat(path); err != nil {
		t.Fatalf("parked-only conflict without owner-outbox proof is gone: %v", err)
	}
}
