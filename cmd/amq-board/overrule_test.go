package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func runPrintedCommand(t *testing.T, command, dir, poisonRoot, stdin string, home ...string) ([]byte, error) {
	t.Helper()
	exe := buildAnswerCLI(t)
	// The shared binary is already named amq; put its directory on PATH rather
	// than writing a wrapper script, which races concurrent fork/exec (ETXTBSY).
	binDir := filepath.Dir(exe)
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	userHome := os.Getenv("HOME")
	if len(home) > 0 {
		userHome = home[0]
	}
	cmd.Env = []string{
		"HOME=" + userHome, "USERPROFILE=" + userHome,
		"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"AMQ_NO_UPDATE_CHECK=1", "AMQ_GLOBAL_ROOT=" + poisonRoot, "AM_ROOT=" + poisonRoot, "AM_BASE_ROOT=" + poisonRoot,
		"AM_SESSION=wrong", "AM_ROOT_ID=wrong", "AM_BASE_ROOT_ID=wrong",
	}
	return cmd.CombinedOutput()
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

// The decided list's overrule button rides the one routed answer builder.
// This test reads the command the published model prints for a record that
// arrived in a session, runs it under a real shell, and checks the reply the
// decider receives: from the owner, in the record's thread, referencing the
// record, asking for the option that was not taken.
func TestOverruleCommandDeliversToTheDecider(t *testing.T) {
	testenv.ClearSessionRouting()
	exe := buildAnswerCLI(t)
	f := newDecisionRecordFixture(t, exe)
	rec := f.model.Inbox.Decided
	if len(rec) != 1 || len(rec[0].Overrule) != 1 {
		t.Fatalf("decided = %+v, want one record with one overrule command", rec)
	}
	cmd := rec[0].Overrule[0].Command
	for _, want := range []string{"--me user", "--id " + f.opener, "--kind todo", "Overrule: choose Today", "amq env --session owner"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("overrule = %q, want it to carry %q", cmd, want)
		}
	}
	subdir := filepath.Join(f.projectDir, "nested", "copy-location")
	if err := os.MkdirAll(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	poison := filepath.Join(f.model.Dir, ".agent-mail", "source")
	out, err := runPrintedCommand(t, cmd, subdir, poison, "", f.home)
	if err != nil {
		t.Fatalf("run overrule command: %v\n%s", err, out)
	}
	raw := f.run("thread", "--root", filepath.Join(f.model.Dir, ".agent-mail", "source"), "--id", "publish", "--agents", "asker", "--include-body", "--json")
	var entries []thread.Entry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	// The thread shows the record itself plus the overrule reply.
	var replies []thread.Entry
	for _, e := range entries {
		if e.Kind == format.KindTodo && e.From == "user" {
			replies = append(replies, e)
		}
	}
	if len(replies) != 1 {
		t.Fatalf("decider received %d overrule replies", len(replies))
	}
	e := replies[0]
	ownerOutbox := f.run("thread", "--root", f.model.Dir+"/.agent-mail/owner", "--id", "publish", "--agents", "user", "--json")
	if !strings.Contains(string(ownerOutbox), e.ID) {
		t.Fatalf("owner outbox lacks the reply %s", e.ID)
	}
	if e.From != "user" || !slices.Equal(e.To, []string{"asker"}) || e.Kind != format.KindTodo || !slices.Equal(e.Refs, []string{f.opener}) || !strings.Contains(e.Body, "Overrule: choose Today") {
		t.Fatalf("delivered reply does not match the route: from=%s to=%v kind=%s refs=%v body=%q", e.From, e.To, e.Kind, e.Refs, e.Body)
	}
}

// overruleTodos lists the todos the owner sent in the decision's thread.
func overruleTodos(t *testing.T, f *answerFixture) []thread.Entry {
	t.Helper()
	raw := f.run("thread", "--root", f.rootDir, "--id", "publish", "--agents", "asker", "--include-body", "--json")
	var entries []thread.Entry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(entries, func(e thread.Entry) bool { return e.Kind != format.KindTodo })
}

// An overrule click carries an action id. A retry of the same id, after a
// lost reply or a page update, gets the saved result back and never sends a
// second todo. The same id with another option is a different request and
// is refused without a send.
func TestOwnerOverruleRetryWithTheSameIDReplays(t *testing.T) {
	t.Parallel()
	f := newDecisionRecordFixture(t, buildAnswerCLI(t))
	id := ownerSendTestID("A-0a0b0c0d0e0f")
	body := `{"action":"overrule","action_id":"` + id + `","item":"$ITEM","option":"Today"}`
	first := f.serve(f.request(body))
	var sent board.AnswerResult
	if err := json.Unmarshal(first.Body.Bytes(), &sent); err != nil || first.Code != 200 || sent.ID == "" || sent.ActionID != id {
		t.Fatalf("overrule: HTTP %d: %s", first.Code, first.Body.String())
	}
	retry := f.serve(f.request(body))
	var replayed board.AnswerResult
	if err := json.Unmarshal(retry.Body.Bytes(), &replayed); err != nil || retry.Code != 200 || !replayed.Replayed || replayed.ID != sent.ID || replayed.Recipient != sent.Recipient {
		t.Fatalf("retry with the same id: HTTP %d: %s", retry.Code, retry.Body.String())
	}
	other := f.serve(f.request(strings.Replace(body, `"Today"`, `"Tomorrow"`, 1)))
	if other.Code != 409 || !strings.Contains(other.Body.String(), "action id already names another request") {
		t.Fatalf("same id, other option: HTTP %d: %s", other.Code, other.Body.String())
	}
	if todos := overruleTodos(t, f); len(todos) != 1 || todos[0].ID != sent.ID {
		t.Fatalf("todos = %+v, want only the first overrule", todos)
	}
}

// When an overrule's send started and its result is not known, the record
// stays pending. A retry of the same id is unconfirmed and sends nothing:
// the owner checks the thread instead.
func TestOwnerOverruleRetryOfAPendingSendSendsNothing(t *testing.T) {
	t.Parallel()
	f := newDecisionRecordFixture(t, buildAnswerCLI(t))
	if len(f.model.Inbox.Decided) != 1 {
		t.Fatalf("decided fixture = %+v", f.model.Inbox.Decided)
	}
	q := board.AnswerRequest{Action: "overrule", ActionID: ownerSendTestID("A-0f0e0d0c0b0a"), Item: f.model.Inbox.Decided[0].ID, Option: "Today"}
	if _, found, err := f.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve: found %t, error %v", found, err)
	}
	w := f.serve(f.request(`{"action":"overrule","action_id":"` + q.ActionID + `","item":"$ITEM","option":"Today"}`))
	var result board.AnswerResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 502 || !result.Indeterminate || result.ID != "" {
		t.Fatalf("retry of a pending overrule: HTTP %d: %s", w.Code, w.Body.String())
	}
	if todos := overruleTodos(t, f); len(todos) != 0 {
		t.Fatalf("a pending overrule was sent again: %+v", todos)
	}
}

