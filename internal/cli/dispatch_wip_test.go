package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type wipTestBoard struct {
	cards   []dispatch.Card
	updates [][]string
}

func (b *wipTestBoard) run(argv []string) ([]byte, error) {
	switch {
	case slices.Contains(argv, "where"):
		return []byte(`{"path":"/project/.beads"}`), nil
	case slices.Contains(argv, "list") && slices.Contains(argv, "--id"):
		id := argv[slices.Index(argv, "--id")+1]
		for i := range b.cards {
			if b.cards[i].ID == id {
				return json.Marshal(b.cards[i : i+1])
			}
		}
		return []byte("[]"), nil
	case slices.Contains(argv, "list") && slices.Contains(argv, "--status") && slices.Contains(argv, "in_progress"):
		seat := ""
		if idx := slices.Index(argv, "--assignee"); idx >= 0 && idx+1 < len(argv) {
			seat = argv[idx+1]
		}
		out := []dispatch.Card{}
		for _, c := range b.cards {
			if c.Status != "in_progress" {
				continue
			}
			if seat != "" && c.Assignee != seat {
				continue
			}
			out = append(out, c)
		}
		return json.Marshal(out)
	case slices.Contains(argv, "ready") && slices.Contains(argv, "--unassigned") && slices.Contains(argv, "fleet"):
		out := []dispatch.Card{}
		for _, c := range b.cards {
			if c.Status == "open" && c.Assignee == "" && slices.Contains(c.Labels, "fleet") {
				out = append(out, c)
			}
		}
		return json.Marshal(out)
	case slices.Contains(argv, "--claim"):
		id := argv[2]
		actor := argv[slices.Index(argv, "--actor")+1]
		for i := range b.cards {
			if b.cards[i].ID == id && b.cards[i].Assignee == "" {
				b.cards[i].Assignee = actor
				b.cards[i].Status = "in_progress"
				return json.Marshal(b.cards[i : i+1])
			}
		}
		return nil, fmt.Errorf("cannot claim %s", id)
	case len(argv) > 1 && argv[1] == "update":
		b.updates = append(b.updates, slices.Clone(argv))
		id := argv[2]
		for i := range b.cards {
			if b.cards[i].ID == id {
				if idx := slices.Index(argv, "--assignee"); idx >= 0 {
					b.cards[i].Assignee = argv[idx+1]
				}
				if idx := slices.Index(argv, "--status"); idx >= 0 {
					b.cards[i].Status = argv[idx+1]
				}
			}
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("unexpected command %v", argv)
	}
}

func TestDispatchAssignWIPLimitsReplayAndForce(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "alice", "bob")
	if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead","wip_limit":{"per_seat":1,"board":2}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	board := &wipTestBoard{cards: []dispatch.Card{
		{ID: "work-a1", Title: "Alice active", Status: "in_progress", Assignee: "alice"},
		{ID: "work-epic", Title: "Parent epic", Status: "in_progress", Assignee: "alice", IssueType: "epic"},
		{ID: "work-new1", Title: "New one", Description: "Do one.", Status: "open"},
		{ID: "work-new2", Title: "New two", Description: "Do two.", Status: "open"},
		{ID: "work-new3", Title: "New three", Description: "Do three.", Status: "open"},
	}}

	// Per-seat WIP blocks assigning a second non-epic card to alice.
	_, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"assign", "work-new1", "--me", "lead", "--to", "alice", "--tracker", "beads", "--root", root}, board.run, syncSharedPR)
	})
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "alice") || !strings.Contains(err.Error(), "work-a1") || !strings.Contains(err.Error(), "--force-wip") {
		t.Fatalf("per-seat refusal = %v (exit %d)", err, GetExitCode(err))
	}
	if entries, _ := os.ReadDir(fsq.AgentInboxNew(root, "alice")); len(entries) != 0 || len(board.updates) != 0 {
		t.Fatalf("per-seat refusal leaked side effects: inbox=%d updates=%d", len(entries), len(board.updates))
	}

	// Bob has 0 active items and board has 1 non-epic active (< 2): assign succeeds.
	assigned := dispatchResult(t, root, board.run, "assign", "work-new1", "--me", "lead", "--to", "bob", "--tracker", "beads")
	if assigned.Assignee != "bob" || len(board.updates) != 1 {
		t.Fatalf("bob assign = %+v, updates=%d", assigned, len(board.updates))
	}

	// Idempotent replay for bob still succeeds even though bob is now at per_seat=1 and board is at board=2.
	replayed := dispatchResult(t, root, board.run, "assign", "work-new1", "--me", "lead", "--to", "bob", "--tracker", "beads")
	if replayed.Opener != assigned.Opener || len(board.updates) != 1 {
		t.Fatalf("idempotent replay = %+v, updates=%d", replayed, len(board.updates))
	}

	// Board WIP blocks assigning work-new2 even to a fresh seat or alice (check board cap on charlie).
	root2 := initializedSendMailboxRoot(t, "lead", "alice", "bob", "charlie")
	if err := os.WriteFile(filepath.Join(root2, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead","wip_limit":{"per_seat":2,"board":2}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"assign", "work-new2", "--me", "lead", "--to", "charlie", "--tracker", "beads", "--root", root2}, board.run, syncSharedPR)
	})
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "board WIP limit of 2") || !strings.Contains(err.Error(), "--force-wip") {
		t.Fatalf("board refusal = %v (exit %d)", err, GetExitCode(err))
	}

	// --force-wip overrides both per-seat and board limits.
	forced := dispatchResult(t, root, board.run, "assign", "work-new3", "--me", "lead", "--to", "alice", "--tracker", "beads", "--force-wip")
	if forced.Assignee != "alice" || forced.Opener == "" {
		t.Fatalf("forced assign = %+v", forced)
	}
}

