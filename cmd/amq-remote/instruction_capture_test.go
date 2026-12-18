package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// PR review: a staged capture reported saved without an alias.
func TestOwnerPromptCaptureDuringCleanupAllocatesAlias(t *testing.T) {
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	cfg := instruction.CaptureConfig{Schema: instruction.CaptureSchema, Enabled: true, Seat: "owner-terminal",
		RootNamespace: path, Harness: "claude", NativeSession: "sess-cl", TargetID: "cc-cl",
		Instance: "inst-cl", MaxRecords: instruction.DefaultMaxRecords,
		MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second)}
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	if started, err := instruction.StartNumbering(root); err != nil || !started {
		t.Fatalf("start = %v %v", started, err)
	}
	if err := root.EnsureAgentDirs(thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	file, err := root.OpenLockFile("agents/"+thread.HumanHandle, fsq.OwnerEvidenceCleanupLock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if ok, err := lock.TryLock(file); err != nil || !ok {
		t.Fatalf("cleanup lock: %v %v", ok, err)
	}
	defer func() { _ = lock.Unlock(file) }()
	words := "owner words during cleanup"
	request := ipc.PromptRequest{TargetID: cfg.TargetID, Instance: cfg.Instance,
		NativeSession: cfg.NativeSession, Mode: "default", Words: words,
		EventID: "input-cleanup-001", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
		SourceBodySHA256: instruction.Digest(words)}
	var warnings bytes.Buffer
	reply := captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, &warnings)(request)
	if reply.CaptureStatus != "saved" {
		t.Fatalf("capture reply = %#v, warnings = %q", reply, warnings.String())
	}
	index, err := displayid.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := index.Lookup(displayid.KindOwnerRecord, displayid.Target{Root: "base", ID: request.EventID}); !found {
		t.Fatal("saved staged capture has no alias")
	}
}

