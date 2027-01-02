//go:build darwin || linux

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// ownerWatchTestLine reads any line of amq owner watch: the snapshot adds
// the requests and the coverage of amq owner list --json.
type ownerWatchTestLine struct {
	ownerWatchLine
	Requests []ownerRequestRow `json:"requests"`
	Coverage ownerCoverage     `json:"coverage"`
}

// startOwnerWatch runs the watch on base with a 100 ms interval until the
// test ends, and returns a function that reads its next line.
func startOwnerWatch(t *testing.T, base string, maxAge, recheck, heartbeat time.Duration) func() ownerWatchTestLine {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- ownerWatch(ctx, w, base, maxAge, 100*time.Millisecond, recheck, heartbeat)
		_ = w.Close()
	}()
	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(r)
		scanner.Buffer(nil, 1<<20)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	t.Cleanup(func() {
		cancel()
		for range lines {
		}
		if err := <-done; err != nil {
			t.Errorf("owner watch: %v", err)
		}
	})
	return func() ownerWatchTestLine {
		t.Helper()
		select {
		case raw, ok := <-lines:
			if !ok {
				// The cleanup reads and reports the error.
				t.Fatal("owner watch ended")
			}
			var line ownerWatchTestLine
			if err := json.Unmarshal([]byte(raw), &line); err != nil {
				t.Fatalf("line %q: %v", raw, err)
			}
			return line
		case <-time.After(4 * time.Second):
			t.Fatal("no line from owner watch within 4 s")
			return ownerWatchTestLine{}
		}
	}
}

func sendOwnerWatchQuestion(t *testing.T, root, subject string) string {
	t.Helper()
	sent := runSendJSONForTest(t, "--root", root, "--me", "builder", "--to", "user", "--kind", "question", "--subject", subject, "--body", "Pick one.", "--json")
	return sent["id"].(string)
}

