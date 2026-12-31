package cli

import (
	"bytes"
	"crypto/ed25519"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type pairedHostMessage struct {
	sourceRoot string
	sender     string
	payload    []byte
}

// Regression for PR #3299 review: an owner withdrawal must retain its
// authority after bridge localization, without extending that authority to
// another agent or another host's user.
func TestDispatchPairedRootsLocalizeOwnerWithdrawal(t *testing.T) {
	rootA := initializedSendMailboxRoot(t, "lead", "user")
	rootB := initializedSendMailboxRoot(t, "builder")
	for root, host := range map[string]string{rootA: "host-a", rootB: "host-b"} {
		if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "bridge", "host-id"), []byte(host+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var queued []pairedHostMessage
	oldExec, oldLook := execBridgePut, lookAmqBridge
	execBridgePut = func(_ string, sourceRoot, _, sender string, data []byte) error {
		queued = append(queued, pairedHostMessage{sourceRoot: sourceRoot, sender: sender, payload: bytes.Clone(data)})
		return nil
	}
	lookAmqBridge = func() (string, error) { return "amq-bridge-test", nil }
	t.Cleanup(func() { execBridgePut, lookAmqBridge = oldExec, oldLook })

	keys := map[string]ed25519.PrivateKey{
		"host-a": ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x31}, 32)),
		"host-b": ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x32}, 32)),
		"host-c": ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x33}, 32)),
	}
	deliver := func(sourceHost string, item pairedHostMessage) format.Message {
		t.Helper()
		msg, err := format.ParseMessage(item.payload)
		if err != nil {
			t.Fatal(err)
		}
		if len(msg.Header.To) != 1 {
			t.Fatalf("bridge recipients = %v, want one", msg.Header.To)
		}
		destination, err := xferv3.ParseDest(msg.Header.To[0])
		if err != nil {
			t.Fatal(err)
		}
		source, err := xferv3.ParseHost(sourceHost)
		if err != nil {
			t.Fatal(err)
		}
		handle, err := xferv3.ParseHandle(item.sender)
		if err != nil {
			t.Fatal(err)
		}
		messageID, err := xferv3.ParseMessageID(msg.Header.ID)
		if err != nil {
			t.Fatal(err)
		}
		threadID, err := xferv3.ParseThreadID(msg.Header.Thread)
		if err != nil {
			t.Fatal(err)
		}
		record, err := xferv3.NewRecord(source, handle, destination, messageID, threadID, item.payload)
		if err != nil {
			t.Fatal(err)
		}
		signed, err := xferv3.Sign(keys[sourceHost], record)
		if err != nil {
			t.Fatal(err)
		}
		localHost, err := xferv3.ParseHost(destination.Host().String())
		if err != nil {
			t.Fatal(err)
		}
		localAgent := destination.Agent()
		destinationRoot := rootB
		if localHost == mustPairedHost(t, "host-a") {
			destinationRoot = rootA
		}
		snapshot := xferv3.Snapshot{Local: localHost, Peer: source, PeerKey: keys[sourceHost].Public().(ed25519.PublicKey), AllowIn: []xferv3.Handle{localAgent}}
		if _, err := xferv3.File(destinationRoot, snapshot, signed, item.payload, keys[localHost.String()]); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(fsq.AgentInboxNew(destinationRoot, localAgent.String()))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			raw, err := os.ReadFile(filepath.Join(fsq.AgentInboxNew(destinationRoot, localAgent.String()), entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			filed, err := format.ParseMessage(raw)
			if err != nil {
				t.Fatal(err)
			}
			if filed.Header.ID == msg.Header.ID {
				return filed
			}
		}
		t.Fatalf("filed message %s not found", msg.Header.ID)
		return format.Message{}
	}
	reduceB := func() *thread.Reduction {
		t.Helper()
		scan, err := thread.CollectAll([]thread.ScanRoot{{Root: rootB}}, time.Time{}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return thread.ReduceObligations([]thread.ScanRoot{{Root: rootB}}, scan.Entries, time.Time{}, nil)
	}

	assigned := dispatchResult(t, rootA, dispatchTool, "assign", "paired-owner", "--me", "lead", "--to", "host-b/builder", "--body", "Build remotely.", "--follow-up", "30m", "--tracker", "none")
	if len(queued) != 1 {
		t.Fatalf("assign queued %d messages, want one", len(queued))
	}
	opener := deliver("host-a", queued[0])
	if opener.Header.ID != assigned.Opener || opener.Header.From != "host-a/lead" || len(opener.Header.To) != 1 || opener.Header.To[0] != "builder" {
		t.Fatalf("localized opener = %+v", opener.Header)
	}
	red := reduceB()
	if len(red.Obligations) != 1 || red.Obligations[0].Closed || red.Obligations[0].Requester.Handle != "host-a/lead" {
		t.Fatalf("received opener projection = %+v", red.Obligations)
	}

	for i, sender := range []string{"other", "user"} {
		sourceHost := "host-a"
		if i == 1 {
			sourceHost = "host-c"
		}
		msg := format.Message{Header: format.Header{
			Schema: 1, ID: fmt.Sprintf("not-owner-%d", i), From: sender, To: []string{"host-b/builder"},
			Thread: opener.Header.Thread, Refs: []string{opener.Header.ID}, Kind: format.KindDecision,
			Labels: []string{thread.SettledThrough}, Context: map[string]any{thread.SettledForContextKey: "lead"},
			Created: time.Now().UTC().Format(time.RFC3339Nano),
		}, Body: "must not settle"}
		payload, err := msg.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		deliver(sourceHost, pairedHostMessage{sender: sender, payload: payload})
		red = reduceB()
		if len(red.Obligations) != 1 || red.Obligations[0].Closed {
			t.Fatalf("%s/%s closed another requester's assignment", sourceHost, sender)
		}
	}

	finished := dispatchResult(t, rootA, dispatchTool, "finish", "paired-owner", "--me", "user", "--disposition", "withdrawn", "--reason", "owner stopped the work", "--tracker", "none")
	if len(queued) != 2 || finished.Settlement == "" {
		t.Fatalf("owner finish = %+v, queued=%d", finished, len(queued))
	}
	decision := deliver("host-a", queued[1])
	if decision.Header.From != "host-a/user" || decision.Header.Context[thread.SettledForContextKey] != "lead" {
		t.Fatalf("localized owner decision = %+v", decision.Header)
	}
	red = reduceB()
	if len(red.Obligations) != 1 || !red.Obligations[0].Closed || red.Obligations[0].ClosedBy == nil || red.Obligations[0].ClosedBy.ID != decision.Header.ID {
		t.Fatalf("received owner withdrawal projection = %+v", red.Obligations)
	}
	replayed := dispatchResult(t, rootA, dispatchTool, "finish", "paired-owner", "--me", "user", "--disposition", "withdrawn", "--reason", "owner stopped the work", "--tracker", "none")
	if !replayed.BusCommitted || replayed.Settlement != finished.Settlement || len(queued) != 2 {
		t.Fatalf("finish replay = %+v, queued=%d", replayed, len(queued))
	}
}

func mustPairedHost(t *testing.T, name string) xferv3.Host {
	t.Helper()
	host, err := xferv3.ParseHost(name)
	if err != nil {
		t.Fatal(err)
	}
	return host
}
