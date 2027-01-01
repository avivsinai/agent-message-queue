package plan

import (
	"encoding/json"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

func pointer[T any](v T) *T { return &v }

func testSeat(handle string) Seat {
	return Seat{Host: "h", Session: handle, Handle: handle, Workers: 1}
}

func testWorld(items []Item, seats ...Seat) World {
	return World{Host: "h", Now: testNow, Items: items, Seats: seats,
		History: []HistoryRow{{Kind: Build, Size: Medium, Hours: 1.45}}}
}

func ready(id string, priority Priority, size Size, age time.Duration) Item {
	return Item{ID: id, Stage: Ready, Priority: priority, Class: size, Since: testNow.Add(-age), Reviews: 1}
}

func actionMoves(p Plan, verb Verb) []Move {
	var out []Move
	for _, m := range p.Moves {
		if m.Verb != Wait && (verb == "" || m.Verb == verb) {
			out = append(out, m)
		}
	}
	return out
}

func exampleHistory() []HistoryRow {
	var rows []HistoryRow
	for i := 0; i < 20; i++ {
		for z, size := range []Size{Small, Medium, Large} {
			rows = append(rows,
				HistoryRow{Kind: Build, Size: size, Hours: [...]float64{.5, 1, 3}[z]},
				HistoryRow{Kind: Repair, Size: size, Hours: [...]float64{.25, .5, 1}[z]},
				HistoryRow{Kind: Release, Size: size, Hours: .25})
			passed := i%10 < 5
			rows = append(rows, HistoryRow{Kind: Inspect, Size: size, Hours: [...]float64{.25, .25, .5}[z], Round: 1 + i/10, Pass: &passed})
		}
	}
	return rows
}

func TestWorkedExampleDraft6(t *testing.T) {
	// after = (repair+review)/max(later pass rate,.05).
	// T1: 1+.25+.5*(.75/.5)+.25=2.25; 4/2.25=1.778.
	// T2: 3+.5+.5*(1.5/.5)+.25=5.25; 4/5.25=.762.
	// T3,T4: .5+.25+.5*(.5/.5)+.25=1.50; 2/1.5=1.333 (T3 wins the ID tie).
	// T5 has T1's remaining 2.25; 1/2.25=.444. Three builders start T1,T3,T4.
	lead, release, busy := testSeat("lead"), testSeat("ship"), testSeat("worker")
	lead.Role, release.Role = "lead", "release"
	w := testWorld([]Item{
		ready("T1", P1, Medium, 0), ready("T2", P1, Large, 0),
		ready("T3", P2, Small, 0), ready("T4", P2, Small, 0),
		ready("T5", P3, Medium, 0),
		{ID: "T6", Stage: Building, Holder: busy.id(), Working: []string{busy.id()}, Class: Medium,
			Since: testNow.Add(-2 * time.Hour), LastEvent: "work updated", LastEventAt: testNow.Add(-time.Hour)},
	}, testSeat("g"), testSeat("k1"), testSeat("k2"), busy, lead, release)
	w.Releases = []ReleaseState{{Repo: "org/app", Count: 3, Oldest: testNow.Add(-52 * time.Minute), Running: pointer(false)}}
	w.History = exampleHistory()
	// The board's short review samples put ordinary waits over the learned limit.
	if after, known := readEstimates(w.History).review[sizeOf(Small)].slowAfter(); !known || after != time.Hour {
		t.Errorf("short review threshold = %s (known %t), want one hour", after, known)
	}
	p := Compute(w)
	if got := actionMoves(p, Release); len(got) != 1 || got[0].Seat != release.id() || got[0].Item != "org/app" ||
		!strings.Contains(got[0].Because.String(), "3 merged changes") || !strings.Contains(got[0].Because.String(), "52 min") {
		t.Fatalf("release = %+v", got)
	}
	if got := actionMoves(p, Unstick); len(got) != 1 || got[0].Seat != lead.id() || got[0].Item != "T6" ||
		got[0].Because.Numbers["threshold_hours"] != 1 || !strings.Contains(got[0].Because.String(), "worker") ||
		!strings.Contains(got[0].Because.String(), "work updated at 2026-12-31T11:00:00Z") {
		t.Fatalf("unstick = %+v", got)
	}
	moves := actionMoves(p, Build)
	if len(moves) != 3 {
		t.Fatalf("got %d build moves: %#v", len(moves), p.Moves)
	}
	want := []struct{ item, seat string }{{"T1", "h/g/g"}, {"T3", "h/k1/k1"}, {"T4", "h/k2/k2"}}
	for i := range want {
		if moves[i].Item != want[i].item || moves[i].Seat != want[i].seat {
			t.Errorf("move %d = %s at %s, want %s at %s", i, moves[i].Item, moves[i].Seat, want[i].item, want[i].seat)
		}
	}
	if got := moves[0].Because.Numbers["remaining_hours"]; got != 2.25 {
		t.Errorf("T1 remaining = %v, want 2.25", got)
	}
}

func TestTwoReviewsUseTwoNonAuthors(t *testing.T) {
	items := []Item{
		{ID: "active", Stage: Building, Holder: "h/a/a", Working: []string{"h/a/a"}, Class: Medium, Since: testNow},
		{ID: "risk", Stage: Review, Holder: "h/a/a", Authors: []string{"h/a/a"}, Reviews: 2, Class: Medium, Since: testNow.Add(-time.Hour)},
	}
	p := Compute(testWorld(items, testSeat("a"), testSeat("b"), testSeat("c")))
	moves := actionMoves(p, Inspect)
	if len(moves) != 2 || moves[0].Seat == moves[1].Seat || moves[0].Seat == "h/a/a" || moves[1].Seat == "h/a/a" {
		t.Fatalf("two-review assignment = %#v", moves)
	}
	if got := p.Stages[1].Available; got != 2 {
		t.Fatalf("review availability was recomputed after assignment: got %d, want 2", got)
	}
}

func TestFreeWeakSeatReviewsWithoutStrictWait(t *testing.T) {
	items := []Item{
		{ID: "running", Stage: Building, Holder: "h/strong/strong", Working: []string{"h/strong/strong"}, Class: Medium, Since: testNow},
		{ID: "young-review", Stage: Review, Holder: "h/author/author", Authors: []string{"h/author/author"}, Class: Large, Since: testNow.Add(-time.Minute)},
	}
	p := Compute(testWorld(items, testSeat("strong"), testSeat("weak"), testSeat("author")))
	moves := actionMoves(p, Inspect)
	if len(moves) != 1 || moves[0].Seat != "h/weak/weak" {
		t.Fatalf("review waited for a strict seat or 15 minutes: %#v", p.Moves)
	}
}

func TestOneSeatAndTieHaveDeterministicOutcome(t *testing.T) {
	alone := Compute(testWorld([]Item{ready("a", P2, Small, 0), ready("b", P2, Small, 0)}, testSeat("a")))
	if len(actionMoves(alone, Build)) != 1 {
		t.Fatalf("one-seat project could not build without an internal reviewer: %#v", alone.Moves)
	}
	active := Item{ID: "running", Stage: Building, Holder: "h/reviewer/reviewer", Working: []string{"h/reviewer/reviewer"}, Class: Medium, Since: testNow}
	p := Compute(testWorld([]Item{active, ready("a", P2, Small, 0), ready("b", P2, Small, 0)}, testSeat("builder"), testSeat("reviewer")))
	moves := actionMoves(p, Build)
	if len(moves) != 1 || moves[0].Item != "a" || moves[0].Seat != "h/builder/builder" {
		t.Fatalf("equal-job tie was not resolved by ID: %#v", moves)
	}
}

func TestLastReviewerDoesNotBecomeSecondAuthor(t *testing.T) {
	items := []Item{
		{ID: "running", Stage: Building, Holder: "h/a/a", Working: []string{"h/a/a"}, Class: Medium, Since: testNow},
		{ID: "next", Stage: Ready, Authors: []string{"h/a/a"}, Class: Medium, Since: testNow},
	}
	p := Compute(testWorld(items, testSeat("a"), testSeat("b")))
	if len(actionMoves(p, Build)) != 0 || len(p.Moves) != 1 || p.Moves[0].Because.Code != ReasonHardRule {
		t.Fatalf("the last reviewer became a second author: %#v", p.Moves)
	}
}

func TestParkedBuildingHoldsNoWorker(t *testing.T) {
	items := []Item{
		{ID: "parked", Stage: Building, Holder: "h/a/a", Working: []string{"h/a/a"}, Parked: true, Class: Medium, Since: testNow},
		ready("next", P2, Small, 0),
	}
	p := Compute(testWorld(items, testSeat("a"), testSeat("b")))
	moves := actionMoves(p, Build)
	if len(moves) != 1 || moves[0].Seat != "h/a/a" || moves[0].Item != "next" {
		t.Fatalf("parked item held a worker or admission slot: %#v", p.Moves)
	}
}

func TestStrictReviewerPreferenceDoesNotWait(t *testing.T) {
	items := []Item{
		{ID: "running", Stage: Building, Holder: "h/author/author", Working: []string{"h/author/author"}, Class: Medium, Since: testNow},
		{ID: "review", Stage: Review, Holder: "h/author/author", Authors: []string{"h/author/author"}, Class: Medium, Since: testNow.Add(-time.Minute)},
	}
	w := testWorld(items, testSeat("author"), testSeat("strict"), testSeat("other"))
	w.History = nil
	for i := 0; i < 5; i++ {
		w.History = append(w.History,
			HistoryRow{Kind: Inspect, Reviewer: "h/strict/strict", Size: Medium, Hours: .1, Pass: pointer(i == 0)},
			HistoryRow{Kind: Inspect, Reviewer: "h/other/other", Size: Medium, Hours: .1, Pass: pointer(i < 4)})
	}
	p := Compute(w)
	moves := actionMoves(p, Inspect)
	if len(moves) != 1 || moves[0].Seat != "h/strict/strict" || moves[0].Because.Numbers["reviewer_rejection_rate"] != .8 {
		t.Fatalf("stricter free reviewer did not go first: %#v", moves)
	}
	w.Items = append(w.Items, Item{ID: "strict-busy", Stage: Building, Holder: "h/strict/strict", Working: []string{"h/strict/strict"}, Class: Medium, Since: testNow})
	p = Compute(w)
	moves = actionMoves(p, Inspect)
	if len(moves) != 1 || moves[0].Seat != "h/other/other" {
		t.Fatalf("review waited for the busy stricter seat: %#v", p.Moves)
	}
}

func TestPriorityOutranksRepairAdmission(t *testing.T) {
	items := []Item{
		{ID: "running", Stage: Building, Holder: "h/b/b", Working: []string{"h/b/b"}, Class: Medium, Since: testNow},
		{ID: "repair", Stage: Rework, Holder: "h/a/a", Authors: []string{"h/a/a"}, Priority: P4, Class: Small, Since: testNow.Add(-time.Hour)},
		ready("urgent", P0, Small, 0),
	}
	p := Compute(testWorld(items, testSeat("a"), testSeat("b")))
	moves := actionMoves(p, "")
	if len(moves) != 1 || moves[0].Item != "urgent" || moves[0].Verb != Build {
		t.Fatalf("P0 did not precede repair: %#v", moves)
	}
}

// Both defects were found in the review of this package: a seat that read or
// repaired counted as free, and two seats never built a two-review item.
func TestWorkingSeatsAndLastReviewer(t *testing.T) {
	a, b, c, d := "h/a/a", "h/b/b", "h/c/c", "h/d/d"
	busy := func(seat string) Item {
		return Item{ID: "busy-" + seat, Stage: Building, Holder: seat, Authors: []string{seat}, Working: []string{seat}}
	}
	for _, tc := range []struct {
		name  string
		seats []Seat
		items []Item
		want  []string
	}{
		{"a repairer and a reader keep their work, and nobody reads twice",
			[]Seat{testSeat("a"), testSeat("b"), testSeat("c"), testSeat("d")}, []Item{
				{ID: "repair", Stage: Rework, Holder: a, Authors: []string{a}, Working: []string{a}},
				{ID: "read", Stage: Review, Holder: a, Authors: []string{a}, Reviews: 3, Read: []string{b}, Working: []string{c}},
				{ID: "next", Stage: Ready}, {ID: "too-many", Stage: Ready},
			}, []string{"review read " + d, "build next " + b}},
		{"one seat builds", []Seat{testSeat("a")}, []Item{{ID: "next", Stage: Ready}}, []string{"build next " + a}},
		{"two seats build an item that needs two reviews", []Seat{testSeat("a"), testSeat("b")},
			[]Item{{ID: "next", Stage: Ready, Reviews: 2}}, []string{"build next " + a}},
		{"the only reviewer does not repair", []Seat{testSeat("a"), testSeat("b")},
			[]Item{busy(a), {ID: "repair", Stage: Rework, Holder: a, Authors: []string{a}}}, nil},
		{"no third author while the builder lives", []Seat{testSeat("a"), testSeat("b"), testSeat("c")},
			[]Item{busy(a), busy(b), {ID: "repair", Stage: Rework, Holder: b, Authors: []string{a, b}}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, move := range actionMoves(Compute(testWorld(tc.items, tc.seats...)), "") {
				got = append(got, string(move.Verb)+" "+move.Item+" "+move.Seat)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("moves = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRequestedReviewersAndOfflineFallback(t *testing.T) {
	review := Item{ID: "review", Stage: Review, Authors: []string{"h/author/author"}, Asked: []string{"h/strict/strict"}, Reviews: 1, Class: Small, Since: testNow.Add(-time.Hour)}
	seats := []Seat{testSeat("author"), testSeat("strict"), testSeat("other")}
	p := Compute(testWorld([]Item{review}, seats...))
	moves := actionMoves(p, Inspect)
	if len(moves) != 1 || moves[0].Seat != "h/strict/strict" || moves[0].Because.Text == "every requested reviewer is offline" {
		t.Fatalf("requested live reviewer did not go first: %#v", p.Moves)
	}

	busy := Item{ID: "busy", Stage: Building, Holder: "h/strict/strict", Working: []string{"h/strict/strict"}, Class: Small, Since: testNow}
	p = Compute(testWorld([]Item{review, busy}, seats...))
	moves = actionMoves(p, Inspect)
	if len(moves) != 0 {
		t.Fatalf("another seat replaced a live requested reviewer: %#v", p.Moves)
	}

	p = Compute(testWorld([]Item{review}, testSeat("author"), testSeat("other")))
	moves = actionMoves(p, Inspect)
	if len(moves) != 1 || moves[0].Seat != "h/other/other" || moves[0].Because.Text != "every requested reviewer is offline" {
		t.Fatalf("all requested reviewers offline did not disclose fallback: %#v", p.Moves)
	}

	review.Asked = []string{"h/strict/strict", "h/offline/offline"}
	review.Reviews = 2
	baseAuthors := slices.Clone(review.Authors)
	for _, tc := range []struct {
		name                   string
		read, working, authors []string
	}{
		{name: "verdict recorded", read: []string{"h/strict/strict"}},
		{name: "review in progress", working: []string{"h/strict/strict"}},
		{name: "requested seat is an author", authors: []string{"h/author/author", "h/strict/strict"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			review.Read, review.Working, review.Authors = tc.read, tc.working, baseAuthors
			if tc.authors != nil {
				review.Authors = tc.authors
			}
			p = Compute(testWorld([]Item{review}, seats...))
			moves = actionMoves(p, Inspect)
			if len(moves) != 1 || moves[0].Seat != "h/other/other" || moves[0].Because.Text != "every requested reviewer is offline or already accounted for" {
				t.Fatalf("an accounted-for live request blocked the offline fallback: %#v", p.Moves)
			}
		})
	}
}

func TestReworkWaitsForOutsideAuthor(t *testing.T) {
	outside := Item{ID: "outside", Stage: Rework, Holder: "h/away/author", ExternalAuthor: "octocat", Authors: []string{"h/away/author"}, Class: Small, Since: testNow}
	world := testWorld([]Item{outside}, testSeat("a"), testSeat("b"))
	if moves := actionMoves(Compute(world), Repair); len(moves) != 0 {
		t.Fatalf("an agent took an outside author's rework: %#v", moves)
	}
	moves := Explain(world, outside.ID)
	if len(moves) != 1 || !strings.Contains(moves[0].Because.String(), "octocat") {
		t.Fatalf("outside author wait = %#v", moves)
	}

	known := Item{ID: "known", Stage: Rework, Holder: "h/a/a", Authors: []string{"h/a/a"}, Class: Small, Since: testNow}
	if moves := actionMoves(Compute(testWorld([]Item{known}, testSeat("a"), testSeat("b"))), Repair); len(moves) != 1 || moves[0].Seat != "h/a/a" {
		t.Fatalf("eligible author did not repair: %#v", moves)
	}
}

func TestExplainNamesUnknownParticipantsAndMerge(t *testing.T) {
	for _, tc := range []struct {
		name string
		item Item
		want string
	}{
		{name: "builder", item: Item{ID: "builder", Stage: Building}, want: "its builder is not known"},
		{name: "merge", item: Item{ID: "merge", Stage: Merge}, want: "waits for its merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			moves := Explain(testWorld([]Item{tc.item}), tc.item.ID)
			if len(moves) != 1 || !strings.Contains(moves[0].Because.String(), tc.want) {
				t.Fatalf("explanation = %#v, want %q", moves, tc.want)
			}
		})
	}
}

func TestReadyAssigneeAndZeroSinceOrdering(t *testing.T) {
	assigned := ready("assigned", P2, Small, time.Hour)
	assigned.Assignee = "h/a/a"
	assigned.AssigneeName = "a"
	busy := Item{ID: "busy", Stage: Building, Holder: "h/a/a", Working: []string{"h/a/a"}, Class: Small, Since: testNow}
	p := Compute(testWorld([]Item{assigned, busy}, testSeat("a"), testSeat("b")))
	if moves := actionMoves(p, Build); len(moves) != 0 {
		t.Fatalf("another builder took the assigned ready item: %#v", moves)
	}
	p = Compute(testWorld([]Item{assigned}, testSeat("a"), testSeat("b")))
	if moves := actionMoves(p, Build); len(moves) != 1 || moves[0].Seat != "h/a/a" {
		t.Fatalf("eligible assignee did not take the item: %#v", p.Moves)
	}

	unknownAge := ready("a-unknown", P2, Small, 0)
	unknownAge.Since = time.Time{}
	older := ready("b-older", P2, Small, time.Hour)
	p = Compute(testWorld([]Item{unknownAge, older}, testSeat("a")))
	if moves := actionMoves(p, Build); len(moves) != 1 || moves[0].Item != older.ID {
		t.Fatalf("zero stage time affected age ordering: %#v", p.Moves)
	}
}

func TestConstraintOmitsStagesWithoutOpenItems(t *testing.T) {
	p := Compute(testWorld([]Item{ready("only", P2, Small, time.Hour)}, testSeat("a")))
	if strings.Contains(p.Constraint, "review") || strings.Contains(p.Constraint, "rework") {
		t.Fatalf("constraint names a stage with no open item: %q", p.Constraint)
	}
}

func fiveAccountStarts() []HistoryRow {
	rows := make([]HistoryRow, 5)
	for i := range rows {
		rows[i] = HistoryRow{Account: "acct", Kind: Build, Size: Medium, Hours: 1.45, StartedAt: testNow.Add(-time.Hour)}
	}
	return rows
}

func accountWindow(used float64) []Account {
	return []Account{{ID: "acct", Windows: []Window{{Name: "5h", Period: 5 * time.Hour,
		Used: pointer(used), ReadAt: testNow, Reset: testNow.Add(time.Hour)}}}}
}

func TestKnownBudgetStartsOneOfFour(t *testing.T) {
	w := testWorld([]Item{ready("a", P2, Medium, 0), ready("b", P2, Medium, 0), ready("c", P2, Medium, 0), ready("d", P2, Medium, 0)},
		testSeat("a"), testSeat("b"), testSeat("c"), testSeat("d"))
	w.History = fiveAccountStarts()
	for i := range w.Seats {
		w.Seats[i].Account = "acct"
	}
	w.Accounts = accountWindow(.8) // use per task .16: one active task fits, two do not
	p := Compute(w)
	if len(actionMoves(p, Build)) != 1 {
		t.Fatalf("budget allowed more than one start: %#v", p.Moves)
	}
	waits := 0
	for _, m := range p.Moves {
		if m.Verb == Wait && m.Because.Code == ReasonAccountBudget && m.Because.WaitFor == testNow.Add(time.Hour).Format(time.RFC3339) {
			waits++
		}
	}
	if waits != 3 {
		t.Fatalf("budget waits = %d, want 3: %#v", waits, p.Moves)
	}
}

func TestReviewDoesNotUseBudgetAndLoadDoesNotRefuse(t *testing.T) {
	items := []Item{
		{ID: "review", Stage: Review, Holder: "h/a/a", Authors: []string{"h/a/a"}, Class: Medium, Since: testNow},
		ready("next", P2, Medium, 0),
	}
	w := testWorld(items, testSeat("a"), testSeat("b"))
	w.History = fiveAccountStarts()
	w.Seats[0].Account, w.Seats[1].Account = "acct", "acct"
	w.Accounts = accountWindow(.8)
	cores := 1
	w.Machines = []Machine{{Host: "h", Load: pointer(100.0), Cores: &cores, ReadAt: testNow}}
	if len(actionMoves(Compute(w), Build)) != 1 {
		t.Fatalf("review consumed budget or informational load refused a build: %#v", Compute(w).Moves)
	}
}

func TestAccountBudgetRefusalDeduplicatesReviewHolder(t *testing.T) {
	// Regression from the awtt.8 exact-head review: a Review-stage tracker card
	// is the same held work, not another build against the login budget.
	items := []Item{
		{ID: "review", Stage: Review, Holder: "h/a/a", Authors: []string{"h/a/a"}, Class: Medium, Since: testNow},
		ready("next", P2, Medium, 0),
	}
	w := testWorld(items, testSeat("a"), testSeat("b"))
	w.History = fiveAccountStarts()
	w.Seats[0].Account, w.Seats[1].Account = "acct", "acct"
	w.Accounts = accountWindow(.8) // One active task fits; two do not.
	if reason, refused := AccountBudgetRefusal(w, "h/a/a", map[string]string{"review": "a"}); refused {
		t.Fatalf("Review-stage holder counted as another build: %+v", reason)
	}
}

func TestComputeDistinguishesReadyAndBlockedWork(t *testing.T) {
	items := []Item{
		ready("takeable", P2, Small, 0),
		{ID: "blocked", Stage: Ready, Blockers: []string{"unknown:blocked"}, Priority: P2, Class: Small, Since: testNow},
	}
	p := Compute(testWorld(items, testSeat("a")))
	if got := p.Stages[0].Takers(); !strings.Contains(got, "1 ready, 1 blocked") {
		t.Fatalf("build row hides blocked work: %q", got)
	}
	if !strings.Contains(p.Constraint, "1 ready, 1 blocked") {
		t.Fatalf("constraint hides blocked work: %q", p.Constraint)
	}
	data, err := json.Marshal(p.Stages[0])
	if err != nil {
		t.Fatal(err)
	}
	var stage map[string]any
	if err := json.Unmarshal(data, &stage); err != nil {
		t.Fatal(err)
	}
	if stage["ready"] != float64(1) || stage["blocked"] != float64(1) {
		t.Fatalf("stage JSON = %s, want one ready and one blocked", data)
	}
}

func TestComputeDisclosesMissingUsageAndMachineReadings(t *testing.T) {
	p := Compute(World{Host: "h", Now: testNow, Seats: []Seat{testSeat("a")}})
	fields := map[string]bool{}
	for _, unknown := range p.Unknown {
		fields[unknown.Field] = true
	}
	for _, field := range []string{"usage", "machine.h"} {
		if !fields[field] {
			t.Errorf("missing reading %q is silent: %#v", field, p.Unknown)
		}
	}
}

func TestStartingEstimatesAreDisclosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		samples int
		want    string
	}{
		{name: "four_review_times", samples: 4, want: "Review times are starting values: 4 of 5 measured reviews."},
		{name: "five_review_times", samples: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := testWorld([]Item{ready("task", P2, Small, 0)}, testSeat("a"))
			w.History = nil
			for _, kind := range []Verb{Build, Repair, Release} {
				for range 5 {
					w.History = append(w.History, HistoryRow{Kind: kind, Size: Small, Hours: 1})
				}
			}
			for range tc.samples {
				w.History = append(w.History, HistoryRow{Kind: Inspect, Size: Small, Hours: 1})
			}
			passed := true
			for _, round := range []int{1, 2} {
				for range 5 {
					w.History = append(w.History, HistoryRow{Kind: Inspect, Size: Small, HoursUnknown: true, Round: round, Pass: &passed})
				}
			}
			computed := Compute(w)
			lines := Present(w, computed, testNow, PresentOptions{}).Unknown
			if tc.want != "" && !slices.Contains(lines, tc.want) {
				t.Errorf("starting estimate is not disclosed: %q\nunknowns: %#v", lines, computed.Unknown)
			}
			if tc.want == "" && slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "starting values") }) {
				t.Errorf("measured estimate is called a starting value: %q", lines)
			}
			if tc.samples != 4 {
				return
			}
			// A two-review item uses a different, smaller sample. Item order must
			// not replace that count with the ordinary review sample count.
			for i := range w.History {
				if w.History[i].Kind == Inspect && !w.History[i].HoursUnknown {
					w.History[i].Reviews = 2
					break
				}
			}
			w.Items[0].ID = "z-ordinary"
			twoReviews := ready("two-reviews", P2, Small, 0)
			twoReviews.Reviews = 2
			w.Items = append(w.Items, twoReviews)
			for range 2 {
				lines = Present(w, Compute(w), testNow, PresentOptions{}).Unknown
				want := "Review times are starting values: 1 of 5 measured reviews."
				if !slices.Contains(lines, want) {
					t.Errorf("smaller two-review sample was overwritten: %q", lines)
				}
				slices.Reverse(w.Items)
			}
		})
	}

	for _, tc := range []struct {
		name     string
		verdicts int
		want     string
	}{
		{name: "four_later_verdicts", verdicts: 4, want: "Review pass rates are starting values: 4 of 5 measured reviews."},
		{name: "five_later_verdicts", verdicts: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := ready("repair", P2, Small, 0)
			item.Stage, item.Round, item.Holder = Rework, 2, "h/a/a"
			w := testWorld([]Item{item}, testSeat("a"))
			w.History = nil
			for _, kind := range []Verb{Repair, Release} {
				for range 5 {
					w.History = append(w.History, HistoryRow{Kind: kind, Size: Small, Hours: 1})
				}
			}
			passed := true
			for i := range 5 {
				row := HistoryRow{Kind: Inspect, Size: Small, Hours: 1, Round: 2}
				if i < tc.verdicts {
					row.Pass = &passed
				}
				w.History = append(w.History, row)
			}
			lines := Present(w, Compute(w), testNow, PresentOptions{}).Unknown
			if tc.want != "" && !slices.Contains(lines, tc.want) {
				t.Errorf("starting pass rate is not disclosed: %q", lines)
			}
			if tc.want == "" && slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "starting values") }) {
				t.Errorf("measured pass rate is called a starting value: %q", lines)
			}
		})
	}

	t.Run("pending_release", func(t *testing.T) {
		w := World{Host: "h", Now: testNow, Seats: []Seat{testSeat("a")}, Releases: []ReleaseState{{
			Repo: "org/app", Count: 1, Running: pointer(false), Oldest: testNow.Add(-time.Hour),
		}}}
		lines := Present(w, Compute(w), testNow, PresentOptions{}).Unknown
		want := "Release times are starting values: 0 of 5 measured releases."
		if !slices.Contains(lines, want) {
			t.Errorf("pending release estimate is not disclosed: %q", lines)
		}
	})
}