func TestOwnerPromptCaptureRequiresNativeBinding(t *testing.T) {
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	cfg := instruction.CaptureConfig{Schema: instruction.CaptureSchema, Enabled: true, Seat: "lead",
		RootNamespace: path, Harness: "claude", NativeSession: "sess-abc", TargetID: "cc-lead",
		Instance: "inst-abc", MaxRecords: instruction.DefaultMaxRecords,
		MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second)}
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}

	words := "todo: change the example plan\nsecond line without a final newline"
	at := time.Now().UTC().Truncate(time.Millisecond)
	req := ipc.PromptRequest{TargetID: cfg.TargetID, Instance: cfg.Instance,
		NativeSession: cfg.NativeSession, Mode: "default", Words: words,
		EventID: "input-native-001", ObservedAt: at.Format(time.RFC3339Nano),
		SourceBodySHA256: instruction.Digest(words)}
	checked := 0
	verify := func(actual core.PromptReport) bool {
		checked++
		return actual.TargetID == cfg.TargetID && actual.Instance == cfg.Instance && actual.Prompt.NativeSession == cfg.NativeSession
	}
	var warnings bytes.Buffer
	record := captureOwnerPrompt(verify, path, &warnings)
	record(req)
	if checked != 1 {
		t.Fatalf("native attachment checks = %d, want 1", checked)
	}
	got, err := instruction.Lookup(root, "", req.EventID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Words != words || got.Kind != format.KindEvent || !got.Verify().OwnerVerified {
		t.Fatalf("captured record = %#v, verification = %#v", got, got.Verify())
	}
	if !strings.Contains(warnings.String(), "saved evidence "+got.ID) {
		t.Fatalf("successful capture does not name its record ID: %q", warnings.String())
	}
	raw, err := root.ReadRegularNoFollow(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent) + "/" + req.EventID + ".md")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(raw, []byte(words)) || bytes.HasSuffix(raw, []byte(words+"\n")) {
		t.Fatal("captured prompt bytes gained or lost a final newline")
	}

	// A granted stub never reaches the terminal verifier or the evidence store.
	stub := req
	stub.EventID = "input-stub-002"
	stub.StubID = "granted-1"
	checked = 0
	record(stub)
	if checked != 0 {
		t.Fatal("grant stub reached terminal verification")
	}
	if _, err := instruction.Lookup(root, "", stub.EventID); err == nil {
		t.Fatal("grant stub became owner evidence")
	}

	// An injected cross-session message is skipped without an owner warning.
	injected := req
	injected.EventID = "input-injected-003"
	injected.Words = "<cross-session-message channel=\"submit\">agent answer</cross-session-message>"
	injected.SourceBodySHA256 = instruction.Digest(injected.Words)
	warningsBefore := warnings.Len()
	record(injected)
	if warnings.Len() != warningsBefore {
		t.Fatalf("injected input emitted an owner warning: %q", warnings.String()[warningsBefore:])
	}
	if _, err := instruction.Lookup(root, "", injected.EventID); err == nil {
		t.Fatal("injected text became owner evidence")
	}

	// A quote in prompt text does not override a false attachment check.
	req.EventID = "input-unverified-002"
	checked = 0
	record = captureOwnerPrompt(func(core.PromptReport) bool { checked++; return false }, path, &warnings)
	record(req)
	if checked != 1 {
		t.Fatalf("refused attachment checks = %d, want 1", checked)
	}
	if !strings.Contains(warnings.String(), "unverified terminal binding") || strings.Contains(warnings.String(), words) {
		t.Fatalf("refusal warning does not name its reason or copies prompt text: %q", warnings.String())
	}
	if _, err := instruction.Lookup(root, "", req.EventID); err == nil {
		t.Fatal("unverified quote was recorded as owner evidence")
	}

	for _, tc := range []struct {
		name  string
		words string
		quiet bool
	}{
		{name: "wake prefix", words: harness.Doorbell + "\r\na typed owner question"},
		{name: "wake suffix", words: "a typed owner question\r\n" + harness.Doorbell},
		{name: "ordinary wake", words: harness.Doorbell, quiet: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req.EventID = "input-injected-wake-004"
			req.Words = tc.words
			req.SourceBodySHA256 = instruction.Digest(req.Words)
			warningsBefore = warnings.Len()
			record = captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, &warnings)
			record(req)
			note := warnings.String()[warningsBefore:]
			if tc.quiet && note != "" {
				t.Fatalf("ordinary wake notice was logged as an owner skip: %q", note)
			}
			if !tc.quiet && (!strings.Contains(note, "skipped amq_injected_input") || strings.Contains(note, req.Words)) {
				t.Fatalf("wake suppression notice = %q", note)
			}
			if _, err := instruction.Lookup(root, "", req.EventID); err == nil {
				t.Fatal("a prompt containing a wake line became owner evidence")
			}
		})
	}
}

func TestOwnerPromptCaptureLogsStagedEvidenceAsStaged(t *testing.T) {
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	cfg := instruction.CaptureConfig{Schema: instruction.CaptureSchema, Enabled: true, Seat: "lead",
		RootNamespace: path, Harness: "claude", NativeSession: "sess-staged", TargetID: "cc-staged",
		Instance: "inst-staged", MaxRecords: instruction.DefaultMaxRecords,
		MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second)}
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	locked := make(chan struct{})
	release := make(chan struct{})
	unlock := func() { close(release) }
	defer func() {
		select {
		case <-release:
		default:
			unlock()
		}
	}()
	lockDone := make(chan error, 1)
	go func() {
		lockDone <- instruction.WithOwnerEvidenceLock(root, func() error {
			close(locked)
			<-release
			return nil
		})
	}()
	select {
	case <-locked:
	case <-time.After(2 * time.Second):
		t.Fatal("evidence lock was not acquired")
	}
	words := "owner words remain staged until locked readback"
	req := ipc.PromptRequest{TargetID: cfg.TargetID, Instance: cfg.Instance,
		NativeSession: cfg.NativeSession, Mode: "default", Words: words,
		EventID: "input-staged-log-001", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
		SourceBodySHA256: instruction.Digest(words)}
	var warnings bytes.Buffer
	record := captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, &warnings)
	record(req)
	unlock()
	if err := <-lockDone; err != nil {
		t.Fatal(err)
	}
	if _, err := instruction.Lookup(root, "", req.EventID); !errors.Is(err, instruction.ErrNotFound) {
		t.Fatalf("staged capture is visible before locked ingestion: %v", err)
	}
	if strings.Contains(warnings.String(), "saved evidence") {
		t.Fatalf("staged capture was reported as saved: %q", warnings.String())
	}
	if !strings.Contains(warnings.String(), "staged evidence "+path+"#"+req.EventID) {
		t.Fatalf("staged capture does not name its staged record: %q", warnings.String())
	}
}

