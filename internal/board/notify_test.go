package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type noticeCall struct {
	argv []string
	body string
}

type noticeRunner struct {
	calls  []noticeCall
	failTo string
}

func (r *noticeRunner) Run(_ context.Context, _ string, _ []string) ([]byte, error) {
	panic("sender did not obtain its scoped stdin runner")
}
func (r *noticeRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}
func (r *noticeRunner) WithInput(body io.Reader) Runner {
	raw, err := io.ReadAll(body)
	if err != nil {
		panic(err)
	}
	return &inputRunner{parent: r, body: string(raw)}
}

type inputRunner struct {
	parent *noticeRunner
	body   string
}

func (r *inputRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	r.parent.calls = append(r.parent.calls, noticeCall{argv: slices.Clone(argv), body: r.body})
	if to := argv[5]; r.parent.failTo == "*" || to == r.parent.failTo {
		return nil, errors.New("delivery failed")
	}
	return nil, nil
}
func (r *inputRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

func noticeStore(t *testing.T) Store {
	t.Helper()
	root := t.TempDir()
	id, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(root, id, "00112233445566778899aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return store
}

func noticeTestPlan(t *testing.T, store Store) (NotifyPlan, *noticeRunner) {
	t.Helper()
	r := &noticeRunner{}
	return NotifyPlan{Sender: "floor", Recipients: []string{"lead", "alt"}, Session: "s1", Config: DefaultConfig(), Env: Env{Run: r}, Store: store, Roster: []RosterEntry{
		{Session: "s1", Handle: "floor", ValidHandle: true}, {Session: "s1", Handle: "lead", ValidHandle: true}, {Session: "s1", Handle: "alt", ValidHandle: true},
	}}, r
}

func publishNotificationNews(t *testing.T, ctx context.Context, store Store, id string) {
	t.Helper()
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	base := store.BaseRoot
	projectID := initial.ProjectID
	now := time.Now().UTC().Add(-time.Second)
	entry := thread.Entry{ID: id, From: "lead", To: []string{"worker"}, Thread: "work", Subject: "first news", Kind: "todo", Created: now.Add(-time.Hour).Format(time.RFC3339), NewsBy: now.Add(-time.Minute).Format(time.RFC3339)}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	a := Acquisition{ProjectID: projectID, Input: Input{Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: now}}}}, Messages: []Message{MessageFromEntry(base, base, "", entry, evidenceDigest(raw))}, Evidence: [][]byte{raw}}
	if err := store.Commit(ctx, a); err != nil {
		t.Fatal(err)
	}
}

// The happy path publishes and reads real source history before sending.
// Regression (aydo): a session-1 lead must not receive ready-queue
// notices about another lead's session-2 seats.
func TestNotifyReadyQueueLowUsesRoutedSession(t *testing.T) {
	for _, tc := range []struct {
		session  string
		notices  int
		expected string
	}{{"s2", 0, ""}, {"s1", 1, "s1/own-seat"}, {"", 1, "own-seat"}} {
		t.Run(tc.session, func(t *testing.T) {
			store := noticeStore(t)
			plan, r := noticeTestPlan(t, store)
			plan.Recipients = []string{"lead"}
			model := Model{Generation: 1, Schema: Schema, PublishedAt: time.Now(), GeneratedAt: time.Now(),
				Sources:  []SourceView{{Name: "beads", Status: StatusOK}},
				Stations: []Station{{Session: tc.session, Handle: "own-seat", State: StationQuiet, Counted: true, WorkMeasured: true, EvidenceAt: time.Now(), Wake: StationWake{Live: true}}},
			}
			if tc.session == "s2" {
				model.Stations = append([]Station{{Session: "s1", Handle: "own-seat", State: StationWorking, EvidenceAt: time.Now(), Wake: StationWake{Live: true}}}, model.Stations...)
			}
			plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
			unfiltered, err := Check(model, plan.Config, model.GeneratedAt)
			if err != nil || len(unfiltered) != 1 || unfiltered[0].Kind != ProblemReadyQueueLow {
				t.Fatalf("read-only global check = %+v; %v", unfiltered, err)
			}
			report := Notify(context.Background(), plan)
			if report.Err != nil || report.NoticeErr != nil || len(r.calls) != tc.notices {
				t.Fatalf("problems=%+v calls=%+v err=%v notice=%v", report.Problems, r.calls, report.Err, report.NoticeErr)
			}
			if tc.notices != 0 && !strings.Contains(r.calls[0].body, tc.expected) {
				t.Fatalf("notice body = %q, want seat %q", r.calls[0].body, tc.expected)
			}
		})
	}
}

// Field report (issue 3404): a seat that did a short todo made the same
// empty-queue notice come again, and the notice named other sessions' seats.
func TestNotifyReadyQueueLowOncePerEmptyQueue(t *testing.T) {
	plan, r := noticeTestPlan(t, noticeStore(t))
	plan.Recipients = []string{"lead"}
	claim, ok := ClaimBeadProject("/tmp/demo", "", Item{Ref: Ref{Kind: RefBead, ID: "demo-r1"}, Namespace: "/tmp/demo-beads/beads.db"}, "/tmp/demo-beads/beads.db", map[string]string{"demo-r1": "open"})
	if !ok {
		t.Fatal("no claim action")
	}
	var open, ready bool
	plan.Projected = func(_ Snapshot, now time.Time) Model {
		seat := func(session, handle string) Station {
			return Station{Session: session, Handle: handle, State: StationQuiet, Counted: true, WorkMeasured: true, EvidenceAt: now, Wake: StationWake{Live: true}}
		}
		model := Model{Generation: 1, Schema: Schema, PublishedAt: now, GeneratedAt: now,
			Sources: []SourceView{{Name: "beads", Status: StatusOK}}, Stations: []Station{seat("s2", "far-seat")}}
		if !open {
			model.Stations = append(model.Stations, seat("s1", "own-seat"))
		}
		if ready {
			model.Columns = []ColumnView{{ID: ColumnUnclaimed, Cards: []Card{{ID: "bead:demo-r1", Title: "Next task", Actions: []Action{claim}, Items: []Item{{Ref: Ref{Kind: RefBead, ID: "demo-r1"}, Source: "beads", State: StateOpenUnowned}}}}}}
		}
		return model
	}
	for i, step := range []struct {
		open, ready bool
		notices     int
	}{{notices: 1}, {open: true, notices: 1}, {notices: 1}, {open: true, ready: true, notices: 1}, {notices: 2}} {
		open, ready = step.open, step.ready
		report := Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil || len(r.calls) != step.notices {
			t.Fatalf("step %d: %d notices, want %d: %+v err=%v notice=%v", i, len(r.calls), step.notices, r.calls, report.Err, report.NoticeErr)
		}
	}
	if body := r.calls[0].body; !strings.Contains(body, "s1/own-seat is idle") || strings.Contains(body, "far-seat") {
		t.Fatalf("notice body = %q", body)
	}
}

// A lead waiting on a terminal prompt was the only recipient of its own alert.
func TestNotifyCopiesLeadDialogToOwnerOnce(t *testing.T) {
	plan, runner := noticeTestPlan(t, noticeStore(t))
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: plan.Session, Handle: reservedHuman, ValidHandle: true})
	opened := time.Now().UTC().Add(-time.Hour)
	plan.Projected = func(_ Snapshot, now time.Time) Model {
		return Model{Schema: Schema, Generation: 1, GeneratedAt: now, PublishedAt: now,
			Stations: []Station{{Session: plan.Session, Handle: "lead", State: StationDialog,
				Dialog: &SeatDialog{State: "open", OpenedAt: opened}}},
		}
	}
	for range 2 {
		report := Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil {
			t.Fatalf("notify: %v, %v", report.Err, report.NoticeErr)
		}
	}
	if len(runner.calls) != 2 || runner.calls[0].argv[5] != "lead" || runner.calls[1].argv[5] != reservedHuman || runner.calls[1].body != runner.calls[0].body {
		t.Fatalf("want the same dialog notice once for lead and user, got %+v", runner.calls)
	}
}

// Field regression: worker dialogs lasted hours after only the lead received mail.
func TestWorkerDialogReachesOwnerAtFifteenMinutes(t *testing.T) {
	for _, leadWait := range []time.Duration{DialogWaitDefault, 20 * time.Minute} {
		t.Run(leadWait.String(), func(t *testing.T) {
			plan, runner := noticeTestPlan(t, noticeStore(t))
			plan.Recipients = []string{"lead"}
			plan.Config.DialogWait = leadWait
			opened := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
			at := opened
			plan.Now = func() time.Time { return at }
			plan.Projected = func(_ Snapshot, now time.Time) Model {
				return Model{Schema: Schema, Generation: 1, PublishedAt: now, GeneratedAt: now,
					Stations: []Station{{Session: plan.Session, Handle: "worker", State: StationDialog,
						Dialog: &SeatDialog{State: "open", What: "approval", OpenedAt: opened}}}}
			}
			for _, elapsed := range []time.Duration{14 * time.Minute, 15 * time.Minute, 3 * time.Hour} {
				at = opened.Add(elapsed)
				before := len(runner.calls)
				report := Notify(context.Background(), plan)
				if report.Err != nil || report.NoticeErr != nil {
					t.Fatalf("notify: %v, %v", report.Err, report.NoticeErr)
				}
				var got []string
				for _, call := range runner.calls[before:] {
					got = append(got, call.argv[5]+" "+call.body)
				}
				var want []string
				inspection := "; inspect the seat's terminal pane: `amq wake check --me worker --json --locate-seat --session s1`"
				switch {
				case elapsed == 15*time.Minute:
					want = []string{"user s1/worker waits on a prompt, 15 min" + inspection + " (approval)"}
				case elapsed == 14*time.Minute && leadWait == DialogWaitDefault:
					want = []string{"lead s1/worker waits on a prompt, 14 min" + inspection}
				case elapsed == 3*time.Hour && leadWait > 15*time.Minute:
					want = []string{"lead s1/worker waits on a prompt, 3 h" + inspection, "user s1/worker waits on a prompt, 3 h" + inspection + " (approval)"}
				case elapsed == 3*time.Hour:
					want = []string{"user s1/worker waits on a prompt, 3 h" + inspection + " (approval)"}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("after %s: got %q, want %q", elapsed, got, want)
				}
			}
		})
	}
}

// Regression for agent-message-queue-c27z and PR #2346 review finding 1:
// exercises RosterDialog.PromptID through Snapshot -> ProjectCheck -> Notify,
// requiring exact (root, session, handle, prompt_id) match for user only and
// keeping locate-seat on missing or mismatched marker prompt_ids even when a
// single posted dialog exists for the same seat.
func TestNotifyDialogOffersPostedRemoteAnswerToOwnerOnly(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true})
	plan.Config.DialogWait = 10 * time.Minute

	at := time.Now().UTC().Truncate(time.Second)
	opened := at.Add(-15 * time.Minute)
	seatRoot := filepath.Join(store.BaseRoot, "s1")
	dialogID := "d-0123456789abcdef0123456789abcdef"
	promptID := "550e8400-e29b-41d4-a716-446655440000"
	otherPromptID := "660e8400-e29b-41d4-a716-446655440000"
	answerHint := "React ✅ = 1, ❌ = Deny, or reply a number / yes / no"

	initial, err := store.ReadContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	publishDialog := func(now time.Time, dlg *RosterDialog) {
		a := Acquisition{
			ProjectID: initial.ProjectID,
			Input: Input{
				Now: now,
				Results: []NamedResult{{
					Name: "amq",
					Result: Result{
						Status:     StatusOK,
						ObservedAt: now,
						AMQ:        &AMQContext{BaseRoot: store.BaseRoot, Sessions: []SessionInfo{{Name: "s1"}}},
						Roster: []RosterEntry{
							{Session: "s1", Handle: "floor", ValidHandle: true},
							{Session: "s1", Handle: "lead", ValidHandle: true},
							{Session: "s1", Handle: "worker", ValidHandle: true, Harness: "claude", LastReadAt: opened, PresenceAt: opened, NotifierStatus: "live", Dialog: dlg},
						},
					},
				}},
			},
		}
		if err := store.Commit(context.Background(), a); err != nil {
			t.Fatal(err)
		}
		plan.Now = func() time.Time { return now }
	}
	plan.RemoteOpenDialogs = func(context.Context) ([]RemoteOpenDialog, error) {
		return []RemoteOpenDialog{
			{ID: dialogID, PromptID: promptID, Root: seatRoot, Handle: "worker", Tool: "Bash", ChannelName: "worker · demo/s1 @ host", AnswerHint: answerHint},
		}, nil
	}

	inspection := "`amq wake check --me worker --json --locate-seat --session s1`"
	wantLead := "s1/worker waits on a prompt, 15 min; inspect the seat's terminal pane: " + inspection
	wantUserRemote := `s1/worker waits on a prompt, 15 min; answer in Buzz channel "worker · demo/s1 @ host" (dialog ` + dialogID + `): ` + answerHint + `; or inspect the seat's terminal pane: ` + inspection + ` (Bash)`
	wantUserFallback := "s1/worker waits on a prompt, 15 min; inspect the seat's terminal pane: " + inspection + " (Bash)"

	// 1. Exact (root, session, handle, prompt_id) match through store.Commit -> RosterDialog -> floor -> Notify.
	publishDialog(at, &RosterDialog{
		State: "open", OpenedAt: opened.Format(time.RFC3339), Harness: "claude", What: "Bash", PromptID: promptID,
	})
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("notify matched: %v, %v", report.Err, report.NoticeErr)
	}
	var got []string
	for _, call := range runner.calls {
		got = append(got, call.argv[5]+" "+call.body)
	}
	if !slices.Equal(got, []string{"lead " + wantLead, "user " + wantUserRemote}) {
		t.Fatalf("matched got = %q\nwant = %q", got, []string{"lead " + wantLead, "user " + wantUserRemote})
	}

	// 2. Missing marker ID with ONE different posted Bash dialog on the same seat
	// must NOT guess — user keeps locate-seat.
	opened2 := opened.Add(time.Second)
	publishDialog(at.Add(time.Second), &RosterDialog{
		State: "open", OpenedAt: opened2.Format(time.RFC3339), Harness: "claude", What: "Bash",
	})
	before := len(runner.calls)
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("notify missing id: %v, %v", report.Err, report.NoticeErr)
	}
	got = nil
	for _, call := range runner.calls[before:] {
		got = append(got, call.argv[5]+" "+call.body)
	}
	if !slices.Equal(got, []string{"lead " + wantLead, "user " + wantUserFallback}) {
		t.Fatalf("missing-id got = %q\nwant = %q", got, []string{"lead " + wantLead, "user " + wantUserFallback})
	}

	// 3. Mismatched marker prompt_id with ONE posted Bash dialog on the same seat
	// must keep locate-seat.
	opened3 := opened.Add(2 * time.Second)
	publishDialog(at.Add(2*time.Second), &RosterDialog{
		State: "open", OpenedAt: opened3.Format(time.RFC3339), Harness: "claude", What: "Bash", PromptID: otherPromptID,
	})
	before = len(runner.calls)
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("notify mismatched id: %v, %v", report.Err, report.NoticeErr)
	}
	got = nil
	for _, call := range runner.calls[before:] {
		got = append(got, call.argv[5]+" "+call.body)
	}
	if !slices.Equal(got, []string{"lead " + wantLead, "user " + wantUserFallback}) {
		t.Fatalf("mismatched-id got = %q\nwant = %q", got, []string{"lead " + wantLead, "user " + wantUserFallback})
	}
}

