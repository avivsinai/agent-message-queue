package instruction

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// The import contract leaves staged native captures untouched and unread.
func TestImportORDoesNotIngestStagedNativeCapture(t *testing.T) {
	fixture := newImportFixture(t)
	cfg := defaultCaptureConfig(fixture.root, "synthetic-seat")
	cfg.Enabled, cfg.Harness = true, "claude"
	cfg.NativeSession, cfg.TargetID, cfg.Instance = "synthetic-session", "synthetic-target", "synthetic-instance"
	if err := WriteCaptureConfig(fixture.root, cfg); err != nil {
		t.Fatal(err)
	}
	input := TerminalInput{Harness: "claude", NativeSession: cfg.NativeSession, Seat: cfg.Seat,
		TargetID: cfg.TargetID, Instance: cfg.Instance, EventID: testMessageID,
		Interactive: true, ObservedAt: time.Date(2026, time.January, 1, 1, 0, 0, 0, time.UTC), Words: "unrelated staged words"}
	input.SourceBodySHA256 = Digest(input.Words)
	_, data, reason, err := prepareCaptureMessage(fixture.root, cfg, input)
	if err != nil || reason != "" {
		t.Fatalf("prepare staged capture = %q, %v", reason, err)
	}
	if err := stageCaptureMessage(fixture.root, input.EventID, data); err != nil {
		t.Fatal(err)
	}
	bundle := testImportBundle(t)
	bundle.Records = bundle.Records[:1]
	plan, err := PlanImportAt(fixture.root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := lookupCaptureRecord(fixture.root, input.EventID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("import ingested unrelated native capture: %v", err)
	}
	entries, err := fixture.root.ReadDir(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent))
	if err != nil {
		t.Fatal(err)
	}
	staged := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), stagedCapturePrefix) {
			staged++
		}
	}
	if staged != 1 {
		t.Fatalf("staged native capture count = %d", staged)
	}
}
