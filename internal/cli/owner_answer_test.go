package cli

import (
	"maps"
	"path/filepath"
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

// ownerAnswersReceived maps each answer the builder received from the owner
// to its body, by the id of the question it answers.
func ownerAnswersReceived(t *testing.T, payments string) map[string]string {
	t.Helper()
	answers := map[string]string{}
	dir := fsq.AgentInboxNew(payments, "builder")
	for _, entry := range mustReadDir(t, dir) {
		msg, err := format.ReadMessageFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if msg.Header.From != thread.HumanHandle || msg.Header.Kind != format.KindAnswer || len(msg.Header.Refs) == 0 {
			t.Fatalf("builder received %+v, want an owner answer", msg.Header)
		}
		if _, ok := msg.Header.Context[format.OwnerProofKey]; !ok {
			t.Fatalf("answer %s has no owner proof", msg.Header.ID)
		}
		answers[msg.Header.Refs[len(msg.Header.Refs)-1]] = strings.TrimSpace(msg.Body)
	}
	return answers
}

// The owner answers a question in a session from the base root: by the
// option's number in the order amq owner list shows, by its label with case
// folded, or with text when the question has no options.
func TestOwnerAnswerSendsTheNamedOption(t *testing.T) {
	payments := ownerListSession(t)
	base := filepath.Dir(payments)
	byNumber := ownerAnswerQuestion(t, payments, ownerAnswerKeepOrDrop)
	byLabel := ownerAnswerQuestion(t, payments, ownerAnswerKeepOrDrop)
	plain := ownerAnswerQuestion(t, payments, "")
	// A permission-learning question shows only some of its options here:
	// number 2 is the second option that amq owner list shows.
	publishOwnerListPermission(t, payments)
	listed := runOwnerListJSON(t, base).Requests
	permission := listed[slices.IndexFunc(listed, func(r ownerRequestRow) bool { return strings.HasPrefix(r.Subject, "Permission learning") })]
	if len(permission.Options) != 2 || permission.Options[1].Label != permlearn.DenyDecisionLabel() {
		t.Fatalf("permission options = %+v", permission.Options)
	}
	for _, answer := range [][2]string{{byNumber, "2"}, {byLabel, "kEEP"}, {plain, "Ship it on Monday."}, {permission.ID, "2"}} {
		if stdout, err := runOwnerAnswerForTest(t, base, answer[0], answer[1]); err != nil {
			t.Fatalf("answer %s %q: %v\n%s", answer[0], answer[1], err, stdout)
		}
	}
	got := ownerAnswersReceived(t, payments)
	want := map[string]string{byNumber: "Drop", byLabel: "Keep", plain: "Ship it on Monday.", permission.ID: permlearn.DenyDecisionLabel()}
	if !maps.Equal(got, want) {
		t.Fatalf("answers = %q, want %q", got, want)
	}
	if result := runOwnerListJSON(t, base); result.Open != 0 {
		t.Fatalf("owner list after the answers = %+v, want no open request", result.Requests)
	}
}

// An option that names two options, a number out of range and a label that
// matches no option are refused, and nothing is sent.
func TestOwnerAnswerRefusesAnOptionItCannotResolve(t *testing.T) {
	payments := ownerListSession(t)
	base := filepath.Dir(payments)
	// The number 1 names the option "2" and the label names the option "1".
	numbers := ownerAnswerQuestion(t, payments, `{"decision":{"options":[{"label":"2"},{"label":"1"}],"blocking":true}}`)
	// The long s folds to s, as S does.
	folded := ownerAnswerQuestion(t, payments, `{"decision":{"options":[{"label":"s"},{"label":"ſ"}],"blocking":true}}`)
	keepOrDrop := ownerAnswerQuestion(t, payments, ownerAnswerKeepOrDrop)
	for _, c := range []struct{ id, option, err string }{
		{numbers, "1", `request ` + numbers + `: option "1" names more than one option: ["2" "1"]`},
		{folded, "S", `request ` + folded + `: option "S" names more than one option: ["s" "ſ"]`},
		{keepOrDrop, "3", "request " + keepOrDrop + ": option 3 is out of range: the question has 2 options"},
		{keepOrDrop, "0", "request " + keepOrDrop + ": option 0 is out of range: the question has 2 options"},
		{keepOrDrop, "Kee", "request " + keepOrDrop + `: option "Kee" matches no option label`},
	} {
		_, err := runOwnerAnswerForTest(t, base, c.id, c.option)
		if GetExitCode(err) != ExitUsage || err.Error() != c.err {
			t.Errorf("answer %q = %v (exit %d), want %q", c.option, err, GetExitCode(err), c.err)
		}
	}
	if got := ownerAnswersReceived(t, payments); len(got) != 0 {
		t.Fatalf("refused answers were sent: %q", got)
	}
	if result := runOwnerListJSON(t, base); result.Open != 3 {
		t.Fatalf("owner list = %d open, want 3", result.Open)
	}
}

// A second answer to a decision question reaches amq reply, which refuses
// it with its own text and refusal code, after a first answer from this
// command or from the phone.
func TestOwnerAnswerRefusesASecondDecisionAnswer(t *testing.T) {
	for _, phone := range []bool{false, true} {
		root, id, _ := decisionQuestionForTest(t)
		if phone {
			phoneAnswerForTest(t, root, id)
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

// A request its requester closed, a message to the owner that is not a
// request, and an unknown id are refused before anything is sent.
func TestOwnerAnswerRefusesAClosedOrUnknownRequest(t *testing.T) {
	payments := ownerListSession(t)
	base := filepath.Dir(payments)
	settled := ownerAnswerQuestion(t, payments, ownerAnswerKeepOrDrop)
	if _, _, err := captureEnvOutput(t, func() error {
		return runThreadSettle([]string{"--root", payments, "--me", "builder", "--owed-by", "user", "--older-than", "0"})
	}); err != nil {
		t.Fatal(err)
	}
	status := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "status", "--notify", "passive", "--body", "Noted.", "--json")["id"].(string)
	for _, c := range []struct {
		id, err string
		code    int
	}{
		{settled, "request " + settled + " is closed: it no longer waits on the owner", ExitUsage},
		{status, "no request " + status + " waits on the owner; amq owner list shows the open requests", ExitNotFound},
		{"2026-01-01T00-00-00.000Z_pid1_00000000", "no request 2026-01-01T00-00-00.000Z_pid1_00000000 waits on the owner; amq owner list shows the open requests", ExitNotFound},
	} {
		_, err := runOwnerAnswerForTest(t, base, c.id, "1")
		if GetExitCode(err) != c.code || err.Error() != c.err {
			t.Errorf("answer %s = %v (exit %d), want %q", c.id, err, GetExitCode(err), c.err)
		}
	}
	if got := ownerAnswersReceived(t, payments); len(got) != 0 {
		t.Fatalf("refused answers were sent: %q", got)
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

// A request that is not a question names the command that answers it.
func TestOwnerAnswerSendsOnlyQuestions(t *testing.T) {
	payments := ownerListSession(t)
	todo := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "todo", "--body", "Rotate the key.", "--json")["id"].(string)
	_, err := runOwnerAnswerForTest(t, filepath.Dir(payments), todo, "done")
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "use amq reply --me user --id "+todo) {
		t.Fatalf("answer to a todo = %v", err)
	}
	if got := mustReadDir(t, fsq.AgentInboxNew(payments, "builder")); len(got) != 0 {
		t.Fatalf("answer to a todo sent %d messages", len(got))
	}
}