func TestNotifyReadyWorkIncidents(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true})
	since := time.Date(2026, time.November, 30, 0, 0, 0, 0, time.UTC)
	model := Model{Schema: Schema,
		Columns:  []ColumnView{{ID: "todo", Cards: []Card{{ID: "ready", Title: "Ready card", Stage: StageReady, StageSince: since}}}},
		Stations: []Station{{Session: "s1", Handle: "worker", State: StationQuiet, WorkMeasured: true, EvidenceAt: since, Now: []string{"ready"}}},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	at := since.Add(15*time.Minute + 30*time.Second)
	plan.Now = func() time.Time { return at }
	report := Notify(context.Background(), plan)
	want := "You have ready work that you did not start for 15 min: Ready card. Start it now, or tell the lead in one line why not."
	if len(report.Problems) != 1 || len(r.calls) != 1 || r.calls[0].argv[5] != "worker" || r.calls[0].body != want || report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("first stage = %+v, %+v, %v, %v", report.Problems, r.calls, report.Err, report.NoticeErr)
	}
	at = at.Add(7*time.Minute + 30*time.Second)
	if report := Notify(context.Background(), plan); len(r.calls) != 1 || report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("same incident resent = %+v", r.calls)
	}
	at = at.Add(7*time.Minute + 31*time.Second)
	report = Notify(context.Background(), plan)
	if len(r.calls) != 2 || r.calls[1].argv[5] != "lead" || r.calls[1].body != report.Problems[0].Text || report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("escalation = %+v, %+v, %v, %v", r.calls, report.Problems, report.Err, report.NoticeErr)
	}
}

func TestNotifyReadyEscalationWaitsOneGraceAfterSeatNotice(t *testing.T) {
	// x36b.26: 2026-11-30 field cases rang builder, builder4 and builder2 plus the
	// lead in one pass because already-old work bypassed the seat's head start.
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true})
	since := time.Date(2026, time.November, 30, 0, 0, 0, 0, time.UTC)
	model := Model{Schema: Schema,
		Columns:  []ColumnView{{ID: "todo", Cards: []Card{{ID: "ready", Title: "Ready card", Stage: StageReady, StageSince: since}}}},
		Stations: []Station{{Session: "s1", Handle: "worker", State: StationQuiet, WorkMeasured: true, EvidenceAt: since, Now: []string{"ready"}}},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	at := since.Add(3 * time.Hour)
	plan.Now = func() time.Time { return at }
	if report := Notify(context.Background(), plan); len(r.calls) != 1 || r.calls[0].argv[5] != "worker" || report.NoticeErr != nil {
		t.Fatalf("already-old work must notify only the seat first: %+v %v", r.calls, report.NoticeErr)
	}
	at = at.Add(plan.Config.ReadyGrace / 2)
	if report := Notify(context.Background(), plan); len(r.calls) != 1 || report.NoticeErr != nil {
		t.Fatalf("lead notified before a grace after seat contact: %+v %v", r.calls, report.NoticeErr)
	}
	at = at.Add(plan.Config.ReadyGrace / 2)
	report := Notify(context.Background(), plan)
	if len(r.calls) != 2 || r.calls[1].argv[5] != "lead" || report.Problems[0].Text != r.calls[1].body || report.NoticeErr != nil {
		t.Fatalf("one grace after seat contact must notify the lead: %+v %v", r.calls, report.NoticeErr)
	}
}

func TestNotifyRedCIUsesBeadBuilderAndLeadFallback(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "assigned-builder", ValidHandle: true})
	owned := radarCard("1234567890123456789012345678901234567890", "", "FAILURE")
	owned.Owners = []Owner{{Kind: OwnerAgent, Handle: "assigned-builder", Session: "s1"}}
	owned.Items[0].Owner = Owner{Kind: OwnerHuman, Handle: "repo-owner"}
	for i := range owned.Items[0].Evidence {
		if owned.Items[0].Evidence[i].Field == "submittedReviews" {
			owned.Items[0].Evidence[i].Value = "1"
		}
	}
	external := radarCard("abcdefabcdefabcdefabcdefabcdefabcdefabcd", "", "FAILURE")
	external.Items = external.Items[:1]
	external.Related, external.Authority = nil, ""
	external.Items[0].Ref.ID = "github.com/demo/external#2000"
	external.Items[0].Owner = Owner{Kind: OwnerContributor, Display: "external contributor"}
	for i := range external.Items[0].Evidence {
		if external.Items[0].Evidence[i].Field == "type" {
			external.Items[0].Evidence[i].URL = "https://github.com/demo/external/pull/2000"
		}
		if external.Items[0].Evidence[i].Field == "submittedReviews" {
			external.Items[0].Evidence[i].Value = "1"
		}
	}
	model := Model{Generation: 1, Schema: Schema, Columns: []ColumnView{{Cards: []Card{owned}}}, Forge: []Card{external}}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	plan.Now = func() time.Time { return radarNow }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("radar notify: %v %v", report.Err, report.NoticeErr)
	}
	if len(r.calls) != 2 {
		t.Fatalf("red recipients = %+v", r.calls)
	}
	for _, call := range r.calls {
		switch {
		case strings.Contains(call.body, "PR #1965 on demo/project"):
			if call.argv[5] != "assigned-builder" {
				t.Fatalf("joined bead's red CI = %+v", call)
			}
		case strings.Contains(call.body, "PR #2000 on demo/external"):
			if call.argv[5] != "lead" || !strings.Contains(call.body, "demo/external/pull/2000") {
				t.Fatalf("external red CI = %+v", call)
			}
		default:
			t.Fatalf("unexpected call = %+v", call)
		}
	}
}

func TestNotifyReadsUnderItsLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := noticeStore(t)
		plan, r := noticeTestPlan(t, store)
		ctx := context.Background()
		publishNotificationNews(t, ctx, store, "prior-floor-incident")
		if report := Notify(ctx, plan); report.Err != nil || len(r.calls) != 2 {
			t.Fatalf("initial observation: %+v %v", r.calls, report.Err)
		}
		held, ok, err := lock.TryExclusive(filepath.Join(store.Dir, "notify.lock"))
		if err != nil || !ok {
			t.Fatalf("hold notifier lock: %v", err)
		}
		answer := make(chan NotifyReport, 1)
		go func() { answer <- Notify(ctx, plan) }()
		synctest.Wait()
		// This later run observes the later publication, not facts captured before
		// it queued behind the earlier caller.
		publishNotificationNews(t, ctx, store, "later-floor-incident")
		held()
		report := <-answer
		if report.Err != nil || len(report.Problems) != 2 || len(r.calls) != 4 {
			t.Fatalf("new incident pruned or missed: %+v %+v %v", r.calls, report.Problems, report.Err)
		}
	})
}

func TestNotifyIncidentDeliverySet(t *testing.T) {
	ctx := context.Background()
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	base := store.BaseRoot
	now := time.Now().UTC().Add(-time.Second)
	entry := thread.Entry{ID: "news", From: "lead", To: []string{"worker"}, Thread: "work", Subject: "first news", Kind: "todo", Created: now.Add(-time.Hour).Format(time.RFC3339), NewsBy: now.Add(-time.Minute).Format(time.RFC3339)}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	acquisition := Acquisition{ProjectID: initial.ProjectID, Input: Input{Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: now}}}}, Messages: []Message{MessageFromEntry(base, base, "", entry, evidenceDigest(raw))}, Evidence: [][]byte{raw}}
	if err := store.Commit(ctx, acquisition); err != nil {
		t.Fatal(err)
	}
	report := Notify(ctx, plan)
	if report.Err != nil {
		t.Fatal(report.Err)
	}
	if len(r.calls) != 2 || len(report.Problems) != 1 || report.Problems[0].Kind != ProblemNewsOverdue {
		t.Fatalf("initial notification: %+v %+v", r.calls, report)
	}
	for _, call := range r.calls {
		if !strings.Contains(strings.Join(call.argv, " "), " --kind status --labels floor --notify wake --subject Floor: news_overdue --body -") || call.body != report.Problems[0].Text {
			t.Fatalf("actual send: %+v", call)
		}
	}
	if report := Notify(ctx, plan); report.Err != nil || len(r.calls) != 2 {
		t.Fatalf("second run resent = %+v, %v", r.calls, report.Err)
	}
	// A stale view adds stale-only pairs and retains the current request.
	state, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.PublishedAt = time.Now().UTC().Add(-plan.Config.LivenessWindow - time.Second)
	staleData, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.writeFile("snapshot.json", staleData, 0600); err != nil {
		t.Fatal(err)
	}
	if report := Notify(ctx, plan); report.Err == nil || len(r.calls) != 4 {
		t.Fatalf("wrong stale handling: %+v %v", r.calls, report.Err)
	}
	if report := Notify(ctx, plan); report.Err == nil || len(r.calls) != 4 {
		t.Fatalf("second stale run resent stale: %+v %v", r.calls, report.Err)
	}
	delivered, err := store.readDelivered()
	newsProblem := Problem{Kind: ProblemNewsOverdue, Request: base + "#news"}
	_, leadDelivered := delivered[plan.deliveredPair(newsProblem.Incident(), "lead")]
	_, altDelivered := delivered[plan.deliveredPair(newsProblem.Incident(), "alt")]
	if err != nil || !leadDelivered || !altDelivered {
		t.Fatalf("stale pruned ongoing pairs: %+v %v", delivered, err)
	}
	state.PublishedAt = time.Now().UTC()
	freshData, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.writeFile("snapshot.json", freshData, 0600); err != nil {
		t.Fatal(err)
	}
	if report := Notify(ctx, plan); report.Err != nil || len(r.calls) != 4 {
		t.Fatalf("stale-to-fresh repeated an ongoing incident: %+v %v", r.calls, report.Err)
	}
	// A real reply settles the first request; a new request reissues delivery.
	reply := thread.Entry{ID: "reply", From: "worker", To: []string{"lead"}, Thread: "work", Subject: "started", Kind: "status", Created: now.Format(time.RFC3339), Refs: []string{"news"}}
	rawReply, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	acquisition.Messages = append(acquisition.Messages, MessageFromEntry(base, base, "", reply, evidenceDigest(rawReply)))
	acquisition.Evidence = append(acquisition.Evidence, rawReply)
	if err := store.Commit(ctx, acquisition); err != nil {
		t.Fatal(err)
	}
	if report := Notify(ctx, plan); report.Err != nil || len(r.calls) != 4 {
		t.Fatalf("answer did not settle: %+v %v", r.calls, report.Err)
	}
	fresh := thread.Entry{ID: "fresh-news", From: "lead", To: []string{"worker"}, Thread: "another", Subject: "next work", Kind: "todo", Created: now.Format(time.RFC3339), NewsBy: now.Add(-time.Minute).Format(time.RFC3339)}
	rawFresh, err := json.Marshal(fresh)
	if err != nil {
		t.Fatal(err)
	}
	acquisition.Messages = append(acquisition.Messages, MessageFromEntry(base, base, "", fresh, evidenceDigest(rawFresh)))
	acquisition.Evidence = append(acquisition.Evidence, rawFresh)
	if err := store.Commit(ctx, acquisition); err != nil {
		t.Fatal(err)
	}
	if report := Notify(ctx, plan); report.Err != nil || len(r.calls) != 6 {
		t.Fatalf("recurring incident not sent: %+v %v", r.calls, report.Err)
	}
}

// Two account keys alternated on the floor and the same named login alerted
// again at 90 and 91 percent before its weekly reset.
func TestNotifyNearCapOncePerAccountAndReset(t *testing.T) {
	plan, runner := noticeTestPlan(t, noticeStore(t))
	plan.Recipients = []string{"lead"}
	now := time.Date(2026, 12, 10, 8, 25, 0, 0, time.UTC)
	reset := now.Add(3 * 24 * time.Hour)
	const named, home = "anthropic:12345678", "anthropic@/example/claude"
	plan.Now = func() time.Time { return now }
	var account string
	var percent float64
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		return withTestLabelKeyModel(Model{GeneratedAt: at, PublishedAt: at, Usage: &UsageView{Accounts: []AccountUsage{{
			Key: account, Active: true, Limits: []usage.Limit{{Kind: "window", Name: "weekly", WindowMinutes: 10080, AsOf: at, UsedPercent: &percent, ResetsAt: &reset}},
		}}}})
	}
	observe := func(key string, used float64, want int) {
		t.Helper()
		account, percent = key, used
		report := Notify(t.Context(), plan)
		if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != want {
			t.Fatalf("account %s, %.0f%%: got %d notices, want %d (check %v, send %v)", key, used, len(runner.calls), want, report.Err, report.NoticeErr)
		}
		now = now.Add(time.Minute)
	}
	observe(named, 90, 1)
	observe(home, 90, 2)
	observe(named, 90, 2)
	reset = reset.Add(time.Second)
	observe(named, 91, 2)
	now = reset
	reset = reset.Add(7 * 24 * time.Hour)
	observe(named, 90, 3)
}