func answerOwnerWatchQuestion(t *testing.T, root, id string) {
	t.Helper()
	if _, _, err := captureEnvOutput(t, func() error {
		return runReply([]string{"--root", root, "--me", "user", "--id", id, "--kind", "answer", "--body", "Keep it."})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerWatchPrintsAnOpenedRequest(t *testing.T) {
	payments := ownerListSession(t)
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Open != 0 || !first.Coverage.Complete {
		t.Fatalf("first line = %+v", first)
	}
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	if line := next(); line.Event != "opened" || line.Request == nil || line.Request.ID != id || line.Request.Subject != "Keep the old retry table?" || line.Open != 1 || !line.Complete {
		t.Fatalf("line = %+v", line)
	}
}

func TestOwnerWatchPrintsAFollowedResultFromTheWriterOutbox(t *testing.T) {
	payments := ownerListSession(t)
	created := runOwnerFollowJSON(t, "follow", "--root", payments, "--me", "builder", "--subject", "Ship the fix", "--json")
	followID := created["id"].(string)
	rows := runOwnerFollowListJSON(t, payments, "builder")
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Open != 0 || first.Followed != 0 || len(first.Follows) != 0 {
		t.Fatalf("first line = %+v", first)
	}
	result := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--thread", rows[0].Record.Thread, "--kind", "status", "--notify", "passive", "--labels", "done", "--refs", followID, "--subject", "Fix shipped", "--body", "done", "--json")
	if line := next(); line.Event != "followed" || line.Followed != 1 || len(line.Follows) != 1 || line.Follows[0].Result == nil || line.Follows[0].Result.ID != result["id"] {
		t.Fatalf("line = %+v", line)
	}
}

func TestOwnerWatchKeepsAnOmittedFollowOnlyWhenItsEvidenceWasSkipped(t *testing.T) {
	follows := []thread.Follow{{Record: thread.Entry{ID: "follow-1"}}}
	for _, test := range []struct {
		name    string
		skipped []thread.Skipped
		want    int
	}{
		{name: "read scan drops an omitted row", want: 0},
		{name: "unrelated bad file drops an omitted row", skipped: []thread.Skipped{{Path: "/root/agents/user/inbox/cur/other.md"}}, want: 0},
		{name: "skipped follow file retains its row", skipped: []thread.Skipped{{Path: "/root/agents/user/inbox/cur/follow-1.md"}}, want: 1},
		{name: "unread folder retains its row", skipped: []thread.Skipped{{Path: "/root/agents/user/inbox/cur"}}, want: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			lines, _, next := ownerWatchDiff(nil, follows, ownerRequestsResult{
				Follows:  []thread.Follow{},
				Coverage: ownerCoverage{Complete: len(test.skipped) == 0, Skipped: test.skipped},
			})
			if len(lines) > 1 || len(next) != test.want {
				t.Fatalf("lines %v, retained %v; want %d rows", lines, next, test.want)
			}
		})
	}
}

// Review of #3420: a durable ambiguous request reply must not suppress an
// unrelated proved follow result, and list and watch must expose the same row.
func TestOwnerWatchListsAndEmitsResultWhileCoverageIsIncomplete(t *testing.T) {
	payments := ownerListSession(t)
	ensureSendSessionAgent(t, payments, "reviewer")
	now := time.Now().UTC()
	parent := writeOwnerListQuestion(t, payments, "Parent todo", now, func(h *format.Header) {
		h.To, h.Thread, h.Kind = []string{"reviewer"}, "p2p/builder__reviewer", format.KindTodo
	})
	writeOwnerListQuestion(t, payments, "Forwarded todo", now.Add(-time.Minute), func(h *format.Header) {
		h.Kind, h.Thread, h.Refs = format.KindTodo, "p2p/builder__reviewer", []string{parent}
	})
	created := runOwnerFollowJSON(t, "follow", "--root", payments, "--me", "builder", "--subject", "Ship the fix", "--json")
	followID := created["id"].(string)
	rows := runOwnerFollowListJSON(t, payments, "builder")
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Coverage.Complete || len(first.Coverage.Ambiguous) == 0 {
		t.Fatalf("first line = %+v", first)
	}
	result := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--thread", rows[0].Record.Thread, "--kind", "status", "--notify", "passive", "--labels", "done", "--refs", followID, "--subject", "Fix shipped", "--body", "done", "--json")
	if line := next(); line.Event != "followed" || line.Complete || line.Followed != 1 || len(line.Follows) != 1 || line.Follows[0].Result == nil || line.Follows[0].Result.ID != result["id"] {
		t.Fatalf("line = %+v", line)
	}
	listed, err := ownerRequests(filepath.Dir(payments), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if listed.Coverage.Complete || listed.Followed != 1 || len(listed.Follows) != 1 || listed.Follows[0].Result == nil || listed.Follows[0].Result.ID != result["id"] {
		t.Fatalf("list = %+v", listed)
	}
}

func TestOwnerWatchPrintsAClosedRequest(t *testing.T) {
	payments := ownerListSession(t)
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	first := next()
	if first.Event != "snapshot" || len(first.Requests) != 1 || first.Requests[0].ID != id {
		t.Fatalf("first line = %+v", first)
	}
	answerOwnerWatchQuestion(t, payments, id)
	if line := next(); line.Event != "closed" || line.ID != id || line.RootID != first.Requests[0].RootID || line.Open != 0 {
		t.Fatalf("line = %+v", line)
	}
}

// A new session changes the base folder. The list computed after it adds the
// session's folders to the watch, so a question sent there later is seen.
func TestOwnerWatchFindsANewSession(t *testing.T) {
	payments := ownerListSession(t)
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, 1500*time.Millisecond)
	if first := next(); first.Event != "snapshot" || first.Open != 0 {
		t.Fatalf("first line = %+v", first)
	}
	billing := filepath.Join(filepath.Dir(payments), "billing")
	ensureSendSessionAgent(t, billing, "builder")
	ensureSendSessionAgent(t, billing, "user")
	if line := next(); line.Event != "heartbeat" || line.Open != 0 {
		t.Fatalf("line = %+v, want the heartbeat", line)
	}
	id := sendOwnerWatchQuestion(t, billing, "Ship the invoice change?")
	if line := next(); line.Event != "opened" || line.Request == nil || line.Request.ID != id {
		t.Fatalf("line = %+v", line)
	}
}

// A request in a root that cannot be read again may still wait: it stays
// counted, the line says the coverage is incomplete, and it is not closed.
// Only the recheck reads the broken root: no owner folder changed.
func TestOwnerWatchKeepsARequestOfARootItCannotRead(t *testing.T) {
	payments := ownerListSession(t)
	sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Second, 300*time.Millisecond)
	if first := next(); first.Event != "snapshot" || first.Open != 1 {
		t.Fatalf("first line = %+v", first)
	}
	breakOwnerListSession(t, payments)
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		line := next()
		if line.Event != "heartbeat" {
			t.Fatalf("line = %+v, want only heartbeats", line)
		}
		if !line.Complete {
			if line.Open != 1 {
				t.Fatalf("line = %+v, want the request still counted", line)
			}
			return
		}
	}
	t.Fatal("no line with incomplete coverage within 4 s")
}

