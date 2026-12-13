package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Three seats that stop writing together need one fleet diagnosis, not three
// independent seat alerts that send the lead down separate wake investigations.
func TestSharedStallGroupsSeatsAndNamesDiskFact(t *testing.T) {
	now := time.Date(2026, time.December, 12, 19, 10, 0, 0, time.UTC)
	stopped := time.Date(2026, time.December, 12, 18, 34, 0, 0, time.UTC)
	handles := []string{"builder", "lead", "reviewer"}
	roster := make([]RosterEntry, 0, len(handles))
	workers := make([]WorkerUsage, 0, len(handles))
	for _, handle := range handles {
		roster = append(roster, RosterEntry{
			Session: "s1", Handle: handle, Harness: usage.Pi,
			ValidHandle: true, Counted: true, PresenceSource: "notifier_live",
			UnreadCount: 1, EligibleCount: 1,
			OldestUnreadAt: stopped.Add(time.Minute), OldestEligibleUnreadAt: stopped.Add(time.Minute),
			LastReadAt: stopped,
		})
		workers = append(workers, WorkerUsage{Session: "s1", Handle: handle, Usage: []Usage{{Window: usage.Window5h, AsOf: stopped}}})
	}
	snapshot := Snapshot{
		Schema: SnapshotSchema, Generation: 1, PublishedAt: now,
		Usage: &UsageView{Accounts: []AccountUsage{{Harness: usage.Pi, Listed: true, Workers: workers}}},
		Input: Input{Now: now, Results: []NamedResult{{Name: "amq", Result: Result{
			Status: StatusOK, ObservedAt: now,
			AMQ:    &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: "/work/.agent-mail/s1"}}},
			Roster: roster,
		}}}},
	}
	model := snapshot.ProjectCheck(DefaultConfig(), now, Freshness{})
	if len(model.Stations) != 3 {
		t.Fatalf("stations = %+v, want all three seats", model.Stations)
	}
	for _, station := range model.Stations {
		if station.State != StationStalled {
			t.Fatalf("station = %+v, want stalled", station)
		}
	}
	free := uint64(512 * 1024 * 1024)
	problems, err := CheckDispatchWithDisk(model, DefaultConfig(), now, false, &free)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Kind != ProblemFleetStalled {
		t.Fatalf("problems = %+v, want one fleet_stalled incident", problems)
	}
	text := problems[0].Text
	for _, want := range []string{"3 seats stopped", "18:34:00Z", "512 MiB free", "1 GiB floor"} {
		if !strings.Contains(text, want) {
			t.Errorf("fleet incident %q does not contain %q", text, want)
		}
	}
}

func TestSharedStallTable(t *testing.T) {
	now := time.Date(2026, time.December, 12, 22, 20, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		state    StationState
		last     time.Time
		stateWhy string
		stop     ModelStop
		want     string
	}{
		{name: "disk-shaped common stopping minute", state: StationStalled, last: now.Add(-36 * time.Minute), stateWhy: "no activity since mail arrived", want: "Queue volume"},
		{name: "shared model service error", state: StationModelError, last: now.Add(-2 * time.Minute), stateWhy: "model service unreachable; retry", stop: ModelStop{Detail: "Model service unreachable", At: now.Add(-2 * time.Minute), Retry: true}, want: "share one model error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stations := make([]Station, 0, 6)
			for _, session := range []string{"s1", "s2"} {
				for i, offset := range []time.Duration{-time.Second, 0, time.Minute} {
					handle := []string{"builder", "lead", "reviewer"}[i]
					last := tc.last.Add(offset)
					stop := tc.stop
					if tc.state == StationModelError {
						stop.At = last
					}
					st := Station{Session: session, Handle: handle, State: tc.state, StateWhy: tc.stateWhy, LastActivity: last, Counted: true, ModelStop: stop}
					stations = append(stations, st)
				}
			}
			free := uint64(512 * 1024 * 1024)
			model := Model{Stations: stations, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig()}
			got, err := CheckDispatchWithDisk(model, DefaultConfig(), now, false, &free)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 2 || got[0].Kind != ProblemFleetStalled || got[1].Kind != ProblemFleetStalled || !strings.Contains(got[0].Text, tc.want) {
				t.Fatalf("grouped = %+v", got)
			}
			if got[0].Incident() == "" || got[0].Incident() == got[1].Incident() {
				t.Fatal("grouped incident has no stable delivery key")
			}
			if tc.state == StationStalled && !strings.Contains(got[0].Text, "18:34:59Z") && !strings.Contains(got[0].Text, "21:43:59Z") {
				t.Fatalf("cross-minute rolling window lost boundary evidence: %q", got[0].Text)
			}
			if tc.state == StationModelError && len(modelRetryEvidence(got)) != 8 {
				t.Fatalf("model retry evidence = %d, want six individual errors plus two grouped problems", len(modelRetryEvidence(got)))
			}
			for _, handle := range []string{"builder", "lead", "reviewer"} {
				if !strings.Contains(got[0].Text, handle) || !strings.Contains(got[0].Text, tc.last.UTC().Format(time.RFC3339)) && tc.state != StationModelError {
					t.Errorf("grouped alert lost seat evidence: %q", got[0].Text)
				}
			}
		})
	}
}

