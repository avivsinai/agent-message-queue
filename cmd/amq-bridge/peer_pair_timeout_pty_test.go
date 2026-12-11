//go:build unix

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
)

// TestPeerPairTimeoutReapsWrapperGrandchildAndEcho runs a pairing transport
// that (a) turns terminal echo off the way ssh does at a password prompt and
// (b) leaves a grandchild that reads /dev/tty behind it. The pair must time
// out, kill the whole transport group (grandchild included), and hand the
// terminal back with echo on. The two assertions are the regression tests
// for the two defects the review found in the foreground pairing path.
func TestPeerPairTimeoutReapsWrapperGrandchildAndRestoresEcho(t *testing.T) {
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
	pidFile := filepath.Join(t.TempDir(), "reader-pid")
	inner := filepath.Join(t.TempDir(), "fake-ssh")
	// The wrapper mimics gcloud-style transports: a grandchild that reads
	// /dev/tty after the wrapper exits, and echo dropped for a password
	// prompt the timeout must interrupt.
	// The wrapper mimics gcloud-style transports: echo dropped for a
	// password prompt, a HUP-immune grandchild that reads /dev/tty and
	// holds the stderr pipe, and a foreground hang the timeout must
	// interrupt.
	body := `#!/bin/sh
stty -echo < /dev/tty 2>/dev/null
sh -c 'echo $$ > %PID%; trap "" HUP; dd bs=1 count=1 < /dev/tty > /dev/null 2>&1; sleep 30' &
exec sleep 30
`
	body = replaceAll(body, "%PID%", pidFile)
	if err := os.WriteFile(inner, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	scriptBin, err := exec.LookPath("script")
	if err != nil {
		t.Skip("script(1) is unavailable")
	}
	// The pair must hit its 1 s timeout: the transport never answers.
	// The pair must hit its 1 s timeout: the transport never answers. The
	// command line stays unquoted: util-linux script -c passes it to sh -c
	// verbatim, and the fixture paths hold no shell metacharacters.
	outer := fmt.Sprintf("%s peer pair --root %s --dial linux --allow-in codex --remote-allow-in claude --remote-root %s --remote-bin %s --timeout 1s -- %s 2>/dev/null; rc=$?; echo RC=$rc; stty -a < /dev/tty",
		bin, local, remote, bin, inner)
	var cmd *exec.Cmd
	if runtime.GOOS == "linux" {
		cmd = exec.Command(scriptBin, "-q", "-e", "-c", outer, "/dev/null")
	} else {
		cmd = exec.Command(scriptBin, "-q", "/dev/null", "sh", "-c", outer)
	}
	outputPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	var output bytes.Buffer
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	readerDone := make(chan struct{})
	go func() {
		buf := make([]byte, 1<<10)
		for {
			n, readErr := outputPipe.Read(buf)
			if n > 0 {
				output.Write(buf[:n])
			}
			if readErr != nil {
				close(readerDone)
				return
			}
		}
	}()
	waitErr := cmd.Wait()
	<-readerDone
	text := output.String()
	if !strings.Contains(text, "RC=4") {
		t.Fatalf("pair with unresponsive transport did not time out (want rc 4): %v\n%s", waitErr, text)
	}
	// The grandchild must be gone: the group kill covers the wrapper's
	// children, and the stderr close bounds the wait itself.
	raw, readErr := os.ReadFile(pidFile)
	if readErr != nil || strings.TrimSpace(string(raw)) == "" {
		t.Fatalf("grandchild pid file missing or empty (readErr=%v): grandchild never started", readErr)
	}
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw)))
	if convErr != nil {
		t.Fatalf("grandchild pid %q: %v", raw, convErr)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		time.Sleep(300 * time.Millisecond)
		if err := syscall.Kill(pid, 0); err == nil {
			t.Fatalf("tty-reading grandchild %d survived the timeout", pid)
		}
	} else {
		t.Logf("grandchild %d already gone: %v", pid, err)
	}
	// Echo must be back on after the timeout: the bridge restores termios.
	if !strings.Contains(text, "echo") || strings.Contains(text, "-echo ") {
		t.Fatalf("terminal echo not restored after timeout:\n%s", text)
	}
}

func replaceAll(s string, pairs ...string) string {
	for i := 0; i+1 < len(pairs); i += 2 {
		s = strings.ReplaceAll(s, pairs[i], pairs[i+1])
	}
	return s
}
