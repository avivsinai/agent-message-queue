package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestDailyDigestGroupsAndExcludesLeadFloorWork(t *testing.T) {
	problems := []board.Problem{
		{Kind: board.ProblemPromiseOverdue, Text: "PROMISE OVERDUE demo-1 promise 1 due 06:00"},
		{Kind: board.ProblemInstructionOverdue, Request: ":unrecorded-owner-messages", Text: "legacy unrecorded row"},
		{Kind: board.ProblemInstructionOverdue, Request: "instruction-1", Text: "instruction-1 is 24h old"},
		{Kind: board.ProblemReplyOverdue, Text: "reply is overdue"},
		{Kind: board.ProblemNewsOverdue, Text: "news is overdue"},
		{Kind: board.ProblemDoorWithoutGo, Text: "door waits for owner"},
		{Kind: board.ProblemSeatWaitsOnDialog, Text: "dialog waits for owner"},
		{Kind: board.ProblemDecisionWithoutOptions, Text: "owner has no answer options"},
		{Kind: board.ProblemNotWorked, Text: "card has no worker"},
		{Kind: board.ProblemSeatSilentOnWork, Text: "seat is silent"},
		{Kind: board.ProblemPRCIFailed, Text: "lead-only PR failure"},
	}
	body := formatDailyDigest("2026-12-16", problems)
	for _, want := range []string{"PROMISE OVERDUE", "OVERDUE", "WAITING ON OWNER", "ORPHANED", "legacy unrecorded row", "card has no worker"} {
		if !strings.Contains(body, want) {
			t.Fatalf("digest missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "lead-only PR failure") {
		t.Fatalf("excluded floor kind reached the digest:\n%s", body)
	}
	if strings.Contains(body, "UNRECORDED\n") || !strings.Contains(body, "OVERDUE\n- legacy unrecorded row\n- instruction-1 is 24h old\n") {
		t.Fatalf("legacy unrecorded row did not use the ordinary group:\n%s", body)
	}
}

func TestDailyDigestGroupLimit(t *testing.T) {
	var problems []board.Problem
	for i := 0; i < 8; i++ {
		problems = append(problems, board.Problem{Kind: board.ProblemPromiseOverdue, Text: fmt.Sprintf("promise row %d", i)})
	}
	body := formatDailyDigest("2026-12-16", problems)
	if strings.Count(body, "- promise row") != dailyDigestGroupLimit || !strings.Contains(body, "+3 more") {
		t.Fatalf("group cap missing:\n%s", body)
	}
}

func TestDailyDigestBodyIsBounded(t *testing.T) {
	var problems []board.Problem
	for _, group := range dailyDigestGroups {
		for i := 0; i < dailyDigestGroupLimit+2; i++ {
			problems = append(problems, board.Problem{Kind: group.kinds[0], Text: strings.Repeat("x", 800)})
		}
	}
	body := formatDailyDigest("2026-12-16", problems)
	if len(body) > dailyDigestBodyLimit || !strings.Contains(body, "+More rows omitted.") {
		t.Fatalf("digest length=%d, want <= %d with an omission marker", len(body), dailyDigestBodyLimit)
	}
}

func newDailyDigestTestNotifier(t *testing.T, session ...string) (*dailyDigestNotifier, *time.Time, *bytes.Buffer) {
	t.Helper()
	exe := buildAnswerCLI(t)
	root, home := t.TempDir(), t.TempDir()
	queueRoot := root
	if len(session) > 0 {
		queueRoot = filepath.Join(root, session[0])
	}
	environment := []string{"HOME=" + home, "USERPROFILE=" + home, "PATH=" + os.Getenv("PATH"), "AM_ROOT=" + root, "AMQ_NO_UPDATE_CHECK=1"}
	cmd := exec.Command(exe, "init", "--root", root, "--agents", "observer,lead,dispatch")
	cmd.Env = environment
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("init digest queue: %v: %s", err, out)
	}
	if len(session) > 0 {
		cmd = exec.Command(exe, "session", "create", session[0], "--root", root)
		cmd.Env = environment
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create digest session: %v: %s", err, out)
		}
		for i, entry := range environment {
			if strings.HasPrefix(entry, "AM_ROOT=") {
				environment[i] = "AM_ROOT=" + queueRoot
			}
		}
		cmd = exec.Command(exe, "init", "--root", queueRoot, "--agents", "observer,lead,dispatch")
		cmd.Env = environment
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("init digest child queue: %v: %s", err, out)
		}
	}
	storeDir := filepath.Join(queueRoot, "board-test")
	if err := os.Mkdir(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC()
	now := time.Date(today.Year(), today.Month(), today.Day(), 7, 0, 0, 0, time.UTC)
	var log bytes.Buffer
	sessionName := ""
	if len(session) > 0 {
		sessionName = session[0]
	}
	n := &dailyDigestNotifier{
		store: board.Store{BaseRoot: root, Dir: storeDir}, session: sessionName, observer: "observer", recipients: []string{"lead"}, log: &log,
		env: board.Env{Dir: queueRoot, Now: func() time.Time { return now }, Run: execRunner{amqExe: exe, amqEnv: environment}},
	}
	return n, &now, &log
}

