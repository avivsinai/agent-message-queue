package dispatch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// wipFixture is one session queue with an in-memory Beads.
type wipFixture struct {
	fs    *fsq.DeliveryRoot
	root  thread.ScanRoot
	cards []Card
	sent  []Message
	wip   *WIP
}

func newWIPFixture(t *testing.T, profile string, cards ...Card) *wipFixture {
	t.Helper()
	dir := t.TempDir()
	if err := fsq.EnsureRootDirs(dir); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"builder", "lead"} {
		if err := fsq.EnsureAgentDirs(dir, agent); err != nil {
			t.Fatal(err)
		}
	}
	identity, err := fsq.SnapshotDeliveryRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := fsq.OpenDeliveryRoot(dir, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fs.Close() })
	f := &wipFixture{fs: fs, root: thread.ScanRoot{Session: "s1", Root: dir}, cards: cards}
	if profile != "" {
		p, err := boardcontract.ParseWIPProfile(json.RawMessage(`"` + profile + `"`))
		if err != nil {
			t.Fatal(err)
		}
		merged := 7
		f.wip = &WIP{Profile: *p, Facts: boardcontract.WIPFacts{
			Seats: []boardcontract.WIPSeat{{Session: "s1", Handle: "builder"}}, LiveBuilders: 2, Merged: &merged,
		}}
	}
	return f
}

func (f *wipFixture) run(argv []string) ([]byte, error) {
	arg := func(name string) string {
		if i := slices.Index(argv, name); i >= 0 {
			return argv[i+1]
		}
		return ""
	}
	pick := func(keep func(Card) bool) ([]byte, error) {
		rows := []Card{}
		for _, c := range f.cards {
			if keep(c) {
				rows = append(rows, c)
			}
		}
		return json.Marshal(rows)
	}
	switch {
	case slices.Contains(argv, "where"):
		return []byte(`{}`), nil
	case slices.Contains(argv, "ready"):
		return pick(func(c Card) bool { return c.Status == "open" && c.Assignee == "" })
	case slices.Contains(argv, "list") && arg("--id") != "":
		return pick(func(c Card) bool { return slices.Contains(strings.Split(arg("--id"), ","), c.ID) })
	case slices.Contains(argv, "list"):
		return pick(func(c Card) bool { return c.Status == "in_progress" && c.Assignee == arg("--assignee") })
	case slices.Contains(argv, "update"):
		for i := range f.cards {
			if f.cards[i].ID == argv[2] {
				f.cards[i].Status, f.cards[i].Assignee = "in_progress", arg("--assignee")+arg("--actor")
				return json.Marshal(f.cards[i : i+1])
			}
		}
	}
	return nil, fmt.Errorf("unexpected command %v", argv)
}

func (f *wipFixture) send(_ string, m Message) (string, error) {
	f.sent = append(f.sent, m)
	return fmt.Sprintf("sent-%d", len(f.sent)), nil
}

func (f *wipFixture) next() (Result, error) {
	return Next(Request{Action: "next", Actor: "builder", To: "builder", PullLead: "lead", Root: f.root, WIP: f.wip}, f.fs, Beads{Run: f.run, Required: true}, f.send)
}

func (f *wipFixture) assign(item, force string) (Result, error) {
	return Run(Request{Action: "assign", Item: item, Actor: "lead", To: "builder", Body: "Build it.", Root: f.root, WIP: f.wip, ForceWIP: force}, f.fs, Services{Tracker: Beads{Run: f.run}, Send: f.send})
}