func TestNotifyDedupOfChangingProblemText(t *testing.T) {
	plan := NotifyPlan{Session: "s1"}
	base := Problem{Kind: ProblemSeatAtLimit, Session: "s1", Handle: "lead", CardID: "one", Text: "old"}
	changed := base
	changed.CardID, changed.Text = "two", "a different example"
	seen := map[deliveredEntry]time.Time{plan.deliveredPair(base.Incident(), "lead"): {}}
	if _, deliveredAt := seen[plan.deliveredPair(changed.Incident(), "lead")]; !deliveredAt {
		t.Fatal("changing the example card creates a fictitious new delivery")
	}
}

func TestNotifyReadErrorRetainsDeliveredPairs(t *testing.T) {
	ctx := context.Background()
	plan, r := noticeTestPlan(t, noticeStore(t))
	pairs := deliveredSet{Sent: []deliveredEntry{plan.deliveredPair((Problem{Kind: ProblemBoardStale}).Incident(), "lead"), plan.deliveredPair((Problem{Kind: ProblemBoardStale}).Incident(), "alt")}}
	if err := plan.Store.writeDelivered(map[deliveredEntry]time.Time{pairs.Sent[0]: {}, pairs.Sent[1]: {}}, nil); err != nil {
		t.Fatal(err)
	}
	state, err := plan.Store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.PublishedAt = time.Now().UTC()
	state.Generation++
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	doc["tasks"] = "wrong type"
	data, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Store.writeFile("snapshot.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	report := Notify(ctx, plan)
	if report.Err == nil || report.Evaluated || len(r.calls) != 0 {
		t.Fatalf("partial state generated a report: %+v %v", r.calls, report.Err)
	}
	delivered, err := plan.Store.readDelivered()
	if err != nil || len(delivered) != 2 {
		t.Fatalf("read error pruned pairs: %+v %v", delivered, err)
	}
}

// Regression (bs6a): a floor notification pass whose snapshot read times out
// (e.g. right after the watcher publishes) must not report board_stale. The
// timeout is surfaced for the watch log, delivered pairs are retained, and no
// board_stale problem reaches the lead. Genuine staleness still reports
// board_stale; only the timeout path changes.
func TestNotifyReadTimeoutIsNotBoardStale(t *testing.T) {
	plan, r := noticeTestPlan(t, noticeStore(t))
	// A retained board_stale pair proves the timeout does not prune the ledger.
	pair := plan.deliveredPair((Problem{Kind: ProblemBoardStale}).Incident(), "lead")
	if err := plan.Store.writeDelivered(map[deliveredEntry]time.Time{pair: {}}, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	report := Notify(ctx, plan)
	if report.Err == nil {
		t.Fatalf("timeout not surfaced in report.Err: %+v", report)
	}
	if !errors.Is(report.Err, context.DeadlineExceeded) {
		t.Fatalf("report.Err = %v, want context deadline exceeded", report.Err)
	}
	if report.Evaluated {
		t.Fatalf("timed-out pass must not be evaluated: %+v", report)
	}
	for _, p := range report.Problems {
		if p.Kind == ProblemBoardStale {
			t.Fatalf("timeout produced board_stale: %+v", report.Problems)
		}
	}
	if len(r.calls) != 0 {
		t.Fatalf("timeout notified a recipient: %+v", r.calls)
	}
	delivered, err := plan.Store.readDelivered()
	if err != nil || len(delivered) != 1 {
		t.Fatalf("timeout pruned delivered pairs: %+v %v", delivered, err)
	}
}

// Regression (bs6a): a transient read timeout stays silent, but consecutive
// read timeouts that persist past cfg.StaleAfter must report board_stale
// (read_timeout) instead of staying dark forever on a stuck store. The
// delivered ledger deduplicates the alert: a failed send is retried, a
// delivered alert is not repeated, and a clean read resets the streak.
func TestNotifySustainedReadTimeoutReportsBoardStale(t *testing.T) {
	plan, r := noticeTestPlan(t, noticeStore(t))
	plan.Obligations = NewObligationState()
	// A controllable clock so the streak can be advanced past StaleAfter.
	base := time.Date(2026, time.December, 12, 10, 0, 0, 0, time.UTC)
	now := base
	plan.Now = func() time.Time { return now }

	run := func() NotifyReport {
		// Force a read timeout while keeping the controlled clock: the read
		// context deadline is already in the past.
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		return Notify(ctx, plan)
	}
	// board_stale is delivered, not exposed in report.Problems (which is nil on
	// a timed-out pass), so assert on the actual notification bodies.
	boardStaleCalls := func() int {
		n := 0
		for _, c := range r.calls {
			if strings.Contains(c.body, "read_timeout") {
				n++
			}
		}
		return n
	}

	// Pass 1: streak starts. Within the stale bound, no board_stale.
	rep := run()
	if !errors.Is(rep.Err, context.DeadlineExceeded) {
		t.Fatalf("pass1 Err = %v, want deadline exceeded", rep.Err)
	}
	if boardStaleCalls() != 0 || len(r.calls) != 0 {
		t.Fatalf("pass1 within stale age alerted: calls=%+v", r.calls)
	}

	// Advance within the stale bound: still silent.
	now = base.Add(plan.Config.StaleAfter / 2)
	run()
	if boardStaleCalls() != 0 || len(r.calls) != 0 {
		t.Fatalf("pass2 within stale age alerted: calls=%+v", r.calls)
	}

	// Pass 3 past StaleAfter with the lead send failing: both sends are
	// attempted, but only alt's success is recorded in the delivered ledger, so
	// the failed lead send retries on a later pass.
	now = base.Add(plan.Config.StaleAfter + time.Minute)
	r.failTo = "lead"
	run()
	if boardStaleCalls() != 2 {
		t.Fatalf("pass3 did not attempt board_stale to both recipients: calls=%+v", r.calls)
	}
	delivered, err := plan.Store.readDelivered()
	if err != nil {
		t.Fatal(err)
	}
	leadPair := plan.deliveredPair((Problem{Kind: ProblemBoardStale}).Incident(), "lead")
	altPair := plan.deliveredPair((Problem{Kind: ProblemBoardStale}).Incident(), "alt")
	if _, ok := delivered[leadPair]; ok {
		t.Fatalf("failed lead send was recorded as delivered: %+v", delivered)
	}
	if _, ok := delivered[altPair]; !ok {
		t.Fatalf("successful alt send was not recorded: %+v", delivered)
	}

	// Pass 4 past the bound with the send recovered: only the failed lead send
	// is retried (alt is already delivered and suppressed by the ledger).
	now = base.Add(plan.Config.StaleAfter + 2*time.Minute)
	r.failTo = ""
	run()
	if boardStaleCalls() != 3 {
		t.Fatalf("pass4 did not retry exactly the failed lead send: calls=%+v", r.calls)
	}
	if r.calls[2].argv[5] != "lead" {
		t.Fatalf("pass4 retried %q, want lead: %+v", r.calls[2].argv[5], r.calls)
	}

	// Pass 5 past the bound: both delivered, so no new alert.
	now = base.Add(plan.Config.StaleAfter + 3*time.Minute)
	run()
	if boardStaleCalls() != 3 || len(r.calls) != 3 {
		t.Fatalf("pass5 re-alerted after delivery: calls=%+v", r.calls)
	}

	// A clean read resets the streak.
	Notify(context.Background(), plan)
	if !plan.Obligations.readTimeoutSince.IsZero() {
		t.Fatalf("clean read did not reset the timeout streak: since=%v", plan.Obligations.readTimeoutSince)
	}
}

func TestNotifyLedgerErrorRetainsProjection(t *testing.T) {
	plan, r := noticeTestPlan(t, noticeStore(t))
	if err := os.WriteFile(filepath.Join(plan.Store.Dir, "floor-notices.json"), []byte("bad ledger"), 0600); err != nil {
		t.Fatal(err)
	}
	report := Notify(context.Background(), plan)
	if !report.Evaluated || report.Err != nil || report.NoticeErr == nil || len(r.calls) != 0 {
		t.Fatalf("ledger failure replaced or hid evaluation: %+v %v", r.calls, report.Err)
	}
}

func TestNotifyAbsentStoreDoesNotBlockInitialization(t *testing.T) {
	ctx := context.Background()
	plan, r := noticeTestPlan(t, noticeStore(t))
	if err := os.RemoveAll(plan.Store.Dir); err != nil {
		t.Fatal(err)
	}
	report := Notify(ctx, plan)
	if report.Err == nil || report.NoticeErr != nil || len(r.calls) != 0 {
		t.Fatalf("uninitialized board notified: %+v %+v", report.Err, r.calls)
	}
	_, ordinaryErr := plan.Store.ReadContext(ctx)
	if ordinaryErr == nil || report.Err.Error() != ordinaryErr.Error() {
		t.Fatalf("no-board error differs from plain check: %v / %v", report.Err, ordinaryErr)
	}
	if err := plan.Store.Init(ctx); err != nil {
		t.Fatal(err)
	}
}

// Review finding: the no-recipient floor test bypassed Snapshot.ProjectCheck with a hand-written model.
func TestNotifyWithoutRecipientsDoesNotDeliver(t *testing.T) {
	plan, runner := noticeTestPlan(t, noticeStore(t))
	plan.Recipients = nil
	publishNotificationNews(t, t.Context(), plan.Store, "digest-only")
	report := Notify(t.Context(), plan)
	if !report.Evaluated || len(report.Problems) == 0 || len(runner.calls) != 0 {
		t.Fatalf("evaluate-only report = %+v, calls = %+v", report, runner.calls)
	}
	plan.Recipients = []string{"alt"}
	if report := Notify(t.Context(), plan); len(runner.calls) == 0 {
		t.Fatalf("ordinary floor control sent nothing: %+v", report)
	}
}

// Review finding: PR #2869 review: an evaluate-only floor pass dropped the snapshot read error.
func TestNotifyWithoutRecipientsReportsReadError(t *testing.T) {
	plan, runner := noticeTestPlan(t, noticeStore(t))
	plan.Recipients = nil
	if err := os.Remove(filepath.Join(plan.Store.Dir, "snapshot.json")); err != nil {
		t.Fatal(err)
	}
	report := Notify(t.Context(), plan)
	if report.Err == nil || report.Evaluated || len(runner.calls) != 0 {
		t.Fatalf("evaluate-only read error = %v, evaluated = %t, calls = %+v", report.Err, report.Evaluated, runner.calls)
	}
}

func TestNotifyRetriesOnlyFailedRecipientAndScopesSessions(t *testing.T) {
	plan, r := noticeTestPlan(t, noticeStore(t))
	publishNotificationNews(t, context.Background(), plan.Store, "request-retry")
	r.failTo = "lead"
	if report := Notify(context.Background(), plan); !report.Evaluated || report.Err != nil || report.NoticeErr == nil || len(r.calls) != 2 {
		t.Fatalf("delivery failure hid a valid observation: %+v %v", r.calls, report)
	}
	r.failTo = ""
	other := plan
	other.Session, other.Roster = "s2", []RosterEntry{{Session: "s2", Handle: "floor", ValidHandle: true}, {Session: "s2", Handle: "lead", ValidHandle: true}, {Session: "s2", Handle: "alt", ValidHandle: true}}
	if report := Notify(context.Background(), other); report.Err != nil || len(r.calls) != 4 {
		t.Fatalf("other-root pair was wrongly suppressed: %+v %v", r.calls, report.Err)
	}
	if report := Notify(context.Background(), plan); report.Err != nil || len(r.calls) != 5 || r.calls[4].argv[5] != "lead" {
		t.Fatalf("retry was not independently recorded: %+v %v", r.calls, report.Err)
	}
	delivered, err := plan.Store.readDelivered()
	if err != nil || len(delivered) != 4 {
		t.Fatalf("session entries pruned or missing: %+v %v", delivered, err)
	}
}

func TestNotifyBeforeSend(t *testing.T) {
	for _, row := range []struct{ name, sender, recipient, session string }{
		{"unknown sender", "worker", "lead", "s1"}, {"unknown recipient", "floor", "worker", "s1"}, {"same handle", "floor", "floor", "s1"}, {"wrong session", "floor", "lead", "s2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan, r := noticeTestPlan(t, noticeStore(t))
			plan.Sender, plan.Recipients, plan.Session = row.sender, []string{row.recipient}, row.session
			if report := Notify(context.Background(), plan); report.Err == nil || len(r.calls) != 0 {
				t.Fatalf("invalid route delivered before refusal: %+v", r.calls)
			}
		})
	}
}

// Peer review 2026-11-29: an already-delivered notice with no change
// must not rewrite its ledger on another quiet pass.
func TestUnchangedNoticeLedgerIsNotRewritten(t *testing.T) {
	store := noticeStore(t)
	plan, _ := noticeTestPlan(t, store)
	start := time.Date(2026, time.November, 29, 10, 0, 0, 0, time.UTC)
	amq := Result{Status: StatusOK, ObservedAt: start, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: store.BaseRoot}}}, Roster: []RosterEntry{
		{Session: "s1", Handle: "floor", ValidHandle: true, Counted: true, UnreadCount: 1, OldestUnreadAgeSeconds: 301, EligibleCount: 1, OldestEligibleUnreadAgeSeconds: 301, LastReadAt: start.Add(-time.Hour), PresenceSource: "notifier_live"},
		{Session: "s1", Handle: "lead", ValidHandle: true, Counted: true},
		{Session: "s1", Handle: "alt", ValidHandle: true, Counted: true},
	}}
	initial, err := store.ReadContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	state, err := store.CommitState(context.Background(), Acquisition{ProjectID: initial.ProjectID, Input: Input{Config: plan.Config, Now: start, Results: []NamedResult{{Name: "amq", Result: amq}}}})
	if err != nil {
		t.Fatal(err)
	}
	plan.Published = &state
	plan.Now = func() time.Time { return start.Add(31 * time.Minute) }
	report := Notify(context.Background(), plan)
	if report.NoticeErr != nil {
		t.Fatal(report.NoticeErr)
	}
	if state.Generation == 0 {
		t.Fatal("no published generation")
	}
	if report.NoticeErr != nil {
		t.Fatal(report.NoticeErr)
	}
	ledger := filepath.Join(store.Dir, "floor-notices.json")
	before, err := os.Stat(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if report := Notify(context.Background(), plan); report.NoticeErr != nil {
		t.Fatal(report.NoticeErr)
	}
	after, err := os.Stat(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("unchanged notice ledger was rewritten: %s -> %s", before.ModTime(), after.ModTime())
	}
}

