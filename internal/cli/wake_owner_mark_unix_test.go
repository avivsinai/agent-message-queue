//go:build darwin || linux

package cli

// Purpose: guards the wake's tab mark for a request that waits on the owner.
// The mail is written with the production commands (send, reply, thread
// settle). The wake config fakes only the terminal: its writes are recorded.

import (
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

type ownerMarkSeat struct {
	*owedSeat
	cfg    *wakeConfig
	dir    *wakeAgentDir
	marks  *wakeOwnerMarks
	writes []string
	fail   error
}

// newOwnerMarkSeat runs the wake for claude in a Ghostty terminal.
func newOwnerMarkSeat(t *testing.T) *ownerMarkSeat {
	t.Helper()
	seat := &ownerMarkSeat{owedSeat: newOwedSeat(t), marks: &wakeOwnerMarks{}}
	dir, err := openWakeAgentDir(seat.root, seat.me)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	seat.dir = dir
	seat.cfg = &wakeConfig{
		me: seat.me, root: seat.root, session: "collab", humanAddress: wakeSeatAddress(seat.me, "demo", "collab"),
		attentionIsTTY:        func() bool { return true },
		attentionIsForeground: func() bool { return false },
		attentionEnv:          func(k string) string { return map[string]string{"TERM_PROGRAM": "ghostty"}[k] },
		attentionWrite: func(data []byte) (int, error) {
			if seat.fail != nil {
				return 0, seat.fail
			}
			seat.writes = append(seat.writes, string(data))
			return len(data), nil
		},
	}
	return seat
}

// askOwner sends a question from claude to the owner on thread name.
func (s *ownerMarkSeat) askOwner(name string) string {
	s.t.Helper()
	sent := runSendJSONForTest(s.t, "--root", s.root, "--me", s.me, "--to", thread.HumanHandle, "--kind", format.KindQuestion, "--thread", name, "--body", "why?", "--json")
	return sent["id"].(string)
}

// look runs one look and returns what it wrote to the terminal. Its clock is
// one settle step ahead, so each folder version counts as settled.
func (s *ownerMarkSeat) look() ([]string, error) {
	before := len(s.writes)
	err := s.marks.look(s.cfg, s.dir, time.Now().Add(fsq.FileVersionSettle))
	return s.writes[before:], err
}

func (s *ownerMarkSeat) requireMark(count string) {
	s.t.Helper()
	writes, err := s.look()
	want := "\x1b]0;AMQ attention: claude@demo:collab\a\a\x1b]9;AMQ: claude@demo:collab - " + count + "\a"
	if err != nil || len(writes) != 1 || writes[0] != want {
		s.t.Fatalf("look = %q, %v; want one mark %q", writes, err, want)
	}
}

// requireLoggedOnce runs 3 looks that must not mark, and wants an error at
// the first look only.
func (s *ownerMarkSeat) requireLoggedOnce(when string) {
	s.t.Helper()
	for tick := range 3 {
		if writes, err := s.look(); (err == nil) != (tick > 0) || len(writes) != 0 {
			s.t.Fatalf("look %d %s = %q, %v; want no mark and an error at the first look only", tick+1, when, writes, err)
		}
	}
}

func (s *ownerMarkSeat) requireNoMark(when string) {
	s.t.Helper()
	if writes, err := s.look(); err != nil || len(writes) != 0 {
		s.t.Fatalf("look %s = %q, %v; want no write", when, writes, err)
	}
}

// chmod sets the mode of message id's file in the seat's mail, and sets it
// back at the end of the test.
func (s *ownerMarkSeat) chmod(id string, mode os.FileMode) {
	s.t.Helper()
	for _, dir := range historyMessageDirs(s.root, s.me) {
		path := filepath.Join(dir, id+".md")
		if err := os.Chmod(path, mode); err == nil {
			s.t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
			return
		}
	}
	s.t.Fatalf("no file for %s", id)
}

func (s *ownerMarkSeat) record() []string {
	var rec wakeOwnerMarkRecord
	readCoopHookRecord(filepath.Join(fsq.AgentBase(s.root, s.me), wakeOwnerMarkFile), &rec)
	return rec.IDs
}

// A new question marks once. Another seat's question to the owner, other
// mail, a wake restart and the owner's answer mark nothing: the id stays
// recorded while the question is in the seat's mail.
func TestWakeOwnerMarkMarksANewRequestOnce(t *testing.T) {
	seat := newOwnerMarkSeat(t)
	seat.run(runSend, "--me", "codex", "--to", "claude,"+thread.HumanHandle, "--thread", "task/both", "--kind", format.KindQuestion, "--body", "why?")
	q1 := seat.askOwner("task/q1")
	seat.requireMark("1 request waits on you.")
	seat.run(runSend, "--me", "codex", "--to", "claude", "--kind", format.KindStatus, "--notify", "passive", "--body", "fyi")
	seat.requireNoMark("after other mail")
	seat.marks = &wakeOwnerMarks{}
	seat.requireNoMark("after a restart")
	seat.run(runReply, "--me", thread.HumanHandle, "--id", q1, "--kind", format.KindAnswer, "--body", "yes")
	seat.requireNoMark("after the answer")
	if got := seat.record(); !slices.Equal(got, []string{q1}) {
		t.Fatalf("record = %v, want %s", got, q1)
	}
}

// A count of open requests stays at 1 here. The new id gets its own mark.
func TestWakeOwnerMarkReplacedRequestMarksAgain(t *testing.T) {
	seat := newOwnerMarkSeat(t)
	seat.askOwner("task/q1")
	seat.requireMark("1 request waits on you.")
	q2 := seat.askOwner("task/q2")
	seat.run(runThreadSettle, "--me", "claude", "--thread", "task/q1", "--superseded-by", q2, "--reason", "new numbers")
	seat.requireMark("1 request waits on you.")
}

// A mark that the terminal did not take records nothing and is logged once.
// The next tick marks with no new mail. After that good look, a new failure
// is logged again.
func TestWakeOwnerMarkEmitErrorRecordsNothing(t *testing.T) {
	seat := newOwnerMarkSeat(t)
	seat.askOwner("task/q1")
	seat.fail = errors.New("terminal gone")
	seat.requireLoggedOnce("with a failing terminal")
	if got := seat.record(); len(got) != 0 {
		t.Fatalf("record = %v, want none", got)
	}
	seat.fail = nil
	seat.requireMark("1 request waits on you.")
	seat.askOwner("task/q2")
	seat.fail = errors.New("terminal gone")
	seat.requireLoggedOnce("with a failing terminal after a good look")
}

// A read error keeps the old folder versions, so the next tick reads again
// with no new mail. After a good read, unchanged folders are not read: a file
// that turns unreadable then is not seen.
func TestWakeOwnerMarkReadErrorRetries(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores filesystem permission denials")
	}
	seat := newOwnerMarkSeat(t)
	other := runSendJSONForTest(t, "--root", seat.root, "--me", "codex", "--to", "claude", "--kind", format.KindStatus, "--notify", "passive", "--body", "fyi", "--json")
	q1 := seat.askOwner("task/q1")
	seat.chmod(q1, 0)
	if writes, err := seat.look(); err == nil || len(writes) != 0 {
		t.Fatalf("look with an unreadable file = %q, %v; want an error and no write", writes, err)
	}
	seat.chmod(q1, 0o600)
	seat.requireMark("1 request waits on you.")
	seat.chmod(other["id"].(string), 0)
	seat.requireNoMark("with no folder change")
	// A folder that cannot be listed fails the read: it is logged once, and
	// each tick reads again.
	sent := fsq.AgentOutboxSent(seat.root, seat.me)
	if err := os.Chmod(sent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sent, 0o700) })
	seat.requireLoggedOnce("with an outbox/sent that cannot be listed")
}