func TestSharedStallTableKeepsIncidentKeyAsMajorityGrows(t *testing.T) {
	cfg := DefaultConfig()
	start := time.Date(2026, time.December, 12, 18, 34, 0, 0, time.UTC)
	var previous string
	for _, elapsed := range []time.Duration{30 * time.Second, 80 * time.Second} {
		now := start.Add(cfg.LivenessWindow + elapsed)
		model := Model{GeneratedAt: now, PublishedAt: now, Config: cfg}
		for i, handle := range []string{"builder", "lead", "reviewer", "operator"} {
			at := start.Add(time.Duration(i*i*7) * time.Second)
			state := StationStalled
			if now.Sub(at) < cfg.LivenessWindow {
				state = StationWorking
			}
			model.Stations = append(model.Stations, Station{Session: "s1", Handle: handle, LastActivity: at, Counted: true, State: state})
		}
		problems, err := checkDispatch(model, cfg, now, false)
		if err != nil || len(problems) != 1 || problems[0].Kind != ProblemFleetStalled {
			t.Fatalf("problems = %+v, err = %v", problems, err)
		}
		if previous != "" && problems[0].Incident() != previous {
			t.Fatalf("growing outage changed delivery key %q to %q", previous, problems[0].Incident())
		}
		previous = problems[0].Incident()
	}
}

func TestSharedStallTableUncountedSeatDoesNotMeetMinimum(t *testing.T) {
	now := time.Date(2026, time.December, 12, 22, 20, 0, 0, time.UTC)
	for _, state := range []StationState{StationStalled, StationModelError} {
		var stations []Station
		for i, handle := range []string{"builder", "lead", "reviewer"} {
			at := now.Add(-36 * time.Minute).Add(time.Duration(i) * time.Second)
			stations = append(stations, Station{Session: "s1", Handle: handle, State: state, StateWhy: "no activity since mail arrived", LastActivity: at, Counted: i < 2, ModelStop: ModelStop{Detail: "Model service unreachable", At: at}})
		}
		got, err := checkDispatch(Model{Stations: stations, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig()}, DefaultConfig(), now, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range got {
			if p.Kind == ProblemFleetStalled {
				t.Errorf("state %s falsely grouped: %+v", state, p)
			}
		}
	}
}

func TestFloorNotificationUsesSameSharedStall(t *testing.T) {
	now := time.Date(2026, time.December, 12, 19, 10, 0, 0, time.UTC)
	stopped := time.Date(2026, time.December, 12, 18, 34, 0, 0, time.UTC)
	plan, runner := noticeTestPlan(t, noticeStore(t))
	plan.Recipients = []string{"lead"}
	plan.Now = func() time.Time { return now }
	var roster []RosterEntry
	var workers []WorkerUsage
	for _, handle := range []string{"builder", "lead", "reviewer"} {
		roster = append(roster, RosterEntry{Session: "s1", Handle: handle, Harness: usage.Pi, ValidHandle: true, Counted: true, PresenceSource: "notifier_live", UnreadCount: 1, EligibleCount: 1, OldestUnreadAt: stopped.Add(time.Minute), OldestEligibleUnreadAt: stopped.Add(time.Minute), LastReadAt: stopped})
		workers = append(workers, WorkerUsage{Session: "s1", Handle: handle, Usage: []Usage{{Window: usage.Window5h, AsOf: stopped}}})
	}
	initial, err := plan.Store.ReadPublication(t.Context(), Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	state, err := plan.Store.CommitState(t.Context(), Acquisition{ProjectID: initial.ProjectID, Input: Input{Now: now, Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: plan.Store.BaseRoot}}}, Roster: roster}}}}, Usage: &UsageView{Accounts: []AccountUsage{{Harness: usage.Pi, Listed: true, Workers: workers}}}})
	if err != nil {
		t.Fatal(err)
	}
	plan.Published = &state
	plan.DiskFree = func(string) *uint64 { free := uint64(512 * 1024 * 1024); return &free }
	report := Notify(t.Context(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(report.Problems) != 1 || report.Problems[0].Kind != ProblemFleetStalled {
		t.Fatalf("report = %+v, problems = %+v, err = %v, notice = %v", report, report.Problems, report.Err, report.NoticeErr)
	}
	if len(runner.calls) != 1 || !strings.Contains(strings.Join(runner.calls[0].argv, " "), "fleet_stalled") || !strings.Contains(string(runner.calls[0].body), "512 MiB free") {
		t.Fatalf("calls = %+v", runner.calls)
	}
}
