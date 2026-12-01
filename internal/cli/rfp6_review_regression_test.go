//go:build darwin || linux

package cli

import (
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// #1780: an early startup refusal must not wait for a signal observer that never started.
func TestRunWakeLoopLogsEarlyStartupError(t *testing.T) {
	root := secureTempDirForTest(t)
	oldStderr, read, write := captureWakeEndOutputForTest(t)
	err := runWakeLoopWithSignals(wakeConfig{
		root: root, me: "codex", wakeOwner: &wakeOwner{},
		attentionIsTTY: func() bool { return false },
	}, make(chan os.Signal))
	if err == nil || !strings.Contains(err.Error(), "retained agent directory") {
		t.Fatalf("return = %v, want a retained-directory refusal", err)
	}
	got := restoreWakeEndOutputForTest(t, oldStderr, read, write)
	if !strings.HasSuffix(got, "amq wake: ended: error: wake loop requires a retained agent directory capability") {
		t.Fatalf("wake log = %q, want startup error", got)
	}
}

// #1780: a lost owner observation is not proof of harness exit.
func TestRunWakeWithLoopLogsObservationFailure(t *testing.T) {
	root := secureTempDirForTest(t)
	ensureCoopWakeMailboxForTest(t, root, "codex")
	owner := currentAuthoritativeOwnerForCoopWakeTest(t)
	encoded, err := encodeWakeOwnerEnv(owner)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(envWakeOwner, encoded)
	t.Setenv(envWakePrivateStopFD, "")
	monitor := newWakeOwnerObservationMonitor(nil)
	oldObserve := observeAuthoritativeWakeOwner
	oldTerminal := bindWakeTerminalAuthorityForWake
	ready := make(chan struct{})
	observeAuthoritativeWakeOwner = func(got wakeOwner) (wakeOwnerObservation, error) {
		return wakeOwnerObservation{State: wakeOwnerSame, monitor: monitor}, nil
	}
	bindWakeTerminalAuthorityForWake = func(generation wakeLockInspection, stop <-chan struct{}) (*wakeTerminalAuthority, error) {
		return &wakeTerminalAuthority{generation: generation, controlStop: stop}, nil
	}
	t.Cleanup(func() {
		observeAuthoritativeWakeOwner = oldObserve
		bindWakeTerminalAuthorityForWake = oldTerminal
	})
	oldStderr, read, write := captureWakeEndOutputForTest(t)
	done := make(chan error, 1)
	go func() {
		done <- runWakeWithLoop([]string{
			"--root", root, "--me", "codex", "--inject-mode", wakeInjectModeNone, "--interrupt=false",
		}, func(cfg wakeConfig) error {
			originalPrepared := cfg.onPrepared
			cfg.onPrepared = func(w wakeAdmissionWatcher) error {
				if err := originalPrepared(w); err != nil {
					return err
				}
				close(ready)
				return nil
			}
			return runWakeLoopWithSignals(cfg, make(chan os.Signal))
		})
	}()
	select {
	case <-ready:
		monitor.finish(errors.New("kqueue read failed"))
	case err := <-done:
		t.Fatalf("wake exited before the observation error: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("wake not ready")
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "requested wake owner observation failed: kqueue read failed") {
		t.Fatalf("return = %v, want the exact observation failure", err)
	}
	got := restoreWakeEndOutputForTest(t, oldStderr, read, write)
	if !strings.Contains(got, "amq wake: ended: error: kqueue read failed") || strings.Contains(got, "harness exited") {
		t.Fatalf("wake log = %q, want observation failure not harness exit", got)
	}
}

// #1780: a fatal return must not be relabelled as a concurrent clean signal stop.
func TestRunWakeLoopLogsReturnedErrorOverSignal(t *testing.T) {
	root := secureTempDirForTest(t)
	ensureCoopWakeMailboxForTest(t, root, "codex")
	signals := make(chan os.Signal, 1)
	ready := make(chan struct{})
	cfg := endedTestConfig(t, root, nil, ready)
	cfg.testSignalReturnErr = errors.New("terminal authority revoked")
	oldStderr, read, write := captureWakeEndOutputForTest(t)
	done := make(chan error, 1)
	go func() { done <- runWakeLoopWithSignals(cfg, signals) }()
	awaitEndedTestReady(t, ready, done)
	signals <- syscall.SIGHUP
	if err := <-done; err == nil || !strings.Contains(err.Error(), "terminal authority revoked") {
		t.Fatalf("return = %v, want the fatal stop error", err)
	}
	got := restoreWakeEndOutputForTest(t, oldStderr, read, write)
	if !strings.HasSuffix(got, "amq wake: ended: error: terminal authority revoked") {
		t.Fatalf("wake log = %q, want the returned error over the clean signal", got)
	}
}

func captureWakeEndOutputForTest(t *testing.T) (*os.File, *os.File, *os.File) {
	t.Helper()
	old := os.Stderr
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = write
	t.Cleanup(func() {
		os.Stderr = old
		_ = read.Close()
		_ = write.Close()
	})
	return old, read, write
}

func restoreWakeEndOutputForTest(t *testing.T, old, read, write *os.File) string {
	t.Helper()
	os.Stderr = old
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	_ = read.Close()
	return strings.TrimSpace(string(data))
}
