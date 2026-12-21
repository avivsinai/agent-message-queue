//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type fakeCloseStopBackend struct {
	detect     launch.DetectResult
	closed     int
	previewed  int
	rejectPlan bool
	occupied   bool
	onPreview  func()
}

func (f *fakeCloseStopBackend) Detect() launch.DetectResult { return f.detect }
func (f *fakeCloseStopBackend) Create(launch.CreateRequest) (launch.CreateResult, error) {
	return launch.CreateResult{}, nil
}
func (f *fakeCloseStopBackend) Inspect(launch.InspectRequest) (launch.InspectResult, error) {
	return launch.InspectResult{Status: launch.InspectPresent}, nil
}
func (f *fakeCloseStopBackend) Close(req launch.CloseRequest) (launch.CloseResult, error) {
	ids := make([]string, 0, len(req.Binding.Resources.Resources))
	for _, r := range req.Binding.Resources.Resources {
		if id, ok := strings.CutPrefix(r.OpaqueID, "tmux:v1:pane:"); ok {
			ids = append(ids, id)
		}
	}
	if f.rejectPlan {
		result := launch.CloseResult{Outcome: launch.OutcomeActionRequired, Reason: "ownership mismatch", Refused: ids}
		if f.occupied {
			result.Occupied = ids
		}
		return result, nil
	}
	if f.previewed == 0 {
		f.previewed++
		if f.onPreview != nil {
			f.onPreview()
		}
		return launch.CloseResult{Outcome: launch.OutcomeWouldClose, Planned: ids}, nil
	}
	f.closed++
	return launch.CloseResult{Outcome: launch.OutcomeClosed, Closed: ids}, nil
}

func setupCloseStopSession(t *testing.T, session, handle string, backend launch.Backend) (string, *fsq.DeliveryRoot, launch.BindingRecord) {
	t.Helper()
	project, _ := launchCLIFixture(t, session)
	root := filepath.Join(project, defaultCoopRoot, session)
	pinned, err := openLaunchCloseSession(session, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pinned.Close() })
	lease, err := launch.AcquireLease(pinned, "")
	if err != nil {
		t.Fatal(err)
	}
	binding := launch.BindingRecord{
		Version:          1,
		Backend:          launch.LauncherTMux,
		HostIdentity:     "host",
		InstanceIdentity: "instance",
		Profile:          "tmux",
		LaunchNonce:      "019c5a10-75d8-7eef-8db7-5ee77f70eaa5",
		Resources: launch.ResourceIdentitySet{
			Version:   1,
			Resources: []launch.ResourceIdentity{{Agent: handle, OpaqueID: "tmux:v1:pane:%1"}},
		},
	}
	if err := launch.WriteBinding(pinned, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	prevBackends := launchBackends
	launchBackends = func() map[string]launch.Backend {
		return map[string]launch.Backend{launch.LauncherTMux: backend}
	}
	t.Cleanup(func() { launchBackends = prevBackends })
	return root, pinned, binding
}

func writeCloseStopTicket(t *testing.T, root string, pinned *fsq.DeliveryRoot, binding launch.BindingRecord, handle, provider string, execHolder launch.HolderIdentity) {
	t.Helper()
	project := filepath.Dir(filepath.Dir(root))
	writeCloseStopTicketAt(t, root, pinned, binding, handle, provider, execHolder, project, project)
}