// request puts one open request for the builder in the queue.
func (f *wipFixture) request(t *testing.T, id, kind, item string) {
	t.Helper()
	msg := format.Message{Header: format.Header{Schema: 1, ID: id, From: "lead", To: []string{"builder"}, Thread: format.DispatchThreadID(item),
		Created: time.Now().UTC().Format(time.RFC3339Nano), Kind: kind, Context: map[string]any{format.TaskRefKey: item}}, Body: "Do it."}
	raw, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(f.root.Root, "builder"), id+".md"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func openCard(id string) Card {
	return Card{ID: id, Title: id, Status: "open", Labels: []string{"fleet"}}
}
func heldCard(id string) Card {
	return Card{ID: id, Title: id, Status: "in_progress", Assignee: "builder"}
}

func wantRefusal(t *testing.T, err error, want ...string) {
	t.Helper()
	if exitcode.GetExitCode(err) != exitcode.ExitActionRequired {
		t.Fatalf("error = %v, want action required", err)
	}
	for _, text := range want {
		if !strings.Contains(err.Error(), text) {
			t.Fatalf("refusal lacks %q:\n%v", text, err)
		}
	}
}

func TestWIPNextFollowsTheSeatLimit(t *testing.T) {
	for _, row := range []struct {
		profile string
		held    int
		refusal string
	}{
		{"", 0, ""},
		{"", 1, "builder already holds demo-h0"},
		{"steady", 0, ""},
		{"steady", 1, "HOLD builder 1 >= 1 per worker * 1 worker = 1 [demo-h0]"},
		{"aggressive", 1, ""},
		{"aggressive", 2, "HOLD builder 2 >= 2 per worker * 1 worker = 2 [demo-h0, demo-h1]"},
		{"max", 2, ""},
		{"max", 3, "HOLD builder 3 >= 3 per worker * 1 worker = 3 [demo-h0, demo-h1, demo-h2]"},
	} {
		f := newWIPFixture(t, row.profile, openCard("demo-new"))
		for i := range row.held {
			id := fmt.Sprintf("demo-h%d", i)
			f.cards = append(f.cards, heldCard(id))
			if row.profile != "" {
				// The open request for a held task is not other owed work.
				f.request(t, id, format.KindTodo, id)
			}
		}
		result, err := f.next()
		if row.refusal == "" {
			if err != nil || result.Item != "demo-new" {
				t.Errorf("%+v: result %+v, err %v", row, result, err)
			}
			continue
		}
		wantRefusal(t, err, row.refusal)
		if row.profile != "" {
			wantRefusal(t, err, "lead can override with amq dispatch assign demo-new --me lead --to builder --force-wip '<reason>'")
		}
	}
}

// PR #3150 finding 6: published and local tasks were merged by their count.
func TestWIPReconcilesBoardFactsWithBeadsByID(t *testing.T) {
	closed := Card{ID: "demo-done", Status: "closed", Assignee: "builder"}

	t.Run("a task closed since the sync does not count", func(t *testing.T) {
		f := newWIPFixture(t, "steady", openCard("demo-new"), closed)
		f.wip.Facts.Stale = []string{"demo-done"}
		if _, err := f.next(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a task in review does not use a seat slot", func(t *testing.T) {
		f := newWIPFixture(t, "steady", openCard("demo-new"), openCard("demo-more"), heldCard("demo-review"))
		f.wip.Facts.Reviews = []boardcontract.WIPReview{{PR: "acme/demo#1", Task: "demo-review"}}
		f.request(t, "review-todo", format.KindTodo, "demo-review")
		if _, err := f.assign("demo-more", ""); err != nil {
			t.Fatal(err)
		}
		// The task claimed since the sync is in Beads only, and it counts.
		_, err := f.next()
		wantRefusal(t, err, "HOLD builder 1 >= 1 per worker * 1 worker = 1 [demo-more]")
	})
	t.Run("a seat that the facts do not name keeps one task", func(t *testing.T) {
		f := newWIPFixture(t, "max", openCard("demo-new"), heldCard("demo-held"))
		f.wip.Facts.Seats = nil
		_, err := f.next()
		wantRefusal(t, err, "builder already holds demo-held")
	})
	t.Run("a review closed since the sync leaves the queue", func(t *testing.T) {
		f := newWIPFixture(t, "steady", openCard("demo-new"), closed)
		f.wip.Facts.Reviews = []boardcontract.WIPReview{{PR: "acme/demo#1", Task: "demo-done"}, {PR: "acme/demo#2"}}
		if _, err := f.next(); err != nil {
			t.Fatal(err)
		}
	})
}

// PR #3150 finding 8: a handle in another session blocked this seat.
func TestWIPCountsOnlyTheTasksOfThisSession(t *testing.T) {
	f := newWIPFixture(t, "steady", openCard("demo-new"), heldCard("demo-other"))
	f.wip.Facts.Seats = append(f.wip.Facts.Seats, boardcontract.WIPSeat{Session: "s2", Handle: "builder"})
	if _, err := f.next(); err != nil {
		t.Fatalf("a task of builder in s2 held builder in s1: %v", err)
	}
	f = newWIPFixture(t, "steady", openCard("demo-new"), heldCard("demo-other"), heldCard("demo-mine"))
	f.wip.Facts.Seats = append(f.wip.Facts.Seats, boardcontract.WIPSeat{Session: "s2", Handle: "builder"})
	f.request(t, "mine", format.KindTodo, "demo-mine")
	_, err := f.next()
	wantRefusal(t, err, "HOLD builder 1 >= 1 per worker * 1 worker = 1 [demo-mine]")
}

func TestWIPReviewQueueHoldsNewStartsOnly(t *testing.T) {
	const hold = "HOLD review 2 >= max(2 live, ceil(7 merged * 0.5 / 7)) = 2 [acme/demo#2, demo-bounced (acme/demo#1)]"
	f := newWIPFixture(t, "steady", openCard("demo-new"), openCard("demo-bounced"))
	f.wip.Facts.Reviews = []boardcontract.WIPReview{{PR: "acme/demo#1", Task: "demo-bounced"}, {PR: "acme/demo#2"}}

	_, err := f.next()
	wantRefusal(t, err, hold)
	_, err = f.assign("demo-new", "")
	wantRefusal(t, err, hold, "add --force-wip '<reason>' to assign demo-new anyway")
	if len(f.sent) != 0 || f.cards[0].Assignee != "" {
		t.Fatalf("a held start changed state: sent %+v, card %+v", f.sent, f.cards[0])
	}

	// A pull request sent back to its author drains the queue.
	if _, err := f.assign("demo-bounced", ""); err != nil {
		t.Fatalf("held drain work: %v", err)
	}
	if _, err := f.assign("demo-new", "release blocker"); err != nil {
		t.Fatal(err)
	}
	if reason := f.sent[len(f.sent)-1].Context[boardcontract.DispatchForceWIP]; reason != "release blocker" {
		t.Fatalf("recorded reason = %v", reason)
	}

	f.wip.Facts.Reviews = f.wip.Facts.Reviews[1:]
	f.cards = []Card{openCard("demo-next")}
	if _, err := f.assign("demo-next", ""); err != nil {
		t.Fatalf("one pull request in review held the board: %v", err)
	}
}

func TestWIPNextNamesAnOwedReviewFirst(t *testing.T) {
	f := newWIPFixture(t, "steady", openCard("demo-new"), heldCard("demo-held"))
	f.request(t, "held-todo", format.KindTodo, "demo-held")
	f.request(t, "owed-review", format.KindReviewRequest, "demo-other")
	_, err := f.next()
	wantRefusal(t, err, "builder owes work", "owed-review")
	if strings.Contains(err.Error(), "held-todo") || strings.Contains(err.Error(), "HOLD") {
		t.Fatalf("the refusal hides the owed review: %v", err)
	}
}
