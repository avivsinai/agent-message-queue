package closedroot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzio"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
	"github.com/avivsinai/agent-message-queue/internal/remote/sender"
)

const (
	requestID = "11111111-1111-4111-8111-111111111111"
	mailRef   = "amqr1_nrxwgylmabwwc2lm"
)

var event = strings.Repeat("a", 64)

// queue returns an empty queue root and the binding store of this test.
func queue(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	t.Setenv(binding.EnvPath, filepath.Join(base, "home", "binding.json"))
	root := filepath.Join(base, "queue")
	must(t, fsq.EnsureRootDirs(root))
	must(t, fsq.EnsureAgentDirs(root, "builder"))
	return root
}

func inspect(t *testing.T, path string) (bool, error) {
	t.Helper()
	return InspectClosedRoot(openQueue(t, path))
}

func openQueue(t *testing.T, path string) *fsq.DeliveryRoot {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(path)
	must(t, err)
	root, err := fsq.OpenDeliveryRoot(path, identity)
	must(t, err)
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func put(t *testing.T, root, rel, data string, mode os.FileMode) {
	t.Helper()
	name := filepath.Join(root, filepath.FromSlash(rel))
	must(t, os.MkdirAll(filepath.Dir(name), 0o700))
	must(t, os.WriteFile(name, []byte(data), mode))
	must(t, os.Chmod(name, mode))
}

// The writers of the endpoint make these records, so a changed field name or
// file name fails here.

func request(t *testing.T, root string, states ...protocol.State) {
	t.Helper()
	store, err := requests.Open(filepath.Join(root, "extensions", "remote"))
	must(t, err)
	defer func() { must(t, store.Close()) }()
	rec := &requests.Record{Snapshot: protocol.Snapshot{Schema: protocol.SchemaRequest, RequestID: requestID, CreatorHost: "local",
		TargetID: "mail", Epoch: "e_1", Revision: 1, State: protocol.StateReceived, InputDigest: requests.Digest([]byte("x"))},
		Input: &protocol.SubmitInput{Text: "x"}}
	must(t, store.Create(rec))
	for _, state := range states {
		rec.Revision, rec.State, rec.NativeDispatches = rec.Revision+1, state, 1
		if state == protocol.StateCompleted {
			rec.Result = &protocol.Result{Text: "done"}
		}
		must(t, store.Update(rec))
	}
}

func published(t *testing.T, root string) {
	t.Helper()
	store, err := requests.Open(filepath.Join(root, "extensions", "remote"))
	must(t, err)
	defer func() { must(t, store.Close()) }()
	key := requests.Key{CreatorHost: "local", TargetID: "mail", RequestID: requestID}
	rec, _, err := store.Get(key)
	must(t, err)
	must(t, store.MarkPublished(key, rec.Revision))
}

func envelopeOf(t *testing.T, root string, sent bool) {
	t.Helper()
	spool, err := sender.Open(filepath.Join(root, "extensions", "remote"))
	must(t, err)
	until := protocol.FormatTime(time.Now().Add(time.Hour))
	must(t, spool.Create(&sender.Envelope{RequestID: requestID, CreatorHost: "local", TargetID: "mail", Epoch: "e_1", NotAfter: until, Destination: "ipc:state",
		Command: &protocol.Command{Schema: protocol.SchemaCommand, Op: protocol.OpRequestSubmit, RequestID: requestID, TargetID: "mail", Epoch: "e_1", NotAfter: until, Input: &protocol.SubmitInput{Text: "x"}}}))
	if sent {
		must(t, spool.MarkDispatched(sender.Key{CreatorHost: "local", RequestID: requestID}))
	}
}

func ledger(t *testing.T, root string) *buzzio.Ledger {
	t.Helper()
	l, err := buzzio.OpenLedger(filepath.Join(root, "extensions", "remote", "shares", "session-1"))
	must(t, err)
	return l
}

func command(t *testing.T, l *buzzio.Ledger) {
	t.Helper()
	_, _, err := l.Claim(buzzio.Claim{EventID: event, Command: json.RawMessage(`{}`)})
	must(t, err)
}

func prepared(t *testing.T, l *buzzio.Ledger) {
	t.Helper()
	_, err := l.Prepare("row", json.RawMessage(`{}`), buzzio.ShareBinding{})
	must(t, err)
}

// Everything that AMQ Remote writes and that is settled stays behind.
func TestSettledStateDoesNotStopAMove(t *testing.T) {
	root := queue(t)
	if used, err := inspect(t, root); used || err != nil {
		t.Fatalf("queue without AMQ Remote: used %v, %v", used, err)
	}
	request(t, root, protocol.StateDispatching, protocol.StateRunning, protocol.StateCompleted)
	published(t, root)
	envelopeOf(t, root, true)
	l := ledger(t, root)
	command(t, l)
	_, err := l.Settle(event, buzzio.Settlement{Op: "submit"})
	must(t, err)
	prepared(t, l)
	must(t, l.MarkAccepted("row", time.Now()))
	must(t, l.PutReceipt(buzzio.Receipt{RequestRef: "ref", RootEventID: event}))
	for _, name := range []string{
		"manifest.json", "manifest.json.lock", "adapters.json", "refusals.json", "relay-status.json", "up.log", "up.log.1", "up.log.lock",
		".selfupgrade.remote.json", ".selfupgrade.remote.lock", "keys/session-1/body.key", "keys/session-1/share.json", "keys/session-1/share.staged.json",
		"activity/session-1/" + event + ".seq", "link/store_id", "link/pages.json", "link/retired/link-0123456789abcdef", "link/work/link.json",
		"link/work/device.key", "link/work/local_key.json", "link/work/consent_keys.json", "link/work/consent_keys.json.lock", "link/work/grants.json",
		"link/work/status.json", "link/work/events_cursor.json", "mailbox/mail/" + mailRef + ".outcome.json", "mailbox/mail/" + mailRef + ".lock",
		".manifest.json.tmp-12", "keys/session-1/.body.key.tmp-3", "shares/session-1/buzz/outbox/.tmp-4",
		// Seen after a merge: the staging name got a process id and a random part.
		".manifest.json.tmp-1766620962143000000-4242-0123456789ab",
	} {
		put(t, root, "extensions/remote/"+name, "not a record", 0o600)
	}
	put(t, root, "extensions/remote/mailbox/mail/"+mailRef+".json", `{"acked":true}`, 0o600)
	put(t, root, "extensions/remote/mailbox/mail/"+mailRef+"a.json", `{"undelivered":"refused"}`, 0o600)
	put(t, root, "agents/builder/extensions/remote/replies/2026-12-24T07:49:18.535Z_reply_09ec4549_e7a7a4337517.json", `{"sent":true}`, 0o600)
	// Review: 0.296 answered its own mail. A stop in the middle left this row,
	// and no later start delivers it.
	put(t, root, "agents/remote/extensions/remote/replies/m1.json", `{"to":"remote","sent":false}`, 0o600)
	if used, err := inspect(t, root); !used || err != nil {
		t.Fatalf("settled state: used %v, %v", used, err)
	}
}

func TestOpenRemoteStateStopsAMove(t *testing.T) {
	const up = "run amq-remote up --root "
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, root string)
		path  string
		want  []string
	}{
		{"open request", func(t *testing.T, root string) {
			request(t, root, protocol.StateDispatching, protocol.StateRunning)
		}, "extensions/remote/v1/requests/local/mail__" + requestID + ".json", []string{"is running", up, "amq-remote cancel amqr1_", "stop amq-remote"}},
		{"uncertain request", func(t *testing.T, root string) {
			request(t, root, protocol.StateDispatching, protocol.StateUncertain)
			published(t, root)
		}, "extensions/remote/v1/requests/local/mail__" + requestID + ".json", []string{up, "amq-remote requests release amqr1_", "--yes"}},
		{"unpublished result", func(t *testing.T, root string) {
			request(t, root, protocol.StateDispatching, protocol.StateRunning, protocol.StateCompleted)
		}, "extensions/remote/v1/requests/local/mail__" + requestID + ".json", []string{"was not delivered", up}},
		{"unreadable request", func(t *testing.T, root string) {
			put(t, root, "extensions/remote/v1/requests/local/mail__"+requestID+".json", "{", 0o600)
		}, "extensions/remote/v1/requests/local/mail__" + requestID + ".json", []string{"cannot be read", "repair this file"}},
		// Review: a state that no version writes was printed as an open request.
		{"request in an unknown state", func(t *testing.T, root string) {
			put(t, root, "extensions/remote/v1/requests/local/mail__"+requestID+".json", `{"schema":"`+protocol.SchemaRequest+
				`","request_id":"`+requestID+`","creator_host":"local","target_id":"mail","revision":1,"state":"SENTINEL"}`, 0o600)
		}, "extensions/remote/v1/requests/local/mail__" + requestID + ".json", []string{"cannot be read", "repair this file"}},
		{"request of another name", func(t *testing.T, root string) {
			put(t, root, "extensions/remote/v1/requests/local/mail__"+requestID+".json", `{"schema":"`+protocol.SchemaRequest+
				`","request_id":"`+requestID+`","creator_host":"local","target_id":"SENTINEL","revision":1,"state":"running"}`, 0o600)
		}, "extensions/remote/v1/requests/local/mail__" + requestID + ".json", []string{"cannot be read", "repair this file or restore it from a copy"}},
		{"pending envelope", func(t *testing.T, root string) { envelopeOf(t, root, false) },
			"extensions/remote/sender/local__" + requestID + ".json", []string{"was not sent", up}},
		{"output without an OK", func(t *testing.T, root string) { prepared(t, ledger(t, root)) },
			"extensions/remote/shares/session-1/buzz/outbox/", []string{"did not accept", up, "attach the same session again"}},
		{"command without a settlement", func(t *testing.T, root string) { command(t, ledger(t, root)) },
			"extensions/remote/shares/session-1/buzz/ingress/" + event + ".json", []string{"has no result", up}},
		{"open mail journal", func(t *testing.T, root string) {
			put(t, root, "extensions/remote/mailbox/mail/"+mailRef+".json", `{"message_id":"m1"}`, 0o600)
		}, "extensions/remote/mailbox/mail/" + mailRef + ".json", []string{"was not collected", up}},
		{"owed reply", func(t *testing.T, root string) {
			put(t, root, "agents/remote/extensions/remote/replies/m1.json", `{"sent":false}`, 0o600)
		}, "agents/remote/extensions/remote/replies/m1.json", []string{"was not delivered", up}},
		// Review of PR #2959: without the handle, the printed command serves
		// another mailbox and the answer stays unsent.
		{"owed reply of another handle", func(t *testing.T, root string) {
			put(t, root, "agents/bot/extensions/remote/replies/m1.json", `{"sent":false}`, 0o600)
		}, "agents/bot/extensions/remote/replies/m1.json", []string{"run amq-remote up --me bot --root '"}},
		{"reply of another format", func(t *testing.T, root string) {
			put(t, root, "agents/builder/extensions/remote/replies/m1.json", `{}`, 0o600)
		}, "agents/builder/extensions/remote/replies/m1.json", []string{"cannot be read", "repair this file"}},
		{"unknown name", func(t *testing.T, root string) { put(t, root, "extensions/remote/link/work/other.json", "{}", 0o600) },
			"extensions/remote/link/work/other.json", []string{"does not write this path"}},
		{"unknown seat state", func(t *testing.T, root string) {
			put(t, root, "agents/builder/extensions/remote/other/x", "x", 0o600)
		}, "agents/builder/extensions/remote/other", []string{"does not write this path"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := queue(t)
			tc.write(t, root)
			_, err := inspect(t, root)
			if err == nil || !strings.Contains(err.Error(), tc.path) {
				t.Fatalf("refusal = %v, want the path %s", err, tc.path)
			}
			if strings.Contains(err.Error(), "SENTINEL") {
				t.Errorf("refusal prints text of a record: %v", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal = %v, want %q", err, want)
				}
			}
		})
	}
}

