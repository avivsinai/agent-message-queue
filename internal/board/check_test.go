package board

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestCheck(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name         string
		state        StationState
		stage        Stage
		want         ProblemKind
		card         string
		full         string
		requestKey   string
		replyOverdue bool
		recentCard   bool
		doorbell     *DoorbellDelivery
	}{
		{name: "a stalled seat has unread mail", state: StationStalled, want: ProblemSeatStalled},
		// A stalled seat's notice omitted the doorbell state and its last update.
		{name: "a stalled seat reports the last doorbell update", state: StationStalled, want: ProblemSeatStalled,
			doorbell: &DoorbellDelivery{State: "turn_running", AgeSource: "turn_updated", ObservedAt: now.Add(-3 * time.Minute).Format(time.RFC3339Nano)},
			full:     "s1/builder: unread mail waits and the seat shows no activity since it arrived (idle since 10:00) · doorbell turn running (last updated 3 min ago)"},
		{name: "seat at limit owns one card", state: StationLimit, want: ProblemSeatAtLimit, card: "one"},
		// m0ef, 2026-11-28: the board reported a worker idle with ready work
		// three minutes after its task was sent. Ready work alarms only
		// after ready_grace with no activity of any kind.
		{name: "quiet seat neglects ready work past the grace", state: StationQuiet, stage: StageReady, want: ProblemReadyNotBegun, card: "one", full: "s1/builder is Quiet and has ready work unstarted for 45 min with no activity in the past 15 min: First card"},
		{name: "quiet seat within the grace does not alarm", state: StationQuiet, stage: StageReady, card: "one"},
		// Observed 11:42 UTC: the reviewer seat had handed the card for
		// review and still read idle with ready work. Its last activity is
		// newer than the card's stage entry, so the seat is not neglecting.
		{name: "ready card newer than the seat's last activity does not alarm", state: StationQuiet, stage: StageReady, card: "one", recentCard: true},
		{name: "quiet owner with work evidence has not moved card in two hours", state: StationQuiet, stage: StageInProgress, want: ProblemNotWorked, card: "one"},
		// A pi seat gave a live but absent LastActivity on 2026-11-18;
		// it must not be reported as neglecting a card it still runs. Its
		// sent and read mail show it attends its mailbox, not that it works.
		{name: "seat without work evidence stays quiet", state: StationQuiet, stage: StageInProgress, card: "one"},
		// A seat whose usage is not read has no work evidence: the three
		// false alarms of 2026-11-28 were such seats. Missing evidence is
		// never neglect, and the stall rule on its unread mail stands.
		{name: "not measured seat never neglects ready work", state: StationNotMeasured, stage: StageReady, card: "one"},
		{name: "not measured seat never neglects an in-progress card", state: StationNotMeasured, stage: StageInProgress, card: "one"},
		// Review finding: an Off seat with an open dispatch card must keep that card visible in check.
		{name: "off seat keeps its open card in check", state: StationOff, stage: StageInProgress, want: ProblemNotWorked, card: "one"},
		{name: "working owner is clean", state: StationWorking, stage: StageInProgress, card: "one"},
		// An open prompt marker past dialog_wait is a floor problem: only
		// a person at that terminal can answer it.
		{name: "a seat waiting on a prompt blocks", state: StationDialog, want: ProblemSeatWaitsOnDialog,
			card: "2026-11-28T11:55:00Z", full: "s1/builder waits on a prompt, 5 min"},
		{name: "a seat with ready work and one in progress is not free", state: StationQuiet},
		// Expired asks and timed owner todos do not raise overdue problems.
		{name: "expired agent question and timed owner todo leave the check clear", replyOverdue: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := Card{ID: "one", Title: "First card", Stage: row.stage}
			switch row.stage {
			case StageInProgress:
				c.StageSince = now.Add(-2 * time.Hour)
			case StageReady:
				c.StageSince = now.Add(-45 * time.Minute)
			}
			if row.recentCard {
				// The tracker item's own update is the card's clock; a
				// card-level UpdatedAt (checks running on a pull request)
				// no longer resets the neglect clock.
				c.Items = []Item{{Source: "beads", Ref: Ref{Kind: RefBead, ID: "check-r1"}, UpdatedAt: now.Add(-5 * time.Minute)}}
			}
			m := Model{PublishedAt: now.Add(-time.Minute),
				Stations: []Station{{Session: "s1", Handle: "builder", State: row.state, DoorbellDelivery: row.doorbell, StateWhy: "idle since 10:00", Now: []string{"one"}}},
				Columns:  []ColumnView{{ID: "todo", Cards: []Card{c}}}}
			if row.name == "a seat with ready work and one in progress is not free" {
				m.Columns[0].Cards[0].Stage = StageInProgress
				m.Stations[0].Now = append(m.Stations[0].Now, "two")
				m.Columns[0].Cards = append(m.Columns[0].Cards, Card{ID: "two", Title: "Next", Stage: StageReady})
			}
			if row.want == ProblemNotWorked || (row.stage == StageReady && row.want != "") {
				// Work measured, and no activity of any kind since the card
				// became ready with the seat.
				m.Stations[0].LastActivity = now.Add(-2 * time.Hour)
				m.Stations[0].WorkActivity = m.Stations[0].LastActivity
				m.Stations[0].WorkMeasured = true
			}
			if row.state == StationDialog {
				m.Stations[0].Dialog = &SeatDialog{State: "open", OpenedAt: now.Add(-5 * time.Minute), What: "Bash"}
				m.Stations[0].StateWhy = "its terminal shows a prompt (Bash), opened 5m0s ago"
			}
			if row.replyOverdue {
				opened := now.Add(-RequestWindow - time.Hour)
				ask := requestMessage("ask", "question", "decision", "reviewer", []string{"builder"}, "s1", opened)
				ask.Subject = "a decision"
				ask.ReplyBy = now.Add(-time.Hour).Format(time.RFC3339)
				todo := requestMessage("owner-todo", "todo", "other", "reviewer", []string{reservedHuman}, "s1", now.Add(-2*time.Hour))
				todo.ReplyBy = ask.ReplyBy
				m = requestSnapshot(ask, todo).Project(DefaultConfig(), now, "test")
				if len(m.Asks) != 1 || m.Asks[0].Key != publicMessageKey(todo.Key, testLabelKey) || m.Requests.Older[0].Open {
					t.Fatalf("asks = %+v, older = %+v", m.Asks, m.Requests.Older)
				}
				m.PublishedAt = now
			}
			got, err := Check(m, DefaultConfig(), now)
			if err != nil {
				t.Fatal(err)
			}
			if row.want == "" && len(got) == 0 {
				return
			}
			if len(got) != 1 || got[0].Kind != row.want || got[0].CardID != row.card || got[0].Handle != "builder" || got[0].Request != row.requestKey {
				t.Fatalf("problems = %+v, want one %s with card %q and request %q, owned by builder", got, row.want, row.card, row.requestKey)
			}
			if row.full != "" && got[0].Text != row.full {
				t.Fatalf("text = %q; want %q", got[0].Text, row.full)
			}
		})
	}
	_, err := Check(Model{PublishedAt: now.Add(-2 * time.Hour)}, DefaultConfig(), now)
	if err == nil {
		t.Fatal("an old snapshot was accepted instead of being refused")
	}
}

// Fleet audit, 2026-11-25, agent-message-queue-6cxr: a fresh snapshot with a failed source
// reported a clean Floor. Successful partial reads and disabled sources do not.
func TestCheckReportsFailedSources(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name   string
		source SourceView
		want   bool
	}{
		{name: "bd list failed", source: SourceView{Status: StatusDegraded, ReadFailed: true}, want: true},
		{name: "identity unavailable with a coverage note", source: SourceView{Status: StatusDegraded, ReadFailed: true, Partial: true}, want: true},
		{name: "capacity keeps healthy partial facts", source: SourceView{Status: StatusDegraded, Partial: true}},
		{name: "unavailable", source: SourceView{Status: StatusUnavailable}},
		{name: "healthy partial", source: SourceView{Status: StatusOK, Partial: true}},
		{name: "disabled", source: SourceView{Status: StatusDisabled}},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.source.Name = "beads"
			row.source.Detail = "read failed"
			m := Model{PublishedAt: now.Add(-time.Minute), Sources: []SourceView{row.source}}
			problems, err := Check(m, DefaultConfig(), now)
			if err != nil {
				t.Fatal(err)
			}
			if !row.want {
				if len(problems) != 0 {
					t.Fatalf("false source failure: %+v", problems)
				}
				return
			}
			wantIncident := `["source_failed","beads"]`
			if len(problems) != 1 || problems[0].Kind != ProblemSourceFailed || problems[0].Source != "beads" || problems[0].Session != "" || problems[0].Text != "source beads did not read: read failed; the board may miss its cards" || problems[0].Incident() != wantIncident {
				t.Fatalf("problems = %+v incident=%q", problems, problems[0].Incident())
			}
		})
	}
}

