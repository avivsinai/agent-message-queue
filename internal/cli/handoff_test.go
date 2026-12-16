package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const handoffTestCommit = "0123456789abcdef0123456789abcdef01234567"

// handoffFixture is a queue where alice has sent bob an open todo.
func handoffFixture(t *testing.T) (root, request string) {
	t.Helper()
	clearSendMailboxTestEnv(t)
	root = filepath.Join(t.TempDir(), "queue")
	// These are queue fixtures, not init tests. Build the same roster the
	// command would, once per independent refusal state, and keep the
	// handoff/send operations themselves unchanged.
	if err := writeHandoffFixtureQueue(t, root, []string{"alice", "bob", "carol", "dave"}); err != nil {
		t.Fatal(err)
	}
	return root, handoffSend(t, root, "alice", "bob", "todo", "build the parser")
}

func writeHandoffFixtureQueue(t *testing.T, root string, agents []string) error {
	t.Helper()
	if err := fsq.EnsureRootDirs(root); err != nil {
		return err
	}
	for _, agent := range withReservedHumanHandle(agents) {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			return err
		}
	}
	return config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{
		Version: format.CurrentVersion, Agents: agents,
	}, true)
}

func handoffSend(t *testing.T, root, from, to, kind, subject string) string {
	t.Helper()
	args := []string{"--root", root, "--me", from, "--to", to, "--kind", kind, "--subject", subject, "--body", subject, "--json"}
	if kind == "status" {
		args = append(args, "--notify", "passive")
	}
	out, err := captureStdout(t, func() error {
		return runSend(args)
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	var sent struct{ ID string }
	if err := json.Unmarshal([]byte(out), &sent); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	return sent.ID
}

func runHandoffAs(t *testing.T, root, me, request, reviewer string, extra ...string) (string, error) {
	t.Helper()
	args := append([]string{"--root", root, "--me", me, "--id", request, "--to", reviewer, "--commit", handoffTestCommit, "--body", "ready for review"}, extra...)
	var err error
	stdout, _ := captureOutput(t, func() error {
		err = runHandoff(args)
		return err
	})
	return stdout, err
}

func inboxMessages(t *testing.T, root, agent string) []format.Message {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, agent), "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	var out []format.Message
	for _, path := range paths {
		msg, err := format.ReadMessageFile(path)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, msg)
	}
	return out
}

// A moved builder must not create a second candidate for its old assignment.
func TestHandoffRefusesAfterAssignmentMoved(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "first", "second", "third", "carol")
	card := &generationCard{status: "open"}
	assigned, err := generationCommand(t, root, card, "assign", "demo-v32g", "--to", "first", "--body", "Build.")
	if err != nil {
		t.Fatal(err)
	}
	moved, err := generationCommand(t, root, card, "move", "demo-v32g", "--to", "second", "--reason", "Transfer ownership", "--expect", assigned.Opener)
	if err != nil {
		t.Fatal(err)
	}
	latest, err := generationCommand(t, root, card, "move", "demo-v32g", "--to", "third", "--reason", "Transfer again", "--expect", moved.Opener)
	if err != nil {
		t.Fatal(err)
	}
	settlement, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "second"), latest.Settlement+".md"))
	if err != nil {
		t.Fatal(err)
	}

	for _, selector := range []string{"--bead", "--id"} {
		value := "demo-v32g"
		if selector == "--id" {
			value = assigned.Opener
		}
		var runErr error
		_, stderr := captureOutput(t, func() error {
			runErr = runHandoff([]string{"--root", root, "--me", "first", selector, value, "--to", "carol", "--commit", handoffTestCommit, "--body", "stale candidate"})
			return runErr
		})
		if GetExitCode(runErr) != ExitActionRequired || !strings.Contains(runErr.Error(), "third") || !strings.Contains(runErr.Error(), settlement.Header.Created) {
			t.Fatalf("%s stale handoff error = %v (exit %d), want current assignee and latest move time", selector, runErr, GetExitCode(runErr))
		}
		if len(inboxMessages(t, root, "carol")) != 0 || len(inboxMessages(t, root, "lead")) != 0 {
			t.Fatalf("%s stale handoff wrote a review or notice; stderr=%q", selector, stderr)
		}
	}
}

func handoffCtx(msg format.Message) map[string]any {
	ctx, _ := msg.Header.Context["handoff"].(map[string]any)
	return ctx
}

