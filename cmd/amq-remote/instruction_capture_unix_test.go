//go:build unix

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

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/remote/registry"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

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
	// The bound server owns the capture seat. Ambient shell identity and agent
	// markers cannot replace it; only the generic shell receiver uses that guard.
	t.Setenv("AM_ME", "coder")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "agent-session")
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
	for time.Now().Before(deadline) {
		if strings.Contains(logs.String(), "owner-input capture "+eventID+": saved evidence") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), "owner-input capture "+eventID+": saved evidence") {
		t.Fatalf("prompt hook capture did not finish before cleanup: %q", logs.String())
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