func digestOutboxRoot(n *dailyDigestNotifier) string {
	if n.session != "" {
		return filepath.Join(n.store.BaseRoot, n.session)
	}
	return n.store.BaseRoot
}

func digestOutbox(t *testing.T, n *dailyDigestNotifier) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(fsq.AgentOutboxSent(digestOutboxRoot(n), n.observer))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestDailyDigestRealSendDedupesAcrossRestart(t *testing.T) {
	n, _, log := newDailyDigestTestNotifier(t)
	cfg := board.Config{DailyDigest: "06:30"}
	report := board.NotifyReport{Evaluated: true, Problems: []board.Problem{{Kind: board.ProblemPromiseOverdue, Text: "PROMISE OVERDUE demo-1 promise 1 due 06:00"}}}
	n.after(t.Context(), cfg, report)
	entries := digestOutbox(t, n)
	if len(entries) != 1 {
		t.Fatalf("sent files=%d, want 1; log=%s", len(entries), log.String())
	}
	message, err := format.ReadMessageFile(filepath.Join(fsq.AgentOutboxSent(digestOutboxRoot(n), n.observer), entries[0].Name()))
	if err != nil || message.Header.Kind != "status" || message.Header.Notify != "wake" || message.Header.Priority != "normal" || !strings.Contains(message.Body, "PROMISE OVERDUE") {
		t.Fatalf("digest message=%+v, %v", message, err)
	}
	n.after(t.Context(), cfg, report)
	restarted := *n
	restarted.sentDay = ""
	restarted.after(t.Context(), cfg, report)
	if got := len(digestOutbox(t, &restarted)); got != 1 {
		t.Fatalf("after repeat and restart sent files=%d, want 1", got)
	}
	if !strings.Contains(log.String(), "skipped-already-sent") {
		t.Fatalf("missing restart dedupe log: %s", log.String())
	}
	n.after(t.Context(), cfg, board.NotifyReport{Err: errors.New("stale")})
	if strings.Contains(log.String(), "failed:") {
		t.Fatalf("a completed day logged a later failure: %s", log.String())
	}
	already, err := dailyDigestAlreadySent(n.store.BaseRoot, n.observer, []string{"other"}, n.env.Now().Format("2006-01-02"), time.UTC, true)
	if err != nil || already {
		t.Fatalf("different recipient set deduped: %v, %v", already, err)
	}
}