// account_near_cap, from the 2026-11-25 tear-down: the Codex account went
// from 761 to 993 of a 1,000-unit cap with no floor problem, because only a
// reached limit on a mapped worker with a card could report. The freshest
// fresh cap reading at 90 percent or more is itself the floor problem.
func TestCheckReportsAccountNearCap(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.Local)
	codex := usage.Codex + ":~/workspace/.home/codex"
	capAt := func(name, status string, asOf time.Time) usage.Limit {
		return usage.Limit{Kind: "cap", Name: name, Status: status, AsOf: asOf}
	}
	check := func(limits ...usage.Limit) []Problem {
		m := Model{PublishedAt: now.Add(-time.Minute), Usage: &UsageView{Accounts: []AccountUsage{{
			Key: codex, Harness: usage.Codex, Limits: limits,
		}}}}
		problems, err := Check(m, DefaultConfig(), now)
		if err != nil {
			t.Fatal(err)
		}
		return problems
	}
	for _, row := range []struct {
		name   string
		limits []usage.Limit
		want   string
	}{
		{
			name: "a cap 93 percent used is the problem",
			limits: []usage.Limit{func() usage.Limit {
				l := capAt("spend cap", "fresh", now.Add(-time.Minute))
				l.UsedPercent = ptrFloat(93)
				return l
			}()},
			want: "account Codex ~/workspace/.home/codex: 93% of 100% used (7% left)",
		},
		{
			name: "a cap 80 percent used stays quiet",
			limits: []usage.Limit{func() usage.Limit {
				l := capAt("spend cap", "fresh", now.Add(-time.Minute))
				l.UsedPercent = ptrFloat(80)
				return l
			}()},
		},
		{
			name: "a stale cap fact stays quiet",
			limits: []usage.Limit{func() usage.Limit {
				l := capAt("spend cap", "stale", now.Add(-20*time.Minute))
				l.UsedPercent = ptrFloat(93)
				return l
			}()},
		},
		{
			name: "a newer half-used cap outranks an older 95 percent one",
			limits: []usage.Limit{
				func() usage.Limit {
					l := capAt("spend cap", "fresh", now.Add(-5*time.Minute))
					l.UsedPercent = ptrFloat(95)
					return l
				}(),
				func() usage.Limit {
					l := capAt("spend cap", "fresh", now.Add(-time.Minute))
					l.UsedPercent = ptrFloat(50)
					return l
				}(),
			},
		},
		{
			name: "exact cap figures are short and keep a small remainder visible",
			limits: []usage.Limit{func() usage.Limit {
				l := capAt("spend cap", "fresh", now.Add(-time.Minute))
				l.Used, l.Cap = "999.468299984932", "1000"
				return l
			}()},
			want: "account Codex ~/workspace/.home/codex: 999.4 of 1000 used (under 0.1% left)",
		},
		{
			name: "exactly one tenth of one percent left is not below one tenth",
			limits: []usage.Limit{func() usage.Limit {
				l := capAt("spend cap", "fresh", now.Add(-time.Minute))
				l.Used, l.Cap = "999", "1000"
				return l
			}()},
			want: "account Codex ~/workspace/.home/codex: 999 of 1000 used (0.1% left)",
		},
		{
			name: "an old reading inside its reset period is still the cap fact",
			limits: []usage.Limit{func() usage.Limit {
				l := capAt("spend cap", "fresh", now.Add(-3*time.Hour))
				l.Used, l.Cap = "993", "1000"
				resets := time.Date(2026, 11, 28, 14, 0, 0, 0, time.Local)
				l.ResetsAt = &resets
				return l
			}()},
			want: "account Codex ~/workspace/.home/codex: 993 of 1000 used (0.7% left), resets 14:00",
		},
		{
			name: "a cap without a reset whose own reading is 16 minutes old stays quiet",
			limits: []usage.Limit{func() usage.Limit {
				l := capAt("spend cap", "fresh", now.Add(-16*time.Minute))
				l.UsedPercent = ptrFloat(93)
				return l
			}()},
		},
		{
			name: "exact cap figures print raw with the share left",
			limits: []usage.Limit{func() usage.Limit {
				l := capAt("spend cap", "fresh", now.Add(-time.Minute))
				l.Used, l.Cap = "993", "1000"
				// resetTime prints the local clock; fix the reset at 14:00
				// local so the expected line holds in every zone.
				resets := time.Date(2026, 12, 1, 14, 0, 0, 0, time.Local)
				l.ResetsAt = &resets
				return l
			}()},
			want: "account Codex ~/workspace/.home/codex: 993 of 1000 used (0.7% left), resets Dec 1 14:00",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			problems := check(row.limits...)
			if row.want == "" {
				if len(problems) != 0 {
					t.Fatalf("false near-cap problem: %+v", problems)
				}
				return
			}
			if len(problems) != 1 || problems[0].Kind != ProblemAccountNearCap || problems[0].Text != row.want {
				t.Fatalf("problems = %+v, want one %s with text %q", problems, ProblemAccountNearCap, row.want)
			}
		})
	}
}

// One notice per account while it is near cap. Neither verbose figures nor
// a one-second provider reset timestamp change its identity; use dropping
// below the threshold clears the delivered record for a later occurrence.
func TestAccountNearCapIncidentKeysOnAccountAndReset(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	resets := now.Add(3 * 24 * time.Hour)
	p := func(reset *time.Time) Problem {
		l := usage.Limit{Kind: "cap", Name: "spend cap", Status: "fresh", Used: "991", Cap: "1000",
			ResetsAt: reset, AsOf: now.Add(-time.Minute)}
		m := Model{PublishedAt: now.Add(-time.Minute), Usage: &UsageView{Accounts: []AccountUsage{{
			Key: usage.Codex + ":~/workspace/.home/codex", Harness: usage.Codex, Limits: []usage.Limit{l},
		}}}}
		problems, err := Check(m, DefaultConfig(), now)
		if err != nil || len(problems) != 1 {
			t.Fatalf("problems = %+v err = %v", problems, err)
		}
		return problems[0]
	}
	first := p(&resets)
	again := p(&resets)
	if again.Incident() != first.Incident() || first.Incident() == "" {
		t.Fatalf("the same period changed incident identity: %q vs %q", again.Incident(), first.Incident())
	}
	next := resets.Add(time.Second)
	// Codex has moved resets_at by one second between readings; that is
	// not a new account condition and must not repeat the notice.
	if other := p(&next).Incident(); other != first.Incident() {
		t.Fatalf("a one-second reset change made another incident: %q vs %q", other, first.Incident())
	}
	otherAccount := p(&resets)
	otherAccount.Account = "codex:~/other-home"
	if otherAccount.Incident() == first.Incident() {
		t.Fatal("two accounts share a near-cap incident identity")
	}
}

func ptrFloat(f float64) *float64 { return &f }

// m0ef, 2026-11-28: three seats read "idle with ready work" while each was
// working. The ops seat's harness keeps its sessions in a home the board
// does not read, so it had no usage record; missing evidence read as
// neglect. A seat with no work source never raises ready_not_started.
func TestCheckNotMeasuredSeatNeverNeglectsReadyWork(t *testing.T) {
	now := time.Date(2026, 11, 28, 11, 45, 0, 0, time.UTC)
	cfg := DefaultConfig()
	// Sent three minutes ago, no reply, and a home the usage readers do
	// not cover: the 11:21 alarm.
	pi := RosterAgent{RosterEntry: RosterEntry{
		Session: "session1", Handle: "pi-builder3", ValidHandle: true, Counted: true, Harness: "pi",
		PresenceStatus: "active", PresenceSource: "notifier_live", PresenceAgeSeconds: (2 * time.Minute).Seconds(),
	}}
	st := newStation(&Model{}, pi, true, now, cfg, now)
	if st.WorkMeasured || st.State != StationNotMeasured {
		t.Fatalf("newly sent seat: measured=%v state=%q (%s)", st.WorkMeasured, st.State, st.StateWhy)
	}
	card := Card{ID: "one", Title: "Task", Stage: StageReady, StageSince: now.Add(-3 * time.Minute)}
	m := Model{PublishedAt: now.Add(-time.Minute),
		Stations: []Station{st},
		Columns:  []ColumnView{{ID: "todo", Cards: []Card{card}}}}
	m.Stations[0].Now = []string{"one"}
	problems, err := Check(m, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %+v, want none: missing work evidence is not neglect", problems)
	}
}

