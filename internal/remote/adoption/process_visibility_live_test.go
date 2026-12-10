//go:build darwin || linux

package adoption

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestLiveCleanHostProcessScan(t *testing.T) {
	if os.Getenv("AMQ_PI_ADOPTION_LIVE") != "1" {
		t.Skip("opt-in live proof; set AMQ_PI_ADOPTION_LIVE=1 on a clean host")
	}
	processes, err := listPiProcesses(context.Background())
	if err != nil {
		t.Fatalf("scan clean host: %v", err)
	}
	if len(processes) != 0 {
		t.Fatalf("clean host has pi processes: %+v", processes)
	}
}

func TestLiveCleanHostAdoptionProof(t *testing.T) {
	if os.Getenv("AMQ_PI_ADOPTION_LIVE") != "1" {
		t.Skip("opt-in live proof; set AMQ_PI_ADOPTION_LIVE=1 on a clean host")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := t.TempDir()
	id := "01a25ceb-ba97-7468-bf3e-6362d93096c0"
	path := writePiAdoptionSession(t, home, id, project, "stop")
	boot, err := launch.CurrentBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, boot.Add(-time.Hour), boot.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, cwdIdentity, err := canonicalDirectory(project)
	if err != nil {
		t.Fatal(err)
	}
	err = NewPi().InspectNativeConversation(context.Background(), launch.NativeConversationInspection{
		Root: &fsq.DeliveryRoot{}, Handle: "worker",
		Conversation: launch.ConversationIdentity{Provider: launch.PiProvider, ID: id},
		ProjectRoot:  project, Cwd: project, CwdIdentity: cwdIdentity, LaunchNonce: "nonce",
	})
	if err != nil {
		t.Fatalf("inspect previous-boot conversation: %v", err)
	}
}
