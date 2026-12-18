package instruction

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const nextRecordID = "2026-01-02T03-04-06.006Z_pid123_abcd5678"

func captureFixture(t *testing.T) (*fsq.DeliveryRoot, string, CaptureConfig, TerminalInput) {
	t.Helper()
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	id, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	at := time.Date(2026, 12, 9, 18, 0, 0, 0, time.UTC)
	cfg := defaultCaptureConfig(root, "lead")
	cfg.Enabled, cfg.Harness = true, "claude"
	cfg.NativeSession, cfg.TargetID, cfg.Instance = "session-1", "cc-lead", "instance-1"
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	input := TerminalInput{Harness: "claude", NativeSession: "session-1", Seat: "lead",
		TargetID: "cc-lead", Instance: "instance-1", EventID: testMessageID,
		Interactive: true, ObservedAt: at}
	return root, path, cfg, input
}

// #2585 review: neither writer starts with an enabled binding.
func TestWriteCaptureConfigSerializesDuplicateSeatRefusal(t *testing.T) {
	root, _, cfg, _ := captureFixture(t)
	off := cfg
	off.Enabled = false
	if err := WriteCaptureConfig(root, off); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root.Base(), "team-lead"); err != nil {
		t.Fatal(err)
	}
	other := cfg
	other.Seat = "team-lead"
	start := make(chan struct{})
	errors := make(chan error, 2)
	var writers sync.WaitGroup
	for _, candidate := range []CaptureConfig{cfg, other} {
		writers.Add(1)
		go func() {
			defer writers.Done()
			<-start
			errors <- WriteCaptureConfig(root, candidate)
		}()
	}
	close(start)
	writers.Wait()
	close(errors)
	var succeeded, refused int
	for err := range errors {
		if err == nil {
			succeeded++
		} else if strings.Contains(err.Error(), "already enabled for owner capture") {
			refused++
		} else {
			t.Fatal(err)
		}
	}
	if succeeded != 1 || refused != 1 {
		t.Fatalf("concurrent duplicate writes: succeeded=%d refused=%d", succeeded, refused)
	}
}

func TestCaptureConfigRejectsReservedOwnerSeat(t *testing.T) {
	root, _, cfg, _ := captureFixture(t)
	cfg.Seat = thread.HumanHandle
	if err := WriteCaptureConfig(root, cfg); err == nil {
		t.Fatal("enabled capture accepted the reserved owner mailbox as a lead seat")
	}
}

func TestCaptureAllocatesDisplayAlias(t *testing.T) {
	root, _, _, input := captureFixture(t)
	started, err := StartNumbering(root)
	if err != nil || !started {
		t.Fatalf("StartNumbering = %v, %v", started, err)
	}
	input.Words = "exact owner words"
	result, err := CaptureTerminal(root, input)
	if err != nil || !result.Captured {
		t.Fatalf("CaptureTerminal = %#v, %v", result, err)
	}
	index, err := displayid.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	alias, found := index.Lookup(displayid.KindOwnerRecord, displayid.Target{Root: "base", ID: input.EventID})
	if !found || alias != fmt.Sprintf("OR-%04d", 1) {
		t.Fatalf("capture alias = %q, %v", alias, found)
	}
}

