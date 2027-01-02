package source_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

// fakeRunner answers each argv with a captured payload from testdata. An
// argv it does not know fails the test, so the sources run exactly the
// read-only commands listed here.
var callsMu sync.Mutex

type fakeRunner struct {
	t       *testing.T
	outputs map[string]string // argv joined by spaces -> testdata file
	failAMQ bool
	calls   map[string]int                 // optional: calls per key
	edit    map[string]func(string) string // argv -> rewrite of its payload
	fail    map[string]error               // argv -> command error
}

func (f fakeRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return f.Run(ctx, dir, argv)
}

func (f fakeRunner) Run(_ context.Context, dir string, argv []string) ([]byte, error) {
	if f.failAMQ && argv[0] == "amq" {
		return nil, errors.New("amq: base root not found")
	}
	key := strings.Join(argv, " ")
	// The query text is long; one key stands for it, plus the search cursor
	// of a follow-up page. Every call must name the host (Codex review of
	// PR #1200: GH_HOST could redirect the call).
	if strings.HasPrefix(key, "gh api graphql --hostname github.com ") {
		key = "gh api graphql"
		for _, a := range argv {
			if after, ok := strings.CutPrefix(a, "after="); ok {
				key += " after=" + after
			}
		}
	}
	if f.calls != nil {
		// Acquire reads sources in parallel; macOS CI on PR #1329 crashed
		// with concurrent map writes here.
		callsMu.Lock()
		f.calls[key]++
		callsMu.Unlock()
	}
	if key == "git worktree list --porcelain -z" {
		return []byte("worktree " + dir + "\x00"), nil
	}
	if err := f.fail[key]; err != nil {
		if strings.HasPrefix(key, "amq launch close --session ") && f.outputs[key] != "" {
			data, readErr := os.ReadFile(filepath.Join("testdata", f.outputs[key]))
			return data, errors.Join(err, readErr)
		}
		return nil, err
	}
	if strings.HasPrefix(key, "amq instruction list ") && f.outputs[key] == "" {
		return []byte("[]"), nil
	}
	if key == "bd --readonly --sandbox info --json" {
		return fmt.Appendf(nil, `{"database_path":%q}`, f.beadsBackend()), nil
	}
	if key == "bd --readonly --sandbox where --json" {
		return []byte(fmt.Sprintf(`{"database_path":%q}`, f.beadsBackend())), nil
	}
	name, ok := f.outputs[key]
	if !ok {
		f.t.Errorf("unexpected command: %s", key)
		return nil, errors.New("unexpected command")
	}
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if edit := f.edit[key]; edit != nil && err == nil {
		data = []byte(edit(string(data)))
	}
	return data, err
}

var (
	backendMu   sync.Mutex
	backendDirs = map[string]string{}
)

// beadsBackend is the one existing directory bd reports as its database for
// the whole test, so the namespace stays stable across reads.
func (f fakeRunner) beadsBackend() string {
	backendMu.Lock()
	defer backendMu.Unlock()
	dir, ok := backendDirs[f.t.Name()]
	if !ok {
		dir = f.t.TempDir()
		backendDirs[f.t.Name()] = dir
	}
	return dir
}

func outputs(threadOpen string) map[string]string {
	return map[string]string{
		"amq env --json":                                      "env.json",
		"amq session list --json":                             "session-list.json",
		"amq who --json":                                      "who.json",
		"amq doctor --facts --all-sessions --json":            "doctor-facts.json",
		"amq launch close --session s1 --dry-run --json":      "launch-close-s1.json",
		"amq launch close --session s2 --dry-run --json":      "launch-close-s2.json",
		"amq thread open --all-sessions --include-base --json":               threadOpen,
		"bd --readonly --sandbox info --json":                 "bd-info.json",
		"bd --readonly --sandbox list --json --all --limit 0": "bd-list.json",
	}
}

