package dispatch

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestBeadsActiveForUsesSharedActiveWorkRule(t *testing.T) {
	rows := []Card{
		{ID: "demo-active", Title: "Active task", Status: "in_progress", Assignee: "seat", IssueType: "task"},
		{ID: "demo-epic", Title: "Parent epic", Status: "in_progress", Assignee: "seat", IssueType: "epic",
			Dependencies: []CardDependency{{DependsOnID: "demo-ignored", Type: "blocks"}}},
		{ID: "demo-blocked-field", Title: "Blocked via blocked_by", Status: "in_progress", Assignee: "seat", IssueType: "task", BlockedBy: []string{"demo-other"}},
		{ID: "demo-blocked-dep", Title: "Blocked via open dep", Status: "in_progress", Assignee: "seat", IssueType: "task",
			Dependencies: []CardDependency{{DependsOnID: "demo-open-blocker", Type: "blocks"}}},
		{ID: "demo-unblocked-dep", Title: "Blocker already closed", Status: "in_progress", Assignee: "seat", IssueType: "task",
			Dependencies: []CardDependency{{DependsOnID: "demo-closed-blocker", Type: "blocks"}}},
		{ID: "demo-human-label", Title: "Owner task", Status: "in_progress", Assignee: "seat", IssueType: "task", Labels: []string{"human"}},
		{ID: "demo-child", Title: "Child task", Status: "in_progress", Assignee: "seat", IssueType: "task",
			Dependencies: []CardDependency{{DependsOnID: "demo-epic", Type: "parent-child"}}},
	}
	blockers := []Card{
		{ID: "demo-open-blocker", Status: "open"},
		{ID: "demo-closed-blocker", Status: "closed"},
	}

	var calls [][]string
	beads := Beads{Run: func(argv []string) ([]byte, error) {
		calls = append(calls, append([]string(nil), argv...))
		switch {
		case slices.Contains(argv, "--assignee") && slices.Contains(argv, "seat"):
			return json.Marshal(rows)
		case slices.Contains(argv, "--assignee") && slices.Contains(argv, "user"):
			return json.Marshal([]Card{{ID: "demo-owner", Status: "in_progress", Assignee: "user", IssueType: "task"}})
		case slices.Contains(argv, "--id"):
			gotIDs := argv[slices.Index(argv, "--id")+1]
			wantIDs := "demo-closed-blocker,demo-open-blocker"
			if gotIDs != wantIDs {
				return nil, fmt.Errorf("unexpected blocker lookup %q, want %q", gotIDs, wantIDs)
			}
			return json.Marshal(blockers)
		default:
			return nil, fmt.Errorf("unexpected command %v", argv)
		}
	}}

	active, err := beads.ActiveFor("seat")
	if err != nil {
		t.Fatalf("ActiveFor(seat) error: %v", err)
	}
	gotIDs := make([]string, len(active))
	for i, c := range active {
		gotIDs[i] = c.ID
	}
	wantIDs := []string{"demo-active", "demo-unblocked-dep", "demo-child"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("ActiveFor(seat) = %v, want %v", gotIDs, wantIDs)
	}
	if len(calls) != 2 {
		t.Fatalf("expected exactly 2 local bd calls (list + blocker lookup), got %d: %v", len(calls), calls)
	}

	ownerActive, err := beads.ActiveFor("user")
	if err != nil {
		t.Fatalf("ActiveFor(user) error: %v", err)
	}
	if len(ownerActive) != 0 {
		t.Fatalf("ActiveFor(user) = %+v, want empty", ownerActive)
	}
}

func TestBeadsActiveForSkipsBlockerLookupWhenNoBlocksDep(t *testing.T) {
	calls := 0
	beads := Beads{Run: func(argv []string) ([]byte, error) {
		calls++
		if slices.Contains(argv, "--assignee") {
			return json.Marshal([]Card{
				{ID: "demo-1", Status: "in_progress", Assignee: "seat", IssueType: "task",
					Dependencies: []CardDependency{{DependsOnID: "demo-epic", Type: "parent-child"}}},
			})
		}
		return nil, fmt.Errorf("unexpected extra bd call: %v", argv)
	}}
	active, err := beads.ActiveFor("seat")
	if err != nil || len(active) != 1 || active[0].ID != "demo-1" || calls != 1 {
		t.Fatalf("active=%+v err=%v calls=%d", active, err, calls)
	}
}