func TestDispatchMoveWIPLimits(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "alice", "bob", "charlie")
	if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead","wip_limit":{"per_seat":1,"board":2}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	board := &wipTestBoard{cards: []dispatch.Card{
		{ID: "work-m1", Title: "Move me", Description: "Move brief.", Status: "open"},
		{ID: "work-b1", Title: "Bob active", Status: "in_progress", Assignee: "bob"},
	}}

	// Assign work-m1 to alice (board becomes 2 == cap, alice has 1, bob has 1, charlie has 0).
	dispatchResult(t, root, board.run, "assign", "work-m1", "--me", "lead", "--to", "alice", "--tracker", "beads")

	// Move work-m1 to bob fails on bob's per_seat=1 limit.
	_, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"move", "work-m1", "--me", "lead", "--to", "bob", "--reason", "rebalance", "--tracker", "beads", "--root", root}, board.run, syncSharedPR)
	})
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "bob") || !strings.Contains(err.Error(), "work-b1") || !strings.Contains(err.Error(), "--force-wip") {
		t.Fatalf("move per-seat refusal = %v (exit %d)", err, GetExitCode(err))
	}

	// Move work-m1 (already in_progress) to charlie succeeds even though board is already at cap 2!
	moved := dispatchResult(t, root, board.run, "move", "work-m1", "--me", "lead", "--to", "charlie", "--reason", "rebalance", "--tracker", "beads")
	if moved.Assignee != "charlie" {
		t.Fatalf("move to idle seat at board cap failed: %+v", moved)
	}

	// Idempotent replay of the move succeeds even though charlie now holds work-m1 (at per_seat=1).
	replayed := dispatchResult(t, root, board.run, "move", "work-m1", "--me", "lead", "--to", "charlie", "--reason", "rebalance", "--tracker", "beads")
	if replayed.Opener != moved.Opener {
		t.Fatalf("move replay = %+v, want opener %s", replayed, moved.Opener)
	}

	// Moving a non-in_progress card onto an idle seat DOES enforce board WIP limit.
	board.cards = append(board.cards, dispatch.Card{ID: "work-c2", Title: "Extra active", Status: "in_progress", Assignee: "charlie"})
	board.cards[0].Status = "open"
	board.cards[0].Assignee = ""
	_, _, err = captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"move", "work-m1", "--me", "lead", "--to", "alice", "--reason", "reopen-move", "--tracker", "beads", "--root", root}, board.run, syncSharedPR)
	})
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "board WIP limit of 2") {
		t.Fatalf("non-in_progress move board refusal = %v (exit %d)", err, GetExitCode(err))
	}
	board.cards = board.cards[:2]
	board.cards[0].Status = "in_progress"
	board.cards[0].Assignee = "charlie"

	// --force-wip allows moving onto bob despite bob holding work-b1.
	forcedMove := dispatchResult(t, root, board.run, "move", "work-m1", "--me", "lead", "--to", "bob", "--reason", "urgent", "--tracker", "beads", "--force-wip")
	if forcedMove.Assignee != "bob" {
		t.Fatalf("forced move = %+v", forcedMove)
	}
}

func TestDispatchNextBoardWIPLimit(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "seat", "other")
	if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead","wip_limit":{"per_seat":1,"board":2}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	board := &wipTestBoard{cards: []dispatch.Card{
		{ID: "work-1", Title: "Active 1", Status: "in_progress", Assignee: "other"},
		{ID: "work-2", Title: "Active 2", Status: "in_progress", Assignee: "other"},
		{ID: "work-ready", Title: "Ready item", Description: "Pull me.", Status: "open", Labels: []string{"fleet"}},
	}}

	// Board is at cap 2: next refuses without claiming.
	_, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"next", "--root", root, "--me", "seat"}, board.run, syncSharedPR)
	})
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "board WIP limit of 2") {
		t.Fatalf("next board cap refusal = %v (exit %d)", err, GetExitCode(err))
	}
	if board.cards[2].Assignee != "" {
		t.Fatalf("refused next still claimed card: %+v", board.cards[2])
	}

	// Turning work-2 into an epic drops non-epic board WIP to 1 (< 2): next succeeds.
	board.cards[1].IssueType = "epic"
	pulled := dispatchResult(t, root, board.run, "next", "--me", "seat")
	if pulled.Item != "work-ready" || board.cards[2].Assignee != "seat" {
		t.Fatalf("next below board cap = %+v, card = %+v", pulled, board.cards[2])
	}
}

func TestDispatchRejectsNegativeWIPLimitInAmqrc(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "seat")
	if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead","wip_limit":{"per_seat":-1}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	board := &wipTestBoard{}
	for _, args := range [][]string{
		{"assign", "work-1", "--me", "lead", "--to", "seat", "--body", "Brief.", "--tracker", "none", "--root", root},
		{"next", "--me", "seat", "--root", root},
	} {
		_, _, err := captureEnvOutput(t, func() error {
			return dispatchWithTools(args, board.run, syncSharedPR)
		})
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "dispatch.wip_limit") {
			t.Fatalf("%v: err = %v (exit %d), want ExitActionRequired", args, err, GetExitCode(err))
		}
	}
}
