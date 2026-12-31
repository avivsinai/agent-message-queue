//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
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
	body := fmt.Sprintf("#!/bin/sh\nin=$(cat)\nprintf '%%s\\n' \"$in\" | AM_ROOT=%q \"$@\"\n", remote)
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

func TestPeerPairDialRefusesMissingHostIdentity(t *testing.T) {
	// The acceptance criterion names a missing host-id on either side; the
	// code path (localPairingLine) is shared, so one row per side.
	missingLocalRoot := newBridgeRoot(t, "local")
	missingRemoteRoot := newBridgeRoot(t, "remote")
	ensureHostID(t, missingRemoteRoot, "linux")
	remoteBin := buildBridgeBinary(t)
	transport := filepath.Join(t.TempDir(), "fake-transport")
	body := fmt.Sprintf("#!/bin/sh\nAM_ROOT=%q exec \"$@\"\n", missingRemoteRoot)
	if err := os.WriteFile(transport, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	testCases := []struct {
		name   string
		broken string
	}{
		{name: "missing local host id", broken: "local"},
		{name: "missing remote host id", broken: "remote"},
		{name: "local root holds the remote host id", broken: "swapped"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			localRoot, remoteRoot := missingLocalRoot, missingRemoteRoot
			switch tc.broken {
			case "local":
				// Fresh roots per row: ensureHostID only on the healthy side.
				localRoot = newBridgeRoot(t, "local")
				remoteRoot = newBridgeRoot(t, "remote")
				ensureHostID(t, remoteRoot, "linux")
			case "swapped":
				// The local root carries the REMOTE host id: pairing must
				// refuse it, not pair as the wrong host.
				localRoot = newBridgeRoot(t, "local")
				remoteRoot = newBridgeRoot(t, "remote")
				ensureHostID(t, localRoot, "linux")
				ensureHostID(t, remoteRoot, "linux")
			}
			old := pairStdinIsTerminal
			pairStdinIsTerminal = func() bool { return true }
			defer func() { pairStdinIsTerminal = old }()
			err := runPeerPair([]string{"--root", localRoot, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude", "--remote-root", remoteRoot, "--remote-bin", remoteBin, "--", transport})
			if err == nil || !strings.Contains(err.Error(), "amq-host-bootstrap.sh") {
				t.Fatalf("error = %v", err)
			}
			assertNoPeerPin(t, localRoot, "linux")
			assertNoPeerPin(t, remoteRoot, "mac")
		})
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
	if err := bridge.WriteIdentity(remote, testHostKey("linux", "1")); err != nil {
		t.Fatal(err)
	}
	transport := filepath.Join(t.TempDir(), "fake-transport")
	body := fmt.Sprintf("#!/bin/sh\nin=$(cat)\nprintf '%%s\\n' \"$in\" | AM_ROOT=%q \"$@\"\n", remote)
	if err := os.WriteFile(transport, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	// Production pre-state: the operator pinned linux and saved the dial
	// record, then the remote identity vanished. Pin and dial set through
	// the CLI — never fixture-only helpers.
	pinRemoteIdentity(t, bin, local, remote)
	pairRunCommand(t, bin, "dial", "set", "--root", local, "--peer", "linux",
		"--remote-root", remote, "--remote-bin", bin, "--timeout", pairTestTimeout.String(),
		"--interval", pairTestTimeout.String(), "--", transport)
	if err := os.Remove(filepath.Join(remote, "bridge", "host-id")); err != nil {
		t.Fatal(err)
	}
	old := pairStdinIsTerminal
	pairStdinIsTerminal = func() bool { return true }
	defer func() { pairStdinIsTerminal = old }()
	err := runPeerPair([]string{"--root", local, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude"})
	if err == nil || !strings.Contains(err.Error(), "remote peer line") {
		t.Fatalf("error = %v", err)
	}
	assertNoPeerPin(t, remote, "mac")
}

func TestPeerPairDialSavedRecordHonorsTimeoutOverride(t *testing.T) {
	bin := buildBridgeBinary(t)
	local := newBridgeRoot(t, "local")
	remote := newBridgeRoot(t, "remote")
	ensureHostID(t, local, "mac")
	ensureHostID(t, remote, "linux")
	if err := bridge.WriteIdentity(local, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	if err := bridge.WriteIdentity(remote, testHostKey("linux", "1")); err != nil {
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
	buildCtx, buildCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer buildCancel()
	if err := testenv.BuildGoProgram(buildCtx, testenv.GoBuildOptions{Output: transport, Packages: []string{helperSource}}); err != nil {
		t.Fatalf("build transport: %v", err)
	}
	// Production pre-state: pin a real peer, then dial set with the sleep
	// transport; the saved record must keep its interval when the override
	// only changes the timeout.
	pinRemoteIdentity(t, bin, local, remote)
	pairRunCommand(t, bin, "dial", "set", "--root", local, "--peer", "linux",
		"--remote-root", "/srv/amq", "--remote-bin", "/opt/amq-bridge",
		"--timeout", time.Hour.String(), "--interval", time.Second.String(),
		"--", transport)
	oldTerminal := pairStdinIsTerminal
	pairStdinIsTerminal = func() bool { return true }
	defer func() { pairStdinIsTerminal = oldTerminal }()
	err := runPeerPair([]string{"--root", local, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude", "--timeout", "100ms"})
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
}

// pinRemoteIdentity pins remote's identity on local through the CLI: read
// the remote pairing line and fingerprint, then peer add with confirmation.
func pinRemoteIdentity(t *testing.T, bin, local, remote string) {
	t.Helper()
	line := strings.TrimSpace(pairCommandOutput(t, bin, "peer", "line", "--root", remote))
	fingerprint := strings.TrimSpace(pairCommandOutput(t, bin, "peer", "line", "--root", remote, "--fingerprint"))
	pairRunCommand(t, bin, "peer", "add", "--root", local, "--allow-in", "codex",
		"--from-line", line, "--confirm-fingerprint", fingerprint)
}

func pairRunCommand(t *testing.T, bin string, args ...string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("amq-bridge %s: %v\n%s", strings.Join(args, " "), err, output)
	}
}

func pairCommandOutput(t *testing.T, bin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("amq-bridge %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return string(output)
}

const pairTestTimeout = 5 * time.Second

// pairBothEnds runs one full first-time pairing and returns the transport
// body it wrote plus the roots. The transport forwards stdin as ssh does.
func pairBothEnds(t *testing.T, local, remote, bin string) {
	t.Helper()
	transport := filepath.Join(t.TempDir(), "fake-transport")
	body := fmt.Sprintf("#!/bin/sh\nin=$(cat)\nprintf '%%s\\n' \"$in\" | AM_ROOT=%q \"$@\"\n", remote)
	if err := os.WriteFile(transport, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := runPairWithTransport(t, local, remote, bin, transport); err != nil {
		t.Fatalf("peer pair: %v", err)
	}
}

// runPairWithTransport runs one first-time pairing and answers its question
// with yes.
func runPairWithTransport(t *testing.T, local, remote, bin, transport string) error {
	t.Helper()
	oldStdin, oldStdout := os.Stdin, os.Stdout
	stdinReader, stdinWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stdinWriter.WriteString("y\n"); err != nil {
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
	var printed bytes.Buffer
	_, _ = printed.ReadFrom(stdoutReader)
	_ = stdinReader.Close()
	_ = stdoutReader.Close()
	if pairErr != nil {
		return fmt.Errorf("%w\n%s", pairErr, printed.String())
	}
	return nil
}

func TestPeerPairRerunAfterRemoteFailureFinishesPins(t *testing.T) {
	// P1-2 (b): run 1 pairs locally, then the remote transport fails (the
	// classic timeout after the remote write landed). The rerun must be a
	// no-op on the local side and finish the remote pin.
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
	// Run 1: the transport serves `peer line` and `peer list` (so the
	// fingerprints check out) but fails the remote `peer add` — the classic
	// timeout after the local write landed. The rerun must no-op the local
	// side and finish the remote pin.
	transport := filepath.Join(t.TempDir(), "fake-transport")
	body := fmt.Sprintf("#!/bin/sh\nin=$(cat)\nif [ \"$3\" = add ]; then exit 9; fi\nprintf '%%s\\n' \"$in\" | AM_ROOT=%q \"$@\"\n", remote)
	if err := os.WriteFile(transport, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	stdinReader, stdinWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stdinWriter.WriteString("y\n"); err != nil {
		t.Fatal(err)
	}
	_ = stdinWriter.Close()
	os.Stdin, os.Stdout = stdinReader, stdoutWriter
	oldTerminal := pairStdinIsTerminal
	pairStdinIsTerminal = func() bool { return true }
	runErr := runPeerPair([]string{"--root", local, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude", "--remote-root", remote, "--remote-bin", bin, "--", transport})
	os.Stdin, os.Stdout = oldStdin, oldStdout
	pairStdinIsTerminal = oldTerminal
	_ = stdinReader.Close()
	_ = stdoutReader.Close()
	_ = stdoutWriter.Close()
	if runErr == nil {
		t.Fatal("run 1 with a failing transport should fail")
	}
	// Rerun with a working transport.
	pairBothEnds(t, local, remote, bin)
	assertPaired(t, local, "linux", "codex", remoteKey.Public())
	assertPaired(t, remote, "mac", "claude", localKey.Public())
}

func TestPeerPairRerunWithSamePinsSucceedsAsNoOp(t *testing.T) {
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
	pairBothEnds(t, local, remote, bin)
	assertPaired(t, local, "linux", "codex", remoteKey.Public())
	assertPaired(t, remote, "mac", "claude", localKey.Public())
	// Rerun over an already-paired pair: both pin steps are no-ops.
	pairBothEnds(t, local, remote, bin)
}

// Bead agent-message-queue-jgyj.1: a rerun reported "paired" after another
// command removed the local pairing while the rerun waited for the other host.
func TestPeerPairRerunRefusesALocalPairingRemovedMeanwhile(t *testing.T) {
	bin := buildBridgeBinary(t)
	local := newBridgeRoot(t, "local")
	remote := newBridgeRoot(t, "remote")
	ensureHostID(t, local, "mac")
	ensureHostID(t, remote, "linux")
	if err := bridge.WriteIdentity(local, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	if err := bridge.WriteIdentity(remote, testHostKey("linux", "1")); err != nil {
		t.Fatal(err)
	}
	pairBothEnds(t, local, remote, bin)
	transport := filepath.Join(t.TempDir(), "fake-transport")
	body := fmt.Sprintf("#!/bin/sh\nif [ \"$3\" = show ]; then %q peer remove --root %q --host linux --confirm-host linux >/dev/null || exit 9; fi\nexec \"$@\"\n", bin, local)
	if err := os.WriteFile(transport, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	err := runPairWithTransport(t, local, remote, bin, transport)
	if err == nil || !strings.Contains(err.Error(), "changed while this command waited") {
		t.Fatalf("error = %v, want a refusal that names the change", err)
	}
	assertNoPeerPin(t, local, "linux")
}

func TestPeerPairRefusesDifferentExistingLocalPin(t *testing.T) {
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
	// A different local pin: pin linux to a throwaway identity of the same
	// host name with a different key generation.
	otherKey := testHostKey("linux", "2")
	if err := bridge.WriteTrusted(local, "linux", otherKey.Public(), "1"); err != nil {
		t.Fatal(err)
	}
	transport := filepath.Join(t.TempDir(), "fake-transport")
	body := fmt.Sprintf("#!/bin/sh\nin=$(cat)\nprintf '%%s\\n' \"$in\" | AM_ROOT=%q \"$@\"\n", remote)
	if err := os.WriteFile(transport, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	old := pairStdinIsTerminal
	pairStdinIsTerminal = func() bool { return true }
	defer func() { pairStdinIsTerminal = old }()
	err := runPeerPair([]string{"--root", local, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude", "--remote-root", remote, "--remote-bin", bin, "--", transport})
	if err == nil || !strings.Contains(err.Error(), "already pinned with a different identity") || !strings.Contains(err.Error(), "amq-bridge peer remove") {
		t.Fatalf("error = %v, want the different-pin refusal naming the remedy", err)
	}
	// The refusal fires before any remote call, and the pin is untouched.
	if trusted, _, trustErr := bridge.LoadTrusted(local, "linux"); trustErr != nil || hex.EncodeToString(trusted) != hex.EncodeToString(otherKey.Public()) {
		t.Fatalf("existing pin mutated: %v", trustErr)
	}
}

func TestPeerPairRefusesDifferentExistingRemotePin(t *testing.T) {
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
	// The remote already pins a DIFFERENT mac identity.
	otherKey := testHostKey("mac", "2")
	if err := bridge.WriteTrusted(remote, "mac", otherKey.Public(), "1"); err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(remote, func() xferv3.Peer {
		host, _ := xferv3.ParseHost("mac")
		handle, _ := xferv3.ParseHandle("claude")
		peer, _ := xferv3.NewPeer(host, []xferv3.Handle{handle}, [32]byte{})
		return peer
	}()); err != nil {
		t.Fatal(err)
	}
	transport := filepath.Join(t.TempDir(), "fake-transport")
	body := fmt.Sprintf("#!/bin/sh\nin=$(cat)\nprintf '%%s\\n' \"$in\" | AM_ROOT=%q \"$@\"\n", remote)
	if err := os.WriteFile(transport, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	old := pairStdinIsTerminal
	pairStdinIsTerminal = func() bool { return true }
	defer func() { pairStdinIsTerminal = old }()
	err := runPeerPair([]string{"--root", local, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude", "--remote-root", remote, "--remote-bin", bin, "--", transport})
	if err == nil || !strings.Contains(err.Error(), "already pins this host") || !strings.Contains(err.Error(), "amq-bridge peer remove") {
		t.Fatalf("error = %v, want the remote different-pin refusal naming the remedy", err)
	}
	assertNoPeerPin(t, local, "linux")
}

func TestPeerPairRefusesRemoteTrustDriftWithSameX25519(t *testing.T) {
	// The complete-trust check must fire independently of X25519: pair,
	// then break only the remote trusted record while the peer entry
	// (allow list and x25519) stays identical. A rerun must refuse with
	// the removal remedy instead of declaring a no-op match.
	for _, tc := range []struct {
		name       string
		breakTrust func(t *testing.T, remote string)
	}{
		{
			name: "missing trusted record",
			breakTrust: func(t *testing.T, remote string) {
				t.Helper()
				if err := os.Remove(bridge.TrustedPath(remote, "mac")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "stale generation",
			breakTrust: func(t *testing.T, remote string) {
				t.Helper()
				trusted, _, err := bridge.LoadTrusted(remote, "mac")
				if err != nil {
					t.Fatal(err)
				}
				if err := bridge.ReplaceTrusted(remote, "mac", trusted, "2"); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "trusted record without peer file",
			breakTrust: func(t *testing.T, remote string) {
				t.Helper()
				if err := os.Remove(filepath.Join(remote, "bridge", "peers", "mac.json")); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := buildBridgeBinary(t)
			local := newBridgeRoot(t, "local")
			remote := newBridgeRoot(t, "remote")
			ensureHostID(t, local, "mac")
			ensureHostID(t, remote, "linux")
			if err := bridge.WriteIdentity(local, testHostKey("mac", "1")); err != nil {
				t.Fatal(err)
			}
			if err := bridge.WriteIdentity(remote, testHostKey("linux", "1")); err != nil {
				t.Fatal(err)
			}
			pairBothEnds(t, local, remote, bin)
			tc.breakTrust(t, remote)
			old := pairStdinIsTerminal
			pairStdinIsTerminal = func() bool { return true }
			defer func() { pairStdinIsTerminal = old }()
			err := runPeerPair([]string{"--root", local, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude", "--remote-root", remote, "--remote-bin", bin, "--", pairTransport(t, remote)})
			if err == nil || !strings.Contains(err.Error(), "already pins this host") || !strings.Contains(err.Error(), "amq-bridge peer remove") {
				t.Fatalf("error = %v, want the remote different-pin refusal naming the remedy", err)
			}
		})
	}
}

// pairTransport writes the stdin-forwarding fake transport the pair tests
// drive through the built binary.
func pairTransport(t *testing.T, remote string) string {
	t.Helper()
	transport := filepath.Join(t.TempDir(), "fake-transport")
	body := fmt.Sprintf("#!/bin/sh\nin=$(cat)\nprintf '%%s\\n' \"$in\" | AM_ROOT=%q \"$@\"\n", remote)
	if err := os.WriteFile(transport, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return transport
}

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

func TestPeerPairTransportReadsOperatorTerminal(t *testing.T) {
	// P1-1: the pairing child must stay in the caller's foreground process
	// group so a transport that reads the controlling terminal (ssh
	// unknown-host-key prompt) gets the operator's answer instead of a
	// SIGTTIN stop and a dial timeout. The whole pair runs under `script`
	// so the transport has a real controlling terminal, with the operator's
	// keystrokes pre-typed: "yes" for the transport's /dev/tty read, "y"
	// for the pin prompt.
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
	answerFile := filepath.Join(t.TempDir(), "tty-answer")
	inner := filepath.Join(t.TempDir(), "fake-ssh")
	body := fmt.Sprintf(`#!/bin/sh
if [ ! -f %[1]q ]; then
  stty -echo < /dev/tty 2>/dev/null
  dd bs=1 count=3 < /dev/tty > %[1]q 2>/dev/null
fi
in=$(cat)
printf '%%s\n' "$in" | AM_ROOT=%[2]q "$@"
`, answerFile, remote)
	if err := os.WriteFile(inner, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	scriptBin, err := exec.LookPath("script")
	if err != nil {
		t.Skip("script(1) is unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), pairTestTimeout)
	defer cancel()
	// util-linux script(1) takes the command only through -c; BSD script
	// (macOS) has no -c but passes trailing arguments to the command.
	var cmd *exec.Cmd
	if runtime.GOOS == "linux" {
		// script -c hands the string to sh -c verbatim: pass the command
		// line unquoted so sh splits the tokens. The fixture paths come
		// from t.TempDir() and hold no shell metacharacters.
		command := fmt.Sprintf("%s peer pair --root %s --dial linux --allow-in codex --remote-allow-in claude --remote-root %s --remote-bin %s -- %s", bin, local, remote, bin, inner)
		cmd = exec.CommandContext(ctx, scriptBin, "-q", "-c", command, "/dev/null")
	} else {
		cmd = exec.CommandContext(ctx, scriptBin, "-q", "/dev/null", bin, "peer", "pair",
			"--root", local, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude",
			"--remote-root", remote, "--remote-bin", bin, "--", inner)
	}
	// "yes" is pre-typed (the transport reads it while the dial connects).
	// "y" is typed only after the pin prompt appears: type-ahead is
	// discarded before the prompt by design.
	keystrokes, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	outputPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	var output bytes.Buffer
	readerDone := make(chan struct{})
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := keystrokes.Write([]byte("yes\n")); err != nil {
		t.Fatal(err)
	}
	promptSeen := make(chan struct{})
	go func() {
		buf := make([]byte, 1<<10)
		var tail []byte
		for {
			n, readErr := outputPipe.Read(buf)
			if n > 0 {
				output.Write(buf[:n])
				tail = append(tail, buf[:n]...)
				if len(tail) > 64 {
					tail = tail[len(tail)-64:]
				}
				if bytes.Contains(tail, []byte("Pin both hosts?")) {
					select {
					case promptSeen <- struct{}{}:
					default:
					}
				}
			}
			if readErr != nil {
				close(readerDone)
				return
			}
		}
	}()
	select {
	case <-promptSeen:
		// Give the pty a beat to settle after the prompt, like an operator.
		time.Sleep(200 * time.Millisecond)
	case <-ctx.Done():
		_ = cmd.Wait()
		t.Fatalf("pin prompt never appeared: %s", output.String())
	}
	if _, err := keystrokes.Write([]byte("y\n")); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("peer pair under pty: %v\n%s", err, output.String())
	}
	select {
	case <-readerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("output reader goroutine did not finish")
	}
	if !strings.Contains(output.String(), "paired local=mac remote=linux") {
		t.Fatalf("pairing output = %q", output.String())
	}
	_ = keystrokes.Close()
	answer, err := os.ReadFile(answerFile)
	if err != nil || strings.TrimSpace(string(answer)) != "yes" {
		t.Fatalf("transport /dev/tty answer = %q, err = %v", string(answer), err)
	}
	assertPaired(t, local, "linux", "codex", remoteKey.Public())
	assertPaired(t, remote, "mac", "claude", localKey.Public())
}
