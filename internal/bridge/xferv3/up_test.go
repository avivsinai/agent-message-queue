package xferv3

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestUpRefusesEmptyLedgerBesideMail(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	if err := CheckEmptyLedger(root, false); err != nil {
		t.Fatalf("empty mail: %v", err)
	}
	inbox := filepath.Join(root, "agents", "codex", "inbox", "new", "hello.md")
	if err := os.WriteFile(inbox, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckEmptyLedger(root, false); err != ErrEmptyLedger {
		t.Fatalf("empty ledger = %v, want ErrEmptyLedger", err)
	}
	if err := CheckEmptyLedger(root, true); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}
	if err := CheckEmptyLedger(root, false); err != nil {
		t.Fatalf("after acknowledge: %v", err)
	}
	// In review, the first acknowledgement hid a later loss of the ledger.
	peer, err := ParseHost("east")
	if err != nil {
		t.Fatal(err)
	}
	id := ID{sum: [32]byte{1}}
	if err := appendFact(root, Fact{State: StatePublished, Peer: peer, ID: id}); err != nil {
		t.Fatal(err)
	}
	// An earlier courier left this file beside the ledger.
	if err := AcknowledgeEmptyLedger(root); err != nil {
		t.Fatal(err)
	}
	if err := CheckEmptyLedger(root, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(ledgerPath(root, id)); err != nil {
		t.Fatal(err)
	}
	if err := CheckEmptyLedger(root, false); err != ErrEmptyLedger {
		t.Fatalf("lost ledger after one acknowledgement: %v", err)
	}
}

func TestDiscardRemovesOwedAndRecordsFact(t *testing.T) {
	mac := newPeerHost(t, "mac", "codex", bytes.Repeat([]byte{0x51}, 32))
	box := newPeerHost(t, "box", "grok", bytes.Repeat([]byte{0x52}, 32))
	pinPeers(t, &mac, &box)
	idText := writeOwed(t, mac, box, "discard-me", "drop this")
	id, err := ParseID(idText)
	if err != nil {
		t.Fatal(err)
	}
	if err := Discard(mac.root, box.host, id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(mac.root, "bridge", "tx", "box", idText)); !os.IsNotExist(err) {
		t.Fatalf("owed file remains: %v", err)
	}
	facts, torn, err := readLedger(ledgerPath(mac.root, id))
	if err != nil || torn {
		t.Fatalf("ledger: torn=%v err=%v", torn, err)
	}
	if foldState(facts) != StateDiscard {
		t.Fatalf("state = %q", foldState(facts))
	}
	if err := os.WriteFile(filepath.Join(mac.root, "bridge", "tx", "box", idText), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	owed, err := ListTx(mac.root, box.host)
	if err != nil {
		t.Fatal(err)
	}
	if len(owed) != 0 {
		t.Fatalf("discarded id still owed: %+v", owed)
	}
}

func TestStatusListsOwedAndHoldPIDIsSingleton(t *testing.T) {
	mac := newPeerHost(t, "mac", "codex", bytes.Repeat([]byte{0x53}, 32))
	box := newPeerHost(t, "box", "grok", bytes.Repeat([]byte{0x54}, 32))
	pinPeers(t, &mac, &box)
	idText := writeOwed(t, mac, box, "owed-status", "still here")
	report, err := CollectStatus(mac.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Owed) != 1 || report.Owed[0].ID != idText || report.Owed[0].Peer != "box" {
		t.Fatalf("status = %+v", report)
	}

	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- HoldPID(mac.root, "0.100.0", func() error {
			close(started)
			time.Sleep(200 * time.Millisecond)
			return nil
		})
	}()
	<-started
	if err := HoldPID(mac.root, "0.100.0", func() error { return nil }); err != ErrUpRunning {
		t.Fatalf("second up = %v, want ErrUpRunning", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSetBackoffDoublesFromReasonedFile(t *testing.T) {
	root := t.TempDir()
	peer := mustHost(t, "box")
	var id ID
	copy(id.sum[:], bytes.Repeat([]byte{0x11}, 32))
	now := time.Unix(1_800_000_000, 0)
	if err := SetBackoff(root, peer, id, "busy", now); err != nil {
		t.Fatal(err)
	}
	if err := SetBackoff(root, peer, id, "busy", now); err != nil {
		t.Fatal(err)
	}
	next := nextTry(root, peer, id)
	if !next.Equal(now.Add(10 * time.Second)) {
		t.Fatalf("next = %s, want %s", next, now.Add(10*time.Second))
	}
}

func TestLaunchdPlistNamesBridgeUp(t *testing.T) {
	text := LaunchdPlist("/usr/local/bin/amq-bridge", "/var/amq")
	if !strings.Contains(text, "io.github.avivsinai.amq-bridge-up") || !strings.Contains(text, "--root") {
		t.Fatalf("plist = %s", text)
	}
}

// A consumed or discarded item leaves no refusal note and no backoff file
// behind (audit 2026-11-10).
func TestSettledItemLeavesNoRefusalOrBackoff(t *testing.T) {
	mac := newPeerHost(t, "mac", "codex", bytes.Repeat([]byte{0x51}, 32))
	box := newPeerHost(t, "box", "grok", bytes.Repeat([]byte{0x52}, 32))
	pinPeers(t, &mac, &box)
	for _, name := range []string{"consume-me", "discard-me"} {
		idText := writeOwed(t, mac, box, name, "body of "+name)
		id, err := ParseID(idText)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(mac.root, "bridge", "tx", "box", idText)
		if err := os.WriteFile(path+".no", []byte("refused"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := SetBackoff(mac.root, box.host, id, ReasonBusy, time.Now()); err != nil {
			t.Fatal(err)
		}
		if name == "consume-me" {
			err = ConsumeTx(path)
		} else {
			err = Discard(mac.root, box.host, id)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path + ".no"); !os.IsNotExist(err) {
			t.Fatalf("%s: refusal note remains: %v", name, err)
		}
		if name == "discard-me" {
			if _, err := os.Stat(backoffPath(mac.root, box.host, id)); !os.IsNotExist(err) {
				t.Fatalf("%s: backoff file remains: %v", name, err)
			}
		}
	}
}
