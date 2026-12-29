package cli

// Purpose: guards the Stop hook's owed reminder. A seat that read a request
// the reducer still calls pending is reminded once, at a turn end. The tests
// write mail with the production commands (send, drain, reply, handoff) and
// call the real Stop receiver. Each row that expects no reminder breaks when
// its check is removed.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	me   string
}

// newOwedSeat sets up claude, codex, gemini and the owner's handle in session
// collab. The Stop hook runs for claude.
func newOwedSeat(t *testing.T) *owedSeat {
	t.Helper()
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), ".agent-mail")
	seat := &owedSeat{t: t, base: base, root: filepath.Join(base, "collab"), me: "claude"}
	if err := runInit([]string{"--root", seat.root, "--agents", "claude,codex,gemini," + thread.HumanHandle}); err != nil {
		t.Fatal(err)
	}
	return seat
}

// stop runs the seat's Stop hook with input and returns its output.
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

// seatEnv sets the environment of the seat.
func (s *owedSeat) seatEnv() {
	s.t.Setenv(envMe, s.me)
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
	return s.askAs(format.KindQuestion, subject)
}

// askAs sends a request of kind from codex to claude.
func (s *owedSeat) askAs(kind, subject string) (id, thread string) {
	s.t.Helper()
	sent := runSendJSONForTest(s.t, "--root", s.root, "--me", "codex", "--to", "claude", "--kind", kind, "--subject", subject, "--body", "why?", "--json")
	return sent["id"].(string), sent["thread"].(string)
}

// runReminderCommand runs an amq reply command from a reminder, with its
// placeholders filled, in claude's seat.
func (s *owedSeat) runReminderCommand(command string) {
	s.t.Helper()
	args := strings.Fields(command)
	if len(args) < 3 || args[0] != "amq" || args[1] != "reply" {
		s.t.Fatalf("command = %q, want amq reply", command)
	}
	s.seatEnv()
	defer clearSendMailboxTestEnv(s.t)
	if _, err := captureStdout(s.t, func() error { return runReply(args[2:]) }); err != nil {
		s.t.Fatalf("%v: %v", args, err)
	}
}

// writeOwedFixture writes a message straight into the inbox/cur of to and
// the outbox/sent of from, with the production writer, and returns its id.
func writeOwedFixture(tb testing.TB, root, from, to, thread, kind string, at time.Time, refs []string) string {
	tb.Helper()
	id, err := format.NewMessageID(at)
	if err != nil {
		tb.Fatal(err)
	}
	data, err := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: from, To: []string{to}, Thread: thread, Subject: "work", Created: at.Format(time.RFC3339Nano), Kind: kind, Refs: refs}, Body: "work"}.Marshal()
	if err != nil {
		tb.Fatal(err)
	}
	for _, dir := range []string{fsq.AgentInboxCur(root, to), fsq.AgentOutboxSent(root, from)} {
		if err := os.WriteFile(filepath.Join(dir, id+".md"), data, 0o600); err != nil {
			tb.Fatal(err)
		}
	}
	return id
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
	// The terminal-safe filter drops the escape code from the subject.
	id, thread := seat.askAndRead("\x1b[2Jplan")
	requireOwedBlock(t, seat.stop(`{}`), "you read request "+id+" from codex@collab on thread "+thread+` ("[2Jplan", asked `,
		"ago), and it is still pending. Read its thread first. Close with: amq reply --id "+id+" --kind answer --body @<file>. "+
			"If you still work on it, end your turn again; no reply is needed. If you are blocked or will not do it, say so: amq reply --id "+id+` --kind status --notify passive --body "<one line>".`)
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
	seat.runReminderCommand(reason[start:end] + "blocked")
	if sent, err := os.ReadDir(fsq.AgentInboxNew(seat.root, "codex")); err != nil || len(sent) != 1 {
		t.Fatalf("codex inbox = %d messages, %v; want the status", len(sent), err)
	}
	if got := seat.stop(`{"stop_hook_active":true}`); got != "" {
		t.Fatalf("turn end after the status = %q, want none", got)
	}
}

// An answer closes the request, a status acknowledges it, and a question back
// that refers to it acknowledges it too: none of them is pending.
func TestCoopStopOwedSkipsARequestThatIsNotPending(t *testing.T) {
	for _, kind := range []string{format.KindAnswer, format.KindStatus, format.KindQuestion} {
		t.Run(kind, func(t *testing.T) {
			seat := newOwedSeat(t)
			id, _ := seat.askAndRead("plan")
			seat.run(runReply, "--me", "claude", "--id", id, "--kind", kind, "--notify", "passive", "--body", "ETA 2h")
			for range 2 {
				if got := seat.stop(`{}`); got != "" {
					t.Fatalf("turn end after a %s = %q, want none", kind, got)
				}
			}
		})
	}
}

