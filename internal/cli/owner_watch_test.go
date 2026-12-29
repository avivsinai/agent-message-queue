package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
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

func TestOwnerWatchPrintsAClosedRequest(t *testing.T) {
	payments := ownerListSession(t)
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	first := next()
	if first.Event != "snapshot" || len(first.Requests) != 1 || first.Requests[0].ID != id {
		t.Fatalf("first line = %+v", first)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runReply([]string{"--root", payments, "--me", "user", "--id", id, "--kind", "answer", "--body", "Keep it."})
	}); err != nil {
		t.Fatal(err)
	}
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

func TestOwnerWatchMarksARequestThatBecomesOlder(t *testing.T) {
	payments := ownerListSession(t)
	id := sendOwnerWatchQuestion(t, payments, "Keep the old retry table?")
	next := startOwnerWatch(t, filepath.Dir(payments), 2*time.Second, 500*time.Millisecond, time.Hour)
	if first := next(); first.Event != "snapshot" || len(first.Requests) != 1 || first.Requests[0].Older {
		t.Fatalf("first line = %+v", first)
	}
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		line := next()
		if line.Event == "heartbeat" {
			continue
		}
		if line.Event != "changed" || line.Request == nil || line.Request.ID != id || !line.Request.Older || line.Open != 1 {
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
	for range 2 {
		line := next()
		if line.Event != "opened" || line.Request == nil || !want[line.Request.ID] {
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
	if _, _, err := captureEnvOutput(t, func() error {
		return runReply([]string{"--root", payments, "--me", "user", "--id", id, "--kind", "answer", "--body", "Keep it."})
	}); err != nil {
		t.Fatal(err)
	}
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
	answer, err := format.NewMessageID(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	data, err := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: answer, From: "user", To: []string{"builder"}, Thread: "p2p/builder__user",
		Created: time.Now().UTC().Format(time.RFC3339Nano), Refs: []string{id}, Kind: format.KindAnswer, Priority: format.PriorityNormal,
	}, Body: "Keep it.\n"}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fsq.DeliverToInbox(openDeliveryRootForCLITest(t, payments), "builder", answer+".md", data); err != nil {
		t.Fatal(err)
	}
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