// A blocking request that becomes older is counted as older only, so the
// changed line takes it out of the blocking count.
func TestOwnerWatchMarksARequestThatBecomesOlder(t *testing.T) {
	payments := ownerListSession(t)
	decision := `{"decision":{"options":[{"label":"Keep"},{"label":"Drop"}],"blocking":true,"door":"one-way"}}`
	sent := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "question", "--subject", "Keep the old retry table?", "--body", "Pick one.", "--context", decision, "--json")
	id := sent["id"].(string)
	next := startOwnerWatch(t, filepath.Dir(payments), 2*time.Second, 500*time.Millisecond, time.Hour)
	if first := next(); first.Event != "snapshot" || len(first.Requests) != 1 || first.Requests[0].Older || first.Blocking != 1 {
		t.Fatalf("first line = %+v", first)
	}
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		line := next()
		if line.Event == "heartbeat" {
			continue
		}
		if line.Event != "changed" || line.Request == nil || line.Request.ID != id || !line.Request.Older || line.Open != 1 || line.Blocking != 0 {
			t.Fatalf("line = %+v", line)
		}
		return
	}
	t.Fatal("no changed line within 4 s")
}

func TestOwnerWatchPrintsTwoRequestsSentTogether(t *testing.T) {
	payments := ownerListSession(t)
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Open != 0 {
		t.Fatalf("first line = %+v", first)
	}
	want := map[string]bool{sendOwnerWatchQuestion(t, payments, "Keep the old retry table?"): true, sendOwnerWatchQuestion(t, payments, "Ship the invoice change?"): true}
	// Each line carries the counts after it, so the snapshot and the lines
	// add up to the open count after every line.
	for open := 1; open <= 2; open++ {
		line := next()
		if line.Event != "opened" || line.Request == nil || !want[line.Request.ID] || line.Open != open {
			t.Fatalf("line = %+v", line)
		}
		delete(want, line.Request.ID)
	}
}

// A message that cannot be judged keeps the coverage incomplete for good, so
// an incomplete coverage alone must not hold back a real close.
func TestOwnerWatchClosesARequestWhileCoverageIsIncomplete(t *testing.T) {
	payments := ownerListSession(t)
	ensureSendSessionAgent(t, payments, "reviewer")
	now := time.Now().UTC()
	parent := writeOwnerListQuestion(t, payments, "Parent todo", now, func(h *format.Header) {
		h.To, h.Thread, h.Kind = []string{"reviewer"}, "p2p/builder__reviewer", format.KindTodo
	})
	writeOwnerListQuestion(t, payments, "Forwarded todo", now.Add(-time.Minute), func(h *format.Header) {
		h.Kind, h.Thread, h.Refs = format.KindTodo, "p2p/builder__reviewer", []string{parent}
	})
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Open != 1 || first.Coverage.Complete || len(first.Coverage.Ambiguous) != 1 {
		t.Fatalf("first line = %+v", first)
	}
	answerOwnerWatchQuestion(t, payments, id)
	if line := next(); line.Event != "closed" || line.ID != id || line.Open != 0 || line.Complete {
		t.Fatalf("line = %+v", line)
	}
}