func writeCloseStopTicketAt(t *testing.T, root string, pinned *fsq.DeliveryRoot, binding launch.BindingRecord, handle, provider string, execHolder launch.HolderIdentity, project, cwd string) {
	t.Helper()
	lease, err := launch.AcquireLease(pinned, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	providerBin := writeExecutableScriptForTest(t, provider, "#!/bin/sh\nexit 0\n")
	amqBin := writeExecutableScriptForTest(t, "amq", "#!/bin/sh\nexit 0\n")
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle:             handle,
		LaunchNonce:        binding.LaunchNonce,
		Mode:               launch.AdapterModeMint,
		Provider:           provider,
		Backend:            launch.LauncherTMux,
		Profile:            binding.Profile,
		ProjectRoot:        project,
		SessionRoot:        root,
		Cwd:                cwd,
		ProviderExecutable: providerBin,
		AMQExecutable:      amqBin,
		TargetArgv:         []string{providerBin},
		State:              launch.ExecutionAcknowledged,
		Reason:             "acknowledged",
	})
	if err != nil {
		t.Fatal(err)
	}
	ticket.RecoverExitedSeat = true
	ticket.TmuxPane = &launch.TmuxSeatProcess{
		Session:     "$1",
		Window:      "@1",
		Pane:        "%1",
		LayoutNonce: binding.LaunchNonce,
		Server:      execHolder,
		PaneProcess: execHolder,
		Exec:        execHolder,
	}
	if err := launch.WriteExecutionTicket(pinned, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestLaunchCloseStopFlagValidation(t *testing.T) {
	launchCLIFixture(t, "collab")
	for _, args := range [][]string{
		{"close", "--session", "collab", "--wait", "5s", "--json"},
		{"close", "--session", "collab", "--stop", "--wait", "0s", "--json"},
		{"close", "--session", "collab", "--stop", "--wait", "121s", "--json"},
	} {
		out, _, err := captureEnvOutput(t, func() error { return runLaunch(args) })
		var got launch.LayoutCloseResult
		if GetExitCode(err) != ExitUsage || json.Unmarshal([]byte(out), &got) != nil || got.ExitCode != ExitUsage {
			t.Fatalf("args=%v: err=%v out=%q", args, err, out)
		}
	}
}

func TestLaunchCloseStopDryRunOwnerlessInjectViaWake(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, _, _ := setupCloseStopSession(t, "collab", "claude", backend)

	const wakePID = 424242
	injector := writeExecutableForTest(t, "injector")
	_, lockPath := installRetireWakeFixture(t, root, "claude", injector, []string{"send", "%1"}, wakePID)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return matchingRetireWakeProcess(pid, root, "claude", injector)
	})

	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--dry-run", "--json"})
	})
	var preview launch.LayoutCloseResult
	if err != nil || json.Unmarshal([]byte(out), &preview) != nil || preview.Outcome != "would_close" || !preview.Stop || preview.WaitSeconds != 15 || len(preview.Targets) != 1 || preview.Targets[0].WakeState != "would_retire" || preview.Targets[0].StopState != "already_exited" || backend.closed != 0 {
		t.Fatalf("dry-run stop: err=%v out=%q closed=%d", err, out, backend.closed)
	}
	if _, statErr := os.Stat(lockPath); statErr != nil {
		t.Fatalf("dry-run removed wake lock: %v", statErr)
	}
}

func writeOwnerBoundWakeForTest(t *testing.T, root, handle, generation string, owner wakeOwner, wakePID int) string {
	t.Helper()
	injector := writeExecutableForTest(t, "injector")
	target := mustNewWakeTargetForTest(t, root, handle, injector, []string{"send"})
	target.Owner = &owner
	if err := writeWakeTarget(root, handle, target); err != nil {
		t.Fatal(err)
	}
	lock := bindWakeLockToTarget(wakeLock{
		PID:          wakePID,
		Root:         canonicalWakeRoot(root),
		Agent:        handle,
		TTY:          "unknown",
		ProcessStart: "1700000000.000000002",
		BootID:       owner.BootID,
		Executable:   "/opt/homebrew/bin/amq",
		Args:         []string{"/opt/homebrew/bin/amq", "wake", "--root", root, "--me", handle},
		OwnerSchema:  wakeOwnerLockSchema,
		Owner:        &owner,
		Generation:   generation,
	}, target)
	lock.WakeMode = wakeOwnerWakeMode
	lockPath := writeWakeLockExactForTest(t, root, handle, lock)
	if err := os.Chmod(lockPath, wakeOwnerLockFileMode); err != nil {
		t.Fatal(err)
	}
	return lockPath
}

func deadSeatHolderForTest(t *testing.T) launch.HolderIdentity {
	t.Helper()
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	bootID := self.BootID
	if bootID == "" {
		bootID = "019c5a10-75d8-7eef-8db7-5ee77f70eabb"
	}
	return launch.HolderIdentity{
		PID:          cmd.Process.Pid,
		ProcessStart: "1700000000.000000001",
		BootID:       bootID,
		PIDNamespace: self.PIDNamespace,
	}
}