// PR #2716 review: a rollback reader accepts agy settings, but CaptureTerminal
// must refuse them before writing an unverifiable owner record.
func TestReadCaptureConfigAcceptsAgyBeforeWriter(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.Harness = "agy"
	cfg.NativeSession = "agy-session"
	cfg.TargetID = "agy:lead"
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Join("agents", "lead", "extensions", "instructions"), "capture.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadCaptureConfig(root, "lead")
	if err != nil || !got.Enabled || got.Harness != "agy" || got.NativeSession != "agy-session" {
		t.Fatalf("agy reader config = %+v, %v", got, err)
	}
	if err := WriteCaptureConfig(root, cfg); err == nil {
		t.Fatal("the reader-only config writer accepted agy")
	}
	input.Harness = "agy"
	input.NativeSession = cfg.NativeSession
	input.TargetID = cfg.TargetID
	input.Words = "reader support must not open the writer"
	captured, err := CaptureTerminal(root, input)
	if err != nil || captured.Captured || captured.Reason != "capture_harness_unsupported" {
		t.Fatalf("reader-only agy capture = %+v, %v", captured, err)
	}
	if _, err := Lookup(root, root.Base(), input.EventID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reader-only agy input wrote evidence: %v", err)
	}

	cleanupStarted := make(chan struct{})
	releaseCleanup := make(chan struct{})
	cleanupDone := make(chan error, 1)
	go func() {
		cleanupDone <- withOwnerEvidenceCleanupLock(root, func() error {
			close(cleanupStarted)
			<-releaseCleanup
			return nil
		})
	}()
	<-cleanupStarted
	captured, err = CaptureTerminal(root, input)
	close(releaseCleanup)
	if cleanupErr := <-cleanupDone; cleanupErr != nil {
		t.Fatal(cleanupErr)
	}
	if err != nil || captured.Captured || captured.Reason != "capture_harness_unsupported" {
		t.Fatalf("reader-only agy capture during cleanup = %+v, %v", captured, err)
	}
	if evidence, err := OwnerEvidenceReference(root, input.EventID); err != nil || evidence {
		t.Fatalf("reader-only agy input staged evidence during cleanup = %v, %v", evidence, err)
	}

	input.SourceBodySHA256 = Digest(input.Words)
	proof, stagedData, reason, err := prepareCaptureMessage(root, cfg, input)
	if err != nil || reason != "" {
		t.Fatalf("prepare agy capture = %q, %v", reason, err)
	}
	proof.Source.Method = "UserPromptSubmit"
	msg, err := format.ParseMessage(stagedData)
	if err != nil {
		t.Fatal(err)
	}
	msg.Header.Context = map[string]any{CaptureContext: proof}
	stagedData, err = msg.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if err := stageCaptureMessage(root, input.EventID, stagedData); err != nil {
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
		t.Fatalf("reader-only agy staged record became visible: %v", err)
	}
}

