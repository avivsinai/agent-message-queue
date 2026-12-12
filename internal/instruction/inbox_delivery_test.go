package instruction

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestDeliverToInboxesLocksForAnyEvidenceRef(t *testing.T) {
	root, _, _, input := captureFixture(t)
	input.EventID = "2026-01-02T03-04-08.000Z_pid77_multirefev"
	input.Words = "multi-ref owner words"
	input.SourceBodySHA256 = Digest(input.Words)
	result, err := CaptureTerminal(root, input)
	if err != nil || !result.Captured {
		t.Fatalf("capture fixture = %#v, %v", result, err)
	}
	before, err := ownerEvidencePlanGeneration(root)
	if err != nil {
		t.Fatal(err)
	}
	if evidence, err := OwnerEvidenceReference(root, input.EventID); err != nil || !evidence {
		t.Fatalf("capture is not referenceable: %v, %v", evidence, err)
	}
	msg := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: "2026-01-02T03-04-09.000Z_pid77_multiref1",
		From: "lead", To: []string{thread.HumanHandle}, Thread: "p2p/lead__user",
		Created: input.ObservedAt.Format("2006-01-02T15:04:05.999999999Z07:00"),
		Refs:    []string{"ordinary-message", input.EventID},
	}, Body: "multi-ref response\n"}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DeliverToInboxes(root, []string{thread.HumanHandle}, msg.Header.ID+".md", data); err != nil {
		t.Fatal(err)
	}
	after, err := ownerEvidencePlanGeneration(root)
	if err != nil || after != before+1 {
		t.Fatalf("multi-ref plan generation = %d, want %d: %v", after, before+1, err)
	}
}

func TestDLQRetryRefBetweenPruneLocksProtectsEvidence(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxAgeSeconds = 60
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("dlq-retry-expired-%02d", i)
		ids = append(ids, id)
		writeExpiredPruneRecord(t, root, cfg, id, input.ObservedAt.Add(-time.Hour))
	}
	selected, err := pruneEvidencePlan(root, cfg, input.ObservedAt, "", false, true, nil, time.Time{})
	if err != nil || len(selected) != 4 {
		t.Fatalf("prune plan = %d records, %v", len(selected), err)
	}
	target := selected[len(selected)-1].id
	msg := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: "2026-01-02T03-04-09.000Z_pid77_dlqref01",
		From: "lead", To: []string{thread.HumanHandle}, Thread: "p2p/lead__user",
		Created: input.ObservedAt.Format("2006-01-02T15:04:05.999999999Z07:00"), Refs: []string{target},
	}, Body: "re: your instruction, done\n"}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fsq.DeliverToInbox(root, thread.HumanHandle, msg.Header.ID+".md", data); err != nil {
		t.Fatal(err)
	}
	dlqPath, err := fsq.MoveToDLQ(root, thread.HumanHandle, msg.Header.ID+".md", msg.Header.ID, "parse_error", "test")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	lock := func(commit func() error) error {
		calls++
		if calls == 2 {
			if err := fsq.RetryFromDLQ(root, thread.HumanHandle, filepath.Base(dlqPath), false); err != nil {
				t.Fatal(err)
			}
		}
		return withOwnerEvidenceReadLock(root, captureLockWait, commit)
	}
	if _, err := pruneEvidenceBatch(root, "lead", input.ObservedAt, "", false, false, nil, 0, lock); err != nil {
		t.Fatal(err)
	}
	if _, err := lookupCaptureRecord(root, target); err != nil {
		t.Fatalf("DLQ retry ref did not protect %s: %v", target, err)
	}
}
