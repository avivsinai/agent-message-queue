package route

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// A send or reply to a project that has no entry in this project's peers map
// refuses with the project, the .amqrc path, the one remedy and the
// obligation expiry, under the not-found exit code. It is never the
// transient sentinel: no retry routes the message.
func TestPlanDeliveryUnknownProjectRefusesWithRemedy(t *testing.T) {
	root := t.TempDir()
	rc := `{"project": "here", "root": "` + root + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(rc), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Walker{}.PlanDelivery(root, "officelab", "", DeliveryOptions{})
	if err == nil {
		t.Fatal("expected refusal, got nil")
	}
	pec, ok := PeerNotConfigured(err)
	if !ok {
		t.Fatalf("expected PeerNotConfiguredError, got %T: %v", err, err)
	}
	if pec.Project != "officelab" {
		t.Fatalf("project = %q", pec.Project)
	}
	if pec.ConfigPath == "" {
		t.Fatal("refusal must name the .amqrc path")
	}
	if code := exitcode.GetExitCode(err); code != exitcode.ExitNotFound {
		t.Fatalf("exit = %d, want not-found", code)
	}
	text := pec.Message(14 * time.Hour * 24)
	for _, want := range []string{
		`"officelab" is not a peer of this project`,
		"no entry in the peers map",
		"add its base root to the peers map and retry",
		"expires after 14 days",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("refusal %q misses %q", text, want)
		}
	}
}
