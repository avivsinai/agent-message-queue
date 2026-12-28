package cli

// Purpose: guards the Stop hook's owed reminder. A seat that read a request
// and sent nothing on its thread in a turn is reminded once at that turn end.
// The tests write mail with the production commands (send, drain, reply) and
// call the real Stop receiver. Each row that expects no reminder breaks when
// its check is removed.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type owedSeat struct {
	t    *testing.T
	base string
	root string
}

// newOwedSeat sets up claude and codex in session collab, then ends a first
// turn of claude, which records the turn end.
func newOwedSeat(t *testing.T) *owedSeat {
	t.Helper()
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), ".agent-mail")
	seat := &owedSeat{t: t, base: base, root: filepath.Join(base, "collab")}
	if err := runInit([]string{"--root", seat.root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	if got := seat.stop(`{}`); got != "" {
		t.Fatalf("first turn end = %q, want no output", got)
	}
	return seat
}

// stop runs claude's Stop hook with input and returns its output.
func (s *owedSeat) stop(input string) string {
	s.t.Helper()
	s.seatEnv()
	defer clearSendMailboxTestEnv(s.t)
	var out bytes.Buffer
	if err := writeCoopStop(strings.NewReader(input), &out); err != nil {
		s.t.Fatal(err)
	}
	return out.String()
}

// seatEnv sets the environment of claude's seat.
func (s *owedSeat) seatEnv() {
	s.t.Setenv(envMe, "claude")
	s.t.Setenv(envRoot, s.root)
	s.t.Setenv(envBaseRoot, s.base)
	s.t.Setenv(envSession, "collab")
}

// run runs one amq command and drops its output.
func (s *owedSeat) run(cmd func([]string) error, args ...string) {
	s.t.Helper()
	if _, err := captureStdout(s.t, func() error { return cmd(append([]string{"--root", s.root}, args...)) }); err != nil {
		s.t.Fatal(err)
	}
}

// ask sends a question from codex to claude and returns its id and thread.
func (s *owedSeat) ask(subject string) (id, thread string) {
	s.t.Helper()
	sent := runSendJSONForTest(s.t, "--root", s.root, "--me", "codex", "--to", "claude", "--kind", "question", "--subject", subject, "--body", "why?", "--json")
	return sent["id"].(string), sent["thread"].(string)
}

// askAndRead sends a question to claude, which reads it with amq drain.
func (s *owedSeat) askAndRead(subject string) (id, thread string) {
	s.t.Helper()
	id, thread = s.ask(subject)
	s.run(runDrain, "--me", "claude")
	return id, thread
}

// requireOwedBlock returns the reason of an owed block that names each part.
func requireOwedBlock(t *testing.T, got string, want ...string) string {
	t.Helper()
	var out map[string]string
	if err := json.Unmarshal([]byte(got), &out); err != nil || out["decision"] != "block" || !strings.HasPrefix(out["reason"], "AMQ: you read") {
		t.Fatalf("turn end = %q, want an owed block", got)
	}
	for _, part := range want {
		if !strings.Contains(out["reason"], part) {
			t.Fatalf("reason = %q, want %q", out["reason"], part)
		}
	}
	return out["reason"]
}

func TestCoopStopRemindsOnceOfAReadRequestLeftUnanswered(t *testing.T) {
	seat := newOwedSeat(t)
	id, thread := seat.askAndRead("plan")
	requireOwedBlock(t, seat.stop(`{}`), "you read request "+id+" from codex@collab on thread "+thread,
		"Answer with amq reply --id "+id+". If you still work on it or will not do it, send one status line: amq reply --id "+id+" --kind status --notify passive")
	// Once per request: the next turn end and a new chain stay quiet.
	if got := seat.stop(`{"stop_hook_active":true}`); got != "" {
		t.Fatalf("turn end after the reminder = %q, want none", got)
	}
	if got := seat.stop(`{}`); got != "" {
		t.Fatalf("later turn end = %q, want none", got)
	}
}

// The status command that the reminder names runs as written in the seat:
// it sends the requester one line, and the next turn end stays quiet.
func TestCoopStopOwedReminderStatusCommandRuns(t *testing.T) {
	seat := newOwedSeat(t)
	id, _ := seat.askAndRead("plan")
	reason := requireOwedBlock(t, seat.stop(`{}`))
	start := strings.Index(reason, "amq reply --id "+id+" --kind status")
	end := strings.Index(reason, `"<one line>"`)
	if start < 0 || end < start {
		t.Fatalf("reason = %q, want a status command for %s", reason, id)
	}
	args := strings.Fields(reason[start:end] + "still-on-it")
	seat.seatEnv()
	if _, err := captureStdout(t, func() error { return runReply(args[2:]) }); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	clearSendMailboxTestEnv(t)
	if sent, err := os.ReadDir(fsq.AgentInboxNew(seat.root, "codex")); err != nil || len(sent) != 1 {
		t.Fatalf("codex inbox = %d messages, %v; want the status", len(sent), err)
	}
	if got := seat.stop(`{"stop_hook_active":true}`); got != "" {
		t.Fatalf("turn end after the status = %q, want none", got)
	}
}

// Any message from the seat on the thread this turn counts, a status too.
func TestCoopStopOwedSkipsAThreadAnsweredThisTurn(t *testing.T) {
	for _, kind := range []string{"answer", "status"} {
		t.Run(kind, func(t *testing.T) {
			seat := newOwedSeat(t)
			id, _ := seat.askAndRead("plan")
			seat.run(runReply, "--me", "claude", "--id", id, "--kind", kind, "--notify", "passive", "--body", "on it")
			if got := seat.stop(`{}`); got != "" {
				t.Fatalf("turn end after a %s = %q, want none", kind, got)
			}
			// An answer closes the request, so a later turn end stays quiet.
			if got := seat.stop(`{}`); kind == "answer" && got != "" {
				t.Fatalf("turn end after the answer's turn = %q, want none", got)
			}
		})
	}
}

// A status in an earlier turn leaves the request open, and this turn sent
// nothing on its thread.
func TestCoopStopOwedRemindsWhenOnlyAnEarlierTurnAnswered(t *testing.T) {
	seat := newOwedSeat(t)
	id, _ := seat.askAndRead("plan")
	seat.run(runReply, "--me", "claude", "--id", id, "--kind", "status", "--notify", "passive", "--body", "on it")
	if got := seat.stop(`{}`); got != "" {
		t.Fatalf("turn end with the status = %q, want none", got)
	}
	requireOwedBlock(t, seat.stop(`{}`), id)
}

// The seat's own open question on the thread, from an earlier turn, means it
// waits for the requester.
func TestCoopStopOwedSkipsAThreadWithTheSeatsOwnOpenQuestion(t *testing.T) {
	seat := newOwedSeat(t)
	_, thread := seat.askAndRead("plan")
	seat.run(runSend, "--me", "claude", "--to", "codex", "--thread", thread, "--kind", "question", "--body", "which branch?")
	if got := seat.stop(`{}`); got != "" {
		t.Fatalf("turn end with the question = %q, want none", got)
	}
	if got := seat.stop(`{}`); got != "" {
		t.Fatalf("next turn end = %q, want none while the question is open", got)
	}
}

// Unread mail belongs to the mail block. Once it has blocked, the request is
// still unread, so the owed reminder skips it.
func TestCoopStopOwedSkipsAnUnreadRequest(t *testing.T) {
	seat := newOwedSeat(t)
	seat.ask("plan")
	if got := seat.stop(`{}`); !strings.Contains(got, "pending AMQ message") {
		t.Fatalf("turn end = %q, want the mail block", got)
	}
	if got := seat.stop(`{"stop_hook_active":true}`); got != "" {
		t.Fatalf("turn end after the mail block = %q, want none", got)
	}
}

func TestCoopStopOwedListsThreeAndTheListingCommand(t *testing.T) {
	seat := newOwedSeat(t)
	var ids []string
	for _, subject := range []string{"a", "b", "c", "d"} {
		id, _ := seat.ask(subject)
		ids = append(ids, id)
	}
	seat.run(runDrain, "--me", "claude")
	reason := requireOwedBlock(t, seat.stop(`{}`), "you read 4 requests", ids[0], ids[1], ids[2], "and 1 more (amq thread open --owed-by claude)", "amq reply --id <id>. ")
	if strings.Contains(reason, ids[3]) {
		t.Fatalf("reason = %q, want only 3 requests named", reason)
	}
	if got := seat.stop(`{}`); got != "" {
		t.Fatalf("next turn end = %q, want all 4 marked as reminded", got)
	}
}

type owedFailOpenRow struct {
	name  string
	setup func(t *testing.T, seat *owedSeat) (input string, undo func())
}

// testOwedFailsOpen checks that each row lets the turn end with no reminder,
// and that a later turn end with nothing in the way reminds.
func testOwedFailsOpen(t *testing.T, rows []owedFailOpenRow) {
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			seat := newOwedSeat(t)
			id, _ := seat.askAndRead("plan")
			input, undo := tc.setup(t, seat)
			if got := seat.stop(input); got != "" {
				t.Fatalf("turn end = %q, want no reminder", got)
			}
			undo()
			requireOwedBlock(t, seat.stop(`{}`), id)
		})
	}
}

