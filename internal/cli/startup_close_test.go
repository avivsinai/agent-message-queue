//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type startupCloseStdin struct{}

func (startupCloseStdin) Read([]byte) (int, error) { return 0, errors.New("operator close read stdin") }

func startupCloseArgsForTest(root, handle string, marker wakeDialogMarker) []string {
	return startupCloseArgs(root, handle, marker)
}

// Operator fallback rule: one exact close works when no hook can close.
func TestOperatorCloseStartupRemovesMarker(t *testing.T) {
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	held := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: "claude", Cwd: real, OpenedAt: "2026-12-17T14:00:00.123456789Z"}
	raw, err := json.Marshal(held)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runWakeDialog(startupCloseArgsForTest(h.root, "codex", held), startupCloseStdin{}); err != nil {
		t.Fatalf("printed operator close: %v", err)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("Startup marker after operator close = %v, want removed", err)
	}
}

func TestOperatorCloseStartupMatchesExactMarker(t *testing.T) {
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	held := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: "codex", Cwd: real, Kind: "bypass", OpenedAt: "2026-12-17T14:00:00Z"}
	raw, _ := json.Marshal(held)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	wrong := held
	wrong.OpenedAt = "2026-12-17T14:00:01Z"
	if err := runWakeDialog(startupCloseArgsForTest(h.root, "codex", wrong), startupCloseStdin{}); GetExitCode(err) != ExitNotFound {
		t.Fatalf("wrong timestamp close = %v (exit %d), want not found", err, GetExitCode(err))
	}
	if got := readStartupMarkerForTest(t, markerPath); got.OpenedAt != held.OpenedAt {
		t.Fatalf("marker after mismatched close = %#v", got)
	}
	wrong = held
	wrong.Kind = "trust"
	if err := runWakeDialog(startupCloseArgsForTest(h.root, "codex", wrong), startupCloseStdin{}); GetExitCode(err) != ExitNotFound {
		t.Fatalf("wrong kind close = %v (exit %d), want not found", err, GetExitCode(err))
	}
	if got := readStartupMarkerForTest(t, markerPath); got.Kind != held.Kind {
		t.Fatalf("marker after wrong-kind close = %#v", got)
	}
	other := held
	other.Event = "PermissionRequest"
	raw, _ = json.Marshal(other)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runWakeDialog(startupCloseArgsForTest(h.root, "codex", held), startupCloseStdin{}); GetExitCode(err) != ExitNotFound {
		t.Fatalf("non-Startup close = %v (exit %d), want not found", err, GetExitCode(err))
	}
	if got, err := os.ReadFile(markerPath); err != nil || string(got) != string(append(raw, '\n')) {
		t.Fatalf("non-Startup marker after close = %q, %v", got, err)
	}
}

func TestOperatorCloseStartupAcknowledgesNativeClaude(t *testing.T) {
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	held := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: "claude", Cwd: real,
		Kind: claudeNativeStartupKind, SessionID: "01999999-9999-7999-8999-999999999999", Launch: &holder, OpenedAt: "2026-12-17T14:00:00Z"}
	raw, _ := json.Marshal(held)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runWakeDialog(startupCloseArgsForTest(h.root, "codex", held), startupCloseStdin{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("native Startup marker after close = %v", err)
	}
	agentDir, err := openExistingWakeAgentDir(h.root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	if !claudeNativeReadyCloses(agentDir, "01999999-9999-7999-8999-999999999999", holder) {
		t.Fatal("native operator close did not acknowledge the exact session and launch")
	}
}