// An answer from the phone is written only to the requester's inbox, which
// the watch does not watch: the recheck closes the request.
func TestOwnerWatchRecheckClosesAPhoneAnswer(t *testing.T) {
	payments := ownerListSession(t)
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Second, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Open != 1 {
		t.Fatalf("first line = %+v", first)
	}
	phoneAnswerForTest(t, payments, "builder", id)
	if line := next(); line.Event != "closed" || line.ID != id || line.Open != 0 {
		t.Fatalf("line = %+v", line)
	}
}

// The watch writes a heartbeat line even when nothing changed, so it notices
// within one heartbeat that the program reading it has gone.
func TestOwnerWatchStopsWhenItsOutputCloses(t *testing.T) {
	payments := ownerListSession(t)
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- ownerWatch(context.Background(), w, filepath.Dir(payments), 0, 100*time.Millisecond, time.Hour, 300*time.Millisecond)
	}()
	if _, err := bufio.NewReader(r).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("owner watch returned no error after its output closed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("owner watch still runs 3 s after its output closed")
	}
}

// Reading a question moves its copy from new to cur: the request is the same,
// so the next line is the heartbeat, not a change.
func TestOwnerWatchIgnoresAQuestionTheOwnerRead(t *testing.T) {
	payments := ownerListSession(t)
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, 2*time.Second)
	if first := next(); first.Event != "snapshot" || first.Open != 1 {
		t.Fatalf("first line = %+v", first)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runRead([]string{"--root", payments, "--me", "user", "--id", id, "--json"})
	}); err != nil {
		t.Fatal(err)
	}
	if line := next(); line.Event != "heartbeat" || line.Open != 1 {
		t.Fatalf("line = %+v, want the heartbeat", line)
	}
}

// A request answered in a session that is read is closed, even while another
// session cannot be read.
func TestOwnerWatchClosesARequestWhileAnotherRootIsUnread(t *testing.T) {
	payments := ownerListSession(t)
	ops := filepath.Join(filepath.Dir(payments), "ops")
	ensureSendSessionAgent(t, ops, "builder")
	ensureSendSessionAgent(t, ops, "user")
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Open != 1 || !first.Coverage.Complete {
		t.Fatalf("first line = %+v", first)
	}
	breakOwnerListSession(t, ops)
	answerOwnerWatchQuestion(t, payments, id)
	if line := next(); line.Event != "closed" || line.ID != id || line.Open != 0 || line.Complete {
		t.Fatalf("line = %+v, want closed with incomplete coverage", line)
	}
}

// The base root's own mail cannot be read. A request in a session that was
// read and answered still closes: sessions live inside the base folder, but
// the base root does not hold their mail.
func TestOwnerWatchClosesARequestWhileTheBaseRootIsUnread(t *testing.T) {
	payments := ownerListSession(t)
	base := filepath.Dir(payments)
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	next := startOwnerWatch(t, base, 0, time.Hour, 800*time.Millisecond)
	if first := next(); first.Event != "snapshot" || first.Open != 1 {
		t.Fatalf("first line = %+v", first)
	}
	breakOwnerListSession(t, base)
	answerOwnerWatchQuestion(t, payments, id)
	for i := 0; i < 3; i++ {
		if line := next(); line.Event == "closed" && line.ID == id {
			return
		}
	}
	t.Fatal("no closed line for a request answered in a session that was read")
}

