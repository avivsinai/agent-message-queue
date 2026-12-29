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
	want := []string{"bd", "update", "proj-card", "--assignee", "bob", "--status", "in_progress", "--if-status", "in_progress", "--if-assignee", "alice"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("move argv = %q, want %q", got, want)
	}
}

func TestBeadsActiveForPreservesEpicsAndActiveAllExcludesEpics(t *testing.T) {
	var calls [][]string
	tracker := Beads{Run: func(argv []string) ([]byte, error) {
		calls = append(calls, append([]string(nil), argv...))
		return []byte(`[
			{"id":"proj-epic","status":"in_progress","assignee":"alice","issue_type":"epic"},
			{"id":"proj-task","status":"in_progress","assignee":"alice","issue_type":"task"}
		]`), nil
	}}

	// ActiveFor retains all held cards (including epics) so legacy dispatch next
	// self-pull behavior stays unchanged when wip_limit is absent or disabled.
	seatCards, err := tracker.ActiveFor("alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(seatCards) != 2 || seatCards[0].ID != "proj-epic" || seatCards[1].ID != "proj-task" {
		t.Fatalf("ActiveFor(alice) = %+v, want both proj-epic and proj-task", seatCards)
	}

	// ActiveAll excludes parent epics from board-wide WIP counts.
	allCards, err := tracker.ActiveAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(allCards) != 1 || allCards[0].ID != "proj-task" {
		t.Fatalf("ActiveAll() = %+v, want only proj-task", allCards)
	}
	wantAll := []string{"bd", "--readonly", "--sandbox", "list", "--status", "in_progress", "--limit", "0", "--json"}
	if !reflect.DeepEqual(calls[1], wantAll) {
		t.Fatalf("ActiveAll argv = %q, want %q", calls[1], wantAll)
	}

	// ActiveAll rejects a non-in_progress card returned by Beads.
	bad := Beads{Run: func([]string) ([]byte, error) {
		return []byte(`[{"id":"proj-open","status":"open"}]`), nil
	}}
	if _, err := bad.ActiveAll(); err == nil || !strings.Contains(err.Error(), "outside active work") {
		t.Fatalf("ActiveAll non-in_progress err = %v, want error", err)
	}
}
