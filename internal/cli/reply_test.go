package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/mailbox"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/registry"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
)

// Regression (sh3, installed 0.111.0): mailbox requests created their
// carrier inbox without registering it, so a real strict reply refused it.
func TestReplyStrictCompletesMailboxRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		origin map[string]string
	}{
		{name: "local"},
		{name: "buzz", origin: map[string]string{"carrier": "buzz", "event": "event", "channel": "channel"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeKnownAgentsConfig(t, root, []string{"remote", "worker"})
			if err := fsq.EnsureAgentDirs(root, "worker"); err != nil {
				t.Fatal(err)
			}
			attachment, err := mailbox.Factory(context.Background(), registry.FactoryConfig{
				Root: root, Target: "mail", Me: "remote", Config: json.RawMessage(`{"handle":"worker"}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			key := requests.Key{CreatorHost: "local", TargetID: "mail", RequestID: "11111111-1111-4111-8111-111111111111"}
			admission, err := attachment.Submit(core.BoundRequest{
				Key: key, Epoch: attachment.Inspect().Epoch, Input: protocol.SubmitInput{Text: "do the work"},
				NotAfter: protocol.FormatTime(time.Now().Add(time.Minute)), Origin: tc.origin,
			})
			if err != nil || !admission.Admitted {
				t.Fatalf("Submit = %+v, %v", admission, err)
			}
			_, stderr, err := captureEnvOutput(t, func() error {
				return runReply([]string{"--root", root, "--ignore-session-pin", "--me", "worker", "--id", admission.RunID, "--body", "work complete", "--strict", "--json"})
			})
			if err != nil || stderr != "" {
				t.Fatalf("strict reply: %v; stderr=%s", err, stderr)
			}
			evidence, err := attachment.Lookup(key, "")
			if err != nil || evidence.State != protocol.StateCompleted || evidence.Result == nil || evidence.Result.Text != "work complete" {
				t.Fatalf("Lookup = %+v, %v; want completed reply", evidence, err)
			}
		})
	}
}

func TestReplyOwnerHandleNeedsAnUnpinnedTerminal(t *testing.T) {
	for _, tc := range []struct {
		name, actor, wantText string
		ignorePin             bool
		wantRefusal           bool
	}{
		{name: "plain terminal"},
		{name: "owner terminal", actor: reservedHumanHandle},
		{name: "seat terminal", actor: "alpha", wantRefusal: true},
		{name: "malformed seat pin fails closed", actor: "Alpha", wantRefusal: true, wantText: "malformed AM_ME"},
		{name: "session pin override does not bypass", actor: "alpha", ignorePin: true, wantRefusal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			root := t.TempDir()
			if err := runInit([]string{"--root", root, "--agents", "alpha," + reservedHumanHandle}); err != nil {
				t.Fatal(err)
			}
			sent := runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", reservedHumanHandle, "--kind", "question", "--body", "Choose", "--json")
			t.Setenv(envRoot, root)
			if tc.actor == "" {
				setOptionalEnv(t, envMe, "", false)
			} else {
				t.Setenv(envMe, tc.actor)
			}
			args := []string{"--root", root, "--me", reservedHumanHandle, "--id", sent["id"].(string), "--kind", "answer", "--body", "Yes"}
			if tc.ignorePin {
				args = append(args, "--ignore-session-pin")
			}
			err := runReply(args)
			if tc.wantRefusal {
				wantText := tc.wantText
				if wantText == "" {
					wantText = "unpinned owner terminal"
				}
				if err == nil || GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), wantText) {
					t.Fatalf("reply error = %v (exit %d), want owner-seat context mismatch containing %q", err, GetExitCode(err), wantText)
				}
				assertNoOwnerOutboxMessages(t, root)
				return
			}
			if err != nil {
				t.Fatalf("owner reply failed: %v", err)
			}
		})
	}
}

func TestOwnerAnswerStatesItsProof(t *testing.T) {
	for _, tc := range []struct{ name, context, want string }{
		{name: "terminal", want: "map[proof:terminal surface:terminal]"},
		{name: "board", context: `{"owner_proof":{"surface":"board","proof":"passkey"}}`, want: "map[proof:passkey surface:board]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			root := t.TempDir()
			if err := runInit([]string{"--root", root, "--agents", "alpha," + reservedHumanHandle}); err != nil {
				t.Fatal(err)
			}
			sent := runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", reservedHumanHandle, "--kind", "question", "--body", "Choose", "--json")
			setOptionalEnv(t, envMe, "", false)
			if err := runReply([]string{"--root", root, "--me", reservedHumanHandle, "--id", sent["id"].(string), "--body", "Yes", "--context", tc.context}); err != nil {
				t.Fatal(err)
			}
			answers, err := filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, "alpha"), "*.md"))
			if err != nil || len(answers) != 1 {
				t.Fatalf("answers = %v, %v", answers, err)
			}
			answer, err := format.ReadMessageFile(answers[0])
			if err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprint(answer.Header.Context["owner_proof"]); got != tc.want {
				t.Fatalf("owner_proof = %s, want %s", got, tc.want)
			}
		})
	}
}

// An exact option label is not an agent-session exception.
func TestReplyOwnerProofRejectsAgentSessionIncludingOptionLabel(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := t.TempDir()
	if err := runInit([]string{"--root", root, "--agents", "alpha," + reservedHumanHandle}); err != nil {
		t.Fatal(err)
	}
	sent := runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", reservedHumanHandle,
		"--kind", "question", "--body", "Choose", "--context", `{"decision":{"options":[{"label":"Yes"},{"label":"No"}],"blocking":false}}`, "--json")
	t.Setenv(envRoot, root)
	for _, marker := range ownerProofAgentMarkers() {
		t.Run(marker, func(t *testing.T) {
			setOptionalEnv(t, envMe, "", false)
			t.Setenv(marker, "plain-agent-session")
			err := runReply([]string{"--root", root, "--me", reservedHumanHandle, "--id", sent["id"].(string), "--body", "Yes", "--json"})
			if err == nil || GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "outside an agent session") {
				t.Fatalf("agent reply error = %v (exit %d)", err, GetExitCode(err))
			}
			assertNoOwnerOutboxMessages(t, root)
		})
	}
	setOptionalEnv(t, envMe, "", false)
	if err := runReply([]string{"--root", root, "--me", reservedHumanHandle, "--id", sent["id"].(string), "--body", "Yes", "--json"}); err != nil {
		t.Fatalf("owner terminal option reply failed: %v", err)
	}
}

func TestReply_Basic(t *testing.T) {
	root := t.TempDir()
	alice := "alice"
	bob := "bob"

	// Initialize mailboxes
	for _, agent := range []string{alice, bob} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatalf("EnsureAgentDirs: %v", err)
		}
	}

	// Create an original message from Bob to Alice
	now := time.Now()
	originalID, _ := format.NewMessageID(now)
	originalMsg := format.Message{
		Header: format.Header{
			Schema:   format.CurrentSchema,
			ID:       originalID,
			From:     bob,
			To:       []string{alice},
			Thread:   "p2p/alice__bob",
			Subject:  "Question about code",
			Created:  now.UTC().Format(time.RFC3339Nano),
			Priority: format.PriorityNormal,
			Notify:   format.NotifyPassive,
			Kind:     format.KindQuestion,
		},
		Body: "How does the parser work?",
	}
	data, _ := originalMsg.Marshal()
	filename := originalID + ".md"
	if _, err := deliverToInboxesForTest(t, root, []string{alice}, filename, data); err != nil {
		t.Fatalf("DeliverToInboxes: %v", err)
	}

	// Alice replies
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	err := runReply([]string{
		"--me", alice,
		"--root", root,
		"--id", originalID,
		"--body", "It parses JSON frontmatter.",
		"--json",
	})

	_ = w.Close()
	os.Stdout = oldStdout

	if err != nil {
		t.Fatalf("runReply: %v", err)
	}

	// Parse output
	var buf [4096]byte
	n, _ := r.Read(buf[:])
	output := string(buf[:n])

	var result map[string]any
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("parse output: %v\noutput: %s", err, output)
	}

	// Verify reply metadata
	toSlice, ok := result["to"].([]any)
	if !ok || len(toSlice) != 1 || toSlice[0] != bob {
		t.Errorf("expected to=[bob], got %v", result["to"])
	}
	if result["thread"] != "p2p/alice__bob" {
		t.Errorf("expected thread=p2p/alice__bob, got %v", result["thread"])
	}
	if result["in_reply_to"] != originalID {
		t.Errorf("expected in_reply_to=%s, got %v", originalID, result["in_reply_to"])
	}
	subject := result["subject"].(string)
	if !strings.HasPrefix(subject, "Re:") {
		t.Errorf("expected subject to start with 'Re:', got %s", subject)
	}

	// Verify message delivered to Bob
	bobInbox := fsq.AgentInboxNew(root, bob)
	entries, _ := os.ReadDir(bobInbox)
	if len(entries) != 1 {
		t.Errorf("expected 1 message in Bob's inbox, got %d", len(entries))
	}

	// Read the reply message
	if len(entries) > 0 {
		replyPath := filepath.Join(bobInbox, entries[0].Name())
		replyMsg, err := format.ReadMessageFile(replyPath)
		if err != nil {
			t.Fatalf("read reply: %v", err)
		}

		if replyMsg.Header.Notify != "" {
			t.Errorf("reply inherited notification intent %q", replyMsg.Header.Notify)
		}

		// Verify refs contains original ID
		if len(replyMsg.Header.Refs) != 1 || replyMsg.Header.Refs[0] != originalID {
			t.Errorf("expected refs=[%s], got %v", originalID, replyMsg.Header.Refs)
		}

		// Verify kind auto-set to answer for question
		if replyMsg.Header.Kind != format.KindAnswer {
			t.Errorf("expected kind=answer (auto-set from question), got %s", replyMsg.Header.Kind)
		}
	}
}

// A bare reply to a todo is an implicit status update; without --notify it is
// now refused before any delivery rather than warned about.
func TestReply_TodoDefaultsToStatus(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"alice", "bob"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatalf("EnsureAgentDirs: %v", err)
		}
	}
	now := time.Now()
	originalID, _ := format.NewMessageID(now)
	original := format.Message{
		Header: format.Header{
			Schema: format.CurrentSchema, ID: originalID, From: "bob", To: []string{"alice"},
			Thread: "p2p/alice__bob", Subject: "Do it", Created: now.UTC().Format(time.RFC3339Nano),
			Priority: format.PriorityNormal, Kind: format.KindTodo,
		},
		Body: "please",
	}
	data, _ := original.Marshal()
	if _, err := deliverToInboxesForTest(t, root, []string{"alice"}, originalID+".md", data); err != nil {
		t.Fatalf("DeliverToInboxes: %v", err)
	}
	_, _, err := captureEnvOutput(t, func() error {
		return runReply([]string{"--me", "alice", "--root", root, "--id", originalID, "--body", "started", "--json"})
	})
	if err == nil {
		t.Fatal("implicit status reply without --notify delivered; want refusal")
	}
	if !strings.Contains(err.Error(), statusNotifyRefusal) {
		t.Fatalf("error = %v, want refusal %q", err, statusNotifyRefusal)
	}
	entries, _ := os.ReadDir(fsq.AgentInboxNew(root, "bob"))
	if len(entries) != 0 {
		t.Fatalf("bob inbox has %d messages, want none (refused before delivery)", len(entries))
	}
}

// A progress reply does not close a todo; the sender sees the close form on
// stderr after delivery, and a closing reply prints nothing.
func TestReplyToTodoWarnsAProgressReplyClosesNothing(t *testing.T) {
	for _, tc := range []struct {
		name               string
		args               []string
		wantLine           bool
		wantWake           bool
		wantGenericWarning bool
	}{
		{name: "progress reply", args: []string{"--kind", "status", "--notify", "wake", "--body", "working on it"}, wantLine: true},
		{name: "non-closing label on any kind", args: []string{"--kind", "status", "--labels", "superseded", "--notify", "wake", "--body", "later handled elsewhere"}, wantLine: true, wantGenericWarning: true},
		{name: "closing reply", args: []string{"--kind", "status", "--labels", "done", "--notify", "passive", "--body", "done"}, wantLine: false},
		// Peer's 9x8o recut finding: an urgent completion must remain wake,
		// not become the illegal urgent-plus-passive envelope.
		{name: "urgent closing reply", args: []string{"--kind", "status", "--labels", "done", "--priority", "urgent", "--notify", "wake", "--body", "done"}, wantWake: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, agent := range []string{"alice", "bob"} {
				if err := fsq.EnsureAgentDirs(root, agent); err != nil {
					t.Fatalf("EnsureAgentDirs: %v", err)
				}
			}
			now := time.Now()
			originalID, _ := format.NewMessageID(now)
			original := format.Message{
				Header: format.Header{
					Schema: format.CurrentSchema, ID: originalID, From: "bob", To: []string{"alice"},
					Thread: "p2p/alice__bob", Subject: "Do it", Created: now.UTC().Format(time.RFC3339Nano),
					Priority: format.PriorityNormal, Kind: format.KindTodo,
				},
				Body: "please",
			}
			data, _ := original.Marshal()
			if _, err := deliverToInboxesForTest(t, root, []string{"alice"}, originalID+".md", data); err != nil {
				t.Fatalf("DeliverToInboxes: %v", err)
			}
			_, stderr, err := captureEnvOutput(t, func() error {
				args := append([]string{"--me", "alice", "--root", root, "--id", originalID, "--json"}, tc.args...)
				return runReply(args)
			})

			if err != nil {
				t.Fatalf("runReply: %v", err)
			}
			want := "Progress reply sent. When the requested work is complete, reply to " + originalID + " with --kind status --labels done --notify wake."
			if tc.wantGenericWarning {
				want = "this reply does not close " + originalID + "; closing labels: done, merged, closed, wontfix"
			}
			if tc.wantLine && !strings.Contains(stderr, want) {
				t.Fatalf("stderr = %q, want %q", stderr, want)
			}
			if !tc.wantLine && stderr != "" {
				t.Fatalf("stderr = %q, want none", stderr)
			}
			entries, err := os.ReadDir(fsq.AgentInboxNew(root, "bob"))
			if err != nil || len(entries) != 1 {
				t.Fatalf("actual delivered reply: %d, %v", len(entries), err)
			}
			reply, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "bob"), entries[0].Name()))
			if err != nil {
				t.Fatal(err)
			}
			// An explicit wake stays wake; urgent is normal urgent wake, not
			// an explicit passive header. Ordinary completed work is passive.
			passive := reply.Header.Notify == format.NotifyPassive
			if passive != (!tc.wantLine && !tc.wantWake) {
				t.Fatalf("ordinary done reply passive; urgent done reply wake and progress wake: notify=%q args=%v", reply.Header.Notify, tc.args)
			}
			if tc.wantWake && reply.Header.Priority != format.PriorityUrgent {
				t.Fatalf("urgent done reply priority = %q", reply.Header.Priority)
			}
		})
	}
}

func TestReplyWarnsOnlyWithOwnerClosingLabels(t *testing.T) {
	for _, tc := range []struct {
		name, openerKind, forwardKind, labels, wantWarning string
	}{
		{name: "review nonclosing label", openerKind: format.KindReviewRequest, forwardKind: format.KindStatus, labels: "superseded", wantWarning: "done, merged, closed"},
		{name: "question nonclosing label", openerKind: format.KindQuestion, forwardKind: format.KindStatus, labels: "superseded", wantWarning: "done, closed"},
		{name: "question terminal opener", openerKind: format.KindQuestion, forwardKind: format.KindStatus, labels: "done"},
		{name: "review terminal opener", openerKind: format.KindReviewRequest, forwardKind: format.KindStatus, labels: "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, agent := range []string{"alice", "bob"} {
				if err := fsq.EnsureAgentDirs(root, agent); err != nil {
					t.Fatal(err)
				}
			}
			id, err := format.NewMessageID(time.Now())
			if err != nil {
				t.Fatal(err)
			}
			original := format.Message{Header: format.Header{
				Schema: format.CurrentSchema, ID: id, From: "bob", To: []string{"alice"},
				Thread: "p2p/alice__bob", Subject: "request", Created: time.Now().UTC().Format(time.RFC3339Nano),
				Kind: tc.openerKind, Labels: []string{tc.labels}, Priority: format.PriorityNormal,
			}, Body: "requested work"}
			raw, err := original.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := deliverToInboxesForTest(t, root, []string{"alice"}, id+".md", raw); err != nil {
				t.Fatal(err)
			}
			_, stderr, err := captureEnvOutput(t, func() error {
				return runReply([]string{"--root", root, "--me", "alice", "--id", id, "--kind", tc.forwardKind, "--labels", "superseded", "--notify", "passive", "--body", "superseded by other work"})
			})
			if err != nil {
				t.Fatalf("actual reply failed: %v; stderr=%q", err, stderr)
			}
			if tc.wantWarning == "" {
				if stderr != "" {
					t.Fatalf("terminal opener unexpectedly got a close warning: %q", stderr)
				}
				return
			}
			want := "this reply does not close " + id + "; closing labels: " + tc.wantWarning + "\n"
			if stderr != want {
				t.Fatalf("warning = %q; want only actual owner labels %q", stderr, want)
			}
		})
	}
}
