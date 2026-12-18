package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func seedInstructionPromiseCLI(t *testing.T) (string, string, string) {
	t.Helper()
	root := t.TempDir()
	input := writeInstructionCLICapture(t, root, "captured-promise", "deliver the instruction\n", time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	stdout, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"promote", "--root", root, "--me", "lead", "--assignee", "lead", input.EventID, "--json"})
	})
	if stderr != "" {
		t.Fatal(stderr)
	}
	var promoted instructionMutationResult
	if err := json.Unmarshal([]byte(stdout), &promoted); err != nil {
		t.Fatal(err)
	}
	// Keep the seed between the promotion and later real-time writer IDs in filename order.
	actionID := promoted.ActionID + "-promise-add"
	created, err := time.Parse(time.RFC3339Nano, promoted.Lifecycle.PromotedAt)
	if err != nil {
		t.Fatal(err)
	}
	writeInstructionPromiseRecord(t, root, actionID, created.Add(time.Nanosecond), []string{input.EventID, promoted.ActionID},
		map[string]any{"schema": instruction.LifecycleSchema, "operation": instruction.ActionPromiseAdd, "actor": "lead", "channel": instruction.ChannelAgentSession,
			"instruction_id": input.EventID, "expected_id": promoted.ActionID, "promise": 1, "due": "2026-12-16T18:00:00Z", "trigger": "after review"}, "deliver the exact result")
	return root, input.EventID, actionID
}

func TestInstructionPromiseList(t *testing.T) {
	t.Setenv("AM_ME", "")
	root, id, _ := seedInstructionPromiseCLI(t)
	stdout, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"promise", "list", "--root", root, "--me", "user", "--json"})
	})
	if stderr != "" {
		t.Fatal(stderr)
	}
	var entries []instructionPromiseListEntry
	if err := json.Unmarshal([]byte(stdout), &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].InstructionID != id || entries[0].Promise == nil || entries[0].Promise.Text != "deliver the exact result" || entries[0].Promise.Due != "2026-12-16T18:00:00Z" {
		t.Fatalf("promise list = %#v", entries)
	}
}

func TestInstructionPromiseListErrorsAndTerminal(t *testing.T) {
	t.Setenv("AM_ME", "")
	root, id, current := seedInstructionPromiseCLI(t)
	list := func(extra ...string) ([]map[string]any, error) {
		var out []map[string]any
		stdout, _, err := captureEnvOutput(t, func() error {
			return runInstruction(append([]string{"promise", "list", "--root", root, "--me", "user", "--json"}, extra...))
		})
		if err == nil {
			err = json.Unmarshal([]byte(stdout), &out)
		}
		return out, err
	}
	other := writeInstructionCLICapture(t, root, "captured-other", "other instruction\n", time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC))
	writeInstructionPromiseRecord(t, root, "zz-stale-resolve", time.Date(2026, 12, 15, 13, 1, 0, 0, time.UTC), []string{other.EventID, "stale-id"},
		map[string]any{"schema": instruction.LifecycleSchema, "operation": instruction.ActionResolve, "actor": "lead",
			"channel": instruction.ChannelAgentSession, "instruction_id": other.EventID, "expected_id": "stale-id", "state": "done"}, "")
	// An unrelated broken record must not hide a healthy promise or its filtered read.
	if entries, err := list(); err != nil || len(entries) != 2 || entries[0]["instruction_id"] != other.EventID || entries[0]["error_code"] == "" || entries[1]["promise"] == nil {
		t.Fatalf("list with broken record = %#v, %v", entries, err)
	}
	if entries, err := list("--instruction", id); err != nil || len(entries) != 1 || entries[0]["promise"] == nil {
		t.Fatalf("filtered list = %#v, %v", entries, err)
	}
	writeInstructionPromiseRecord(t, root, "zz-resolve-done", time.Now().Add(time.Hour), []string{id, current},
		map[string]any{"schema": instruction.LifecycleSchema, "operation": instruction.ActionResolve, "actor": "lead",
			"channel": instruction.ChannelAgentSession, "instruction_id": id, "expected_id": current, "state": "done"}, "")
	// Default list follows the floor and excludes promises on a terminal instruction.
	if entries, err := list("--instruction", id); err != nil || len(entries) != 0 {
		t.Fatalf("open list after done = %#v, %v", entries, err)
	}
	if entries, err := list("--instruction", id, "--all"); err != nil || len(entries) != 1 {
		t.Fatalf("all list after done = %#v, %v", entries, err)
	}
}

func TestInstructionPromiseOwnerCannotWrite(t *testing.T) {
	t.Setenv("AM_ME", "user")
	root, id, current := seedInstructionPromiseCLI(t)
	err := runInstruction([]string{"promise", "add", "--root", root, "--me", "user", "--expected", current, "--json", id,
		"--text", "owner promise", "--due", "2026-12-17T18:00:00Z"})
	if err == nil || !strings.Contains(err.Error(), "promises are recorded by the instruction assignee") {
		t.Fatalf("owner promise write = %v", err)
	}
}

