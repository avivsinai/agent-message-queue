package board

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCheckWIPLimitsPerSeatAndBoard(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	baseModel := func(cards []Card, stations []Station) Model {
		return Model{
			Generation:  1,
			PublishedAt: now.Add(-time.Minute),
			Columns:     []ColumnView{{ID: ColumnInFlight, Cards: cards}},
			Stations:    stations,
		}
	}

	c1 := Card{ID: "bead:w-1", Title: "First task", Stage: StageInProgress}
	c2 := Card{ID: "bead:w-2", Title: "Second task", Stage: StageInProgress}
	c3 := Card{ID: "bead:w-3", Title: "Third task", Stage: StageInProgress}
	cReady := Card{ID: "bead:w-ready", Title: "Ready task", Stage: StageReady}
	cBlocked := Card{ID: "bead:w-blocked", Title: "Blocked task", Stage: StageBlocked}

	// Disabled (0/0) emits no WIP problems even with 3 in-progress cards on one seat.
	m := baseModel(
		[]Card{c1, c2, c3, cReady, cBlocked},
		[]Station{{Session: "s1", Handle: "builder", State: StationWorking, Now: []string{c1.ID, c2.ID, c3.ID, cReady.ID, cBlocked.ID}}},
	)
	problems, err := Check(m, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("disabled WIP limits emitted %+v", problems)
	}

	// At exact limits (2 per seat, 2 board) with ready/blocked cards also owned: clean.
	cfg := DefaultConfig()
	cfg.WIP = WIPSettings{PerSeat: 2, Board: 2}
	mAtCap := baseModel(
		[]Card{c1, c2, cReady, cBlocked},
		[]Station{{Session: "s1", Handle: "builder", State: StationWorking, Now: []string{c1.ID, c2.ID, cReady.ID, cBlocked.ID}}},
	)
	problems, err = Check(mAtCap, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("at exact WIP cap emitted %+v", problems)
	}

	// Exceeding both per-seat (3 > 2) and board (3 > 2): fires both kinds with stable incidents.
	problems, err = Check(m, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	var seatProb, boardProb *Problem
	for i := range problems {
		switch problems[i].Kind {
		case ProblemSeatOverWIP:
			seatProb = &problems[i]
		case ProblemBoardOverWIP:
			boardProb = &problems[i]
		}
	}
	if seatProb == nil {
		t.Fatalf("missing seat_over_wip in %+v", problems)
	}
	if seatProb.Incident() != `["seat_over_wip","s1","builder"]` {
		t.Fatalf("seat_over_wip incident = %q, want [\"seat_over_wip\",\"s1\",\"builder\"]", seatProb.Incident())
	}
	if !strings.Contains(seatProb.Text, "3 in-progress") || !strings.Contains(seatProb.Text, "limit of 2") || !strings.Contains(seatProb.Text, "First task") {
		t.Fatalf("seat_over_wip text = %q", seatProb.Text)
	}
	if boardProb == nil {
		t.Fatalf("missing board_over_wip in %+v", problems)
	}
	if boardProb.Incident() != `["board_over_wip"]` {
		t.Fatalf("board_over_wip incident = %q, want [\"board_over_wip\"]", boardProb.Incident())
	}
	if !strings.Contains(boardProb.Text, "3 in-progress") || !strings.Contains(boardProb.Text, "limit of 2") {
		t.Fatalf("board_over_wip text = %q", boardProb.Text)
	}

	// Incident stability: changing card count and first card keeps the exact same incident key.
	c4 := Card{ID: "bead:w-4", Title: "Fourth task", Stage: StageInProgress}
	mChurned := baseModel(
		[]Card{c2, c3, c4, c1},
		[]Station{{Session: "s1", Handle: "builder", State: StationWorking, Now: []string{c4.ID, c3.ID, c2.ID, c1.ID}}},
	)
	problems2, err := Check(mChurned, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	var seatProb2 *Problem
	for i := range problems2 {
		if problems2[i].Kind == ProblemSeatOverWIP {
			seatProb2 = &problems2[i]
		}
	}
	if seatProb2 == nil || seatProb2.Incident() != seatProb.Incident() {
		t.Fatalf("incident changed on count/card churn: %v vs %v", seatProb2, seatProb)
	}

	// Labels are human-readable.
	if got := problemLabel(ProblemSeatOverWIP); got != "Seat over WIP" {
		t.Fatalf("problemLabel(ProblemSeatOverWIP) = %q", got)
	}
	if got := problemLabel(ProblemBoardOverWIP); got != "Board over WIP" {
		t.Fatalf("problemLabel(ProblemBoardOverWIP) = %q", got)
	}
}

func TestCheckWIPMultiOwnerNotDoubleCountedAndHandleSessionsDedup(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	// Two distinct in-progress cards, one shared by two seats: board total must be 2, not 3.
	shared := Card{
		ID:     "bead:shared",
		Title:  "Shared work",
		Stage:  StageInProgress,
		Owners: []Owner{{Kind: OwnerAgent, Session: "s1", Handle: "alice"}, {Kind: OwnerAgent, Session: "s1", Handle: "bob"}},
	}
	solo := Card{
		ID:     "bead:solo",
		Title:  "Solo work",
		Stage:  StageInProgress,
		Owners: []Owner{{Kind: OwnerAgent, Session: "s1", Handle: "alice"}},
	}
	m := Model{
		Generation:  1,
		PublishedAt: now.Add(-time.Minute),
		Columns:     []ColumnView{{ID: ColumnInFlight, Cards: []Card{shared, solo}}},
		Stations: []Station{
			{Session: "s1", Handle: "alice", State: StationWorking, Now: []string{shared.ID, solo.ID}},
			{Session: "s1", Handle: "bob", State: StationWorking, Now: []string{shared.ID}},
		},
	}
	cfg := DefaultConfig()
	cfg.WIP = WIPSettings{PerSeat: 1, Board: 2}
	problems, err := Check(m, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Kind != ProblemSeatOverWIP || problems[0].Handle != "alice" {
		t.Fatalf("multi-owner check = %+v, want only alice seat_over_wip (board total is 2 == limit)", problems)
	}

	// Shared handle across two sessions (HandleSessions > 0) deduplicates to one seat_over_wip.
	mDup := Model{
		Generation:  1,
		PublishedAt: now.Add(-time.Minute),
		Columns:     []ColumnView{{ID: ColumnInFlight, Cards: []Card{shared, solo}}},
		Stations: []Station{
			{Session: "s1", Handle: "alice", HandleSessions: 2, State: StationWorking, Now: []string{shared.ID, solo.ID}},
			{Session: "s2", Handle: "alice", HandleSessions: 2, State: StationWorking, Now: []string{solo.ID, shared.ID}},
		},
	}
	problems, err = Check(mDup, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Kind != ProblemSeatOverWIP || problems[0].Session != "" || problems[0].Incident() != `["seat_over_wip","","alice"]` {
		t.Fatalf("HandleSessions dedup = %+v, want single deduplicated seat_over_wip", problems)
	}
}

func TestCheckWIPBoardCapSuppressesPullNudges(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	readyCard := Card{
		ID:      "bead:demo-ready",
		Title:   "Ready bead",
		Column:  ColumnUnclaimed,
		Stage:   StageReady,
		Items:   []Item{{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-ready"}, State: StateOpenUnowned}},
		Actions: []Action{{Label: "claim bead", Argv: []string{"bd", "update", "demo-ready", "--claim"}, Command: "bd update demo-ready --claim", Purpose: ActionContext}},
	}
	active1 := Card{ID: "bead:demo-a1", Title: "Active one", Column: ColumnInFlight, Stage: StageInProgress}
	active2 := Card{ID: "bead:demo-a2", Title: "Active two", Column: ColumnInFlight, Stage: StageInProgress}

	buildModel := func(active []Card, unclaimed []Card) Model {
		return Model{
			Generation:  1,
			PublishedAt: now.Add(-time.Minute),
			Sources:     []SourceView{{Name: "beads", Status: StatusOK}},
			Columns: []ColumnView{
				{ID: ColumnInFlight, Cards: active},
				{ID: ColumnUnclaimed, Cards: unclaimed},
			},
			Stations: []Station{
				{Session: "s1", Handle: "busy", State: StationWorking, Wake: StationWake{Live: true}, Counted: true, Now: []string{active1.ID}},
				{Session: "s1", Handle: "idle", State: StationQuiet, Wake: StationWake{Live: true}, Counted: true},
			},
		}
	}

	// Below board WIP cap (1 < 2): idle_seat_ready_work fires when ready work exists.
	cfg := DefaultConfig()
	cfg.WIP = WIPSettings{Board: 2}
	problems, err := Check(buildModel([]Card{active1}, []Card{readyCard}), cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(problems, func(p Problem) bool { return p.Kind == ProblemIdleSeatReadyWork }) {
		t.Fatalf("below cap expected idle_seat_ready_work, got %+v", problems)
	}

	// Below board WIP cap (1 < 2) with empty ready queue: ready_queue_low fires.
	problems, err = Check(buildModel([]Card{active1}, nil), cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(problems, func(p Problem) bool { return p.Kind == ProblemReadyQueueLow }) {
		t.Fatalf("below cap expected ready_queue_low, got %+v", problems)
	}

	// At board WIP cap (2 >= 2): both idle_seat_ready_work and ready_queue_low are suppressed,
	// and board_over_wip does not fire because total == cap.
	problems, err = Check(buildModel([]Card{active1, active2}, []Card{readyCard}), cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("at board cap with ready work expected no problems, got %+v", problems)
	}
	problems, err = Check(buildModel([]Card{active1, active2}, nil), cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("at board cap with empty ready queue expected no problems, got %+v", problems)
	}
}