// When the board cannot save the overrule's journal record, nothing was
// sent. The reply says so, and a retry with the same id sends it once.
func TestOwnerOverruleWhoseRecordCannotBeSavedIsNotSent(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a read-only directory does not refuse writes on Windows or for root")
	}
	t.Parallel()
	f := newDecisionRecordFixture(t, buildAnswerCLI(t))
	journal := filepath.Join(f.store.Dir, "owner-actions")
	if err := os.MkdirAll(journal, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(journal, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(journal, 0o700) })
	id := ownerSendTestID("A-0c0d0e0f0a0b")
	body := `{"action":"overrule","action_id":"` + id + `","item":"$ITEM","option":"Today"}`
	w := f.serve(f.request(body))
	var refused board.AnswerResult
	if err := json.Unmarshal(w.Body.Bytes(), &refused); err != nil || w.Code != 409 || refused.Indeterminate || refused.ID != "" ||
		refused.Reason != "the board could not save the overrule; try again" {
		t.Fatalf("overrule with an unwritable journal: HTTP %d: %s", w.Code, w.Body.String())
	}
	if todos := overruleTodos(t, f); len(todos) != 0 {
		t.Fatalf("an unsaved overrule was sent: %+v", todos)
	}
	if err := os.Chmod(journal, 0o700); err != nil {
		t.Fatal(err)
	}
	retry := f.serve(f.request(body))
	var sent board.AnswerResult
	if err := json.Unmarshal(retry.Body.Bytes(), &sent); err != nil || retry.Code != 200 || sent.ID == "" || sent.Replayed {
		t.Fatalf("retry after the journal is writable: HTTP %d: %s", retry.Code, retry.Body.String())
	}
	if todos := overruleTodos(t, f); len(todos) != 1 || todos[0].ID != sent.ID {
		t.Fatalf("todos = %+v, want the one retried overrule", todos)
	}
}