func TestInstructionPromiseWrites(t *testing.T) {
	for _, operation := range []string{"add", "redate", "close"} {
		t.Run(operation, func(t *testing.T) {
			root, id, current := seedInstructionPromiseCLI(t)
			args := []string{"promise", operation, "--root", root, "--me", "lead", "--expected", current, "--json"}
			if operation == "add" {
				args = append(args, id, "--text", "another promise", "--due", "2026-12-17T18:00:00Z")
			} else {
				args = append(args, id, "1")
				if operation == "redate" {
					args = append(args, "--due", "2026-12-17T18:00:00Z", "--reason", "the dependency moved")
				}
			}
			stdout, stderr, err := captureEnvOutput(t, func() error { return runInstruction(args) })
			if err != nil {
				t.Fatalf("write: %v\nstderr: %s", err, stderr)
			}
			var result instructionMutationResult
			if jsonErr := json.Unmarshal([]byte(stdout), &result); jsonErr != nil {
				t.Fatalf("unmarshal write: %v\nstdout: %s", jsonErr, stdout)
			}
			_, lifecycle, projectErr := instruction.Project(openInstructionTestRoot(t, root), "", id)
			if projectErr != nil || lifecycle.CurrentID != result.Lifecycle.CurrentID {
				t.Fatalf("project after write = %#v, %v; applied = %#v", lifecycle, projectErr, result.Lifecycle)
			}
			switch operation {
			case "add":
				if result.Operation != instruction.ActionPromiseAdd || len(lifecycle.Promises) != 2 {
					t.Fatalf("add result = %s, promises = %#v", stdout, lifecycle.Promises)
				}
			case "redate":
				if result.Operation != instruction.ActionPromiseRedate || len(lifecycle.Promises) != 1 || lifecycle.Promises[0].Due != "2026-12-17T18:00:00Z" || len(lifecycle.Promises[0].History) != 1 {
					t.Fatalf("redate result = %s, promises = %#v", stdout, lifecycle.Promises)
				}
			case "close":
				if result.Operation != instruction.ActionPromiseClose || len(lifecycle.Promises) != 1 || lifecycle.Promises[0].State != instruction.PromiseStateDone {
					t.Fatalf("close result = %s, promises = %#v", stdout, lifecycle.Promises)
				}
			}
		})
	}
}

// Review finding (#2689 round 2): a retry that delivers the waiting sender
// copy prints that copy's ID, which the next --expected must name.
func TestInstructionPromiseRetryPrintsDeliveredActionID(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory mode refusal requires a non-root Unix user")
	}
	root, id, current := seedInstructionPromiseCLI(t)
	redate := []string{"promise", "redate", "--root", root, "--me", "lead", "--expected", current, "--json", id, "1",
		"--due", "2026-12-17T20:00:00+02:00", "--reason", "the dependency moved"}
	sent := filepath.Join(root, "agents", "lead", "outbox", "sent")
	senderCopies := func() int {
		entries, err := os.ReadDir(sent)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, entry := range entries {
			if filepath.Ext(entry.Name()) == ".md" {
				count++
			}
		}
		return count
	}
	before := senderCopies()
	inboxNew := filepath.Join(root, "agents", thread.HumanHandle, "inbox", "new")
	if err := os.Chmod(inboxNew, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(inboxNew, 0o700) })
	if _, _, err := captureEnvOutput(t, func() error { return runInstruction(redate) }); err == nil {
		t.Fatal("refused owner delivery succeeded")
	}
	if err := os.Chmod(inboxNew, 0o700); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := captureEnvOutput(t, func() error { return runInstruction(redate) })
	if err != nil {
		t.Fatalf("retry: %v\nstderr: %s", err, stderr)
	}
	var result instructionMutationResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	_, lifecycle, err := instruction.Project(openInstructionTestRoot(t, root), "", id)
	if err != nil || result.ActionID != lifecycle.CurrentID || len(lifecycle.Promises) != 1 || lifecycle.Promises[0].Due != "2026-12-17T18:00:00Z" {
		t.Fatalf("retry printed %q, current = %#v, %v", result.ActionID, lifecycle, err)
	}
	// The offset due is normalized before the ID is derived, so the retry
	// delivers the waiting copy instead of writing a second one.
	if got := senderCopies() - before; got != 1 {
		t.Fatalf("retry left %d new sender copies, want 1", got)
	}
	closeArgs := []string{"promise", "close", "--root", root, "--me", "lead", "--expected", result.ActionID, "--json", id, "1"}
	if _, stderr, err := captureEnvOutput(t, func() error { return runInstruction(closeArgs) }); err != nil {
		t.Fatalf("close with printed ID: %v\nstderr: %s", err, stderr)
	}
}

func writeInstructionPromiseRecord(t *testing.T, root, id string, created time.Time, refs []string, context map[string]any, body string) {
	t.Helper()
	message := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: "lead", To: []string{thread.HumanHandle},
		Thread: instruction.CaptureThread, Kind: format.KindEvent, Priority: format.PriorityLow, Notify: format.NotifyPassive,
		Created: created.UTC().Format(time.RFC3339Nano), Refs: refs, Context: map[string]any{instruction.LifecycleContext: context}}, Body: body}
	data, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{filepath.Join("agents", "lead", "outbox", "sent"), filepath.Join("agents", "user", "inbox", "new")} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, id+".md"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func openInstructionTestRoot(t *testing.T, path string) *fsq.DeliveryRoot {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}
