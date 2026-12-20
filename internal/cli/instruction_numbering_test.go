package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestInstructionStartNumbering(t *testing.T) {
	t.Run("empty root starts once", func(t *testing.T) {
		setOptionalEnv(t, envMe, "", false)
		clearInstructionAgentMarkers(t)
		root := initializedSendMailboxRoot(t, "user")
		var out struct {
			Started bool              `json:"started"`
			Next    map[string]uint64 `json:"next"`
		}
		stdout, stderr, err := runDisplayInstruction(t, "start-numbering", "--root", root, "--json")
		if err != nil {
			t.Fatalf("start-numbering: %v, stderr = %q", err, stderr)
		}
		if err := json.Unmarshal([]byte(stdout), &out); err != nil || !out.Started || out.Next["owner_record"] != 1 || out.Next["standing_order"] != 1 {
			t.Fatalf("start output = %s, %v", stdout, err)
		}
		path := filepath.Join(root, displayid.SidecarPath)
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		stdout, _, err = runDisplayInstruction(t, "start-numbering", "--root", root, "--json")
		if err != nil {
			t.Fatal(err)
		}
		out.Started = true
		if err := json.Unmarshal([]byte(stdout), &out); err != nil || out.Started {
			t.Fatalf("restart output = %s, %v", stdout, err)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(before) {
			t.Fatalf("idempotent restart rewrote sidecar: %v", err)
		}
		assertShow := func(alias, wantID string) {
			t.Helper()
			stdout, _, err := runDisplayInstruction(t, "show", alias, "--root", root, "--json")
			if err != nil {
				t.Fatalf("show %s: %v", alias, err)
			}
			var show struct {
				Record struct {
					MessageID     string `json:"message_id"`
					DisplayNumber string `json:"display_number"`
				} `json:"record"`
			}
			if err := json.Unmarshal([]byte(stdout), &show); err != nil || show.Record.MessageID != wantID || show.Record.DisplayNumber != alias {
				t.Fatalf("show %s = %s, %v", alias, stdout, err)
			}
		}
		sent := runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "user", "--allow-self",
			"--kind", "todo", "--body", "first numbered instruction", "--json")
		assertShow(fmt.Sprintf("OR-%04d", 1), sent["id"].(string))
		standing := runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "user", "--allow-self",
			"--kind", "decision", "--labels", "standing-order", "--thread", "standing-orders", "--body", "first standing order", "--json")
		assertShow("S1", standing["id"].(string))
		// PR review: plain owner decisions were left unnumbered.
		decision := runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "user", "--allow-self",
			"--kind", "decision", "--body", "plain owner decision", "--json")
		assertShow(fmt.Sprintf("OR-%04d", 2), decision["id"].(string))
	})

	t.Run("existing session record refuses before state", func(t *testing.T) {
		setOptionalEnv(t, envMe, "", false)
		clearInstructionAgentMarkers(t)
		session := writeDisplayFixture(t, "work", displayTestID)
		base := filepath.Dir(session)
		_, _, err := runDisplayInstruction(t, "start-numbering", "--root", base, "--json")
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "records_exist") || !strings.Contains(err.Error(), "import the existing numbers first") {
			t.Fatalf("start error = %v", err)
		}
		for _, name := range []string{displayid.SidecarPath, displayid.SidecarLockPath} {
			if _, err := os.Lstat(filepath.Join(base, name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("refusal created %s: %v", name, err)
			}
		}
	})

	t.Run("session root refuses", func(t *testing.T) {
		setOptionalEnv(t, envMe, "", false)
		clearInstructionAgentMarkers(t)
		base := filepath.Join(t.TempDir(), ".agent-mail")
		session := filepath.Join(base, "work")
		if err := fsq.EnsureRootDirs(session); err != nil {
			t.Fatal(err)
		}
		_, _, err := runDisplayInstruction(t, "start-numbering", "--root", session, "--json")
		if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "base root") {
			t.Fatalf("session start error = %v", err)
		}
	})
}

