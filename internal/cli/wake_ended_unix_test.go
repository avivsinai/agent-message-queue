//go:build darwin || linux

package cli

import (
	"bytes"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestRunWakeLoopLogsTerminateSignal(t *testing.T) {
	root := secureTempDirForTest(t)
	ensureCoopWakeMailboxForTest(t, root, "codex")
	signals := make(chan os.Signal, 1)
	ownerExited := make(chan struct{})
	ready := make(chan struct{})
	oldStderr := os.Stderr
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.Stderr = oldStderr
		_ = read.Close()
		_ = write.Close()
	})
	var output bytes.Buffer
	var copied sync.WaitGroup
	copied.Add(1)
	go func() {
		_, _ = io.Copy(&output, read)
		copied.Done()
	}()
	os.Stderr = write
	done := make(chan error, 1)
	go func() {
		done <- runWakeLoopWithSignals(endedTestConfig(t, root, ownerExited, ready), signals)
	}()
	awaitEndedTestReady(t, ready, done)
	signals <- syscall.SIGTERM
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SIGTERM did not end the loop")
	}
	os.Stderr = oldStderr
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	copied.Wait()
	if got := strings.TrimSpace(output.String()); strings.Count(got, "amq wake: ended:") != 1 || !strings.HasSuffix(got, "amq wake: ended: signal terminated") {
		t.Fatalf("wake log = %q, want one final SIGTERM line", got)
	}
}

func TestRunWakeLoopLogsHarnessExit(t *testing.T) {
	root := secureTempDirForTest(t)
	ensureCoopWakeMailboxForTest(t, root, "codex")
	owner := currentAuthoritativeOwnerForCoopWakeTest(t)
	encoded, err := encodeWakeOwnerEnv(owner)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(envWakeOwner, encoded)
	t.Setenv(envWakePrivateStopFD, "")
	oldObserve := observeAuthoritativeWakeOwner
	oldTerminal := bindWakeTerminalAuthorityForWake
	observationDone := make(chan struct{})
	ready := make(chan struct{})
	observeAuthoritativeWakeOwner = func(got wakeOwner) (wakeOwnerObservation, error) {
		return wakeOwnerObservation{
			State: wakeOwnerSame,
			done:  observationDone,
		}, nil
	}
	bindWakeTerminalAuthorityForWake = func(
		generation wakeLockInspection,
		stop <-chan struct{},
	) (*wakeTerminalAuthority, error) {
		return &wakeTerminalAuthority{generation: generation, controlStop: stop}, nil
	}
	t.Cleanup(func() {
		observeAuthoritativeWakeOwner = oldObserve
		bindWakeTerminalAuthorityForWake = oldTerminal
	})
	var output bytes.Buffer
	oldStderr := os.Stderr
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.Stderr = oldStderr
		_ = read.Close()
		_ = write.Close()
	})
	var copied sync.WaitGroup
	copied.Add(1)
	go func() {
		_, _ = io.Copy(&output, read)
		copied.Done()
	}()
	os.Stderr = write
	done := make(chan error, 1)
	go func() {
		done <- runWakeWithLoop([]string{
			"--root", root, "--me", "codex",
			"--inject-mode", wakeInjectModeNone,
			"--interrupt=false",
		}, func(cfg wakeConfig) error {
			if cfg.ownerExited != observationDone {
				return os.ErrInvalid
			}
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
		close(observationDone)
	case err := <-done:
		t.Fatalf("wake ended before readiness: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("wake did not become ready")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	os.Stderr = oldStderr
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	copied.Wait()
	if got := strings.TrimSpace(output.String()); strings.Count(got, "amq wake: ended:") != 1 || !strings.HasSuffix(got, "amq wake: ended: harness exited") {
		t.Fatalf("wake log = %q, want one final harness-exit line", got)
	}
}

func endedTestConfig(t *testing.T, root string, ownerExited <-chan struct{}, ready chan<- struct{}) wakeConfig {
	t.Helper()
	return wakeConfig{
		root: root, me: "codex", retainedAgent: retainedWakeAgentDirForTest(t, root, "codex"),
		wakeOwner: &wakeOwner{}, injectMode: wakeInjectModeNone,
		controlStop: ownerExited, ownerExited: ownerExited,
		onPrepared: func(wakeAdmissionWatcher) error {
			close(ready)
			return nil
		},
		maintenanceTicks:  make(chan time.Time),
		preconditionCheck: func(*wakeConfig) error { return nil },
		attentionIsTTY:    func() bool { return false },
	}
}

func awaitEndedTestReady(t *testing.T, ready <-chan struct{}, done <-chan error) {
	t.Helper()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("wake exited before readiness: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("wake did not become ready")
	}
}