// Observed: a builder finished and told only its reviewer; the requester's
// request stayed open and quiet. One hand-off tells both.
func TestHandoffSendsReviewAndTellsRequester(t *testing.T) {
	root, request := handoffFixture(t)
	stdout, err := runHandoffAs(t, root, "bob", request, "carol", "--json")
	if err != nil {
		t.Fatalf("handoff: %v\n%s", err, stdout)
	}
	var report handoffReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	if report.Review.State != handoffSent || report.Notice.State != handoffSent || report.Review.ID == "" {
		t.Fatalf("report = %+v, want both legs sent", report)
	}

	reviews := inboxMessages(t, root, "carol")
	if len(reviews) != 1 || reviews[0].Header.Kind != format.KindReviewRequest || reviews[0].Header.Notify != format.NotifyWake || reviews[0].Header.ID != report.Review.ID {
		t.Fatalf("carol's inbox = %+v, want one review request %s", reviews, report.Review.ID)
	}
	if ctx := handoffCtx(reviews[0]); ctx["commit"] != handoffTestCommit || ctx["request"] != request || ctx["requester"] != "alice" {
		t.Fatalf("review context = %v", reviews[0].Header.Context)
	}

	notices := inboxMessages(t, root, "alice")
	if len(notices) != 1 {
		t.Fatalf("alice's inbox holds %d messages, want one notice", len(notices))
	}
	notice := notices[0]
	wantLine := "Handed to carol for review: " + handoffTestCommit + ". Review request " + report.Review.ID + "."
	if notice.Header.Kind != format.KindStatus || notice.Header.Notify != format.NotifyPassive || !slices.Contains(notice.Header.Labels, handedOffLabel) ||
		!slices.Contains(notice.Header.Refs, request) || !strings.HasPrefix(notice.Body, wantLine+"\n\nready for review") {
		t.Fatalf("notice = %+v", notice)
	}
	if ctx := handoffCtx(notice); ctx["review"] != report.Review.ID || ctx["reviewer"] != "carol" || ctx["commit"] != handoffTestCommit {
		t.Fatalf("notice context = %v", notice.Header.Context)
	}

	stdout, stderr := captureOutput(t, func() error { return runThread([]string{"open", "--json", "--root", root}) })
	var open threadOpenResult
	if err := json.Unmarshal([]byte(stdout), &open); err != nil {
		t.Fatalf("thread open = %s (err %v) %s", stdout, err, stderr)
	}
	found := false
	for _, ob := range open.Obligations {
		if ob.Opener.ID == request {
			found = true
			if ob.State != thread.StateAcknowledged {
				t.Fatalf("alice's request: state %q after the notice, want it acknowledged", ob.State)
			}
		}
	}
	if !found {
		t.Fatalf("alice's request is not open after the hand-off: %s", stdout)
	}
}

// A review waited in a retired seat's mailbox while a replacement was active.
func TestHandoffNamesActiveAlternativeForInactiveReviewer(t *testing.T) {
	root, request := handoffFixture(t)
	if err := presence.Touch(root, "dave"); err != nil {
		t.Fatal(err)
	}
	args := []string{"--root", root, "--id", request, "--me", "bob", "--to", "carol", "--commit", handoffTestCommit, "--body", "review"}
	const diagnostic = "reviewer carol has no live notifier, wait hook or recent activity. Active reviewers: dave"
	_, _, err := captureEnvOutput(t, func() error { return runHandoff(append(args, "--strict")) })
	if err == nil || !strings.Contains(err.Error(), diagnostic) || len(inboxMessages(t, root, "carol")) != 0 || len(inboxMessages(t, root, "alice")) != 0 {
		t.Fatalf("strict handoff should refuse both deliveries and name an active reviewer: %v", err)
	}
	_, stderr, err := captureEnvOutput(t, func() error { return runHandoff(args) })
	if err != nil || strings.TrimSpace(stderr) != "warning: "+diagnostic || len(inboxMessages(t, root, "carol")) != 1 || len(inboxMessages(t, root, "alice")) != 1 {
		t.Fatalf("default handoff should deliver and warn: stderr=%q err=%v", stderr, err)
	}
}

