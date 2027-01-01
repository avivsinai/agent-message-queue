package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
)

func TestDispatchNextFollowsPublishedBuild(t *testing.T) {
	root := pullTestQueue(t)
	setDispatchNextFollowMode(t, root)
	cards := pullTestCards{
		{ID: "work-123", Title: "First", Status: "open", Labels: []string{"fleet"}},
		{ID: "work-456", Title: "Second", Status: "open", Labels: []string{"fleet"}},
	}
	now := time.Now()
	seatID := plan.SeatID("host", "", "seat")
	world := plan.World{Host: "host", Now: now, Generation: 1,
		Seats: []plan.Seat{{Host: "host", Handle: "seat", Workers: 1}},
		Items: []plan.Item{{ID: "work-123", Stage: plan.Ready}, {ID: "work-456", Stage: plan.Ready}},
	}
	storeDispatchNextPlan(t, root, world, []plan.Move{{Seat: seatID, Verb: plan.Build, Item: "work-456", Because: plan.Reason{Text: "the published move selects the second item"}}})
	stdout, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"next", "--root", root, "--me", "seat"}, cards.run, syncSharedPR)
	})
	if err != nil {
		t.Fatal(err)
	}
	if cards[0].Assignee != "" || cards[1].Assignee != "seat" {
		t.Fatalf("follow claimed the wrong item: %+v", cards)
	}
	planAt := strings.Index(stdout, "Plan: build work-456: the published move selects the second item")
	assignedAt := strings.Index(stdout, "work-456: assigned to seat")
	if planAt < 0 || assignedAt <= planAt || !strings.Contains(stdout, "no login usage limit was counted") {
		t.Fatalf("follow output does not explain the move and unknown budget before the item: %q", stdout)
	}
}

func TestDispatchNextFollowFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, string, time.Time)
		want  string
	}{
		{name: "missing", setup: func(*testing.T, string, time.Time) {}, want: "no stored plan"},
		{name: "stale", setup: func(t *testing.T, root string, now time.Time) {
			world := plan.World{Host: "host", Now: now.Add(-2 * time.Hour), Generation: 1}
			storeDispatchNextPlan(t, root, world, nil)
		}, want: "using ordinary dispatch order"},
		{name: "no move", setup: func(t *testing.T, root string, now time.Time) {
			storeDispatchNextPlan(t, root, plan.World{Host: "host", Now: now, Generation: 1}, nil)
		}, want: "no move for this seat"},
		{name: "unreadable", setup: func(t *testing.T, root string, now time.Time) {
			if err := os.MkdirAll(filepath.Join(root, "extensions", "plan"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "extensions", "plan", "plan.json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, want: "unreadable"},
		{name: "other project", setup: func(t *testing.T, root string, now time.Time) {
			other := pullTestQueue(t)
			storeDispatchNextPlan(t, other, plan.World{Host: "host", Now: now, Generation: 1}, nil)
			data, err := os.ReadFile(filepath.Join(other, "extensions", "plan", "plan.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(root, "extensions", "plan"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "extensions", "plan", "plan.json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}, want: "belongs to another project"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := pullTestQueue(t)
			setDispatchNextFollowMode(t, root)
			tc.setup(t, root, time.Now())
			cards := pullTestCards{{ID: "work-123", Title: "Ordinary", Status: "open", Labels: []string{"fleet"}}}
			stdout, _, err := captureEnvOutput(t, func() error {
				return dispatchWithTools([]string{"next", "--root", root, "--me", "seat"}, cards.run, syncSharedPR)
			})
			if err != nil {
				t.Fatal(err)
			}
			if cards[0].Assignee != "seat" || !strings.Contains(stdout, "Plan fallback: ") || !strings.Contains(stdout, tc.want) || !strings.Contains(stdout, "no login usage limit was counted") {
				t.Fatalf("fallback stdout %q, cards %+v", stdout, cards)
			}
		})
	}
}

func TestDispatchNextFollowWaitExitsActionRequired(t *testing.T) {
	root := pullTestQueue(t)
	setDispatchNextFollowMode(t, root)
	now := time.Now()
	seatID := plan.SeatID("host", "", "seat")
	world := plan.World{Host: "host", Now: now, Generation: 1, Seats: []plan.Seat{{Host: "host", Handle: "seat", Workers: 1}}}
	storeDispatchNextPlan(t, root, world, []plan.Move{{Seat: seatID, Verb: plan.Inspect, Item: "work-123", Because: plan.Reason{Text: "a verdict is owed", WaitFor: "the second review"}}})
	cards := pullTestCards{{ID: "work-456", Title: "Do not claim", Status: "open", Labels: []string{"fleet"}}}
	stdout, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"next", "--root", root, "--me", "seat"}, cards.run, syncSharedPR)
	})
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "a verdict is owed") || !strings.Contains(err.Error(), "the second review") {
		t.Fatalf("wait error = %v, stdout %q", err, stdout)
	}
	if cards[0].Assignee != "" || !strings.Contains(stdout, "Plan: review work-123") {
		t.Fatalf("wait claimed work or hid its move: cards %+v, stdout %q", cards, stdout)
	}
}

