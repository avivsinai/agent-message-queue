//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type verifiedPromptFixture struct {
	rootPath      string
	root          *fsq.DeliveryRoot
	config        instruction.CaptureConfig
	home          string
	stateDir      string
	ep            *core.Endpoint
	stopServe     context.CancelFunc
	bindingChecks chan struct{}
	requests      chan ipc.PromptRequest
	logs          captureTestLog
}

func newVerifiedPromptFixture(t *testing.T) *verifiedPromptFixture {
	t.Helper()
	fixture := &verifiedPromptFixture{requests: make(chan ipc.PromptRequest, 4), bindingChecks: make(chan struct{}, 16)}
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
	handler := promptHandlerWithOwnerCapture(ep, rootPath, "lead", &fixture.logs)
	binding := ownerCaptureBinding(ep.NativePromptLocatorValid, rootPath, "lead")
	server.SetCaptureBinding(func(req ipc.PromptRequest) bool {
		ok := binding(req)
		fixture.bindingChecks <- struct{}{}
		return ok
	})
	ep.SetBindingChangedHandler(server.RevokeCaptureBindings)
	server.SetPromptHandler(func(r ipc.PromptRequest) ipc.PromptReply {
		fixture.requests <- r
		return handler(r)
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = server.Serve(ctx) }()
	fixture.rootPath = rootPath
	fixture.root = root
	fixture.config = captureConfig
	fixture.home = home
	fixture.stateDir = stateDir
	fixture.ep = ep
	fixture.stopServe = cancel
	return fixture
}

func (f *verifiedPromptFixture) saveConfig(t *testing.T) {
	t.Helper()
	if err := instruction.WriteCaptureConfig(f.root, f.config); err != nil {
		t.Fatal(err)
	}
}

func (f *verifiedPromptFixture) waitForEvidence(t *testing.T, want bool) string {
	t.Helper()
	outbox := fsq.AgentOutboxSent(f.rootPath, thread.HumanHandle)
	deadline := time.Now().Add(3 * time.Second)
	for {
		entries, err := os.ReadDir(outbox)
		if err == nil {
			var eventID string
			for _, entry := range entries {
				if filepath.Ext(entry.Name()) == ".md" {
					if eventID != "" {
						t.Fatalf("native prompt hook wrote multiple evidence records in %s", outbox)
					}
					eventID = strings.TrimSuffix(entry.Name(), ".md")
				}
			}
			if eventID != "" {
				if !want {
					t.Fatalf("unapproved endpoint wrote evidence %s", eventID)
				}
				for time.Now().Before(deadline) {
					if strings.Contains(f.logs.String(), "owner-input capture "+eventID+": saved evidence") {
						return eventID
					}
					time.Sleep(10 * time.Millisecond)
				}
				t.Fatalf("prompt hook capture did not finish before cleanup: %q", f.logs.String())
			}
		}
		if !want {
			return ""
		}
		if time.Now().After(deadline) {
			t.Fatalf("native prompt hook wrote no evidence: %q", f.logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPromptHookCapturesVerifiedClaudeInputEndToEnd(t *testing.T) {
	fixture := newVerifiedPromptFixture(t)
	words := "source_native_text=typed\r\n\ufeff\tkeep exact owner bytes "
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
	eventID := fixture.waitForEvidence(t, true)
	record, err := instruction.Lookup(fixture.root, "", eventID)
	if err != nil || record.Words != words || !record.Verify().OwnerVerified {
		t.Fatalf("record = %#v, verification = %#v, %v", record, record.Verify(), err)
	}
	raw, err := os.ReadFile(filepath.Join(fsq.AgentOutboxSent(fixture.rootPath, thread.HumanHandle), eventID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(raw, []byte(words)) || bytes.HasSuffix(raw, []byte(words+"\n")) || strings.Contains(fixture.logs.String(), words) {
		t.Fatal("hook changed the prompt bytes or copied them into its log")
	}
}

func (f *verifiedPromptFixture) openCaptureConsent(t *testing.T, eventID, words string) (*ipc.PromptCaptureSession, ipc.PromptRequest) {
	t.Helper()
	probe := ipc.PromptRequest{TargetID: f.config.TargetID, Instance: f.config.Instance,
		NativeSession: f.config.NativeSession, Mode: "default", WaitMS: 1000, CaptureProbe: true}
	session, reply, err := ipc.OpenPromptCapture(f.stateDir, probe, 2*time.Second)
	if err != nil || session == nil || !reply.Capture {
		t.Fatalf("capture consent = %#v, %v", reply, err)
	}
	return session, ipc.PromptRequest{TargetID: probe.TargetID, Instance: probe.Instance,
		NativeSession: probe.NativeSession, Mode: probe.Mode, WaitMS: 1000, Words: words,
		EventID: eventID, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), SourceBodySHA256: instruction.Digest(words)}
}

func (f *verifiedPromptFixture) waitBindingChecks(t *testing.T, count int) {
	t.Helper()
	for range count {
		select {
		case <-f.bindingChecks:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for the live binding check")
		}
	}
}

func TestPromptCaptureNativeRebindClosesConsent(t *testing.T) {
	fixture := newVerifiedPromptFixture(t)
	session, full := fixture.openCaptureConsent(t, "native-rebind-content", "content after native rebind")
	// Wait for the endpoint's pre-read check. The native session then changes
	// without Register, matching the live session-switch path.
	fixture.waitBindingChecks(t, 2)
	path := filepath.Join(fixture.home, ".claude", "sessions", fmt.Sprintf("%d.json", os.Getpid()))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var registry map[string]any
	if err := json.Unmarshal(raw, &registry); err != nil {
		t.Fatal(err)
	}
	registry["sessionId"] = "sess-rebound"
	raw, err = json.Marshal(registry)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Send(full, time.Second); err == nil {
		t.Fatal("content send succeeded after the native session changed")
	}
	if len(fixture.requests) != 1 {
		t.Fatalf("native rebind received %d frames, want only the probe", len(fixture.requests))
	}
	fixture.waitForEvidence(t, false)
}

func TestPromptCaptureDisableAfterConfirmClosesConsent(t *testing.T) {
	fixture := newVerifiedPromptFixture(t)
	session, full := fixture.openCaptureConsent(t, "capture-off-content", "content after capture is disabled")
	fixture.waitBindingChecks(t, 2)
	fixture.config.Enabled = false
	fixture.saveConfig(t)
	if _, err := session.Send(full, time.Second); err == nil {
		t.Fatal("content send succeeded after capture was disabled")
	}
	if len(fixture.requests) != 1 {
		t.Fatalf("capture-off received %d frames, want only the probe", len(fixture.requests))
	}
	fixture.waitForEvidence(t, false)
}

func TestPromptCaptureAttachmentRebindClosesConsent(t *testing.T) {
	fixture := newVerifiedPromptFixture(t)
	session, full := fixture.openCaptureConsent(t, "attachment-rebind-content", "content after attachment rebind")
	newStateDir, err := os.MkdirTemp("", "amqh-rebind")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(newStateDir) })
	cfg, err := json.Marshal(map[string]any{"pid": os.Getpid(), "home": fixture.home})
	if err != nil {
		t.Fatal(err)
	}
	attachment, err := claude.Factory(context.Background(), registry.FactoryConfig{StateDir: newStateDir, Target: "cc-owner", Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	fixture.ep.Register(attachment)
	if _, err := session.Send(full, time.Second); err == nil {
		t.Fatal("content send succeeded after the attachment changed")
	}
	if len(fixture.requests) != 1 {
		t.Fatalf("attachment rebind received %d frames, want only the probe", len(fixture.requests))
	}
	fixture.waitForEvidence(t, false)
}

func TestPromptCaptureEndpointReplacementGetsNoContent(t *testing.T) {
	fixture := newVerifiedPromptFixture(t)
	session, full := fixture.openCaptureConsent(t, "endpoint-replacement-content", "content after endpoint replacement")
	fixture.stopServe()
	socket := ipc.SocketPath(fixture.stateDir)
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, err := os.Stat(socket)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("old endpoint socket remains: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	replacement, err := ipc.Listen(fixture.stateDir, fixture.ep)
	if err != nil {
		t.Fatal(err)
	}
	frames := make(chan ipc.PromptRequest, 1)
	replacement.SetPromptHandler(func(req ipc.PromptRequest) ipc.PromptReply {
		frames <- req
		return ipc.PromptReply{}
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = replacement.Serve(ctx) }()
	if _, err := session.Send(full, time.Second); err == nil {
		t.Fatal("content send succeeded after endpoint replacement")
	}
	select {
	case req := <-frames:
		t.Fatalf("replacement endpoint received content: %#v", req)
	default:
	}
	fixture.waitForEvidence(t, false)
}

func TestPromptHookChecksCaptureBindingBeforeTransmission(t *testing.T) {
	for _, test := range []struct {
		name  string
		alter func(*testing.T, *verifiedPromptFixture)
		bound bool
	}{
		{name: "disabled", alter: func(t *testing.T, f *verifiedPromptFixture) {
			f.config.Enabled = false
			f.saveConfig(t)
		}},
		{name: "wrong target", alter: func(t *testing.T, f *verifiedPromptFixture) {
			f.config.TargetID = "other-target"
			f.saveConfig(t)
		}},
		{name: "wrong instance", alter: func(t *testing.T, f *verifiedPromptFixture) {
			f.config.Instance = "other-instance"
			f.saveConfig(t)
		}},
		{name: "wrong native session", alter: func(t *testing.T, f *verifiedPromptFixture) {
			f.config.NativeSession = "other-session"
			f.saveConfig(t)
		}},
		{name: "no live endpoint proof", alter: func(t *testing.T, f *verifiedPromptFixture) {
			path := filepath.Join(f.home, ".claude", "sessions", fmt.Sprintf("%d.json", os.Getpid()))
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "enabled and bound", alter: func(*testing.T, *verifiedPromptFixture) {}, bound: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newVerifiedPromptFixture(t)
			test.alter(t, fixture)
			words := "private owner words for " + test.name
			input := claude.PromptHookInput{SessionID: "sess-abc", Mode: "default", Words: words,
				EventID: "event-" + strings.ReplaceAll(test.name, " ", "-"), ObservedAt: "2026-01-02T03:04:05Z",
				SourceBodySHA256: instruction.Digest(words)}
			var output, warnings bytes.Buffer
			reportPrompt(fixture.home, input, &output, &warnings, time.Now().Add(promptHookBudget))
			wantCalls := 1
			if test.bound {
				wantCalls = 2
			}
			if len(fixture.requests) != wantCalls {
				t.Fatalf("capture sent %d requests, want %d; warnings = %q", len(fixture.requests), wantCalls, warnings.String())
			}
			probe := <-fixture.requests
			if !probe.CaptureProbe || probe.Words != "" || probe.EventID != "" || probe.ObservedAt != "" || probe.SourceBodySHA256 != "" {
				t.Fatalf("probe carried owner input: %#v", probe)
			}
			if test.bound {
				full := <-fixture.requests
				if full.CaptureProbe || full.Words != words || full.EventID != input.EventID || full.ObservedAt != input.ObservedAt || full.SourceBodySHA256 != input.SourceBodySHA256 {
					t.Fatalf("approved full request = %#v", full)
				}
			}
			eventID := fixture.waitForEvidence(t, test.bound)
			if test.bound {
				record, err := instruction.Lookup(fixture.root, "", eventID)
				if err != nil || record.Words != words || !record.Verify().OwnerVerified {
					t.Fatalf("bound record = %#v, verification = %#v, %v", record, record.Verify(), err)
				}
			}
		})
	}
}
