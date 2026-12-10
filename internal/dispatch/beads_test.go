package dispatch

import (
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// Regression: agent-message-queue-lipf — a queue that read an open card lost
// its assignment race when another queue wrote first.

func TestBeadsAssignRefusesCardChangedSinceRead(t *testing.T) {
	var got []string
	cmd := exec.Command("sh", "-c", "exit 13")
	runErr := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(runErr, &exit) || exit.ExitCode() != 13 {
		t.Skipf("shell exit helper unavailable: %v", runErr)
	}
	tracker := Beads{Run: func(argv []string) ([]byte, error) {
		got = append([]string(nil), argv...)
		return nil, runErr
	}}
	err := tracker.Assign("proj-card", "open", "", "alice")
	if exitcode.GetExitCode(err) != exitcode.ExitActionRequired || !strings.Contains(err.Error(), "another queue assigned it first") {
		t.Fatalf("stale assign error = %v, want action-required race refusal", err)
	}
	want := []string{"bd", "update", "proj-card", "--assignee", "alice", "--status", "in_progress", "--if-status", "open", "--if-assignee", ""}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("assign argv = %q, want %q", got, want)
	}
}

func TestBeadsMoveGuardsReadHolder(t *testing.T) {
	var got []string
	tracker := Beads{Run: func(argv []string) ([]byte, error) {
		got = append([]string(nil), argv...)
		return nil, nil
	}}
	if err := tracker.Move("proj-card", "in_progress", "alice", "bob"); err != nil {
		t.Fatal(err)
	}
	want := []string{"bd", "update", "proj-card", "--assignee", "bob", "--status", "in_progress", "--force", "--if-status", "in_progress", "--if-assignee", "alice"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("move argv = %q, want %q", got, want)
	}
}