func TestDispatchNextFollowLostPlanClaimUsesOrdinaryOrder(t *testing.T) {
	root := pullTestQueue(t)
	setDispatchNextFollowMode(t, root)
	cards := pullTestCards{
		{ID: "work-123", Title: "Planned", Status: "open", Labels: []string{"fleet"}},
		{ID: "work-456", Title: "Fallback", Status: "open", Labels: []string{"fleet"}},
	}
	now := time.Now()
	seatID := plan.SeatID("host", "", "seat")
	world := plan.World{Host: "host", Now: now, Generation: 1, Seats: []plan.Seat{{Host: "host", Handle: "seat", Workers: 1}}}
	storeDispatchNextPlan(t, root, world, []plan.Move{{Seat: seatID, Verb: plan.Build, Item: "work-123"}})
	run := func(argv []string) ([]byte, error) {
		if slices.Contains(argv, "--claim") && argv[2] == "work-123" {
			cards[0].Assignee, cards[0].Status = "other", "in_progress"
			return nil, &exec.ExitError{Stderr: []byte(`{"failed":[{"id":"work-123","error":"issue already claimed by other"}]}`)}
		}
		return cards.run(argv)
	}
	result := dispatchResult(t, root, run, "next", "--me", "seat")
	if result.Item != "work-456" || cards[0].Assignee != "other" || cards[1].Assignee != "seat" || !strings.Contains(result.PlanFallback, "work-123") {
		t.Fatalf("fallback result %+v, cards %+v", result, cards)
	}
}

