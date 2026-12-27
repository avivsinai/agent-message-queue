package board

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Regression: an explicit blocked progress reply suppresses only its own
// silence notice; the request stays open and unrelated work still notifies.
func TestNotifySeatSilentOnWorkHonorsBlockedProgress(t *testing.T) {
	ctx := context.Background()
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	start := time.Date(2026, time.December, 11, 6, 0, 0, 0, time.UTC)
	copies := []MessageCopy{{Root: store.BaseRoot, Session: "s1", Agents: []string{"lead", "builder"}}}
	request := Message{ReplyProject: "remote-project", ReplyTo: "lead@remote-session", Namespace: store.BaseRoot, Key: store.BaseRoot + "#blocked-request", Root: store.BaseRoot, Session: "s1", ID: "blocked-request", Thread: "work/blocked-request", From: "lead", To: []string{"builder"}, Subject: "wait for evidence", Kind: "todo", Created: start.Add(-time.Hour).Format(time.RFC3339), Copies: copies}
	progress := Message{ReplyProject: "local-project", ReplyTo: "builder@s1", Namespace: store.BaseRoot, Key: store.BaseRoot + "#blocked-progress", Root: store.BaseRoot, Session: "s1", ID: "blocked-progress", Thread: "work/blocked-request", From: "builder", To: []string{"lead"}, Subject: "waiting for retained evidence", Kind: "status", Labels: []string{"blocked-evidence"}, Created: start.Add(-time.Minute).Format(time.RFC3339), Refs: []string{"blocked-request"}, Copies: copies}
	other := request
	other.Key, other.ID, other.Subject, other.Thread = store.BaseRoot+"#other-request", "other-request", "unrelated open work", "work/other-request"
	snapshot := Snapshot{Schema: SnapshotSchema, Generation: 1, Messages: map[string]Message{request.Key: request, progress.Key: progress, other.Key: other}, Input: Input{Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: start}}, {Name: "amq", Result: Result{Status: StatusOK, AMQ: &AMQContext{Project: "local-project"}}}}}}
	builder := Station{Session: "s1", Handle: "builder", Counted: true, State: StationQuiet, EvidenceAt: start.Add(-plan.Config.LivenessWindow - time.Minute), lastReadAt: start.Add(-time.Hour), Wake: StationWake{Live: true}}
	builder.Eligible = 1
	builder.eligibleArrived = start.Add(-plan.Config.LivenessWindow - time.Minute)
	builder.lastReadAt = builder.eligibleArrived.Add(-time.Minute)
	working := progress
	working.Key, working.ID, working.Subject = store.BaseRoot+"#working-progress", "working-progress", "evidence arrived; investigating"
	working.Labels = nil
	working.Created = start.Format(time.RFC3339)
	otherProgress := working
	otherProgress.Key, otherProgress.ID, otherProgress.From = store.BaseRoot+"#other-progress", "other-progress", "another-builder"
	otherProgress.Labels = []string{"blocked-evidence"}
	otherProgress.Copies = []MessageCopy{{Root: store.BaseRoot, Session: "s1", Agents: []string{"lead", "another-builder"}}}
	currentProgress := Message{}
	var projected Model
	plan.Projected = func(s Snapshot, at time.Time) Model {
		if currentProgress.ID != "" {
			snapshot.Messages[currentProgress.Key] = currentProgress
		}
		projected = snapshot.ProjectCheck(plan.Config, at, Freshness{})
		projected.GeneratedAt, projected.PublishedAt = at, at
		projected.Stations = []Station{builder}
		return projected
	}
	plan.Now = func() time.Time { return start }
	report := Notify(ctx, plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 || runner.calls[0].argv[5] != "builder" || !strings.Contains(runner.calls[0].body, "unrelated open work") {
		t.Fatalf("blocked request hid unrelated notice: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	if len(projected.openWork) != 2 {
		t.Fatalf("blocked status changed the request obligations: %+v", projected.openWork)
	}

	currentProgress = working
	plan.Now = func() time.Time { return start.Add(time.Minute) }
	Notify(ctx, plan)
	if len(runner.calls) != 2 || !strings.Contains(runner.calls[1].body, "wait for evidence") {
		t.Fatalf("ordinary progress did not re-arm the request: %+v", runner.calls)
	}
	currentProgress = otherProgress
	plan.Now = func() time.Time { return start.Add(2 * time.Minute) }
	Notify(ctx, plan)
	if len(runner.calls) != 2 {
		t.Fatalf("another recipient's blocker suppressed the request: %+v", runner.calls)
	}
}

// Repeated passes had pruned the seat-only reservation, then delivered it
// again to the same lead. An open request does not become new with an age
// change; a change of owner/request or a subsequent drain does.
func TestNotifySeatSilentOnWorkUpgradeKeepsLegacyRequestNotice(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	now := time.Date(2026, time.December, 10, 2, 19, 0, 0, time.UTC)
	old := deliveredEntry{Incident: `["seat_silent_on_work","s1","builder"]`, To: "builder", Session: "s1"}
	lead := old
	lead.To = "lead"
	sent := now.Add(-plan.Config.ReadyGrace)
	if err := store.writeDelivered(map[deliveredEntry]time.Time{old: sent, lead: sent}, nil); err != nil {
		t.Fatal(err)
	}
	model := Model{
		Stations: []Station{{Session: "s1", Handle: "builder", Counted: true, State: StationQuiet, EvidenceAt: now.Add(-48 * time.Minute), lastReadAt: now.Add(-48 * time.Minute), Wake: StationWake{Live: true}}},
		openWork: []openWorkAsk{{Key: "upgrade-request", Kind: "todo", Subject: "keep first notice", Owner: Participant{Session: "s1", Handle: "builder"}, Opened: now.Add(-48 * time.Minute)}},
	}
	model.GeneratedAt, model.PublishedAt = now, now
	plan.Projected = func(_ Snapshot, at time.Time) Model { return model }
	plan.Now = func() time.Time { return now }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 || runner.calls[0].argv[5] != reservedHuman {
		t.Fatalf("legacy request did not add the owner once: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	delivered, err := store.readDelivered()
	if err != nil {
		t.Fatal(err)
	}
	incident := silentRequestIncident("s1", "upgrade-request", "builder")
	if _, migrated := delivered[plan.deliveredPair(incident, "builder")]; !migrated {
		t.Fatalf("legacy reservation did not migrate: %+v", delivered)
	}
}

func TestNotifySeatSilentOnWorkSettlementAndCrossSessionPrune(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	now := time.Date(2026, time.December, 10, 2, 19, 0, 0, time.UTC)
	foreign := deliveredEntry{Incident: silentRequestIncident("s2", "pending", "owner"), To: "lead", Session: "s2"}
	current := deliveredEntry{Incident: silentRequestIncident("s1", "resolved", "builder"), To: "lead", Session: "s1"}
	if err := store.writeDelivered(map[deliveredEntry]time.Time{foreign: now.Add(-time.Hour), current: now.Add(-time.Hour)}, nil); err != nil {
		t.Fatal(err)
	}
	model := Model{GeneratedAt: now, PublishedAt: now}
	plan.Projected = func(_ Snapshot, at time.Time) Model { return model }
	plan.Now = func() time.Time { return now }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 0 {
		t.Fatalf("healthy settled pass: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	delivered, err := store.readDelivered()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := delivered[foreign]; !exists {
		t.Fatal("local pruning deleted a different session's notice")
	}
	if _, exists := delivered[current]; exists {
		t.Fatal("settled request remained retained without observed drain")
	}
}

func TestNotifySeatSilentOnWorkDoesNotRepeatOpenRequest(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	start := time.Date(2026, time.December, 9, 22, 40, 0, 0, time.UTC)
	builder := Station{
		Session: "s1", Handle: "builder", Counted: true, State: StationQuiet,
		EvidenceAt: start.Add(-48 * time.Minute), lastReadAt: start.Add(-48 * time.Minute), Wake: StationWake{Live: true},
	}
	model := Model{
		Stations: []Station{builder},
		openWork: []openWorkAsk{{Key: "original-8-day-request", Kind: "todo", Subject: "finish this request", Owner: Participant{Session: "s1", Handle: "builder"}, Opened: start.Add(-48 * time.Minute)}},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.GeneratedAt, model.PublishedAt = at, at
		return model
	}
	plan.Now = func() time.Time { return start }
	for pass := 0; pass < 2; pass++ {
		report := Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil || len(report.Problems) != 1 {
			t.Fatalf("initial notice pass %d: %+v err=%v notice=%v", pass+1, report.Problems, report.Err, report.NoticeErr)
		}
	}
	if len(runner.calls) != 1 || runner.calls[0].argv[5] != "builder" {
		t.Fatalf("first notice sent = %+v", runner.calls)
	}
	plan.Now = func() time.Time { return start.Add(plan.Config.ReadyGrace + time.Hour) }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 3 || runner.calls[1].argv[5] != "lead" || runner.calls[2].argv[5] != reservedHuman {
		t.Fatalf("first escalation did not reach lead and owner exactly once: %+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}

	// Healthy busy pass: usage/another turn suppresses the quiet-seat symptom,
	// but no drain occurred and the original request did not change. Ordinary
	// pruning must not replay it when the same seat becomes quiet again.
	model.Stations[0].State = StationWorking
	model.Stations[0].EvidenceAt = start.Add(plan.Config.ReadyGrace + 90*time.Minute)
	plan.Now = func() time.Time { return model.Stations[0].EvidenceAt }
	report = Notify(context.Background(), plan)
	if len(report.Problems) != 0 || report.Err != nil || len(runner.calls) != 3 {
		t.Fatalf("healthy busy pass: calls=%d problems=%+v err=%v", len(runner.calls), report.Problems, report.Err)
	}
	model.Stations[0] = builder
	plan.Now = func() time.Time { return start.Add(plan.Config.ReadyGrace + 100*time.Minute) }
	Notify(context.Background(), plan)
	if len(runner.calls) != 3 {
		t.Fatalf("repeat after temporarily working on another turn: %+v", runner.calls)
	}

	model.Stations = nil
	model.Sources = []SourceView{{Name: "amq", ReadFailed: true}}
	report = Notify(context.Background(), plan)
	if len(runner.calls) != 4 || report.Problems[0].Kind != ProblemSourceFailed {
		t.Fatalf("degraded source pass did not preserve fixture: calls=%d problems=%+v", len(runner.calls), report.Problems)
	}
	model.Stations = []Station{builder}
	model.Sources = nil
	plan.Now = func() time.Time { return start.Add(plan.Config.ReadyGrace + 2*time.Hour) }
	Notify(context.Background(), plan)
	if len(runner.calls) != 4 {
		t.Fatalf("same unchanged request repeated its lead notice after a source gap: %+v", runner.calls)
	}

	// A drain later than this request's notice deliberately re-arms the next
	// genuine silent observation. It is not a successful completion claim.
	model.Stations[0].lastReadAt = start.Add(plan.Config.ReadyGrace + 3*time.Hour)
	model.Stations[0].EvidenceAt = model.Stations[0].lastReadAt
	plan.Now = func() time.Time { return model.Stations[0].EvidenceAt }
	Notify(context.Background(), plan)
	if len(runner.calls) != 4 {
		t.Fatal("a drain must clear only itself")
	}
	model.Stations[0] = builder
	plan.Now = func() time.Time { return start.Add(plan.Config.ReadyGrace + 4*time.Hour) }
	Notify(context.Background(), plan)
	if len(runner.calls) != 5 || runner.calls[4].argv[5] != "builder" {
		t.Fatalf("a real seat drain should re-arm the request: %+v", runner.calls)
	}

	// Request identity distinguishes a new ask on one seat.
	model.openWork[0].Key = "new-assignment-request"
	plan.Now = func() time.Time { return start.Add(plan.Config.ReadyGrace + 5*time.Hour) }
	Notify(context.Background(), plan)
	if len(runner.calls) != 6 || runner.calls[5].argv[5] != "builder" {
		t.Fatalf("a changed request should retain its own first notice: %+v", runner.calls)
	}

	// Owner change on the same request is a different obligation, not an
	// unsolicited repeated reminder to the previous owner's lead.
	model.openWork[0].Owner.Handle = "builder2"
	model.Stations[0].Handle = "builder2"
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder2", ValidHandle: true})
	plan.Now = func() time.Time { return start.Add(plan.Config.ReadyGrace + 6*time.Hour) }
	Notify(context.Background(), plan)
	if len(runner.calls) != 7 || runner.calls[6].argv[5] != "builder2" {
		t.Fatalf("owner change should re-arm only the new owner: %+v", runner.calls)
	}
}

func TestReviewBlockedRequestKeepsUnrelatedExpiredLease(t *testing.T) {
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	st := Station{State: StationWorking, Handle: "builder", Session: "s1", Counted: true, Eligible: 1, eligibleArrived: now.Add(-2 * cfg.LivenessWindow), Now: []string{"other-bead"}}
	item := Item{Ref: Ref{Kind: RefBead, ID: "other-bead"}, State: StateActive, Evidence: []Evidence{{Field: FieldLeaseExpiresAt, At: now.Add(-time.Hour)}}}
	card := Card{ID: "other-bead", Stage: StageInProgress, Title: "independent work", Items: []Item{item}}
	cards := map[string]*Card{card.ID: &card}
	m := Model{}
	if p := checkSeatSilentOnWork(m, st, "builder", "builder", cards, cfg, now); len(p) != 1 || p[0].CardID != card.ID {
		t.Fatalf("invalid lease fixture: %+v", p)
	}
	m.openWork = []openWorkAsk{{Key: "different-request", Owner: Participant{Session: "s1", Handle: "builder"}, blocked: true, Opened: now.Add(-time.Hour), Kind: "todo"}}
	if p := checkSeatSilentOnWork(m, st, "builder", "builder", cards, cfg, now); len(p) != 1 || p[0].CardID != card.ID {
		t.Fatalf("blocked request suppressed expired lease: %+v", p)
	}
	// With no separate lease, the undrained-mail fallback dereferenced a
	// missing card when the only request had reported a blocker.
	st.Now = nil
	if p := checkSeatSilentOnWork(m, st, "builder", "builder", nil, cfg, now); len(p) != 0 {
		t.Fatalf("blocked request alone raised a silence notice: %+v", p)
	}
}