// m0ef, 2026-11-28: a measured seat with a ready card, past the grace and
// silent the whole time, is the true alarm the grace must keep.
func TestCheckMeasuredSilentSeatPastGraceRaisesReadyNotBegun(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	st := Station{Session: "s1", Handle: "builder", State: StationQuiet, StateWhy: "nothing seen inside 30m0s",
		WorkMeasured: true, WorkActivity: now.Add(-time.Hour), LastActivity: now.Add(-time.Hour),
		Now: []string{"one"}}
	card := Card{ID: "one", Title: "Task", Stage: StageReady, StageSince: now.Add(-45 * time.Minute)}
	m := Model{PublishedAt: now.Add(-time.Minute),
		Stations: []Station{st},
		Columns:  []ColumnView{{ID: "todo", Cards: []Card{card}}}}
	problems, err := Check(m, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Kind != ProblemReadyNotBegun {
		t.Fatalf("problems = %+v, want one %s", problems, ProblemReadyNotBegun)
	}
}

// Review ruling 2026-11-28 (P1-2 regression shape): a measured seat idle
// for 2 h with a card ready 3 h raises one alarm even though the seat
// attended its mailbox 2 h ago - both windows end at now.
func TestCheckReadyAlarmWhenIdleSeatPastGrace(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	st := Station{Session: "s1", Handle: "builder", State: StationQuiet, StateWhy: "Usage 2 h ago.",
		WorkMeasured: true, WorkActivity: now.Add(-2 * time.Hour), LastActivity: now.Add(-2 * time.Hour),
		EvidenceAt: now.Add(-2 * time.Hour), Now: []string{"one"}}
	card := Card{ID: "one", Title: "Task", Stage: StageReady, StageSince: now.Add(-3 * time.Hour)}
	m := Model{PublishedAt: now.Add(-time.Minute),
		Stations: []Station{st},
		Columns:  []ColumnView{{ID: "todo", Cards: []Card{card}}}}
	problems, err := Check(m, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Kind != ProblemReadyNotBegun {
		t.Fatalf("problems = %+v, want one %s", problems, ProblemReadyNotBegun)
	}
}

// The second half of the shape: a pull-request item updated 3 min ago must
// not hide the alarm; the tracker item updated 3 h ago is the card's clock.
func TestCheckReadyAlarmIgnoresPullRequestItemUpdates(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	st := Station{Session: "s1", Handle: "builder", State: StationQuiet, StateWhy: "Usage 2 h ago.",
		WorkMeasured: true, WorkActivity: now.Add(-2 * time.Hour), LastActivity: now.Add(-2 * time.Hour),
		EvidenceAt: now.Add(-2 * time.Hour), Now: []string{"one"}}
	card := Card{ID: "one", Title: "Task", Stage: StageReady, StageSince: now.Add(-3 * time.Hour),
		UpdatedAt: now.Add(-3 * time.Minute),
		Items: []Item{
			{Source: "forge", Ref: Ref{Kind: RefForge, ID: "pr-1"}, UpdatedAt: now.Add(-3 * time.Minute)},
			{Source: "beads", Ref: Ref{Kind: RefBead, ID: "check-r2"}, UpdatedAt: now.Add(-3 * time.Hour)},
		}}
	m := Model{PublishedAt: now.Add(-time.Minute),
		Stations: []Station{st},
		Columns:  []ColumnView{{ID: "todo", Cards: []Card{card}}}}
	problems, err := Check(m, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Kind != ProblemReadyNotBegun {
		t.Fatalf("problems = %+v, want one %s: a pull request with running checks resets Card.UpdatedAt, not the clock", problems, ProblemReadyNotBegun)
	}
}

// P1-3 regression, 2026-11-28: `amq-board check --as worker` removed the
// real agent worker from the Floor in every session, with its alarms. The
// handle folds out only when it is no seat by evidence; the seat that
// owns the card stays and its ready-work alarm still fires.
func TestFloorKeepsNotifierHandleThatOwnsWork(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	s := Snapshot{Generation: 1, PublishedAt: now, Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Messages: map[string]Message{}}
	s.Input.Results = []NamedResult{{Name: "amq", Result: Result{
		Status: StatusOK, ObservedAt: now,
		AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "session1", Path: "/q/session1"}, {Name: "session2", Path: "/q/session2"}}},
		Roster: []RosterEntry{
			// The real agent: live wake, usage two hours old - a seat.
			{Session: "session1", Handle: "worker", ValidHandle: true, Counted: true, PresenceStatus: "active", PresenceSource: "notifier_live", PresenceAgeSeconds: (5 * time.Minute).Seconds()},
			// The observer in another session: no wake, no usage - folds out.
			{Session: "session2", Handle: "worker", ValidHandle: true, Counted: true, PresenceStatus: "active"},
		},
	}}}
	// The tracker task: queued (Ready), owned by the real seat, its bead
	// item last updated three hours ago - the neglect clock.
	s.Tasks["one"] = Task{ID: "one", Title: "Task", Authority: "bead", ObservedAt: now,
		Fact: Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "check-r3"}, Title: "Task",
			State: StateQueued, Owner: Owner{Kind: OwnerAgent, Session: "session1", Handle: "worker"},
			Reason: Reason{Since: now.Add(-3 * time.Hour)}, UpdatedAt: now.Add(-3 * time.Hour)}}
	s.NotifierHandle = "worker"
	// The usage reader covers the seat, two hours old: measured, Quiet.
	s.Usage = &UsageView{Accounts: []AccountUsage{{
		Key: "pi:~/.pi", Harness: "pi",
		Workers: []WorkerUsage{{Session: "session1", Handle: "worker", Usage: []Usage{{Window: usage.Window5h, AsOf: now.Add(-2 * time.Hour)}}}},
	}}}
	m := s.Project(cfg, now, "test")
	if len(m.Stations) != 1 || m.Stations[0].Session != "session1" {
		t.Fatalf("stations = %+v, want only the session1 seat; the observer folds out", m.Stations)
	}
	if len(m.Stations[0].Now) != 1 {
		t.Fatalf("station owns %+v, want the card", m.Stations[0].Now)
	}
	// The seat's usage is two hours old: measured, Quiet, past the grace
	// with no fact since - the alarm fires from the seat --as kept.
	problems, err := Check(m, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Kind != ProblemReadyNotBegun {
		t.Fatalf("problems = %+v, want one %s", problems, ProblemReadyNotBegun)
	}
}

// 02mv: a sessionless task with a trailer-linked PR was called unstarted by
// the quiet namesake of the seat that had just sent mail.
func TestAssignedWorkUsesPublishedPRAndSharedSeatActivity(t *testing.T) {
	now := time.Date(2026, 12, 9, 13, 30, 0, 0, time.UTC)
	old := now.Add(-time.Hour)
	fact := Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-task"}, State: StateQueued,
		Owner: Owner{Kind: OwnerAgent, Handle: "worker"}, UpdatedAt: old, Reason: Reason{Since: old}}
	s := Snapshot{Generation: 1, PublishedAt: now, Tasks: map[string]Task{
		"task": {ID: "task", Title: "Assigned task", Authority: "beads", Fact: fact},
	}}
	roster := []RosterEntry{
		{Session: "active", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastSentAt: now.Add(-10 * time.Minute)},
		{Session: "quiet", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live"},
	}
	s.Input.Results = []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, Roster: roster,
		AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "active"}, {Name: "quiet"}}}}}}
	workers := []WorkerUsage{}
	for _, r := range roster {
		workers = append(workers, WorkerUsage{Session: r.Session, Handle: r.Handle, Usage: []Usage{{Window: usage.Window5h, AsOf: old}}})
	}
	s.Usage = &UsageView{Accounts: []AccountUsage{{Key: "pi:test", Harness: "pi", Workers: workers}}}
	check := func(want Stage) {
		t.Helper()
		m := s.ProjectCheck(DefaultConfig(), now, Freshness{})
		if stage := m.FlowCards()["task"].Stage; stage != want {
			t.Errorf("task stage = %s, want %s", stage, want)
		}
		problems, err := Check(m, m.Config, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, problem := range problems {
			if problem.Kind == ProblemReadyNotBegun || problem.Kind == ProblemNotWorked {
				t.Errorf("false inactivity notice: %+v", problem)
			}
		}
	}
	check(StageReady)
	task := s.Tasks["task"]
	task.Fact.State = StateActive
	s.Tasks["task"] = task
	check(StageInProgress)
	pr := radarCard("", "", "").Items[0]
	pr.Relations = []Relation{{Kind: RelationSameWork, To: fact.Ref, Basis: "pr_trailer"}}
	s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}})
	check(StageInReview)
}

// The terminal board showed every overdue owner question as permission to take a default.
func TestOverdueOwnerQuestionNamesTheSendersAction(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ruling bool
		want   string
	}{
		{"plain question", false, "reads the thread and follows up"},
		{"ruling", true, "takes the stated default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ask := Ask{Key: "q", Kind: "question", Ruling: tc.ruling, Human: true, ReplyBy: requestNow.Add(-time.Hour)}
			problems, err := Check(Model{PublishedAt: requestNow, Asks: []Ask{ask}}, DefaultConfig(), requestNow)
			if err != nil || len(problems) != 1 || problems[0].Kind != ProblemReplyOverdue || !strings.Contains(problems[0].Text, tc.want) {
				t.Fatalf("overdue action = %+v, %v", problems, err)
			}
		})
	}
}

// Review round two of the prompt-wait check: both marker states past
// dialog_wait report, an unconfirmed one as a may; the incident key is the
// marker's own opened_at, so one prompt syncs once across snapshots whose
// read times differ; a marker with no opened_at shares one unknown key.
func TestCheckReportsAWaitingPromptOnce(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	station := func(d *SeatDialog) Model {
		return Model{PublishedAt: now, Stations: []Station{{
			Session: "s1", Handle: "builder", State: StationDialog, Dialog: d,
			StateWhy: "its terminal shows a prompt",
		}}}
	}
	problems, err := Check(station(&SeatDialog{State: "open", OpenedAt: now.Add(-12 * time.Minute), What: "Bash"}), cfg, now)
	if err != nil || len(problems) != 1 || problems[0].Kind != ProblemSeatWaitsOnDialog {
		t.Fatalf("problems = %+v, %v; want one prompt wait", problems, err)
	}
	if problems[0].Text != "s1/builder waits on a prompt, 12 min" {
		t.Fatalf("text = %q", problems[0].Text)
	}
	key := problems[0].Incident()

	// The same marker, snapshotted three minutes later: the key is the
	// marker's opened_at, so the incident does not move.
	later, err := Check(station(&SeatDialog{State: "open", OpenedAt: now.Add(-12 * time.Minute), What: "Bash"}), cfg, now.Add(3*time.Minute))
	if err != nil || len(later) != 1 || later[0].Incident() != key {
		t.Fatalf("problems = %+v, %v; the key must not move with the read time", later, err)
	}

	// An unconfirmed marker 3 hours old is the field case: a may, past
	// the threshold, with the may words.
	may, err := Check(station(&SeatDialog{State: "unconfirmed", OpenedAt: now.Add(-3 * time.Hour), What: "shell"}), cfg, now)
	if err != nil || len(may) != 1 || may[0].Kind != ProblemSeatWaitsOnDialog {
		t.Fatalf("problems = %+v, %v; want the unconfirmed marker reported", may, err)
	}
	if may[0].Text != "s1/builder may still wait on a prompt, opened 3 h ago, not confirmed" {
		t.Fatalf("text = %q, want the may words", may[0].Text)
	}
	if may[0].Incident() == key {
		t.Fatal("an open prompt and an unconfirmed marker share one incident identity")
	}

	// A marker with no opened_at shares one unknown key: one notice, and
	// a later read does not notice again.
	unknown, err := Check(station(&SeatDialog{State: "unconfirmed"}), cfg, now)
	if err != nil || len(unknown) != 1 || unknown[0].CardID != "unknown" {
		t.Fatalf("problems = %+v, %v; want one unknown-key incident", unknown, err)
	}
	again, err := Check(station(&SeatDialog{State: "unconfirmed"}), cfg, now.Add(30*time.Second))
	if err != nil || len(again) != 1 || again[0].Incident() != unknown[0].Incident() {
		t.Fatalf("problems = %+v, %v; the unknown key must not move", again, err)
	}

	// The session always identifies the seat whose directory holds the
	// marker, even when an unqualified card makes this handle ambiguous.
	ambiguous := Model{PublishedAt: now, Stations: []Station{{
		Session: "s1", Handle: "builder", HandleSessions: 2, State: StationDialogMay,
		Dialog: &SeatDialog{State: "unconfirmed", OpenedAt: now.Add(-3 * time.Hour)},
	}}}
	withSession, err := Check(ambiguous, cfg, now)
	if err != nil || len(withSession) != 1 {
		t.Fatalf("ambiguous prompt = %+v, %v; want one prompt problem", withSession, err)
	}
	if got, want := withSession[0].Text, "s1/builder may still wait on a prompt, opened 3 h ago, not confirmed"; got != want {
		t.Fatalf("ambiguous prompt text = %q, want %q", got, want)
	}
	if got, want := withSession[0].Incident(), `["seat_waits_on_dialog","s1","builder","2026-11-28T09:00:00Z"]`; got != want {
		t.Fatalf("ambiguous prompt incident = %q, want %q", got, want)
	}

	// Under the threshold: no problem.
	quiet, err := Check(station(&SeatDialog{State: "open", OpenedAt: now.Add(-time.Minute)}), cfg, now)
	if err != nil || len(quiet) != 0 {
		t.Fatalf("problems = %+v, %v; want none under dialog_wait", quiet, err)
	}
}

