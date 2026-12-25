package amqio

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

// Regression (agent-message-queue-6rc2): the live check of a project move
// found answers with ':' in the file name, which amq-zap refuses. A repeated
// send must stay one mail, also when the version with the old names sent the
// first copy and its reader already has it.
func TestReplyNameHoldsNoColonAndARepeatedSendStaysOneMail(t *testing.T) {
	const created = "2026-12-24T07:49:18.535Z"
	snap := protocol.Snapshot{State: protocol.StateCompleted, Epoch: "e_1", Revision: 3, RequestRef: "ref-1", ObservedAt: created}
	origin := map[string]string{"from": "codex"}
	for _, tt := range []struct {
		path, oldName string // oldName is what v0.296.0 wrote for this input
		send          func(c *Carrier, root *fsq.DeliveryRoot) error
	}{
		{"publish", "2026-12-24T07:49:18.535Z_publish_rev3_9ebcefdf.md", func(c *Carrier, root *fsq.DeliveryRoot) error {
			return c.replyWith(root, origin, "publish", snap, nil)
		}},
		{"recovery", "2026-12-24T07:49:18.535Z_reply_f41e12c4_f358000ffbdc.md", func(c *Carrier, root *fsq.DeliveryRoot) error {
			return c.replyWithRecovery(root, origin, "recover", snap, nil, "cmd-1", created)
		}},
		{"answer", "2026-12-24T07:49:18.535Z_reply_f41e12c4_f358000ffbdc.md", func(c *Carrier, root *fsq.DeliveryRoot) error {
			return c.answer(root, origin, "cmd-1", created, snap, nil)
		}},
	} {
		t.Run(tt.path, func(t *testing.T) {
			base := t.TempDir()
			for _, h := range []string{"codex", DefaultHandle} {
				if err := fsq.EnsureAgentDirs(base, h); err != nil {
					t.Fatal(err)
				}
			}
			root := mustOpenDeliveryRoot(t, base)
			carrier := &Carrier{root: base, me: DefaultHandle, now: time.Now}
			inboxNew, inboxCur := fsq.AgentInboxNew(base, "codex"), fsq.AgentInboxCur(base, "codex")
			resend := func(when string, want int) []os.DirEntry {
				t.Helper()
				if err := tt.send(carrier, root); err != nil {
					t.Fatalf("%s: %v", when, err)
				}
				mail, err := os.ReadDir(inboxNew)
				if err != nil || len(mail) != want {
					t.Fatalf("%s: %d unread mails, want %d (err %v)", when, len(mail), want, err)
				}
				return mail
			}
			name := resend("first send", 1)[0].Name()
			if _, ok := fsq.IDTime(name); !ok || strings.Contains(name, ":") {
				t.Fatalf("name %q does not start with the stamp of a message id", name)
			}
			resend("second send", 1)
			if err := os.Rename(filepath.Join(inboxNew, name), filepath.Join(inboxCur, name)); err != nil {
				t.Fatal(err)
			}
			resend("copy is read", 0)

			if runtime.GOOS == "windows" {
				return // no file there can have an old name
			}
			if err := os.Rename(filepath.Join(inboxCur, name), filepath.Join(inboxNew, tt.oldName)); err != nil {
				t.Fatal(err)
			}
			resend("old copy is unread", 1)
			if err := os.Rename(filepath.Join(inboxNew, tt.oldName), filepath.Join(inboxCur, tt.oldName)); err != nil {
				t.Fatal(err)
			}
			resend("old copy is read", 0)
		})
	}
}

// Regression (review of agent-message-queue-6rc2): the reply ledger keeps the
// name that the older version gave an answer. After a stop between the delivery
// and the mark, the answer came again although its reader already had it.
func TestStoredAnswerUnderItsOldNameIsNotSentAgainAfterItWasRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a file name cannot hold ':'")
	}
	base := t.TempDir()
	for _, h := range []string{"codex", DefaultHandle} {
		if err := fsq.EnsureAgentDirs(base, h); err != nil {
			t.Fatal(err)
		}
	}
	root := mustOpenDeliveryRoot(t, base)
	carrier := &Carrier{root: base, me: DefaultHandle, now: time.Now}
	const id = "2026-12-24T07:49:18.535Z_reply_f41e12c4_f358000ffbdc"
	inboxNew, inboxCur := fsq.AgentInboxNew(base, "codex"), fsq.AgentInboxCur(base, "codex")
	if err := os.WriteFile(filepath.Join(inboxCur, id+".md"), []byte("answer"), 0o600); err != nil {
		t.Fatal(err)
	}
	led := &replyRecord{ID: id, To: "codex", Data: []byte("answer")}
	if err := carrier.deliverLedgered(root, map[string]string{"from": "codex"}, "cmd-1", led); err != nil {
		t.Fatal(err)
	}
	mail, err := os.ReadDir(inboxNew)
	if err != nil || len(mail) != 0 || !led.Sent {
		t.Fatalf("%d unread mails and sent=%v, want none and true (err %v)", len(mail), led.Sent, err)
	}
}
