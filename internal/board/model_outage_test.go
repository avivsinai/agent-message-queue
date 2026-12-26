package board

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

const (
	outageUnreachable = "The model provider could not be reached: no connection to the model service. Check your connection, then try again."
	outageBadGateway  = "502 no connection to the model service"
)

// outageFloor runs the notifier over real session files of one session. Every
// seat has a live wake and unread mail.
type outageFloor struct {
	t      *testing.T
	home   string
	start  time.Time
	now    time.Time
	mail   time.Time
	seats  []string
	rows   map[string]string
	stops  usage.PiStops
	plan   NotifyPlan
	runner *noticeRunner
}

func newOutageFloor(t *testing.T, seats ...string) *outageFloor {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.December, 15, 21, 40, 0, 0, time.UTC)
	f := &outageFloor{t: t, home: home, start: start, now: start, mail: start, seats: seats, rows: map[string]string{}}
	f.plan, f.runner = noticeTestPlan(t, noticeStore(t))
	f.plan.Recipients = []string{"lead"}
	f.plan.Now = func() time.Time { return f.now }
	f.plan.Projected = func(Snapshot, time.Time) Model { return f.model() }
	for _, seat := range seats {
		f.rows[seat] = fmt.Sprintf(`{"type":"session","version":3,"id":%q,"cwd":"/work/demo"}`+"\n", seat)
		f.answer(seat, "toolUse")
	}
	return f
}

func (f *outageFloor) append(seat, row string) {
	f.rows[seat] += fmt.Sprintf(row, f.now.Format(time.RFC3339)) + "\n"
}

func (f *outageFloor) answer(seat, stopReason string) {
	f.append(seat, `{"type":"message","id":"a","timestamp":%q,"message":{"role":"assistant","model":"demo","content":[],"usage":{"input":5,"output":5},"stopReason":"`+stopReason+`"}}`)
}

// fail ends a turn on a model error.
func (f *outageFloor) fail(seat, message string) {
	f.append(seat, `{"type":"message","id":"e","timestamp":%q,"message":{"role":"assistant","model":"demo","content":[],"usage":{"input":0,"output":0},"stopReason":"error","errorMessage":"`+message+`"}}`)
}

// bookkeep adds a row that the harness writes after a turn.
func (f *outageFloor) bookkeep(seat string) {
	f.append(seat, `{"type":"custom","customType":"bookkeeping","timestamp":%q,"data":{}}`)
}

func (f *outageFloor) doorbell(seat string) {
	f.append(seat, `{"type":"message","id":"u","timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":"drain"}]}}`)
}

func (f *outageFloor) model() Model {
	f.t.Helper()
	var convs []Conversation
	var agents []RosterAgent
	for _, seat := range f.seats {
		file := filepath.Join(f.home, "agent", "sessions", "--work-demo--", seat+".jsonl")
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(f.rows[seat]), 0o600); err != nil {
			f.t.Fatal(err)
		}
		convs = append(convs, Conversation{Session: "s1", Handle: seat, Provider: usage.Pi, ID: seat, State: "ready", SessionFile: file})
		agents = append(agents, RosterAgent{RosterEntry: RosterEntry{Session: "s1", Handle: seat, ValidHandle: true, Counted: true,
			PresenceSource: "notifier_live", UnreadCount: 1, EligibleCount: 1, OldestUnreadAt: f.mail, OldestEligibleUnreadAt: f.mail}})
	}
	mapping := UsageMapping(convs)
	files := UsageSessionFiles(convs)
	report := usage.Read(usage.Config{Homes: map[string][]string{usage.Pi: {f.home}}, SessionFiles: files}, f.now, []string{"/work/demo"}, mapping)
	report.PiModelStops = f.stops.Read(files[usage.Pi], []string{"/work/demo"})
	m := WithUsage(Model{Generation: 1, PublishedAt: f.now, GeneratedAt: f.now, Conversations: convs,
		Roster: []RosterSession{{Session: "s1", Agents: agents}}}, report, mapping)
	buildFloor(&m, f.now, DefaultConfig(), f.now, "")
	return m
}

// pass runs one floor check after d and returns its problems and the notices
// that the lead has received so far.
func (f *outageFloor) pass(d time.Duration) ([]Problem, []string) {
	f.t.Helper()
	f.now = f.now.Add(d)
	report := Notify(f.t.Context(), f.plan)
	if report.Err != nil || report.NoticeErr != nil {
		f.t.Fatalf("check error = %v, notice error = %v", report.Err, report.NoticeErr)
	}
	var notices []string
	for _, call := range f.runner.calls {
		notices = append(notices, strings.Join(call.argv, " ")+"\n"+call.body)
	}
	return report.Problems, notices
}