func TestNextAdmitsWhenSeatHoldsOnlyUncountedWork(t *testing.T) {
	setupQueue := func(t *testing.T) (*fsq.DeliveryRoot, thread.ScanRoot) {
		t.Helper()
		root := t.TempDir()
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
		for _, agent := range []string{"seat", "lead"} {
			if err := fsq.EnsureAgentDirs(root, agent); err != nil {
				t.Fatal(err)
			}
		}
		identity, err := fsq.SnapshotDeliveryRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		fs, err := fsq.OpenDeliveryRoot(root, identity)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = fs.Close() })
		return fs, thread.ScanRoot{Root: filepath.Clean(root)}
	}

	t.Run("epic blocked and human cards do not block next claim", func(t *testing.T) {
		fs, scanRoot := setupQueue(t)
		ready := Card{ID: "work-ready", Title: "Ready work", Description: "Implement feature.", Status: "open", Labels: []string{"fleet"}}
		held := []Card{
			{ID: "work-epic", Title: "Epic", Status: "in_progress", Assignee: "seat", IssueType: "epic"},
			{ID: "work-blocked", Title: "Blocked", Status: "in_progress", Assignee: "seat", BlockedBy: []string{"work-dep"}},
			{ID: "work-human", Title: "Owner item", Status: "in_progress", Assignee: "seat", Labels: []string{"human"}},
		}
		beads := Beads{
			Required: true,
			Run: func(argv []string) ([]byte, error) {
				switch {
				case slices.Contains(argv, "where"):
					return []byte(`{"path":".beads"}`), nil
				case slices.Contains(argv, "--assignee"):
					return json.Marshal(held)
				case slices.Contains(argv, "ready"):
					return json.Marshal([]Card{ready})
				case slices.Contains(argv, "--id"):
					return json.Marshal([]Card{ready})
				case slices.Contains(argv, "--claim"):
					ready.Assignee = "seat"
					ready.Status = "in_progress"
					return json.Marshal([]Card{ready})
				default:
					return nil, fmt.Errorf("unexpected bd command %v", argv)
				}
			},
		}
		seq := 0
		send := func(_ string, _ Message) (string, error) {
			seq++
			return fmt.Sprintf("msg-%d", seq), nil
		}
		res, err := Next(Request{Action: "next", Actor: "seat", To: "seat", PullLead: "lead", Root: scanRoot}, fs, beads, send)
		if err != nil {
			t.Fatalf("Next refused uncounted work: %v", err)
		}
		if res.Item != "work-ready" || res.Assignee != "seat" {
			t.Fatalf("Next result = %+v, want work-ready assigned to seat", res)
		}
	})

	t.Run("counted active card still blocks next claim", func(t *testing.T) {
		fs, scanRoot := setupQueue(t)
		beads := Beads{
			Required: true,
			Run: func(argv []string) ([]byte, error) {
				switch {
				case slices.Contains(argv, "--assignee"):
					return json.Marshal([]Card{
						{ID: "work-epic", Status: "in_progress", Assignee: "seat", IssueType: "epic"},
						{ID: "work-active", Status: "in_progress", Assignee: "seat", IssueType: "task"},
					})
				default:
					return nil, fmt.Errorf("unexpected bd command %v", argv)
				}
			},
		}
		_, err := Next(Request{Action: "next", Actor: "seat", To: "seat", PullLead: "lead", Root: scanRoot}, fs, beads, func(string, Message) (string, error) {
			return "", fmt.Errorf("should not send")
		})
		if exitcode.GetExitCode(err) != exitcode.ExitActionRequired || !strings.Contains(err.Error(), "work-active") {
			t.Fatalf("Next error = %v, want action-required naming work-active", err)
		}
	})
}