// PR #2716 review: a rollback reader accepts Codex settings, but
// CaptureTerminal must refuse them before writing an unverifiable owner record.
func TestReadCaptureConfigAcceptsCodexBeforeWriter(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.Harness = "codex"
	cfg.NativeSession = "01a165af-5f6d-7270-bb60-671490b46ea1"
	cfg.TargetID = "codex:01a165af5f6d7270bb60671490b46ea1"
	cfg.Instance = "0123456789abcdef0123456789abcdef"
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Join("agents", "lead", "extensions", "instructions"), "capture.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadCaptureConfig(root, "lead")
	if err != nil || !got.Enabled || got.Harness != "codex" || got.NativeSession != cfg.NativeSession || got.TargetID != cfg.TargetID || got.Instance != cfg.Instance {
		t.Fatalf("Codex reader config = %+v, %v", got, err)
	}
	if err := WriteCaptureConfig(root, cfg); err == nil {
		t.Fatal("the reader-only config writer accepted Codex")
	}
	input.Harness = cfg.Harness
	input.NativeSession = cfg.NativeSession
	input.TargetID = cfg.TargetID
	input.Instance = cfg.Instance
	input.Words = "reader support must not open the writer"
	captured, err := CaptureTerminal(root, input)
	if err != nil || captured.Captured || captured.Reason != "capture_harness_unsupported" {
		t.Fatalf("reader-only Codex capture = %+v, %v", captured, err)
	}
	if _, err := Lookup(root, root.Base(), input.EventID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reader-only Codex input wrote evidence: %v", err)
	}

	cleanupStarted := make(chan struct{})
	releaseCleanup := make(chan struct{})
	cleanupDone := make(chan error, 1)
	go func() {
		cleanupDone <- withOwnerEvidenceCleanupLock(root, func() error {
			close(cleanupStarted)
			<-releaseCleanup
			return nil
		})
	}()
	<-cleanupStarted
	captured, err = CaptureTerminal(root, input)
	close(releaseCleanup)
	if cleanupErr := <-cleanupDone; cleanupErr != nil {
		t.Fatal(cleanupErr)
	}
	if err != nil || captured.Captured || captured.Reason != "capture_harness_unsupported" {
		t.Fatalf("reader-only Codex capture during cleanup = %+v, %v", captured, err)
	}
	if evidence, err := OwnerEvidenceReference(root, input.EventID); err != nil || evidence {
		t.Fatalf("reader-only Codex input staged evidence during cleanup = %v, %v", evidence, err)
	}

	input.SourceBodySHA256 = Digest(input.Words)
	proof, stagedData, reason, err := prepareCaptureMessage(root, cfg, input)
	if err != nil || reason != "" {
		t.Fatalf("prepare Codex capture = %q, %v", reason, err)
	}
	proof.Source.Method = "UserPromptSubmit"
	msg, err := format.ParseMessage(stagedData)
	if err != nil {
		t.Fatal(err)
	}
	msg.Header.Context = map[string]any{CaptureContext: proof}
	stagedData, err = msg.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if err := stageCaptureMessage(root, input.EventID, stagedData); err != nil {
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

func TestCapturePrunesOldestByTimestampRetention(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxRecords = 2
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	ids := []string{"age-oldest", "age-middle", "age-newest"}
	for i, id := range ids {
		input.EventID = id
		input.Words = "exact " + id
		input.ObservedAt = start.Add(time.Duration(i) * 100 * time.Millisecond)
		got, err := CaptureTerminal(root, input)
		if err != nil || !got.Captured {
			t.Fatalf("capture %s: %#v, %v", id, got, err)
		}
	}
	if _, err := Lookup(root, "", ids[0]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("oldest record was not pruned: %v", err)
	}
	for _, id := range ids[1:] {
		if _, err := Lookup(root, "", id); err != nil {
			t.Fatalf("newer record %s was pruned: %v", id, err)
		}
	}
}

func TestCaptureRetentionAtCapRemovesOnlyExpiredEvidence(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxRecords = 2
	cfg.MaxAgeSeconds = 60
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	writeExpiredPruneRecord(t, root, cfg, "age-expired", input.ObservedAt.Add(-time.Hour))
	for i, id := range []string{"age-current-a", "age-current-b"} {
		input.EventID = id
		input.Words = "current " + id
		input.ObservedAt = input.ObservedAt.Add(time.Duration(i) * time.Millisecond)
		if _, err := CaptureTerminal(root, input); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Lookup(root, "", "age-expired"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired evidence remains: %v", err)
	}
	for _, id := range []string{"age-current-a", "age-current-b"} {
		if _, err := Lookup(root, "", id); err != nil {
			t.Fatalf("unexpired evidence at the cap was pruned: %v", err)
		}
	}
}

func TestCapturePreservesExactWordsAndReplaysOneSourceEvent(t *testing.T) {
	for _, words := range []string{
		"First line\nlast line", // Deliberately no final newline.
		"First line\r\nlast line\r\n",
		"trailing spaces  \r\nnext line\t ",
		"Unicode: café / שלום / 世界\nlast line",
	} {
		root, _, _, input := captureFixture(t)
		input.Words = words
		got, err := CaptureTerminal(root, input)
		if err != nil || !got.Captured {
			t.Fatalf("capture = %#v, %v", got, err)
		}
		created := input.ObservedAt
		input.ObservedAt = created.Add(time.Hour)
		again, err := CaptureTerminal(root, input)
		if err != nil || again.ID != got.ID {
			t.Fatalf("replay = %#v, %v", again, err)
		}
		r, err := Lookup(root, "", testMessageID)
		if err != nil {
			t.Fatal(err)
		}
		if r.Words != words || r.Type != "terminal_capture" || r.Created != created.Format(time.RFC3339Nano) {
			t.Fatalf("record = %#v", r)
		}
		if !r.Verify().OwnerVerified {
			t.Fatalf("proof = %#v", r.Verify())
		}
		data, err := root.ReadRegularNoFollow(filepath.Join("agents", thread.HumanHandle, "outbox", "sent", testMessageID+".md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(string(data), "---\n"+words) || strings.HasSuffix(string(data), words+"\n") {
			t.Fatalf("stored body was rewritten: %q", data)
		}
		input.Words = "a different body for the same event"
		if _, err := CaptureTerminal(root, input); err == nil || !strings.Contains(err.Error(), "different existing owner record") {
			t.Fatalf("same-source conflict = %v", err)
		}
		r, err = Lookup(root, "", testMessageID)
		if err != nil || r.Words != words {
			t.Fatalf("conflict changed the source: %#v, %v", r, err)
		}
	}
}

func TestCaptureRequiresInteractiveInputAtTheBoundLeadTerminal(t *testing.T) {
	for _, edit := range []struct {
		name     string
		change   func(*TerminalInput)
		disabled bool
	}{
		{name: "RPC input", change: func(i *TerminalInput) { i.Interactive = false }},
		{name: "another session", change: func(i *TerminalInput) { i.NativeSession = "another" }},
		{name: "unconfigured seat", change: func(i *TerminalInput) { i.Seat = "coder" }, disabled: true},
		{name: "wrong harness", change: func(i *TerminalInput) { i.Harness = "pi" }},
		{name: "another attachment", change: func(i *TerminalInput) { i.Instance = "another" }},
		{name: "wrong source digest", change: func(i *TerminalInput) { i.SourceBodySHA256 = Digest("another event") }},
	} {
		t.Run(edit.name, func(t *testing.T) {
			root, _, _, input := captureFixture(t)
			edit.change(&input)
			input.Words = "do not capture this"
			got, err := CaptureTerminal(root, input)
			if got.Captured || (edit.disabled && (err != nil || got.Reason != "capture_disabled")) || (!edit.disabled && err == nil) {
				t.Fatalf("capture = %#v, %v", got, err)
			}
			entries, err := root.ReadDir(filepath.Join("agents", thread.HumanHandle, "outbox", "sent"))
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.HasSuffix(e.Name(), ".md") {
					t.Fatalf("untrusted input wrote %s", e.Name())
				}
			}
		})
	}
}

func TestCaptureSwitchAndUnknownSettingsRemainDistinct(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	input.Words = "a real command"
	first, err := CaptureTerminal(root, input)
	if err != nil || !first.Captured {
		t.Fatalf("first = %#v, %v", first, err)
	}
	cfg.Enabled = false
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	input.EventID = nextRecordID
	got, err := CaptureTerminal(root, input)
	if err != nil || got.Captured || got.Reason != "capture_disabled" {
		t.Fatalf("disabled = %#v, %v", got, err)
	}
	if _, err := root.WriteFileAtomic(filepath.Dir(captureConfigPath("lead")), filepath.Base(captureConfigPath("lead")), []byte(`{"schema":1,"unknown":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCaptureConfig(root, "lead"); err == nil {
		t.Fatal("malformed settings became capture-off")
	}
	if _, err := CaptureTerminal(root, input); err == nil {
		t.Fatal("malformed settings enabled a capture")
	}
	if _, err := Lookup(root, "", first.ID[strings.LastIndex(first.ID, "#")+1:]); err != nil {
		t.Fatalf("existing verified record disappeared: %v", err)
	}
}

func TestCaptureIgnoresFixedAMQNotices(t *testing.T) {
	root, _, _, input := captureFixture(t)
	for _, text := range []string{harness.Doorbell, harness.LegacyDoorbell, harness.FallbackDoorbell, ": " + harness.FallbackDoorbell} {
		input.Words = text
		got, err := CaptureTerminal(root, input)
		if err != nil || got.Captured || got.Reason != "amq_wake_notice" {
			t.Fatalf("notice = %q, %#v, %v", text, got, err)
		}
	}
	if _, err := Lookup(root, "", testMessageID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("notice record: %v", err)
	}
}

func TestCaptureRetentionCountsUniqueEvidenceAndPreservesPromotedReferences(t *testing.T) {
	root, _, cfg, input := captureFixture(t)
	cfg.MaxRecords = 1
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	input.Words = "old evidence"
	first, err := CaptureTerminal(root, input)
	if err != nil {
		t.Fatal(err)
	}
	// A second copy is the same retained record, not another item to count.
	data, err := root.ReadRegularNoFollow(filepath.Join("agents", thread.HumanHandle, "outbox", "sent", testMessageID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fsq.DeliverToInbox(root, thread.HumanHandle, testMessageID+".md", data); err != nil {
		t.Fatal(err)
	}
	promoted := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: nextRecordID,
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: CaptureThread,
		Kind: format.KindDecision, Created: input.ObservedAt.Add(time.Second).Format(time.RFC3339Nano),
		Refs: []string{testMessageID}}, Body: "promote the captured evidence\n"}
	encoded, err := promoted.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Join("agents", thread.HumanHandle, "outbox", "sent"), nextRecordID+".md", encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	input.EventID, input.Words = nextRecordID+"-raw", "new evidence"
	second, err := CaptureTerminal(root, input)
	if err != nil || !second.Captured {
		t.Fatalf("second capture = %#v, %v", second, err)
	}
	if first.ID == second.ID {
		t.Fatal("new evidence reused the old id")
	}
	input.EventID, input.Words = nextRecordID+"-newer", "newest evidence"
	writeExpiredPruneRecord(t, root, cfg, input.EventID, input.ObservedAt.Add(time.Second))
	paths, err := PruneCaptures(root, input.ObservedAt.Add(2*time.Second), false)
	if err != nil || len(paths) != 1 {
		t.Fatalf("unbounded retention = %v, %v", paths, err)
	}
	secondID := second.ID[strings.LastIndex(second.ID, "#")+1:]
	if _, err := Lookup(root, "", secondID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unreferenced evidence was not pruned: %v", err)
	}
	if _, err := Lookup(root, "", testMessageID); err != nil {
		t.Fatalf("reference protected original: %v", err)
	}
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxOutboxSent} {
		if _, err := root.Stat(filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, leaf), testMessageID+".md")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLookupStaysOnItsAuthorizedRootAfterAliasReplacement(t *testing.T) {
	f := newOwnerFixture(t, format.KindTodo, "original record\n")
	identityInfo := f.root.FileInfo()
	if identityInfo == nil {
		t.Fatal("pinned root has no identity")
	}
	original := f.path + ".moved"
	if err := os.Rename(f.path, original); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureRootDirs(f.path); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(f.path, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	forged := f.msg
	forged.Body = "phony replacement\n"
	data, err := forged.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(f.path, thread.HumanHandle), testMessageID+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	ambient, err := thread.CollectNamed(f.path, f.msg.Header.Thread, []string{thread.HumanHandle}, []string{testMessageID}, true)
	if err != nil || len(ambient) != 1 || ambient[0].Body != "phony replacement\n" {
		t.Fatalf("ambient lookup did not read the replacement: %#v, %v", ambient, err)
	}
	got, err := Lookup(f.root, "", testMessageID)
	if err != nil && !errors.Is(err, fsq.ErrDeliveryRootChanged) {
		t.Fatalf("pinned lookup = %#v, %v", got, err)
	}
	if err == nil && got.Words != "original record\n" {
		t.Fatalf("pinned lookup read the replacement: %#v", got)
	}
}