func TestNotifyReadyFallbackUsesProblemRead(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	// worker is NOT in plan.Roster (no eligible owing seat) -> must fall back to lead with lead's problem.Text!
	since := time.Date(2026, time.November, 30, 0, 0, 0, 0, time.UTC)
	model := Model{Schema: Schema,
		Columns:  []ColumnView{{ID: "todo", Cards: []Card{{ID: "ready", Title: "Ready card", Stage: StageReady, StageSince: since}}}},
		Stations: []Station{{Session: "s1", Handle: "worker", State: StationQuiet, WorkMeasured: true, EvidenceAt: since, Now: []string{"ready"}}},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	at := since.Add(16 * time.Minute)
	plan.Now = func() time.Time { return at }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 1 {
		t.Fatalf("unexpected notify result: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}
	if r.calls[0].argv[5] != "lead" {
		t.Fatalf("recipient = %q, want lead", r.calls[0].argv[5])
	}
	if strings.HasPrefix(r.calls[0].body, "You have ready work") {
		t.Fatalf("fallback sent seat-addressed body to lead: %q (want problem.Text %q)", r.calls[0].body, report.Problems[0].Text)
	}
}

func TestNotifyReadySeatBodyUsesActualAge(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true})
	since := time.Date(2026, time.November, 30, 0, 0, 0, 0, time.UTC)
	model := Model{Schema: Schema,
		Columns:  []ColumnView{{ID: "todo", Cards: []Card{{ID: "ready", Title: "Ready card", Stage: StageReady, StageSince: since}}}},
		Stations: []Station{{Session: "s1", Handle: "worker", State: StationQuiet, WorkMeasured: true, EvidenceAt: since, Now: []string{"ready"}}},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	// First pass sees the card at 25 min unstarted (> 15 min ReadyGrace).
	at := since.Add(25 * time.Minute)
	plan.Now = func() time.Time { return at }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 1 {
		t.Fatalf("unexpected notify result: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}
	if !strings.Contains(r.calls[0].body, "25 min") {
		t.Fatalf("seat body hardcoded ReadyGrace instead of real 25 min duration: %q", r.calls[0].body)
	}
}

func TestNotifyReadyRefusesAmbiguousBaseHandle(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	// Base root session ("") with a shared handle ("worker" in 2 sessions: HandleSessions=2).
	plan.Session = ""
	plan.Recipients = []string{"lead"}
	plan.Roster = []RosterEntry{
		{Session: "", Handle: "floor", ValidHandle: true},
		{Session: "", Handle: "lead", ValidHandle: true},
		{Session: "", Handle: "worker", ValidHandle: true},
	}
	since := time.Date(2026, time.November, 30, 0, 0, 0, 0, time.UTC)
	model := Model{Schema: Schema,
		Columns: []ColumnView{{ID: "todo", Cards: []Card{{ID: "ready", Title: "Ready card", Stage: StageReady, StageSince: since}}}},
		Stations: []Station{
			{Session: "s1", Handle: "worker", HandleSessions: 2, State: StationQuiet, WorkMeasured: true, EvidenceAt: since, Now: []string{"ready"}},
		},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	at := since.Add(16 * time.Minute)
	plan.Now = func() time.Time { return at }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 1 {
		t.Fatalf("unexpected notify result: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}
	if r.calls[0].argv[5] != "lead" {
		t.Fatalf("HandleSessions=2 problem from s1 routed to base-root %q instead of lead (ambiguous session cleared to \"\")", r.calls[0].argv[5])
	}
}

func TestNotifyReadyDeduplicatedStationKeepsPriorCard(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "alice", ValidHandle: true})
	since := time.Date(2026, time.November, 30, 0, 0, 0, 0, time.UTC)
	model := Model{Schema: Schema,
		Columns: []ColumnView{{ID: "todo", Cards: []Card{
			{ID: "bob-card", Title: "Bob card", Stage: StageReady, StageSince: since.Add(-10 * time.Minute)},
			{ID: "alice-card", Title: "Alice card", Stage: StageReady, StageSince: since},
		}}},
		Stations: []Station{
			{Session: "s1", Handle: "bob", HandleSessions: 2, State: StationQuiet, WorkMeasured: true, EvidenceAt: since, Now: []string{"bob-card"}},
			{Session: "s1", Handle: "alice", HandleSessions: 0, State: StationQuiet, WorkMeasured: true, EvidenceAt: since, Now: []string{"alice-card"}},
			{Session: "s2", Handle: "bob", HandleSessions: 2, State: StationQuiet, WorkMeasured: true, EvidenceAt: since, Now: []string{"bob-card"}},
		},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	at := since.Add(16 * time.Minute)
	plan.Now = func() time.Time { return at }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("notify error: %v %v", report.Err, report.NoticeErr)
	}
	for _, call := range r.calls {
		if call.argv[5] == "alice" && !strings.Contains(call.body, "Alice card") {
			t.Fatalf("Finding: deduped s2/bob station overwrote alice's readyTitle/readyWait: alice got %q", call.body)
		}
	}
}

func TestNotifyIdleSeatReadyWorkNudgesSeatBeforeLead(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.PullWork = func(context.Context) (string, string, error) { return "lead", "demo-r2", nil }
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	now := time.Date(2026, time.December, 8, 20, 0, 0, 0, time.UTC)
	dbPath := "/tmp/demo-beads/beads.db"
	item := Item{Ref: Ref{Kind: RefBead, ID: "demo-r2"}, Namespace: dbPath}
	claim, _ := ClaimBeadProject(t.TempDir(), "", item, dbPath, map[string]string{"demo-r2": "open"})
	card := Card{
		ID:      "bead:demo-r2",
		Title:   "Ship pull loop",
		Column:  ColumnUnclaimed,
		Stage:   StageBacklog,
		Items:   []Item{{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-r2"}, State: StateOpenUnowned}},
		Actions: []Action{claim},
	}
	model := Model{
		Schema:  Schema,
		Sources: []SourceView{{Name: "beads", Status: StatusOK}},
		Columns: []ColumnView{{ID: ColumnUnclaimed, Cards: []Card{card}}},
		Stations: []Station{
			{Session: "s1", Handle: "lead", State: StationQuiet, Counted: true, Wake: StationWake{Live: true}},
			{Session: "s1", Handle: "builder", State: StationQuiet, Counted: true, Wake: StationWake{Live: true}},
		},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	plan.Now = func() time.Time { return now }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 1 {
		t.Fatalf("first pass: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}
	if r.calls[0].argv[5] != "builder" || r.calls[0].body != "run amq dispatch next" {
		t.Fatalf("seat nudge = to=%q body=%q", r.calls[0].argv[5], r.calls[0].body)
	}
	// An unreadable live queue must not masquerade as an empty queue and
	// escalate to the lead. Preserve the seat delivery for the next healthy pass.
	plan.Now = func() time.Time { return now.Add(plan.Config.ReadyGrace) }
	pullErr := errors.New("bd ready timed out")
	plan.PullWork = func(context.Context) (string, string, error) { return "", "", pullErr }
	report = Notify(context.Background(), plan)
	if report.Err != nil || !errors.Is(report.NoticeErr, pullErr) || len(r.calls) != 1 {
		t.Fatalf("unreadable queue: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}
	// After ReadyGrace with no claim, escalate once to the lead.
	plan.PullWork = func(context.Context) (string, string, error) { return "lead", "demo-r2", nil }
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 2 || r.calls[1].argv[5] != "lead" {
		t.Fatalf("escalation pass: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}
	if !strings.Contains(r.calls[1].body, "`amq dispatch next`") || strings.Contains(r.calls[1].body, "--claim") {
		t.Fatalf("configured lead escalation body = %q", r.calls[1].body)
	}
}

func TestNotifyIdleSeatReadyWorkUsesDispatchWithoutPull(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.DispatchNext = true
	plan.Recipients = []string{"lead"}
	// Lead configured, but not eligible for a direct pull under this roster:
	// the lead-facing raw Check remedy must still select coordinated dispatch.
	plan.PullWork = func(context.Context) (string, string, error) { return "", "", nil }
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	now := time.Date(2026, time.December, 8, 20, 0, 0, 0, time.UTC)
	dbPath := "/tmp/demo-beads/beads.db"
	item := Item{Ref: Ref{Kind: RefBead, ID: "demo-r2"}, Namespace: dbPath}
	claim, _ := ClaimBeadProject(t.TempDir(), "", item, dbPath, map[string]string{"demo-r2": "open"})
	card := Card{
		ID:      "bead:demo-r2",
		Title:   "Ship pull loop",
		Column:  ColumnUnclaimed,
		Stage:   StageBacklog,
		Items:   []Item{{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-r2"}, State: StateOpenUnowned}},
		Actions: []Action{claim},
	}
	model := Model{
		Schema:  Schema,
		Sources: []SourceView{{Name: "beads", Status: StatusOK}},
		Columns: []ColumnView{{ID: ColumnUnclaimed, Cards: []Card{card}}},
		Stations: []Station{
			{Session: "s1", Handle: "lead", State: StationWorking, WorkMeasured: true, EvidenceAt: now, Wake: StationWake{Live: true}},
			{Session: "s1", Handle: "builder", State: StationQuiet, Counted: true, Wake: StationWake{Live: true}},
		},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	plan.Now = func() time.Time { return now }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 1 {
		t.Fatalf("first pass: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}
	if len(report.Problems) != 1 || r.calls[0].argv[5] != "lead" || !strings.Contains(report.Problems[0].Text, "Run `amq dispatch next`") || strings.Contains(report.Problems[0].Text, "--claim") || strings.Contains(report.Problems[0].Text, dbPath) {
		t.Fatalf("configured non-pullable remedy = to=%q body=%q problems=%+v", r.calls[0].argv[5], r.calls[0].body, report.Problems)
	}
	// After ReadyGrace without a successful pull, the same configured incident
	// must not repeat the lead's supported remedy.
	plan.Now = func() time.Time { return now.Add(plan.Config.ReadyGrace) }
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 1 {
		t.Fatalf("non-pullable escalation must not repeat: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}
	if !strings.Contains(r.calls[0].body, "`amq dispatch next`") || strings.Contains(r.calls[0].body, "--claim") || strings.Contains(r.calls[0].body, dbPath) {
		t.Fatalf("lead notice leaked a local tracker claim: %q", r.calls[0].body)
	}
}

func TestNotifySeatSilentOnWorkNudgesSeatThenEscalatesToLead(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	now := time.Date(2026, time.December, 8, 21, 30, 0, 0, time.UTC)
	st := Station{
		Session: "s1", Handle: "builder", State: StationQuiet, Counted: true,
		EvidenceAt: now.Add(-48 * time.Minute),
		lastReadAt: now.Add(-48 * time.Minute),
		Wake:       StationWake{Live: true},
	}
	model := Model{
		Schema:   Schema,
		openWork: []openWorkAsk{{Key: "/q/base#2026-12-08T20-00-00.000Z_pid1_aaaaaaaa", Kind: "todo", Subject: "Finish silence check", Owner: Participant{Session: "s1", Handle: "builder"}, Opened: now.Add(-48 * time.Minute)}},
		Stations: []Station{st},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}

	// rqu8: after a service gap the floor gives the quiet seat one live pass.
	plan.Now = func() time.Time { return now.Add(-time.Minute) }
	plan.AfterServiceGap = true
	afterGap := Notify(context.Background(), plan)
	if afterGap.Err != nil || afterGap.NoticeErr != nil || len(r.calls) != 0 {
		t.Fatalf("first pass after gap: sends=%d err=%v noticeErr=%v", len(r.calls), afterGap.Err, afterGap.NoticeErr)
	}
	plan.AfterServiceGap = false

	// First pass nudges the silent seat directly once.
	plan.Now = func() time.Time { return now }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 1 {
		t.Fatalf("first pass: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}
	if r.calls[0].argv[5] != "builder" || !strings.Contains(r.calls[0].body, "Finish silence check") {
		t.Fatalf("seat nudge = to=%q body=%q", r.calls[0].argv[5], r.calls[0].body)
	}

	// While the nudge sits unread in the seat's inbox before ReadyGrace,
	// silence stays active without re-nudging or escalating early.
	model.Stations[0].Unread = 1
	model.Stations[0].Eligible = 1
	model.Stations[0].eligibleArrived = now
	plan.Now = func() time.Time { return now.Add(plan.Config.ReadyGrace - time.Minute) }
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 1 {
		t.Fatalf("mid-grace pass: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}

	// Once ReadyGrace passes with the seat still silent, escalate once to lead.
	plan.Now = func() time.Time { return now.Add(plan.Config.ReadyGrace) }
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 3 || r.calls[1].argv[5] != "lead" || r.calls[2].argv[5] != reservedHuman {
		t.Fatalf("escalation pass: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}
	if !strings.Contains(r.calls[1].body, "s1/builder holds open todo") {
		t.Fatalf("lead escalation body = %q", r.calls[1].body)
	}

	// yviz: a failed AMQ read hid the silent seat for one pass and the
	// next successful pass delivered its original nudge a second time.
	model.Stations = nil
	model.Sources = []SourceView{{Name: "amq", ReadFailed: true}}
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(report.Problems) != 1 || report.Problems[0].Kind != ProblemSourceFailed || len(r.calls) != 4 {
		t.Fatalf("source failure pass: %+v, calls=%+v", report.Problems, r.calls)
	}
	model.Stations = []Station{st}
	model.Sources = nil
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(report.Problems) != 1 || report.Problems[0].Kind != ProblemSeatSilentOnWork || len(r.calls) != 4 {
		t.Fatalf("ongoing silence after recovery: %+v, calls=%+v", report.Problems, r.calls)
	}
}

// agent-message-queue-zdsr: stale unread work with no seat activity must
// reach the owner when the harness marker expired before the floor saw it.
func TestNotifySeatSilentOnWorkEscalatesToOwner(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	now := time.Date(2026, time.December, 12, 6, 1, 0, 0, time.UTC)
	model := Model{
		Stations: []Station{{
			Session: "s1", Handle: "builder", Counted: true, State: StationQuiet,
			EvidenceAt: now.Add(-6 * time.Hour), WorkActivity: now.Add(-6 * time.Hour), WorkMeasured: true,
			lastReadAt: now.Add(-6 * time.Hour), Wake: StationWake{Live: true},
		}},
		openWork: []openWorkAsk{{Key: "request", Kind: "todo", Subject: "stale unread work", Owner: Participant{Session: "s1", Handle: "builder"}, Opened: now.Add(-6 * time.Hour)}},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	plan.Now = func() time.Time { return now }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 {
		t.Fatalf("first nudge: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	plan.Now = func() time.Time { return now.Add(plan.Config.ReadyGrace) }
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("escalation: err=%v notice=%v", report.Err, report.NoticeErr)
	}
	var recipients []string
	for _, call := range runner.calls {
		recipients = append(recipients, call.argv[5])
	}
	if !slices.Contains(recipients, reservedHuman) {
		t.Fatalf("stale unread escalation recipients = %v, want owner", recipients)
	}
}

func TestNotifySilentRequestMigratesLegacyIncidentWithRawKey(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	now := time.Date(2026, time.December, 10, 2, 19, 0, 0, time.UTC)
	const key = "/q/base#2026-12-10T00-00-00.000Z_pid1_bbbbbbbb"
	old := deliveredEntry{Incident: `["seat_silent_on_work","s1","builder"]`, To: "builder", Session: "s1"}
	lead := old
	lead.To = "lead"
	sent := now.Add(-plan.Config.ReadyGrace)
	if err := store.writeDelivered(map[deliveredEntry]time.Time{old: sent, lead: sent}, nil); err != nil {
		t.Fatal(err)
	}
	model := Model{
		Stations: []Station{{Session: "s1", Handle: "builder", Counted: true, State: StationQuiet, EvidenceAt: now.Add(-48 * time.Minute), lastReadAt: now.Add(-48 * time.Minute), Wake: StationWake{Live: true}}},
		openWork: []openWorkAsk{{Key: key, Kind: "todo", Subject: "keep first notice", Owner: Participant{Session: "s1", Handle: "builder"}, Opened: now.Add(-48 * time.Minute)}},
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
	incident := silentRequestIncident("s1", key, "builder")
	if _, migrated := delivered[plan.deliveredPair(incident, "builder")]; !migrated {
		t.Fatalf("legacy reservation did not migrate: %+v", delivered)
	}
}

// agent-message-queue-p9dr: both seats stopped for a gateway outage and
// waited until the lead mailed them. The floor retries an eligible connection
// error, then stops when the seat's next turn clears it.
func TestNotifyRetriesModelConnectionErrorUntilNextTurn(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true})
	state := requestSnapshot()
	state.Generation, state.PublishedAt = 1, time.Date(2026, time.December, 9, 15, 35, 0, 0, time.UTC)
	seat := RosterAgent{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live"}}
	var now time.Time
	stop := ModelStop{SessionID: "seat", At: time.Date(2026, time.December, 9, 15, 35, 0, 0, time.UTC), Detail: "502 no connection", Retry: true}
	plan.Published = &state
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		m := Model{
			Generation: 1, PublishedAt: at, GeneratedAt: at,
			Roster: []RosterSession{{Session: "s1", Agents: []RosterAgent{seat}}},
		}
		attachUsage(&m)
		for i := range m.Roster[0].Agents {
			m.Roster[0].Agents[i].modelStop = stop
			m.Roster[0].Agents[i].modelError = stop.Detail
		}
		buildFloor(&m, at, DefaultConfig(), at, "")
		return m
	}
	plan.Now = func() time.Time { return now }
	now = stop.At
	for i, delay := range []time.Duration{2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 30 * time.Minute, 30 * time.Minute} {
		now = now.Add(delay)
		report := Notify(context.Background(), plan)
		if report.NoticeErr != nil || len(r.calls) != i+2 {
			t.Fatalf("retry %d: calls=%d lead=%d noticeErr=%v err=%v problems=%#v", i+1, len(r.calls)-1, 1, report.NoticeErr, report.Err, report.Problems)
		}
		// The next transcript reaches a later failed assistant event. Its new
		// timestamp must not reset this same conversation's growing backoff.
		stop.At = now
		retry := r.calls[len(r.calls)-1]
		if retry.argv[5] != "worker" || retry.argv[1] != "send" || !strings.Contains(retry.body, "Continue your current work") || !slices.Contains(retry.argv, "--notify") || retry.argv[slices.Index(retry.argv, "--notify")+1] != format.NotifyWake {
			t.Fatalf("retry argv/body = %#v %q", retry.argv, retry.body)
		}
		before := len(r.calls)
		Notify(context.Background(), plan)
		if len(r.calls) != before {
			t.Fatal("an early pass retried before the next backoff due time")
		}
	}

	plan.Recipients = []string{"alt"}
	Notify(context.Background(), plan) // prune the one-time lead notice.
	stop = ModelStop{SessionID: "seat", Completed: true}
	now = now.Add(30 * time.Minute)
	before := len(r.calls)
	Notify(context.Background(), plan)
	if len(r.calls) != before {
		t.Fatal("a completed next turn did not stop the retries")
	}
	// A conversation replacement starts a new retry lifecycle.
	stop = ModelStop{SessionID: "replacement", At: now.Add(-time.Minute), Detail: "503 service unavailable", Retry: true}
	now = now.Add(time.Minute)
	Notify(context.Background(), plan)
	if len(r.calls) != before+2 || r.calls[len(r.calls)-2].argv[5] != "alt" || r.calls[len(r.calls)-1].argv[5] != "worker" {
		t.Fatalf("replacement conversation did not start the lead notice and its own retry lifecycle: %#v", r.calls[before:])
	}
}

// During a provider outage, seats remained idle after a peer completed a turn
// because their next retry was still on the thirty-minute backoff.
func TestModelRetryUsesPeerCompletionDuringBackoff(t *testing.T) {
	plan, runner := noticeTestPlan(t, noticeStore(t))
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true})
	sent := time.Date(2026, 12, 10, 7, 5, 0, 0, time.UTC)
	key := modelRetryKey{Session: "s1", Handle: "worker", Conversation: "seat"}
	prior := modelRetry{modelRetryKey: key, Attempts: 4, SentAt: sent, ErrorAt: sent.Add(-time.Minute), Retry: true, Submitted: true}
	if err := plan.Store.writeModelRetries(map[modelRetryKey]modelRetry{key: prior}); err != nil {
		t.Fatal(err)
	}
	stop := ModelStop{SessionID: "seat", Model: "example", Detail: "HTTP 503", Retry: true, At: sent.Add(time.Second)}
	peer := ModelStop{SessionID: "peer", Model: "example", Completed: true, At: sent.Add(7 * time.Minute)}
	model := Model{Stations: []Station{{Session: "s1", Handle: "worker", ModelStop: stop}, {Session: "s1", Handle: "peer", ModelStop: peer}}}
	problems := []Problem{{Kind: ProblemSeatModelError, Session: "s1", Handle: "worker", modelStop: stop}}
	plan.Now = func() time.Time { return sent.Add(10 * time.Minute) }
	for range 2 {
		if errs := retryModelErrors(context.Background(), plan, model, problems, nil); len(errs) > 0 {
			t.Fatal(errs)
		}
	}
	if len(runner.calls) != 1 || runner.calls[0].argv[5] != "worker" {
		t.Fatalf("want one early retry for the stopped seat, got %+v", runner.calls)
	}
}

// p9dr review: intermediate rows and unavailable/in-flight evidence must
// not restart the same conversation's retry schedule at two minutes.
func TestNotifyModelRetryInFlightKeepsBackoff(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true})
	now := time.Date(2026, time.December, 9, 15, 37, 0, 0, time.UTC)
	plan.Now = func() time.Time { return now }
	key := modelRetryKey{Session: "s1", Handle: "worker", Conversation: "seat"}
	problem := Problem{Kind: ProblemSeatModelError, Session: "s1", Handle: "worker", modelStop: ModelStop{SessionID: "seat", At: now.Add(-2 * time.Minute), Detail: "HTTP 502 Bad Gateway", Retry: true}}
	model := Model{Stations: []Station{{Session: "s1", Handle: "worker", ModelStop: problem.modelStop}}}
	for _, delay := range []time.Duration{0, 4 * time.Minute} {
		now = now.Add(delay)
		problem.modelStop.At = now.Add(-2 * time.Minute)
		model.Stations[0].ModelStop = problem.modelStop
		retryModelErrors(context.Background(), plan, model, []Problem{problem}, nil)
	}
	// A later intermediate row can clear the final error before the turn is
	// complete. The saved attempt count must survive this absent projection.
	now = now.Add(2 * time.Minute)
	model.Stations[0].ModelStop = ModelStop{SessionID: "seat"}
	retryModelErrors(context.Background(), plan, model, nil, nil)
	saved, err := store.readModelRetries()
	if err != nil || len(r.calls) != 2 || saved[key].Attempts != 2 {
		t.Fatalf("in-flight pass changed schedule: %+v calls=%+v error=%v", saved[key], r.calls, err)
	}
	// The next error at the preserved third interval gets the next attempt.
	now = now.Add(6 * time.Minute)
	problem.modelStop.At = now.Add(-time.Minute)
	model.Stations[0].ModelStop = problem.modelStop
	retryModelErrors(context.Background(), plan, model, []Problem{problem}, nil)
	saved, err = store.readModelRetries()
	if err != nil || len(r.calls) != 3 || saved[key].Attempts != 3 {
		t.Fatalf("in-flight evidence restarted or lost the retry: %+v calls=%+v error=%v", saved[key], r.calls, err)
	}
}

// p9dr review: a CLI error can follow a committed message. Keep its
// pre-send reservation and a bounded reconciliation delay instead of a +2m replay.
func TestNotifyModelRetryFailedSendUsesPersistedReservation(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	now := time.Date(2026, time.December, 9, 15, 37, 0, 0, time.UTC)
	key := modelRetryKey{Session: "s1", Handle: "worker", Conversation: "seat"}
	problem := Problem{Kind: ProblemSeatModelError, Session: "s1", Handle: "worker", modelStop: ModelStop{SessionID: "seat", At: now.Add(-2 * time.Minute), Detail: "HTTP 502 Bad Gateway", Retry: true}}
	station := Station{Session: "s1", Handle: "worker", State: StationModelError, ModelStop: problem.modelStop}
	model := Model{Stations: []Station{station}}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true})
	plan.Now = func() time.Time { return now }
	r.failTo = "worker"
	if errs := retryModelErrors(context.Background(), plan, model, []Problem{problem}, nil); len(errs) != 1 || len(r.calls) != 1 {
		t.Fatalf("first reservation sends once: %v, calls=%+v", errs, r.calls)
	}
	saved, err := store.readModelRetries()
	if err != nil || saved[key].Attempts != 1 || saved[key].PendingAt.IsZero() || saved[key].Checks != 1 || saved[key].CheckAt != now.Add(6*time.Minute) {
		t.Fatalf("failed send reservation = %+v, %v", saved[key], err)
	}
	// Reloading the reservation must not replay at its reconciler +2m.
	now = now.Add(2 * time.Minute)
	problem.modelStop.At = now
	model.Stations[0].ModelStop = problem.modelStop
	retryModelErrors(context.Background(), plan, model, []Problem{problem}, nil)
	if len(r.calls) != 1 {
		t.Fatal("newer error replayed the uncertain submission before its hold")
	}
	now = now.Add(4 * time.Minute)
	retryModelErrors(context.Background(), plan, model, []Problem{problem}, nil)
	if len(r.calls) != 2 {
		t.Fatal("bounded reconciliation did not happen at the +6m slot")
	}
	saved, err = store.readModelRetries()
	if err != nil || saved[key].Checks != 2 || saved[key].SentAt != now {
		t.Fatalf("uncertain retry lost its durable base: %+v, %v", saved[key], err)
	}
	model.Stations[0].ModelStop.Completed = true
	model.Stations[0].ModelStop.Retry = false
	retryModelErrors(context.Background(), plan, model, nil, nil)
	saved, err = store.readModelRetries()
	if err != nil || len(saved) != 0 {
		t.Fatalf("affirmative completion did not clear reservation: %+v, %v", saved, err)
	}
}

// An older durable reservation had no reconciliation deadline. Restarting
// with that shape must not send the identical wake again immediately.
func TestNotifyModelRetryUpgradeHoldsExistingReservation(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true})
	now := time.Date(2026, time.December, 9, 15, 37, 0, 0, time.UTC)
	plan.Now = func() time.Time { return now }
	key := modelRetryKey{Session: "s1", Handle: "worker", Conversation: "seat"}
	at := now.Add(-2 * time.Minute)
	if err := store.writeModelRetries(map[modelRetryKey]modelRetry{key: {modelRetryKey: key, Attempts: 1, SentAt: now, PendingAt: now, ErrorAt: at, Retry: true}}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	stop := ModelStop{SessionID: "seat", At: at, Detail: "HTTP 502 Bad Gateway", Retry: true}
	model := Model{Stations: []Station{{Session: "s1", Handle: "worker", ModelStop: stop}}}
	retryModelErrors(context.Background(), plan, model, []Problem{{Kind: ProblemSeatModelError, Session: "s1", Handle: "worker", modelStop: stop}}, nil)
	saved, err := store.readModelRetries()
	if err != nil || len(r.calls) != 0 || saved[key].Attempts != 1 || saved[key].CheckAt.IsZero() {
		t.Fatalf("upgrade replayed reservation: %+v calls=%+v error=%v", saved[key], r.calls, err)
	}
}

func TestNotifyModelRetryMissingStationOnDegradedSource(t *testing.T) {
	store := noticeStore(t)
	plan, _ := noticeTestPlan(t, store)
	now := time.Now().UTC()
	key := modelRetryKey{Session: "s1", Handle: "worker", Conversation: "seat"}
	saved := modelRetry{modelRetryKey: key, Attempts: 4, SentAt: now.Add(-time.Minute), Retry: true}
	if err := store.writeModelRetries(map[modelRetryKey]modelRetry{key: saved}); err != nil {
		t.Fatal(err)
	}
	model := Model{Sources: []SourceView{{Name: "amq", Status: StatusDegraded, Detail: "source read temporarily unavailable"}}}
	if errs := retryModelErrors(context.Background(), plan, model, []Problem{{Kind: ProblemSourceFailed}}, nil); len(errs) != 0 {
		t.Fatal(errs)
	}
	got, err := store.readModelRetries()
	if err != nil || got[key].Attempts != 4 {
		t.Fatalf("degraded source cleared retry schedule: %+v, %v", got[key], err)
	}
}

func TestNotifyDoesNotRetryAuthenticationOrQuotaModelErrors(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true})
	now := time.Date(2026, time.December, 9, 15, 35, 0, 0, time.UTC)
	plan.Now = func() time.Time { return now }
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		return Model{PublishedAt: at, GeneratedAt: at, Stations: []Station{{
			Session: "s1", Handle: "worker", Counted: true, State: StationModelError,
			StateWhy:  "403: API key quota exceeded; check plan and billing details",
			ModelStop: ModelStop{SessionID: "seat", At: now.Add(-2 * time.Minute), Detail: "403: API key quota exceeded", Retry: false},
		}}}
	}
	now = now.Add(32 * time.Minute)
	Notify(context.Background(), plan)
	if len(r.calls) != 1 || r.calls[0].argv[5] != "lead" {
		t.Fatalf("non-retryable error sent a wake: %#v", r.calls)
	}
}

// agent-message-queue-xkwc: floor seat_model_error notice must not dump every
// open request into the message body, and its inspect command must stay scoped
// to the stopped seat's session root.
func TestNotifySeatModelErrorSummarizesOpenRequests(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Session = "s2"
	plan.Recipients = []string{"lead"}
	plan.Roster = []RosterEntry{
		{Session: "s2", Handle: "floor", ValidHandle: true},
		{Session: "s2", Handle: "lead", ValidHandle: true},
		{Session: "s2", Handle: "worker", ValidHandle: true},
	}
	now := time.Date(2026, time.December, 9, 15, 35, 0, 0, time.UTC)

	asks := make([]openWorkAsk, 18)
	for i := range asks {
		id := fmt.Sprintf("req-%02d", i+1)
		asks[i] = openWorkAsk{
			root:    "/base/s2",
			Key:     "/base#" + id,
			Kind:    "todo",
			Subject: fmt.Sprintf("Task %02d", i+1),
			Owner:   Participant{Session: "s2", Handle: "worker"},
			Opened:  now.Add(-time.Duration(i+1) * time.Hour),
			inspect: wrapProjectCommand("/base/s2", "s2", "", fmt.Sprintf("amq thread --agents worker --id work-%02d --message-ids %s --include-body", i+1, id)),
		}
	}
	model := Model{
		labelKey: testLabelKey,
		Schema:   Schema,
		Dir:      "/work/demo",
		openWork: asks,
		Stations: []Station{{
			Session:  "s2",
			Handle:   "worker",
			State:    StationModelError,
			StateWhy: "502 no connection to the model service; retry or pick another model in the seat",
			Counted:  true,
		}},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	plan.Now = func() time.Time { return now }

	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(report.Problems) != 1 || len(r.calls) != 1 {
		t.Fatalf("notify = problems=%d calls=%d err=%v noticeErr=%v", len(report.Problems), len(r.calls), report.Err, report.NoticeErr)
	}
	body := r.calls[0].body
	if lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n"); len(lines) > 3 {
		t.Fatalf("notice body has %d lines, want <= 3:\n%s", len(lines), body)
	}
	for _, want := range []string{
		"s2/worker stopped: model error: 502 no connection to the model service; retry or pick another model in the seat",
		"Open requests: 18; inspect: " + wrapProjectCommand("/base/s2", "s2", "", "amq thread open --owed-by worker") + " (" + projectFolderHint + ")",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("notice body missing %q:\n%s", want, body)
		}
	}
	for _, forbidden := range []string{"req-01", "req-18", "Requests (", "--include-body"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("notice body leaked per-request detail %q:\n%s", forbidden, body)
		}
	}
	rawJSON, err := json.Marshal(report.Problems)
	if err != nil {
		t.Fatal(err)
	}
	jsonText := string(rawJSON)
	if !strings.Contains(jsonText, "Requests (18)") {
		t.Fatalf("check JSON missing full open request count: %s", jsonText)
	}
	for i := 1; i <= 18; i++ {
		if key := publicMessageKey(fmt.Sprintf("/base#req-%02d", i), testLabelKey); !strings.Contains(jsonText, key) {
			t.Fatalf("check JSON missing %s", key)
		}
	}
}

// agent-message-queue-vvzf: re-review notices reach the reviewer, not only Lead.
func TestNotifySuppressesReadinessDuringPendingSourceRefresh(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	head := "1234567890123456789012345678901234567890"
	card := radarCard(head, "REVIEW_REQUIRED", "SUCCESS")
	card.ReviewVerdicts = []ReviewVerdict{{
		Seat: Participant{Session: "s1", Handle: "reviewer"}, Commit: head,
		Verdict: boardcontract.ReviewVerdictGo, Created: radarNow.Add(-time.Minute), ResponseID: "go-pre-merge",
	}}
	model := Model{Generation: 1, Schema: Schema, PublishedAt: radarNow, GeneratedAt: radarNow,
		Columns: []ColumnView{{Cards: []Card{card}}}, Sources: []SourceView{{Name: "github", Status: StatusOK}}}
	plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
	plan.Now = func() time.Time { return radarNow }
	plan.PRHeadOpen = func(context.Context, string, int, string) bool { return true }
	plan.SuppressPRReadiness = true
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 0 {
		t.Fatalf("pending refresh sent stale readiness: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}
	plan.SuppressPRReadiness = false
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 1 || !strings.Contains(r.calls[0].body, "AMQ-approved") {
		t.Fatalf("fresh readiness delivery: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}
}

func TestNotifyRechecksReadinessHeadBeforeDelivery(t *testing.T) {
	for _, tc := range []struct {
		name        string
		currentOpen bool
		nilClock    bool
		wantCalls   int
	}{
		{name: "merged before delayed delivery", currentOpen: false, wantCalls: 0},
		{name: "head moved before delayed delivery", currentOpen: false, wantCalls: 0},
		{name: "current open head alerts once", currentOpen: true, wantCalls: 1},
		// agent-message-queue-woab: production NotifyPlan leaves Now nil.
		{name: "production nil clock confirms open head without panicking", currentOpen: true, nilClock: true, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := noticeStore(t)
			plan, r := noticeTestPlan(t, store)
			plan.Recipients = []string{"lead"}
			plan.Obligations = NewObligationState()
			head := "1234567890123456789012345678901234567890"
			card := radarCard(head, "REVIEW_REQUIRED", "SUCCESS")
			card.ReviewVerdicts = []ReviewVerdict{{
				Seat: Participant{Session: "s1", Handle: "reviewer"}, Commit: head,
				Verdict: boardcontract.ReviewVerdictGo, Created: radarNow.Add(-time.Minute), ResponseID: "go-pre-merge",
			}}
			model := Model{Generation: 1, Schema: Schema, PublishedAt: radarNow, GeneratedAt: radarNow,
				Columns: []ColumnView{{Cards: []Card{card}}}, Sources: []SourceView{{Name: "github", Status: StatusOK}}}
			plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
			now := radarNow
			if !tc.nilClock {
				plan.Now = func() time.Time { return now }
			}
			currentChecks := 0
			plan.PRHeadOpen = func(_ context.Context, repo string, number int, currentHead string) bool {
				currentChecks++
				if repo != "demo/project" || number != 1965 || currentHead != head {
					t.Fatalf("current PR check = %s#%d@%s", repo, number, currentHead)
				}
				return tc.currentOpen
			}
			notify := func() {
				t.Helper()
				// Projection time is not source evidence and must not bypass backoff.
				model.GeneratedAt = now
				report := Notify(context.Background(), plan)
				if report.Err != nil || report.NoticeErr != nil {
					t.Fatalf("notify: err=%v noticeErr=%v", report.Err, report.NoticeErr)
				}
			}
			notify()
			now = now.Add(time.Second)
			notify() // Same observation backs off without another forge read.
			wantChecks := 1
			if tc.currentOpen {
				model.Generation++
				now = now.Add(time.Second)
				notify() // Successful delivery is deduplicated without a forge read.
			} else {
				now = now.Add(time.Minute)
				notify() // Unchanged source evidence retries only after the bound.
				wantChecks = 2
			}
			if !tc.currentOpen {
				model.Generation++
				now = now.Add(time.Second)
				notify() // Fresh source evidence bypasses the negative-probe bound.
				wantChecks = 3
			}
			if len(r.calls) != tc.wantCalls {
				t.Fatalf("notice calls = %+v, want %d", r.calls, tc.wantCalls)
			}
			if currentChecks != wantChecks {
				t.Fatalf("current PR checks = %d, want %d", currentChecks, wantChecks)
			}
		})
	}
}

// agent-message-queue-7p57: one withheld readiness incident must not retain an
// unrelated delivered incident after its card disappears from the projection.
func TestWithheldReadinessDoesNotRetainUnrelatedIncident(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Obligations = NewObligationState()
	plan.Now = func() time.Time { return radarNow }
	plan.PRHeadOpen = func(_ context.Context, _ string, number int, _ string) bool { return number == 1965 }
	for _, number := range []string{"1965", "1966", "1965"} {
		head := "1234567890123456789012345678901234567890"
		card := radarCard(head, "APPROVED", "SUCCESS")
		card.ReviewVerdicts = []ReviewVerdict{{Seat: Participant{Session: "s1", Handle: "reviewer"}, Commit: head, Verdict: boardcontract.ReviewVerdictGo, Created: radarNow.Add(-time.Minute), ResponseID: "go-" + number}}
		card.ID = "pr-" + number
		card.Items[0].Ref.ID = "github.com/demo/project#" + number
		card.Items[0].Evidence[0].URL = "https://github.com/demo/project/pull/" + number
		plan.Projected = func(_ Snapshot, _ time.Time) Model {
			return Model{Generation: 1, Schema: Schema, PublishedAt: radarNow, GeneratedAt: radarNow, Columns: []ColumnView{{Cards: []Card{card}}}, Sources: []SourceView{{Name: "github", Status: StatusOK}}}
		}
		report := Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil {
			t.Fatalf("PR %s: err=%v noticeErr=%v", number, report.Err, report.NoticeErr)
		}
	}
	if len(r.calls) != 2 {
		t.Fatalf("reopened PR was suppressed after absence during stale PR: %d sends", len(r.calls))
	}
	plan.Projected = func(_ Snapshot, _ time.Time) Model {
		return Model{Generation: 2, Schema: Schema, PublishedAt: radarNow, GeneratedAt: radarNow, Sources: []SourceView{{Name: "github", Status: StatusOK}}}
	}
	if report := Notify(context.Background(), plan); report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("empty projection: err=%v noticeErr=%v", report.Err, report.NoticeErr)
	}
	if len(plan.Obligations.readinessRefusals) != 0 {
		t.Fatalf("disappeared incidents retained refusals: %+v", plan.Obligations.readinessRefusals)
	}
}

func TestNotifyAMQRereviewGoesToEarlierReviewer(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "reviewer", ValidHandle: true})
	headA := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	headB := "1234567890123456789012345678901234567890"
	card := radarCard(headB, "REVIEW_REQUIRED", "SUCCESS")
	card.ReviewVerdicts = []ReviewVerdict{{
		Seat: Participant{Session: "s1", Handle: "reviewer"}, Commit: headA,
		Verdict: boardcontract.ReviewVerdictChangesRequested, Historical: true,
		Created: radarNow.Add(-time.Hour), ResponseID: "resp-vvzf",
	}}
	model := Model{Generation: 1, Schema: Schema, PublishedAt: radarNow, GeneratedAt: radarNow,
		Columns:  []ColumnView{{Cards: []Card{card}}},
		Sources:  []SourceView{{Name: "github", Status: StatusOK}},
		Stations: []Station{{Session: "s1", Handle: "reviewer", Counted: true, WorkMeasured: true, EvidenceAt: radarNow, Wake: StationWake{Live: true}}},
	}
	plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
	plan.Now = func() time.Time { return radarNow }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("re-review delivery = %+v, err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}
	var reviews []noticeCall
	for _, call := range r.calls {
		if strings.Contains(call.body, "Re-review the current head") {
			reviews = append(reviews, call)
		}
	}
	if len(reviews) != 1 || reviews[0].argv[5] != "reviewer" || !strings.Contains(reviews[0].body, headB[:10]) {
		t.Fatalf("re-review calls = %+v; all calls = %+v", reviews, r.calls)
	}
}

func TestNotifyAMQRereviewUsesReviewerSession(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s2", Handle: "reviewer", ValidHandle: true})
	headA := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	headB := "1234567890123456789012345678901234567890"
	card := radarCard(headB, "REVIEW_REQUIRED", "SUCCESS")
	card.ReviewVerdicts = []ReviewVerdict{{
		Seat: Participant{Session: "s2", Handle: "reviewer"}, Commit: headA,
		Verdict: boardcontract.ReviewVerdictChangesRequested, Historical: true,
		Created: radarNow.Add(-time.Hour), ResponseID: "resp-cross-session",
	}}
	model := Model{Generation: 1, Schema: Schema, PublishedAt: radarNow, GeneratedAt: radarNow,
		Columns: []ColumnView{{Cards: []Card{card}}}, Sources: []SourceView{{Name: "github", Status: StatusOK}},
	}
	plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
	plan.Now = func() time.Time { return radarNow }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("cross-session delivery: err=%v noticeErr=%v", report.Err, report.NoticeErr)
	}
	for _, call := range r.calls {
		if strings.Contains(call.body, "Re-review the current head") {
			if call.argv[5] != "reviewer" || !slices.Equal(call.argv[len(call.argv)-2:], []string{"--session", "s2"}) {
				t.Fatalf("cross-session argv = %v", call.argv)
			}
			return
		}
	}
	t.Fatalf("no re-review delivery; calls = %+v", r.calls)
}

// agent-message-queue-noly (defect 1): a degraded AMQ read from another
// session must not mark a counted, active designated reviewer unavailable and
// alert the lead while the reviewer is active.
func TestNotifyReviewRouteKeepsActiveReviewerWhenOtherSessionDegradesAMQ(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "reviewer", ValidHandle: true})
	plan.Config.ReviewRoutes = map[string]string{"demo/project": "s1/reviewer"}

	head := strings.Repeat("f", 40)
	card := radarCard(head, "", "SUCCESS")
	card.Items = card.Items[:1]
	card.Related, card.Authority = nil, ""
	card.Items[0].Owner = Owner{Kind: OwnerContributor, Display: "external contributor"}
	card.Items[0].Evidence = append(card.Items[0].Evidence,
		Evidence{Field: "headReview", Value: "unreviewed"},
		Evidence{Field: "author", Text: "contributor"},
	)

	model := Model{
		Generation: 1,
		Schema:     Schema,
		Forge:      []Card{card},
		openWork: []openWorkAsk{{
			Key:     "/base#rev-1965",
			Kind:    "review_request",
			Subject: "Review demo/project#1965",
			Owner:   Participant{Session: "s1", Handle: "reviewer"},
			Opened:  radarNow.Add(-4 * time.Minute),
		}},
		Sources: []SourceView{
			{Name: "github", Status: StatusOK},
			{Name: "beads", Status: StatusOK},
			{Name: "amq", Status: StatusDegraded, Detail: "doctor failed for session other: timeout"},
		},
		Stations: []Station{{
			Session: "s1",
			Handle:  "reviewer",
			State:   StationNotMeasured,
			Counted: true,
			Wake:    StationWake{Live: true},
		}},
	}
	if got := plan.reviewRecipient(model, "demo/project"); got != "reviewer" {
		t.Fatalf("reviewRecipient with counted active reviewer and other-session AMQ degradation = %q, want %q", got, "reviewer")
	}

	// Simulate an already-delivered review request reconciled in the ledger,
	// then run Notify while AMQ is degraded on another session.
	problem := Problem{Kind: ProblemPRUnreviewed, CardID: "demo/project#1965@" + head}
	pair := plan.deliveredPair("review_request/"+problem.Incident(), "reviewer")
	if err := store.writeDelivered(map[deliveredEntry]time.Time{pair: radarNow.Add(-4 * time.Minute)}, nil); err != nil {
		t.Fatal(err)
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	plan.Now = func() time.Time { return radarNow }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 0 {
		t.Fatalf("degraded unrelated session triggered false unavailable notice: calls=%+v err=%v noticeErr=%v", r.calls, report.Err, report.NoticeErr)
	}

	// If the reviewer's own session was not counted during a degraded AMQ read,
	// reviewRecipient must still fail closed.
	uncounted := model
	uncounted.Stations = []Station{{
		Session: "s1",
		Handle:  "reviewer",
		State:   StationNotMeasured,
		Counted: false,
		Wake:    StationWake{Live: true},
	}}
	if got := plan.reviewRecipient(uncounted, "demo/project"); got != "" {
		t.Fatalf("reviewRecipient with uncounted reviewer during degraded AMQ = %q, want empty", got)
	}
}

// agent-message-queue-noly (defect 2): the floor must not send a second
// news_overdue notice to the sender who already gets the bus --news-within
// follow-up notice, and when it does send, the overdue age must read
// "overdue N min" rather than "<1 min".
func TestNotifyNewsOverdueSkipsSenderAndFormatsOverdueMinutes(t *testing.T) {
	now := time.Date(2026, time.December, 9, 19, 6, 40, 0, time.UTC)

	t.Run("sender skipped and alternate gets overdue N min", func(t *testing.T) {
		store := noticeStore(t)
		plan, r := noticeTestPlan(t, store)
		plan.Recipients = []string{"lead", "alt"}
		model := Model{
			Generation: 1,
			Schema:     Schema,
			Asks: []Ask{{
				Key:     "/base#req-self",
				Kind:    "todo",
				Subject: "Swap seat model",
				From:    Participant{Session: "s1", Handle: "lead"},
				Owner:   Participant{Session: "s1", Handle: "builder2"},
				Opened:  now.Add(-60*time.Minute - 30*time.Second),
				NewsBy:  now.Add(-30 * time.Second),
			}},
		}
		plan.Projected = func(_ Snapshot, at time.Time) Model {
			model.PublishedAt, model.GeneratedAt = at, at
			return model
		}
		plan.Now = func() time.Time { return now }

		report := Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil {
			t.Fatalf("notify failed: err=%v noticeErr=%v", report.Err, report.NoticeErr)
		}
		if len(report.Problems) != 1 || !strings.Contains(report.Problems[0].Text, "overdue 1 min") || strings.Contains(report.Problems[0].Text, "<1 min") {
			t.Fatalf("check problem text = %+v, want overdue 1 min without <1 min", report.Problems)
		}
		if len(r.calls) != 1 || r.calls[0].argv[5] != "alt" {
			t.Fatalf("calls = %+v, want only non-sender alt (sender lead already gets bus follow-up)", r.calls)
		}
		if !strings.Contains(r.calls[0].body, "overdue 1 min") || strings.Contains(r.calls[0].body, "<1 min") {
			t.Fatalf("notice body = %q, want overdue 1 min without <1 min", r.calls[0].body)
		}
	})

	t.Run("lead-only notifier sends zero when lead is sender and sends for peer request", func(t *testing.T) {
		store := noticeStore(t)
		plan, r := noticeTestPlan(t, store)
		plan.Recipients = []string{"lead"}
		model := Model{
			Generation: 1,
			Schema:     Schema,
			Asks: []Ask{
				{
					Key:     "/base#req-lead",
					Kind:    "todo",
					Subject: "Own request",
					From:    Participant{Session: "s1", Handle: "lead"},
					Owner:   Participant{Session: "s1", Handle: "builder2"},
					Opened:  now.Add(-60*time.Minute - 30*time.Second),
					NewsBy:  now.Add(-30 * time.Second),
				},
				{
					Key:     "/base#req-peer",
					Kind:    "todo",
					Subject: "Peer request",
					From:    Participant{Session: "s1", Handle: "peer"},
					Owner:   Participant{Session: "s1", Handle: "builder4"},
					Opened:  now.Add(-67 * time.Minute),
					NewsBy:  now.Add(-7 * time.Minute),
				},
			},
		}
		plan.Projected = func(_ Snapshot, at time.Time) Model {
			model.PublishedAt, model.GeneratedAt = at, at
			return model
		}
		plan.Now = func() time.Time { return now }

		report := Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil {
			t.Fatalf("notify failed: err=%v noticeErr=%v", report.Err, report.NoticeErr)
		}
		if len(r.calls) != 1 || r.calls[0].argv[5] != "lead" || !strings.Contains(r.calls[0].body, "Peer request") || !strings.Contains(r.calls[0].body, "overdue 7 min") {
			t.Fatalf("calls = %+v, want only peer request with overdue 7 min", r.calls)
		}
	})

	// Review finding on PR #2086: preserve owner session for human news_overdue
	// routing (s2 requester + s2 user stays out of s1) and format overdue
	// durations >= 60m directly in minutes ("overdue 61 min").
	t.Run("foreign human session skipped and hour-plus overdue stays in minutes", func(t *testing.T) {
		store := noticeStore(t)
		plan, r := noticeTestPlan(t, store)
		plan.Recipients = []string{"lead"}
		model := Model{
			Generation: 1,
			Schema:     Schema,
			Asks: []Ask{
				{
					Key:     "/base#foreign-human",
					Kind:    "question",
					Subject: "Foreign owner question",
					From:    Participant{Session: "s2", Handle: "requester"},
					Owner:   Participant{Session: "s2", Handle: reservedHuman},
					Human:   true,
					Opened:  now.Add(-2 * time.Hour),
					NewsBy:  now.Add(-61 * time.Minute),
				},
				{
					Key:     "/base#local-61m",
					Kind:    "todo",
					Subject: "Hour-plus local deadline",
					From:    Participant{Session: "s1", Handle: "peer"},
					Owner:   Participant{Session: "s1", Handle: "worker"},
					Opened:  now.Add(-2 * time.Hour),
					NewsBy:  now.Add(-61 * time.Minute),
				},
			},
		}
		plan.Projected = func(_ Snapshot, at time.Time) Model {
			model.PublishedAt, model.GeneratedAt = at, at
			return model
		}
		plan.Now = func() time.Time { return now }

		report := Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil {
			t.Fatalf("notify failed: err=%v noticeErr=%v", report.Err, report.NoticeErr)
		}
		if len(r.calls) != 1 || r.calls[0].argv[5] != "lead" || !strings.Contains(r.calls[0].body, "Hour-plus local deadline") || !strings.Contains(r.calls[0].body, "overdue 61 min") {
			t.Fatalf("calls = %+v, want only local request with overdue 61 min (no s2 human notice)", r.calls)
		}
	})
}

// agent-message-queue-noly (defect 4): seat notices for another session must
// stay scoped to that session's lead rather than reaching a different
// session's notifier, while the global read-only check still reports them.
func TestNotifySeatNoticesStayScopedToRoutedSession(t *testing.T) {
	now := time.Date(2026, time.December, 9, 20, 0, 0, 0, time.UTC)
	model := Model{
		Generation: 1,
		Schema:     Schema,
		openWork: []openWorkAsk{
			{Key: "/base#s1-req", Kind: "todo", Subject: "Session 1 work", Owner: Participant{Session: "s1", Handle: "builder2"}, Requester: "lead", Thread: "p2p/builder2__lead", Opened: now.Add(-50 * time.Minute)},
			{Key: "/base#s2-req", Kind: "todo", Subject: "Session 2 work", Owner: Participant{Session: "s2", Handle: "builder"}, Requester: "lead", Thread: "p2p/builder__lead", Opened: now.Add(-50 * time.Minute)},
		},
		Stations: []Station{
			{Session: "s1", Handle: "builder2", State: StationQuiet, Counted: true, EvidenceAt: now.Add(-50 * time.Minute), lastReadAt: now.Add(-50 * time.Minute), Wake: StationWake{Live: true}},
			{Session: "s2", Handle: "builder", State: StationQuiet, Counted: true, EvidenceAt: now.Add(-50 * time.Minute), lastReadAt: now.Add(-50 * time.Minute), Wake: StationWake{Live: true}},
			{Session: "s2", Handle: "stalled", State: StationStalled, StateWhy: "1 unread", Counted: true, Wake: StationWake{Live: true}},
		},
	}

	model.PublishedAt, model.GeneratedAt = now, now
	global, err := Check(model, DefaultConfig(), now)
	if err != nil || len(global) != 3 {
		t.Fatalf("global check = %+v, %v; want all 3 seat problems", global, err)
	}

	store := noticeStore(t)
	s1Plan, s1Calls := noticeTestPlan(t, store)
	s1Plan.Session = "s1"
	s1Plan.Recipients = []string{"lead"}
	s1Plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	s1Plan.Now = func() time.Time { return now }
	if report := Notify(context.Background(), s1Plan); report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("s1 notify: err=%v noticeErr=%v", report.Err, report.NoticeErr)
	}
	if len(s1Calls.calls) != 1 || s1Calls.calls[0].argv[5] != "lead" || !strings.Contains(s1Calls.calls[0].body, "s1/builder2") {
		t.Fatalf("s1 calls = %+v, want only s1/builder2 (no s2 seat notices)", s1Calls.calls)
	}

	s2Plan, s2Calls := noticeTestPlan(t, store)
	s2Plan.Session = "s2"
	s2Plan.Recipients = []string{"lead"}
	s2Plan.Roster = []RosterEntry{
		{Session: "s2", Handle: "floor", ValidHandle: true},
		{Session: "s2", Handle: "lead", ValidHandle: true},
	}
	s2Plan.Projected = s1Plan.Projected
	s2Plan.Now = s1Plan.Now
	if report := Notify(context.Background(), s2Plan); report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("s2 notify: err=%v noticeErr=%v", report.Err, report.NoticeErr)
	}
	if len(s2Calls.calls) != 2 {
		t.Fatalf("s2 calls = %+v, want both s2 seat notices and no s1 notices", s2Calls.calls)
	}
	for _, call := range s2Calls.calls {
		if strings.Contains(call.body, "s1/builder2") {
			t.Fatalf("s2 notifier received s1 seat notice: %+v", call)
		}
	}
}

func TestModelErrorNoticeUsesDispatchWorkAndSessionQualifiedMoveCommands(t *testing.T) {
	st := Station{Session: "s2", Handle: "worker", State: StationModelError}
	model := Model{Stations: []Station{st}, Known: map[string]string{"work-open": "open", "work-closed": "closed"}}
	snapshot := Snapshot{Aliases: map[string]string{}, Messages: map[string]Message{}}
	for i, item := range []string{"work-open", "work-unknown", "work-closed", "review-item"} {
		key := fmt.Sprintf("ask-%d", i)
		snapshot.Aliases["work/"+key] = key
		msg := Message{Key: key, ID: key, Kind: format.KindTodo, From: "lead", To: []string{"worker"}, Subject: "Move " + item, Thread: format.DispatchThreadID(item), Context: map[string]any{format.TaskRefKey: item}}
		if item == "review-item" {
			msg.Kind = format.KindReviewRequest
		}
		snapshot.Messages[key] = msg
		model.openWork = append(model.openWork, openWorkAsk{Key: key, Requester: "lead", Owner: Participant{Session: st.Session, Handle: st.Handle}})
	}
	snapshot.attachStoppedSeatUpdates(&model, nil)
	for i, item := range []string{"work-open", "", "", ""} {
		if model.openWork[i].BeadID != item {
			t.Errorf("ask %d resolved item = %q want %q", i, model.openWork[i].BeadID, item)
		}
	}
	work := []openWorkAsk{
		{Requester: "lead", BeadID: "work-open", BeadTitle: "First move"},
		{Requester: "lead", BeadID: "work-open", BeadTitle: "Duplicate review obligation"},
	}
	for i := range work {
		work[i].Owner = Participant{Session: st.Session, Handle: st.Handle}
	}
	body := modelErrorNoticeBody("worker stopped", Model{openWork: work}, st)
	if strings.Count(body, "dispatch move work-open") != 1 || strings.Contains(body, "review-item") {
		t.Fatalf("unsafe or duplicate hand-back command: %s", body)
	}
	for _, want := range []string{
		"amq dispatch move work-open --me lead --to '<replacement-seat>' --reason 'model outage'",
		"amq launch seat replace --session s2 --handle worker --model '<working-model-id>' --keep-conversation",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("notice missing %q: %s", want, body)
		}
	}
	if body := modelErrorNoticeBody("worker stopped", Model{openWork: work}, Station{Handle: "worker"}); strings.Contains(body, "dispatch move") || strings.Contains(body, "--session ''") {
		t.Fatalf("unsafe command for unscoped seat: %s", body)
	}
}

// A default-branch merge left its linked bead in progress until the lead
// found it by hand. A later repair PR can make the accepted merge ambiguous.
func TestNotifyMergedPRWithInProgressBead(t *testing.T) {
	plan, runner := noticeTestPlan(t, noticeStore(t))
	plan.Recipients = []string{"lead"}
	now := radarNow
	plan.Now = func() time.Time { return now }
	bead := Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-task"}, State: StateActive, Structural: true,
		Evidence: []Evidence{{Field: "status", Value: "in_progress"}}}
	merged := Item{Ref: Ref{Kind: RefForge, ID: "github.com/demo/project#12"}, State: StateDone,
		Relations: []Relation{{Kind: RelationSameWork, To: bead.Ref, Basis: "pr_trailer"}},
		Reason:    Reason{Field: "mergedAt", Since: now.Add(-8 * time.Minute)},
		Evidence:  []Evidence{{Field: "type", Value: ForgePullRequest}, {Field: "default_base_merge", Value: "true"}}}
	repair := merged
	repair.Ref.ID = "github.com/demo/project#15"
	repair.Reason.Since = now.Add(-5 * time.Minute)
	s := Snapshot{Generation: 1, PublishedAt: now, Input: Input{Results: []NamedResult{
		{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now}},
		{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{merged, repair}}},
	}}}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		s.Tasks = map[string]Task{"task": {ID: "task", Title: "Repair", Authority: "beads", Fact: bead}}
		return s.ProjectCheck(plan.Config, at, Freshness{})
	}
	check := func(wantActive bool, wantSent int) {
		t.Helper()
		report := Notify(t.Context(), plan)
		active := slices.ContainsFunc(report.Problems, func(p Problem) bool { return p.Kind == "merged_pr_open_bead" })
		if report.Err != nil || report.NoticeErr != nil || active != wantActive || len(runner.calls) != wantSent {
			t.Fatalf("active=%t, sent=%d, want %t/%d; problems=%+v errors=%v/%v", active, len(runner.calls), wantActive, wantSent, report.Problems, report.Err, report.NoticeErr)
		}
	}
	check(false, 0)
	now = now.Add(3 * time.Minute)
	check(true, 1)
	for _, detail := range []string{"demo/project#12", "demo/project#15", "amq dispatch finish demo-task --pr"} {
		if !strings.Contains(runner.calls[0].body, detail) {
			t.Fatalf("missing %q in %q", detail, runner.calls[0].body)
		}
	}
	github := &s.Input.Results[1].Result
	github.ObservedAt = now.Add(-time.Hour)
	check(false, 1)
	github.ObservedAt = now
	github.Coverage.Truncated = 1
	check(false, 1)
	github.Coverage.Truncated = 0
	check(true, 1)
	github.Items[1].State = StateActive
	github.Items[1].Reason = Reason{}
	github.Items[1].Evidence = []Evidence{{Field: "type", Value: ForgePullRequest}}
	check(false, 1)
	github.Items = github.Items[:1]
	check(true, 2)
	if !strings.Contains(runner.calls[1].body, "amq dispatch finish demo-task --pr 12") {
		t.Fatal(runner.calls[1].body)
	}
	bead.Evidence[0].Value = "closed"
	bead.State = StateDone
	check(false, 2)
}

func TestNotifyBaseReviewerUsesLocalLeadFallback(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "", Handle: "reviewer", ValidHandle: true})
	headA := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	headB := "1234567890123456789012345678901234567890"
	card := radarCard(headB, "REVIEW_REQUIRED", "SUCCESS")
	card.ReviewVerdicts = []ReviewVerdict{{
		Seat: Participant{Session: "", Handle: "reviewer"}, Commit: headA,
		Verdict: boardcontract.ReviewVerdictChangesRequested, Historical: true,
		Created: radarNow.Add(-time.Hour), ResponseID: "resp-cross-session",
	}}
	model := Model{Generation: 1, Schema: Schema, PublishedAt: radarNow, GeneratedAt: radarNow,
		Columns: []ColumnView{{Cards: []Card{card}}}, Sources: []SourceView{{Name: "github", Status: StatusOK}},
	}
	plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
	plan.Now = func() time.Time { return radarNow }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("cross-session delivery: err=%v noticeErr=%v", report.Err, report.NoticeErr)
	}
	for _, call := range r.calls {
		if strings.Contains(call.body, "Re-review the current head") {
			if call.argv[5] != "lead" || !strings.Contains(call.body, "base-session reviewer reviewer") {
				t.Fatalf("cross-session argv = %v", call.argv)
			}
			return
		}
	}
	t.Fatalf("no re-review delivery; calls = %+v", r.calls)
}

func TestNotifyBaseNotifierPreservesNamedSessionDelivery(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "reviewer", ValidHandle: true})
	headA := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	headB := "1234567890123456789012345678901234567890"
	card := radarCard(headB, "REVIEW_REQUIRED", "SUCCESS")
	card.ReviewVerdicts = []ReviewVerdict{{
		Seat: Participant{Session: "s1", Handle: "reviewer"}, Commit: headA,
		Verdict: boardcontract.ReviewVerdictChangesRequested, Historical: true,
		Created: radarNow.Add(-time.Hour), ResponseID: "resp-cross-session",
	}}
	model := Model{Generation: 1, Schema: Schema, PublishedAt: radarNow, GeneratedAt: radarNow,
		Columns: []ColumnView{{Cards: []Card{card}}}, Sources: []SourceView{{Name: "github", Status: StatusOK}},
	}
	plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
	plan.Now = func() time.Time { return radarNow }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("cross-session delivery: err=%v noticeErr=%v", report.Err, report.NoticeErr)
	}

	if len(r.calls) == 0 {
		t.Fatal("named notifier did not send")
	}
	has := func() bool {
		s, err := store.readDelivered()
		if err != nil {
			t.Fatal(err)
		}
		for e := range s {
			if e.To == "reviewer" && e.Session == "s1" {
				return true
			}
		}
		return false
	}
	if !has() {
		t.Fatal("missing initial local delivery")
	}
	plan.Session = ""
	plan.Roster = []RosterEntry{{Handle: "floor", ValidHandle: true}, {Handle: "lead", ValidHandle: true}}
	model.Columns = nil
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("base notifier failed: %+v", report)
	}
	if !has() {
		t.Fatal("base notifier deleted another notifier's own local delivery")
	}
}

func TestNotifySameReviewerGetsOneNoticeAcrossNotifiers(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s2", Handle: "reviewer", ValidHandle: true})
	headA := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	headB := "1234567890123456789012345678901234567890"
	card := radarCard(headB, "REVIEW_REQUIRED", "SUCCESS")
	card.ReviewVerdicts = []ReviewVerdict{{
		Seat: Participant{Session: "s2", Handle: "reviewer"}, Commit: headA,
		Verdict: boardcontract.ReviewVerdictChangesRequested, Historical: true,
		Created: radarNow.Add(-time.Hour), ResponseID: "resp-cross-session",
	}}
	model := Model{Generation: 1, Schema: Schema, PublishedAt: radarNow, GeneratedAt: radarNow,
		Columns: []ColumnView{{Cards: []Card{card}}}, Sources: []SourceView{{Name: "github", Status: StatusOK}},
	}
	plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
	plan.Now = func() time.Time { return radarNow }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("cross-session delivery: err=%v noticeErr=%v", report.Err, report.NoticeErr)
	}

	plan.Session = "s2"
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s2", Handle: "floor", ValidHandle: true}, RosterEntry{Session: "s2", Handle: "lead", ValidHandle: true})
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("second notifier: %+v", report)
	}
	n := 0
	for _, call := range r.calls {
		if call.argv[5] == "reviewer" && strings.Contains(call.body, "Re-review the current head") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("same PR head sent %d times to reviewer in s2", n)
	}
}