func runBoard(t *testing.T, r fakeRunner, bdInstalled bool) board.Model {
	t.Helper()
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	env := board.Env{
		Dir: "/fixture",
		Now: func() time.Time { return now },
		Run: r,
		LookPath: func(name string) (string, error) {
			if name == "bd" && !bdInstalled {
				return "", errors.New("not found")
			}
			return "/bin/" + name, nil
		},
		IsDir: func(string) bool { return true },
	}
	return board.Build(board.Acquire(context.Background(), env, []board.Source{source.AMQ{}, source.Beads{}}, board.DefaultConfig(), "test"))
}

func column(m board.Model, id board.Column) board.ColumnView {
	for _, c := range m.Columns {
		if c.ID == id {
			return c
		}
	}
	return board.ColumnView{}
}

func cardsByRef(m board.Model) map[string]board.Card {
	out := map[string]board.Card{}
	for _, c := range m.Columns {
		for _, card := range c.Cards {
			out[card.ID] = card
		}
	}
	return out
}

func source_(m board.Model, name string) board.SourceView {
	for _, s := range m.Sources {
		if s.Name == name {
			return s
		}
	}
	return board.SourceView{}
}

const (
	refT5   = "amq-obligation:s2/2026-10-22T08-00-00.000Z_pid101_aa11bb22/user"
	refTodo = "amq-obligation:s1/2026-10-22T09-00-00.000Z_pid102_cc33dd44/user"
	refR1   = "amq-obligation:s1/2026-10-22T10-00-00.000Z_pid103_ee55ff66/beta"
	refR2   = "amq-obligation:s1/2026-10-22T10-30-00.000Z_pid104_a1b2c3d4/beta"
)

type slowDoctor struct{ fakeRunner }

func (r slowDoctor) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	if strings.Join(argv, " ") == "amq doctor --facts --all-sessions --json" {
		<-ctx.Done()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return r.fakeRunner.Run(ctx, dir, argv)
}

// Floor incident agent-message-queue-p4mze: a batch timeout lost the open
// requests and repeated the same failure for every session and the base.
func TestDoctorTimeoutKeepsOpenRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runner := slowDoctor{fakeRunner{t: t, outputs: outputs("thread-open.json"), edit: map[string]func(string) string{
			"amq session list --json": func(s string) string {
				return strings.Replace(s, `"sessions":`, `"base":{"path":"/fixture/.agent-mail","agents":["lead"]},"sessions":`, 1)
			},
		}}}
		env := board.Env{
			Run: runner, Now: time.Now, LookPath: func(string) (string, error) { return "/bin/amq", nil },
			HasInstructionLifecycle: true, HasUnrecordedCapture: true,
		}
		input := board.Acquire(t.Context(), env, []board.Source{source.AMQ{}}, board.DefaultConfig(), "test")
		got := input.Results[0].Result
		detail := board.PublicSourceDetail("amq", got.Detail)
		if len(got.Items) != 4 || got.ReadFailed || detail != "AMQ state of 2 sessions and the base queue was not read: deadline exceeded" {
			t.Fatalf("got %d requests, read failed %t, detail %q", len(got.Items), got.ReadFailed, detail)
		}
		if !got.InstructionsRead || !got.UnrecordedRead {
			t.Fatalf("owner reads lost: instructions %t, unrecorded %t", got.InstructionsRead, got.UnrecordedRead)
		}
	})
}

type launchPreviewTimeoutRunner struct {
	fakeRunner
}

func (r launchPreviewTimeoutRunner) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	if strings.HasPrefix(strings.Join(argv, " "), "amq launch close --session ") {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 5*time.Second {
			r.t.Errorf("preview deadline = %v, present %t", deadline, ok)
		}
		return nil, context.DeadlineExceeded
	}
	return r.fakeRunner.Run(ctx, dir, argv)
}

type launchPreviewSessionRunner struct {
	fakeRunner
	session string
	calls   *[]string
}

func (r launchPreviewSessionRunner) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	if strings.HasPrefix(strings.Join(argv, " "), "amq launch close --session ") {
		callsMu.Lock()
		*r.calls = append(*r.calls, r.session)
		callsMu.Unlock()
		if argv[4] != r.session {
			r.t.Errorf("preview session = %q, runner session = %q", argv[4], r.session)
		}
	}
	return r.fakeRunner.Run(ctx, dir, argv)
}

