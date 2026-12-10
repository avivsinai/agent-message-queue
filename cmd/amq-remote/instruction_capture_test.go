package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/remote/registry"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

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
	record := captureOwnerPrompt(verify, path, "lead", &warnings)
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

	// OI-F4: a granted stub never reaches the terminal verifier or the evidence store.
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

	// OI-F1: an injected cross-session message is skipped without an owner warning.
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
	record = captureOwnerPrompt(func(core.PromptReport) bool { checked++; return false }, path, "lead", &warnings)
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

	req.EventID = "input-injected-wake-004"
	req.Words = "a typed owner question\r\n" + harness.Doorbell
	req.SourceBodySHA256 = instruction.Digest(req.Words)
	warningsBefore = warnings.Len()
	record = captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, "lead", &warnings)
	record(req)
	note := warnings.String()[warningsBefore:]
	if !strings.Contains(note, "skipped amq_injected_input") || strings.Contains(note, req.Words) {
		t.Fatalf("wake suppression notice = %q", note)
	}
	if _, err := instruction.Lookup(root, "", req.EventID); err == nil {
		t.Fatal("a prompt containing a wake line became owner evidence")
	}
}

func TestPromptOwnerCaptureDoesNotBlockReply(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	handler := withOwnerCapture(func(ipc.PromptRequest) ipc.PromptReply { return ipc.PromptReply{Text: "unchanged"} }, func(ipc.PromptRequest) {
		close(started)
		<-release
	})
	reply := make(chan ipc.PromptReply, 1)
	go func() { reply <- handler(ipc.PromptRequest{Words: "typed owner input"}) }()
	select {
	case got := <-reply:
		if got.Text != "unchanged" {
			t.Fatalf("prompt reply changed: %#v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("prompt reply waited for owner capture")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("capture did not start")
	}
}

type captureTestLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *captureTestLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *captureTestLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestPromptHookCapturesVerifiedClaudeInputEndToEnd(t *testing.T) {
	rootPath := canonicalTempDir(t)
	if err := fsq.EnsureRootDirs(rootPath); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := instruction.WriteCaptureConfig(root, instruction.CaptureConfig{
		Schema: instruction.CaptureSchema, Enabled: true, Seat: "lead", RootNamespace: rootPath,
		Harness: "claude", NativeSession: "sess-abc", TargetID: "cc-owner", Instance: "inst-owner",
		MaxRecords: instruction.DefaultMaxRecords, MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second),
	}); err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(binding.EnvPath, "")
	fakeClaudeSocket(t, home, t.TempDir())
	stateDir, err := os.MkdirTemp("", "amqh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	cfg, err := json.Marshal(map[string]any{"pid": os.Getpid(), "home": home})
	if err != nil {
		t.Fatal(err)
	}
	attachment, err := claude.Factory(context.Background(), registry.FactoryConfig{StateDir: stateDir, Target: "cc-owner", Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	store, err := requests.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ep := core.New(core.Config{Store: store, Consent: func(string, string) bool { return true }})
	ep.SetGrant(func(string, string, string) string { return "" })
	t.Cleanup(func() { _ = ep.Close() })
	ep.Register(attachment)
	// The endpoint generates its attachment instance; bind the owner's explicit
	// opt-in to the live instance, not to a guessed session name.
	captureConfig, err := instruction.ReadCaptureConfig(root, "lead")
	if err != nil {
		t.Fatal(err)
	}
	captureConfig.Instance = attachment.(*claude.Attachment).PromptInstance()
	if err := instruction.WriteCaptureConfig(root, captureConfig); err != nil {
		t.Fatal(err)
	}
	server, err := ipc.Listen(stateDir, ep)
	if err != nil {
		t.Fatal(err)
	}
	var logs captureTestLog
	server.SetPromptHandler(promptHandlerWithOwnerCapture(ep, rootPath, "lead", &logs))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = server.Serve(ctx) }()

	words := "source_native_text=typed\r\n\ufeff	keep exact owner bytes "
	input, err := json.Marshal(map[string]string{"session_id": "sess-abc", "permission_mode": "default",
		"prompt": words, "hook_event_name": "UserPromptSubmit"})
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if code := claudeSubcommand([]string{"prompt-hook"}, bytes.NewReader(input), &output); code != 0 || output.Len() != 0 {
		t.Fatalf("prompt hook code = %d, output = %q", code, output.String())
	}
	outbox := fsq.AgentOutboxSent(rootPath, thread.HumanHandle)
	deadline := time.Now().Add(3 * time.Second)
	var eventID string
	for time.Now().Before(deadline) {
		entries, err := os.ReadDir(outbox)
		if err == nil && len(entries) == 1 && filepath.Ext(entries[0].Name()) == ".md" {
			eventID = strings.TrimSuffix(entries[0].Name(), ".md")
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if eventID == "" {
		t.Fatalf("native prompt hook wrote no evidence: %q", logs.String())
	}
	record, err := instruction.Lookup(root, "", eventID)
	if err != nil || record.Words != words || !record.Verify().OwnerVerified {
		t.Fatalf("record = %#v, verification = %#v, %v", record, record.Verify(), err)
	}
	raw, err := os.ReadFile(filepath.Join(outbox, eventID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(raw, []byte(words)) || bytes.HasSuffix(raw, []byte(words+"\n")) || strings.Contains(logs.String(), words) {
		t.Fatal("hook changed the prompt bytes or copied them into its log")
	}
}