func TestDispatchNextFollowResumeKeepsPendingItem(t *testing.T) {
	root := pullTestQueue(t)
	setDispatchNextFollowMode(t, root)
	now := time.Now()
	world := plan.World{Host: "host", Now: now, Generation: 1}
	storeDispatchNextPlan(t, root, world, []plan.Move{{Verb: plan.Build, Seat: plan.SeatID("host", "", "seat"), Item: "work-new"}})
	pendingPath := filepath.Join(root, "extensions", "dispatch", "pull", "seat.json")
	if err := os.MkdirAll(filepath.Dir(pendingPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pendingPath, []byte(`{"item":"work-old","lead":"lead"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cards := pullTestCards{
		{ID: "work-old", Title: "Pending", Status: "in_progress", Assignee: "seat", Labels: []string{"fleet"}},
		{ID: "work-new", Title: "New plan", Status: "open", Labels: []string{"fleet"}},
	}
	stdout, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"next", "--root", root, "--me", "seat"}, cards.run, syncSharedPR)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "work-old: assigned to seat") || !strings.Contains(stdout, "pending pull of work-old resumed") || strings.Contains(stdout, "Plan: build work-new") || cards[1].Assignee != "" {
		t.Fatalf("resume stdout %q, cards %+v", stdout, cards)
	}
	if _, err := os.Stat(pendingPath); !os.IsNotExist(err) {
		t.Fatalf("pending pull remains after resume: %v", err)
	}
}

func TestDispatchNextSerializesSameLoginBudget(t *testing.T) {
	root := pullTestQueue(t)
	now := time.Now()
	used := 0.8
	world := plan.World{Host: "host", Now: now, Generation: 1,
		Seats: []plan.Seat{
			{Host: "host", Handle: "seat", Workers: 1, Account: "login@example.com"},
			{Host: "host", Handle: "other", Workers: 1, Account: "login@example.com"},
		},
		Accounts: []plan.Account{{ID: "login@example.com", Windows: []plan.Window{{Name: "5h", Period: 5 * time.Hour, Used: &used, ReadAt: now, Reset: now.Add(time.Hour)}}}},
		Items:    []plan.Item{{ID: "work-123", Stage: plan.Ready}, {ID: "work-456", Stage: plan.Ready}},
	}
	for range 5 {
		world.History = append(world.History, plan.HistoryRow{Account: "login@example.com", Kind: plan.Build, StartedAt: now.Add(-time.Hour)})
	}
	moves := []plan.Move{
		{Seat: plan.SeatID("host", "", "seat"), Verb: plan.Build, Item: "work-123"},
		{Seat: plan.SeatID("host", "", "other"), Verb: plan.Build, Item: "work-456"},
	}
	storeDispatchNextPlan(t, root, world, moves)
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	delivery, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = delivery.Close() }()
	cards := &lockedDispatchNextCards{cards: pullTestCards{
		{ID: "work-123", Title: "First", Status: "open", Labels: []string{"fleet"}},
		{ID: "work-456", Title: "Second", Status: "open", Labels: []string{"fleet"}},
	}}
	beads := dispatch.Beads{Run: cards.run, Required: true}
	var messageID atomic.Uint64
	send := func(string, dispatch.Message) (string, error) {
		return fmt.Sprintf("message-%d", messageID.Add(1)), nil
	}
	type outcome struct {
		actor string
		err   error
	}
	start := make(chan struct{})
	results := make(chan outcome, 2)
	for _, actor := range []string{"seat", "other"} {
		go func() {
			<-start
			r := dispatch.Request{Action: "next", Actor: actor, To: actor, PullLead: "lead", Root: threadOpenScanRoot(root), BaseRoot: root,
				Follow: followForNext(root, "", actor, now, 30*time.Minute)}
			_, err := dispatch.Next(r, delivery, beads, send)
			results <- outcome{actor: actor, err: err}
		}()
	}
	close(start)
	claimed, refused := 0, 0
	for range 2 {
		got := <-results
		switch {
		case got.err == nil:
			claimed++
		case GetExitCode(got.err) == ExitActionRequired && strings.Contains(got.err.Error(), "login budget") && strings.Contains(got.err.Error(), "account"):
			refused++
		default:
			t.Errorf("unexpected dispatch outcome for %s: %v", got.actor, got.err)
		}
		if _, err := os.Stat(filepath.Join(root, "extensions", "dispatch", "pull", got.actor+".json")); !os.IsNotExist(err) {
			t.Errorf("pending pull remains for %s: %v", got.actor, err)
		}
	}
	cards.mu.Lock()
	defer cards.mu.Unlock()
	trackerClaims := 0
	for _, card := range cards.cards {
		if card.Assignee != "" {
			trackerClaims++
		}
	}
	if claimed != 1 || refused != 1 || trackerClaims != 1 {
		t.Fatalf("claimed=%d refused=%d trackerClaims=%d; cards %+v", claimed, refused, trackerClaims, cards.cards)
	}
}

type lockedDispatchNextCards struct {
	mu    sync.Mutex
	cards pullTestCards
}

func (c *lockedDispatchNextCards) run(argv []string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cards.run(argv)
}

func setDispatchNextFollowMode(t *testing.T, root string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead","plan":"follow"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func storeDispatchNextPlan(t *testing.T, root string, world plan.World, moves []plan.Move) {
	t.Helper()
	project, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	world.Project = project
	computed := plan.Compute(world)
	computed.Moves = moves
	if err := planstore.Write(root, world, computed); err != nil {
		t.Fatal(err)
	}
}
