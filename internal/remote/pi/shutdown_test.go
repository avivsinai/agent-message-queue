package pi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

func TestShutdownAcceptsMatchingTerminalEvidence(t *testing.T) {
	root := t.TempDir()
	generation := "4e357c5d-876b-453b-b521-cce00a49c6ad"
	dir := bridgePath(root, "seat", piWire)
	writeTestLiveness(t, dir, generation, ShutdownBridgeRevision)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	resultCh := make(chan ShutdownResult, 1)
	go func() { resultCh <- Shutdown(ctx, root, "seat", os.Getpid(), time.Now().Add(time.Second)) }()

	var ref string
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		entries, err := os.ReadDir(filepath.Join(dir, "requests"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		var requestName string
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
				requestName = entry.Name()
				break
			}
		}
		if requestName != "" {
			var req shutdownRequest
			data, err := os.ReadFile(filepath.Join(dir, "requests", requestName))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &req); err != nil {
				t.Fatal(err)
			}
			if req.Kind != "shutdown" || req.SessionGeneration != generation {
				t.Fatalf("request = %+v", req)
			}
			if _, _, _, err := protocol.DecodeRef(req.Ref); err != nil {
				t.Fatal(err)
			}
			ref = req.Ref
			break
		}
		time.Sleep(time.Millisecond)
	}
	if ref == "" {
		t.Fatal("shutdown request was not published")
	}
	event := shutdownEvent{Protocol: piWire.protocol, Ref: ref, Event: "completed", Kind: "shutdown", SessionGeneration: generation}
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "events"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events", ref+".jsonl"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-resultCh:
		if !result.Done || result.Err != nil {
			t.Fatalf("result = %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("matching terminal evidence did not finish shutdown")
	}
}

func TestShutdownUnexpectedTerminalIsIndeterminate(t *testing.T) {
	root := t.TempDir()
	ref := protocol.EncodeRef("amq-launch", "pi-shutdown", "4e357c5d-876b-453b-b521-cce00a49c6ad")
	generation := "4e357c5d-876b-453b-b521-cce00a49c6ad"
	dir := bridgePath(root, "seat", piWire)
	event := shutdownEvent{Protocol: piWire.protocol, Ref: ref, Event: "uncertain", Kind: "shutdown", SessionGeneration: generation}
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "events"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events", ref+".jsonl"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	result := readShutdown(dir, ref, generation)
	if result.Reason != "stop_indeterminate" {
		t.Fatalf("result = %+v", result)
	}
}

func TestShutdownExpiredRequestProducesNoTerminalProof(t *testing.T) {
	root := t.TempDir()
	dir := bridgePath(root, "seat", piWire)
	writeTestLiveness(t, dir, "4e357c5d-876b-453b-b521-cce00a49c6ad", ShutdownBridgeRevision)
	result := Shutdown(context.Background(), root, "seat", os.Getpid(), time.Now().Add(-time.Second))
	if result.Reason != "stop_timed_out" {
		t.Fatalf("result = %+v", result)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "requests"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("requests = %v, %v", entries, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "events")); !os.IsNotExist(err) {
		t.Fatalf("unexpected terminal proof: %v", err)
	}
}

// Review finding on PR 2818: a prompt that the heartbeat already reports must
// refuse before any seat of the layout is asked to stop.
func TestShutdownPreflightReportsOpenPromptWithoutRequest(t *testing.T) {
	root := t.TempDir()
	dir := bridgePath(root, "seat", piWire)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for prompts, want := range map[int]string{0: "", 1: "seat_waits_on_dialog"} {
		data, err := json.Marshal(livenessRecord{Protocol: piWire.protocol, Live: true, PID: 42, Surface: "tui", OpenPrompts: prompts,
			SessionGeneration: "4e357c5d-876b-453b-b521-cce00a49c6ad", BridgeRevision: ShutdownBridgeRevision})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "bridge.liveness"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if pid, got := ShutdownPreflight(root, "seat"); got.Reason != want || (want == "") != (pid == 42) {
			t.Fatalf("%d prompts: pid=%d result=%+v", prompts, pid, got)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "requests")); !os.IsNotExist(err) {
		t.Fatalf("preflight sent a request: %v", err)
	}
}

// Review finding on PR 2859: the bridge that the preflight proved was not tied
// to the bridge that got the request.
func TestShutdownRefusesBridgeOfAnotherProcess(t *testing.T) {
	root := t.TempDir()
	dir := bridgePath(root, "seat", piWire)
	writeTestLiveness(t, dir, "4e357c5d-876b-453b-b521-cce00a49c6ad", ShutdownBridgeRevision)
	if got := Shutdown(context.Background(), root, "seat", os.Getpid()+1, time.Now().Add(-time.Second)); got.Reason != "stale_epoch" {
		t.Fatalf("result = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "requests")); !os.IsNotExist(err) {
		t.Fatalf("sent a request to an unproven bridge: %v", err)
	}
}

func writeTestLiveness(t *testing.T, dir, generation string, revision int) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := map[string]any{"protocol": piWire.protocol, "live": true, "at": time.Now().UTC().Format(time.RFC3339Nano), "pid": os.Getpid(), "session_generation": generation, "bridge_revision": revision}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bridge.liveness"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}