func TestNotifyLeadSharesBaseReviewerHandle(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "", Handle: "lead", ValidHandle: true})
	headA := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	headB := "1234567890123456789012345678901234567890"
	card := radarCard(headB, "REVIEW_REQUIRED", "SUCCESS")
	card.ReviewVerdicts = []ReviewVerdict{{
		Seat: Participant{Session: "", Handle: "lead"}, Commit: headA,
		Verdict: boardcontract.ReviewVerdictChangesRequested, Historical: true,
		Created: radarNow.Add(-time.Hour), ResponseID: "resp-cross-session",
	}}
	model := Model{Generation: 1, Schema: Schema, PublishedAt: radarNow, GeneratedAt: radarNow,
		Columns: []ColumnView{{Cards: []Card{card}}}, Sources: []SourceView{{Name: "github", Status: StatusOK}},
	}
	plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
	plan.Now = func() time.Time { return radarNow }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("cross-session delivery: err=%v noticeErr=%v", report.Err, report.NoticeErr)
	}

	plan.Session = ""
	plan.Roster = append(plan.Roster, RosterEntry{Handle: "floor", ValidHandle: true})
	report = Notify(t.Context(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("base notifier: %v %v", report.Err, report.NoticeErr)
	}
	n := 0
	for _, c := range r.calls {
		if c.argv[5] == "lead" && strings.Contains(c.body, "Re-review the current head") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("expected forwarding notice to s1/lead and direct notice to base/lead; got %d", n)
	}
}

