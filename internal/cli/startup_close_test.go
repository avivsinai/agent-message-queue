//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type startupCloseStdin struct{}

func (startupCloseStdin) Read([]byte) (int, error) { return 0, errors.New("operator close read stdin") }

func startupCloseArgsForTest(root, handle string, marker wakeDialogMarker) []string {
	return startupCloseArgs(root, handle, marker)
}

func TestOperatorCloseStartupWorksForEveryProvider(t *testing.T) {
	for _, provider := range []string{"claude", "codex", "pi", "agy"} {
		t.Run(provider, func(t *testing.T) {
			h, _, real, markerPath := newCodexTrustDialogHarness(t)
			held := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: provider, Cwd: real, OpenedAt: "2026-12-17T14:00:00.123456789Z"}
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
		})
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
	if err := runWakeDialog(startupCloseArgsForTest(h.root, "codex", wrong), startupCloseStdin{}); err != nil {
		t.Fatal(err)
	}
	if got := readStartupMarkerForTest(t, markerPath); got.OpenedAt != held.OpenedAt {
		t.Fatalf("marker after mismatched close = %#v", got)
	}
	wrong = held
	wrong.Kind = "trust"
	if err := runWakeDialog(startupCloseArgsForTest(h.root, "codex", wrong), startupCloseStdin{}); err != nil {
		t.Fatal(err)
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
	if err := runWakeDialog(startupCloseArgsForTest(h.root, "codex", held), startupCloseStdin{}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(markerPath); err != nil || string(got) != string(append(raw, '\n')) {
		t.Fatalf("non-Startup marker after close = %q, %v", got, err)
	}
}

func TestDocumentedStartupCloseCommand(t *testing.T) {
	const command = "amq wake dialog --me SEAT --root ROOT --opened-at OPENED_AT --kind=KIND close-startup"
	for _, name := range []string{"launch-api.md", "wake-operations.md"} {
		t.Run(name, func(t *testing.T) {
			_, sourceFile, _, _ := runtime.Caller(0)
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(sourceFile), "..", "..", "docs", name))
			if err != nil {
				t.Fatal(err)
			}
			if text := strings.Join(strings.Fields(string(raw)), " "); !strings.Contains(text, command) {
				t.Fatalf("documented close command is missing or reordered in %s", name)
			}
			h, _, real, markerPath := newCodexTrustDialogHarness(t)
			held := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: "pi", Cwd: real, Kind: "bypass", OpenedAt: "2026-12-17T14:00:00.123456789Z"}
			raw, _ = json.Marshal(held)
			if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			args := strings.Fields(strings.TrimPrefix(command, "amq wake dialog "))
			for i, arg := range args {
				switch arg {
				case "SEAT":
					args[i] = "codex"
				case "ROOT":
					args[i] = h.root
				case "OPENED_AT":
					args[i] = held.OpenedAt
				case "--kind=KIND":
					args[i] = "--kind=" + held.Kind
				}
			}
			if err := runWakeDialog(args, startupCloseStdin{}); err != nil {
				t.Fatalf("documented close command: %v", err)
			}
			if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
				t.Fatalf("documented close left marker: %v", err)
			}
		})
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