func TestLaunchCloseStopRecoversDeadOwnerBoundWakeAndCloses(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "claude", backend)

	// Record an exited seat process in the execution ticket matching the dead wake owner.
	execHolder := deadSeatHolderForTest(t)
	writeCloseStopTicket(t, root, pinned, binding, "claude", launch.ClaudeProvider, execHolder)

	owner := wakeOwner{PID: execHolder.PID, ProcessStart: execHolder.ProcessStart, BootID: execHolder.BootID, SessionID: 100}
	lockPath := writeOwnerBoundWakeForTest(t, root, "claude", "owner-gen-dead-1", owner, 61616)

	oldObserve := observeAuthoritativeWakeOwner
	observeAuthoritativeWakeOwner = func(got wakeOwner) (wakeOwnerObservation, error) {
		return wakeOwnerObservation{State: wakeOwnerDead, Reason: "test dead owner"}, nil
	}
	t.Cleanup(func() { observeAuthoritativeWakeOwner = oldObserve })
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: false}
	})

	// Dry-run reports would_recover_stale and preserves lock and binding.
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--dry-run", "--json"})
	})
	var preview launch.LayoutCloseResult
	if err != nil || json.Unmarshal([]byte(out), &preview) != nil || preview.Outcome != "would_close" || len(preview.Targets) != 1 || preview.Targets[0].WakeState != "would_recover_stale" || backend.closed != 0 {
		t.Fatalf("dry-run dead-owner: err=%v out=%q closed=%d", err, out, backend.closed)
	}
	if _, statErr := os.Stat(lockPath); statErr != nil {
		t.Fatalf("dry-run removed lock: %v", statErr)
	}

	// Apply recovers the dead-owner wake under exact CAS, closes layout, and removes binding.
	backend.previewed = 0
	out, _, err = captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
	})
	var applied launch.LayoutCloseResult
	if err != nil || json.Unmarshal([]byte(out), &applied) != nil || applied.Outcome != "closed" || applied.Binding != "removed" || len(applied.Targets) != 1 || applied.Targets[0].WakeState != "recovered" || applied.Targets[0].Outcome != "closed" || backend.closed != 1 {
		t.Fatalf("apply dead-owner: err=%v out=%q closed=%d", err, out, backend.closed)
	}
	if _, statErr := os.Stat(lockPath); !os.IsNotExist(statErr) {
		t.Fatalf("apply left dead-owner lock: %v", statErr)
	}
}

func TestLaunchCloseStopRefusesRawWakeAndForeignOwnerWake(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, _, _ := setupCloseStopSession(t, "collab", "claude", backend)

	const pid = 4242
	const path = "/example/amq"
	writeWakeLockForTest(t, root, "claude", wakeLock{PID: pid, ProcessStart: "start", Executable: path, Generation: "raw-gen-1"})
	stubInspectWakeProcess(t, func(int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "start", Executable: path, Args: []string{path, "wake", "--root", root, "--me", "claude"}}
	})
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
	})
	var got launch.LayoutCloseResult
	if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &got) != nil || got.Reason != "wake_retire_unsupported" || got.Binding != "retained" || backend.closed != 0 {
		t.Fatalf("raw wake refusal: err=%v out=%q closed=%d", err, out, backend.closed)
	}

	owner := wakeOwner{PID: 99999, ProcessStart: "1700000000.000000001", BootID: "019c5a10-75d8-7eef-8db7-5ee77f70eabb", SessionID: 123}
	writeOwnerBoundWakeForTest(t, root, "claude", "owner-gen-1", owner, pid)
	out, _, err = captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
	})
	got = launch.LayoutCloseResult{}
	if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &got) != nil || got.Reason != "wake_foreign_owner" || got.Binding != "retained" || backend.closed != 0 {
		t.Fatalf("foreign owner wake refusal: err=%v out=%q closed=%d", err, out, backend.closed)
	}
}