func TestNotifyAtomicRemoteDeliveryRetiresAfterRestart(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s2", Handle: "reviewer", ValidHandle: true})
	headA := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	headB := "1234567890123456789012345678901234567890"
	card := radarCard(headB, "REVIEW_REQUIRED", "SUCCESS")
	card.ReviewVerdicts = []ReviewVerdict{{
		Seat: Participant{Session: "s2", Handle: "reviewer"}, Commit: headA,
		Verdict: boardcontract.ReviewVerdictChangesRequested, Historical: true,
		Created: radarNow.Add(-time.Hour), ResponseID: "resp-cross-session",
	}}
	model := Model{Generation: 1, Schema: Schema, PublishedAt: radarNow, GeneratedAt: radarNow,
		Columns: []ColumnView{{Cards: []Card{card}}}, Sources: []SourceView{{Name: "github", Status: StatusOK}},
	}
	plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
	plan.Now = func() time.Time { return radarNow }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("cross-session delivery: err=%v noticeErr=%v", report.Err, report.NoticeErr)
	}

	if len(r.calls) == 0 {
		t.Fatal("no initial delivery")
	}
	committed, err := store.readDelivered()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for entry := range committed {
		if entry.Session == "s2" && entry.To == "reviewer" && entry.OriginSet && entry.OriginSession == plan.Session {
			found = true
		}
	}
	if !found {
		t.Fatalf("first delivery did not commit its origin: %+v", committed)
	}
	model.Columns = nil
	report = Notify(t.Context(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatal(report.Err, report.NoticeErr)
	}
	ledger, err := store.readDelivered()
	if err != nil {
		t.Fatal(err)
	}
	for e := range ledger {
		if e.Session == "s2" && e.To == "reviewer" {
			t.Fatalf("origin cannot retire committed notice after interrupted owner write: %+v", e)
		}
	}
}