func TestLaunchClosePreviewUsesSessionEnvironment(t *testing.T) {
	var calls []string
	runner := fakeRunner{t: t, outputs: outputs("thread-open.json"), calls: map[string]int{}}
	env := board.Env{Dir: "/fixture", Run: runner, Now: time.Now}
	result := (source.AMQ{SessionEnv: func(_ context.Context, base board.Env, session string) (board.Env, error) {
		pinned := base
		pinned.Run = launchPreviewSessionRunner{fakeRunner: fakeRunner{t: t, outputs: outputs("thread-open.json")}, session: session, calls: &calls}
		return pinned, nil
	}}).Read(context.Background(), env)
	if !slices.Equal(calls, []string{"s1", "s2"}) && !slices.Equal(calls, []string{"s2", "s1"}) {
		t.Fatalf("session-scoped previews = %v", calls)
	}
	if result.AMQ.Sessions[0].Close.Outcome != "would_close" || result.AMQ.Sessions[1].Close.Outcome != "action_required" {
		t.Fatalf("close states = %+v", result.AMQ.Sessions)
	}
	if runner.calls["amq launch close --session s1 --dry-run --json"] != 0 || runner.calls["amq launch close --session s2 --dry-run --json"] != 0 {
		t.Fatalf("base runner received a session preview: %v", runner.calls)
	}
}

func TestLaunchClosePreviewsDoNotSerializeIntoSourceTimeout(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	runner := launchPreviewConcurrentRunner{fakeRunner: fakeRunner{t: t, outputs: outputs("thread-open.json")}, started: started, release: release}
	done := make(chan board.Result, 1)
	go func() {
		done <- (source.AMQ{}).Read(t.Context(), board.Env{Dir: "/fixture", Run: runner, Now: time.Now})
	}()
	for range 2 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("session previews serialized behind the first read")
		}
	}
	close(release)
	var result board.Result
	select {
	case result = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("AMQ read did not finish after previews completed")
	}
	if result.AMQ == nil || len(result.AMQ.Sessions) != 2 {
		t.Fatalf("AMQ sessions = %+v", result.AMQ)
	}
	wantOutcome := map[string]string{"s1": "would_close", "s2": "action_required"}
	for _, session := range result.AMQ.Sessions {
		if session.Close == nil || session.Close.Outcome != wantOutcome[session.Name] {
			t.Errorf("session %s close preview = %+v, want successful %s", session.Name, session.Close, wantOutcome[session.Name])
		}
	}
}

type launchPreviewConcurrentRunner struct {
	fakeRunner
	started chan struct{}
	release chan struct{}
}

