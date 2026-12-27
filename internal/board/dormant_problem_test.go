package board

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func dormantUsage(now, activity time.Time) *UsageView {
	return &UsageView{Fleet: []Usage{{Window: usage.Window5h, WindowTo: now}}, Accounts: []AccountUsage{{
		Harness: usage.Pi, Listed: true,
		Workers: []WorkerUsage{{Session: "s1", Handle: "builder", Usage: []Usage{{Window: usage.Window5h, AsOf: activity}}}},
	}}}
}

// agent-message-queue-ylp8: seven multi-day-old silent-seat records buried
// one current incident. Dormancy bounds active display only; Check retains
// every known obligation and its owner-only withdrawal command.
func TestDormantProblemsStayInCheckWithoutFloodingActiveView(t *testing.T) {
	now := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	ask := requestMessage("old", "todo", "p2p/user__builder", "user", []string{"builder"}, "s1", old)
	ask.Created = old.Format(time.RFC3339Nano)
	second := requestMessage("older", "review_request", "p2p/user__builder", "user", []string{"builder"}, "s1", old.Add(-time.Hour))
	snapshot := requestSnapshot(ask, second)
	snapshot.Input.Now = now
	snapshot.Input.Results = []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Project: "proj", Sessions: []SessionInfo{{Name: "s1", Path: "/base/s1"}}}, Roster: []RosterEntry{{
		Session: "s1", Handle: "builder", Harness: usage.Pi, ValidHandle: true, Counted: true, LastReadAt: old,
	}}}}}
	m := snapshot.ProjectCheck(DefaultConfig(), now, Freshness{})
	m.Generation = 1
	m.PublishedAt = now
	m.Stations = append(m.Stations, Station{Session: "s1", Handle: "current", State: StationStalled, Counted: true, LastActivity: now.Add(-time.Hour), Wake: StationWake{Live: true}})
	m.Sources[0].ObservedAt = now
	snapshot.Usage = dormantUsage(now, old)
	m = snapshot.ProjectCheck(DefaultConfig(), now, Freshness{})
	m.Generation = 1
	m.PublishedAt = now
	m.Stations = append(m.Stations, Station{Session: "s1", Handle: "current", State: StationStalled, Counted: true, LastActivity: now.Add(-time.Hour), Wake: StationWake{Live: true}})
	problems, err := Check(m, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	byKind := func(rows []Problem, kind ProblemKind) []Problem {
		var out []Problem
		for _, p := range rows {
			if p.Kind == kind {
				out = append(out, p)
			}
		}
		return out
	}
	if len(problems) != 3 || len(byKind(problems, ProblemSeatSilentOnWork)) != 2 || len(byKind(problems, ProblemSeatStalled)) != 1 {
		t.Fatalf("full check = %+v", problems)
	}
	silents := byKind(problems, ProblemSeatSilentOnWork)
	seenRequests := map[string]bool{}
	for _, silent := range silents {
		seenRequests[silent.Request] = true
		if !strings.Contains(silent.Text, "amq thread settle --me user --requester user --thread p2p/user__builder --owed-by builder") || !strings.Contains(silent.Text, "amq env --session s1 --me user") {
			t.Fatalf("owner-only drill-down remedy missing: %q", silent.Text)
		}
	}
	if !seenRequests["/base#old"] || !seenRequests["/base#older"] {
		t.Fatalf("full check omitted an obligation: %+v", silents)
	}
	active := ActiveProblems(m, problems, now)
	if len(active) != 2 || len(byKind(active, ProblemSeatStalled)) != 1 {
		t.Fatalf("active problems = %+v", active)
	}
	summary := byKind(active, ProblemSeatSilentOnWork)[0]
	if summary.Handle != "" || !strings.Contains(summary.Text, "2 dormant silent-work alert") || !strings.Contains(summary.Text, "amq-board check --json") {
		t.Fatalf("dormant summary = %+v", summary)
	}

	// Live or recently active seats never become dormant merely because an
	// obligation is old. Partial activity reads also fail closed.
	for name, mutate := range map[string]func(*Model){
		"live wake":          func(m *Model) { m.Roster[0].Quiet[0].PresenceSource = "notifier_live" },
		"recent activity":    func(m *Model) { m.Roster[0].Quiet[0].LastReadAt = now.Add(-time.Hour) },
		"recent seat start":  func(m *Model) { m.Roster[0].Quiet[0].StartedAt = now.Add(-time.Hour) },
		"partial AMQ":        func(m *Model) { m.Sources[0].Partial = true },
		"partial usage":      func(m *Model) { m.Usage.Accounts[0].Partial = true },
		"missing AMQ source": func(m *Model) { m.Sources = nil },
		"stale AMQ read":     func(m *Model) { m.Sources[0].ObservedAt = now.Add(-time.Hour) },
		"stale usage read":   func(m *Model) { m.usageMeasuredAt = now.Add(-time.Hour) },
		"held usage":         func(m *Model) { m.Usage.HeldSince = now.Add(-time.Hour) },
		"missing usage":      func(m *Model) { m.Usage = nil },
		"unlisted usage":     func(m *Model) { m.Usage.Accounts[0].Listed = false },
		"second partial account": func(m *Model) {
			partial := m.Usage.Accounts[0]
			partial.Key = "second"
			partial.Partial = true
			m.Usage.Accounts = append(m.Usage.Accounts, partial)
		},
		"recent assignment": func(m *Model) { m.openWork[0].Opened = now.Add(-time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := m
			candidate.Stations = append([]Station(nil), m.Stations...)
			candidate.Sources = append([]SourceView(nil), m.Sources...)
			candidate.Roster = append([]RosterSession(nil), m.Roster...)
			candidate.openWork = append([]openWorkAsk(nil), m.openWork...)
			for i := range candidate.Roster {
				candidate.Roster[i].Agents = append([]RosterAgent(nil), m.Roster[i].Agents...)
				candidate.Roster[i].Quiet = append([]RosterAgent(nil), m.Roster[i].Quiet...)
			}
			if m.Usage != nil {
				view := *m.Usage
				view.Accounts = append([]AccountUsage(nil), m.Usage.Accounts...)
				candidate.Usage = &view
			}
			mutate(&candidate)
			got := ActiveProblems(candidate, problems, now)
			silent := byKind(got, ProblemSeatSilentOnWork)
			var live, summaries []Problem
			for _, p := range silent {
				switch p.Handle {
				case "builder":
					live = append(live, p)
				case "":
					summaries = append(summaries, p)
				}
			}
			if len(live) != 1 || (live[0].Request != "/base#old" && live[0].Request != "/base#older") {
				t.Fatalf("missing actual live builder request: %+v", got)
			}
			wantSummaries := 0
			if name == "recent assignment" {
				wantSummaries = 1
			}
			if len(summaries) != wantSummaries || len(got) != 1+len(live)+len(summaries) {
				t.Fatalf("active problems = %+v", got)
			}
			if name == "recent assignment" && !strings.Contains(summaries[0].Text, "1 dormant silent-work alert") {
				t.Fatalf("recent assignment dormant summary = %+v", got)
			}
		})
	}

	t.Run("dormant handle-only baseline", func(t *testing.T) {
		candidate := m
		candidate.openWork = append([]openWorkAsk(nil), m.openWork...)
		for i := range candidate.openWork {
			candidate.openWork[i].Owner.Session = ""
		}
		handleOnly := append([]Problem(nil), problems...)
		for i := range handleOnly {
			if handleOnly[i].Kind == ProblemSeatSilentOnWork {
				handleOnly[i].Session = ""
			}
		}
		got := ActiveProblems(candidate, handleOnly, now)
		silent := byKind(got, ProblemSeatSilentOnWork)
		if len(silent) != 1 || silent[0].Handle != "" || !strings.Contains(silent[0].Text, "2 dormant silent-work alert") {
			t.Fatalf("handle-only baseline = %+v", got)
		}
	})

	t.Run("live sibling of handle-only obligation", func(t *testing.T) {
		candidate := m
		candidate.Stations = append([]Station(nil), m.Stations...)
		sibling := candidate.Roster[0].Quiet[0]
		sibling.Session = "s2"
		sibling.Usage = nil
		sibling.LastReadAt = old
		sibling.LastSentAt = time.Time{}
		sibling.PresenceSource = ""
		candidate.Roster = append(candidate.Roster, RosterSession{Session: "s2", Quiet: []RosterAgent{sibling}})
		candidate.Usage = &UsageView{Accounts: append([]AccountUsage(nil), m.Usage.Accounts...)}
		candidate.Usage.Accounts[0].Workers = append([]WorkerUsage(nil), m.Usage.Accounts[0].Workers...)
		candidate.Usage.Accounts[0].Workers = append(candidate.Usage.Accounts[0].Workers, WorkerUsage{Session: "s2", Handle: sibling.Handle, Usage: []Usage{{Window: usage.Window5h, AsOf: old}}})
		handleOnly := append([]Problem(nil), problems...)
		candidate.openWork = append([]openWorkAsk(nil), m.openWork...)
		for i := range candidate.openWork {
			candidate.openWork[i].Owner.Session = ""
		}
		for i := range handleOnly {
			if handleOnly[i].Kind == ProblemSeatSilentOnWork {
				handleOnly[i].Session = ""
			}
		}
		dormant := byKind(ActiveProblems(candidate, handleOnly, now), ProblemSeatSilentOnWork)
		if len(dormant) != 1 || dormant[0].Handle != "" || !strings.Contains(dormant[0].Text, "2 dormant silent-work alert") {
			t.Fatalf("same obligation did not start dormant: %+v", dormant)
		}
		sibling.PresenceSource = "notifier_live"
		candidate.Roster[len(candidate.Roster)-1].Quiet[0] = sibling
		got := ActiveProblems(candidate, handleOnly, now)
		silent := byKind(got, ProblemSeatSilentOnWork)
		if len(silent) != 1 || silent[0].Handle != "builder" || (silent[0].Request != "/base#old" && silent[0].Request != "/base#older") {
			t.Fatalf("live sibling was hidden or wrong live row returned: %+v", got)
		}
	})
}