func TestNotifyReviewDispatchPreservesOtherDeliveryOrigin(t *testing.T) {
	store := noticeStore(t)
	plan, _ := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "reviewer", ValidHandle: true})
	plan.Config.ReviewRoutes = map[string]string{"demo/project": "s1/reviewer"}

	head := strings.Repeat("f", 40)
	card := radarCard(head, "", "SUCCESS")
	card.Items = card.Items[:1]
	card.Related, card.Authority = nil, ""
	card.Items[0].Owner = Owner{Kind: OwnerContributor, Display: "external contributor"}
	card.Items[0].Evidence = append(card.Items[0].Evidence,
		Evidence{Field: "headReview", Value: "unreviewed"},
		Evidence{Field: "author", Text: "contributor"},
	)

	model := Model{
		Generation: 1,
		Schema:     Schema,
		Forge:      []Card{card},
		openWork: []openWorkAsk{{
			Key:     "/base#rev-1965",
			Kind:    "review_request",
			Subject: "Review demo/project#1965",
			Owner:   Participant{Session: "s1", Handle: "reviewer"},
			Opened:  radarNow.Add(-4 * time.Minute),
		}},
		Sources: []SourceView{
			{Name: "github", Status: StatusOK},
			{Name: "beads", Status: StatusOK},
			{Name: "amq", Status: StatusDegraded, Detail: "doctor failed for session other: timeout"},
		},
		Stations: []Station{{
			Session: "s1",
			Handle:  "reviewer",
			State:   StationNotMeasured,
			Counted: true,
			Wake:    StationWake{Live: true},
		}},
	}
	if got := plan.reviewRecipient(model, "demo/project"); got != "reviewer" {
		t.Fatalf("reviewRecipient with counted active reviewer and other-session AMQ degradation = %q, want %q", got, "reviewer")
	}

	remote := deliveredEntry{Incident: (Problem{Kind: ProblemPRUnreviewed, CardID: "demo/project#2000@" + head}).Incident(), To: "other", Session: "s2", OriginSession: "s3", OriginSet: true}
	if err := store.writeDelivered(map[deliveredEntry]time.Time{remote: radarNow}, nil); err != nil {
		t.Fatal(err)
	}
	plan.Env.Run = reviewDispatchProbeRunner{}
	plan.Projected = func(_ Snapshot, at time.Time) Model { model.PublishedAt, model.GeneratedAt = at, at; return model }
	plan.Now = func() time.Time { return radarNow }
	report := Notify(t.Context(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatal(report.Err, report.NoticeErr)
	}
	ledger, err := store.readDelivered()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ledger[remote]; !ok {
		t.Fatalf("independent review dispatch lost existing origin: %+v", ledger)
	}
}

type reviewDispatchProbeRunner struct{}

func (r reviewDispatchProbeRunner) WithInput(io.Reader) Runner { return r }
func (r reviewDispatchProbeRunner) Run(ctx context.Context, dir string, args []string) ([]byte, error) {
	if args[1] == "list" {
		return []byte("[]"), nil
	}
	if args[1] == "send" && slices.Contains(args, "review_request") {
		return []byte(`{"id":"probe","thread":"review/demo/project/1965","to":["reviewer"],"outbox":{"written":true}}`), nil
	}
	return nil, fmt.Errorf("unexpected command: %v", args)
}
func (r reviewDispatchProbeRunner) RunLimited(ctx context.Context, dir string, args []string, n int) ([]byte, error) {
	return r.Run(ctx, dir, args)
}
