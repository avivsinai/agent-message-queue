package instruction

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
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

// PR #2716 review: a valid future Codex record must stay staged in a release
// whose reader understands it but whose writer is still closed.
func TestStagedCaptureIngestionRefusesReaderOnlyHarness(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.Harness = "codex"
	cfg.NativeSession = "01a165af-5f6d-7270-bb60-671490b46ea1"
	cfg.TargetID = "codex:01a165af5f6d7270bb60671490b46ea1"
	cfg.Instance = "0123456789abcdef0123456789abcdef"
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic("agents/lead/extensions/instructions", "capture.json", raw, 0o600); err != nil {
		t.Fatal(err)
	}
	input.Harness = cfg.Harness
	input.NativeSession = cfg.NativeSession
	input.TargetID = cfg.TargetID
	input.Instance = cfg.Instance
	input.Words = "future Codex owner words"
	input.SourceBodySHA256 = Digest(input.Words)
	proof, data, reason, err := prepareCaptureMessage(root, cfg, input)
	if err != nil || reason != "" {
		t.Fatalf("prepare Codex capture = %q, %v", reason, err)
	}
	proof.Source.Method = "UserPromptSubmit"
	msg, err := format.ParseMessage(data)
	if err != nil {
		t.Fatal(err)
	}
	msg.Header.Context = map[string]any{CaptureContext: proof}
	data, err = msg.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if err := stageCaptureMessage(root, input.EventID, data); err != nil {
		t.Fatal(err)
	}
	before, err := readOwnerEvidenceGenerations(root)
	if err != nil {
		t.Fatal(err)
	}
	ingestStagedCaptures(root)
	after, err := readOwnerEvidenceGenerations(root)
	if err != nil {
		t.Fatal(err)
	}
	if after.Writes != before.Writes {
		t.Fatalf("reader-only staged ingestion advanced writes from %d to %d", before.Writes, after.Writes)
	}
	if _, err := lookupCaptureRecord(root, input.EventID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reader-only Codex staged record became visible: %v", err)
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

func TestStagedCaptureReadbackMatchesSubmittedProofAndWords(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	input.EventID = "staged-readback-replacement"
	input.Words = "submitted owner words"
	input.SourceBodySHA256 = Digest(input.Words)
	proof, stagedData, reason, err := prepareCaptureMessage(root, cfg, input)
	if err != nil || reason != "" {
		t.Fatalf("prepare submitted capture = %q, %v", reason, err)
	}
	if err := stageCaptureMessage(root, input.EventID, stagedData); err != nil {
		t.Fatal(err)
	}
	replacement := input
	replacement.Words = "different valid owner words"
	replacement.SourceBodySHA256 = Digest(replacement.Words)
	_, replacementData, reason, err := prepareCaptureMessage(root, cfg, replacement)
	if err != nil || reason != "" {
		t.Fatalf("prepare replacement = %q, %v", reason, err)
	}
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	if _, err := root.WriteFileAtomic(dir, input.EventID+".md", replacementData, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := finishStagedCapture(root, input, proof, CaptureResult{Captured: true, ID: root.Base() + "#" + input.EventID, Reason: "capture_staged"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Reason != "capture_staged" {
		t.Fatalf("different proof and words were reported as the submitted capture: %#v", out)
	}
}

func TestStagedReadbackSameWordsDifferentProof(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	input.EventID = "staged-same-words-different-proof"
	input.Words = "same owner words"
	input.SourceBodySHA256 = Digest(input.Words)
	proof, stagedData, reason, err := prepareCaptureMessage(root, cfg, input)
	if err != nil || reason != "" {
		t.Fatalf("prepare = %q, %v", reason, err)
	}
	if err := stageCaptureMessage(root, input.EventID, stagedData); err != nil {
		t.Fatal(err)
	}
	replacement := input
	replacement.ObservedAt = input.ObservedAt.Add(-time.Minute)
	_, replacementData, reason, err := prepareCaptureMessage(root, cfg, replacement)
	if err != nil || reason != "" {
		t.Fatalf("prepare replacement = %q, %v", reason, err)
	}
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	if _, err := root.WriteFileAtomic(dir, input.EventID+".md", replacementData, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := finishStagedCapture(root, input, proof, CaptureResult{Captured: true, ID: root.Base() + "#" + input.EventID, Reason: "capture_staged"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Reason != "capture_staged" {
		t.Fatalf("same words with a different proof was reported saved: %#v", out)
	}
}

func TestStagedCaptureConflictIsParked(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	input.EventID = "staged-conflict-parked"
	input.Words = "original owner words"
	if _, err := CaptureTerminal(root, input); err != nil {
		t.Fatal(err)
	}
	input.Words = "conflicting staged owner words"
	input.SourceBodySHA256 = Digest(input.Words)
	_, data, reason, err := prepareCaptureMessage(root, cfg, input)
	if err != nil || reason != "" {
		t.Fatalf("prepare conflicting capture = %q, %v", reason, err)
	}
	if err := stageCaptureMessage(root, input.EventID, data); err != nil {
		t.Fatal(err)
	}
	planBefore, err := ownerEvidencePlanGeneration(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := WithOwnerEvidenceLock(root, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	record, err := lookupCaptureRecord(root, input.EventID)
	if err != nil || record.Words != "original owner words" {
		t.Fatalf("conflict replaced the original record: %#v, %v", record, err)
	}
	if count, err := CountPruneConflicts(root); err != nil || count != 1 {
		t.Fatalf("parked conflicts = %d, %v", count, err)
	}
	if planAfter, err := ownerEvidencePlanGeneration(root); err != nil || planAfter != planBefore+2 {
		t.Fatalf("conflict plan generation = %d, want %d: %v", planAfter, planBefore+2, err)
	}
	if staged, err := CountStaleStagedCaptures(root, time.Now().Add(time.Hour)); err != nil || staged != 0 {
		t.Fatalf("parked staging duplicates remain: %d, %v", staged, err)
	}
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	entries, err := root.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	parked := false
	for _, entry := range entries {
		if !strings.Contains(entry.Name(), ".conflict-") {
			continue
		}
		data, err := root.ReadRegularNoFollow(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		parked = bytes.Contains(data, []byte("conflicting staged owner words"))
	}
	if !parked {
		t.Fatal("conflicting staged words were not parked")
	}
}

func TestCleanupIngestsStagedCapturesBeforeReturning(t *testing.T) {
	root, _, _, input := captureFixture(t)
	input.EventID = "staged-until-cleanup-finishes"
	input.Words = "visible after cleanup"
	if err := withOwnerEvidenceCleanupLock(root, func() error {
		result, err := CaptureTerminal(root, input)
		if err != nil || result.Reason != "capture_staged" {
			t.Fatalf("capture during cleanup = %#v, %v", result, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := lookupCaptureRecord(root, input.EventID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("staged capture is visible before cleanup ingestion: %v", err)
	}
	if _, err := PruneCaptures(root, input.ObservedAt, false); err != nil {
		t.Fatal(err)
	}
	record, err := lookupCaptureRecord(root, input.EventID)
	if err != nil || record.Words != input.Words || !record.Verify().OwnerVerified {
		t.Fatalf("cleanup did not ingest staged evidence: %#v, %v", record, err)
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
	// Regression: Release Tag CI run 49521841207 failed when cleanup finished
	// during the old fixed sleep. Establish overlap before starting the burst.
	cleanupStarted := make(chan struct{})
	releaseCleanup := make(chan struct{})
	oldHook := pruneEvidenceStagedHook
	t.Cleanup(func() { pruneEvidenceStagedHook = oldHook })
	started := false
	pruneEvidenceStagedHook = func(_ *fsq.DeliveryRoot, _ string, index int) error {
		if index != 0 || started {
			return nil
		}
		started = true
		close(cleanupStarted)
		<-releaseCleanup
		return nil
	}
	cleanupDone := make(chan error, 1)
	pruneNow := input.ObservedAt
	go func() {
		_, err := PruneCaptures(root, pruneNow, false)
		cleanupDone <- err
	}()
	finished := false
	var cleanupErr error
	finishCleanup := func() {
		if finished {
			return
		}
		finished = true
		if started {
			close(releaseCleanup)
			cleanupErr = <-cleanupDone
		}
	}
	defer finishCleanup()
	select {
	case <-cleanupStarted:
	case cleanupErr = <-cleanupDone:
		finished = true
		t.Fatalf("cleanup finished before staged evidence: %v", cleanupErr)
	}
	active, err := ownerEvidenceCleanupActive(root)
	if err != nil || !active {
		t.Fatalf("cleanup overlap = active %v, %v", active, err)
	}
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
	finishCleanup()
	if cleanupErr != nil {
		t.Fatal(cleanupErr)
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