func TestHandoffRefusalsAndReruns(t *testing.T) {
	count := func(t *testing.T, root, agent string) int { return len(inboxMessages(t, root, agent)) }
	// nothingSent checks err names want (unless want is empty) and that no
	// review request and no hand-off notice was delivered.
	nothingSent := func(t *testing.T, root string, err error, want string) {
		t.Helper()
		if want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("err = %v, want %q", err, want)
		}
		if n := count(t, root, "carol"); n != 0 {
			t.Fatalf("carol holds %d messages, want none", n)
		}
		for _, msg := range inboxMessages(t, root, "alice") {
			if slices.Contains(msg.Header.Labels, handedOffLabel) {
				t.Fatalf("alice holds a hand-off notice %s", msg.Header.ID)
			}
		}
	}
	rows := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"a rerun after both legs sends nothing", func(t *testing.T) {
			root, request := handoffFixture(t)
			if _, err := runHandoffAs(t, root, "bob", request, "carol"); err != nil {
				t.Fatal(err)
			}
			// Issue #1660: simulate an outbox written before notify existed.
			for _, recipient := range []string{"alice", "carol"} {
				msg := inboxMessages(t, root, recipient)[0]
				msg.Header.Notify = ""
				data, err := msg.Marshal()
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(fsq.AgentOutboxSent(root, "bob"), msg.Header.ID+".md")
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			out, err := runHandoffAs(t, root, "bob", request, "carol")
			if err != nil || strings.Count(out, ": already sent\n") != 2 || strings.Contains(out, handoffTextStands) {
				t.Fatalf("rerun = %q (err %v), want already sent twice", out, err)
			}
			out, err = runHandoffAs(t, root, "bob", request, "carol", "--body", "other words")
			if err != nil || strings.Count(out, ": already sent; "+handoffTextStands) != 2 {
				t.Fatalf("rerun with another body = %q (err %v), want the earlier text to stand", out, err)
			}
			if count(t, root, "carol") != 1 || count(t, root, "alice") != 1 {
				t.Fatal("a rerun sent a message again")
			}
		}},
		{"linked requests keep separate retry identities", func(t *testing.T) {
			root, request := handoffFixture(t)
			second := handoffSend(t, root, "alice", "bob", "todo", "another request")
			for _, id := range []string{request, second} {
				rewritten := false
				for _, msg := range inboxMessages(t, root, "bob") {
					if msg.Header.ID != id {
						continue
					}
					msg.Header.Thread = format.DispatchThreadID("demo-v32g")
					msg.Header.Context = map[string]any{format.TaskRefKey: "demo-v32g"}
					data, err := msg.Marshal()
					if err != nil {
						t.Fatal(err)
					}
					for _, path := range []string{filepath.Join(fsq.AgentInboxNew(root, "bob"), id+".md"), filepath.Join(fsq.AgentOutboxSent(root, "alice"), id+".md")} {
						if err := os.WriteFile(path, data, 0o600); err != nil {
							t.Fatal(err)
						}
					}
					rewritten = true
				}
				if !rewritten {
					t.Fatalf("linked request %s was not rewritten", id)
				}
			}
			firstOut, err := runHandoffAs(t, root, "bob", request, "carol")
			if err != nil {
				t.Fatal(err)
			}
			secondOut, err := runHandoffAs(t, root, "bob", second, "carol")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(secondOut, ": already sent") {
				t.Fatalf("second request reused first review: %q; first %q", secondOut, firstOut)
			}
			retryOut, err := runHandoffAs(t, root, "bob", request, "carol")
			if err != nil || strings.Count(retryOut, ": already sent\n") != 2 {
				t.Fatalf("retry = %q, err %v", retryOut, err)
			}
			if count(t, root, "carol") != 2 {
				t.Fatalf("reviews = %d, want two", count(t, root, "carol"))
			}
		}},
		{"a run that stopped after the review is completed by the rerun", func(t *testing.T) {
			root, request := handoffFixture(t)
			if _, err := runHandoffAs(t, root, "bob", request, "carol"); err != nil {
				t.Fatal(err)
			}
			// Leave the state of a run that stopped between the legs: the
			// review is sent, the notice is not.
			notice := inboxMessages(t, root, "alice")[0].Header.ID
			for _, path := range []string{
				filepath.Join(fsq.AgentInboxNew(root, "alice"), notice+".md"),
				filepath.Join(fsq.AgentOutboxSent(root, "bob"), notice+".md"),
			} {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			review := inboxMessages(t, root, "carol")[0].Header.ID
			out, err := runHandoffAs(t, root, "bob", request, "carol")
			if err != nil || !strings.Contains(out, "Review request "+review+" to carol: already sent\n") || !strings.Contains(out, " to alice: sent\n") {
				t.Fatalf("rerun = %q (err %v)", out, err)
			}
			notices := inboxMessages(t, root, "alice")
			if count(t, root, "carol") != 1 || len(notices) != 1 || handoffCtx(notices[0])["review"] != review {
				t.Fatalf("rerun: want one review and one notice naming %s", review)
			}
		}},
		{"the requester cannot be reached: nothing is sent", func(t *testing.T) {
			// A request routed from a session that does not exist.
			clearSendMailboxTestEnv(t)
			root := filepath.Join(t.TempDir(), ".agent-mail", "collab")
			if err := runInit([]string{"--root", root, "--agents", "alice,bob,carol"}); err != nil {
				t.Fatal(err)
			}
			routed := deliverOriginalForReply(t, root, "bob", format.Header{
				From: "alice", To: []string{"bob"}, Thread: "p2p/ghost:alice__collab:bob", Subject: "routed",
				Kind: format.KindTodo, ReplyTo: "alice@ghost",
			})
			out, err := runHandoffAs(t, root, "bob", routed, "carol")
			if GetExitCode(err) != 3 || out != "" {
				t.Fatalf("handoff = %q (err %v, exit %d), want the reply's not-found refusal and no report", out, err, GetExitCode(err))
			}
			nothingSent(t, root, err, `session "ghost" not found`)

			// A requester's mailbox the queue refuses to write to.
			if runtime.GOOS == "windows" {
				return
			}
			root, request := handoffFixture(t)
			tmp := fsq.AgentInboxTmp(root, "alice")
			if err := os.Chmod(tmp, 0o500); err != nil {
				t.Fatal(err)
			}
			_, err = runHandoffAs(t, root, "bob", request, "carol")
			if chmodErr := os.Chmod(tmp, 0o700); chmodErr != nil {
				t.Fatal(chmodErr)
			}
			nothingSent(t, root, err, "mailbox for \"alice\" is incomplete")
		}},
		// Independent check of the hand-off: with the caller's outbox not
		// writable the run exited 0, and the next run sent both legs again.
		{"a leg that is not recorded in the outbox fails the run", func(t *testing.T) {
			if runtime.GOOS == "windows" {
				return
			}
			root, request := handoffFixture(t)
			sent := fsq.AgentOutboxSent(root, "bob")
			if err := os.Chmod(sent, 0o500); err != nil {
				t.Fatal(err)
			}
			out, err := runHandoffAs(t, root, "bob", request, "carol")
			if chmodErr := os.Chmod(sent, 0o700); chmodErr != nil {
				t.Fatal(chmodErr)
			}
			if GetExitCode(err) != 1 || strings.Count(out, handoffUnrecorded) != 2 || strings.Contains(out, "run the same command again") {
				t.Fatalf("handoff = %q (err %v), want exit 1 and both legs reported as not recorded", out, err)
			}
			if count(t, root, "carol") != 1 || count(t, root, "alice") != 1 {
				t.Fatal("want both legs delivered once")
			}
		}},
		// Review of the hand-off: a message in the outbox that could not be
		// read was skipped, so a rerun could send a leg a second time.
		{"an outbox message that cannot be read stops the run before a write", func(t *testing.T) {
			root, request := handoffFixture(t)
			bad := filepath.Join(fsq.AgentOutboxSent(root, "bob"), "2026-01-01T00-00-00.000Z_pid1_00000000.md")
			if err := os.WriteFile(bad, []byte("not a message"), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := runHandoffAs(t, root, "bob", request, "carol")
			if GetExitCode(err) != 1 || !strings.Contains(out, "cannot check your outbox") {
				t.Fatalf("handoff = %q (err %v), want a failed review that names the outbox", out, err)
			}
			if count(t, root, "carol") != 0 || count(t, root, "alice") != 0 {
				t.Fatal("a leg was written although the outbox could not be checked")
			}
		}},
		{"a request the caller sent", func(t *testing.T) {
			root, _ := handoffFixture(t)
			mine := handoffSend(t, root, "bob", "dave", "todo", "mine")
			_, err := runHandoffAs(t, root, "bob", mine, "carol")
			nothingSent(t, root, err, "you sent this request; a hand-off is for a request you owe")
		}},
		{"a closed request", func(t *testing.T) {
			root, request := handoffFixture(t)
			if _, err := captureStdout(t, func() error {
				return runReply([]string{"--root", root, "--me", "bob", "--id", request, "--labels", "done", "--body", "done"})
			}); err != nil {
				t.Fatal(err)
			}
			_, err := runHandoffAs(t, root, "bob", request, "carol")
			nothingSent(t, root, err, "is closed")
		}},
		{"a plain status", func(t *testing.T) {
			root, _ := handoffFixture(t)
			status := handoffSend(t, root, "alice", "bob", "status", "fyi")
			_, err := runHandoffAs(t, root, "bob", status, "carol")
			nothingSent(t, root, err, "is not a request")
		}},
		{"the reviewer is the caller", func(t *testing.T) {
			root, request := handoffFixture(t)
			_, err := runHandoffAs(t, root, "bob", request, "bob")
			nothingSent(t, root, err, "the reviewer is you")
		}},
		{"the reviewer is the requester", func(t *testing.T) {
			root, request := handoffFixture(t)
			_, err := runHandoffAs(t, root, "bob", request, "alice")
			nothingSent(t, root, err, "the reviewer is the requester")
		}},
		{"a short or non-hex commit", func(t *testing.T) {
			root, request := handoffFixture(t)
			for _, commit := range []string{"0123456", strings.Repeat("g", 40), strings.ToUpper(handoffTestCommit)} {
				_, err := runHandoffAs(t, root, "bob", request, "carol", "--commit", commit)
				if GetExitCode(err) != 2 {
					t.Fatalf("--commit %s: err = %v, want a usage error", commit, err)
				}
			}
			nothingSent(t, root, nil, "")
		}},
		{"the same commit to a second reviewer sends both legs again", func(t *testing.T) {
			root, request := handoffFixture(t)
			if _, err := runHandoffAs(t, root, "bob", request, "carol"); err != nil {
				t.Fatal(err)
			}
			if _, err := runHandoffAs(t, root, "bob", request, "dave"); err != nil {
				t.Fatal(err)
			}
			if count(t, root, "carol") != 1 || count(t, root, "dave") != 1 || count(t, root, "alice") != 2 {
				t.Fatal("want one review each and two notices")
			}
		}},
	}
	for _, row := range rows {
		t.Run(row.name, row.run)
	}
}

