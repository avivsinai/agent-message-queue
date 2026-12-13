package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

var peerTestAgents = []string{"team-lead", "team-coder", "team-consultant-1", "team-consultant-2", reservedHumanHandle}

func writePeerTestRules(t *testing.T, root string, peers config.SendPeers) {
	t.Helper()
	path := filepath.Join(root, "meta", "config.json")
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.SendPeers = peers
	if err := config.WriteConfig(path, cfg, true); err != nil {
		t.Fatal(err)
	}
}

func peerTestRules() config.SendPeers {
	return config.SendPeers{
		"team-consultant-1": {"team-lead"},
		"team-consultant-2": {"team-lead"},
	}
}

func setPeerSender(t *testing.T, root, sender string) {
	t.Helper()
	clearSendMailboxTestEnv(t)
	t.Setenv(envRoot, root)
	t.Setenv(envMe, sender)
}

func assertNoPeerDelivery(t *testing.T, root, sender, recipient string) {
	t.Helper()
	for _, path := range []string{filepath.Join(root, "agents", recipient, "inbox", "new"), filepath.Join(root, "agents", sender, "outbox", "sent")} {
		entries, err := os.ReadDir(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("refusal left a message in %s", path)
		}
	}
}

func TestSendPeersMatrix(t *testing.T) {
	for _, test := range []struct {
		name, pinned, sender, recipient string
		allow                           bool
	}{
		{name: "lead to consultant", pinned: "team-lead", sender: "team-lead", recipient: "team-consultant-1", allow: true},
		{name: "consultant to lead", pinned: "team-consultant-1", sender: "team-consultant-1", recipient: "team-lead", allow: true},
		{name: "owner to consultant", pinned: reservedHumanHandle, sender: reservedHumanHandle, recipient: "team-consultant-1", allow: true},
		{name: "coder to consultant", pinned: "team-coder", sender: "team-coder", recipient: "team-consultant-1"},
		{name: "consultant to coder", pinned: "team-consultant-1", sender: "team-consultant-1", recipient: "team-coder"},
		{name: "consultant to consultant", pinned: "team-consultant-1", sender: "team-consultant-1", recipient: "team-consultant-2"},
		{name: "spoofed lead", pinned: "team-coder", sender: "team-lead", recipient: "team-consultant-1"},
		{name: "pinned consultant claims unrestricted sender", pinned: "team-consultant-1", sender: "team-lead", recipient: "team-coder"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := initializedSendMailboxRoot(t, peerTestAgents...)
			writePeerTestRules(t, root, peerTestRules())
			setPeerSender(t, root, test.pinned)
			_, _, err := captureEnvOutput(t, func() error {
				return runSend([]string{"--root", root, "--me", test.sender, "--to", test.recipient, "--body", "peer test"})
			})
			if test.allow && err != nil {
				t.Fatalf("allowed send: %v", err)
			}
			if !test.allow {
				if err == nil || !strings.Contains(err.Error(), "send refused") {
					t.Fatalf("refusal error = %v", err)
				}
				assertNoPeerDelivery(t, root, test.sender, test.recipient)
			}
		})
	}
}

func TestSendPeersRosterErrorsFollowStrictMode(t *testing.T) {
	for _, strict := range []bool{true, false} {
		t.Run(map[bool]string{true: "strict", false: "warn"}[strict], func(t *testing.T) {
			root := initializedSendMailboxRoot(t, "alpha", "beta")
			if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte("not JSON"), 0o600); err != nil {
				t.Fatal(err)
			}
			identity, err := fsq.SnapshotDeliveryRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			queueFS, err := fsq.OpenDeliveryRoot(root, identity)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = queueFS.Close() }()
			queue := endpointQueueFor(queueFS, queueFS)
			_, stderr, err := captureEnvOutput(t, func() error {
				return checkEndpointRegistration(queue, endpointSender, strict, true, "alpha")
			})
			if strict && err == nil {
				t.Fatal("strict registration accepted an unreadable roster")
			}
			if !strict && (err != nil || !strings.Contains(stderr, "warning")) {
				t.Fatalf("non-strict registration: err=%v stderr=%q", err, stderr)
			}
			restricted, err := queue.decls.CheckSend("alpha", "beta")
			if restricted || err != nil {
				t.Fatalf("legacy roster error became a peer refusal: restricted=%v err=%v", restricted, err)
			}
		})
	}
}