// Regression (ukaw): dismissing an overdue request left its alert on the board.
func TestCheckSkipsDismissedOverdueRequest(t *testing.T) {
	now := requestNow
	overdue := func(id string) Message {
		m := requestMessage(id, "todo", "work", "lead", []string{"worker"}, "s1", now.Add(-time.Hour))
		m.ReplyBy = now.Add(-time.Minute).Format(time.RFC3339)
		return m
	}
	dismissed, active := overdue("dismissed"), overdue("active")
	s := requestSnapshot(dismissed, active)
	s.PublishedAt = now
	s.Dismissed[dismissed.Key] = true

	cfg := DefaultConfig()
	problems, err := Check(s.ProjectCheck(cfg, now, Freshness{}), cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Kind != ProblemReplyOverdue || problems[0].Request != active.Key {
		t.Fatalf("problems = %+v, want only the active request overdue", problems)
	}
}

// A request from a project this board cannot reach (not a peer, or a peer
// whose queue root is gone) is nobody's overdue work: no check problem
// names it, the fact shows once per project on the Requests view and the
// Floor, and thread open marks it. Field report 2026-11-29: 11 officelab
// requests aged as overdue for a project that could not route to them.
func TestCheckRequesterUnreachableIsNeverOverdue(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	ask := requestMessage("ask", "question", "decision", "reviewer", []string{reservedHuman}, "s1", now.Add(-26*time.Hour))
	ask.ReplyProject = "officelab"
	ask.ReplyTo = "reviewer@s1"
	ask.ReplyBy = now.Add(-time.Hour).Format(time.RFC3339)
	// Review of PR 1709: the news clock follows the reply clock in both
	// unreachable states, and both return when the peer returns.
	ask.NewsBy = ask.ReplyBy
	for _, name := range []string{"missing peer", "configured peer with no root"} {
		t.Run(name, func(t *testing.T) {
			s := requestSnapshot(ask)
			s.PublishedAt = now
			for i := range s.Input.Results {
				if s.Input.Results[i].Name != "amq" {
					continue
				}
				if s.Input.Results[i].Result.AMQ == nil {
					s.Input.Results[i].Result.AMQ = &AMQContext{}
				}
				if name == "missing peer" {
					break
				}
				s.Input.Results[i].Result.AMQ.Peers = []string{"officelab"}
				s.Input.Results[i].Result.AMQ.PeerRootsGone = []string{"officelab"}
			}
			check := func() []Problem {
				m := s.Project(DefaultConfig(), now, "proj")
				m.PublishedAt = now
				problems, err := Check(m, DefaultConfig(), now)
				if err != nil {
					t.Fatal(err)
				}
				var out []Problem
				for _, p := range problems {
					if p.Kind == ProblemReplyOverdue || p.Kind == ProblemNewsOverdue {
						out = append(out, p)
					}
				}
				return out
			}
			if got := check(); len(got) != 0 {
				t.Fatalf("unreachable requester raised %+v", got)
			}
			for i := range s.Input.Results {
				if s.Input.Results[i].Name == "amq" {
					s.Input.Results[i].Result.AMQ.Peers = []string{"officelab"}
					s.Input.Results[i].Result.AMQ.PeerRootsGone = nil
				}
			}
			if got := check(); len(got) != 2 {
				t.Fatalf("reachable peer's clocks = %+v, want both restored", got)
			}
		})
	}
	m := requestSnapshot(ask).Project(DefaultConfig(), now, "proj")
	if len(m.Asks) != 1 || m.Asks[0].From.Project != "officelab" {
		t.Fatalf("asks = %+v, want one with requester project officelab", m.Asks)
	}
	m.PublishedAt = now
	// The snapshot has no peers configured, so officelab is unreachable.
	got, err := Check(m, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range got {
		if p.Kind == ProblemReplyOverdue || p.Kind == ProblemNewsOverdue {
			t.Fatalf("unreachable requester raised %s: %+v", p.Kind, p)
		}
	}
	// One fact per project, on the Requests view and the Floor.
	want := "1 request from officelab cannot be answered: it is not a peer of this project."
	if len(m.UnreachableRequesters) != 1 || m.UnreachableRequesters[0].Count != 1 || m.UnreachableRequesters[0].RootGone {
		t.Fatalf("unreachable = %+v, want one officelab, count 1", m.UnreachableRequesters)
	}
	if s := unreachableRequesterSentence(m.UnreachableRequesters[0]); s != want {
		t.Fatalf("sentence = %q, want %q", s, want)
	}
	text, _ := renderFaces(t, m)
	if !strings.Contains(text, "== Floor ==\n") || !strings.Contains(text, "\n  "+want+"\n") {
		t.Errorf("the Floor and Requests text miss the fact:\n%s", text)
	}
	// A configured peer whose root is gone gets the same treatment with
	// the gone sentence, and a peer that is reachable never shows.
	m.UnreachableRequesters = []UnreachableRequester{{Project: "goneproj", Count: 2, RootGone: true}}
	if s := unreachableRequesterSentence(m.UnreachableRequesters[0]); s != "2 requests from goneproj cannot be answered: its queue root is gone." {
		t.Fatalf("gone sentence = %q", s)
	}
}

// Regression (qg6r review): published snapshots must attach an atomic,
// db-scoped, actor-bound claim action so Snapshot.Project -> nextViewFields
// and Snapshot.ProjectCheck -> Check both see unassigned ready beads.
func TestCheckIdleSeatReadyWorkAndReadyQueueLow(t *testing.T) {
	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	dbPath := "/tmp/demo-beads/beads.db"
	beadFact := Item{
		Source:    "beads",
		Namespace: dbPath,
		Ref:       Ref{Kind: RefBead, ID: "demo-r1"},
		Title:     "Pull ready work",
		State:     StateOpenUnowned,
		Owner:     Owner{Kind: OwnerNone},
		UpdatedAt: now.Add(-time.Hour),
		Reason:    Reason{Since: now.Add(-time.Hour)},
		Evidence:  []Evidence{{Field: "priority", Value: "P1"}},
	}
	snap := Snapshot{
		Schema:      SnapshotSchema,
		BaseRoot:    "/work/.agent-mail",
		Generation:  1,
		PublishedAt: now,
		Input: Input{
			Known:  map[string]string{"demo-r1": "open"},
			Config: DefaultConfig(),
			Now:    now,
			Results: []NamedResult{
				{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now, Namespace: dbPath}},
				{Name: "amq", Result: Result{
					Status: StatusOK, ObservedAt: now,
					AMQ: &AMQContext{BaseRoot: "/work/.agent-mail", Sessions: []SessionInfo{{Name: "s1"}}},
					Roster: []RosterEntry{{
						Session: "s1", Handle: "builder", ValidHandle: true,
						Counted: true, PresenceSource: "notifier_live",
						LastReadAt: now.Add(-2 * time.Hour),
					}},
				}},
			},
		},
		Facts: map[string]AliasFact{
			"beads:demo-r1": {Fact: beadFact, ObservedAt: now},
		},
		Tasks: map[string]Task{
			"bead:demo-r1": {
				ID:         "bead:demo-r1",
				Title:      beadFact.Title,
				Authority:  "beads:demo-r1",
				Aliases:    []string{"beads:demo-r1"},
				Fact:       beadFact,
				ObservedAt: now,
			},
		},
	}

	projected := snap.Project(DefaultConfig(), now, "test")
	fields := nextViewFields(projected)
	cards, _ := fields["cards"].([]viewCard)
	wantNextCmd := `bd --actor "${AM_ME:?set AM_ME}" update demo-r1 --claim`
	if len(cards) != 1 || len(cards[0].Actions) < 2 || !strings.Contains(cards[0].Actions[1].Command, wantNextCmd) || !strings.Contains(cards[0].Actions[1].Command, `cd -P -- "${AM_BASE_ROOT:?}/.."`) {
		t.Fatalf("published next view cards = %+v, want wrapped claim %q", cards, wantNextCmd)
	}
	for _, action := range cards[0].Actions {
		if strings.Contains(action.Command, dbPath) || strings.Contains(strings.Join(action.Argv, "\x00"), dbPath) {
			t.Fatalf("saved bead namespace reached a public action: %+v", action)
		}
	}

	checkModel := snap.ProjectCheck(DefaultConfig(), now, Freshness{})
	problems, err := Check(checkModel, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	wantSeatCmd := `bd --actor "${AM_ME:?set AM_ME}" update demo-r1 --claim`
	if len(problems) != 1 || problems[0].Kind != ProblemIdleSeatReadyWork || problems[0].Handle != "builder" || problems[0].CardID != "bead:demo-r1" || !strings.Contains(problems[0].Text, wantSeatCmd) || !strings.Contains(problems[0].Text, "--me builder") || !strings.Contains(problems[0].Text, `cd -P -- "${AM_BASE_ROOT:?}/.."`) {
		t.Fatalf("published idle seat ready work = %+v, want seat-bound %q", problems, wantSeatCmd)
	}

	// A local dispatch lead selects the coordinated work thread: neither a
	// direct bead claim nor this machine's absolute tracker path leaks out.
	problems, err = checkDispatch(checkModel, DefaultConfig(), now, true)
	if err != nil || len(problems) != 1 || !strings.Contains(problems[0].Text, "Run `amq dispatch next`") || strings.Contains(problems[0].Text, wantSeatCmd) || strings.Contains(problems[0].Text, dbPath) {
		t.Fatalf("configured idle-seat dispatch remedy = %+v, err=%v", problems, err)
	}
	// Regression from ggei on 0.249.0: declared coordination roles are
	// not available dispatch builders. Role comes from the roster entry,
	// never from a seat's handle text.
	for _, row := range []struct {
		role, handle string
		wantIdle     bool
	}{
		{role: "lead", handle: "ordinary-seat"},
		{role: "coordinator", handle: "ordinary-seat"},
		{role: "reviewer", handle: "ordinary-seat"},
		{role: "consultant", handle: "ordinary-seat"},
		{role: "builder", handle: "lead-named-seat", wantIdle: true},
		{role: "coder", handle: "ordinary-seat", wantIdle: true},
		{handle: "lead-named-seat", wantIdle: true},
	} {
		roleSnap := snap
		roleSnap.Input.Results = append([]NamedResult(nil), snap.Input.Results...)
		for i := range roleSnap.Input.Results {
			if roleSnap.Input.Results[i].Name != "amq" {
				continue
			}
			result := roleSnap.Input.Results[i].Result
			result.Roster = append([]RosterEntry(nil), result.Roster...)
			result.Roster[0].Role = row.role
			result.Roster[0].Handle = row.handle
			roleSnap.Input.Results[i].Result = result
		}
		roleModel := roleSnap.ProjectCheck(DefaultConfig(), now, Freshness{})
		if len(roleModel.Stations) != 1 || roleModel.Stations[0].Role != row.role {
			t.Fatalf("role %q did not reach Station: %+v", row.role, roleModel.Stations)
		}
		roleProblems, err := checkDispatch(roleModel, DefaultConfig(), now, true)
		if err != nil {
			t.Fatal(err)
		}
		var idle bool
		for _, problem := range roleProblems {
			if problem.Kind == ProblemIdleSeatReadyWork || problem.Kind == ProblemReadyQueueLow {
				idle = true
			}
		}
		if idle != row.wantIdle {
			t.Errorf("role %q handle %q idle = %v, want %v: %+v", row.role, row.handle, idle, row.wantIdle, roleProblems)
		}
	}

	// Next-view claim actions remain independent of the public floor text.
	if !strings.Contains(cards[0].Actions[1].Command, wantNextCmd) {
		t.Fatal("the generic dispatch remedy changed other card actions")
	}

	// Regression from l2cj on 0.249.0: a quiet seat still holds an
	// in-progress tracker card while its PR is in review. ActiveFor refuses
	// another pull even though the projected stage is no longer in_progress.
	pr := radarCard("1234567890123456789012345678901234567890", "REVIEW_REQUIRED", "PENDING").Items[0]
	pr.Relations = []Relation{{Kind: RelationSameWork, To: Ref{Kind: RefBead, ID: "demo-held"}, Basis: "pr_trailer"}}
	heldSnap := snap
	heldSnap.Tasks = map[string]Task{}
	for id, task := range snap.Tasks {
		heldSnap.Tasks[id] = task
	}
	heldSnap.Input.Known = map[string]string{"demo-r1": "open", "demo-held": "in_progress"}
	heldFact := Item{
		Source: "beads", Namespace: dbPath, Ref: Ref{Kind: RefBead, ID: "demo-held"},
		Title: "Held in review", State: StateActive,
		Owner: Owner{Kind: OwnerAgent, Handle: "builder"}, UpdatedAt: now,
	}
	heldSnap.Input.Results = append(append([]NamedResult(nil), snap.Input.Results...), NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}})
	heldSnap.Tasks["bead:demo-held"] = Task{ID: "bead:demo-held", Title: heldFact.Title, Authority: "beads:demo-held", Aliases: []string{"beads:demo-held"}, Fact: heldFact, ObservedAt: now}
	heldModel := heldSnap.ProjectCheck(DefaultConfig(), now, Freshness{})
	var heldCard *Card
	for i := range heldModel.Columns {
		for j := range heldModel.Columns[i].Cards {
			if heldModel.Columns[i].Cards[j].ID == "bead:demo-held" {
				heldCard = &heldModel.Columns[i].Cards[j]
			}
		}
	}
	if heldCard == nil || heldCard.Stage != StageInReview || len(heldModel.Stations) != 1 || heldModel.Stations[0].Now == nil {
		t.Fatalf("in-review projection = %+v, stations=%+v", heldCard, heldModel.Stations)
	}
	problems, err = checkDispatch(heldModel, DefaultConfig(), now, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("seat holding an in-review tracker card was told to pull: %+v", problems)
	}

	// ProjectCheck also exercises Build's mapping of this sessionless
	// tracker owner to its one session. A blocked in_progress card is still
	// returned by dispatch ActiveFor.
	blockedSnap := snap
	blockedSnap.Tasks = map[string]Task{}
	for id, task := range snap.Tasks {
		blockedSnap.Tasks[id] = task
	}
	blockedSnap.Input.Known = map[string]string{"demo-r1": "open", "demo-blocked": "in_progress"}
	blocked := heldFact
	blocked.Ref.ID = "demo-blocked"
	blocked.State = StateBlocked
	blocked.Evidence = []Evidence{{Field: "status", Value: "in_progress"}}
	blockedSnap.Tasks["bead:demo-blocked"] = Task{ID: "bead:demo-blocked", Title: blocked.Title, Authority: "beads:demo-blocked", Aliases: []string{"beads:demo-blocked"}, Fact: blocked, ObservedAt: now}
	blockedModel := blockedSnap.ProjectCheck(DefaultConfig(), now, Freshness{})
	var blockedCard *Card
	for i := range blockedModel.Columns {
		for j := range blockedModel.Columns[i].Cards {
			if blockedModel.Columns[i].Cards[j].ID == "bead:demo-blocked" {
				blockedCard = &blockedModel.Columns[i].Cards[j]
			}
		}
	}
	if blockedCard == nil || blockedCard.Stage != StageBlocked || len(blockedModel.Stations) != 1 || len(blockedModel.Stations[0].Now) != 1 || blockedModel.Stations[0].Now[0] != "bead:demo-blocked" {
		t.Fatalf("blocked projection = %+v, stations=%+v", blockedCard, blockedModel.Stations)
	}
	problems, err = checkDispatch(blockedModel, DefaultConfig(), now, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("seat holding a blocked in-progress tracker card was told to pull: %+v", problems)
	}

	// Regression #3144: neither an epic nor work behind an open blocker
	// should prevent a builder from pulling a ready task.
	t.Run("excluded tracker cards", func(t *testing.T) {
		task := blockedSnap.Tasks["bead:demo-blocked"]
		task.Fact.Evidence = append(task.Fact.Evidence, Evidence{Field: "open_blocker", Value: "demo-dep"})
		blockedSnap.Tasks[task.ID] = task
		epic := heldFact
		epic.Ref.ID = "demo-epic"
		epic.Evidence = []Evidence{{Field: "issue_type", Value: "epic"}}
		blockedSnap.Input.Known[epic.Ref.ID] = "in_progress"
		blockedSnap.Tasks["bead:demo-epic"] = Task{ID: "bead:demo-epic", Title: epic.Title, Authority: "beads:demo-epic", Aliases: []string{"beads:demo-epic"}, Fact: epic, ObservedAt: now}

		assignment := requestMessage("blocked-assignment", "todo", format.DispatchThreadID("demo-blocked"), "lead", []string{"builder"}, "s1", now.Add(-time.Hour))
		assignment.Context = map[string]any{format.TaskRefKey: "demo-blocked"}
		assignment.ReplyBy = now.Add(time.Hour).Format(time.RFC3339)
		blockedSnap.Messages = map[string]Message{assignment.Key: assignment}
		model := blockedSnap.ProjectCheck(DefaultConfig(), now, Freshness{})
		problems, err := checkDispatch(model, DefaultConfig(), now, true)
		if err != nil || len(problems) != 1 || problems[0].Kind != ProblemIdleSeatReadyWork || problems[0].Handle != "builder" {
			t.Fatalf("want idle builder, got %+v, err=%v", problems, err)
		}
		data, err := json.Marshal(model.Stations)
		if err != nil || !strings.Contains(string(data), `"not_counted":["demo-blocked (blocked by demo-dep)","demo-epic (epic)"]`) {
			t.Fatalf("missing excluded tracker cards in %s, err=%v", data, err)
		}
	})

	// An idle seat with an open todo is not free.
	checkModel.openWork = []openWorkAsk{{Key: "k-todo", Kind: "todo", Subject: "Active task", Owner: Participant{Session: "s1", Handle: "builder"}, Opened: now.Add(-10 * time.Minute)}}
	problems, err = Check(checkModel, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("seat with open todo raised %+v", problems)
	}

	// An otherwise quiet seat with a proven queued doorbell turn is not offered for idle work.
	checkModel.openWork = nil
	checkModel.Stations[0].DoorbellDelivery = &DoorbellDelivery{State: "queued", AttemptID: "doorbell-abc-1", Generation: "gen-1"}
	problems, err = Check(checkModel, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("quiet seat with proven queued doorbell raised %+v", problems)
	}
	checkModel.Stations[0].DoorbellDelivery = nil

	// Zero unassigned ready beads while a live seat is idle raises ready_queue_low.
	snap.Tasks = map[string]Task{}
	emptyModel := snap.ProjectCheck(DefaultConfig(), now, Freshness{})
	problems, err = Check(emptyModel, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Kind != ProblemReadyQueueLow || problems[0].Incident() != `["ready_queue_low"]` {
		t.Fatalf("ready queue low = %+v", problems)
	}

	// A project route with a control character or invalid session yields no
	// action. The private bead database path is never a command argument.
	for _, route := range []struct{ root, session string }{{root: "/tmp/bad\nroot"}, {root: "/tmp/root", session: "-bad"}} {
		if a, ok := ClaimBeadProject(route.root, route.session, Item{Ref: Ref{Kind: RefBead, ID: "demo-r1"}, Namespace: "/tmp/beads.db"}, "/tmp/beads.db", map[string]string{"demo-r1": "open"}); ok {
			t.Fatalf("ClaimBeadProject(%q, %q) = %+v, want refused", route.root, route.session, a)
		}
	}
}

// Regression (agent-message-queue-gnin, 2026-12-10 12:50Z field defect):
// a measured Working builder with no card and no open work must get an
// idle-seat pull once silent for ready_grace inside liveness_window, while
// an active builder (< ready_grace), a builder holding an open request, and
// in_progress_not_worked (still governed by liveness_window) stay quiet.
func TestCheckWorkingBuilderPullsAfterReadyGrace(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 55, 0, 0, time.UTC)
	dbPath := "/tmp/demo-beads/beads.db"
	root := "/work/.agent-mail/s1"
	readyBead := Item{
		Source:    "beads",
		Namespace: dbPath,
		Ref:       Ref{Kind: RefBead, ID: "demo-ready"},
		Title:     "Pull ready work",
		State:     StateOpenUnowned,
		Owner:     Owner{Kind: OwnerNone},
		UpdatedAt: now.Add(-time.Hour),
		Reason:    Reason{Since: now.Add(-time.Hour)},
		Evidence:  []Evidence{{Field: "priority", Value: "P1"}},
	}
	closedAsk := requestMessage("closed-work", "todo", "work/closed", "lead", []string{"builder"}, "s1", now.Add(-45*time.Minute))
	closedAsk.Root = root
	closedAsk.Copies = []MessageCopy{{Root: root, Session: "s1", Agents: []string{"lead", "builder"}}}
	closedAsk.Context = map[string]any{"task_ref": "demo-done"}

	openAsk := requestMessage("open-work", "todo", "p2p/builder2__lead", "lead", []string{"builder2"}, "s1", now.Add(-45*time.Minute))
	openAsk.Root = root
	openAsk.Copies = []MessageCopy{{Root: root, Session: "s1", Agents: []string{"lead", "builder2"}}}

	makeSnap := func(idleFor time.Duration, withInProgress bool) Snapshot {
		usageAt := now.Add(-idleFor)
		tasks := map[string]Task{
			"bead:demo-ready": {
				ID: "bead:demo-ready", Title: readyBead.Title,
				Authority: "beads:demo-ready", Aliases: []string{"beads:demo-ready"},
				Fact: readyBead, ObservedAt: now,
			},
		}
		facts := map[string]AliasFact{
			"beads:demo-ready": {Fact: readyBead, ObservedAt: now},
		}
		known := map[string]string{"demo-ready": "open", "demo-done": "closed"}
		if withInProgress {
			inProg := Item{
				Source: "beads", Namespace: dbPath, Ref: Ref{Kind: RefBead, ID: "demo-active"},
				Title: "Active card", State: StateActive,
				Owner:     Owner{Kind: OwnerAgent, Handle: "builder"},
				UpdatedAt: usageAt, Reason: Reason{Since: usageAt},
				Evidence: []Evidence{{Field: "status", Value: "in_progress"}},
			}
			tasks["bead:demo-active"] = Task{
				ID: "bead:demo-active", Title: inProg.Title,
				Authority: "beads:demo-active", Aliases: []string{"beads:demo-active"},
				Fact: inProg, ObservedAt: now,
			}
			facts["beads:demo-active"] = AliasFact{Fact: inProg, ObservedAt: now}
			known["demo-active"] = "in_progress"
		}
		return Snapshot{
			Schema:      SnapshotSchema,
			BaseRoot:    "/work/.agent-mail",
			Generation:  1,
			PublishedAt: now,
			Messages:    map[string]Message{closedAsk.Key: closedAsk, openAsk.Key: openAsk},
			Tasks:       tasks,
			Facts:       facts,
			Usage: &UsageView{Accounts: []AccountUsage{{
				Key: "pi-1", Harness: usage.Pi,
				Workers: []WorkerUsage{
					{Session: "s1", Handle: "builder", Usage: []Usage{{Window: usage.Window5h, AsOf: usageAt}}},
					{Session: "s1", Handle: "builder2", Usage: []Usage{{Window: usage.Window5h, AsOf: usageAt}}},
				},
			}}},
			Input: Input{
				Known:  known,
				Config: DefaultConfig(),
				Now:    now,
				Results: []NamedResult{
					{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now, Namespace: dbPath, BeadIDs: known}},
					{Name: "amq", Result: Result{
						Status: StatusOK, ObservedAt: now,
						AMQ: &AMQContext{
							BaseRoot: "/work/.agent-mail",
							Sessions: []SessionInfo{{Name: "s1", Path: root}},
							Conversations: []Conversation{
								{Session: "s1", Handle: "builder", Provider: usage.Pi, ID: "conv-1", State: "ready"},
								{Session: "s1", Handle: "builder2", Provider: usage.Pi, ID: "conv-2", State: "ready"},
							},
						},
						Roster: []RosterEntry{
							{Session: "s1", Handle: "builder", Role: "builder", Harness: usage.Pi, ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: usageAt},
							{Session: "s1", Handle: "builder2", Role: "builder", Harness: usage.Pi, ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: usageAt},
						},
					}},
				},
			},
		}
	}

	// 18m silent (past 15m ready_grace, inside 30m liveness_window):
	// builder (only a closed-bead ask) gets the pull; builder2 (unresolved open
	// request, matching drain --for-turn) does not.
	idleModel := makeSnap(18*time.Minute, false).ProjectCheck(DefaultConfig(), now, Freshness{})
	if len(idleModel.Stations) != 2 || idleModel.Stations[0].State != StationWorking || idleModel.Stations[1].State != StationWorking {
		t.Fatalf("stations = %+v, want both StationWorking", idleModel.Stations)
	}
	problems, err := checkDispatch(idleModel, DefaultConfig(), now, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Kind != ProblemIdleSeatReadyWork || problems[0].Handle != "builder" || !strings.Contains(problems[0].Text, "Run `amq dispatch next`") {
		t.Fatalf("18m silent working builders = %+v, want single idle_seat_ready_work for builder", problems)
	}

	// 10m silent (< 15m ready_grace): neither builder gets a pull.
	recentModel := makeSnap(10*time.Minute, false).ProjectCheck(DefaultConfig(), now, Freshness{})
	if problems, err := checkDispatch(recentModel, DefaultConfig(), now, true); err != nil || len(problems) != 0 {
		t.Fatalf("10m recent working builders = %+v, err=%v, want none", problems, err)
	}

	// 18m silent with an in-progress card: neither idle_seat_ready_work nor
	// in_progress_not_worked fires (liveness_window remains 30m).
	activeModel := makeSnap(18*time.Minute, true).ProjectCheck(DefaultConfig(), now, Freshness{})
	if problems, err := checkDispatch(activeModel, DefaultConfig(), now, true); err != nil || len(problems) != 0 {
		t.Fatalf("18m in-progress working builder = %+v, err=%v, want none", problems, err)
	}

	// 18m silent with an uncounted, unreadable inbox: affirmative mailbox
	// coverage is missing, so the working builder must not be declared idle.
	uncountedSnap := makeSnap(18*time.Minute, false)
	uncountedSnap.Input.Results[1].Result.Roster[0].Counted = false
	uncountedSnap.Input.Results[1].Result.Roster[0].CountError = "permission denied"
	uncountedModel := uncountedSnap.ProjectCheck(DefaultConfig(), now, Freshness{})
	if problems, err := checkDispatch(uncountedModel, DefaultConfig(), now, true); err != nil || len(problems) != 0 {
		t.Fatalf("18m uncounted working builder = %+v, err=%v, want none", problems, err)
	}
}