func owedStatePath(seat *owedSeat) string {
	return filepath.Join(seat.root, "agents", "claude", coopStopStateFile)
}

func TestCoopStopOwedFailsOpenOnState(t *testing.T) {
	statePath := owedStatePath
	testOwedFailsOpen(t, []owedFailOpenRow{
		{"no recorded turn end yet", func(t *testing.T, seat *owedSeat) (string, func()) {
			if err := os.Remove(statePath(seat)); err != nil {
				t.Fatal(err)
			}
			return `{}`, func() {}
		}},
		{"corrupt state", func(t *testing.T, seat *owedSeat) (string, func()) {
			if err := os.WriteFile(statePath(seat), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			return `{}`, func() {}
		}},
		{"state write fails", func(t *testing.T, seat *owedSeat) (string, func()) {
			dir := filepath.Dir(statePath(seat))
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			undo := func() { _ = os.Chmod(dir, 0o700) }
			t.Cleanup(undo)
			return `{}`, undo
		}},
	})
}

func TestCoopStopOwedFailsOpenOnSeat(t *testing.T) {
	statePath := owedStatePath
	testOwedFailsOpen(t, []owedFailOpenRow{
		{"attended seat", func(t *testing.T, seat *owedSeat) (string, func()) {
			setAttendedForTest(t, seat.root, "claude")
			return `{}`, func() { _ = os.Remove(filepath.Join(seat.root, "agents", "claude", wakeSettingsFileName)) }
		}},
		{"a subagent stops", func(t *testing.T, seat *owedSeat) (string, func()) {
			return `{"agent_id":"helper"}`, func() {}
		}},
		{"chain budget used up", func(t *testing.T, seat *owedSeat) (string, func()) {
			state, err := readCoopStopStateChecked(statePath(seat))
			if err != nil {
				t.Fatal(err)
			}
			state.ChainBlocks = coopStopBlockLimit
			if err := writeCoopHookState(statePath(seat), state); err != nil {
				t.Fatal(err)
			}
			return `{"stop_hook_active":true}`, func() {}
		}},
	})
}

func TestCoopStopOwedFailsOpenOnScan(t *testing.T) {
	testOwedFailsOpen(t, []owedFailOpenRow{
		{"scan fails", func(t *testing.T, seat *owedSeat) (string, func()) {
			scan := coopStopOwedScan
			coopStopOwedScan = func(string, string, string, time.Time) (thread.ScanResult, *thread.Reduction, error) {
				return thread.ScanResult{}, nil, errors.New("unreadable message tree")
			}
			undo := func() { coopStopOwedScan = scan }
			t.Cleanup(undo)
			return `{}`, undo
		}},
		{"scan past its limit", func(t *testing.T, seat *owedSeat) (string, func()) {
			scan, budget := coopStopOwedScan, coopStopOwedBudget
			coopStopOwedBudget = 20 * time.Millisecond
			// The slow scan goes on after the hook returns: wait for it
			// before the test removes the mailbox.
			finished := make(chan struct{})
			t.Cleanup(func() {
				select {
				case <-finished:
				case <-time.After(2 * time.Second):
				}
			})
			coopStopOwedScan = func(root, me, session string, now time.Time) (thread.ScanResult, *thread.Reduction, error) {
				defer close(finished)
				time.Sleep(200 * time.Millisecond)
				return scan(root, me, session, now)
			}
			undo := func() { coopStopOwedScan, coopStopOwedBudget = scan, budget }
			t.Cleanup(undo)
			return `{}`, undo
		}},
	})
}

// BenchmarkCoopStopOwedScan20000 times the owed reminder's scan and decision
// over 20,000 messages: 10,000 questions from codex that claude read, 9,000
// answers and 1,000 status lines from claude, each with its outbox copy. The
// messages are marshaled by the production writer and written straight into
// inbox/cur and outbox/sent: the delivery path syncs every file, which takes
// tens of minutes here. It reports the first scan, with no header cache, and
// the later ones. It is not part of the normal suite:
//
//	go test ./internal/cli -run '^$' -bench CoopStopOwedScan20000 -benchtime 5x
func BenchmarkCoopStopOwedScan20000(b *testing.B) {
	root := filepath.Join(b.TempDir(), ".agent-mail", "collab")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		b.Fatal(err)
	}
	now := time.Now().UTC()
	write := func(from, to, thread, kind string, at time.Time, refs []string) string {
		id, err := format.NewMessageID(at)
		if err != nil {
			b.Fatal(err)
		}
		data, err := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: from, To: []string{to}, Thread: thread, Subject: "work", Created: at.Format(time.RFC3339Nano), Kind: kind, Refs: refs}, Body: "work"}.Marshal()
		if err != nil {
			b.Fatal(err)
		}
		for _, dir := range []string{fsq.AgentInboxCur(root, to), fsq.AgentOutboxSent(root, from)} {
			if err := os.WriteFile(filepath.Join(dir, id+".md"), data, 0o600); err != nil {
				b.Fatal(err)
			}
		}
		return id
	}
	for i := range 10000 {
		at := now.Add(time.Duration(i-10000) * 30 * time.Second)
		thread := fmt.Sprintf("task/%d", i%1000)
		ask := write("codex", "claude", thread, format.KindQuestion, at, nil)
		kind := format.KindAnswer
		if i%10 == 0 {
			kind = format.KindStatus
		}
		write("claude", "codex", thread, kind, at.Add(time.Second), []string{ask})
	}
	// Only settled files enter the header cache.
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	scanAndDecide := func() int {
		scan, red, err := coopStopOwedScan(root, "claude", "collab", now)
		if err != nil {
			b.Fatal(err)
		}
		_, due := decideCoopStopOwed(red, scan.Entries, "claude", "collab", nil, now, nil)
		return len(due)
	}
	start := time.Now()
	if due := scanAndDecide(); due != 1000 {
		b.Fatalf("due = %d, want the 1,000 requests with only a status", due)
	}
	first := time.Since(start)
	for b.Loop() {
		scanAndDecide()
	}
	// After the loop: ResetTimer and b.Loop drop metrics reported earlier.
	b.ReportMetric(float64(first.Milliseconds()), "first-scan-ms")
}
