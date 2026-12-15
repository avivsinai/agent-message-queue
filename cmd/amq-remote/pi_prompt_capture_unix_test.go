//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	piadapter "github.com/avivsinai/agent-message-queue/internal/remote/pi"
	"github.com/avivsinai/agent-message-queue/internal/remote/registry"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const piCaptureGeneration = "01234567-0123-0123-0123-0123456789ab"
const piCaptureSession = "2026-12-15T00-00-00-000Z_01234567-0123-0123-0123-0123456789ab"

type piCaptureFixture struct {
	rootPath string
	root     *fsq.DeliveryRoot
	stateDir string
	logs     *captureTestLog
}

func newPiCaptureFixture(t *testing.T, enabled bool) *piCaptureFixture {
	t.Helper()
	rootPath := testenv.ShortSocketDir(t, "p")
	rootPath, err := filepath.EvalSymlinks(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rootPath) })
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
	stateDir := filepath.Join(rootPath, "extensions", "remote")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	generation := "01234567-0123-0123-0123-0123456789ab"
	if err := instruction.WriteCaptureConfig(root, instruction.CaptureConfig{
		Schema: instruction.CaptureSchema, Enabled: enabled, Seat: "lead", RootNamespace: rootPath,
		Harness: "pi", NativeSession: piCaptureSession, TargetID: "pi:lead", Instance: generation,
		MaxRecords: instruction.DefaultMaxRecords, MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	bridge := filepath.Join(rootPath, "agents", "lead", "extensions", "pi-bridge")
	if err := os.MkdirAll(bridge, 0o700); err != nil {
		t.Fatal(err)
	}
	live, err := json.Marshal(map[string]any{"protocol": "amq:pi-bridge:v1", "live": true,
		"pid": os.Getpid(), "at": time.Now().UTC().Format(time.RFC3339Nano), "session_generation": generation,
		"surface": "tui", "has_ui": true,
		"bridge_revision": 13, "session_id": piCaptureSession, "prompt_state_dir": stateDir, "prompt_target": "pi:lead"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bridge, "bridge.liveness"), live, 0o600); err != nil {
		t.Fatal(err)
	}
	attachment, err := piadapter.Factory(context.Background(), registry.FactoryConfig{Root: rootPath,
		StateDir: stateDir, Target: "pi:lead", Config: piadapter.Config("lead", rootPath)})
	if err != nil {
		t.Fatal(err)
	}
	store, err := requests.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ep := core.New(core.Config{Store: store})
	ep.Register(attachment)
	t.Cleanup(func() { _ = ep.Close() })
	server, err := ipc.Listen(stateDir, ep)
	if err != nil {
		t.Fatal(err)
	}
	logs := &captureTestLog{}
	handler := promptHandlerWithOwnerCapture(ep, rootPath, "lead", logs)
	binding := ownerCaptureBinding(ep.NativePromptLocatorValid, rootPath, "lead")
	server.SetCaptureBinding(binding)
	server.SetPromptHandler(handler)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = server.Serve(ctx) }()
	return &piCaptureFixture{rootPath: rootPath, root: root, stateDir: stateDir, logs: logs}
}

func TestPiPromptHookCapturesVerifiedInputEndToEnd(t *testing.T) {
	fixture := newPiCaptureFixture(t, true)
	words := "pi owner typed exact text\nsecond line"
	var out bytes.Buffer
	if code := piPromptHook([]string{"--send", "--root", fixture.rootPath, "--session", piCaptureSession, "--target", "pi:lead", "--generation", piCaptureGeneration}, bytes.NewBufferString(words), &out); code != 0 {
		t.Fatalf("Pi prompt hook code = %d", code)
	}
	if out.String() != "saved\n" {
		t.Fatalf("capture outcome = %q", out.String())
	}
	assertPiCaptureSaved(t, fixture, words)
}