func (r launchPreviewConcurrentRunner) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	if strings.HasPrefix(strings.Join(argv, " "), "amq launch close --session ") {
		r.started <- struct{}{}
		select {
		case <-r.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return r.fakeRunner.Run(ctx, dir, argv)
}

func TestLaunchClosePreviewHasItsOwnReadTimeout(t *testing.T) {
	runner := launchPreviewTimeoutRunner{fakeRunner{t: t, outputs: outputs("thread-open.json")}}
	result := (source.AMQ{}).Read(context.Background(), board.Env{Dir: "/fixture", Run: runner, Now: time.Now})
	if result.Status != board.StatusOK || len(result.AMQ.Sessions) != 2 || result.AMQ.Sessions[0].Close.Outcome != "unknown" || result.AMQ.Sessions[1].Close.Outcome != "unknown" {
		t.Fatalf("timed-out previews = %+v", result)
	}
}

func TestUnavailableLaunchClosePreviewDoesNotDegradeBoard(t *testing.T) {
	o := outputs("thread-open.json")
	const key = "amq launch close --session s1 --dry-run --json"
	o[key] = "launch-close-s1.json"
	runner := fakeRunner{t: t, outputs: o, fail: map[string]error{key: errors.New("cannot read launch state")}}
	result := (source.AMQ{}).Read(context.Background(), board.Env{Dir: "/fixture", Run: runner, Now: time.Now})
	if result.Status != board.StatusOK || result.AMQ == nil || len(result.AMQ.Sessions) == 0 || result.AMQ.Sessions[0].Close.Outcome != "unknown" || result.AMQ.Sessions[0].Close.Generation != "" {
		t.Fatalf("unavailable close preview = %+v", result)
	}
}

func TestBoardPlacesCapturedAMQAndBeadsPayloads(t *testing.T) {
	o := outputs("thread-open.json")
	m := runBoard(t, fakeRunner{t: t, outputs: o, fail: map[string]error{
		"amq launch close --session s2 --dry-run --json": errors.New("amq: seat_live_or_unverified"),
	}}, true)
	if len(m.LaunchSessions) != 2 || m.LaunchSessions[0].Close == nil || m.LaunchSessions[0].Close.Generation != "launch-s1" || m.LaunchSessions[0].Close.Outcome != "would_close" || m.LaunchSessions[0].Reboot == nil || m.LaunchSessions[0].Reboot.Status != "eligible" {
		t.Fatalf("managed launch facts missing: %+v", m.LaunchSessions)
	}
	encodedClose, err := json.Marshal(m.LaunchSessions[0].Close)
	if err != nil || !bytes.Contains(encodedClose, []byte(`"binding":"retained"`)) {
		t.Fatalf("managed launch binding was not retained: %s (%v)", encodedClose, err)
	}
	if m.LaunchSessions[1].Close == nil || m.LaunchSessions[1].Close.Reason != "seat_live_or_unverified" || m.LaunchSessions[1].Reboot == nil || m.LaunchSessions[1].Reboot.Status != "skipped" {
		t.Fatalf("live or closed launch facts missing: %+v, close %+v, reboot %+v", m.LaunchSessions[1], *m.LaunchSessions[1].Close, *m.LaunchSessions[1].Reboot)
	}
	cards := cardsByRef(m)

	// Each rule of the column table, from real row shapes.
	want := map[string]board.Column{
		refT5: board.ColumnWaiting, // rule 1: obligation owed by user
		// Installed board: five blocked approval features with no assignee or
		// named blocker appeared as owner questions after the owner declined them.
		"bead:demo-b1":  board.ColumnBlocked,
		"bead:demo-b2":  board.ColumnBlocked,   // rule 3: blocks dependency on an open bead
		"bead:demo-b10": board.ColumnBlocked,   // a deferred blocker still blocks
		"bead:demo-b3":  board.ColumnInFlight,  // rule 4: in progress
		refR1:           board.ColumnInFlight,  // an open agent review request is active work
		"bead:demo-b5":  board.ColumnUnclaimed, // rule 5: open, no assignee
		"bead:demo-b8":  board.ColumnUnclaimed, // assigned open work has not started
		// Pro finding 5: an agent item waiting on the human, and a
		// human-owned blocked bead, are both the human's queue.
		"bead:demo-b7": board.ColumnWaiting,
		"bead:demo-b6": board.ColumnWaiting,
		// Pro finding 5: an unmapped assignee is held, not unclaimed.
		"bead:demo-b4": board.ColumnInFlight,
		// Field, 2026-11-26: a decision for the owner sat in Backlog and
		// Needs you read 0.
		"bead:demo-b11": board.ColumnWaiting,
		// Review of the Inbox: a decision in progress is the owner's when a
		// human holds it, and the holding agent's work otherwise.
		"bead:demo-b12": board.ColumnWaiting,
		"bead:demo-b13": board.ColumnInFlight,
	}
	for ref, col := range want {
		card, ok := cards[ref]
		if !ok {
			t.Errorf("%s: no card", ref)
			continue
		}
		if card.Column != col {
			t.Errorf("%s: column %s, want %s", ref, card.Column, col)
		}
	}
	for _, action := range m.Next {
		if action.CardID == "bead:demo-b1" {
			t.Error("unassigned blocked work appears in Next without a named blocker")
		}
	}
	// A decision bead that no question names is a decision row that says
	// the options have not been sent; the row keeps its show command and
	// the tracker kind stays "bead".
	i := slices.IndexFunc(m.Inbox.Items, func(it board.OwnerItem) bool { return it.ID == "bead:demo-b11" })
	if i < 0 || m.Inbox.Items[i].Kind != "bead" || m.Inbox.Items[i].Read == nil || m.Inbox.Items[i].Summary != "The options have not been sent yet." {
		t.Errorf("the decision bead is not an Inbox decision row without options: %+v", m.Inbox.Items)
	}
	if _, ok := cards["bead:demo-b9"]; ok {
		t.Error("deferred bead is shown on the columns")
	}
	if marks := strings.Join(cards["bead:demo-b4"].Marks, ","); !strings.Contains(marks, "assignee not mapped: Jane Doe") {
		t.Errorf("demo-b4 marks = %q", marks)
	}

	// Pro finding 1: two obligations in one thread stay two cards with a
	// related token; a bead in an AMQ subject is related, never merged.
	r1, r2 := cards[refR1], cards[refR2]
	if len(r1.Items) != 1 || len(r2.Items) != 1 {
		t.Fatalf("thread obligations merged: %d and %d items", len(r1.Items), len(r2.Items))
	}
	if !hasToken(r2, "amq-thread:s1/p2p/alpha__beta", "same thread as 1 other obligation") {
		t.Errorf("r2 related = %+v", r2.Related)
	}
	if !hasToken(r1, "bead:demo-b3", "subject mention") {
		t.Errorf("r1 related = %+v", r1.Related)
	}
	if len(cards["bead:demo-b3"].Items) != 1 {
		t.Error("mentioned bead merged into the obligation card")
	}

	// Pro finding 4: the complete action answers T5 in s1, where the
	// requester is, with --kind from completion; a todo completes with
	// --labels done, and acknowledge is a separate command.
	gotAction := actionCommand(cards[refT5], "complete")
	for _, want := range []string{"AMQ_GLOBAL_ROOT", "amq env --session s2 --me user --shell sh", "$AM_BASE_ROOT_ID", "amq reply --me user --id 2026-10-22T08-00-00.000Z_pid101_aa11bb22 --kind answer --body -"} {
		if !strings.Contains(gotAction, want) {
			t.Errorf("T5 complete = %q, missing %q", gotAction, want)
		}
	}
	if got := actionCommand(cards[refTodo], "complete"); !strings.Contains(got, "--kind status --labels done --notify wake --body -") {
		t.Errorf("todo complete = %q", got)
	}
	if got := actionCommand(cards[refTodo], "acknowledge"); !strings.Contains(got, "--kind status --notify passive --body -") {
		t.Errorf("todo acknowledge = %q", got)
	}

	// Waiting on you sorts oldest reason first and keeps the unread-for-user
	// counts apart from its cards.
	if first := column(m, board.ColumnWaiting).Cards[0].ID; first != "bead:demo-b6" {
		t.Errorf("first waiting card = %s", first)
	}
	if len(m.Gates) != 2 || m.Gates[0].Session != "s1" || m.Gates[0].OpenCount != 1 {
		t.Errorf("gates = %+v", m.Gates)
	}

	// The roster is keyed by session: alpha is live in s1 and quiet in s2.
	if got := liveness(m, "s1", "alpha"); got != "live" {
		t.Errorf("s1/alpha = %q", got)
	}
	if got := liveness(m, "s2", "alpha"); got != "quiet" {
		t.Errorf("s2/alpha = %q", got)
	}
}

func TestBoardPageShowsBeadDescriptionAndNotes(t *testing.T) {
	m := runBoard(t, fakeRunner{t: t, outputs: outputs("thread-open.json")}, true)
	// The web board has no Work card, so the bead prose is on the JSON face
	// only; the page shows neither the description nor the notes.
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"User outcome: the owner picks one cache format.", "waits on the owner's choice."} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("JSON lacks %q", want)
		}
	}
	var page bytes.Buffer
	if err := board.WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), "User outcome: the owner picks one cache format.") || strings.Contains(page.String(), "<summary>Notes</summary>") {
		t.Error("the page shows bead prose without a Work card")
	}
	found := false
	for _, c := range cardsByRef(m) {
		found = found || c.Summary == "The owner picks one cache format."
	}
	if !found {
		t.Error("no card carries the bead's one-sentence summary")
	}
}