func TestOwnerWithdrawalClearsSilentSeatFromBoard(t *testing.T) {
	now := time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
	root := "/work/.agent-mail/s1"
	ask := requestMessage("orphan", "todo", "p2p/alpha__beta", "alpha", []string{"beta"}, "s1", now.Add(-24*time.Hour))
	ask.Root = root
	ask.Copies = []MessageCopy{{Root: root, Session: "s1", Agents: []string{"alpha", "beta"}}}
	withdraw := requestMessage("withdraw", "decision", ask.Thread, "user", []string{"beta"}, "s1", now, ask.ID)
	withdraw.Root = root
	withdraw.Context = map[string]any{"settled_for": "alpha", "settlement_reason": "both seats retired"}
	withdraw.Labels = []string{"settled-through"}
	withdraw.Copies = []MessageCopy{{Root: root, Session: "s1", Agents: []string{"beta", "user"}}}
	snap := Snapshot{
		Schema: SnapshotSchema, Generation: 1, PublishedAt: now,
		Messages: map[string]Message{ask.Key: ask},
		Tasks:    map[string]Task{}, Dismissed: map[string]bool{}, ActionCancelled: map[string]bool{}, Withdrawals: map[string]string{}, Facts: map[string]AliasFact{},
		Input: Input{Config: DefaultConfig(), Now: now, Results: []NamedResult{{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now}}, {Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: root}}}, Roster: []RosterEntry{{Session: "s1", Handle: "beta", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: now.Add(-2 * time.Hour)}}}}}},
	}
	problems, err := Check(snap.ProjectCheck(DefaultConfig(), now, Freshness{}), DefaultConfig(), now)
	// Reproduction: o7s6 found both-sides-retired silent rows repeating on
	// every board check with no owner action capable of withdrawing them.
	want := "amq thread settle --me user --requester alpha --thread p2p/alpha__beta --owed-by beta --older-than 0 --reason '<reason>'"
	if err != nil || len(problems) != 1 || problems[0].Kind != ProblemSeatSilentOnWork || !strings.Contains(problems[0].Text, want) || !strings.Contains(problems[0].Text, "amq env --session s1 --me user") {
		t.Fatalf("pre-withdrawal silent row/action = %+v; %v", problems, err)
	}
	// A pile of silent asks gets one dry-run-first owner action rather than
	// dozens of one-thread remedies.
	for i, requester := range []string{"alpha", "gamma"} {
		extra := ask
		extra.ID = fmt.Sprintf("orphan-%d", i)
		extra.Key = "/base#" + extra.ID
		extra.From = requester
		snap.Messages[extra.Key] = extra
	}
	problems, err = Check(snap.ProjectCheck(DefaultConfig(), now, Freshness{}), DefaultConfig(), now)
	bulk := "amq thread settle --me user --owed-by beta --all-requesters --reason '<reason>'"
	if err != nil || len(problems) != 3 || !strings.Contains(problems[0].Text, bulk) || !strings.Contains(problems[0].Text, "(dry run; append --yes to write)") {
		t.Fatalf("bulk owner withdrawal remedy = %+v; %v", problems, err)
	}
	for _, id := range []string{"orphan-0", "orphan-1"} {
		delete(snap.Messages, "/base#"+id)
	}

	snap.Messages[withdraw.Key] = withdraw
	problems, err = Check(snap.ProjectCheck(DefaultConfig(), now, Freshness{}), DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		if problem.Kind == ProblemSeatSilentOnWork {
			t.Fatalf("owner withdrawal left a silent row: %+v", problems)
		}
	}
	// agy review of o7s6: a human sibling on this same opener is neither
	// closed nor acknowledged by beta's withdrawal, and a same-named owner
	// in another session does not constitute the addressed participant.
	humanAsk := ask
	humanAsk.ID = "orphan-human"
	humanAsk.Key = "/base#" + humanAsk.ID
	humanAsk.To = []string{"beta", "user"}
	humanAsk.Copies = []MessageCopy{{Root: root, Session: "s1", Agents: []string{"alpha", "beta", "user"}}}

	// A same-project owner withdrawal delivered to beta@s2 cannot close
	// alpha@s1's beta or human obligations on the shared opener.
	foreign := withdraw
	foreign.ID = "foreign-withdrawal"
	foreign.Key = "/base#" + foreign.ID
	foreign.Refs = []string{humanAsk.ID}
	foreign.ReplyTo = "user@s1"
	foreign.Copies = []MessageCopy{{Root: root, Session: "s1", Agents: []string{"alpha", "user"}}, {Root: "/work/.agent-mail/s2", Session: "s2", Agents: []string{"beta", "user"}}}
	foreignEntry := obligationEntry(foreign, "")
	rows := thread.ReduceObligations(nil, []thread.Entry{obligationEntry(humanAsk, ""), foreignEntry}, time.Time{}, nil).Obligations
	if len(rows) != 2 || rows[0].Closed || rows[0].State != thread.StatePending || rows[0].Last != nil || rows[1].Closed || rows[1].State != thread.StatePending || rows[1].Last != nil {
		t.Fatalf("cross-session delivery changed scope or activity: %+v", rows)
	}

	// Same-session beta withdrawal closes beta, but user stays pending with
	// unchanged Last, as agy found on the sibling addressee of this opener.
	localWithdraw := withdraw
	localWithdraw.Refs = []string{humanAsk.ID}
	localWithdraw.Copies = []MessageCopy{{Root: root, Session: "s1", Agents: []string{"beta", "user"}}}
	rows = thread.ReduceObligations(nil, []thread.Entry{obligationEntry(humanAsk, ""), obligationEntry(localWithdraw, "")}, time.Time{}, nil).Obligations
	if len(rows) != 2 || !rows[0].Closed || rows[0].Owner.Handle != "beta" || rows[1].Closed || rows[1].State != thread.StatePending || rows[1].Last != nil {
		t.Fatalf("human sibling changed on beta withdrawal: %+v", rows)
	}
	// A separately scoped namesake recipient is never selected on handle
	// alone. Here the original ask retains its own direct reference.
	localWithdraw.Refs = []string{ask.ID}
	localWithdraw.Copies = []MessageCopy{{Root: "/work/.agent-mail/s2", Session: "s2", Agents: []string{"beta", "user"}}}
	rows = thread.ReduceObligations(nil, []thread.Entry{obligationEntry(ask, ""), obligationEntry(localWithdraw, "")}, time.Time{}, nil).Obligations
	if len(rows) != 1 || rows[0].Closed || rows[0].State != thread.StatePending || rows[0].Last != nil {
		t.Fatalf("unaddressed withdrawal settled namesake: %+v", rows)
	}

}