// Review of the hand-off: a delivery that is committed with a durability
// that is not confirmed was reported as failed with the advice to run the
// command again, and a committed outbox copy was reported as not written.
func TestHandoffLegOutcomeTellsCommittedFromFailed(t *testing.T) {
	committed := &fsq.CommittedDurabilityError{FinalPath: "agents/carol/inbox/new/m.md", Recipient: "carol", Err: os.ErrDeadlineExceeded}
	rows := []struct {
		name        string
		o           outgoingOutcome
		err         error
		state, note string
	}{
		{"delivered and recorded", outgoingOutcome{}, nil, handoffSent, ""},
		{"not delivered", outgoingOutcome{}, os.ErrPermission, handoffFailed, ""},
		{"delivery committed, durability not confirmed", outgoingOutcome{}, reportDeliveryError("m", committed), handoffUncertain, handoffCheckFirst},
		{"outbox copy committed, durability not confirmed", outgoingOutcome{OutboxErr: committed}, nil, handoffSent, ""},
		{"no outbox copy", outgoingOutcome{OutboxErr: os.ErrPermission}, nil, handoffSent, handoffUnrecorded},
	}
	for _, row := range rows {
		state, _, note := legOutcome(row.o, row.err)
		if state != row.state || note != row.note {
			t.Errorf("%s: state %q note %q, want %q %q", row.name, state, note, row.state, row.note)
		}
		if leg := (handoffLeg{State: state, Note: note}); recorded(leg) != (state == handoffSent && note == "") {
			t.Errorf("%s: recorded = %v", row.name, recorded(leg))
		}
	}
}

