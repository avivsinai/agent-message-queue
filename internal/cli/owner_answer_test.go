package cli

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const ownerAnswerKeepOrDrop = `{"decision":{"options":[{"label":"Keep"},{"label":"Drop"}],"recommended":"Keep","blocking":true}}`

// ownerAnswerQuestion sends a question from builder to the owner in the
// session with amq send, with the decision context when one is given, and
// returns its id.
func ownerAnswerQuestion(t *testing.T, payments, context string) string {
	t.Helper()
	args := []string{"--root", payments, "--me", "builder", "--to", "user", "--kind", "question", "--body", "Pick one.", "--json"}
	if context != "" {
		args = append(args, "--context", context)
	}
	return runSendJSONForTest(t, args...)["id"].(string)
}

func runOwnerAnswerForTest(t *testing.T, base string, args ...string) (string, error) {
	t.Helper()
	stdout, _, err := captureEnvOutput(t, func() error {
		return runOwner(append([]string{"answer", "--root", base, "--json"}, args...))
	})
	return stdout, err
}

// ownerAnswersReceived maps the id of each question that the builder got an
// owner answer to, to the bodies of those answers in the order sent.
func ownerAnswersReceived(t *testing.T, payments string) map[string][]string {
	t.Helper()
	answers := map[string][]string{}
	for _, msg := range inboxMessages(t, payments, "builder") {
		if msg.Header.From != thread.HumanHandle || msg.Header.Kind != format.KindAnswer || len(msg.Header.Refs) == 0 {
			t.Fatalf("builder received %+v, want an owner answer", msg.Header)
		}
		if _, ok := msg.Header.Context[format.OwnerProofKey]; !ok {
			t.Fatalf("answer %s has no owner proof", msg.Header.ID)
		}
		question := msg.Header.Refs[len(msg.Header.Refs)-1]
		answers[question] = append(answers[question], strings.TrimSpace(msg.Body))
	}
	return answers
}

// The owner answers a request in a session from the base root, by the rule
// of the phone: a label with case folded wins, else an option number in the
// order amq owner list shows. A request without options takes text. A
// request in any state reaches amq reply, which takes a follow-up answer to
// a plain question and an answer to a request that its requester withdrew.
func TestOwnerAnswerSendsTheNamedOption(t *testing.T) {
	clearSendMailboxTestEnv(t)
	// The base has a project file, so a session can name another session.
	base := ownerListProjects(t)
	payments, ops := filepath.Join(base, "payments"), filepath.Join(base, "ops")
	ensureSendSessionAgent(t, payments, "builder")
	ensureSendSessionAgent(t, payments, "user")
	ensureSendSessionAgent(t, ops, "builder")
	withdrawn := ownerAnswerQuestion(t, payments, ownerAnswerKeepOrDrop)
	if _, _, err := captureEnvOutput(t, func() error {
		return runThreadSettle([]string{"--root", payments, "--me", "builder", "--owed-by", "user", "--older-than", "0"})
	}); err != nil {
		t.Fatal(err)
	}
	byNumber := ownerAnswerQuestion(t, payments, ownerAnswerKeepOrDrop)
	byPhoneNumber := ownerAnswerQuestion(t, payments, ownerAnswerKeepOrDrop)
	byLabel := ownerAnswerQuestion(t, payments, ownerAnswerKeepOrDrop)
	// The text 1 is the label of option B and the number of option A.
	labelFirst := ownerAnswerQuestion(t, payments, `{"decision":{"options":[{"label":"2"},{"label":"1"}],"blocking":true}}`)
	plain := ownerAnswerQuestion(t, payments, "")
	// A question from another session has a copy in two roots, one of them
	// in the owner's mailbox.
	fromOps := runSendJSONForTest(t, "--root", ops, "--me", "builder", "--to", "user", "--session", "payments", "--kind", "question",
		"--context", ownerAnswerKeepOrDrop, "--body", "Pick one.", "--json")["id"].(string)
	// A permission-learning question shows only some of its options here:
	// number 2 is the second option that amq owner list shows.
	publishOwnerListPermission(t, payments)
	listed := runOwnerListJSON(t, base).Requests
	i := slices.IndexFunc(listed, func(r ownerRequestRow) bool { return strings.HasPrefix(r.Subject, "Permission learning") })
	if len(listed) != 7 || slices.ContainsFunc(listed, func(r ownerRequestRow) bool { return r.ID == withdrawn }) ||
		len(listed[i].Options) != 2 || listed[i].Options[1].Label != permlearn.DenyDecisionLabel() {
		t.Fatalf("open requests = %+v, want all but the withdrawn one", listed)
	}
	permission := listed[i].ID
	for _, answer := range [][2]string{
		{byNumber, "2"}, {byPhoneNumber, "2."}, {byLabel, "kEEP"}, {labelFirst, "1"}, {permission, "2"},
		{plain, "Ship it on Monday."}, {plain, "Tell me when it is out."}, {withdrawn, "keep"}, {fromOps, "Drop"},
	} {
		if stdout, err := runOwnerAnswerForTest(t, base, answer[0], answer[1]); err != nil {
			t.Fatalf("answer %s %q: %v\n%s", answer[0], answer[1], err, stdout)
		}
	}
	got := ownerAnswersReceived(t, payments)
	want := map[string][]string{
		byNumber: {"Drop"}, byPhoneNumber: {"Drop"}, byLabel: {"Keep"}, labelFirst: {"1"}, permission: {permlearn.DenyDecisionLabel()},
		plain: {"Ship it on Monday.", "Tell me when it is out."}, withdrawn: {"Keep"},
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("answers = %q, want %q", got, want)
	}
	if got := ownerAnswersReceived(t, ops); len(got) != 1 || !slices.Equal(got[fromOps], []string{"Drop"}) {
		t.Fatalf("answers in the other session = %q", got)
	}
}