func TestRecoverOwnerWakeIfMatchEnforcesOwnerAndGenerationCAS(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatal(err)
	}
	owner := wakeOwner{PID: 51515, ProcessStart: "1700000000.000000001", BootID: "019c5a10-75d8-7eef-8db7-5ee77f70eabb", SessionID: 100}
	lockPath := writeOwnerBoundWakeForTest(t, root, "claude", "gen-actual", owner, 61616)

	oldObserve := observeAuthoritativeWakeOwner
	observeAuthoritativeWakeOwner = func(got wakeOwner) (wakeOwnerObservation, error) {
		return wakeOwnerObservation{State: wakeOwnerDead, Reason: "test dead owner"}, nil
	}
	t.Cleanup(func() { observeAuthoritativeWakeOwner = oldObserve })
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: false}
	})

	// Mismatched generation must refuse and preserve the claim untouched.
	res, err := recoverOwnerWakeIfMatch(context.Background(), root, "claude", wakeOwnerRecoverExpect{
		Owner:      owner,
		Generation: "gen-stale",
	})
	if err == nil || res.Status != "refused" || !strings.Contains(res.Reason, "changed before recovery") {
		t.Fatalf("mismatched generation: res=%+v err=%v", res, err)
	}
	if _, statErr := os.Stat(lockPath); statErr != nil {
		t.Fatalf("mismatched generation deleted lock: %v", statErr)
	}

	// Exact owner and generation match recovers and removes the stale dead-owner claim.
	res, err = recoverOwnerWakeIfMatch(context.Background(), root, "claude", wakeOwnerRecoverExpect{
		Owner:      owner,
		Generation: "gen-actual",
	})
	if err != nil || res.Status != "recovered" {
		t.Fatalf("exact CAS recovery: res=%+v err=%v", res, err)
	}
	if _, statErr := os.Stat(lockPath); !os.IsNotExist(statErr) {
		t.Fatalf("exact CAS recovery left lock: %v", statErr)
	}
}

// Review finding: an external inject-via wake can write while the Pi bridge
// shuts down, so model-only replacement must refuse before native stop.
func TestPlanModelReplacementRefusesExternalInjectViaWake(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "coder", backend)
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	writeCloseStopTicket(t, root, pinned, binding, "coder", launch.PiProvider, holder)
	injector := writeExecutableForTest(t, "injector")
	installRetireWakeFixture(t, root, "coder", injector, []string{"send", "%1"}, 424242)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return matchingRetireWakeProcess(pid, root, "coder", injector)
	})
	request := launch.StopSeatsRequest{Root: pinned, Binding: binding, ModelOnlyReplacement: true,
		Targets: []launch.LayoutCloseTarget{{Handle: "coder", Resource: "tmux:v1:pane:%1", StopState: "still_running"}}}
	plan, _, reason, err := planStopCloseSeats(request)
	if err == nil || reason != "wake_retire_unsupported" || plan != nil {
		t.Fatalf("external wake model replacement: plan=%v reason=%q err=%v", plan, reason, err)
	}
	request.ModelOnlyReplacement = false
	request.Targets = []launch.LayoutCloseTarget{{Handle: "coder", Resource: "tmux:v1:pane:%1", StopState: "still_running"}}
	ordinary, _, reason, err := planStopCloseSeats(request)
	if err != nil || reason != "" || ordinary == nil {
		t.Fatalf("ordinary close changed: plan=%v reason=%q err=%v", ordinary, reason, err)
	}
}

func TestLaunchCloseStopRefusesLiveChildSeatProcess(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "claude", backend)
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	holder, err := launch.HolderOf(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	writeCloseStopTicket(t, root, pinned, binding, "claude", launch.ClaudeProvider, holder)

	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
	})
	var got launch.LayoutCloseResult
	if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &got) != nil || got.Reason != "stop_preconditions_unproven" || got.Binding != "retained" || len(got.Targets) != 1 || got.Targets[0].StopState != "still_running" || backend.closed != 0 {
		t.Fatalf("live claude seat under --stop: err=%v out=%q closed=%d", err, out, backend.closed)
	}
}

