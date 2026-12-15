package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func enableInstructionCaptureForCLI(t *testing.T, root string) {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pinned.Close() }()
	if err := instruction.WriteCaptureConfig(pinned, instruction.CaptureConfig{
		Schema: instruction.CaptureSchema, Enabled: true, Seat: "lead", RootNamespace: root,
		Harness: "claude", NativeSession: "session-1", TargetID: "cc-lead", Instance: "instance-1",
		MaxRecords: instruction.DefaultMaxRecords, MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestInstructionLifecycleSurvivesHistoryCleanupAndMatchesPreview(t *testing.T) {
	t.Setenv("AM_ME", "")
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	input := writeInstructionCLICapture(t, root, "retained-owner-evidence", "keep the evidence and its lifecycle\n",
		time.Now().UTC().Add(-time.Hour))
	enableInstructionCaptureForCLI(t, root)
	stale := writeInstructionCLICapture(t, root, "stale-unreferenced-evidence", "remove this expired capture\n",
		time.Now().UTC().Add(-8*24*time.Hour))
	command := func(args ...string) []byte {
		t.Helper()
		stdout, stderr := captureOutput(t, func() error { return runInstruction(args) })
		if stderr != "" {
			t.Fatalf("instruction %v stderr = %q", args, stderr)
		}
		return []byte(stdout)
	}
	t.Setenv("AM_ME", "lead")
	var promoted, resolved instructionCLIResult
	if err := json.Unmarshal(command("promote", "--root", root, "--assignee", "coder", input.EventID, "--json"), &promoted); err != nil {
		t.Fatal(err)
	}
	// Move a real delivered lifecycle copy to ordinary history. Its IDs must
	// protect both the message link and its file, independently of its location.
	if err := os.Rename(filepath.Join(fsq.AgentInboxNew(root, thread.HumanHandle), promoted.ActionID+".md"),
		filepath.Join(fsq.AgentInboxCur(root, thread.HumanHandle), promoted.ActionID+".md")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ME", "coder")
	if err := json.Unmarshal(command("resolve", "--me", "coder", "--root", root, "--state", "done",
		"--expected", promoted.ActionID, input.EventID, "--json"), &resolved); err != nil {
		t.Fatal(err)
	}
	if resolved.Lifecycle.CurrentID == "" {
		t.Fatal("resolution did not return its immutable message ID")
	}

	messageBytes := func() map[string][]byte {
		t.Helper()
		files := map[string][]byte{}
		if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files[path] = data
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return files
	}
	setOptionalEnv(t, envMe, "", false)
	var preview struct {
		Candidates []string `json:"candidates"`
	}
	stdout, stderr := captureOutput(t, func() error {
		return runCleanup([]string{"--root", root, "--history-max-size", "1B", "--dry-run", "--json"})
	})
	if stderr != "" {
		t.Fatalf("preview stderr = %q", stderr)
	}
	if err := json.Unmarshal([]byte(stdout), &preview); err != nil {
		t.Fatalf("preview = %q: %v", stdout, err)
	}
	if len(preview.Candidates) != 1 || filepath.Base(preview.Candidates[0]) != stale.EventID+".md" {
		t.Fatalf("preview must select one expired unreferenced capture: %v", preview.Candidates)
	}
	before := messageBytes()
	var removal struct {
		Removed int `json:"removed"`
	}
	stdout, stderr = captureOutput(t, func() error {
		return runCleanup([]string{"--root", root, "--history-max-size", "1B", "--yes", "--json"})
	})
	if stderr != "" {
		t.Fatalf("cleanup stderr = %q", stderr)
	}
	if err := json.Unmarshal([]byte(stdout), &removal); err != nil {
		t.Fatalf("cleanup = %q: %v", stdout, err)
	}
	if removal.Removed != 1 || removal.Removed != len(preview.Candidates) {
		t.Fatalf("cleanup removed %d files, previewed %d: %v", removal.Removed, len(preview.Candidates), preview.Candidates)
	}
	stalePath := filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), stale.EventID+".md")
	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("expired unreferenced evidence was retained: %v", err)
	}
	after := messageBytes()
	if len(before) < 3 || len(after) != len(before)-1 {
		var unexpected []string
		for path := range before {
			if _, exists := after[path]; !exists && path != stalePath {
				unexpected = append(unexpected, path)
			}
		}
		t.Fatalf("cleanup retained lifecycle bytes except the one previewed capture: removed unexpectedly %v, report=%s", unexpected, stdout)
	}
	for path, data := range before {
		if path != stalePath && !bytes.Equal(data, after[path]) {
			t.Fatalf("cleanup changed retained record %s", path)
		}
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pinned.Close() }()
	record, err := instruction.Lookup(pinned, "", input.EventID)
	if err != nil || record.Words != input.Words || !record.Verify().OwnerVerified {
		t.Fatalf("lookup after cleanup = %#v, %v", record, err)
	}
	if _, lifecycle, err := instruction.Project(pinned, "", input.EventID); err != nil || lifecycle.State != instruction.StateDone || lifecycle.CurrentID != resolved.Lifecycle.CurrentID {
		t.Fatalf("lifecycle after cleanup = %#v, %v", lifecycle, err)
	}
}