// A label that two options fold to, a number out of range, a signed number
// and a label that matches no option name no option: each is refused with
// the choices, and nothing is sent.
func TestOwnerAnswerRefusesAnOptionItCannotResolve(t *testing.T) {
	payments := ownerListSession(t)
	base := filepath.Dir(payments)
	// The long s folds to s, as S does.
	folded := ownerAnswerQuestion(t, payments, `{"decision":{"options":[{"label":"s"},{"label":"ſ"}],"blocking":true}}`)
	keepOrDrop := ownerAnswerQuestion(t, payments, ownerAnswerKeepOrDrop)
	for _, c := range []struct{ id, option, err string }{
		{folded, "S", `request ` + folded + `: "S" names no single option; answer with 1 (s) or 2 (ſ)`},
		{keepOrDrop, "3", `request ` + keepOrDrop + `: "3" names no single option; answer with 1 (Keep) or 2 (Drop)`},
		{keepOrDrop, "0", `request ` + keepOrDrop + `: "0" names no single option; answer with 1 (Keep) or 2 (Drop)`},
		{keepOrDrop, "+2", `request ` + keepOrDrop + `: "+2" names no single option; answer with 1 (Keep) or 2 (Drop)`},
		{keepOrDrop, "Kee", `request ` + keepOrDrop + `: "Kee" names no single option; answer with 1 (Keep) or 2 (Drop)`},
	} {
		_, err := runOwnerAnswerForTest(t, base, c.id, c.option)
		if GetExitCode(err) != ExitUsage || err.Error() != c.err {
			t.Errorf("answer %q = %v (exit %d), want %q", c.option, err, GetExitCode(err), c.err)
		}
	}
	if got := ownerAnswersReceived(t, payments); len(got) != 0 {
		t.Fatalf("refused answers were sent: %q", got)
	}
	if result := runOwnerListJSON(t, base); result.Open != 2 {
		t.Fatalf("owner list = %d open, want 2", result.Open)
	}
}

// A second answer to a decision question reaches amq reply, which refuses
// it with its own text and refusal code, after a first answer from this
// command or from the phone.
func TestOwnerAnswerRefusesASecondDecisionAnswer(t *testing.T) {
	for _, phone := range []bool{false, true} {
		root, id, _ := decisionQuestionForTest(t)
		if phone {
			phoneAnswerForTest(t, root, "alpha", id)
		} else if _, err := runOwnerAnswerForTest(t, root, id, "yes"); err != nil {
			t.Fatalf("first answer: %v", err)
		}
		before := len(mustReadDir(t, fsq.AgentInboxNew(root, "alpha")))
		stdout, err := runOwnerAnswerForTest(t, root, id, "2")
		if GetExitCode(err) != ExitUsage || err.Error() != "decision question "+id+" was already answered; to add to that answer, reply with --kind question" ||
			!strings.Contains(stdout, `"code": "decision_already_answered"`) {
			t.Fatalf("second answer after a phone answer %v = %v (exit %d)\n%s", phone, err, GetExitCode(err), stdout)
		}
		if after := len(mustReadDir(t, fsq.AgentInboxNew(root, "alpha"))); after != before {
			t.Fatalf("the refused answer was sent: %d messages, then %d", before, after)
		}
	}
}

// The only copy of a phone answer is in the requester's inbox. When that
// folder cannot be read, the request looks open: no second answer is sent.
func TestOwnerAnswerRefusesWhenAFolderWasNotRead(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs Unix permissions that apply to this user")
	}
	payments := ownerListSession(t)
	id := ownerAnswerQuestion(t, payments, ownerAnswerKeepOrDrop)
	cur := fsq.AgentInboxCur(payments, "builder")
	if err := os.Chmod(cur, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cur, 0o700) })
	_, err := runOwnerAnswerForTest(t, filepath.Dir(payments), id, "Keep")
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), cur) {
		t.Fatalf("answer with an unread folder = %v, want a refusal that names %s", err, cur)
	}
	if got := ownerAnswersReceived(t, payments); len(got) != 0 {
		t.Fatalf("answers = %q, want none", got)
	}
}