func TestLaunchCloseStopReportsLiveSeatWhenBackendRefusesClose(t *testing.T) {
	// Regression: #2665 acceptance reported a live Pi pane as already_exited
	// when the tmux vacancy preview refused close before execidentity publication.
	for _, tc := range []struct {
		name     string
		occupied bool
		want     string
	}{
		{name: "occupied", occupied: true, want: "still_running"},
		{name: "vacancy check failed", want: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &fakeCloseStopBackend{rejectPlan: true, occupied: tc.occupied}
			root, pinned, binding := setupCloseStopSession(t, "collab", "coder", backend)
			self, err := launch.HolderOf(os.Getpid())
			if err != nil {
				t.Fatal(err)
			}
			writeCloseStopTicket(t, root, pinned, binding, "coder", launch.PiProvider, self)
			// The accepted fake-Pi launch had a joined-seat ticket, without the older
			// TmuxPane process anchor synthesized by writeCloseStopTicket.
			lease, err := launch.AcquireLease(pinned, binding.LaunchNonce)
			if err != nil {
				t.Fatal(err)
			}
			if err := lease.LockHandles("coder"); err != nil {
				t.Fatal(err)
			}
			ticket, err := launch.LoadExecutionTicket(pinned, "coder")
			if err != nil {
				t.Fatal(err)
			}
			ticket.TmuxPane = nil
			ticket.SeatLayoutNonce = binding.LaunchNonce
			if err := launch.WriteExecutionTicket(pinned, lease, ticket); err != nil {
				t.Fatal(err)
			}
			if err := lease.Release(); err != nil {
				t.Fatal(err)
			}

			out, _, err := captureEnvOutput(t, func() error {
				return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
			})
			var got launch.LayoutCloseResult
			if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &got) != nil || got.Reason != "ownership_unverified" || got.Binding != "retained" || len(got.Targets) != 1 || got.Targets[0].StopState != tc.want || got.Targets[0].Outcome != "refused" || backend.closed != 0 {
				t.Fatalf("Pi seat backend refusal: err=%v out=%q closed=%d", err, out, backend.closed)
			}
		})
	}
}

func TestLaunchCloseStopRefusesWakeDriftDuringBackendPreview(t *testing.T) {
	// Regression: preflight wake plan must remain immutable across backend preview
	// so a new wake or replacement generation appearing before apply is refused.
	t.Run("new_wake_after_no_wake_preflight", func(t *testing.T) {
		backend := &fakeCloseStopBackend{}
		root, _, _ := setupCloseStopSession(t, "collab", "claude", backend)
		injector := writeExecutableForTest(t, "injector")
		const wakePID = 424242
		var lockPath string
		backend.onPreview = func() {
			_, lockPath = installRetireWakeFixture(t, root, "claude", injector, []string{"send", "%1"}, wakePID)
		}
		stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
			return matchingRetireWakeProcess(pid, root, "claude", injector)
		})

		out, _, err := captureEnvOutput(t, func() error {
			return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
		})
		var got launch.LayoutCloseResult
		if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &got) != nil || got.Reason != "wake_changed" || got.Binding != "retained" || backend.closed != 0 {
			t.Fatalf("new wake after preflight: err=%v out=%q closed=%d", err, out, backend.closed)
		}
		if _, statErr := os.Stat(lockPath); statErr != nil {
			t.Fatalf("new wake lock was unexpectedly removed: %v", statErr)
		}
	})

	t.Run("generation_replaced_during_preview", func(t *testing.T) {
		backend := &fakeCloseStopBackend{}
		root, pinned, binding := setupCloseStopSession(t, "collab", "claude", backend)
		execHolder := deadSeatHolderForTest(t)
		writeCloseStopTicket(t, root, pinned, binding, "claude", launch.ClaudeProvider, execHolder)
		owner := wakeOwner{PID: execHolder.PID, ProcessStart: execHolder.ProcessStart, BootID: execHolder.BootID, SessionID: 100}
		lockPath := writeOwnerBoundWakeForTest(t, root, "claude", "owner-gen-1", owner, 61616)

		oldObserve := observeAuthoritativeWakeOwner
		observeAuthoritativeWakeOwner = func(got wakeOwner) (wakeOwnerObservation, error) {
			return wakeOwnerObservation{State: wakeOwnerDead, Reason: "test dead owner"}, nil
		}
		t.Cleanup(func() { observeAuthoritativeWakeOwner = oldObserve })
		stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
			return wakeProcessInfo{PID: pid, Running: false}
		})

		backend.onPreview = func() {
			if err := os.Remove(lockPath); err != nil {
				t.Errorf("remove initial owner lock: %v", err)
				return
			}
			writeOwnerBoundWakeForTest(t, root, "claude", "owner-gen-2", owner, 61617)
		}

		out, _, err := captureEnvOutput(t, func() error {
			return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
		})
		var got launch.LayoutCloseResult
		if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &got) != nil || got.Reason != "wake_changed" || got.Binding != "retained" || backend.closed != 0 {
			t.Fatalf("replaced generation during preview: err=%v out=%q closed=%d", err, out, backend.closed)
		}
		if cur := inspectWakeLock(root, "claude"); !cur.Exists || cur.Lock.Generation != "owner-gen-2" {
			t.Fatalf("replacement generation lock not preserved: %+v", cur)
		}
		if _, statErr := os.Stat(lockPath); statErr != nil {
			t.Fatalf("replacement lock missing: %v", statErr)
		}
	})
}