func assertPiCaptureSaved(t *testing.T, fixture *piCaptureFixture, words string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		entries, err := os.ReadDir(fsq.AgentOutboxSent(fixture.rootPath, thread.HumanHandle))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if len(entries) == 1 && !strings.HasPrefix(entries[0].Name(), ".") {
			id := strings.TrimSuffix(entries[0].Name(), filepath.Ext(entries[0].Name()))
			record, err := instruction.Lookup(fixture.root, "", id)
			if err != nil {
				t.Fatal(err)
			}
			if record.MessageID != id || record.ID != fixture.rootPath+"#"+id || record.Words != words || !record.Verify().OwnerVerified || record.Capture.Source.Harness != "pi" || record.Capture.Source.Method != "input.interactive" {
				t.Fatalf("record = %#v, verification = %#v", record, record.Verify())
			}
			return
		}
		if len(entries) > 1 || time.Now().After(deadline) {
			t.Fatalf("saved Pi evidence = %#v, log = %q", entries, fixture.logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPiPromptHookWithoutConsentWritesNoEvidence(t *testing.T) {
	fixture := newPiCaptureFixture(t, false)
	var out bytes.Buffer
	if code := piPromptHook([]string{"--send", "--root", fixture.rootPath, "--session", piCaptureSession, "--target", "pi:lead", "--generation", piCaptureGeneration}, bytes.NewBufferString("must not be saved"), &out); code != 0 {
		t.Fatalf("Pi prompt hook code = %d", code)
	}
	if out.String() != "refused\n" {
		t.Fatalf("disabled capture outcome = %q", out.String())
	}
	entries, err := os.ReadDir(fsq.AgentOutboxSent(fixture.rootPath, thread.HumanHandle))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("disabled capture saved evidence = %#v", entries)
	}
}

func TestPiPromptHookWaitsForEvidenceLockEndToEnd(t *testing.T) {
	fixture := newPiCaptureFixture(t, true)
	locked := make(chan struct{})
	release := make(chan struct{})
	lockDone := make(chan error, 1)
	go func() {
		lockDone <- instruction.WithOwnerEvidenceLock(fixture.root, func() error {
			close(locked)
			<-release
			return nil
		})
	}()
	select {
	case <-locked:
	case <-time.After(time.Second):
		t.Fatal("evidence lock was not acquired")
	}
	var out bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		piPromptHook([]string{"--send", "--root", fixture.rootPath, "--session", piCaptureSession, "--target", "pi:lead", "--generation", piCaptureGeneration}, strings.NewReader("owner words survive a busy lifecycle commit"), &out)
	}()
	// The original lock regression waits beyond its former 750 ms bound and
	// below the two-second lifecycle bound.
	time.Sleep(1200 * time.Millisecond)
	select {
	case <-done:
		t.Fatalf("capture ended while the evidence lock was held: %q; log = %q", out.String(), fixture.logs.String())
	default:
	}
	close(release)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("capture did not finish after the evidence lock was released")
	}
	if err := <-lockDone; err != nil {
		t.Fatal(err)
	}
	if out.String() != "saved\n" {
		t.Fatalf("capture outcome = %q; log = %q", out.String(), fixture.logs.String())
	}
	assertPiCaptureSaved(t, fixture, "owner words survive a busy lifecycle commit")
}

func TestPiPromptProbeCarriesNoContent(t *testing.T) {
	fixture := newPiCaptureFixture(t, true)
	var out bytes.Buffer
	code := piPromptHook([]string{"--probe", "--root", fixture.rootPath, "--session", piCaptureSession, "--target", "pi:lead", "--generation", piCaptureGeneration}, strings.NewReader("words must not leave the bridge"), &out)
	if code != 0 || out.String() != "consented\n" {
		t.Fatalf("probe = code %d, %q", code, out.String())
	}
	entries, err := os.ReadDir(fsq.AgentOutboxSent(fixture.rootPath, thread.HumanHandle))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("metadata probe saved evidence = %#v", entries)
	}
}

type unreadOnRead struct{ reads int }

func (r *unreadOnRead) Read([]byte) (int, error) {
	r.reads++
	return 0, io.EOF
}

func TestPiPromptRefusalDoesNotReadSendStdin(t *testing.T) {
	fixture := newPiCaptureFixture(t, false)
	input := &unreadOnRead{}
	var out bytes.Buffer
	if code := piPromptHook([]string{"--send", "--root", fixture.rootPath, "--session", piCaptureSession, "--target", "pi:lead", "--generation", piCaptureGeneration}, input, &out); code != 0 {
		t.Fatalf("refused send code = %d", code)
	}
	if out.String() != "refused\n" || input.reads != 0 {
		t.Fatalf("refused send = %q, stdin reads = %d", out.String(), input.reads)
	}
}

func TestPiPromptCaptureRefusesNonTUISurface(t *testing.T) {
	fixture := newPiCaptureFixture(t, true)
	livePath := filepath.Join(fixture.rootPath, "agents", "lead", "extensions", "pi-bridge", "bridge.liveness")
	data, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	state["surface"] = "print"
	data, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(livePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code := piPromptHook([]string{"--send", "--root", fixture.rootPath, "--session", piCaptureSession, "--target", "pi:lead", "--generation", piCaptureGeneration}, strings.NewReader("not a terminal"), &out)
	if code != 0 || out.String() != "refused\n" {
		t.Fatalf("non-TUI capture = code %d, %q", code, out.String())
	}
	entries, err := os.ReadDir(fsq.AgentOutboxSent(fixture.rootPath, thread.HumanHandle))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("non-TUI capture saved evidence = %#v", entries)
	}
}