// Regression (agent-message-queue-syjg): on 2026-12-15 the model service was
// unreachable for 40 minutes, and the lead got more than 20 notices: model
// errors, then stalls of the same seats, repeated while the error text changed
// between two forms and the seats answered doorbells.
func TestNotifySendsOneNoticeWhileModelServiceIsUnreachable(t *testing.T) {
	f := newOutageFloor(t, "builder", "reviewer", "tester", "writer", "zeta")
	failing := []string{"builder", "reviewer"}
	var notices []string
	pass := func(step string, d time.Duration) {
		t.Helper()
		// The other seats work, so the failed seats are a minority.
		for _, seat := range f.seats[2:] {
			f.answer(seat, "toolUse")
		}
		var problems []Problem
		problems, notices = f.pass(d)
		if len(problems) != 1 || problems[0].Kind != ProblemFleetStalled {
			t.Errorf("%s: problems = %+v, want the outage alone", step, problems)
		}
	}
	f.now = f.start.Add(2 * time.Minute)
	f.fail("builder", outageUnreachable)
	f.now = f.now.Add(5 * time.Minute)
	f.fail("reviewer", outageUnreachable)
	f.mail = f.now.Add(time.Minute)
	pass("both seats failed", time.Minute)
	for i, message := range []string{outageBadGateway, outageUnreachable} {
		for _, seat := range failing {
			f.bookkeep(seat)
		}
		pass(fmt.Sprintf("silence %d", i+1), 20*time.Minute)
		for _, seat := range failing {
			f.doorbell(seat)
		}
		pass(fmt.Sprintf("doorbell %d in flight", i+1), time.Minute)
		for _, seat := range failing {
			f.fail(seat, message)
		}
		pass(fmt.Sprintf("retry %d failed", i+1), time.Minute)
	}
	if len(notices) != 1 {
		t.Fatalf("lead has %d notices, want 1:\n%s", len(notices), strings.Join(notices, "\n---\n"))
	}
}

func TestNotifyModelOutageFollowsSeatsThatJoinAndRecover(t *testing.T) {
	f := newOutageFloor(t, "builder", "reviewer", "tester", "writer")
	f.fail("builder", outageUnreachable)
	f.fail("reviewer", outageBadGateway)
	f.fail("writer", "400 invalid request")
	problems, notices := f.pass(time.Minute)
	outage := slices.IndexFunc(problems, func(p Problem) bool { return p.Kind == ProblemFleetStalled })
	if len(problems) != 2 || outage < 0 || len(notices) != 2 {
		t.Fatalf("problems = %+v, notices = %q, want the outage and the other error", problems, notices)
	}
	mail := notices[slices.IndexFunc(notices, func(n string) bool { return strings.Contains(n, "fleet_stalled") })]
	for _, want := range []string{"2 seats share one model error", "no connection to the model service", "builder", "reviewer"} {
		if !strings.Contains(mail, want) {
			t.Errorf("outage notice %q does not contain %q", mail, want)
		}
	}
	if strings.Contains(mail, "writer") || strings.Contains(mail, "tester") {
		t.Errorf("outage notice names a seat outside the outage: %q", mail)
	}

	f.answer("writer", "stop")
	f.fail("tester", outageUnreachable)
	problems, notices = f.pass(time.Minute)
	if len(problems) != 1 || !strings.Contains(problems[0].Text, "3 seats") || !strings.Contains(problems[0].Text, "tester") || len(notices) != 2 {
		t.Fatalf("joined seat: problems = %+v, notices = %q, want a longer list and no new notice", problems, notices)
	}
	for _, st := range f.model().Stations {
		if st.Handle == "tester" && st.State != StationModelError {
			t.Errorf("board hides the state of a seat in the outage: %+v", st)
		}
	}

	f.answer("builder", "stop")
	problems, notices = f.pass(time.Minute)
	if len(problems) != 1 || strings.Contains(problems[0].Text, "builder") || len(notices) != 2 {
		t.Fatalf("recovered seat: problems = %+v, notices = %q", problems, notices)
	}

	// The service is back and two seats do not resume. They leave the outage
	// when the widest retry gap has passed, and each is reported by itself.
	f.answer("builder", "stop")
	problems, notices = f.pass(time.Hour)
	if len(problems) != 2 || problems[0].Kind != ProblemSeatModelError || problems[1].Kind != ProblemSeatModelError || len(notices) != 4 {
		t.Fatalf("seats that stay silent: problems = %+v, notices = %q", problems, notices)
	}
	f.answer("reviewer", "stop")
	f.answer("tester", "stop")
	f.pass(time.Minute)
	f.fail("reviewer", outageUnreachable)
	f.fail("tester", outageUnreachable)
	if _, notices = f.pass(time.Minute); len(notices) != 5 {
		t.Fatalf("next outage: notices = %q, want one more", notices)
	}
}