// Maintainer review: non-record owner messages must not consume display numbers.
func TestCrossProjectOwnerTodoDoesNotAllocateDisplayAlias(t *testing.T) {
	tests := []struct {
		name    string
		message outgoingMessage
	}{
		{name: "cross-project todo", message: outgoingMessage{me: "user", kind: "todo", sourceProject: "source-project", targetProject: "peer-project"}},
		{name: "withdrawn standing order", message: outgoingMessage{me: "user", kind: "decision", labels: []string{"standing-order", "standing-order-withdrawn"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rootPath := initializedSendMailboxRoot(t, "user", "codex")
			setOptionalEnv(t, envMe, "", false)
			clearInstructionAgentMarkers(t)
			if _, stderr, err := runDisplayInstruction(t, "start-numbering", "--root", rootPath, "--json"); err != nil {
				t.Fatalf("start: %v %s", err, stderr)
			}
			root := openDeliveryRootForCLITest(t, rootPath)
			m := test.message
			m.sourceFS = root
			if err := allocateOutgoingDisplayAlias(m, displayTestID); err != nil {
				t.Fatal(err)
			}
			index, err := displayid.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			for _, kind := range []displayid.Kind{displayid.KindOwnerRecord, displayid.KindStandingOrder} {
				if alias, found := index.Lookup(kind, displayid.Target{Root: "base", ID: displayTestID}); found {
					t.Fatalf("non-record received alias %q", alias)
				}
			}
		})
	}
}

// Maintainer review: pending imports warn with the released import-resume remedy.
func TestImportPendingSendWarnsOnce(t *testing.T) {
	rootPath := initializedSendMailboxRoot(t, "user")
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	if _, stderr, err := runDisplayInstruction(t, "start-numbering", "--root", rootPath, "--json"); err != nil {
		t.Fatalf("start: %v %s", err, stderr)
	}
	root := openDeliveryRootForCLITest(t, rootPath)
	assignments := []displayid.Assignment{{Kind: displayid.KindOwnerRecord, Number: 1, Target: displayid.Target{Root: "base", ID: "imported"}}}
	if err := displayid.Reserve(root, strings.Repeat("a", 64), assignments, nil, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var sendErr error
	_, stderr := captureOutput(t, func() error {
		sendErr = runSend([]string{"--root", rootPath, "--me", "user", "--to", "user", "--allow-self", "--kind", "todo", "--body", "written during import", "--json"})
		return nil
	})
	if sendErr != nil {
		t.Fatal(sendErr)
	}
	if strings.Count(stderr, "display alias deferred") != 1 || !strings.Contains(stderr, "rerun amq instruction import") {
		t.Fatalf("pending-import stderr = %q", stderr)
	}
}

// PR review: owner dispatch created an instruction without an alias.
func TestOwnerDispatchAllocatesDisplayAlias(t *testing.T) {
	root := initializedSendMailboxRoot(t, "coordinator", "user", "seat")
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	t.Setenv("PATH", t.TempDir())
	if _, stderr, err := runDisplayInstruction(t, "start-numbering", "--root", root, "--json"); err != nil {
		t.Fatalf("start: %v %s", err, stderr)
	}
	result := dispatchResult(t, root, dispatchTool, "assign", "item-1", "--me", "user", "--to", "seat", "--body", "Build the parser.")
	stdout, _, err := runDisplayInstruction(t, "list", "--root", root, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Record struct {
			MessageID     string `json:"message_id"`
			DisplayNumber string `json:"display_number"`
		} `json:"record"`
	}
	if err := json.Unmarshal([]byte(stdout), &rows); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.Record.MessageID == result.Opener {
			found = true
			if row.Record.DisplayNumber != fmt.Sprintf("OR-%04d", 1) {
				t.Fatalf("owner dispatch display = %q", row.Record.DisplayNumber)
			}
		}
	}
	if !found {
		t.Fatal("owner dispatch opener is missing from instruction list")
	}
}
