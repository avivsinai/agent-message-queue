package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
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
	actionID := "zz-promise-add"
	created, err := time.Parse(time.RFC3339Nano, promoted.Lifecycle.PromotedAt)
	if err != nil {
		t.Fatal(err)
	}
	message := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: actionID, From: "lead", To: []string{thread.HumanHandle},
		Thread: instruction.CaptureThread, Kind: format.KindEvent, Priority: format.PriorityLow, Notify: format.NotifyPassive,
		Created: created.Add(time.Minute).Format(time.RFC3339Nano), Refs: []string{input.EventID, promoted.ActionID},
		Context: map[string]any{instruction.LifecycleContext: map[string]any{
			"schema": instruction.LifecycleSchema, "operation": instruction.ActionPromiseAdd, "actor": "lead", "channel": instruction.ChannelAgentSession,
			"instruction_id": input.EventID, "expected_id": promoted.ActionID, "promise": 1, "due": "2026-12-16T18:00:00Z", "trigger": "after review"}}},
		Body: "deliver the exact result"}
	data, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{filepath.Join("agents", "lead", "outbox", "sent"), filepath.Join("agents", "user", "inbox", "new")} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, actionID+".md"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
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
	if len(entries) != 1 || entries[0].InstructionID != id || entries[0].Promise.Text != "deliver the exact result" || entries[0].Promise.Due != "2026-12-16T18:00:00Z" {
		t.Fatalf("promise list = %#v", entries)
	}
}

func TestInstructionPromiseWritesClosed(t *testing.T) {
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
			// The reader release returns action-required without changing the projected promise.
			err := runInstruction(args)
			if GetExitCode(err) != ExitActionRequired {
				t.Fatalf("write error = %v (exit %d)", err, GetExitCode(err))
			}
			_, lifecycle, projectErr := instruction.Project(openInstructionTestRoot(t, root), "", id)
			if projectErr != nil || lifecycle.CurrentID != current || len(lifecycle.Promises) != 1 {
				t.Fatalf("project after refused write = %#v, %v", lifecycle, projectErr)
			}
		})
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