// A link in the base names the payments session another way, and the read
// reports the link as a root it could not read. A request answered in
// payments still closes.
func TestOwnerWatchClosesARequestWhileALinkNamesItsSession(t *testing.T) {
	// Review finding: a review probe found that matching a skipped root by
	// its directory took the link for the session, so no closed line came.
	payments := ownerListSession(t)
	base := filepath.Dir(payments)
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	if err := os.Symlink(payments, filepath.Join(base, "alias")); err != nil {
		t.Fatal(err)
	}
	next := startOwnerWatch(t, base, 0, time.Hour, 800*time.Millisecond)
	if first := next(); first.Event != "snapshot" || first.Open != 1 {
		t.Fatalf("first line = %+v", first)
	}
	answerOwnerWatchQuestion(t, payments, id)
	for i := 0; i < 3; i++ {
		if line := next(); line.Event == "closed" && line.ID == id {
			return
		}
	}
	t.Fatal("no closed line for a request answered while a link names its session")
}

// In a session with no owner mailbox yet, the watch watches its agents
// folder, so the first question to the owner there is seen.
func TestOwnerWatchSeesTheFirstQuestionOfASessionWithNoOwnerMailbox(t *testing.T) {
	payments := ownerListSession(t)
	ops := filepath.Join(filepath.Dir(payments), "ops")
	ensureSendSessionAgent(t, ops, "builder")
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Open != 0 {
		t.Fatalf("first line = %+v", first)
	}
	id := sendOwnerWatchQuestion(t, ops, "Ship the invoice change?")
	if line := next(); line.Event != "opened" || line.Request == nil || line.Request.ID != id || line.Open != 1 {
		t.Fatalf("line = %+v", line)
	}
}

// A folder that is removed is no longer watched. The watch opens anew, so a
// question in the owner's new mail folder made again is seen.
func TestOwnerWatchWatchesAFolderMadeAgain(t *testing.T) {
	payments := ownerListSession(t)
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, 1500*time.Millisecond)
	if first := next(); first.Event != "snapshot" || first.Open != 0 {
		t.Fatalf("first line = %+v", first)
	}
	inbox := fsq.AgentInboxNew(payments, "user")
	info, err := os.Stat(inbox)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(inbox); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(inbox, info.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
	if line := next(); line.Event != "heartbeat" || line.Open != 0 {
		t.Fatalf("line = %+v, want the heartbeat", line)
	}
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	if line := next(); line.Event != "opened" || line.Request == nil || line.Request.ID != id {
		t.Fatalf("line = %+v", line)
	}
}

// When the list cannot be computed, the watch keeps the last list, marks it
// incomplete and says so once. A later recheck reads the list again.
func TestOwnerWatchKeepsTheLastListWhenTheListFails(t *testing.T) {
	payments := ownerListSession(t)
	base := filepath.Dir(payments)
	sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	_, stderr, _ := captureEnvOutput(t, func() error {
		// The subtest stops the watch before the output is read.
		t.Run("watch", func(t *testing.T) {
			next := startOwnerWatch(t, base, 0, 500*time.Millisecond, 300*time.Millisecond)
			if first := next(); first.Event != "snapshot" || first.Open != 1 {
				t.Fatalf("first line = %+v", first)
			}
			if err := os.Rename(base, base+".away"); err != nil {
				t.Fatal(err)
			}
			incomplete := 0
			for deadline := time.Now().Add(3 * time.Second); incomplete < 4 && time.Now().Before(deadline); {
				if line := next(); line.Event != "heartbeat" || line.Open != 1 {
					t.Fatalf("line = %+v, want a heartbeat with the request kept", line)
				} else if !line.Complete {
					incomplete++
				}
			}
			if incomplete < 4 {
				t.Fatalf("%d heartbeats with incomplete coverage within 3 s, want 4", incomplete)
			}
			if err := os.Rename(base+".away", base); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
				if line := next(); line.Event != "heartbeat" || line.Open != 1 {
					t.Fatalf("line = %+v, want a heartbeat with the request kept", line)
				} else if line.Complete {
					return
				}
			}
			t.Fatal("the list was not read again within 3 s")
		})
		return nil
	})
	if got := strings.Count(stderr, "the last list is kept"); got != 1 {
		t.Fatalf("stderr says the list failed %d times, want once:\n%s", got, stderr)
	}
}