func TestDailyDigestInfersCoordinatorAcrossSessions(t *testing.T) {
	n, now, log := newDailyDigestTestNotifier(t, "source")
	n.recipients = nil
	runner := n.env.Run.(execRunner)
	hub := filepath.Join(n.store.BaseRoot, "operations")
	cmd := exec.Command(runner.amqExe, "session", "create", "operations", "--root", n.store.BaseRoot)
	cmd.Env = runner.amqEnv
	for i, entry := range cmd.Env {
		if strings.HasPrefix(entry, "AM_ROOT=") {
			cmd.Env[i] = "AM_ROOT=" + n.store.BaseRoot
		}
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create coordinator session: %v: %s", err, out)
	}
	cmd = exec.Command(runner.amqExe, "init", "--root", hub, "--agents", "dispatch,dispatch-alt")
	cmd.Env = runner.amqEnv
	for i, entry := range cmd.Env {
		if strings.HasPrefix(entry, "AM_ROOT=") {
			cmd.Env[i] = "AM_ROOT=" + hub
		}
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("init coordinator queue: %v: %s", err, out)
	}
	sourceID, err := fsq.StableTreeIdentity(digestOutboxRoot(n))
	if err != nil {
		t.Fatal(err)
	}
	baseID, err := fsq.StableTreeIdentity(n.store.BaseRoot)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(n.store.BaseRoot, baseID, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	n.store = store
	initial, err := n.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Publication uses the real clock; a fixed noon zone keeps the digest due on one local day.
	wall := time.Now().UTC()
	noon := time.FixedZone("test-noon", (12-wall.Hour())*3600)
	*now = wall.In(noon)
	published, err := n.store.CommitState(t.Context(), board.Acquisition{ProjectID: initial.ProjectID, Input: board.Input{Now: n.env.Now(), Results: []board.NamedResult{
		{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: n.env.Now(), AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: "source"}, {Name: "operations"}}}, Roster: []board.RosterEntry{{Session: "operations", Handle: "dispatch", Role: "coordinator", ValidHandle: true}}}},
		{Name: "amq-history", Result: board.Result{Status: board.StatusOK, ObservedAt: n.env.Now()}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	publishedAt := published.PublishedAt
	if err := n.store.WriteFreshness(published, publishedAt); err != nil {
		t.Fatal(err)
	}
	*now = publishedAt.Add(time.Minute).In(noon)
	if observed := published.SourceObservedAt(n.store.Freshness()); !observed.Before(n.env.Now()) {
		t.Fatalf("digest time %s does not follow source observation %s", n.env.Now(), observed)
	}
	runner.amqEnv = append(runner.amqEnv, "AM_ROOT="+digestOutboxRoot(n), "AM_ROOT_ID="+sourceID,
		"AM_BASE_ROOT="+n.store.BaseRoot, "AM_BASE_ROOT_ID="+baseID, "AM_SESSION=source", "AM_ME=observer")
	n.env.Run = runner
	cfg := board.Config{DailyDigest: "12:00"}
	report := board.NotifyReport{Evaluated: true, State: published, Problems: []board.Problem{{Kind: board.ProblemPromiseOverdue, Text: "PROMISE OVERDUE demo-1 promise 1 due 06:00"}}}
	n.after(t.Context(), cfg, report)
	entries := digestOutbox(t, n)
	if len(entries) != 1 {
		t.Fatalf("inferred digest sent files = %d, log = %s", len(entries), log.String())
	}
	message, err := format.ReadMessageFile(filepath.Join(fsq.AgentOutboxSent(digestOutboxRoot(n), n.observer), entries[0].Name()))
	if err != nil || len(message.Header.To) != 1 || message.Header.To[0] != "dispatch" {
		t.Fatalf("inferred digest recipients = %+v, err = %v", message.Header.To, err)
	}
	inbox, err := filepath.Glob(filepath.Join(fsq.AgentInboxNew(hub, "dispatch"), "*.md"))
	if err != nil || len(inbox) != 1 {
		t.Fatalf("coordinator inbox = %v, err = %v", inbox, err)
	}
	restarted := *n
	restarted.sentDay = ""
	restarted.after(t.Context(), cfg, report)
	if got := len(digestOutbox(t, &restarted)); got != 1 || !strings.Contains(log.String(), "published_role") {
		t.Fatalf("inferred digest restart files = %d, log = %s", got, log.String())
	}
	route, err := resolveDailyDigestRoute(published, cfg, n.env.Now(), n.store.Freshness(), nil, "observer", "source")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(route)
	if err != nil || string(raw) != `{"recipients":["dispatch"],"session":"operations","source":"published_role"}` {
		t.Fatalf("digest route JSON = %s, err = %v", raw, err)
	}
	_, err = resolveDailyDigestRoute(published, cfg, n.env.Now(), n.store.Freshness(), nil, "dispatch", "operations")
	if err == nil || !strings.Contains(err.Error(), `observer "dispatch" cannot also be the published coordinator in session operations`) {
		t.Fatalf("observer/coordinator self-route error = %v", err)
	}

	replacement, err := n.store.CommitState(t.Context(), board.Acquisition{ProjectID: published.ProjectID, Input: board.Input{Now: n.env.Now(), Results: []board.NamedResult{
		{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: n.env.Now(), AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: "source"}, {Name: "operations"}}}, Roster: []board.RosterEntry{{Session: "operations", Handle: "dispatch-alt", Role: "coordinator", ValidHandle: true}}}},
		{Name: "amq-history", Result: board.Result{Status: board.StatusOK, ObservedAt: n.env.Now()}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.store.WriteFreshness(replacement, replacement.PublishedAt); err != nil {
		t.Fatal(err)
	}
	*now = replacement.PublishedAt.Add(time.Minute).In(noon)
	report.State = replacement
	restarted.sentDay = ""
	restarted.after(t.Context(), cfg, report)
	if got := len(digestOutbox(t, &restarted)); got != 1 {
		t.Fatalf("changed coordinator after restart sent %d files, want 1; log = %s", got, log.String())
	}
}

func TestDailyDigestRouteRefusesInferredRecipientFromBaseWatch(t *testing.T) {
	_, err := resolveDailyDigestRoute(board.Snapshot{}, board.Config{}, time.Now(), board.Freshness{}, nil, "observer", "")
	if err == nil || !strings.Contains(err.Error(), "run with --session <name> where the observer is registered, or pass --notify <handle> registered in the base session") {
		t.Fatalf("base-watch route error = %v", err)
	}
}

// Review finding: the inferred-route remedy named --to, which amq-board
// does not accept, instead of its --notify flag.
func TestDailyDigestRouteRemedyNamesNotify(t *testing.T) {
	_, err := resolveDailyDigestRoute(board.Snapshot{}, board.Config{}, time.Now(), board.Freshness{}, nil, "observer", "source")
	if err == nil || !strings.Contains(err.Error(), "keep the board fresh, or pass --notify <handle>") {
		t.Fatalf("route remedy = %v", err)
	}
}

func TestDailyDigestSessionSendDedupesAcrossRestart(t *testing.T) {
	n, _, _ := newDailyDigestTestNotifier(t, "source")
	cfg := board.Config{DailyDigest: "06:30"}
	report := board.NotifyReport{Evaluated: true, Problems: []board.Problem{{Kind: board.ProblemReplyOverdue, Text: "reply is overdue"}}}
	n.after(t.Context(), cfg, report)
	restarted := *n
	restarted.sentDay = ""
	restarted.after(t.Context(), cfg, report)
	if got := len(digestOutbox(t, &restarted)); got != 1 {
		t.Fatalf("named session sent files=%d, want 1", got)
	}
}

// Review finding: observer-only watches evaluated the floor while the digest
// was off, not due, or already sent.
// Review finding: PR #2869 review: a healthy day ran the full floor check on every pass until midnight.
func TestDailyDigestNeedsEvaluation(t *testing.T) {
	now := time.Date(2026, 12, 21, 7, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name       string
		configured string
		sentDay    string
		doneDay    string
		want       bool
	}{
		{name: "off"},
		{name: "not due", configured: "07:01"},
		{name: "due", configured: "07:00", want: true},
		{name: "already sent", configured: "06:30", sentDay: "2026-12-21"},
		{name: "already healthy", configured: "06:30", doneDay: "2026-12-21"},
	} {
		t.Run(test.name, func(t *testing.T) {
			n := dailyDigestNotifier{env: board.Env{Now: func() time.Time { return now }}, sentDay: test.sentDay, doneDay: test.doneDay}
			if got := n.needsEvaluation(board.Config{DailyDigest: test.configured}); got != test.want {
				t.Fatalf("needsEvaluation = %t, want %t", got, test.want)
			}
		})
	}
}

func TestDailyDigestHealthyFloorSendsNothing(t *testing.T) {
	n, _, log := newDailyDigestTestNotifier(t)
	n.after(t.Context(), board.Config{DailyDigest: "06:30"}, board.NotifyReport{Evaluated: true})
	if got := len(digestOutbox(t, n)); got != 0 {
		t.Fatalf("healthy floor sent %d messages", got)
	}
	if !strings.Contains(log.String(), "skipped-healthy") {
		t.Fatalf("healthy decision was silent: %s", log.String())
	}
	n.after(t.Context(), board.Config{DailyDigest: "06:30"}, board.NotifyReport{Evaluated: true, Problems: []board.Problem{{Kind: board.ProblemReplyOverdue, Text: "late problem"}}})
	if got := len(digestOutbox(t, n)); got != 0 {
		t.Fatalf("a later pass replaced the morning's healthy decision with %d messages", got)
	}
}

func TestDailyDigestFailedSendRetriesWithoutDuplicate(t *testing.T) {
	n, _, log := newDailyDigestTestNotifier(t)
	good := n.env.Run
	runner := good.(execRunner)
	runner.amqExe = filepath.Join(n.store.BaseRoot, "missing-amq")
	n.env.Run = runner
	cfg := board.Config{DailyDigest: "06:30"}
	report := board.NotifyReport{Evaluated: true, Problems: []board.Problem{{Kind: board.ProblemReplyOverdue, Text: "reply is overdue"}}}
	n.after(t.Context(), cfg, report)
	n.after(t.Context(), cfg, report)
	if got := strings.Count(log.String(), "failed:"); got != 1 {
		t.Fatalf("repeated failure logged %d times: %s", got, log.String())
	}
	n.env.Run = good
	n.after(t.Context(), cfg, report)
	if got := len(digestOutbox(t, n)); got != 1 {
		t.Fatalf("retry sent files=%d, want 1; log=%s", got, log.String())
	}
}

func TestDailyDigestConfigAndLocalTime(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".amq", board.ConfigFile)
	if err := os.WriteFile(path, []byte(`{"daily_digest":"06:30"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _ := loadConfigFiles(dir, "")
	if cfg.Board.DailyDigest != "06:30" || validateDailyDigestRecipients(cfg.Board, nil, "", "source") == nil || validateDailyDigestRecipients(cfg.Board, []string{"lead"}, "observer", "") != nil || validateDailyDigestRecipients(cfg.Board, nil, "observer", "source") != nil || validateDailyDigestRecipients(cfg.Board, nil, "observer", "") == nil {
		t.Fatalf("daily digest config/recipient validation = %+v", cfg.Board)
	}
	if err := os.WriteFile(path, []byte(`{"daily_digest":"25:00"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := loadConfigFiles(dir, "")
	if cfg.Board.DailyDigest != "" || len(warnings) == 0 {
		t.Fatalf("invalid time was not refused: %+v, %v", cfg.Board, warnings)
	}
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 8, 4, 0, 0, 0, location)
	if day, due := dailyDigestDue("02:30", now); !due || day != "2026-03-08" {
		t.Fatalf("DST catch-up = %s, %v", day, due)
	}
}

// Review finding: PR #2869 review: sync --as without --watch was accepted and stored an observer.
func TestSyncAsRequiresWatch(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	code := 0
	_, stderr := captureTestOutput(t, func() { code = runSyncWithContext(t.Context(), []string{"--as", "observer"}) })
	if code != exitUsage || !strings.Contains(stderr, "--as requires --watch") {
		t.Fatalf("sync --as exit = %d, stderr = %q", code, stderr)
	}
}

func TestDailyDigestOneShotSyncIgnoresTime(t *testing.T) {
	exe := buildAnswerCLI(t)
	f := newAnswerFixtureMode(t, exe, "", false, true, "")
	testenv.ClearSessionRouting()
	t.Setenv("AM_ME", thread.HumanHandle)
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	bin := t.TempDir()
	if err := os.Symlink(exe, filepath.Join(bin, "amq")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(f.projectDir)
	if err := os.MkdirAll(filepath.Join(f.projectDir, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.projectDir, ".amq", board.ConfigFile), []byte(`{"daily_digest":"06:30"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := runSync(nil); code != 0 {
		t.Fatalf("one-shot sync with daily_digest = %d, want 0", code)
	}
}

func TestSyncWatchReturnsOnContextCancel(t *testing.T) {
	resetCollectorPercent(t)
	exe := buildAnswerCLI(t)
	f := newAnswerFixtureMode(t, exe, "", false, true, "")
	testenv.ClearSessionRouting()
	t.Setenv("AM_ME", thread.HumanHandle)
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	bin := t.TempDir()
	if err := os.Symlink(exe, filepath.Join(bin, "amq")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(f.projectDir)
	before, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	out := filepath.Join(bin, "watch.prom")
	go func() {
		done <- runSyncWithContext(ctx, []string{"--watch", "--no-self-upgrade", "--metrics-out", out})
	}()
	published := false
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for !published {
		select {
		case <-ticker.C:
			state, err := f.store.ReadContext(t.Context())
			if err == nil && (state.Generation != before.Generation || state.PublishedAt.After(before.PublishedAt)) {
				data, readErr := os.ReadFile(out)
				published = readErr == nil && bytes.Contains(data, []byte("amq_board_snapshot_stale")) && bytes.Contains(data, []byte(state.ProjectID))
			}
		case code := <-done:
			t.Fatalf("watch exited before cancellation: %d", code)
		case <-deadline.C:
			cancel()
			<-done
			t.Fatal("watch did not publish snapshot and metrics within 30 seconds")
		}
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("canceled watch exit = %d, want 0", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("canceled watch did not return within 10 seconds")
	}
}

func TestDailyDigestTwoRecipientsSendOnce(t *testing.T) {
	n, _, log := newDailyDigestTestNotifier(t)
	runner := n.env.Run.(execRunner)
	cmd := exec.Command(runner.amqExe, "init", "--root", n.env.Dir, "--agents", "alpha", "--add")
	cmd.Env = runner.amqEnv
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("add second recipient: %v: %s", err, out)
	}
	n.recipients = []string{"lead", "alpha"}
	cfg := board.Config{DailyDigest: "06:30"}
	report := board.NotifyReport{Evaluated: true, Problems: []board.Problem{{Kind: board.ProblemReplyOverdue, Text: "reply is overdue"}}}
	n.after(t.Context(), cfg, report)
	for _, order := range [][]string{{"lead", "alpha"}, {"alpha", "lead"}} {
		restarted := *n
		restarted.sentDay, restarted.recipients = "", order
		restarted.after(t.Context(), cfg, report)
	}
	if got := len(digestOutbox(t, n)); got != 1 {
		t.Fatalf("two-recipient digests=%d, want 1; log=%s", got, log.String())
	}
}

func TestDailyDigestUsesActiveProblems(t *testing.T) {
	n, _, _ := newDailyDigestTestNotifier(t)
	report := board.NotifyReport{Evaluated: true, Problems: []board.Problem{
		{Kind: board.ProblemSeatSilentOnWork, Session: "s", Handle: "w1", Request: "r1", Text: "w1 is silent on request one"},
		{Kind: board.ProblemSeatSilentOnWork, Session: "s", Handle: "w1", Request: "r2", Text: "w1 is silent on request two"},
	}}
	n.after(t.Context(), board.Config{DailyDigest: "06:30"}, report)
	entries := digestOutbox(t, n)
	if len(entries) != 1 {
		t.Fatalf("sent=%d", len(entries))
	}
	message, err := format.ReadMessageFile(filepath.Join(fsq.AgentOutboxSent(digestOutboxRoot(n), n.observer), entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(message.Body, "- w1 is silent"); got != 1 {
		t.Fatalf("silent rows=%d, want 1:\n%s", got, message.Body)
	}
}

func TestDailyDigestBodyCapIncludesMarker(t *testing.T) {
	head := len("Daily owner digest 2026-12-16\n") + len("\n") + len("PROMISE OVERDUE\n")
	body := formatDailyDigest("2026-12-16", []board.Problem{
		{Kind: board.ProblemPromiseOverdue, Text: strings.Repeat("a", 3400-head-len("- ")-1)},
		{Kind: board.ProblemNotWorked, Text: "card has no worker"},
	})
	if len(body) > 3400 {
		t.Fatalf("body=%d bytes, want <= 3400", len(body))
	}
}

func TestDailyDigestFailureLoggedOncePerDay(t *testing.T) {
	n, _, log := newDailyDigestTestNotifier(t)
	runner := n.env.Run.(execRunner)
	runner.amqExe = filepath.Join(n.store.BaseRoot, "missing-amq")
	n.env.Run = runner
	cfg := board.Config{DailyDigest: "06:30"}
	sick := board.NotifyReport{Evaluated: true, Problems: []board.Problem{{Kind: board.ProblemReplyOverdue, Text: "reply is overdue"}}}
	n.after(t.Context(), cfg, sick)
	n.after(t.Context(), cfg, board.NotifyReport{Evaluated: true})
	n.after(t.Context(), cfg, sick)
	if got := strings.Count(log.String(), "failed:"); got != 1 {
		t.Fatalf("failed logged %d times:\n%s", got, log.String())
	}
}

func TestDailyDigestProjectEmptyTurnsOff(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", board.ConfigFile), []byte(`{"daily_digest":"06:30"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".amq", board.ConfigFile), []byte(`{"daily_digest":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := loadConfigFiles(dir, home)
	if cfg.Board.DailyDigest != "" || len(warnings) != 0 {
		t.Fatalf("digest=%q warnings=%q", cfg.Board.DailyDigest, warnings)
	}
}

func TestDailyDigestOutboxRecordIsDigestOnly(t *testing.T) {
	n, _, log := newDailyDigestTestNotifier(t)
	dir := fsq.AgentOutboxSent(digestOutboxRoot(n), n.observer)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(at time.Time, labels []string, body string) {
		id, err := format.NewMessageID(at)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := (format.Message{Header: format.Header{Schema: 1, ID: id, From: "observer", To: []string{"lead"}, Thread: "p2p/lead__observer", Created: at.Format(time.RFC3339Nano), Kind: "status", Labels: labels}, Body: body}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id+".md"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(n.env.Now(), []string{"floor"}, "Floor notice")
	write(n.env.Now().Add(-24*time.Hour), []string{"floor"}, strings.Repeat("z", 300<<10))
	n.after(t.Context(), board.Config{DailyDigest: "06:30"}, board.NotifyReport{Evaluated: true, Problems: []board.Problem{{Kind: board.ProblemReplyOverdue, Text: "reply is overdue"}}})
	if got := len(digestOutbox(t, n)); got != 3 {
		t.Fatalf("outbox files=%d, want 3; log=%s", got, log.String())
	}
}