func TestRecoverOwnerWakeIfMatchPreservesOrphanTargetsWithoutVerifiedStopOrDigest(t *testing.T) {
	// Regression: absent-claim CAS recovery must never delete an orphan target
	// before this invocation performed a verified stop, and after a verified stop
	// must refuse any replacement target whose digest differs from the authorized one.
	t.Run("pre_stop_absent_claim_refuses_orphan_target", func(t *testing.T) {
		root := secureTempDirForTest(t)
		if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
			t.Fatal(err)
		}
		owner := wakeOwner{PID: 51515, ProcessStart: "1700000000.000000001", BootID: "019c5a10-75d8-7eef-8db7-5ee77f70eabb", SessionID: 100}
		injector := writeExecutableForTest(t, "injector")
		target := mustNewWakeTargetForTest(t, root, "claude", injector, []string{"send"})
		target.Owner = &owner
		if err := writeWakeTarget(root, "claude", target); err != nil {
			t.Fatal(err)
		}
		digest, err := wakeTargetDigest(target)
		if err != nil {
			t.Fatal(err)
		}
		res, err := recoverOwnerWakeIfMatch(context.Background(), root, "claude", wakeOwnerRecoverExpect{
			Owner:        owner,
			Generation:   "gen-vanished",
			TargetDigest: digest,
		})
		if err == nil || res.Status != "refused" || !strings.Contains(res.Reason, "changed before recovery") {
			t.Fatalf("pre-stop orphan target: res=%+v err=%v", res, err)
		}
		if _, statErr := os.Stat(wakeTargetPath(root, "claude")); statErr != nil {
			t.Fatalf("pre-stop orphan target was deleted: %v", statErr)
		}
	})

	t.Run("post_stop_replacement_target_different_digest_refused", func(t *testing.T) {
		root := secureTempDirForTest(t)
		if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
			t.Fatal(err)
		}
		owner := wakeOwner{PID: 51515, ProcessStart: "1700000000.000000001", BootID: "019c5a10-75d8-7eef-8db7-5ee77f70eabb", SessionID: 100}
		lockPath := writeOwnerBoundWakeForTest(t, root, "claude", "gen-live-1", owner, 61616)
		saved, exists, err := readWakeTarget(root, "claude")
		if err != nil || !exists {
			t.Fatalf("read initial wake target: exists=%v err=%v", exists, err)
		}
		origDigest, err := wakeTargetDigest(saved)
		if err != nil {
			t.Fatal(err)
		}

		oldObserve := observeAuthoritativeWakeOwner
		observeAuthoritativeWakeOwner = func(got wakeOwner) (wakeOwnerObservation, error) {
			return wakeOwnerObservation{State: wakeOwnerDead, Reason: "test dead owner"}, nil
		}
		t.Cleanup(func() { observeAuthoritativeWakeOwner = oldObserve })

		otherInjector := writeExecutableForTest(t, "other-injector")
		prepareStop := func(scope *wakeMutationScope, expected wakeLockInspection) (authoritativeWakeStopCapability, error) {
			expected.Status = wakeLockValid
			expected.IdentityConfirmed = true
			return authoritativeWakeStopCapability{
				Inspection: expected,
				stopCtx: func(ctx context.Context, auth wakeOwnerReleaseAuthorization) error {
					if err := os.Remove(lockPath); err != nil {
						return err
					}
					replacement := mustNewWakeTargetForTest(t, root, "claude", otherInjector, []string{"send", "replacement"})
					replacement.Owner = &owner
					return writeWakeTarget(root, "claude", replacement)
				},
			}, nil
		}
		res, err := recoverOwnerWakeWithOptions(context.Background(), root, "claude", prepareStop, &wakeOwnerRecoverExpect{
			Owner:        owner,
			Generation:   "gen-live-1",
			TargetDigest: origDigest,
		})
		if err == nil || res.Status != "refused" || !strings.Contains(res.Reason, "wake target changed before recovery") {
			t.Fatalf("post-stop replacement target: res=%+v err=%v", res, err)
		}
		after, exists, readErr := readWakeTarget(root, "claude")
		if readErr != nil || !exists || after.InjectVia != otherInjector {
			t.Fatalf("replacement target was not preserved: exists=%v err=%v target=%+v", exists, readErr, after)
		}
	})
}
