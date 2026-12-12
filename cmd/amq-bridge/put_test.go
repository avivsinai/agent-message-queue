package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func TestRunPutWritesPinnedTransferFromPayloadSource(t *testing.T) {
	clearPutPin(t)
	t.Setenv("AM_ME", "codex")
	root := newBridgeRoot(t, "codex")
	writeHostID(t, root, "box")
	key, err := bridge.GenerateHostKey("1")
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.WriteIdentity(root, key); err != nil {
		t.Fatal(err)
	}
	host, _ := xferv3.ParseHost("mac")
	handle, _ := xferv3.ParseHandle("claude")
	peer, err := xferv3.NewPeer(host, []xferv3.Handle{handle}, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	message := testPutMessage(t, "put-source", "codex", "mac/claude")
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	os.Stdin = read
	t.Cleanup(func() { os.Stdin = oldStdin })
	go func() { _, _ = write.Write(message); _ = write.Close() }()
	if err := runPut([]string{"--root", root, "--dest-alias", "mac/claude"}); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Join(root, "bridge", "tx", "mac"))
	if err != nil || len(files) != 1 {
		t.Fatalf("transfer files = %v, err = %v", files, err)
	}
}

func TestRunPutRefusesInvalidSourceOrUnpinnedHost(t *testing.T) {
	clearPutPin(t)
	t.Setenv("AM_ME", "codex")
	clearAgentSession(t)
	root := newBridgeRoot(t, "codex")
	writeHostID(t, root, "box")
	host, _ := xferv3.ParseHost("mac")
	handle, _ := xferv3.ParseHandle("claude")
	peer, err := xferv3.NewPeer(host, []xferv3.Handle{handle}, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	unpinnedRoot := newBridgeRoot(t, "codex")
	writeHostID(t, unpinnedRoot, "box")
	for _, test := range []struct {
		root   string
		source string
		dest   string
		want   string
	}{
		{root, "mac/codex", "mac/claude", "local handle"},
		{unpinnedRoot, "codex", "mac/claude", "not pinned"},
	} {
		message := testPutMessage(t, "put-refusal", test.source, "mac/claude")
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		oldStdin := os.Stdin
		os.Stdin = read
		go func() { _, _ = write.Write(message); _ = write.Close() }()
		err = runPut([]string{"--root", test.root, "--dest-alias", test.dest})
		os.Stdin = oldStdin
		_ = read.Close()
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("source %q: error = %v, want %q", test.source, err, test.want)
		}
	}
}

func TestRunPutRejectsSpoofedSourcePinnedRootEscapeAndDestinationMismatch(t *testing.T) {
	clearAgentSession(t)
	root := newBridgeRoot(t, "codex")
	writeHostID(t, root, "box")
	host, _ := xferv3.ParseHost("mac")
	handle, _ := xferv3.ParseHandle("claude")
	peer, err := xferv3.NewPeer(host, []xferv3.Handle{handle}, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		me   string
		from string
		to   string
		want string
	}{
		{"other handle", "codex", "alice", "mac/claude", "does not match AM_ME"},
		{"reserved owner spoof", "codex", "user", "mac/claude", "does not match AM_ME"},
		{"destination mismatch", "codex", "codex", "alice", "message to"},
	} {
		t.Run(test.name, func(t *testing.T) {
			clearPutPin(t)
			t.Setenv("AM_ME", test.me)
			err := runPutWithMessage(t, root, testPutMessage(t, "put-forgery", test.from, test.to))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
	t.Run("pinned root escape", func(t *testing.T) {
		clearPutPin(t)
		t.Setenv("AM_ME", "codex")
		other := newBridgeRoot(t, "codex")
		t.Setenv("AM_BASE_ROOT", other)
		t.Setenv("AM_ROOT", other)
		rootID, err := fsq.StableTreeIdentity(root)
		if err != nil {
			t.Fatal(err)
		}
		otherID, err := fsq.StableTreeIdentity(other)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("AM_ROOT_ID", rootID)
		t.Setenv("AM_BASE_ROOT_ID", otherID)
		err = runPutWithMessage(t, root, testPutMessage(t, "put-escape", "codex", "mac/claude"))
		if err == nil || !strings.Contains(err.Error(), "session context mismatch") {
			t.Fatalf("error = %v, want pinned-root refusal", err)
		}
	})
}

func clearPutPin(t *testing.T) {
	t.Helper()
	for _, key := range []string{"AM_ROOT", "AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID", "AM_ME"} {
		old, present := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if present {
				_ = os.Setenv(key, old)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
}

func testPutMessage(t *testing.T, id, from, to string) []byte {
	t.Helper()
	data, err := (format.Message{Header: format.Header{
		Schema: 1, ID: id, From: from, To: []string{to}, Thread: "p2p/put-test", Created: "2026-12-10T15:00:00Z",
	}, Body: "bridge put test"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func runPutWithMessage(t *testing.T, root string, message []byte) error {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	os.Stdin = read
	defer func() { os.Stdin = oldStdin; _ = read.Close() }()
	go func() { _, _ = write.Write(message); _ = write.Close() }()
	return runPut([]string{"--root", root, "--dest-alias", "mac/claude"})
}

func TestRunPutOwnerRequiresUnpinnedOwnerTerminal(t *testing.T) {
	clearPutPin(t)
	root := newBridgeRoot(t, "user")
	writeHostID(t, root, "box")
	key, err := bridge.GenerateHostKey("1")
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.WriteIdentity(root, key); err != nil {
		t.Fatal(err)
	}
	host, _ := xferv3.ParseHost("mac")
	handle, _ := xferv3.ParseHandle("claude")
	peer, err := xferv3.NewPeer(host, []xferv3.Handle{handle}, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	clearAgentSession(t)
	t.Setenv("AM_ME", "user")
	if err := runPutWithMessage(t, root, testPutMessage(t, "put-owner", "user", "mac/claude")); err != nil {
		t.Fatalf("unpinned owner put: %v", err)
	}
	if err := os.Unsetenv("AM_ME"); err != nil {
		t.Fatal(err)
	}
	t.Setenv(sessionguard.ClaudeSessionEnv, "agent-session")
	err = runPutWithMessage(t, root, testPutMessage(t, "put-owner-refused", "user", "mac/claude"))
	var command commandError
	if !errors.As(err, &command) || command.code != 5 || !strings.Contains(err.Error(), "agent session") {
		t.Fatalf("agent-session owner error = %v, want exit 5", err)
	}
	err = runPut([]string{})
	if !errors.As(err, &command) || command.code != 2 {
		t.Fatalf("put usage error = %v, want exit 2", err)
	}
	t.Setenv("AM_ME", "alice")
	err = runPutWithMessage(t, root, testPutMessage(t, "put-owner-mismatch", "user", "mac/claude"))
	if !errors.As(err, &command) || command.code != 2 {
		t.Fatalf("put sender-mismatch error = %v, want exit 2", err)
	}
}

func clearAgentSession(t *testing.T) {
	t.Helper()
	for _, key := range []string{sessionguard.ClaudeSessionEnv, sessionguard.ClaudeHostSessionEnv, sessionguard.ClaudeEnv, sessionguard.ClaudeChildSessionEnv, sessionguard.AIAgentEnv, sessionguard.CodexThreadEnv, sessionguard.PiSessionEnv, sessionguard.ManagedSessionEnv} {
		t.Setenv(key, "")
	}
}