// Without the question there are no options to read: a message to the owner
// that is not a request and an unknown id are refused, and nothing is sent.
func TestOwnerAnswerRefusesAnUnknownRequest(t *testing.T) {
	payments := ownerListSession(t)
	base := filepath.Dir(payments)
	status := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "status", "--notify", "passive", "--body", "Noted.", "--json")["id"].(string)
	for _, id := range []string{status, "2026-01-01T00-00-00.000Z_pid1_00000000"} {
		_, err := runOwnerAnswerForTest(t, base, id, "1")
		if want := "no request to the owner has id " + id + "; amq owner list shows the open requests"; GetExitCode(err) != ExitNotFound || err.Error() != want {
			t.Errorf("answer %s = %v (exit %d), want %q", id, err, GetExitCode(err), want)
		}
	}
	if got := inboxMessages(t, payments, "builder"); len(got) != 0 {
		t.Fatalf("refused answers sent %d messages", len(got))
	}
}

// A shell with AM_ROOT set to a session and no AM_ME answers in that session,
// as amq reply --me user --root <session> does there.
func TestOwnerAnswerFromAShellPinnedToASession(t *testing.T) {
	clearSendMailboxTestEnv(t)
	// The project file names the base, so the command reads the whole
	// project from the session.
	payments := filepath.Join(ownerListProjects(t), "payments")
	ensureSendSessionAgent(t, payments, "builder")
	ensureSendSessionAgent(t, payments, "user")
	id := ownerAnswerQuestion(t, payments, ownerAnswerKeepOrDrop)
	t.Setenv(envRoot, payments)
	stdout, _, err := captureEnvOutput(t, func() error { return runOwner([]string{"answer", "--json", id, "Keep"}) })
	if err != nil {
		t.Fatalf("answer with AM_ROOT set to the session: %v\n%s", err, stdout)
	}
	if got := ownerAnswersReceived(t, payments); len(got) != 1 || !slices.Equal(got[id], []string{"Keep"}) {
		t.Fatalf("answers = %q", got)
	}
}

// In an agent session the owner check of amq reply refuses first, with the
// same text, before any request is looked up.
func TestOwnerAnswerRefusesAnAgentSession(t *testing.T) {
	payments := ownerListSession(t)
	base := filepath.Dir(payments)
	id := ownerAnswerQuestion(t, payments, ownerAnswerKeepOrDrop)
	t.Setenv(envClaudeSession, "agent-session")
	replyErr := runReply([]string{"--root", payments, "--me", thread.HumanHandle, "--id", id, "--body", "Keep"})
	if GetExitCode(replyErr) != ExitContextMismatch {
		t.Fatalf("amq reply in an agent session = %v", replyErr)
	}
	for _, request := range []string{id, "2026-01-01T00-00-00.000Z_pid1_00000000"} {
		_, err := runOwnerAnswerForTest(t, base, request, "1")
		if GetExitCode(err) != ExitContextMismatch || err.Error() != replyErr.Error() {
			t.Errorf("answer %s in an agent session = %v (exit %d), want %q", request, err, GetExitCode(err), replyErr)
		}
	}
	if got := ownerAnswersReceived(t, payments); len(got) != 0 {
		t.Fatalf("an agent session sent %q", got)
	}
}

// A todo names the command that answers it, and nothing is sent. A review
// request goes to amq reply, which sends a review response.
func TestOwnerAnswerRefusesATodoAndAnswersAReview(t *testing.T) {
	payments := ownerListSession(t)
	base := filepath.Dir(payments)
	todo := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "todo", "--body", "Rotate the key.", "--json")["id"].(string)
	_, err := runOwnerAnswerForTest(t, base, todo, "done")
	if want := "request " + todo + " is a todo; amq owner answer does not answer a todo: use amq reply --me user --id " + todo; GetExitCode(err) != ExitUsage || err.Error() != want {
		t.Fatalf("answer to a todo = %v (exit %d), want %q", err, GetExitCode(err), want)
	}
	if got := inboxMessages(t, payments, "builder"); len(got) != 0 {
		t.Fatalf("answer to a todo sent %d messages", len(got))
	}
	review := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "review_request", "--body", "Please review the retry change.", "--json")["id"].(string)
	if stdout, err := runOwnerAnswerForTest(t, base, review, "Looks good."); err != nil {
		t.Fatalf("answer to a review request: %v\n%s", err, stdout)
	}
	got := inboxMessages(t, payments, "builder")
	if len(got) != 1 || got[0].Header.From != thread.HumanHandle || got[0].Header.Kind != format.KindReviewResponse ||
		!slices.Equal(got[0].Header.Refs, []string{review}) || strings.TrimSpace(got[0].Body) != "Looks good." {
		t.Fatalf("answer to a review request = %+v", got)
	}
}
