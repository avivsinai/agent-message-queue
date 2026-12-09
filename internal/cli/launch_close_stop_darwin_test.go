//go:build darwin

package cli

import (
	"bufio"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestLaunchCloseStopRetiresLiveOwnerlessInjectViaWakeAndCloses(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, _, _ := setupCloseStopSession(t, "collab", "codex", backend)

	const wakePID = 424242
	injector := writeExecutableForTest(t, "injector")
	_, lockPath := installRetireWakeFixture(t, root, "codex", injector, []string{"send", "%1"}, wakePID)
	lock := inspectWakeLock(root, "codex").Lock
	lock.ControlSocket = wakeControlSocketPath(root, "codex", lock.Generation)
	writeWakeLockForTest(t, root, "codex", lock)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return matchingRetireWakeProcess(pid, root, "codex", injector)
	})

	cleanup, stopRequested, markStopped, err := startWakeControlListener(root, "codex", lock)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	go func() {
		<-stopRequested
		markStopped()
	}()

	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
	})
	var got launch.LayoutCloseResult
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || got.Outcome != "closed" || got.Binding != "removed" || len(got.Targets) != 1 || got.Targets[0].WakeState != "retired" || got.Targets[0].Outcome != "closed" || backend.closed != 1 {
		t.Fatalf("apply live inject-via stop: err=%v out=%q closed=%d", err, out, backend.closed)
	}
	if _, statErr := os.Stat(lockPath); !os.IsNotExist(statErr) {
		t.Fatalf("wake lock still exists after close --stop: %v", statErr)
	}
	if _, statErr := os.Stat(wakeTargetPath(root, "codex")); !os.IsNotExist(statErr) {
		t.Fatalf("wake target still exists after close --stop: %v", statErr)
	}
}

func TestLaunchCloseStopEnforcesWaitDeadlineInDarwinCooperativeStop(t *testing.T) {
	// Regression: Darwin cooperative stop must honor the shared --wait context
	// deadline while waiting for the ACK instead of clearing conn.SetDeadline.
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "codex", backend)

	const wakePID = 424242
	injector := writeExecutableForTest(t, "injector")
	_, lockPath := installRetireWakeFixture(t, root, "codex", injector, []string{"send", "%1"}, wakePID)
	lock := inspectWakeLock(root, "codex").Lock
	lock.ControlSocket = wakeControlSocketPath(root, "codex", lock.Generation)
	writeWakeLockForTest(t, root, "codex", lock)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return matchingRetireWakeProcess(pid, root, "codex", injector)
	})

	cleanup, stopRequested, markStopped, err := startWakeControlListener(root, "codex", lock)
	if err != nil {
		t.Fatal(err)
	}
	releaseListener := make(chan struct{})
	t.Cleanup(cleanup)
	go func() {
		select {
		case <-stopRequested:
			<-releaseListener
			markStopped()
		case <-releaseListener:
		}
	}()

	start := time.Now()
	got := launch.CloseLayout(launch.LayoutCloseRequest{
		Root:          pinned,
		Session:       "collab",
		Generation:    binding.LaunchNonce,
		Stop:          true,
		Wait:          150 * time.Millisecond,
		Backends:      map[string]launch.Backend{launch.LauncherTMux: backend},
		CheckRuntime:  checkCloseRuntime,
		PlanStopSeats: planStopCloseSeats,
	})
	elapsed := time.Since(start)
	if got.ExitCode != ExitActionRequired || got.Reason != "stop_indeterminate" || got.Binding != "retained" || len(got.Targets) != 1 || got.Targets[0].WakeState != "unknown" || got.Targets[0].Outcome != "refused" || backend.closed != 0 {
		t.Fatalf("timed-out darwin cooperative stop: %+v closed=%d elapsed=%s", got, backend.closed, elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("darwin cooperative stop did not honor 150ms deadline: elapsed=%s", elapsed)
	}
	if _, statErr := os.Stat(lockPath); statErr != nil {
		t.Fatalf("timed-out stop unexpectedly removed wake lock: %v", statErr)
	}

	// The cooperative stop queued a request but its handler stays active
	// until loopStopped, so this test now releases the fixture and cleanup()
	// waits for accepted handlers. Without this boundary the next subtest
	// replaces the process inspector while the connection still reads it
	// (observed full-package -count=50 race, d3g4).
	close(releaseListener)
	cleanup()

	// Regression: EOF on the control socket after the stop request was written
	// (before the deadline expires) is also indeterminate, never a definite refusal.
	t.Run("eof_before_deadline", func(t *testing.T) {
		eofBackend := &fakeCloseStopBackend{}
		eofRoot, eofPinned, eofBinding := setupCloseStopSession(t, "collab-eof", "codex", eofBackend)
		eofInjector := writeExecutableForTest(t, "injector")
		_, eofLockPath := installRetireWakeFixture(t, eofRoot, "codex", eofInjector, []string{"send", "%1"}, wakePID)
		eofLock := inspectWakeLock(eofRoot, "codex").Lock
		eofLock.ControlSocket = wakeControlSocketPath(eofRoot, "codex", eofLock.Generation)
		writeWakeLockForTest(t, eofRoot, "codex", eofLock)
		stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
			return matchingRetireWakeProcess(pid, eofRoot, "codex", eofInjector)
		})

		agentDir, err := openExistingWakeAgentDir(eofRoot, "codex")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = agentDir.Close() })
		sockName, err := darwinControlSocketName(agentDir, eofLock.ControlSocket)
		if err != nil {
			t.Fatal(err)
		}
		ln, err := listenDarwinUnixAt(agentDir, sockName)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		if err := os.Chmod(eofLock.ControlSocket, 0o600); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			_, _ = bufio.NewReader(conn).ReadString('\n')
			_ = conn.Close()
		}()

		got := launch.CloseLayout(launch.LayoutCloseRequest{
			Root:          eofPinned,
			Session:       "collab-eof",
			Generation:    eofBinding.LaunchNonce,
			Stop:          true,
			Wait:          5 * time.Second,
			Backends:      map[string]launch.Backend{launch.LauncherTMux: eofBackend},
			CheckRuntime:  checkCloseRuntime,
			PlanStopSeats: planStopCloseSeats,
		})
		<-done
		if got.ExitCode != ExitActionRequired || got.Reason != "stop_indeterminate" || got.Binding != "retained" || len(got.Targets) != 1 || got.Targets[0].WakeState != "unknown" || got.Targets[0].Outcome != "refused" || eofBackend.closed != 0 {
			t.Fatalf("eof before deadline: %+v closed=%d", got, eofBackend.closed)
		}
		if _, statErr := os.Stat(eofLockPath); statErr != nil {
			t.Fatalf("eof stop unexpectedly removed wake lock: %v", statErr)
		}
	})
}
