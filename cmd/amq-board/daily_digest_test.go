package main

import (
	"bytes"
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
)

func TestDailyDigestGroupsAndExcludesLeadFloorWork(t *testing.T) {
	problems := []board.Problem{
		{Kind: board.ProblemPromiseOverdue, Text: "PROMISE OVERDUE demo-1 promise 1 due 06:00"},
		{Kind: board.ProblemInstructionOverdue, Request: unrecordedOwnerRequest, Text: "2 owner messages not recorded"},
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
	for _, want := range []string{"PROMISE OVERDUE", "UNRECORDED", "OVERDUE", "WAITING ON OWNER", "ORPHANED", "2 owner messages not recorded", "card has no worker"} {
		if !strings.Contains(body, want) {
			t.Fatalf("digest missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "lead-only PR failure") {
		t.Fatalf("excluded floor kind reached the digest:\n%s", body)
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
			problem := board.Problem{Kind: group.kinds[0], Text: strings.Repeat("x", 800)}
			if group.onlyRequest != "" {
				problem.Request = group.onlyRequest
			}
			problems = append(problems, problem)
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
	environment := []string{"HOME=" + home, "USERPROFILE=" + home, "PATH=" + os.Getenv("PATH"), "AM_ROOT=" + queueRoot, "AMQ_NO_UPDATE_CHECK=1"}
	cmd := exec.Command(exe, "init", "--root", queueRoot, "--agents", "observer,lead")
	cmd.Env = environment
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("init digest queue: %v: %s", err, out)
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
	already, err := dailyDigestAlreadySent(n.store.BaseRoot, n.observer, []string{"other"}, n.env.Now().Format("2006-01-02"), time.UTC)
	if err != nil || already {
		t.Fatalf("different recipient set deduped: %v, %v", already, err)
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

func TestDailyDigestHealthyFloorSendsNothing(t *testing.T) {
	n, _, log := newDailyDigestTestNotifier(t)
	n.after(t.Context(), board.Config{DailyDigest: "06:30"}, board.NotifyReport{Evaluated: true})
	if got := len(digestOutbox(t, n)); got != 0 {
		t.Fatalf("healthy floor sent %d messages", got)
	}
	if !strings.Contains(log.String(), "skipped-healthy") {
		t.Fatalf("healthy decision was silent: %s", log.String())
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
	if cfg.Board.DailyDigest != "06:30" || validateDailyDigestRecipients(cfg.Board, nil) == nil || validateDailyDigestRecipients(cfg.Board, []string{"lead"}) != nil {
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
