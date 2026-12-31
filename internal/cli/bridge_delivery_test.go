package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/followup"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestHostSendAndReplyQueueBridgeMessage(t *testing.T) {
	root := initializedSendMailboxRoot(t, "alice")
	if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bridge", "host-id"), []byte("box\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var destinations []string
	var payloads []format.Message
	oldExec := execBridgePut
	oldLook := lookAmqBridge
	execBridgePut = func(binary, sourceRoot, destination, sender string, data []byte) error {
		if binary != "amq-bridge-test" || sourceRoot != root {
			t.Fatalf("bridge command = %q root = %q", binary, sourceRoot)
		}
		message, err := format.ParseMessage(data)
		if err != nil {
			t.Fatal(err)
		}
		destinations = append(destinations, destination)
		payloads = append(payloads, message)
		return nil
	}
	lookAmqBridge = func() (string, error) { return "amq-bridge-test", nil }
	t.Cleanup(func() { execBridgePut, lookAmqBridge = oldExec, oldLook })

	if _, _, err := captureEnvOutput(t, func() error {
		return runSend([]string{"--root", root, "--me", "alice", "--to", "mac/claude", "--kind", "todo", "--subject", "bridge request", "--body", "hello mac", "--follow-up", "30m", "--news-within", "20m"})
	}); err != nil {
		t.Fatalf("host send: %v", err)
	}
	assertHostTimers := func(want int) {
		t.Helper()
		entries, err := os.ReadDir(fsq.AgentFollowUps(root, "alice"))
		if err != nil || len(entries) != want {
			t.Fatalf("sender timers = %v, err=%v; want %d", entries, err, want)
		}
		kinds := map[string]int{}
		for _, entry := range entries {
			data, err := os.ReadFile(filepath.Join(fsq.AgentFollowUps(root, "alice"), entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			var timer followup.Timer
			if err := json.Unmarshal(data, &timer); err != nil {
				t.Fatal(err)
			}
			if timer.To != "mac/claude" {
				t.Errorf("timer recipient = %q, want exact host/agent", timer.To)
			}
			kind := timer.Kind
			if kind == "" {
				kind = followup.KindCompletion
			}
			kinds[kind]++
		}
		if want == 4 && (kinds[followup.KindCompletion] != 2 || kinds[followup.KindNews] != 2) {
			t.Fatalf("timer kinds = %v, want two completion and two news clocks", kinds)
		}
	}
	assertHostTimers(2)
	if len(payloads) != 1 || payloads[0].Header.From != "alice" || strings.Join(payloads[0].Header.To, ",") != "mac/claude" ||
		payloads[0].Header.Thread != "p2p/box/alice__mac/claude" {
		t.Fatalf("host send payload: %#v", payloads)
	}
	if destinations[0] != "mac/claude" {
		t.Fatalf("destination = %q", destinations[0])
	}
	if entries, err := os.ReadDir(fsq.AgentOutboxSent(root, "alice")); err != nil || len(entries) != 1 {
		t.Fatalf("host send outbox entries = %v, err = %v", entries, err)
	}

	incoming := payloads[0]
	incoming.Header.ID = "remote-request"
	incoming.Header.From = "mac/claude"
	incoming.Header.To = []string{"alice"}
	incoming.Header.Kind = format.KindQuestion
	incoming.Header.ReplyTo = "claude@foreign"
	incoming.Header.ReplyProject = "foreign"
	incoming.Header.FromProject = "foreign"
	data, err := incoming.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	const storedID = "xfer-remote-request.md"
	if _, err := deliverToInboxesForTest(t, root, []string{"alice"}, storedID, data); err != nil {
		t.Fatal(err)
	}
	var replyJSON struct {
		Root string `json:"root"`
	}
	stdout, _, err := captureEnvOutput(t, func() error {
		return runReply([]string{"--root", root, "--me", "alice", "--id", storedID, "--body", "answer", "--follow-up", "30m", "--news-within", "20m", "--json"})
	})
	if err != nil {
		t.Fatalf("host reply: %v", err)
	}
	if err := json.Unmarshal([]byte(stdout), &replyJSON); err != nil || replyJSON.Root != root {
		t.Fatalf("host reply JSON root = %q, err = %v; output = %s", replyJSON.Root, err, stdout)
	}
	assertHostTimers(4)
	if len(payloads) != 2 || destinations[1] != "mac/claude" || payloads[1].Header.From != "alice" ||
		payloads[1].Header.Thread != incoming.Header.Thread || len(payloads[1].Header.Refs) != 1 || payloads[1].Header.Refs[0] != "remote-request" {
		t.Fatalf("host reply payload: %#v", payloads)
	}
	if entries, err := os.ReadDir(fsq.AgentOutboxSent(root, "alice")); err != nil || len(entries) != 2 {
		t.Fatalf("host reply outbox entries = %v, err = %v", entries, err)
	}
	if err := runReply([]string{"--root", root, "--me", "alice", "--id", storedID, "--body", "remote verdict", "--verdict", "go"}); GetExitCode(err) != ExitUsage {
		t.Fatalf("host verdict error = %v, want usage refusal", err)
	}
	if len(payloads) != 2 {
		t.Fatalf("refused host verdict queued a transfer: %d payloads", len(payloads))
	}
	sentEntries, err := os.ReadDir(fsq.AgentOutboxSent(root, "alice"))
	if err != nil || len(sentEntries) != 2 {
		t.Fatalf("read sent replies: entries=%v err=%v", sentEntries, err)
	}
	for _, entry := range sentEntries {
		sent, err := format.ReadMessageFile(filepath.Join(fsq.AgentOutboxSent(root, "alice"), entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if sent.Header.From == "alice" && len(sent.Header.To) == 1 && sent.Header.To[0] == "mac/claude" {
			err := runReply([]string{"--root", root, "--me", "alice", "--id", entry.Name(), "--body", "self reply"})
			if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "cannot reply to your own sent host message") {
				t.Fatalf("own host outbox reply error = %v", err)
			}
			break
		}
	}
}

// A host-qualified send with a local-only option must refuse with its own
// text and must never reach amq-bridge. The bridge seams are stubbed to
// fail the test if put is reached: the old test stubbed nothing, so it
// passed whenever an installed amq-bridge refused with a non-zero exit.
func TestHostSendRejectsLocalOnlyOptions(t *testing.T) {
	root := initializedSendMailboxRoot(t, "alice")
	if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bridge", "host-id"), []byte("box\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldExec, oldLook := execBridgePut, lookAmqBridge
	execBridgePut = func(binary, sourceRoot, destination, sender string, data []byte) error {
		t.Fatalf("refused send reached amq-bridge put: binary=%q dest=%q option=%s", binary, destination, data)
		return nil
	}
	lookAmqBridge = func() (string, error) {
		t.Fatal("refused send looked up amq-bridge")
		return "", fmt.Errorf("unreachable")
	}
	t.Cleanup(func() { execBridgePut, lookAmqBridge = oldExec, oldLook })
	for _, row := range []struct {
		option []string
		want   string
	}{
		{[]string{"--to", "mac/claude,alice"}, "a host recipient cannot be mixed with other recipients"},
		{[]string{"--to", "mac/claude,box/bob"}, "a host recipient cannot be mixed with other recipients"},
		{[]string{"--project", "peer"}, "--project is not supported for host recipient mac/claude"},
		{[]string{"--session", "other"}, "--session is not supported for host recipient mac/claude"},
		{[]string{"--wait-for", "drained"}, "--wait-for is not supported for host recipient mac/claude"},
	} {
		args := []string{"--root", root, "--me", "alice", "--body", "hello"}
		if row.option[0] == "--to" {
			args = append(args, row.option...)
		} else {
			args = append(args, "--to", "mac/claude")
			args = append(args, row.option...)
		}
		err := runSend(args)
		if GetExitCode(err) != ExitUsage {
			t.Errorf("options %v: error = %v, want usage refusal", row.option, err)
			continue
		}
		if !strings.Contains(err.Error(), row.want) {
			t.Errorf("options %v: error = %q, want it to contain %q", row.option, err, row.want)
		}
	}
	if entries, err := os.ReadDir(fsq.AgentInboxNew(root, "alice")); err != nil || len(entries) != 0 {
		t.Fatalf("refused sends wrote local inbox: entries=%v err=%v", entries, err)
	}
	if sent, err := os.ReadDir(fsq.AgentOutboxSent(root, "alice")); err == nil && len(sent) != 0 {
		t.Fatalf("refused sends wrote outbox entries: %v", sent)
	}
}

func TestHostSendFailurePreservesUsageExitAndWritesNoOutbox(t *testing.T) {
	root := initializedSendMailboxRoot(t, "alice")
	if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bridge", "host-id"), []byte("box\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldExec := execBridgePut
	oldLook := lookAmqBridge
	execBridgePut = func(binary, sourceRoot, destination, sender string, data []byte) error {
		return WithExitCode(ExitUsage, fmt.Errorf("destination host is not pinned"))
	}
	lookAmqBridge = func() (string, error) { return "amq-bridge-test", nil }
	t.Cleanup(func() { execBridgePut, lookAmqBridge = oldExec, oldLook })
	_, _, err := captureEnvOutput(t, func() error {
		return runSend([]string{"--root", root, "--me", "alice", "--to", "mac/claude", "--body", "must not queue"})
	})
	if GetExitCode(err) != ExitUsage {
		t.Fatalf("host send failure error = %v, code = %d, want usage", err, GetExitCode(err))
	}
	if entries, readErr := os.ReadDir(fsq.AgentOutboxSent(root, "alice")); readErr != nil || len(entries) != 0 {
		t.Fatalf("failed host send outbox entries = %v, err = %v", entries, readErr)
	}
	script := filepath.Join(t.TempDir(), "amq-bridge-usage")
	if writeErr := os.WriteFile(script, []byte("#!/bin/sh\nexit 2\n"), 0o700); writeErr != nil {
		t.Fatal(writeErr)
	}
	if runtime.GOOS == "windows" {
		t.Skip("shell helper is Unix-only")
	}
	err = oldExec(script, root, "mac/claude", "alice", []byte("unused"))
	if GetExitCode(err) != ExitUsage {
		t.Fatalf("real child exit-2 error = %v, code = %d, want usage", err, GetExitCode(err))
	}
}