// A marked request whose file cannot be read for one look is not gone: its
// id stays in the record, so it does not mark again when the file reads.
func TestWakeOwnerMarkKeepsAnUnreadableRequest(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores filesystem permission denials")
	}
	seat := newOwnerMarkSeat(t)
	q1 := seat.askOwner("task/q1")
	seat.requireMark("1 request waits on you.")
	seat.chmod(q1, 0)
	// New mail changes a folder, so the next look reads the headers.
	seat.run(runSend, "--me", "codex", "--to", "claude", "--kind", format.KindStatus, "--notify", "passive", "--body", "fyi")
	if writes, err := seat.look(); err == nil || len(writes) != 0 {
		t.Fatalf("look with an unreadable question = %q, %v; want the skip logged and no mark", writes, err)
	}
	seat.chmod(q1, 0o600)
	seat.requireNoMark("when the question reads again")
	if got := seat.record(); !slices.Equal(got, []string{q1}) {
		t.Fatalf("record = %v, want %s", got, q1)
	}
}

// A mark whose record cannot be written is logged once. The same wake keeps
// the id and does not mark it again. A restart that cannot read the record
// marks nothing, returns the error once and tries again at each tick. Once the
// record reads, it marks the ids that were never recorded.
func TestWakeOwnerMarkNeedsItsRecord(t *testing.T) {
	seat := newOwnerMarkSeat(t)
	seat.requireNoMark("with no request")
	seat.askOwner("task/q1")
	// A folder in the record's place fails each write.
	record := filepath.Join(fsq.AgentBase(seat.root, seat.me), wakeOwnerMarkFile)
	if err := os.Mkdir(record, 0o700); err != nil {
		t.Fatal(err)
	}
	if writes, err := seat.look(); err == nil || len(writes) != 1 {
		t.Fatalf("look with an unwritable record = %q, %v; want one mark and an error", writes, err)
	}
	seat.run(runSend, "--me", "codex", "--to", "claude", "--kind", format.KindStatus, "--notify", "passive", "--body", "fyi")
	seat.requireNoMark("after other mail")
	seat.askOwner("task/q2")
	seat.requireMark("1 request waits on you.")
	seat.marks = &wakeOwnerMarks{}
	seat.requireLoggedOnce("after a restart with an unreadable record")
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	seat.requireMark("2 requests wait on you.")
	// A record over the size limit, as 1,700 open requests make, is refused
	// before the install, so the last good record stays for a restart.
	want := seat.record()
	big := coopIDSet(want)
	for i := range 1700 {
		big[fmt.Sprintf("2026-12-30T08-00-00.000Z_pid12345_%016x", i)] = true
	}
	if err := writeWakeOwnerMarks(seat.dir, big); err == nil || !slices.Equal(seat.record(), want) {
		t.Fatalf("record over the limit: %v, record has %d ids; want an error and the last good record %v", err, len(seat.record()), want)
	}
}