func TestOwnerPromptCaptureWaitsForEvidenceLock(t *testing.T) {
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	cfg := instruction.CaptureConfig{Schema: instruction.CaptureSchema, Enabled: true, Seat: "lead",
		RootNamespace: path, Harness: "claude", NativeSession: "sess-lock", TargetID: "cc-lock",
		Instance: "inst-lock", MaxRecords: instruction.DefaultMaxRecords,
		MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second)}
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}

	locked := make(chan struct{})
	release := make(chan struct{})
	unlock := func() { close(release) }
	defer func() {
		select {
		case <-release:
		default:
			unlock()
		}
	}()
	lockDone := make(chan error, 1)
	go func() {
		lockDone <- instruction.WithOwnerEvidenceLock(root, func() error {
			close(locked)
			<-release
			return nil
		})
	}()
	select {
	case <-locked:
	case <-time.After(2 * time.Second):
		t.Fatal("evidence lock was not acquired")
	}

	words := "owner words survive a busy lifecycle commit"
	req := ipc.PromptRequest{TargetID: cfg.TargetID, Instance: cfg.Instance,
		NativeSession: cfg.NativeSession, Mode: "default", Words: words,
		EventID: "input-lock-wait-004", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
		SourceBodySHA256: instruction.Digest(words)}
	verified := make(chan struct{})
	var warnings bytes.Buffer
	capture := captureOwnerPrompt(func(core.PromptReport) bool {
		close(verified)
		return true
	}, path, &warnings)
	done := make(chan struct{})
	handler := withOwnerCapture(func(ipc.PromptRequest) ipc.PromptReply {
		return ipc.PromptReply{Text: "must not be revived"}
	}, func(req ipc.PromptRequest) {
		defer close(done)
		capture(req)
	})
	if reply := handler(req); reply != (ipc.PromptReply{}) {
		t.Fatalf("full capture request ran the grant handler: %#v", reply)
	}
	select {
	case <-verified:
	case <-time.After(time.Second):
		t.Fatal("capture did not verify its terminal")
	}
	// Stay above the legacy 750 ms wait and below the two-second capture bound.
	// The verifier signal proves that capture started before this interval.
	select {
	case <-done:
		t.Fatalf("capture ended while the evidence lock was held: %q", warnings.String())
	case <-time.After(1200 * time.Millisecond):
	}
	unlock()
	if err := <-lockDone; err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("capture did not finish after the lock was released")
	}
	record, err := instruction.Lookup(root, "", req.EventID)
	if err != nil || record.Words != words || !record.Verify().OwnerVerified {
		t.Fatalf("delayed capture = %#v, verification = %#v, %v; warnings = %q", record, record.Verify(), err, warnings.String())
	}
}

func TestPromptOwnerCaptureDoesNotReviveClaudeGrant(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	grantCalled := make(chan struct{}, 1)
	handler := withOwnerCapture(func(ipc.PromptRequest) ipc.PromptReply {
		grantCalled <- struct{}{}
		return ipc.PromptReply{Text: "must not be revived"}
	}, func(ipc.PromptRequest) {
		close(started)
		<-release
	})
	if got := handler(ipc.PromptRequest{Words: "observed owner input"}); got != (ipc.PromptReply{}) {
		t.Fatalf("Claude prompt reply changed: %#v", got)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("capture did not start")
	}
	select {
	case <-grantCalled:
		t.Fatal("full capture request invoked the grant handler")
	default:
	}
	close(release)
}

