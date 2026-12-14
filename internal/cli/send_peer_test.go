package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

var peerTestAgents = []string{"team-lead", "team-coder", "team-consultant-1", "team-consultant-2", reservedHumanHandle, thread.BuzzCarrierHandle, thread.RemoteCarrierHandle}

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
		{name: "unpinned carrier claim", sender: thread.BuzzCarrierHandle, recipient: "team-consultant-1"},
		{name: "pinned coder claims carrier", pinned: "team-coder", sender: thread.BuzzCarrierHandle, recipient: "team-consultant-1"},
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

func TestSendPeersRestrictedSenderRequiresPin(t *testing.T) {
	root := initializedSendMailboxRoot(t, peerTestAgents...)
	writePeerTestRules(t, root, peerTestRules())
	setPeerSender(t, root, "team-consultant-1")
	t.Setenv(envMe, "")
	_, _, err := captureEnvOutput(t, func() error {
		return runSend([]string{"--root", root, "--me", "team-consultant-1", "--to", "team-lead", "--body", "no pin"})
	})
	if err == nil || !strings.Contains(err.Error(), "has no pinned identity") {
		t.Fatalf("missing pin error = %v", err)
	}
	assertNoPeerDelivery(t, root, "team-consultant-1", "team-lead")
}

func TestSendPeersIgnoresLegacyRosterErrors(t *testing.T) {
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
	restricted, err := queue.decls.CheckSend("alpha", "beta")
	if restricted || err != nil {
		t.Fatalf("legacy roster error became a peer refusal: restricted=%v err=%v", restricted, err)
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

func TestSendPeersChecksRecipientProjectRules(t *testing.T) {
	for _, test := range []struct {
		name, sender, recipient, peer string
	}{
		{name: "recipient-only rule", sender: "alice", recipient: "bob", peer: "target-lead"},
		{name: "same-named lead in another project", sender: "collab-lead", recipient: "collab-consultant-1", peer: "collab-lead"},
		{name: "same-named consultant in another project", sender: "collab-consultant-1", recipient: "collab-consultant-1", peer: "collab-lead"},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace := t.TempDir()
			sourceDir := filepath.Join(workspace, "source")
			targetDir := filepath.Join(workspace, "target")
			sourceRoot := filepath.Join(sourceDir, ".agent-mail")
			targetRoot := filepath.Join(targetDir, ".agent-mail")
			for _, root := range []string{sourceRoot, targetRoot} {
				if err := fsq.EnsureRootDirs(root); err != nil {
					t.Fatal(err)
				}
			}
			if err := fsq.EnsureAgentDirs(sourceRoot, test.sender); err != nil {
				t.Fatal(err)
			}
			for _, agent := range []string{test.recipient, test.peer} {
				if err := fsq.EnsureAgentDirs(targetRoot, agent); err != nil {
					t.Fatal(err)
				}
			}
			configureSendTestRoot(t, sourceRoot, test.sender)
			configureSendTestRoot(t, targetRoot, test.recipient, test.peer)
			writePeerTestRules(t, targetRoot, config.SendPeers{test.recipient: {test.peer}})
			for dir, value := range map[string]map[string]any{
				sourceDir: {"root": ".agent-mail", "project": "source", "peers": map[string]string{"target": targetRoot}},
				targetDir: {"root": ".agent-mail", "project": "target", "peers": map[string]string{"source": sourceRoot}},
			} {
				data, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, ".amqrc"), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			setPeerSender(t, sourceRoot, test.sender)
			_, _, err := captureEnvOutput(t, func() error {
				return runSend([]string{"--root", sourceRoot, "--me", test.sender, "--to", test.recipient, "--project", "target", "--body", "recipient rule"})
			})
			if err == nil || !strings.Contains(err.Error(), "send refused") {
				t.Fatalf("cross-project rule error = %v", err)
			}
			for _, path := range []string{fsq.AgentInboxNew(targetRoot, test.recipient), fsq.AgentOutboxSent(sourceRoot, test.sender)} {
				entries, readErr := os.ReadDir(path)
				if readErr != nil || len(entries) != 0 {
					t.Fatalf("refusal wrote to %s: entries=%d err=%v", path, len(entries), readErr)
				}
			}
		})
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

func TestThreadSettleSendPeersDryRunRefuses(t *testing.T) {
	root, _ := buildSettleFixture(t)
	configureSendTestRoot(t, root, "alpha", "beta")
	writePeerTestRules(t, root, config.SendPeers{"beta": {"team-lead"}})
	setPeerSender(t, root, "alpha")
	before, err := os.ReadDir(fsq.AgentInboxNew(root, "beta"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = captureEnvOutput(t, func() error {
		return runThread([]string{"settle", "--root", root, "--me", "alpha", "--older-than", "24h", "--dry-run"})
	})
	if err == nil || !strings.Contains(err.Error(), "send refused") {
		t.Fatalf("dry-run settlement refusal = %v", err)
	}
	after, readErr := os.ReadDir(fsq.AgentInboxNew(root, "beta"))
	if readErr != nil || len(after) != len(before) {
		t.Fatalf("dry-run changed inbox: before=%d after=%d err=%v", len(before), len(after), readErr)
	}
}

func TestThreadSettleSendPeersPreflightsEveryOwner(t *testing.T) {
	root, _ := buildOwnerWithdrawalFixture(t)
	configureSendTestRoot(t, root, "alpha", "beta", "gamma", reservedHumanHandle)
	writePeerTestRules(t, root, config.SendPeers{"gamma": {"team-lead"}})
	setPeerSender(t, root, "alpha")
	inboxes := []string{fsq.AgentInboxNew(root, "beta"), fsq.AgentInboxNew(root, "gamma")}
	before := make([]int, len(inboxes))
	for i, path := range inboxes {
		entries, err := os.ReadDir(path)
		if err != nil {
			t.Fatal(err)
		}
		before[i] = len(entries)
	}
	_, _, err := captureEnvOutput(t, func() error {
		return runThread([]string{"settle", "--root", root, "--me", "alpha", "--older-than", "0", "--json"})
	})
	if err == nil || !strings.Contains(err.Error(), "send refused") {
		t.Fatalf("multi-owner settlement refusal = %v", err)
	}
	for i, path := range inboxes {
		entries, readErr := os.ReadDir(path)
		if readErr != nil || len(entries) != before[i] {
			t.Fatalf("settlement changed %s: before=%d after=%d err=%v", path, before[i], len(entries), readErr)
		}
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
	t.Run("consultant replies to owner carrier", func(t *testing.T) {
		root := initializedSendMailboxRoot(t, peerTestAgents...)
		setPeerSender(t, root, thread.BuzzCarrierHandle)
		id := runSendJSONForTest(t, "--root", root, "--me", thread.BuzzCarrierHandle, "--to", "team-consultant-1", "--body", "owner question", "--json")["id"].(string)
		writePeerTestRules(t, root, peerTestRules())
		setPeerSender(t, root, "team-consultant-1")
		if _, _, err := captureEnvOutput(t, func() error {
			return runReply([]string{"--root", root, "--me", "team-consultant-1", "--id", id, "--body", "owner answer"})
		}); err != nil {
			t.Fatalf("owner-carrier reply: %v", err)
		}
		entries, err := os.ReadDir(fsq.AgentInboxNew(root, thread.BuzzCarrierHandle))
		if err != nil || len(entries) != 1 {
			t.Fatalf("owner-carrier replies = %d, err=%v", len(entries), err)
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

func TestSendPeersRulesChangeNoticeKeepsPendingDelivery(t *testing.T) {
	root := initializedSendMailboxRoot(t, peerTestAgents...)
	writePeerTestRules(t, root, peerTestRules())
	writeRulesChangeIdentity(t, root, "team-coder", "coder")
	writeRulesChangeIdentity(t, root, "team-consultant-1", "consultant")
	if err := presence.Write(root, presence.New("team-consultant-1", "active", "", time.Now())); err != nil {
		t.Fatal(err)
	}
	setPeerSender(t, root, "team-coder")
	if err := notifyRulesChangeSeat(root, "team-consultant-1", "v1.4.0", true, true); err != nil {
		t.Fatalf("restricted notice returned an error: %v", err)
	}
	if got := len(rulesChangeInboxMessages(t, root, "team-consultant-1")); got != 0 {
		t.Fatalf("restricted notice delivered %d messages", got)
	}
	if _, err := os.Stat(filepath.Join(fsq.AgentBase(root, "team-consultant-1"), rulesChangeStateFile)); !os.IsNotExist(err) {
		t.Fatalf("restricted notice recorded state: %v", err)
	}
	pending, err := readRulesChangePending(root, "team-consultant-1", "v1.4.0")
	if err != nil || !pending {
		t.Fatalf("denied upgrade was not pending: pending=%t err=%v", pending, err)
	}
	if err := notifyRulesChangeSeat(root, "team-consultant-1", "v1.4.0", true, false); err != nil {
		t.Fatalf("restricted SessionStart retry: %v", err)
	}
	if got := len(rulesChangeInboxMessages(t, root, "team-consultant-1")); got != 0 {
		t.Fatalf("restricted SessionStart delivered %d messages", got)
	}
	setPeerSender(t, root, "team-consultant-1")
	if err := notifyRulesChangeSeat(root, "team-consultant-1", "v1.5.0", true, false); err != nil {
		t.Fatalf("self SessionStart notice at a newer version: %v", err)
	}
	if got := len(rulesChangeInboxMessages(t, root, "team-consultant-1")); got != 1 {
		t.Fatalf("self SessionStart delivered %d messages", got)
	}
	pending, err = readRulesChangePending(root, "team-consultant-1", "v1.5.0")
	if err != nil || pending {
		t.Fatalf("delivered notice stayed pending: pending=%t err=%v", pending, err)
	}
}
