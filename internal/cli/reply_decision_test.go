package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/mailprompt"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const decisionContextForTest = `{"decision":{"options":[{"label":"yes"},{"label":"no"}],"blocking":true}}`

// decisionQuestionForTest sends one decision question from alpha to the owner
// and returns the root, the question id, and the owner's answer command.
func decisionQuestionForTest(t *testing.T, args ...string) (root, id string, answer func() (string, error)) {
	t.Helper()
	root = initializedSendMailboxRoot(t, "alpha", "beta", thread.HumanHandle)
	id = sendDecisionQuestionForTest(t, root, args...)
	return root, id, func() (string, error) {
		stdout, _, err := captureEnvOutput(t, func() error {
			return runReply([]string{"--root", root, "--me", thread.HumanHandle, "--id", id, "--body", "yes", "--json"})
		})
		return stdout, err
	}
}

func sendDecisionQuestionForTest(t *testing.T, root string, args ...string) string {
	t.Helper()
	args = append([]string{"--root", root, "--me", "alpha", "--to", thread.HumanHandle, "--kind", "question",
		"--thread", "p2p/alpha__user", "--context", decisionContextForTest, "--body", "choose", "--json"}, args...)
	return runSendJSONForTest(t, args...)["id"].(string)
}

// agent-message-queue-vpkr: a terminal or board answer after a phone answer
// reached the agent as a second decision.
func TestReplyRefusesSecondDecisionAnswer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phone bool // the phone gives the first answer
		read  bool // the agent has read it
	}{
		{name: "after a terminal answer"},
		{name: "after a phone answer", phone: true},
		{name: "after a phone answer that the agent has read", phone: true, read: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, id, answer := decisionQuestionForTest(t)
			if tc.phone {
				phoneAnswerForTest(t, root, "alpha", id)
			} else if _, err := answer(); err != nil {
				t.Fatalf("first answer: %v", err)
			}
			if tc.read {
				if _, _, err := captureEnvOutput(t, func() error { return runDrain([]string{"--root", root, "--me", "alpha"}) }); err != nil {
					t.Fatal(err)
				}
			}
			folders := []string{fsq.AgentInboxNew(root, "alpha"), fsq.AgentInboxCur(root, "alpha"), fsq.AgentOutboxSent(root, thread.HumanHandle)}
			count := func() (n int) {
				for _, dir := range folders {
					n += len(mustReadDir(t, dir))
				}
				return n
			}
			before := count()
			stdout, err := answer()
			if GetExitCode(err) != ExitUsage || err.Error() != "decision question "+id+" was already answered; to add to that answer, reply with --kind question" {
				t.Fatalf("second answer = %v (exit %d)", err, GetExitCode(err))
			}
			var report struct {
				ID        string
				InReplyTo string `json:"in_reply_to"`
				Refusal   struct{ Code string }
			}
			if err := json.Unmarshal([]byte(stdout), &report); err != nil || report.ID != "" || report.InReplyTo != id ||
				report.Refusal.Code != "decision_already_answered" {
				t.Fatalf("refusal = %q, %v", stdout, err)
			}
			if after := count(); after != before {
				t.Fatalf("the refused answer wrote mail: %d files, then %d", before, after)
			}
		})
	}
}

// phoneAnswerForTest publishes the answer as the phone does: into the
// requester's inbox only.
func phoneAnswerForTest(t *testing.T, root, requester, question string) {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	if err := mailprompt.Publish(deliveryRoot, id, now, mailprompt.Prompt{To: requester, From: thread.HumanHandle,
		Thread: "p2p/" + requester + "__" + thread.HumanHandle, Kind: format.KindAnswer, Refs: []string{question}, Body: "yes"}); err != nil {
		t.Fatal(err)
	}
}

// agent-message-queue-vpkr: a check over all mail refused first answers when
// unrelated mail was ambiguous, incomplete or unreadable.
func TestReplyDeliversFirstDecisionAnswer(t *testing.T) {
	status := func(t *testing.T, root, from, to string) {
		runSendJSONForTest(t, "--root", root, "--me", from, "--to", to, "--kind", "status", "--notify", "passive",
			"--thread", "p2p/alpha__user", "--body", "noted", "--json")
	}
	unreadable := func(t *testing.T, dir string) {
		id, err := format.NewMessageID(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id+".md"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		args []string
		mail func(t *testing.T, root, id string)
	}{
		{name: "two open questions and a status from the agent", mail: func(t *testing.T, root, _ string) {
			sendDecisionQuestionForTest(t, root)
			status(t, root, "alpha", thread.HumanHandle)
		}},
		{name: "two open questions and a status from the owner", mail: func(t *testing.T, root, _ string) {
			sendDecisionQuestionForTest(t, root)
			status(t, root, thread.HumanHandle, "alpha")
		}},
		{name: "question with a missing parent", args: []string{"--refs", "2000-01-01T00-00-00.000Z_pid1_missing"}},
		{name: "unreadable file in another mailbox", mail: func(t *testing.T, root, _ string) {
			unreadable(t, fsq.AgentInboxNew(root, "beta"))
		}},
		{name: "unreadable file in the owner's sent mail", mail: func(t *testing.T, root, _ string) {
			unreadable(t, fsq.AgentOutboxSent(root, thread.HumanHandle))
		}},
		{name: "reply lock not available", mail: func(t *testing.T, root, _ string) {
			if err := os.Mkdir(filepath.Join(root, "meta", "reply.lock"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "answer to another question", mail: func(t *testing.T, root, _ string) {
			other := sendDecisionQuestionForTest(t, root)
			if _, _, err := captureEnvOutput(t, func() error {
				return runReply([]string{"--root", root, "--me", thread.HumanHandle, "--id", other, "--body", "no"})
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "withdrawn question", mail: func(t *testing.T, root, _ string) {
			if _, _, err := captureEnvOutput(t, func() error {
				return runThread([]string{"settle", "--root", root, "--me", thread.HumanHandle, "--requester", "alpha",
					"--thread", "p2p/alpha__user", "--older-than", "0", "--reason", "retired"})
			}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, id, answer := decisionQuestionForTest(t, tc.args...)
			if tc.mail != nil {
				tc.mail(t, root, id)
			}
			stdout, err := answer()
			var report struct{ ID string }
			if err != nil || json.Unmarshal([]byte(stdout), &report) != nil {
				t.Fatalf("first answer = %q, %v", stdout, err)
			}
			if _, err := os.Stat(filepath.Join(fsq.AgentInboxNew(root, "alpha"), report.ID+".md")); err != nil {
				t.Fatalf("first answer was not delivered: %v", err)
			}
		})
	}
}
