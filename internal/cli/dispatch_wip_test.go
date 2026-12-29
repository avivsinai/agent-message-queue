package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

// Regression (PR #3134 review): concurrent WIP-limited operations must be
// serialized across shared seat/board capacity so two callers racing for the
// last slot cannot both commit to Beads and breach the WIP cap.
func TestDispatchConcurrentWIPAdmissionSerializesLastSlot(t *testing.T) {
	cases := []struct {
		name  string
		rc    string
		cards []dispatch.Card
		setup func(t *testing.T, root string, board *wipTestBoard)
		args  [2][]string
	}{
		{
			name: "assign+assign board=1",
			rc:   `{"root":".","dispatch":{"lead":"lead","wip_limit":{"board":1}}}`,
			cards: []dispatch.Card{
				{ID: "work-1", Title: "One", Description: "One.", Status: "open"},
				{ID: "work-2", Title: "Two", Description: "Two.", Status: "open"},
			},
			args: [2][]string{
				{"assign", "work-1", "--me", "lead", "--to", "alice", "--tracker", "beads"},
				{"assign", "work-2", "--me", "lead", "--to", "bob", "--tracker", "beads"},
			},
		},
		{
			name: "assign+assign per_seat=1",
			rc:   `{"root":".","dispatch":{"lead":"lead","wip_limit":{"per_seat":1}}}`,
			cards: []dispatch.Card{
				{ID: "work-1", Title: "One", Description: "One.", Status: "open"},
				{ID: "work-2", Title: "Two", Description: "Two.", Status: "open"},
			},
			args: [2][]string{
				{"assign", "work-1", "--me", "lead", "--to", "alice", "--tracker", "beads"},
				{"assign", "work-2", "--me", "lead", "--to", "alice", "--tracker", "beads"},
			},
		},
		{
			name: "next+next board=1",
			rc:   `{"root":".","dispatch":{"lead":"lead","wip_limit":{"board":1}}}`,
			cards: []dispatch.Card{
				{ID: "work-1", Title: "One", Description: "One.", Status: "open", Labels: []string{"fleet"}},
				{ID: "work-2", Title: "Two", Description: "Two.", Status: "open", Labels: []string{"fleet"}},
			},
			args: [2][]string{
				{"next", "--me", "alice"},
				{"next", "--me", "bob"},
			},
		},
		{
			name: "assign+move per_seat=1",
			rc:   `{"root":".","dispatch":{"lead":"lead","wip_limit":{"per_seat":1}}}`,
			cards: []dispatch.Card{
				{ID: "work-1", Title: "One", Description: "One.", Status: "open"},
				{ID: "work-2", Title: "Two", Description: "Two.", Status: "open"},
			},
			setup: func(t *testing.T, root string, board *wipTestBoard) {
				dispatchResult(t, root, board.run, "assign", "work-1", "--me", "lead", "--to", "alice", "--tracker", "beads")
			},
			args: [2][]string{
				{"move", "work-1", "--me", "lead", "--to", "bob", "--reason", "rebalance", "--tracker", "beads"},
				{"assign", "work-2", "--me", "lead", "--to", "bob", "--tracker", "beads"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := initializedSendMailboxRoot(t, "lead", "alice", "bob")
			if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(tc.rc), 0o600); err != nil {
				t.Fatal(err)
			}
			board := &wipTestBoard{cards: slices.Clone(tc.cards)}
			if tc.setup != nil {
				tc.setup(t, root, board)
			}
			var mu sync.Mutex
			scans := 0
			commits := 0
			both := make(chan struct{})
			tool := func(argv []string) ([]byte, error) {
				mu.Lock()
				out, err := board.run(argv)
				if err == nil && len(argv) > 1 && argv[1] == "update" {
					commits++
				}
				scan := slices.Contains(argv, "list") && slices.Contains(argv, "--status")
				if scan {
					scans++
					if scans == 2 {
						close(both)
					}
				}
				mu.Unlock()
				if scan {
					select {
					case <-both:
					case <-time.After(250 * time.Millisecond):
					}
				}
				return out, err
			}
			errs := make(chan error, 2)
			for i := range 2 {
				argv := append(slices.Clone(tc.args[i]), "--root", root)
				go func() {
					errs <- dispatchWithTools(argv, tool, syncSharedPR)
				}()
			}
			e1, e2 := <-errs, <-errs
			succeeded := 0
			actionRequired := 0
			for _, err := range []error{e1, e2} {
				if err == nil {
					succeeded++
				} else if GetExitCode(err) == ExitActionRequired {
					actionRequired++
				}
			}
			if succeeded != 1 || actionRequired != 1 || commits != 1 {
				t.Fatalf("concurrent %s: succeeded=%d actionRequired=%d commits=%d errs=(%v, %v) cards=%+v", tc.name, succeeded, actionRequired, commits, e1, e2, board.cards)
			}
		})
	}
}

