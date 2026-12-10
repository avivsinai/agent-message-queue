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
			return []piProcess{{PID: 42, Command: "pi --session-id " + id}}, nil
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

func TestPiAdoptionRefusesLiveProcessInDeclaredCwd(t *testing.T) {
	root := t.TempDir()
	id := "01a25ceb-ba97-7468-bf3e-6362d93096c0"
	path := writePiAdoptionSession(t, root, id, root, "stop")
	boot := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, boot.Add(-time.Hour), boot.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	canonicalRoot, cwdIdentity, err := canonicalDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	inspector := &piInspector{
		home: func() (string, error) { return root, nil }, bootTime: func() (time.Time, error) { return boot, nil },
		processes:  func(context.Context) ([]piProcess, error) { return []piProcess{{PID: 42, Command: "amit"}}, nil },
		processCwd: func(int) (string, error) { return root, nil },
	}
	err = inspector.InspectNativeConversation(context.Background(), launch.NativeConversationInspection{Root: &fsq.DeliveryRoot{}, Handle: "worker", Conversation: launch.ConversationIdentity{Provider: launch.PiProvider, ID: id}, ProjectRoot: root, Cwd: canonicalRoot, CwdIdentity: cwdIdentity, LaunchNonce: "nonce"})
	var refusal *launch.NativeConversationRefusalError
	if !errors.As(err, &refusal) || refusal.Code != PiAdoptionConversationInUse {
		t.Fatalf("same-cwd refusal = %v", err)
	}
}

func TestPiAdoptionRefusesUnreadableLiveProcess(t *testing.T) {
	root := t.TempDir()
	id := "01a25ceb-ba97-7468-bf3e-6362d93096c0"
	path := writePiAdoptionSession(t, root, id, root, "stop")
	boot := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, boot.Add(-time.Hour), boot.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	inspector := &piInspector{
		home: func() (string, error) { return root, nil }, bootTime: func() (time.Time, error) { return boot, nil },
		processes:  func(context.Context) ([]piProcess, error) { return []piProcess{{PID: 42, Command: "amit"}}, nil },
		processCwd: func(int) (string, error) { return "", errors.New("unreadable") },
	}
	err := inspector.InspectNativeConversation(context.Background(), launch.NativeConversationInspection{Root: &fsq.DeliveryRoot{}, Handle: "worker", Conversation: launch.ConversationIdentity{Provider: launch.PiProvider, ID: id}, ProjectRoot: root, Cwd: root, LaunchNonce: "nonce"})
	var refusal *launch.NativeConversationRefusalError
	if !errors.As(err, &refusal) || refusal.Code != launch.NativeAdoptionSourceUnverified {
		t.Fatalf("unreadable-process refusal = %v", err)
	}
}