func handoffSendContext(t *testing.T, root, from, to, bead string) string {
	t.Helper()
	out, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", from, "--to", to, "--kind", "review_request", "--subject", "review bead", "--body", "candidate", "--context", `{"task_ref":"` + bead + `"}`, "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var sent struct{ ID string }
	if err := json.Unmarshal([]byte(out), &sent); err != nil {
		t.Fatal(err)
	}
	return sent.ID
}

func TestResolvedRequestSettleCommandUsesTheReducedScope(t *testing.T) {
	root, request := handoffFixture(t)
	review := handoffSendContext(t, root, "bob", "carol", request)
	out, errOut := captureOutput(t, func() error {
		return runSend([]string{"--root", root, "--me", "bob", "--to", "carol", "--thread", "p2p/bob__carol", "--kind", "todo", "--subject", "unrelated still active", "--body", "do not reap this", "--json"})
	})
	if errOut != "" {
		t.Fatalf("cannot make unrelated todo: %s", errOut)
	}
	var unrelated struct{ ID string }
	if err := json.Unmarshal([]byte(out), &unrelated); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error {
		return runReply([]string{"--root", root, "--me", "carol", "--id", review, "--kind", "status", "--labels", "done", "--notify", "passive", "--body", "done"})
	}); err != nil {
		t.Fatalf("generated command equivalent: %v", err)
	}
	out, _ = captureOutput(t, func() error { return runThread([]string{"open", "--json", "--root", root}) })
	var got threadOpenResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	seenUnrelated := false
	for _, ob := range got.Obligations {
		if ob.Opener.ID == review {
			t.Fatalf("review still open after single-request settle: %s", out)
		}
		if ob.Opener.ID == unrelated.ID {
			seenUnrelated = true
		}
	}
	if !seenUnrelated {
		t.Fatalf("unrelated todo reaped from the same P2P thread: %s", out)
	}
}