func TestOwnerPromptCaptureWriteFailureIsUnknown(t *testing.T) {
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	cfg := instruction.CaptureConfig{Schema: instruction.CaptureSchema, Enabled: true, Seat: "lead",
		RootNamespace: path, Harness: "claude", NativeSession: "sess-write", TargetID: "cc-write",
		Instance: "inst-write", MaxRecords: instruction.DefaultMaxRecords,
		MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second)}
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	words := "submitted capture whose evidence write fails"
	reply := captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, io.Discard)(ipc.PromptRequest{
		TargetID: cfg.TargetID, Instance: cfg.Instance, NativeSession: cfg.NativeSession,
		Words: words, EventID: "invalid/evidence-path", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
		SourceBodySHA256: instruction.Digest(words),
	})
	if reply.CaptureStatus != "unknown" {
		t.Fatalf("post-submit capture error = %#v", reply)
	}
}

func TestPromptCapturePostSubmitFailureHasUnknownOutcome(t *testing.T) {
	old := openPromptCapture
	t.Cleanup(func() { openPromptCapture = old })
	openPromptCapture = func(string, ipc.PromptRequest, time.Duration) (promptCaptureChannel, ipc.PromptReply, error) {
		return captureChannelFunc(func(ipc.PromptRequest, time.Duration) (ipc.PromptReply, error) {
			return ipc.PromptReply{}, io.ErrUnexpectedEOF
		}), ipc.PromptReply{Capture: true}, nil
	}
	in := claude.PromptHookInput{SessionID: "sess", Words: "owner words", EventID: "event-unknown",
		ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), SourceBodySHA256: instruction.Digest("owner words")}
	var stderr bytes.Buffer
	result := reportPromptEndpointStatus(t.TempDir(), "target", "instance", in, "", io.Discard, &stderr, time.Now().Add(time.Second))
	if result.captureStatus != "unknown" {
		t.Fatalf("post-submit outcome = %q", result.captureStatus)
	}
	if !strings.Contains(stderr.String(), "outcome unknown") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

type captureChannelFunc func(ipc.PromptRequest, time.Duration) (ipc.PromptReply, error)

func (f captureChannelFunc) Send(req ipc.PromptRequest, within time.Duration) (ipc.PromptReply, error) {
	return f(req, within)
}
func (captureChannelFunc) Close() error { return nil }

// Regression: a closed zap gate must refuse a live capture with no write.
// Bead: agent-message-queue-rywg
func TestOwnerPromptCaptureClosedGateRefuses(t *testing.T) {
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	cfg := instruction.CaptureConfig{Schema: instruction.CaptureSchema, Enabled: true, Seat: "lead",
		RootNamespace: path, Harness: "claude", NativeSession: "sess-abc", TargetID: "cc-lead",
		Instance: "inst-abc", MaxRecords: instruction.DefaultMaxRecords,
		MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second)}
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}

	// Register the slot and close the gate.
	control := t.TempDir() + "/control"
	if err := zapgate.SlotAdd(path, control, "local", "local"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(path); err != nil {
		t.Fatal(err)
	}

	words := "this prompt must not be recorded\n"
	at := time.Now().UTC().Truncate(time.Millisecond)
	req := ipc.PromptRequest{TargetID: cfg.TargetID, Instance: cfg.Instance,
		NativeSession: cfg.NativeSession, Mode: "default", Words: words,
		EventID: "input-gate-001", ObservedAt: at.Format(time.RFC3339Nano),
		SourceBodySHA256: instruction.Digest(words)}
	verify := func(actual core.PromptReport) bool { return true }
	var warnings bytes.Buffer
	record := captureOwnerPrompt(verify, path, &warnings)
	reply := record(req)
	if reply.CaptureStatus != "refused" {
		t.Fatalf("capture status = %q, want refused", reply.CaptureStatus)
	}
	if !strings.Contains(warnings.String(), "not recorded") {
		t.Fatalf("no visible refusal: %q", warnings.String())
	}
	// No evidence file must exist.
	_, err = instruction.Lookup(root, "", req.EventID)
	if err == nil {
		t.Fatal("capture wrote evidence despite closed gate")
	}
}