// Regression (PR #3134 review): retrying a half-committed assign or move whose
// tracker write previously failed will acquire new capacity, so it must still
// enforce WIP limits while true no-write replays remain idempotent.
func TestDispatchHalfCommittedRetryEnforcesWIPLimits(t *testing.T) {
	t.Run("assign", func(t *testing.T) {
		root := initializedSendMailboxRoot(t, "lead", "alice")
		if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead","wip_limit":{"per_seat":1,"board":1}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		board := &wipTestBoard{cards: []dispatch.Card{
			{ID: "work-1", Title: "One", Description: "Brief one.", Status: "open"},
			{ID: "work-2", Title: "Two", Description: "Brief two.", Status: "open"},
		}}
		failNextUpdate := true
		tool := func(argv []string) ([]byte, error) {
			if failNextUpdate && len(argv) > 1 && argv[1] == "update" {
				failNextUpdate = false
				return nil, errors.New("tracker unreachable")
			}
			return board.run(argv)
		}
		runAssign := func(id string) error {
			_, _, err := captureEnvOutput(t, func() error {
				return dispatchWithTools([]string{"assign", id, "--me", "lead", "--to", "alice", "--tracker", "beads", "--root", root}, tool, syncSharedPR)
			})
			return err
		}
		// First assign commits AMQ todo, then fails tracker update -> card stays open.
		if err := runAssign("work-1"); err == nil || board.cards[0].Status != "open" {
			t.Fatalf("first assign err=%v card=%+v, want tracker failure with card still open", err, board.cards[0])
		}
		// work-2 takes the single slot (per_seat=1, board=1).
		if err := runAssign("work-2"); err != nil {
			t.Fatalf("second assign failed: %v", err)
		}
		// Retrying work-1 would acquire new capacity and must be refused.
		retryErr := runAssign("work-1")
		if GetExitCode(retryErr) != ExitActionRequired || board.cards[0].Status != "open" || len(board.updates) != 1 {
			t.Fatalf("half-committed assign retry err=%v (exit %d) cards=%+v updates=%d", retryErr, GetExitCode(retryErr), board.cards, len(board.updates))
		}
		// True no-write replay of work-2 (already in_progress on alice) stays idempotent.
		if err := runAssign("work-2"); err != nil || len(board.updates) != 1 {
			t.Fatalf("true idempotent assign replay err=%v updates=%d", err, len(board.updates))
		}
	})

	t.Run("move", func(t *testing.T) {
		root := initializedSendMailboxRoot(t, "lead", "alice", "bob")
		if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead","wip_limit":{"per_seat":1,"board":2}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		board := &wipTestBoard{cards: []dispatch.Card{
			{ID: "work-1", Title: "One", Description: "Brief one.", Status: "open"},
			{ID: "work-2", Title: "Two", Description: "Brief two.", Status: "open"},
		}}
		dispatchResult(t, root, board.run, "assign", "work-1", "--me", "lead", "--to", "alice", "--tracker", "beads")

		failNextUpdate := true
		tool := func(argv []string) ([]byte, error) {
			if failNextUpdate && len(argv) > 1 && argv[1] == "update" {
				failNextUpdate = false
				return nil, errors.New("tracker unreachable")
			}
			return board.run(argv)
		}
		// First move commits AMQ successor todo to bob, then fails tracker update -> card still on alice.
		_, _, err := captureEnvOutput(t, func() error {
			return dispatchWithTools([]string{"move", "work-1", "--me", "lead", "--to", "bob", "--reason", "rebalance", "--tracker", "beads", "--root", root}, tool, syncSharedPR)
		})
		if err == nil || board.cards[0].Assignee != "alice" {
			t.Fatalf("first move err=%v card=%+v, want tracker failure with card still on alice", err, board.cards[0])
		}
		// work-2 fills bob's per_seat=1 slot.
		dispatchResult(t, root, tool, "assign", "work-2", "--me", "lead", "--to", "bob", "--tracker", "beads")

		// Retrying move of work-1 to bob would give bob 2 cards and must fail.
		_, _, retryErr := captureEnvOutput(t, func() error {
			return dispatchWithTools([]string{"move", "work-1", "--me", "lead", "--to", "bob", "--reason", "rebalance", "--tracker", "beads", "--root", root}, tool, syncSharedPR)
		})
		if GetExitCode(retryErr) != ExitActionRequired || board.cards[0].Assignee != "alice" || len(board.updates) != 2 {
			t.Fatalf("half-committed move retry err=%v (exit %d) cards=%+v updates=%d", retryErr, GetExitCode(retryErr), board.cards, len(board.updates))
		}
	})
}