func TestSendPeersInvalidRuleFailsInBothModes(t *testing.T) {
	for _, strict := range []bool{true, false} {
		root := initializedSendMailboxRoot(t, "alpha", "beta")
		content := `{"version":1,"agents":["alpha","beta"],"send_peers":{"beta":[]}}`
		if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		setPeerSender(t, root, "alpha")
		args := []string{"--root", root, "--me", "alpha", "--to", "beta", "--body", "invalid"}
		if strict {
			args = append(args, "--strict")
		}
		_, _, err := captureEnvOutput(t, func() error { return runSend(args) })
		if err == nil || !strings.Contains(err.Error(), "invalid send_peers") {
			t.Fatalf("strict=%v error = %v", strict, err)
		}
		assertNoPeerDelivery(t, root, "alpha", "beta")
	}
}

func TestThreadSettleSendPeersRefusesBeforeDelivery(t *testing.T) {
	root, openers := buildSettleFixture(t)
	configureSendTestRoot(t, root, "alpha", "beta")
	writePeerTestRules(t, root, config.SendPeers{"beta": {"team-lead"}})
	setPeerSender(t, root, "alpha")
	before, err := filepath.Glob(filepath.Join(root, "agents", "beta", "inbox", "new", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = captureEnvOutput(t, func() error {
		return runThread([]string{"settle", "--root", root, "--me", "alpha", "--older-than", "24h", "--json"})
	})
	if err == nil || !strings.Contains(err.Error(), "send refused") {
		t.Fatalf("settlement refusal = %v", err)
	}
	after, err := filepath.Glob(filepath.Join(root, "agents", "beta", "inbox", "new", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) || len(before) != len(openers) {
		t.Fatalf("settlement changed inbox: before=%d after=%d", len(before), len(after))
	}
}

func TestReplySendPeers(t *testing.T) {
	t.Run("consultant replies to lead", func(t *testing.T) {
		root := initializedSendMailboxRoot(t, peerTestAgents...)
		writePeerTestRules(t, root, peerTestRules())
		setPeerSender(t, root, "team-lead")
		id := runSendJSONForTest(t, "--root", root, "--me", "team-lead", "--to", "team-consultant-1", "--body", "question", "--json")["id"].(string)
		setPeerSender(t, root, "team-consultant-1")
		if _, _, err := captureEnvOutput(t, func() error {
			return runReply([]string{"--root", root, "--me", "team-consultant-1", "--id", id, "--body", "answer"})
		}); err != nil {
			t.Fatalf("allowed reply: %v", err)
		}
	})
	t.Run("coder cannot reply to consultant", func(t *testing.T) {
		root := initializedSendMailboxRoot(t, peerTestAgents...)
		setPeerSender(t, root, "team-consultant-1")
		id := runSendJSONForTest(t, "--root", root, "--me", "team-consultant-1", "--to", "team-coder", "--body", "legacy question", "--json")["id"].(string)
		writePeerTestRules(t, root, peerTestRules())
		setPeerSender(t, root, "team-coder")
		_, _, err := captureEnvOutput(t, func() error {
			return runReply([]string{"--root", root, "--me", "team-coder", "--id", id, "--body", "refused answer"})
		})
		if err == nil || !strings.Contains(err.Error(), "send refused") {
			t.Fatalf("reply refusal = %v", err)
		}
		assertNoPeerDelivery(t, root, "team-coder", "team-consultant-1")
	})
}
