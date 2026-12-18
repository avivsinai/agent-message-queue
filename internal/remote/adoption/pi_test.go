package adoption

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestPiAdoptionAcceptsCompletedPreviousBootSession(t *testing.T) {
	root := t.TempDir()
	id := "01a25ceb-ba97-7468-bf3e-6362d93096c0"
	path := writePiAdoptionSession(t, root, id, root, "stop")
	boot := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, boot.Add(-time.Hour), boot.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, cwdIdentity, err := canonicalDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	inspector := &piInspector{
		home:      func() (string, error) { return root, nil },
		bootTime:  func() (time.Time, error) { return boot, nil },
		processes: func(context.Context) ([]piProcess, error) { return nil, nil },
	}
	if err := inspector.InspectNativeConversation(context.Background(), launch.NativeConversationInspection{
		Root: &fsq.DeliveryRoot{}, Handle: "worker", Conversation: launch.ConversationIdentity{Provider: launch.PiProvider, ID: id},
		ProjectRoot: root, Cwd: root, CwdIdentity: cwdIdentity, LaunchNonce: "nonce",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPiAdoptionRefusesSameBootSession(t *testing.T) {
	root := t.TempDir()
	id := "01a25ceb-ba97-7468-bf3e-6362d93096c0"
	path := writePiAdoptionSession(t, root, id, root, "stop")
	boot := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, boot.Add(time.Hour), boot.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	inspector := &piInspector{home: func() (string, error) { return root, nil }, bootTime: func() (time.Time, error) { return boot, nil }}
	err := inspector.InspectNativeConversation(context.Background(), launch.NativeConversationInspection{
		Root: &fsq.DeliveryRoot{}, Handle: "worker", Conversation: launch.ConversationIdentity{Provider: launch.PiProvider, ID: id},
		ProjectRoot: root, Cwd: root, LaunchNonce: "nonce",
	})
	var refusal *launch.NativeConversationRefusalError
	if !errors.As(err, &refusal) || refusal.Code != PiAdoptionRequiresPreviousBoot {
		t.Fatalf("same-boot refusal = %v", err)
	}
}

func TestPiAdoptionRefusesLiveConversationProcess(t *testing.T) {
	root := t.TempDir()
	id := "01a25ceb-ba97-7468-bf3e-6362d93096c0"
	path := writePiAdoptionSession(t, root, id, root, "stop")
	boot := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, boot.Add(-time.Hour), boot.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	inspector := &piInspector{
		home: func() (string, error) { return root, nil }, bootTime: func() (time.Time, error) { return boot, nil },
		processes: func(context.Context) ([]piProcess, error) {
			return []piProcess{{PID: 42}}, nil
		},
	}
	err := inspector.InspectNativeConversation(context.Background(), launch.NativeConversationInspection{
		Root: &fsq.DeliveryRoot{}, Handle: "worker", Conversation: launch.ConversationIdentity{Provider: launch.PiProvider, ID: id},
		ProjectRoot: root, Cwd: root, LaunchNonce: "nonce",
	})
	var refusal *launch.NativeConversationRefusalError
	if !errors.As(err, &refusal) || refusal.Code != PiAdoptionConversationInUse {
		t.Fatalf("live-process refusal = %v", err)
	}
}

func writePiAdoptionSession(t *testing.T, home, id, cwd, stop string) string {
	t.Helper()
	path := filepath.Join(home, ".pi", "agent", "sessions", "--work-demo--", "2026-12-10T12-00-00-000Z_"+id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data := `{"type":"session","version":3,"id":"` + id + `","cwd":"` + cwd + `"}` + "\n" +
		`{"type":"custom","data":{"message":"nested text is not an envelope"}}` + "\n" +
		`{"type":"message","timestamp":"2026-12-10T12:00:01Z","message":{"role":"assistant","stopReason":"` + stop + `"}}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPiAdoptionRefusesIncompleteSession(t *testing.T) {
	root := t.TempDir()
	id := "01a25ceb-ba97-7468-bf3e-6362d93096c0"
	path := writePiAdoptionSession(t, root, id, root, "toolUse")
	boot := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, boot.Add(-time.Hour), boot.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, cwdIdentity, err := canonicalDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	inspector := &piInspector{home: func() (string, error) { return root, nil }, bootTime: func() (time.Time, error) { return boot, nil }, processes: func(context.Context) ([]piProcess, error) { return nil, nil }}
	err = inspector.InspectNativeConversation(context.Background(), launch.NativeConversationInspection{Root: &fsq.DeliveryRoot{}, Handle: "worker", Conversation: launch.ConversationIdentity{Provider: launch.PiProvider, ID: id}, ProjectRoot: root, Cwd: root, CwdIdentity: cwdIdentity, LaunchNonce: "nonce"})
	var refusal *launch.NativeConversationRefusalError
	if !errors.As(err, &refusal) || refusal.Code != launch.NativeAdoptionSourceIncomplete {
		t.Fatalf("incomplete refusal = %v", err)
	}
}

func TestPiAdoptionRefusesFinalAssistantWithoutStop(t *testing.T) {
	root := t.TempDir()
	id := "01a25ceb-ba97-7468-bf3e-6362d93096c0"
	path := writePiAdoptionSession(t, root, id, root, "stop")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString(`{"type":"message","message":{"role":"assistant"}}` + "\n")
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	boot := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, boot.Add(-time.Hour), boot.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, cwdIdentity, err := canonicalDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	inspector := &piInspector{home: func() (string, error) { return root, nil }, bootTime: func() (time.Time, error) { return boot, nil }, processes: func(context.Context) ([]piProcess, error) { return nil, nil }}
	err = inspector.InspectNativeConversation(context.Background(), launch.NativeConversationInspection{Root: &fsq.DeliveryRoot{}, Handle: "worker", Conversation: launch.ConversationIdentity{Provider: launch.PiProvider, ID: id}, ProjectRoot: root, Cwd: root, CwdIdentity: cwdIdentity, LaunchNonce: "nonce"})
	var refusal *launch.NativeConversationRefusalError
	if !errors.As(err, &refusal) || refusal.Code != launch.NativeAdoptionSourceIncomplete {
		t.Fatalf("missing-stop refusal = %v", err)
	}
}

func TestPiProcessScanReturnsConfirmedPiBeforeEarlierUncertainty(t *testing.T) {
	inspection := piProcessInspection{
		executable: func(pid int) (string, error) {
			if pid == 1 {
				return "", errors.New("unknown identity")
			}
			return "/usr/local/bin/pi", nil
		},
		gone:   func(int) bool { return false },
		kernel: func(int) (bool, error) { return false, nil },
	}
	processes, err := scanPiProcesses("1\n2\n", 99, inspection)
	if err != nil || len(processes) != 1 || processes[0].PID != 2 {
		t.Fatalf("processes=%+v err=%v", processes, err)
	}
}

func TestPiProcessScanExcludesCollectorAndProvenExit(t *testing.T) {
	inspection := piProcessInspection{
		executable: func(pid int) (string, error) { return "", errors.New("no executable") },
		gone:       func(pid int) bool { return pid == 2 },
		kernel:     func(int) (bool, error) { return false, nil },
	}
	processes, err := scanPiProcesses("1\n2\n", 1, inspection)
	if err != nil || len(processes) != 0 {
		t.Fatalf("processes=%+v err=%v", processes, err)
	}
}

func TestPiProcessScanDoesNotTreatDataArgumentAsEntrypoint(t *testing.T) {
	inspection := piProcessInspection{
		executable: func(int) (string, error) { return "/usr/bin/node", nil },
		args:       func(int) ([]string, error) { return []string{"node", "/srv/app.js", "pi"}, nil },
		gone:       func(int) bool { return false }, kernel: func(int) (bool, error) { return false, nil },
	}
	processes, err := scanPiProcesses("2\n", 1, inspection)
	if err == nil || len(processes) != 0 {
		t.Fatalf("processes=%+v err=%v", processes, err)
	}
}

func TestPiProcessScanIgnoresKnownCodexInterpreter(t *testing.T) {
	inspect := piProcessInspection{
		executable: func(int) (string, error) { return "/opt/homebrew/bin/node", nil },
		args:       func(int) ([]string, error) { return []string{"node", "/opt/homebrew/bin/codex"}, nil },
		gone:       func(int) bool { return false },
		kernel:     func(int) (bool, error) { return false, nil },
	}
	processes, err := scanPiProcesses("42\n", 7, inspect)
	if err != nil || len(processes) != 0 {
		t.Fatalf("Node-hosted Codex blocked Pi inspection: processes=%v, err=%v", processes, err)
	}
}

func TestInterpreterEntrypointRequiresUnambiguousAbsolutePath(t *testing.T) {
	if got, ok := interpreterEntrypoint("node", []string{"node", "--import", "x", "/tmp/pi"}); ok || got != "" {
		t.Fatalf("ambiguous entrypoint=%q ok=%v", got, ok)
	}
	if got, ok := interpreterEntrypoint("node", []string{"node", "/tmp/pi", "data"}); !ok || got != "/tmp/pi" {
		t.Fatalf("entrypoint=%q ok=%v", got, ok)
	}
}
