//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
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
	if code := piPromptHook([]string{"--root", fixture.rootPath, "--session", piCaptureSession, "--target", "pi:lead", "--generation", piCaptureGeneration}, bytes.NewBufferString(words)); code != 0 {
		t.Fatalf("Pi prompt hook code = %d", code)
	}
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
	if code := piPromptHook([]string{"--root", fixture.rootPath, "--session", piCaptureSession, "--target", "pi:lead", "--generation", piCaptureGeneration}, bytes.NewBufferString("must not be saved")); code != 0 {
		t.Fatalf("Pi prompt hook code = %d", code)
	}
	entries, err := os.ReadDir(fsq.AgentOutboxSent(fixture.rootPath, thread.HumanHandle))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("disabled capture saved evidence = %#v", entries)
	}
}