// Pro finding 13: with AMQ failing, beads cards still place and the roster
// says why it is missing.
func TestBoardKeepsBeadsCardsWhenAMQFails(t *testing.T) {
	m := runBoard(t, fakeRunner{t: t, outputs: outputs("thread-open.json"), failAMQ: true}, true)
	if s := source_(m, "amq"); s.Status != board.StatusDegraded || !s.ReadFailed {
		t.Errorf("amq status = %s readFailed=%v", s.Status, s.ReadFailed)
	}
	if card, ok := cardsByRef(m)["bead:demo-b5"]; !ok || card.Column != board.ColumnUnclaimed {
		t.Errorf("demo-b5 not in Unclaimed: %+v", card)
	}
	if !strings.Contains(m.RosterNote, "AMQ unavailable") {
		t.Errorf("roster note = %q", m.RosterNote)
	}
}

// Pro finding 8: an empty Waiting on you column says what was not assessed
// instead of "nothing".
func TestBoardEmptyWaitingNamesCoverageGap(t *testing.T) {
	m := runBoard(t, fakeRunner{t: t, outputs: outputs("thread-open-agents-only.json")}, false)
	if s := source_(m, "beads"); s.Status != board.StatusUnavailable {
		t.Errorf("beads status = %s", s.Status)
	}
	waiting := column(m, board.ColumnWaiting)
	if len(waiting.Cards) != 0 {
		t.Fatalf("waiting cards = %d", len(waiting.Cards))
	}
	for _, want := range []string{"Read: amq obligations since 2026-10-08", "Not assessed", "1 ambiguous replies"} {
		if !strings.Contains(waiting.Empty, want) {
			t.Errorf("empty state %q lacks %q", waiting.Empty, want)
		}
	}
}