func TestCheckSeatSilentOnWork(t *testing.T) {
	now := time.Date(2026, 12, 8, 21, 30, 0, 0, time.UTC)
	base := "/work/.agent-mail"
	sessionRoot := base + "/s1"
	msgKey := base + "#req-1"
	openMsg := func(kind string, opened time.Time) Message {
		return Message{
			Namespace: base,
			Key:       msgKey,
			Root:      sessionRoot,
			ID:        "req-1",
			Thread:    "p2p/builder__lead",
			From:      "lead",
			To:        []string{"builder"},
			Subject:   "Ship silence check",
			Kind:      kind,
			Created:   opened.Format(time.RFC3339Nano),
			Copies:    []MessageCopy{{Root: sessionRoot, Session: "s1", Agents: []string{"lead", "builder"}}},
		}
	}
	makeSnap := func(entry RosterEntry, msgs map[string]Message, tasks map[string]Task, facts map[string]AliasFact, usageView *UsageView, convs []Conversation) Snapshot {
		return Snapshot{
			Schema:      SnapshotSchema,
			Generation:  1,
			PublishedAt: now,
			Usage:       usageView,
			Messages:    msgs,
			Tasks:       tasks,
			Facts:       facts,
			Input: Input{
				Config: DefaultConfig(),
				Now:    now,
				Results: []NamedResult{
					{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now}},
					{Name: "amq", Result: Result{
						Status: StatusOK, ObservedAt: now,
						AMQ:    &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: sessionRoot}}, Conversations: convs},
						Roster: []RosterEntry{entry},
					}},
				},
			},
		}
	}

	// 1. Drained silent seat with open todo or review_request past liveness_window.
	for _, kind := range []string{"todo", "review_request"} {
		snap := makeSnap(
			RosterEntry{
				Session: "s1", Handle: "builder", ValidHandle: true,
				Counted: true, PresenceSource: "notifier_live",
				LastReadAt: now.Add(-45 * time.Minute),
			},
			map[string]Message{msgKey: openMsg(kind, now.Add(-45*time.Minute))},
			nil, nil, nil, nil,
		)
		m := snap.ProjectCheck(DefaultConfig(), now, Freshness{})
		problems, err := Check(m, DefaultConfig(), now)
		if err != nil {
			t.Fatal(err)
		}
		if len(problems) != 1 || problems[0].Kind != ProblemSeatSilentOnWork || problems[0].Request != msgKey || problems[0].Incident() != `["seat_silent_on_work","request","s1","`+msgKey+`","builder"]` {
			t.Fatalf("%s drained silent seat = %+v", kind, problems)
		}
	}

	// Recent activity or a freshly opened todo does not alarm.
	freshSnap := makeSnap(
		RosterEntry{
			Session: "s1", Handle: "builder", ValidHandle: true,
			Counted: true, PresenceSource: "notifier_live",
			LastReadAt: now.Add(-5 * time.Minute),
		},
		map[string]Message{msgKey: openMsg("todo", now.Add(-45*time.Minute))},
		nil, nil, nil, nil,
	)
	if problems, err := Check(freshSnap.ProjectCheck(DefaultConfig(), now, Freshness{}), DefaultConfig(), now); err != nil || len(problems) != 0 {
		t.Fatalf("recent read activity raised %+v, %v", problems, err)
	}

	// 2. Expired bd lease plus silence past liveness_window raises seat_silent_on_work,
	// whereas a Working seat with recent usage stays quiet after the 5m lease TTL passes.
	beadFact := Item{
		Source:    "beads",
		Ref:       Ref{Kind: RefBead, ID: "demo-lease"},
		Title:     "Leased bead",
		State:     StateActive,
		Owner:     Owner{Kind: OwnerAgent, Handle: "builder"},
		UpdatedAt: now.Add(-45 * time.Minute),
		Reason:    Reason{Since: now.Add(-45 * time.Minute)},
		Evidence:  []Evidence{{Field: FieldLeaseExpiresAt, Value: now.Add(-40 * time.Minute).Format(time.RFC3339), At: now.Add(-40 * time.Minute)}},
	}
	tasks := map[string]Task{
		"bead:demo-lease": {
			ID: "bead:demo-lease", Title: beadFact.Title,
			Authority: "beads:demo-lease", Aliases: []string{"beads:demo-lease"},
			Fact: beadFact, ObservedAt: now,
		},
	}
	facts := map[string]AliasFact{"beads:demo-lease": {Fact: beadFact, ObservedAt: now}}
	leaseSnap := makeSnap(
		RosterEntry{
			Session: "s1", Handle: "builder", ValidHandle: true,
			Counted: true, PresenceSource: "notifier_live",
			LastReadAt: now.Add(-45 * time.Minute),
		},
		nil, tasks, facts, nil, nil,
	)
	problems, err := Check(leaseSnap.ProjectCheck(DefaultConfig(), now, Freshness{}), DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Kind != ProblemSeatSilentOnWork || problems[0].CardID != "bead:demo-lease" {
		t.Fatalf("expired bead lease silent seat = %+v", problems)
	}

	// Working seat (recent usage) with expired 5m bd lease does not alarm.
	workingUsage := &UsageView{
		Accounts: []AccountUsage{{
			Key: "pi-1", Harness: usage.Pi,
			Workers: []WorkerUsage{{
				Session: "s1", Handle: "builder",
				Usage: []Usage{{Window: usage.Window5h, AsOf: now.Add(-2 * time.Minute)}},
			}},
		}},
	}
	workingConvs := []Conversation{{Session: "s1", Handle: "builder", Provider: usage.Pi, ID: "sess-1", State: "ready"}}
	workingLeaseSnap := makeSnap(
		RosterEntry{
			Session: "s1", Handle: "builder", Harness: usage.Pi, ValidHandle: true,
			Counted: true, PresenceSource: "notifier_live",
			LastReadAt: now.Add(-45 * time.Minute),
		},
		nil, tasks, facts, workingUsage, workingConvs,
	)
	if problems, err := Check(workingLeaseSnap.ProjectCheck(DefaultConfig(), now, Freshness{}), DefaultConfig(), now); err != nil || len(problems) != 0 {
		t.Fatalf("working seat with expired lease raised %+v, %v", problems, err)
	}

	// 3. Regression (agent-message-queue-nbtc, 2026-12-08 21:24Z field defect):
	// a live healthy Working seat stuck in one long turn holding an open todo
	// with wake-eligible unread mail older than liveness_window and no drain
	// must raise seat_silent_on_work.
	stuckTurnSnap := makeSnap(
		RosterEntry{
			Session: "s1", Handle: "builder", Harness: usage.Pi, ValidHandle: true,
			Counted: true, PresenceSource: "notifier_live",
			UnreadCount: 9, EligibleCount: 9,
			OldestUnreadAt:         now.Add(-50 * time.Minute),
			OldestEligibleUnreadAt: now.Add(-50 * time.Minute),
			LastReadAt:             now.Add(-55 * time.Minute),
		},
		map[string]Message{msgKey: openMsg("todo", now.Add(-50*time.Minute))},
		nil, nil, workingUsage, workingConvs,
	)
	stuckModel := stuckTurnSnap.ProjectCheck(DefaultConfig(), now, Freshness{})
	if len(stuckModel.Stations) != 1 || stuckModel.Stations[0].State != StationWorking {
		t.Fatalf("stuck-turn station = %+v, want StationWorking", stuckModel.Stations)
	}
	problems, err = Check(stuckModel, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Kind != ProblemSeatSilentOnWork || problems[0].Request != msgKey || !strings.Contains(problems[0].Text, "undrained") {
		t.Fatalf("stuck-turn working seat = %+v, want seat_silent_on_work", problems)
	}

	// Regression (nbtc review): a drained seat holding an open todo after its
	// wake stops must stay on the Floor rather than folding into dormant.
	noWakeSnap := makeSnap(
		RosterEntry{
			Session: "s1", Handle: "builder", ValidHandle: true,
			Counted: true, LastReadAt: now.Add(-45 * time.Minute),
		},
		map[string]Message{msgKey: openMsg("todo", now.Add(-45*time.Minute))},
		nil, nil, nil, nil,
	)
	noWakeModel := noWakeSnap.ProjectCheck(DefaultConfig(), now, Freshness{})
	problems, err = Check(noWakeModel, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(noWakeModel.Stations) != 1 || len(noWakeModel.Dormant) != 0 || len(problems) != 1 || problems[0].Kind != ProblemSeatSilentOnWork || problems[0].Request != msgKey {
		t.Fatalf("no-wake silent seat: stations=%+v dormant=%+v problems=%+v", noWakeModel.Stations, noWakeModel.Dormant, problems)
	}

	// Regression (nbtc review): a sessionless expired bead shared across two
	// sessions must not alarm on an idle sibling with undrained mail while the
	// other session is actively working, while an independently attributed open
	// request on the idle sibling still alarms.
	sharedSnap := Snapshot{
		Schema:      SnapshotSchema,
		Generation:  1,
		PublishedAt: now,
		Usage:       workingUsage,
		Tasks:       tasks,
		Facts:       facts,
		Input: Input{
			Config: DefaultConfig(),
			Now:    now,
			Results: []NamedResult{
				{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now}},
				{Name: "amq", Result: Result{
					Status: StatusOK, ObservedAt: now,
					AMQ: &AMQContext{
						Sessions:      []SessionInfo{{Name: "s1", Path: sessionRoot}, {Name: "s2", Path: base + "/s2"}},
						Conversations: workingConvs,
					},
					Roster: []RosterEntry{
						{
							Session: "s1", Handle: "builder", Harness: usage.Pi, ValidHandle: true,
							Counted: true, PresenceSource: "notifier_live",
							LastReadAt: now.Add(-45 * time.Minute),
						},
						{
							Session: "s2", Handle: "builder", ValidHandle: true,
							Counted: true, PresenceSource: "notifier_live",
							UnreadCount: 1, EligibleCount: 1,
							OldestUnreadAt:         now.Add(-50 * time.Minute),
							OldestEligibleUnreadAt: now.Add(-50 * time.Minute),
							LastSentAt:             now.Add(-5 * time.Minute),
							LastReadAt:             now.Add(-55 * time.Minute),
						},
					},
				}},
			},
		},
	}
	sharedModel := sharedSnap.ProjectCheck(DefaultConfig(), now, Freshness{})
	if len(sharedModel.Stations) != 2 || sharedModel.Stations[0].State != StationWorking || sharedModel.Stations[1].State != StationNotMeasured {
		t.Fatalf("shared sibling stations = %+v, want s1=working s2=not_measured", sharedModel.Stations)
	}
	if problems, err := Check(sharedModel, DefaultConfig(), now); err != nil {
		t.Fatal(err)
	} else {
		for _, p := range problems {
			if p.Kind == ProblemSeatSilentOnWork {
				t.Fatalf("active sibling wrongly charged for shared expired lease: %+v", problems)
			}
		}
	}
	// An independently attributed open request on s2 still raises seat_silent_on_work.
	s2MsgKey := base + "#req-s2"
	sharedSnap.Messages = map[string]Message{
		s2MsgKey: {
			Namespace: base,
			Key:       s2MsgKey,
			Root:      base + "/s2",
			ID:        "req-s2",
			Thread:    "p2p/builder__lead",
			From:      "lead",
			To:        []string{"builder"},
			Subject:   "Answer s2 request",
			Kind:      "todo",
			Created:   now.Add(-50 * time.Minute).Format(time.RFC3339Nano),
			Copies:    []MessageCopy{{Root: base + "/s2", Session: "s2", Agents: []string{"lead", "builder"}}},
		},
	}
	if problems, err := Check(sharedSnap.ProjectCheck(DefaultConfig(), now, Freshness{}), DefaultConfig(), now); err != nil {
		t.Fatal(err)
	} else if len(problems) != 1 || problems[0].Kind != ProblemSeatSilentOnWork || problems[0].Session != "s2" || problems[0].Request != s2MsgKey {
		t.Fatalf("s2 attributed request = %+v, want seat_silent_on_work for s2/%s", problems, s2MsgKey)
	}
}

// Regression #3007: a check rebuilt the identical owner command for each
// silent request. Compare the same check with and without eligible roots to
// isolate the cost of adding advice from the cost of the notices themselves.
func TestSilentRowsShareBulkWithdrawal(t *testing.T) {
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	old := now.Add(-2 * cfg.LivenessWindow)
	owner := Participant{Handle: "builder"}
	st := Station{Handle: owner.Handle, State: StationWorking, Counted: true, Eligible: 1, eligibleArrived: old, Wake: StationWake{Live: true}}
	const rows = 128
	m := Model{Generation: 1, PublishedAt: now, Stations: []Station{st}}
	for i := range rows {
		key := fmt.Sprintf("request-%d", i)
		m.openWork = append(m.openWork, openWorkAsk{Key: key, Thread: key, Owner: owner, Requester: "lead", Kind: "todo", Opened: old})
	}
	measure := func(root string) float64 {
		for i := range m.openWork {
			m.openWork[i].root = root
		}
		var problems []Problem
		var err error
		allocs := testing.AllocsPerRun(3, func() { problems, err = Check(m, cfg, now) })
		if err != nil || len(problems) != rows {
			t.Fatalf("got %d problems, want %d: %v", len(problems), rows, err)
		}
		for _, p := range problems {
			if p.Kind != ProblemSeatSilentOnWork || strings.Contains(p.fix, "--all-requesters") != (root != "") {
				t.Fatalf("unexpected %s advice for %s: %q", p.Kind, p.Request, p.fix)
			}
		}
		return allocs
	}
	without := measure("")
	// Allow a new text string per row and space for indexing and one command.
	if extra := measure(t.TempDir()) - without; extra > 4*rows {
		t.Fatalf("bulk advice added %.0f allocations for %d rows", extra, rows)
	}
}

// agent-message-queue-noly (defect 3): a multi-recipient request opens one
// obligation per addressee under the same message key; seat_silent_on_work
// must print the withdrawal command for the silent seat, not an earlier
// alphabetical sibling on the same request.
func TestSeatSilentWithdrawalMatchesAddressedSeatOnSharedRequest(t *testing.T) {
	now := time.Date(2026, time.December, 9, 19, 53, 0, 0, time.UTC)
	root := "/work/.agent-mail/s1"
	ask := requestMessage("shared-review", "review_request", "perf/phase2", "codex", []string{"builder2", "agy"}, "s1", now.Add(-24*time.Hour))
	ask.Subject = "7h5b board sync ready for exact-head review at f4b0d23e"
	ask.Root = root
	ask.Copies = []MessageCopy{{Root: root, Session: "s1", Agents: []string{"codex", "builder2", "agy"}}}
	snap := Snapshot{
		Schema: SnapshotSchema, Generation: 1, PublishedAt: now,
		Messages: map[string]Message{ask.Key: ask},
		Tasks:    map[string]Task{}, Dismissed: map[string]bool{}, ActionCancelled: map[string]bool{}, Withdrawals: map[string]string{}, Facts: map[string]AliasFact{},
		Input: Input{Config: DefaultConfig(), Now: now, Results: []NamedResult{
			{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now}},
			{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: root}}}, Roster: []RosterEntry{
				{Session: "s1", Handle: "agy", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: now.Add(-2 * time.Minute)},
				{Session: "s1", Handle: "builder2", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", UnreadCount: 2, EligibleCount: 2, OldestUnreadAt: now.Add(-47 * time.Minute), OldestEligibleUnreadAt: now.Add(-47 * time.Minute), LastSentAt: now.Add(-5 * time.Minute), LastReadAt: now.Add(-2 * time.Hour)},
			}}},
		}},
	}
	problems, err := Check(snap.ProjectCheck(DefaultConfig(), now, Freshness{}), DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	var silent *Problem
	for i := range problems {
		if problems[i].Kind == ProblemSeatSilentOnWork && problems[i].Handle == "builder2" {
			silent = &problems[i]
			break
		}
	}
	if silent == nil {
		t.Fatalf("missing seat_silent_on_work for builder2: %+v", problems)
	}
	want := "amq thread settle --me user --requester codex --thread perf/phase2 --owed-by builder2 --older-than 0 --reason '<reason>'"
	if !strings.Contains(silent.Text, want) || !strings.Contains(silent.Text, "amq env --session s1 --me user") {
		t.Fatalf("withdrawal command mismatched silent seat:\ngot:  %s\nwant suffix: %s", silent.Text, want)
	}
}