// agent-message-queue-ylp8: a multi-day unconfirmed marker must not mask a
// current dialog, while a confirmed state=open prompt always remains active.
func TestDormantUnconfirmedDialogDoesNotHideConfirmedPrompt(t *testing.T) {
	now := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	m := Model{PublishedAt: now, GeneratedAt: now, usageMeasuredAt: now, Sources: []SourceView{{Name: "amq", Status: StatusOK, ObservedAt: now}}}
	m.Stations = []Station{
		{Session: "s1", Handle: "old", Harness: usage.Pi, LastActivity: old, Dialog: &SeatDialog{State: "unconfirmed", OpenedAt: old}},
		{Session: "s1", Handle: "confirmed", Harness: usage.Pi, LastActivity: old, Dialog: &SeatDialog{State: "open", OpenedAt: old}},
		{Session: "s1", Handle: "recent", Harness: usage.Pi, LastActivity: old, Dialog: &SeatDialog{State: "unconfirmed", OpenedAt: now.Add(-time.Hour)}},
		{Session: "s1", Handle: "undated", Harness: usage.Pi, LastActivity: old, Dialog: &SeatDialog{State: "unconfirmed"}},
	}
	oldUsage := dormantUsage(now, old).Accounts[0]
	oldUsage.Workers[0].Handle = "old"
	m.Usage = &UsageView{Accounts: []AccountUsage{
		oldUsage,
		{Harness: usage.Pi, Listed: true, Workers: []WorkerUsage{
			{Session: "s1", Handle: "confirmed", Usage: []Usage{{Window: usage.Window5h, AsOf: old}}},
			{Session: "s1", Handle: "recent", Usage: []Usage{{Window: usage.Window5h, AsOf: old}}},
			{Session: "s1", Handle: "undated", Usage: []Usage{{Window: usage.Window5h, AsOf: old}}},
		}},
	}}
	problems, err := Check(m, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 4 {
		t.Fatalf("check = %+v", problems)
	}
	active := ActiveProblems(m, problems, now)
	if len(active) != 3 {
		t.Fatalf("active dialog problems = %+v", active)
	}
	activeHandles := map[string]bool{}
	for _, p := range active {
		activeHandles[p.Handle] = true
	}
	if !activeHandles["confirmed"] || !activeHandles["recent"] || !activeHandles["undated"] || activeHandles["old"] {
		t.Fatalf("active dialog problems = %+v", active)
	}
}

// agent-message-queue-ylp8: dormant grouping suppresses repeated delivery
// without deleting the incident's delivery history or its open obligation.
func TestNotifyDoesNotSendDormantSilentRequest(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	now := time.Date(2026, time.December, 10, 2, 19, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	model := Model{
		PublishedAt: now, GeneratedAt: now, usageMeasuredAt: now,
		Roster:   []RosterSession{{Session: "s1", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "s1", Handle: "builder", Harness: usage.Pi, Counted: true, LastReadAt: old}}}}},
		Sources:  []SourceView{{Name: "amq", Status: StatusOK, ObservedAt: now}},
		Usage:    dormantUsage(now, old),
		Stations: []Station{{Session: "s1", Handle: "builder", Harness: usage.Pi, Counted: true, State: StationOff, LastActivity: old, EvidenceAt: old, lastReadAt: old}},
		openWork: []openWorkAsk{{Key: "old-request", Kind: "todo", Subject: "old request", Owner: Participant{Session: "s1", Handle: "builder"}, Opened: old}},
	}
	incident := silentRequestIncident("s1", "old-request", "builder")
	pair := plan.deliveredPair(incident, "lead")
	if err := store.writeDelivered(map[deliveredEntry]time.Time{pair: old}, nil); err != nil {
		t.Fatal(err)
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model { model.PublishedAt, model.GeneratedAt = at, at; return model }
	plan.Now = func() time.Time { return now }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 0 {
		t.Fatalf("dormant notification: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	if len(report.Problems) != 1 || report.Problems[0].Request != "old-request" {
		t.Fatalf("full check lost dormant obligation: %+v", report.Problems)
	}
	delivered, err := store.readDelivered()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := delivered[pair]; !ok {
		t.Fatalf("dormant pass pruned delivery history: %+v", delivered)
	}
}

// agent-message-queue-ylp8 review: the owner-only dialog deadline bypassed
// the ordinary problem loop and mailed user for a dormant marker.
func TestNotifyDoesNotSendDormantDialogToOwner(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	now := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	account := dormantUsage(now, old).Accounts[0]
	account.Workers[0].Handle = "builder"
	model := Model{
		PublishedAt: now, GeneratedAt: now, usageMeasuredAt: now,
		Sources: []SourceView{{Name: "amq", Status: StatusOK, ObservedAt: now}},
		Usage:   &UsageView{Accounts: []AccountUsage{account}},
		Stations: []Station{{
			Session: "s1", Handle: "builder", Harness: usage.Pi, Counted: true,
			LastActivity: old, Dialog: &SeatDialog{State: "unconfirmed", OpenedAt: old},
		}},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model { model.PublishedAt, model.GeneratedAt = at, at; return model }
	plan.Now = func() time.Time { return now }
	problem, ok := model.Stations[0].waitingDialogProblem(now)
	if !ok {
		t.Fatal("unconfirmed dialog did not produce a problem")
	}
	pair := plan.deliveredPair(problem.Incident(), reservedHuman)
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 0 {
		t.Fatalf("dormant owner notification: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	if err := store.writeDelivered(map[deliveredEntry]time.Time{pair: old}, nil); err != nil {
		t.Fatal(err)
	}
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 0 {
		t.Fatalf("second dormant owner notification: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	delivered, err := store.readDelivered()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := delivered[pair]; !ok {
		t.Fatalf("dormant owner pass pruned delivery history: %+v", delivered)
	}
}

// agent-message-queue-ylp8 review: complete drill-down must not multiply the
// live seat's nudge volume. The first open request retains the notice role.
func TestNotifyKeepsOneLiveSilentSeatNudgeWithFullDrillDown(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	now := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	model := Model{
		PublishedAt: now, GeneratedAt: now,
		Stations: []Station{{
			Session: "s1", Handle: "builder", Counted: true, State: StationQuiet,
			EvidenceAt: now.Add(-time.Hour), lastReadAt: now.Add(-time.Hour), Wake: StationWake{Live: true},
		}},
		openWork: []openWorkAsk{
			{Key: "first", Kind: "todo", Subject: "first request", Owner: Participant{Session: "s1", Handle: "builder"}, Opened: now.Add(-2 * time.Hour)},
			{Key: "second", Kind: "todo", Subject: "second request", Owner: Participant{Session: "s1", Handle: "builder"}, Opened: now.Add(-time.Hour)},
		},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model { model.PublishedAt, model.GeneratedAt = at, at; return model }
	plan.Now = func() time.Time { return now }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 {
		t.Fatalf("live nudges: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	if len(report.Problems) != 2 {
		t.Fatalf("drill-down lost obligations: %+v", report.Problems)
	}
	if active := ActiveProblems(model, report.Problems, now); len(active) != 1 {
		t.Fatalf("active faces did not coalesce live requests: %+v", active)
	}
	if line := HealthLine(model, now); line != "Fleet: 1 problem" {
		t.Fatalf("health count = %q", line)
	}
}

// agent-message-queue-ylp8 review: an empty dialog session is the exact base
// mailbox, not a wildcard over same-handle stations in named sessions.
func TestDormantBaseDialogUsesExactSessionMarker(t *testing.T) {
	now := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	account := dormantUsage(now, old).Accounts[0]
	account.Workers[0].Session = ""
	m := Model{
		PublishedAt: now, GeneratedAt: now, usageMeasuredAt: now,
		Sources: []SourceView{{Name: "amq", Status: StatusOK, ObservedAt: now}},
		Usage:   &UsageView{Accounts: []AccountUsage{account}},
		Stations: []Station{
			{Session: "", Handle: "builder", Harness: usage.Pi, LastActivity: old, Dialog: &SeatDialog{State: "unconfirmed", OpenedAt: old}},
			{Session: "s2", Handle: "builder", Harness: usage.Pi, LastActivity: now, Dialog: &SeatDialog{State: "unconfirmed", OpenedAt: now.Add(-time.Hour)}},
		},
	}
	problems, err := Check(m, DefaultConfig(), now)
	if err != nil || len(problems) != 2 {
		t.Fatalf("dialog check = %+v, %v", problems, err)
	}
	active := ActiveProblems(m, problems, now)
	if len(active) != 1 || active[0].Session != "s2" {
		t.Fatalf("base dialog borrowed named-session marker: %+v", active)
	}
}

// agent-message-queue-ylp8 review: base usage and dialog start facts are
// exact-seat evidence; named siblings cannot make the base mailbox dormant.
func TestDormantBaseSeatRequiresOwnUsageAndOldStart(t *testing.T) {
	now := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	base := Station{Session: "", Handle: "builder", Harness: usage.Pi, LastActivity: old, Dialog: &SeatDialog{State: "unconfirmed", OpenedAt: old}}
	problem, ok := base.waitingDialogProblem(now)
	if !ok {
		t.Fatal("base dialog did not produce a problem")
	}
	m := Model{
		GeneratedAt: now, usageMeasuredAt: now,
		Sources:  []SourceView{{Name: "amq", Status: StatusOK, ObservedAt: now}},
		Stations: []Station{base},
		Usage: &UsageView{Accounts: []AccountUsage{{
			Harness: usage.Pi, Listed: true,
			Workers: []WorkerUsage{{Session: "s2", Handle: "builder", Usage: []Usage{{Window: usage.Window5h, AsOf: old}}}},
		}}},
	}
	t.Run("exact base usage", func(t *testing.T) {
		if dormantProblem(m, problem, now) {
			t.Fatal("named-sibling usage made the unmeasured base seat dormant")
		}
	})
	t.Run("recent base start", func(t *testing.T) {
		m.Usage.Accounts[0].Workers[0].Session = ""
		m.Stations[0].StartedAt = now.Add(-time.Hour)
		if dormantProblem(m, problem, now) {
			t.Fatal("recent base-seat start was ignored")
		}
	})
}

// agent-message-queue-83n7: dormantRosterSeat copied each session's Agents and
// Quiet slices on every silent-work check, causing quiet-floor heap bursts.
func TestDormantRosterSeatSharesRosterSlices(t *testing.T) {
	now := time.Date(2026, time.December, 11, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	agents := make([]RosterAgent, 32)
	quiet := make([]RosterAgent, 32)
	for i := range agents {
		agents[i] = RosterAgent{RosterEntry: RosterEntry{Session: "s1", Handle: "other-agent"}}
		quiet[i] = RosterAgent{RosterEntry: RosterEntry{Session: "s1", Handle: "other-quiet"}}
	}
	agents[10] = RosterAgent{
		RosterEntry: RosterEntry{Session: "s1", Handle: "worker", Harness: usage.Pi, LastSentAt: old, StartedAt: old},
	}
	quiet[10] = RosterAgent{
		RosterEntry: RosterEntry{Session: "s2", Handle: "worker", Harness: usage.Pi, LastSentAt: old, StartedAt: old},
	}
	m := Model{
		GeneratedAt: now, usageMeasuredAt: now,
		Sources: []SourceView{{Name: "amq", Status: StatusOK, ObservedAt: now}},
		Roster:  []RosterSession{{Session: "s1", Agents: agents, Quiet: quiet}},
		Usage: &UsageView{Accounts: []AccountUsage{{
			Harness: usage.Pi, Listed: true,
			Workers: []WorkerUsage{
				{Session: "s1", Handle: "worker", Usage: []Usage{{Window: usage.Window5h, AsOf: old}}},
				{Session: "s2", Handle: "worker", Usage: []Usage{{Window: usage.Window5h, AsOf: old}}},
			},
		}}},
	}
	problem := Problem{Kind: ProblemSeatSilentOnWork, Handle: "worker"}
	if !dormantRosterSeat(m, problem) {
		t.Fatal("expected dormant seat across Agents and Quiet to return true")
	}
	if allocs := testing.AllocsPerRun(20, func() {
		if !dormantRosterSeat(m, problem) {
			t.Fatal("dormant seat returned false")
		}
	}); allocs != 0 {
		t.Fatalf("dormantRosterSeat allocated %.1f times per call; want 0 (must share roster slices)", allocs)
	}
	quiet[10].PresenceSource = "notifier_live"
	if dormantRosterSeat(m, problem) {
		t.Fatal("live-wake sibling in Quiet must prevent dormancy")
	}
}