// A builder that took a todo and handed the work to a reviewer has
// acknowledged it, while the reviewer still works.
func TestCoopStopOwedSkipsAHandedOffTodo(t *testing.T) {
	seat := newOwedSeat(t)
	id, _ := seat.askAs(format.KindTodo, "build it")
	seat.run(runDrain, "--me", "claude")
	if _, err := runHandoffAs(t, seat.root, "claude", id, "gemini"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := seat.stop(`{}`); got != "" {
			t.Fatalf("turn end after the handoff = %q, want none", got)
		}
	}
}

// Unread mail belongs to the mail block. Once it has blocked, the request is
// still unread, so the owed reminder skips it. A passive request gets no mail
// block, and the reminder skips it too while it is unread.
func TestCoopStopOwedSkipsAnUnreadRequest(t *testing.T) {
	seat := newOwedSeat(t)
	seat.ask("plan")
	if got := seat.stop(`{}`); !strings.Contains(got, "pending AMQ message") {
		t.Fatalf("turn end = %q, want the mail block", got)
	}
	if got := seat.stop(`{"stop_hook_active":true}`); got != "" {
		t.Fatalf("turn end after the mail block = %q, want none", got)
	}
	seat = newOwedSeat(t)
	seat.run(runSend, "--me", "codex", "--to", "claude", "--kind", format.KindQuestion, "--notify", "passive", "--body", "why?")
	if got := seat.stop(`{}`); got != "" {
		t.Fatalf("turn end with an unread passive request = %q, want none", got)
	}
}