// A request that the owner answered before the first look never marks. A
// later open request marks alone.
func TestWakeOwnerMarkSkipsAnAnsweredRequest(t *testing.T) {
	seat := newOwnerMarkSeat(t)
	q1 := seat.askOwner("task/q1")
	seat.run(runReply, "--me", thread.HumanHandle, "--id", q1, "--kind", format.KindAnswer, "--body", "yes")
	seat.requireNoMark("after the answer")
	seat.askOwner("task/q2")
	seat.requireMark("1 request waits on you.")
}

// A message file that cannot be parsed is skipped, as amq owner list skips
// it. The open question still marks once, and the file is logged once over 3
// ticks, though each tick reads it again.
func TestWakeOwnerMarkSkipsABrokenFile(t *testing.T) {
	seat := newOwnerMarkSeat(t)
	sent := runSendJSONForTest(t, "--root", seat.root, "--me", "codex", "--to", "claude", "--kind", format.KindStatus, "--notify", "passive", "--body", "fyi", "--json")
	broken := filepath.Join(fsq.AgentInboxNew(seat.root, seat.me), sent["id"].(string)+".md")
	if err := os.WriteFile(broken, []byte("not a message\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	seat.askOwner("task/q1")
	var marks, logged []string
	for range 3 {
		writes, err := seat.look()
		marks = append(marks, writes...)
		if err != nil {
			logged = append(logged, err.Error())
		}
	}
	if len(marks) != 1 || len(logged) != 1 || !strings.Contains(logged[0], broken) {
		t.Fatalf("3 looks with a broken file = marks %q, errors %q; want 1 mark and 1 error that names %s", marks, logged, broken)
	}
}
