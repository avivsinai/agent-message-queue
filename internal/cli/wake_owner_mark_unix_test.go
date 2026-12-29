//go:build darwin || linux

package cli

// Purpose: guards the wake's tab mark for a request that waits on the owner.
// The mail is written with the production commands (send, reply, thread
// settle). The wake config fakes only the terminal: its writes are recorded.

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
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

func (s *ownerMarkSeat) requireNoMark(when string) {
	s.t.Helper()
	if writes, err := s.look(); err != nil || len(writes) != 0 {
		s.t.Fatalf("look %s = %q, %v; want no write", when, writes, err)
	}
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

// A mark that the terminal did not take records nothing, and the next tick
// marks with no new mail.
func TestWakeOwnerMarkEmitErrorRecordsNothing(t *testing.T) {
	seat := newOwnerMarkSeat(t)
	seat.askOwner("task/q1")
	seat.fail = errors.New("terminal gone")
	if writes, err := seat.look(); err == nil || len(writes) != 0 || len(seat.record()) != 0 {
		t.Fatalf("look = %q, %v, record %v; want an error and no record", writes, err, seat.record())
	}
	seat.fail = nil
	seat.requireMark("1 request waits on you.")
}

// A read error keeps the old folder versions, so the next tick reads again
// with no new mail. After a good read, unchanged folders are not read.
func TestWakeOwnerMarkReadErrorRetries(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores filesystem permission denials")
	}
	seat := newOwnerMarkSeat(t)
	q1 := seat.askOwner("task/q1")
	file := filepath.Join(fsq.AgentOutboxSent(seat.root, seat.me), q1+".md")
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(file, 0o600) })
	if writes, err := seat.look(); err == nil || len(writes) != 0 {
		t.Fatalf("look with an unreadable file = %q, %v; want an error and no write", writes, err)
	}
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	seat.requireMark("1 request waits on you.")
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	seat.requireNoMark("with no folder change")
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
	for tick := range 3 {
		if writes, err := seat.look(); (err == nil) != (tick > 0) || len(writes) != 0 {
			t.Fatalf("restart with an unreadable record, look %d = %q, %v; want no mark and an error at the first look only", tick+1, writes, err)
		}
	}
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	seat.requireMark("2 requests wait on you.")
}