// The hook never asks a process to answer for the owner.
func TestCoopStopOwedNeverRemindsTheOwnerHandle(t *testing.T) {
	seat := newOwedSeat(t)
	seat.me = thread.HumanHandle
	seat.run(runSend, "--me", "codex", "--to", thread.HumanHandle, "--kind", format.KindQuestion, "--body", "why?")
	seat.run(runDrain, "--me", thread.HumanHandle)
	for range 2 {
		if got := seat.stop(`{}`); got != "" {
			t.Fatalf("turn end of the owner's handle = %q, want none", got)
		}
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
	reason := requireOwedBlock(t, seat.stop(`{}`), "you read 4 requests that are still pending", ids[0], ids[1], ids[2], "and 1 more (amq thread open --owed-by claude --json gives the reply that closes each)", "amq reply --id <id> --kind status")
	if strings.Contains(reason, ids[3]) {
		t.Fatalf("reason = %q, want only 3 requests named", reason)
	}
	if got := seat.stop(`{}`); got != "" {
		t.Fatalf("next turn end = %q, want all 4 marked as reminded", got)
	}
}

// Each close command in the reminder runs as written, with its body in a
// file, and closes the request: the seat no longer owes it.
func TestCoopStopOwedCloseCommandRunsForEachKind(t *testing.T) {
	for _, kind := range []string{format.KindQuestion, format.KindReviewRequest, format.KindTodo} {
		t.Run(kind, func(t *testing.T) {
			seat := newOwedSeat(t)
			id, _ := seat.askAs(kind, "plan")
			seat.run(runDrain, "--me", "claude")
			reason := requireOwedBlock(t, seat.stop(`{}`), id)
			_, command, _ := strings.Cut(reason, "Close with: ")
			command, _, _ = strings.Cut(command, ". If you")
			body := filepath.Join(t.TempDir(), "body.md")
			if err := os.WriteFile(body, []byte("done"), 0o600); err != nil {
				t.Fatal(err)
			}
			seat.runReminderCommand(strings.ReplaceAll(command, "<file>", body))
			if owed, err := coopHookOwed(seat.root, "claude", "collab", time.Now()); err != nil || len(owed) != 0 {
				t.Fatalf("owed after %q = %v, %v; want none", command, owed, err)
			}
		})
	}
}

// An open request of the seat's own does not hide a request it owes, also
// on the thread that two seats share by default.
func TestCoopStopOwedRemindsDespiteAnOpenRequestOfItsOwn(t *testing.T) {
	seat := newOwedSeat(t)
	seat.run(runSend, "--me", "claude", "--to", "codex", "--kind", format.KindReviewRequest, "--body", "review my branch")
	id, _ := seat.askAndRead("plan")
	requireOwedBlock(t, seat.stop(`{}`), id)
}

// The Stop hook reads the header cache but never writes it: a hook cut off
// by its time limit would leave a part of that file behind. The session
// start writes it, which shows where it goes.
func TestCoopStopOwedScanWritesNoHeaderCache(t *testing.T) {
	seat := newOwedSeat(t)
	id, _ := seat.askAndRead("plan")
	// Only settled files enter the header cache.
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	requireOwedBlock(t, seat.stop(`{}`), id)
	cache := filepath.Join(seat.root, "extensions", "thread-turn-cache")
	files := func() (n int) {
		_ = filepath.WalkDir(cache, func(_ string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				n++
			}
			return nil
		})
		return n
	}
	if n := files(); n != 0 {
		t.Fatalf("the Stop hook wrote %d header cache files, want none", n)
	}
	if _, err := coopHookOwed(seat.root, "claude", "collab", time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := files(); n == 0 {
		t.Fatal("the session start wrote no header cache file")
	}
}

// An owed block counts in the budget of 5 blocks per chain: the 6th stop in
// a chain goes through, and the next chain reminds of its request.
func TestCoopStopOwedBlocksCountInTheChainBudget(t *testing.T) {
	seat := newOwedSeat(t)
	input := `{}`
	for i := range coopStopBlockLimit {
		id, _ := seat.askAndRead(fmt.Sprint(i))
		requireOwedBlock(t, seat.stop(input), id)
		input = `{"stop_hook_active":true}`
	}
	id, _ := seat.askAndRead("last")
	if got := seat.stop(input); got != "" {
		t.Fatalf("stop %d of the chain = %q, want it to go through", coopStopBlockLimit+1, got)
	}
	requireOwedBlock(t, seat.stop(`{}`), id)
}

// The record keeps only reminded requests that are still open.
func TestCoopStopOwedPrunesAnsweredReminders(t *testing.T) {
	seat := newOwedSeat(t)
	id, _ := seat.askAndRead("plan")
	requireOwedBlock(t, seat.stop(`{}`), id)
	var rec coopStopOwedState
	if _, ok := readCoopHookRecord(owedStatePath(seat), &rec); !ok || !slices.Equal(rec.RemindedIDs, []string{id}) {
		t.Fatalf("record after the reminder = %+v, %v; want %s", rec, ok, id)
	}
	seat.run(runReply, "--me", "claude", "--id", id, "--kind", format.KindAnswer, "--body", "done")
	if got := seat.stop(`{"stop_hook_active":true}`); got != "" {
		t.Fatalf("turn end after the answer = %q, want none", got)
	}
	rec = coopStopOwedState{}
	if _, ok := readCoopHookRecord(owedStatePath(seat), &rec); !ok || len(rec.RemindedIDs) != 0 {
		t.Fatalf("record after the answer = %+v, %v; want no reminded ids", rec, ok)
	}
}

// Allowed turn ends do not rewrite the mail guard's file, whose time the wake
// reads as when the guard announced its blocked ids. While announced mail is
// pending, the reminder waits, because its block would rewrite that file.
func TestCoopStopOwedLeavesTheMailGuardFileTimeAlone(t *testing.T) {
	seat := newOwedSeat(t)
	owed, _ := seat.askAndRead("plan")
	unread, _ := seat.ask("later")
	if got := seat.stop(`{}`); !strings.Contains(got, "pending AMQ message") {
		t.Fatalf("turn end = %q, want the mail block", got)
	}
	// A new chain resets the block count once.
	if got := seat.stop(`{}`); got != "" {
		t.Fatalf("turn end after the mail block = %q, want none", got)
	}
	path := guardStatePath(seat)
	announced := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(path, announced, announced); err != nil {
		t.Fatal(err)
	}
	scans := countOwedScans(t)
	for range 3 {
		if got := seat.stop(`{}`); got != "" {
			t.Fatalf("turn end = %q, want none while announced mail is pending", got)
		}
	}
	if *scans != 0 {
		t.Fatalf("owed scans = %d, want the check to come before the scan", *scans)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(announced) {
		t.Fatalf("guard file time = %v, want %v", info.ModTime(), announced)
	}
	if state := readCoopStopState(path); !slices.Equal(state.BlockedIDs, []string{unread}) {
		t.Fatalf("blocked ids = %v, want %s", state.BlockedIDs, unread)
	}
	seat.run(runDrain, "--me", "claude")
	requireOwedBlock(t, seat.stop(`{}`), owed)
}

type owedFailOpenRow struct {
	name string
	// scans is whether the owed scan runs before the reminder gives up.
	scans bool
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
			scans := countOwedScans(t)
			if got := seat.stop(input); got != "" {
				t.Fatalf("turn end = %q, want no reminder", got)
			}
			if !tc.scans && *scans != 0 {
				t.Fatalf("owed scans = %d, want the check to come before the scan", *scans)
			}
			undo()
			requireOwedBlock(t, seat.stop(`{}`), id)
		})
	}
}