// Regression (PR #3134 review): when wip_limit is absent or 0, dispatch next
// must preserve its legacy ActiveFor hold on an in_progress epic, while
// configured per_seat WIP limits on assign still exclude parent epics.
func TestDispatchNextPreservesLegacyEpicHoldWhenWIPDisabled(t *testing.T) {
	for _, tc := range []struct {
		name string
		rc   string
	}{
		{"absent wip_limit", `{"root":".","dispatch":{"lead":"lead"}}`},
		{"zero wip_limit", `{"root":".","dispatch":{"lead":"lead","wip_limit":{"per_seat":0,"board":0}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := initializedSendMailboxRoot(t, "lead", "seat")
			if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(tc.rc), 0o600); err != nil {
				t.Fatal(err)
			}
			board := &wipTestBoard{cards: []dispatch.Card{
				{ID: "work-ep", Title: "Existing parent", IssueType: "epic", Status: "in_progress", Assignee: "seat"},
				{ID: "work-2", Title: "New task", Description: "Two.", Status: "open", Labels: []string{"fleet"}},
			}}
			_, _, err := captureEnvOutput(t, func() error {
				return dispatchWithTools([]string{"next", "--root", root, "--me", "seat"}, board.run, syncSharedPR)
			})
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "already holds work-ep") || board.cards[1].Status != "open" {
				t.Fatalf("%s: next err=%v (exit %d), new card=%+v", tc.name, err, GetExitCode(err), board.cards[1])
			}
		})
	}

	// With per_seat=1 configured, assign still excludes parent epics from WIP counts.
	root := initializedSendMailboxRoot(t, "lead", "seat")
	if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead","wip_limit":{"per_seat":1}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	board := &wipTestBoard{cards: []dispatch.Card{
		{ID: "work-ep", Title: "Existing parent", IssueType: "epic", Status: "in_progress", Assignee: "seat"},
		{ID: "work-2", Title: "New task", Description: "Two.", Status: "open"},
	}}
	res := dispatchResult(t, root, board.run, "assign", "work-2", "--me", "lead", "--to", "seat", "--tracker", "beads")
	if res.Assignee != "seat" || board.cards[1].Status != "in_progress" {
		t.Fatalf("assign with existing epic failed: %+v, card=%+v", res, board.cards[1])
	}
}

// Regression (PR #3134 review): sibling sessions sharing one queue base and
// .amqrc must serialize WIP admission on the shared base root's wip.lock
// (including session vs direct base), while disabled wip_limit must not create
// a base wip.lock.
func TestDispatchConcurrentWIPLockAcrossSiblingSessionsAndBase(t *testing.T) {
	for _, tc := range []struct {
		name     string
		action   string
		useBaseB bool
	}{
		{"sibling sessions assign+assign", "assign", false},
		{"sibling sessions next+next", "next", false},
		{"session vs direct base assign+assign", "assign", true},
		{"session vs direct base next+next", "next", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			parent := t.TempDir()
			t.Chdir(parent)
			baseRoot := filepath.Join(parent, ".agent-mail")
			s1 := sessionRoot(t, parent, "session1", "lead", "alice", "bob")
			s2 := sessionRoot(t, parent, "session2", "lead", "alice", "bob")
			configureSendTestRoot(t, baseRoot, "lead", "alice", "bob")
			if err := os.WriteFile(filepath.Join(parent, ".amqrc"), []byte(`{"root":".agent-mail","dispatch":{"lead":"lead","wip_limit":{"board":1}}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			roots := [2]string{s1, s2}
			if tc.useBaseB {
				roots[1] = baseRoot
			}
			board := &wipTestBoard{cards: []dispatch.Card{
				{ID: "work-1", Title: "One", Description: "One.", Status: "open", Labels: []string{"fleet"}},
				{ID: "work-2", Title: "Two", Description: "Two.", Status: "open", Labels: []string{"fleet"}},
			}}
			var mu sync.Mutex
			scans := 0
			commits := 0
			both := make(chan struct{})
			tool := func(argv []string) ([]byte, error) {
				mu.Lock()
				out, err := board.run(argv)
				if err == nil && len(argv) > 1 && argv[1] == "update" {
					commits++
				}
				scan := slices.Contains(argv, "list") && slices.Contains(argv, "--status") && !slices.Contains(argv, "--assignee")
				if scan {
					scans++
					if scans == 2 {
						close(both)
					}
				}
				mu.Unlock()
				if scan {
					select {
					case <-both:
					case <-time.After(250 * time.Millisecond):
					}
				}
				return out, err
			}
			errs := make(chan error, 2)
			for i, seat := range []string{"alice", "bob"} {
				root := roots[i]
				args := []string{"assign", []string{"work-1", "work-2"}[i], "--tracker", "beads", "--root", root, "--me", "lead", "--to", seat}
				if tc.action == "next" {
					args = []string{"next", "--root", root, "--me", seat}
				}
				go func() {
					errs <- dispatchWithTools(args, tool, syncSharedPR)
				}()
			}
			e1, e2 := <-errs, <-errs
			succeeded, actionRequired := 0, 0
			for _, err := range []error{e1, e2} {
				if err == nil {
					succeeded++
				} else if GetExitCode(err) == ExitActionRequired {
					actionRequired++
				}
			}
			if succeeded != 1 || actionRequired != 1 || commits != 1 {
				t.Fatalf("%s: succeeded=%d actionRequired=%d commits=%d errs=(%v, %v) cards=%+v", tc.name, succeeded, actionRequired, commits, e1, e2, board.cards)
			}
			if _, err := os.Stat(filepath.Join(baseRoot, "extensions", "dispatch", "wip.lock")); err != nil {
				t.Fatalf("%s: expected shared base wip.lock: %v", tc.name, err)
			}
			for _, sess := range []string{s1, s2} {
				if _, err := os.Stat(filepath.Join(sess, "extensions", "dispatch", "wip.lock")); !os.IsNotExist(err) {
					t.Fatalf("%s: unexpected session-local wip.lock in %s: %v", tc.name, sess, err)
				}
			}
		})
	}

	t.Run("disabled wip_limit creates no base wip.lock", func(t *testing.T) {
		clearSendMailboxTestEnv(t)
		parent := t.TempDir()
		t.Chdir(parent)
		baseRoot := filepath.Join(parent, ".agent-mail")
		s1 := sessionRoot(t, parent, "session1", "lead", "alice")
		configureSendTestRoot(t, baseRoot, "lead", "alice")
		if err := os.WriteFile(filepath.Join(parent, ".amqrc"), []byte(`{"root":".agent-mail","dispatch":{"lead":"lead"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		board := &wipTestBoard{cards: []dispatch.Card{
			{ID: "work-1", Title: "One", Description: "One.", Status: "open", Labels: []string{"fleet"}},
		}}
		dispatchResult(t, s1, board.run, "assign", "work-1", "--me", "lead", "--to", "alice", "--tracker", "beads")
		if _, err := os.Stat(filepath.Join(baseRoot, "extensions", "dispatch", "wip.lock")); !os.IsNotExist(err) {
			t.Fatalf("disabled wip_limit created base wip.lock: %v", err)
		}
	})
}