// The folder watch does not follow a link, so a base reached through a link
// is watched at the folder the link points to.
func TestOwnerWatchWatchesABaseReachedThroughALink(t *testing.T) {
	payments := ownerListSession(t)
	link := filepath.Join(t.TempDir(), "mail")
	if err := os.Symlink(filepath.Dir(payments), link); err != nil {
		t.Fatal(err)
	}
	next := startOwnerWatch(t, link, 0, time.Hour, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Open != 0 {
		t.Fatalf("first line = %+v", first)
	}
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	if line := next(); line.Event != "opened" || line.Request == nil || line.Request.ID != id {
		t.Fatalf("line = %+v", line)
	}
}

// A request whose earlier message cannot be read may still wait: it is kept
// and counted, and it is not closed, while its own files are intact.
func TestOwnerWatchKeepsARequestWhoseEarlierMessageCannotBeRead(t *testing.T) {
	payments := ownerListSession(t)
	status := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "status", "--notify", "passive", "--subject", "Retry table", "--body", "Done.", "--json")["id"].(string)
	question := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "question", "--subject", "Keep the old retry table?", "--body", "Pick one.", "--refs", status, "--json")["id"].(string)
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Second, 300*time.Millisecond)
	if first := next(); first.Event != "snapshot" || first.Open != 1 || first.Requests[0].ID != question {
		t.Fatalf("first line = %+v", first)
	}
	created := regexp.MustCompile(`("created":\s*")[^"]*"`)
	for _, path := range []string{filepath.Join(fsq.AgentInboxNew(payments, "user"), status+".md"), filepath.Join(fsq.AgentOutboxSent(payments, "builder"), status+".md")} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, created.ReplaceAll(data, []byte(`${1}not a time"`)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		line := next()
		if line.Event != "heartbeat" || line.Open != 1 {
			t.Fatalf("line = %+v, want heartbeats with the request kept", line)
		}
		if !line.Complete {
			return
		}
	}
	t.Fatal("no line with incomplete coverage within 4 s")
}

// An owner mailbox with only some of its folders, as a permission question
// leaves it, is watched at each folder that exists, or at its nearest parent.
func TestOwnerWatchWatchesAnOwnerMailboxWithoutItsSentFolder(t *testing.T) {
	payments := ownerListSession(t)
	if err := os.RemoveAll(fsq.AgentOutboxSent(payments, "user")); err != nil {
		t.Fatal(err)
	}
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Open != 0 {
		t.Fatalf("first line = %+v", first)
	}
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	if line := next(); line.Event != "opened" || line.Request == nil || line.Request.ID != id {
		t.Fatalf("line = %+v", line)
	}
}

// Steady mail does not hold back the list: the wait runs from the first
// change, so a line comes while questions keep arriving.
func TestOwnerWatchPrintsWhileMailKeepsArriving(t *testing.T) {
	payments := ownerListSession(t)
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Open != 0 {
		t.Fatalf("first line = %+v", first)
	}
	delivery := openDeliveryRootForCLITest(t, payments)
	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- func() error {
			for n := 0; ; n++ {
				select {
				case <-stop:
					return nil
				case <-time.After(100 * time.Millisecond):
				}
				id, err := format.NewMessageID(time.Now())
				if err != nil {
					return err
				}
				data, err := format.Message{Header: format.Header{
					ID: id, From: "builder", To: []string{"user"}, Thread: "p2p/builder__user",
					Subject: fmt.Sprintf("Question %d", n), Kind: format.KindQuestion, Priority: format.PriorityNormal,
				}, Body: "Pick one.\n"}.Marshal()
				if err != nil {
					return err
				}
				if _, err := fsq.DeliverToInbox(delivery, "user", id+".md", data); err != nil {
					return err
				}
			}
		}()
	}()
	defer func() {
		close(stop)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	if line := next(); line.Event != "opened" || line.Request == nil {
		t.Fatalf("line = %+v", line)
	}
}