// countOwedScans counts the owed scans from now on.
func countOwedScans(t *testing.T) *int {
	n, scan := new(int), coopStopOwedScan
	coopStopOwedScan = func(root, me, session string, now time.Time) (*thread.Reduction, error) {
		*n++
		return scan(root, me, session, now)
	}
	t.Cleanup(func() { coopStopOwedScan = scan })
	return n
}

func owedStatePath(seat *owedSeat) string {
	return filepath.Join(seat.root, "agents", "claude", coopStopOwedFile)
}

func guardStatePath(seat *owedSeat) string {
	return filepath.Join(seat.root, "agents", "claude", coopStopStateFile)
}

func TestCoopStopOwedFailsOpenOnState(t *testing.T) {
	testOwedFailsOpen(t, []owedFailOpenRow{
		{"state write fails", true, func(t *testing.T, seat *owedSeat) (string, func()) {
			if os.Geteuid() == 0 {
				t.Skip("root ignores filesystem permission denials")
			}
			dir := filepath.Dir(owedStatePath(seat))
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
	testOwedFailsOpen(t, []owedFailOpenRow{
		{"attended seat", false, func(t *testing.T, seat *owedSeat) (string, func()) {
			setAttendedForTest(t, seat.root, "claude")
			return `{}`, func() { _ = os.Remove(filepath.Join(seat.root, "agents", "claude", wakeSettingsFileName)) }
		}},
		{"a subagent stops", false, func(t *testing.T, seat *owedSeat) (string, func()) {
			return `{"agent_id":"helper"}`, func() {}
		}},
		{"chain budget used up", false, func(t *testing.T, seat *owedSeat) (string, func()) {
			state, err := readCoopStopStateChecked(guardStatePath(seat))
			if err != nil {
				t.Fatal(err)
			}
			state.ChainBlocks = coopStopBlockLimit
			if err := writeCoopHookState(guardStatePath(seat), state); err != nil {
				t.Fatal(err)
			}
			return `{"stop_hook_active":true}`, func() {}
		}},
	})
}

func TestCoopStopOwedFailsOpenOnScan(t *testing.T) {
	testOwedFailsOpen(t, []owedFailOpenRow{
		{"scan fails", true, func(t *testing.T, seat *owedSeat) (string, func()) {
			scan := coopStopOwedScan
			coopStopOwedScan = func(string, string, string, time.Time) (*thread.Reduction, error) {
				return nil, errors.New("unreadable message tree")
			}
			undo := func() { coopStopOwedScan = scan }
			t.Cleanup(undo)
			return `{}`, undo
		}},
		{"scan past its limit", true, func(t *testing.T, seat *owedSeat) (string, func()) {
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
			coopStopOwedScan = func(root, me, session string, now time.Time) (*thread.Reduction, error) {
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
// over 20,000 messages: 10,000 questions from codex that claude read, and
// 9,000 answers from claude, each with its outbox copy, so 1,000 requests are
// still pending. The messages are marshaled by the production writer and
// written straight into inbox/cur and outbox/sent: the delivery path syncs
// every file, which takes tens of minutes here. It reports the first scan,
// with no header cache, and then the scans after the session start built
// the cache. It is not part of the normal suite:
//
//	go test ./internal/cli -run '^$' -bench CoopStopOwedScan20000 -benchtime 5x
func BenchmarkCoopStopOwedScan20000(b *testing.B) {
	root := filepath.Join(b.TempDir(), ".agent-mail", "collab")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		b.Fatal(err)
	}
	now := time.Now().UTC()
	for i := range 10000 {
		at := now.Add(time.Duration(i-10000) * 30 * time.Second)
		thread := fmt.Sprintf("task/%d", i%1000)
		ask := writeOwedFixture(b, root, "codex", "claude", thread, format.KindQuestion, at, nil)
		if i%10 != 0 {
			writeOwedFixture(b, root, "claude", "codex", thread, format.KindAnswer, at.Add(time.Second), []string{ask})
		}
	}
	// Only settled files enter the header cache.
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	scanAndDecide := func() int {
		red, err := coopStopOwedScan(root, "claude", "collab", now)
		if err != nil {
			b.Fatal(err)
		}
		_, due := decideCoopStopOwed(red, "claude", "collab", nil)
		return len(due)
	}
	start := time.Now()
	if due := scanAndDecide(); due != 1000 {
		b.Fatalf("due = %d, want the 1,000 pending requests", due)
	}
	first := time.Since(start)
	if _, err := coopHookOwed(root, "claude", "collab", now); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		scanAndDecide()
	}
	// After the loop: ResetTimer and b.Loop drop metrics reported earlier.
	b.ReportMetric(float64(first.Milliseconds()), "first-scan-ms")
}