func TestUnknownsAndJSONAreExplicitAndDeterministic(t *testing.T) {
	old := testNow.Add(-6 * time.Hour)
	w := testWorld([]Item{ready("unknown", PriorityUnknown, SizeUnknown, 0)}, testSeat("a"), testSeat("b"))
	w.Seats[0].Account = "acct"
	w.Accounts = []Account{{ID: "acct", Windows: []Window{{Name: "5h", Period: 5 * time.Hour,
		Used: pointer(0.0), ReadAt: old, Reset: old.Add(time.Minute)}}}}
	p := Compute(w)
	if len(actionMoves(p, Build)) != 1 {
		t.Fatalf("unknown budget became a zero limit: %#v", p.Moves)
	}
	fields := map[string]bool{}
	for _, u := range p.Unknown {
		fields[u.Field] = true
		if u.Effect == "" {
			t.Errorf("unknown has no effect: %#v", u)
		}
	}
	for _, field := range []string{"priority", "class", "account.acct.5h", "machine.h"} {
		if !fields[field] {
			t.Errorf("missing unknown %q: %#v", field, p.Unknown)
		}
	}
	before, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(w.Items)
	slices.Reverse(w.Seats)
	slices.Reverse(w.Accounts)
	slices.Reverse(w.History)
	after, err := json.Marshal(Compute(w))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("JSON changed after input shuffle\n%s\n%s", before, after)
	}
}