// A base folder that is not a session yet is watched, so the session it
// becomes when its agents folder comes later is seen.
func TestOwnerWatchSeesASessionWhoseAgentsFolderComesLater(t *testing.T) {
	payments := ownerListSession(t)
	base := filepath.Dir(payments)
	next := startOwnerWatch(t, base, 0, time.Hour, time.Second)
	if first := next(); first.Event != "snapshot" || first.Open != 0 {
		t.Fatalf("first line = %+v", first)
	}
	ops := filepath.Join(base, "ops")
	if err := os.Mkdir(ops, 0o700); err != nil {
		t.Fatal(err)
	}
	if line := next(); line.Event != "heartbeat" || line.Open != 0 {
		t.Fatalf("line = %+v, want the heartbeat", line)
	}
	ensureSendSessionAgent(t, ops, "builder")
	id := sendOwnerWatchQuestion(t, ops, "Ship the invoice change?")
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		line := next()
		if line.Event == "heartbeat" {
			continue
		}
		if line.Event != "opened" || line.Request == nil || line.Request.ID != id {
			t.Fatalf("line = %+v", line)
		}
		return
	}
	t.Fatal("no opened line within 2 s")
}

// The base's own folders, such as threads and meta, change often and hold no
// request, so a write there starts no computation. A phone answer, which no
// watched folder sees, shows whether one ran.
func TestOwnerWatchIgnoresTheBaseOwnFolders(t *testing.T) {
	payments := ownerListSession(t)
	base := filepath.Dir(payments)
	for _, name := range []string{"threads", "meta"} {
		if err := os.MkdirAll(filepath.Join(base, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	next := startOwnerWatch(t, base, 0, time.Hour, 1500*time.Millisecond)
	if first := next(); first.Event != "snapshot" || first.Open != 1 {
		t.Fatalf("first line = %+v", first)
	}
	phoneAnswerForTest(t, payments, "builder", id)
	for _, name := range []string{"threads", "meta"} {
		if err := os.WriteFile(filepath.Join(base, name, "note.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if line := next(); line.Event != "heartbeat" || line.Open != 1 {
		t.Fatalf("line = %+v, want the heartbeat with the request still open", line)
	}
}

// A request whose earlier message is missing is decided by the list, so the
// owner's answer closes it.
func TestOwnerWatchClosesARequestWhoseEarlierMessageIsMissing(t *testing.T) {
	payments := ownerListSession(t)
	status := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "status", "--notify", "passive", "--subject", "Retry table", "--body", "Done.", "--json")["id"].(string)
	question := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "question", "--subject", "Keep the old retry table?", "--body", "Pick one.", "--refs", status, "--json")["id"].(string)
	for _, path := range []string{filepath.Join(fsq.AgentInboxNew(payments, "user"), status+".md"), filepath.Join(fsq.AgentOutboxSent(payments, "builder"), status+".md")} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Open != 1 {
		t.Fatalf("first line = %+v", first)
	}
	answerOwnerWatchQuestion(t, payments, question)
	if line := next(); line.Event != "closed" || line.ID != question || line.Open != 0 {
		t.Fatalf("line = %+v", line)
	}
}

// A base folder that cannot be read is not watched, so it does not stop the
// watch of the other folders.
func TestOwnerWatchWatchesPastABaseFolderItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder with mode 000")
	}
	payments := ownerListSession(t)
	junk := filepath.Join(filepath.Dir(payments), "junk")
	if err := os.Mkdir(junk, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(junk, 0o700) })
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Open != 0 {
		t.Fatalf("first line = %+v", first)
	}
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	if line := next(); line.Event != "opened" || line.Request == nil || line.Request.ID != id {
		t.Fatalf("line = %+v", line)
	}
}
