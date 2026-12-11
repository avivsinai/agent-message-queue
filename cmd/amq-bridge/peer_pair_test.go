//go:build unix

package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

func TestPeerPairDialPinsBothEndsWithoutDrainingConfirmation(t *testing.T) {
	bin := buildBridgeBinary(t)
	local := newBridgeRoot(t, "local")
	remote := newBridgeRoot(t, "remote")
	ensureHostID(t, local, "mac")
	ensureHostID(t, remote, "linux")
	localKey := testHostKey("mac", "1")
	remoteKey := testHostKey("linux", "1")
	if err := bridge.WriteIdentity(local, localKey); err != nil {
		t.Fatal(err)
	}
	if err := bridge.WriteIdentity(remote, remoteKey); err != nil {
		t.Fatal(err)
	}
	transport := filepath.Join(t.TempDir(), "fake-transport")
	body := fmt.Sprintf("#!/bin/sh\nAM_ROOT=%q exec \"$@\"\n", remote)
	if err := os.WriteFile(transport, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	input := bytes.NewBufferString("y\n")
	oldStdin, oldStdout := os.Stdin, os.Stdout
	stdinReader, stdinWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stdinWriter.Write(input.Bytes()); err != nil {
		t.Fatal(err)
	}
	_ = stdinWriter.Close()
	os.Stdin, os.Stdout = stdinReader, stdoutWriter
	oldTerminal := pairStdinIsTerminal
	pairStdinIsTerminal = func() bool { return true }
	defer func() {
		pairStdinIsTerminal = oldTerminal
		os.Stdin, os.Stdout = oldStdin, oldStdout
		_ = stdinReader.Close()
		_ = stdoutReader.Close()
	}()
	pairErr := runPeerPair([]string{"--root", local, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude", "--remote-root", remote, "--remote-bin", bin, "--", transport})
	_ = stdoutWriter.Close()
	os.Stdout = oldStdout
	var printed bytes.Buffer
	_, _ = printed.ReadFrom(stdoutReader)
	if pairErr != nil {
		t.Fatalf("peer pair: %v\n%s", pairErr, printed.String())
	}
	text := printed.String()
	if !strings.Contains(text, "local host=mac fingerprint=") || !strings.Contains(text, "remote host=linux fingerprint=") || !strings.Contains(text, "Pin both hosts?") {
		t.Fatalf("pairing output = %q", text)
	}
	assertPaired(t, local, "linux", "codex", remoteKey.Public())
	assertPaired(t, remote, "mac", "claude", localKey.Public())
}

func TestPeerPairDialRequiresTTYBeforeTransport(t *testing.T) {
	old := pairStdinIsTerminal
	pairStdinIsTerminal = func() bool { return false }
	defer func() { pairStdinIsTerminal = old }()
	err := runPeerPair([]string{"--root", t.TempDir(), "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude"})
	if err == nil || !strings.Contains(err.Error(), "requires a TTY") {
		t.Fatalf("error = %v", err)
	}
}

func TestPeerPairDialRefusesMissingLocalIdentity(t *testing.T) {
	root := newBridgeRoot(t, "local")
	ensureHostID(t, root, "mac")
	old := pairStdinIsTerminal
	pairStdinIsTerminal = func() bool { return true }
	defer func() { pairStdinIsTerminal = old }()
	err := runPeerPair([]string{"--root", root, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude"})
	if err == nil || !strings.Contains(err.Error(), "amq-host-bootstrap.sh") {
		t.Fatalf("error = %v", err)
	}
}

func TestPeerPairDialRefusesMissingRemoteIdentity(t *testing.T) {
	bin := buildBridgeBinary(t)
	local := newBridgeRoot(t, "local")
	remote := newBridgeRoot(t, "remote")
	ensureHostID(t, local, "mac")
	ensureHostID(t, remote, "linux")
	if err := bridge.WriteIdentity(local, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	transport := filepath.Join(t.TempDir(), "fake-transport")
	body := fmt.Sprintf("#!/bin/sh\nAM_ROOT=%q exec \"$@\"\n", remote)
	if err := os.WriteFile(transport, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg, err := bridge.NewDialConfig(local, "linux", remote, bin, []string{transport}, pairTestTimeout, pairTestTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.SaveDialConfig(cfg); err != nil {
		t.Fatal(err)
	}
	old := pairStdinIsTerminal
	pairStdinIsTerminal = func() bool { return true }
	defer func() { pairStdinIsTerminal = old }()
	err = runPeerPair([]string{"--root", local, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude"})
	if err == nil || !strings.Contains(err.Error(), "remote peer line") {
		t.Fatalf("error = %v", err)
	}
	assertNoPeerPin(t, local, "linux")
	assertNoPeerPin(t, remote, "mac")
}

func TestPeerPairDialSavedRecordHonorsTimeoutOverride(t *testing.T) {
	local := newBridgeRoot(t, "local")
	ensureHostID(t, local, "mac")
	if err := bridge.WriteIdentity(local, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	transport := filepath.Join(dir, "fake-transport")
	logPath := filepath.Join(dir, "argv")
	helperSource := filepath.Join(dir, "main.go")
	source := fmt.Sprintf("package main\nimport (\"os\"; \"strings\"; \"time\")\nfunc main() { _ = os.WriteFile(%q, []byte(strings.Join(os.Args[1:], \"\\n\")+\"\\n\"), 0600); time.Sleep(time.Second) }\n", logPath)
	if err := os.WriteFile(helperSource, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", transport, helperSource)
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build transport: %v\n%s", err, output)
	}
	cfg, err := bridge.NewDialConfig(local, "linux", "/srv/amq", "/opt/amq-bridge", []string{transport}, time.Hour, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.SaveDialConfig(cfg); err != nil {
		t.Fatal(err)
	}
	oldTerminal := pairStdinIsTerminal
	pairStdinIsTerminal = func() bool { return true }
	defer func() { pairStdinIsTerminal = oldTerminal }()
	err = runPeerPair([]string{"--root", local, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude", "--timeout", "100ms"})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %v, want the explicit tiny timeout", err)
	}
	loaded, err := bridge.LoadDialConfig(local, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Timeout != time.Hour {
		t.Fatal("timeout override mutated the saved dial record")
	}
	assertNoPeerPin(t, local, "linux")
}

const pairTestTimeout = 5 * 1000000000

func assertPaired(t *testing.T, root, hostName, allow string, publicKey []byte) {
	t.Helper()
	host, err := xferv3.ParseHost(hostName)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := xferv3.LoadPeer(root, host)
	if err != nil {
		t.Fatal(err)
	}
	if len(peer.AllowIn()) != 1 || peer.AllowIn()[0].String() != allow {
		t.Fatalf("allow = %v, want %s", peer.AllowIn(), allow)
	}
	trusted, _, err := bridge.LoadTrusted(root, hostName)
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(trusted) != hex.EncodeToString(publicKey) {
		t.Fatalf("trusted key mismatch for %s", hostName)
	}
}

func buildBridgeBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "amq-bridge")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build bridge: %v\n%s", err, output)
	}
	return bin
}

func TestPeerPairDialValidatesAllowInBeforeTransport(t *testing.T) {
	root := newBridgeRoot(t, "local")
	ensureHostID(t, root, "mac")
	if err := bridge.WriteIdentity(root, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "transport-called")
	transport := filepath.Join(t.TempDir(), "transport")
	body := "#!/bin/sh\ntouch " + marker + "\n"
	if err := os.WriteFile(transport, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	old := pairStdinIsTerminal
	pairStdinIsTerminal = func() bool { return true }
	defer func() { pairStdinIsTerminal = old }()
	err := runPeerPair([]string{"--root", root, "--dial", "linux", "--allow-in", "bad handle", "--remote-allow-in", "claude", "--remote-root", "/srv/amq", "--remote-bin", "/opt/amq-bridge", "--", transport})
	if err == nil || !strings.Contains(err.Error(), "allow-in") {
		t.Fatalf("error = %v", err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatal("transport ran before allow-in validation")
	}
	assertNoPeerPin(t, root, "linux")
}

func TestBoundedOutputLimitsExecPipeCopy(t *testing.T) {
	var output boundedOutput
	cmd := exec.Command("/bin/sh", "-c", "printf %05000d 0")
	cmd.Stdout = &output
	if err := cmd.Run(); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("exec error = %v", err)
	}
}

func TestPeerPairDialRejectsDuplicateHandlesBeforeTransport(t *testing.T) {
	root := newBridgeRoot(t, "local")
	ensureHostID(t, root, "mac")
	if err := bridge.WriteIdentity(root, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "transport-called")
	transport := filepath.Join(t.TempDir(), "transport")
	if err := os.WriteFile(transport, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := pairStdinIsTerminal
	pairStdinIsTerminal = func() bool { return true }
	defer func() { pairStdinIsTerminal = old }()
	err := runPeerPair([]string{"--root", root, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude,claude", "--remote-root", "/srv/amq", "--remote-bin", "/opt/amq-bridge", "--", transport})
	if err == nil || !strings.Contains(err.Error(), "duplicate handle") {
		t.Fatalf("error = %v", err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatal("transport ran before duplicate validation")
	}
	assertNoPeerPin(t, root, "linux")
}