func TestGeneratedPlannerLaws(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for trial := 0; trial < 100; trial++ {
		var seats []Seat
		for i := 0; i < 1+rng.Intn(6); i++ {
			seats = append(seats, testSeat(string(rune('a'+i))))
		}
		items := []Item{{ID: "running", Stage: Building, Holder: seats[0].id(), Working: []string{seats[0].id()},
			Class: Medium, Since: testNow.Add(-5 * time.Hour)}}
		for i := 0; i < 1+rng.Intn(12); i++ {
			holder := seats[rng.Intn(len(seats))]
			stage := []Stage{Ready, Review, Parked}[rng.Intn(3)]
			item := Item{ID: string(rune('a'+i)) + "-task", Stage: stage, Priority: Priority(rng.Intn(5)),
				Class: []Size{Small, Medium, Large}[rng.Intn(3)], Since: testNow.Add(-time.Duration(i) * time.Minute), Reviews: 1 + rng.Intn(2)}
			if stage != Ready {
				item.Holder = holder.id()
				item.Authors = []string{holder.id()}
			}
			if stage == Parked {
				item.Parked = true
			}
			items = append(items, item)
		}
		lead, ship := testSeat("lead"), testSeat("ship")
		lead.Role, ship.Role = "lead", "release"
		seats = append(seats, lead, ship)
		if trial%4 == 0 {
			seats[0].Role = "release"
		}
		w := testWorld(items, seats...)
		w.History = fiveAccountStarts()
		w.Releases = []ReleaseState{
			{Repo: "org/app", Count: 1, Running: pointer(trial%2 == 1), Oldest: testNow.Add(-time.Hour)},
			{Repo: "org/unknown"},
		}
		for i := range w.Seats {
			w.Seats[i].Account = "acct"
		}
		w.Accounts = accountWindow(.5)
		p := Compute(w)
		releases := actionMoves(p, Release)
		switch trial % 4 {
		case 0: // Two declared release seats, even though one worker is busy.
			if len(releases) != 0 || len(p.Notices) != 1 || !strings.Contains(p.Notices[0], "Release due for org/app") {
				t.Fatalf("trial %d: ambiguous release seat = %+v, notices = %v", trial, releases, p.Notices)
			}
			// In review, --why failed to find the release named by the project line.
			if why := Explain(w, "org/app"); len(why) != 1 || why[0].Seat != "" || why[0].Verb != Wait || why[0].Because.String() != p.Notices[0] {
				t.Errorf("trial %d: missing release explanation: %+v", trial, why)
			}
		case 2:
			if len(releases) != 1 || releases[0].Seat != ship.id() || releases[0].Item != "org/app" {
				t.Errorf("trial %d: release = %+v", trial, releases)
			}
		default:
			if len(releases) != 0 || len(p.Notices) != 0 {
				t.Errorf("trial %d: repeated a running release", trial)
			}
		}
		if !slices.ContainsFunc(p.Unknown, func(u Unknown) bool { return u.Field == "release" && u.Item == "org/unknown" }) {
			t.Errorf("trial %d: absent release evidence was not reported", trial)
		}
		if got := actionMoves(p, Unstick); len(got) != 1 || got[0].Seat != lead.id() || got[0].Item != "running" ||
			got[0].Because.Numbers["threshold_hours"] != 4.35 {
			t.Errorf("trial %d: unstick = %+v", trial, got)
		}
		before, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		shuffled := w
		shuffled.Releases = slices.Clone(w.Releases)
		slices.Reverse(shuffled.Releases)
		shuffled.Items, shuffled.Seats, shuffled.History = slices.Clone(w.Items), slices.Clone(w.Seats), slices.Clone(w.History)
		rng.Shuffle(len(shuffled.Items), func(i, j int) { shuffled.Items[i], shuffled.Items[j] = shuffled.Items[j], shuffled.Items[i] })
		rng.Shuffle(len(shuffled.Seats), func(i, j int) { shuffled.Seats[i], shuffled.Seats[j] = shuffled.Seats[j], shuffled.Seats[i] })
		rng.Shuffle(len(shuffled.History), func(i, j int) { shuffled.History[i], shuffled.History[j] = shuffled.History[j], shuffled.History[i] })
		after, err := json.Marshal(Compute(shuffled))
		if err != nil || string(before) != string(after) {
			t.Fatalf("trial %d: input order changed the plan", trial)
		}
		if got := len(actionMoves(p, Build)); 1-.5-.1*float64(1+got) < 0 {
			t.Errorf("trial %d: planned builds exceed known budget", trial)
		}
		seatMoves := map[string][]Move{}
		changed := map[string]int{}
		for _, m := range p.Moves {
			if m.Verb != Wait {
				seatMoves[m.Seat] = append(seatMoves[m.Seat], m)
			}
			if m.Verb == Build || m.Verb == Repair {
				changed[m.Item]++
				if changed[m.Item] > 1 {
					t.Errorf("trial %d: duplicate change move for %s", trial, m.Item)
				}
			}
			for _, item := range items {
				if item.ID == m.Item && item.Parked {
					t.Errorf("trial %d: parked item received a move", trial)
				}
			}
			if m.Verb == Wait && (m.Because.Code == "" || m.Because.WaitFor == "") {
				t.Errorf("trial %d: unexplained wait %#v", trial, m)
			}
		}
		if len(seatMoves[seats[0].id()]) != 0 {
			t.Errorf("trial %d: active builder received another move", trial)
		}
		for seat, moves := range seatMoves {
			if len(moves) > 1 {
				t.Errorf("trial %d: %s has %d moves on one worker", trial, seat, len(moves))
			}
		}
		reviewers := map[string]map[string]bool{}
		for _, m := range actionMoves(p, Inspect) {
			if reviewers[m.Item][m.Seat] {
				t.Errorf("trial %d: duplicate reviewer %s for %s", trial, m.Seat, m.Item)
			}
			if reviewers[m.Item] == nil {
				reviewers[m.Item] = map[string]bool{}
			}
			reviewers[m.Item][m.Seat] = true
			for _, item := range items {
				if item.ID == m.Item && slices.Contains(item.Authors, m.Seat) {
					t.Errorf("trial %d: author reviewed own item", trial)
				}
			}
		}
		for _, seat := range seats {
			open, builds := 0, 0
			for _, item := range items {
				if item.Holder != seat.id() || item.Parked {
					continue
				}
				if item.Stage == Building || item.Stage == Rework || item.Stage == Owner || item.Stage == Review && len(seats) > 1 {
					open++
				}
			}
			for _, m := range actionMoves(p, Build) {
				if m.Seat == seat.id() {
					builds++
				}
			}
			if builds > 0 && open+builds > 2*seat.workers() {
				t.Errorf("trial %d: admission exceeded on %s; items=%#v moves=%#v", trial, seat.id(), items, p.Moves)
			}
		}
	}
}

func TestComputeScale(t *testing.T) {
	seats := make([]Seat, 30)
	for i := range seats {
		seats[i] = testSeat(string(rune('a' + i)))
	}
	items := make([]Item, 100)
	for i := range items {
		items[i] = ready(string(rune('a'+i)), P2, Medium, time.Duration(i)*time.Minute)
	}
	history := make([]HistoryRow, 10000)
	for i := range history {
		history[i] = HistoryRow{Account: "acct", Kind: Build, Size: Medium, Hours: 1.45, StartedAt: testNow.Add(-time.Hour)}
	}
	w := World{Host: "h", Now: testNow, Items: items, Seats: seats, History: history}
	start := time.Now()
	Compute(w)
	elapsed := time.Since(start)
	t.Logf("Compute(100 items,30 seats,10000 rows) took %s", elapsed)
	if elapsed > 50*time.Millisecond {
		t.Fatal("Compute exceeded 50ms")
	}
}