// A key is judged by its name, type and mode; its content is never read.
func TestSharedKeyStopsAMove(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no file mode bits")
	}
	root := queue(t)
	put(t, root, "extensions/remote/keys/session-1/body.key", "x", 0o644)
	if _, err := inspect(t, root); err == nil || !strings.Contains(err.Error(), "keys/session-1/body.key") || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("shared key: %v", err)
	}
	must(t, os.Chmod(filepath.Join(root, "extensions/remote/keys/session-1/body.key"), 0))
	if _, err := inspect(t, root); err != nil {
		t.Fatalf("a key that nobody can open: %v", err)
	}
}

// A machine agent that runs on another root serves this project without a
// writer lease here, so only the binding shows it.
func TestBindingStopsAMoveUntilDetach(t *testing.T) {
	root := queue(t)
	other := binding.Binding{Carrier: binding.CarrierMailbox, Name: "other", Root: t.TempDir(), Handle: "builder", Display: "other"}
	must(t, binding.WriteNamed(other))
	if used, err := inspect(t, root); used || err != nil {
		t.Fatalf("binding of another project: used %v, %v", used, err)
	}
	must(t, binding.WriteNamed(binding.Binding{Carrier: binding.CarrierMailbox, Name: "builder-queue", Root: root, Handle: "builder", Display: "builder"}))
	// Review: the automatic mailbox binding refused an idle Codex stop.
	must(t, CheckIdle(openQueue(t, root)))
	if _, err := inspect(t, root); err == nil || !strings.Contains(err.Error(), "amq-remote detach --name builder-queue") {
		t.Fatalf("binding of this project: %v", err)
	}
	_, _, err := binding.Detach(func(b binding.Binding) bool { return b.Name == "builder-queue" }, nil)
	must(t, err)
	if used, err := inspect(t, root); !used || err != nil {
		t.Fatalf("after detach: used %v, %v", used, err)
	}
	// Review: a binding that does not parse passed as no binding.
	for _, name := range []string{"bindings/broken.json", "binding.json"} {
		file := filepath.Join(filepath.Dir(root), "home", filepath.FromSlash(name))
		must(t, os.WriteFile(file, []byte(`{"root":"SENTINEL`), 0o600))
		if _, err := inspect(t, root); err == nil || !strings.Contains(err.Error(), file) || strings.Contains(err.Error(), "SENTINEL") {
			t.Fatalf("binding that cannot be read: %v", err)
		}
		must(t, os.Remove(file))
	}
}