// Regressions from the Codex review of PR #1172: each row is one P2 finding.
func TestBoardSourceDefects(t *testing.T) {
	replace := func(old, new string) func(string) string {
		return func(s string) string {
			if !strings.Contains(s, old) {
				panic("fixture lacks " + old)
			}
			return strings.Replace(s, old, new, 1)
		}
	}
	for _, tc := range []struct {
		name  string
		edit  map[string]func(string) string
		fail  map[string]error
		check func(t *testing.T, m board.Model)
	}{
		{
			// P2 1: an inbox doctor could not read looked empty and counted.
			// Live board 2026-10-25: one incomplete mailbox marked the whole
			// AMQ source degraded; it is a coverage note on an ok source.
			name: "unreadable inbox is not counted",
			edit: map[string]func(string) string{"amq doctor --facts --all-sessions --json": replace(
				`{"handle": "alpha", "unread_count": 0,`,
				`{"handle": "alpha", "unread_count": 0, "unread_count_error": "open inbox/new: permission denied",`)},
			check: func(t *testing.T, m board.Model) {
				if s := source_(m, "amq"); s.Status != board.StatusOK || !s.Partial || s.ReadFailed || !strings.Contains(s.Coverage.Detail, "1 mailbox not counted: s1/alpha") {
					t.Errorf("amq source = %s partial=%v %q", s.Status, s.Partial, s.Coverage.Detail)
				}
				const countError = "unread count unavailable"
				if a, ok := rosterAgent(m, "s1", "alpha"); !ok || a.Counted || a.CountError != countError {
					t.Errorf("s1/alpha found=%v counted=%v count error=%q", ok, a.Counted, a.CountError)
				}
			},
		},
		{
			// P2 2: a failed amq env left the source healthy with no peers.
			name: "failed env degrades the source and keeps its data",
			fail: map[string]error{"amq env --json": errors.New("amq env: config unreadable")},
			check: func(t *testing.T, m board.Model) {
				if s := source_(m, "amq"); s.Status != board.StatusDegraded || s.ReadFailed || !strings.Contains(s.Detail, "env failed") {
					t.Errorf("amq source = %s %q", s.Status, s.Detail)
				}
				if _, ok := cardsByRef(m)[refT5]; !ok {
					t.Error("obligation card dropped")
				}
			},
		},
		{
			// P2 3: a thread named "$USER" was rendered for shell expansion.
			name: "source value equal to the user placeholder is quoted",
			edit: map[string]func(string) string{"amq thread open --all-sessions --include-base --json": replace(
				`"thread": "p2p/alpha__user"`, `"thread": "\"$USER\""`)},
			check: func(t *testing.T, m board.Model) {
				cards := cardsByRef(m)
				if got := actionCommand(cards[refT5], "show thread"); !strings.Contains(got, `--id '"$USER"'`) {
					t.Errorf("T5 complete = %q", got)
				}
				if got := actionCommand(cards["bead:demo-b5"], "claim"); !strings.Contains(got, `bd --actor "${AM_ME:?set AM_ME}" update demo-b5 --claim`) || strings.Contains(got, "--db") {
					t.Errorf("demo-b5 claim = %q", got)
				}
			},
		},
		{
			// A partial read names the obligations it rejected (audit 2026-11-10).
			name: "rejected obligation is named in the coverage detail",
			edit: map[string]func(string) string{"amq thread open --all-sessions --include-base --json": replace(
				`"key": "s1/2026-10-22T10-30-00.000Z_pid104_a1b2c3d4/beta"`, `"key": ""`)},
			check: func(t *testing.T, m board.Model) {
				if s := source_(m, "amq"); !s.Partial || s.ReadFailed || !strings.Contains(s.Coverage.Detail, "1 obligations with an invalid key or handle") {
					t.Errorf("amq source partial=%v %q", s.Partial, s.Coverage.Detail)
				}
			},
		},
		{
			// Review finding 2026-11-25: who's presence note carries its own
			// note_at, and the roster must keep the pair together.
			name: "who note keeps its note_at on the roster",
			check: func(t *testing.T, m board.Model) {
				if a, ok := rosterAgent(m, "s1", "alpha"); !ok || a.Note != "waiting on review" || a.NoteAt != "2026-10-22T09:30:00Z" {
					t.Errorf("s1/alpha note=%q noteAt=%q found=%v", a.Note, a.NoteAt, ok)
				}
			},
		},
		{
			// A failed provider read is a degradation, not a healthy partial.
			name: "a mailbox obligation read that did not happen is not healthy partial",
			fail: map[string]error{"amq thread open --all-sessions --include-base --json": errors.New("read failed")},
			check: func(t *testing.T, m board.Model) {
				if s := source_(m, "amq"); !s.ReadFailed {
					t.Errorf("amq source readFailed=%v status=%s", s.ReadFailed, s.Status)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := runBoard(t, fakeRunner{t: t, outputs: outputs("thread-open.json"), edit: tc.edit, fail: tc.fail}, true)
			tc.check(t, m)
		})
	}
}

func rosterAgent(m board.Model, session, handle string) (board.RosterAgent, bool) {
	for _, rs := range m.Roster {
		if rs.Session != session {
			continue
		}
		for _, a := range append(append([]board.RosterAgent{}, rs.Agents...), rs.Quiet...) {
			if a.Handle == handle {
				return a, true
			}
		}
	}
	return board.RosterAgent{}, false
}

func hasToken(c board.Card, ref, basis string) bool {
	for _, tok := range c.Related {
		if tok.Ref.String() == ref && tok.Basis == basis {
			return true
		}
	}
	return false
}

func actionCommand(c board.Card, prefix string) string {
	for _, a := range c.Actions {
		if strings.HasPrefix(a.Label, prefix) {
			return a.Command
		}
	}
	return ""
}

func liveness(m board.Model, session, handle string) string {
	for _, rs := range m.Roster {
		if rs.Session != session {
			continue
		}
		for _, a := range append(rs.Agents, rs.Quiet...) {
			if a.Handle == handle {
				return a.Liveness
			}
		}
	}
	return ""
}