func TestHandoffBeadNeedsNoRootTodo(t *testing.T) {
	root, _ := handoffFixture(t)
	out, err := captureStdout(t, func() error {
		return runHandoff([]string{"--root", root, "--me", "bob", "--bead", "demo-x1", "--to", "carol", "--commit", handoffTestCommit, "--body", "first", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var first handoffReport
	if err := json.Unmarshal([]byte(out), &first); err != nil || first.Notice.State != "" || first.Notice.To != "" {
		t.Fatalf("self-claimed bead reported a synthetic requester: %s, %v", out, err)
	}
	if msgs := inboxMessages(t, root, "carol"); len(msgs) != 1 || msgs[0].Header.Context["task_ref"] != "demo-x1" || handoffCtx(msgs[0])["bead"] != "demo-x1" {
		t.Fatalf("review lacks bead identity: %+v", msgs)
	}
	out, err = captureStdout(t, func() error {
		return runHandoff([]string{"--root", root, "--me", "bob", "--bead", "demo-x1", "--to", "carol", "--commit", "abcdef1234567890abcdef1234567890abcdef12", "--body", "recut"})
	})
	if strings.Contains(out, "Notice to :") {
		t.Fatalf("no root requester produced an empty notice line: %s", out)
	}
	if err != nil || !strings.Contains(out, "Review request ") || !strings.Contains(out, " to carol: sent\n") {
		t.Fatalf("recut report: %s; err %v", out, err)
	}
	var open threadOpenResult
	stdout, _ := captureOutput(t, func() error { return runThread([]string{"open", "--json", "--root", root}) })
	err = json.Unmarshal([]byte(stdout), &open)
	var pending []string
	for _, ob := range open.Obligations {
		if ob.Opener.Kind == format.KindReviewRequest {
			pending = append(pending, ob.Opener.ID)
		}
	}
	if err != nil || len(pending) != 1 {
		t.Fatalf("recut left duplicate reviews: %s; err %v", stdout, err)
	}
	if got := pending[0]; got == first.Review.ID {
		t.Fatalf("recut closed the new request rather than its predecessor: %s", stdout)
	}
}

func TestHandoffBeadRerunKeepsTheRootRequester(t *testing.T) {
	root, _ := handoffFixture(t)
	out, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "alice", "--to", "bob", "--kind", "todo", "--subject", "self-claimed work", "--context", `{"task_ref":"demo-root-1"}`, "--body", "work", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var opener struct{ ID string }
	if err := json.Unmarshal([]byte(out), &opener); err != nil {
		t.Fatal(err)
	}
	run := func() handoffReport {
		stdout, err := captureStdout(t, func() error {
			return runHandoff([]string{"--root", root, "--me", "bob", "--bead", "demo-root-1", "--to", "carol", "--commit", handoffTestCommit, "--body", "ready", "--json"})
		})
		if err != nil {
			t.Fatal(err)
		}
		var report handoffReport
		if err := json.Unmarshal([]byte(stdout), &report); err != nil {
			t.Fatalf("handoff output not JSON: %v", err)
		}
		if report.Request != opener.ID {
			t.Fatalf("bead handoff lost root-request identity in report: %+v", report)
		}
		return report
	}
	first := run()
	second := run()
	if first.Notice.State != handoffSent || second.Notice.State != handoffAlreadySent || second.Notice.ID != first.Notice.ID {
		t.Fatalf("bead rerun notice duplicated: first %+v second %+v", first.Notice, second.Notice)
	}
	if len(inboxMessages(t, root, "carol")) != 1 {
		t.Fatalf("identical bead handoff sent a second review request")
	}
}
