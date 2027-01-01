//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type fakeCloseStopBackend struct {
	detect     launch.DetectResult
	closed     int
	previewed  int
	previews   int // previews before the close; zero means one
	rejectPlan bool
	occupied   bool
	absent     bool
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
	if f.previewed < max(f.previews, 1) {
		f.previewed++
		if f.onPreview != nil {
			f.onPreview()
		}
		if f.absent {
			return launch.CloseResult{Outcome: launch.OutcomeWouldClose, Absent: ids}, nil
		}
		return launch.CloseResult{Outcome: launch.OutcomeWouldClose, Planned: ids}, nil
	}
	f.closed++
	if f.absent {
		return launch.CloseResult{Outcome: launch.OutcomeClosed, Absent: ids}, nil
	}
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

func writeCloseStopTicketAt(t *testing.T, root string, pinned *fsq.DeliveryRoot, binding launch.BindingRecord, handle, provider string, execHolder launch.HolderIdentity, project, cwd string, edits ...func(*launch.ExecutionTicket)) {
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
	for _, edit := range edits {
		edit(&ticket)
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

// Review finding: an owner-bound wake must not adopt a fresh ticket's execution fallback.
func TestLaunchCloseStopFreshTicketKeepsForeignOwnerWake(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "claude", backend)
	execHolder := deadSeatHolderForTest(t)
	project := filepath.Dir(filepath.Dir(root))
	writeCloseStopTicketAt(t, root, pinned, binding, "claude", launch.ClaudeProvider, execHolder, project, project, func(ticket *launch.ExecutionTicket) {
		ticket.TmuxPane = nil
		ticket.ExecutionProcess = &execHolder
	})
	owner := wakeOwner{PID: execHolder.PID, ProcessStart: execHolder.ProcessStart, BootID: execHolder.BootID, SessionID: 100}
	lockPath := writeOwnerBoundWakeForTest(t, root, "claude", "owner-gen-fresh-1", owner, 61616)
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
	})
	var got launch.LayoutCloseResult
	if json.Unmarshal([]byte(out), &got) != nil || err == nil || got.Reason != "wake_foreign_owner" || got.Binding != "retained" || backend.closed != 0 {
		t.Fatalf("err=%v result=%+v closed=%d", err, got, backend.closed)
	}
	if _, statErr := os.Stat(lockPath); statErr != nil {
		t.Fatalf("owner-bound wake lock was removed: %v", statErr)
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

// Review finding on PR 2818: coop exec publishes no exec identity record for
// Pi, so the planner reported a live Pi seat as already_exited.
func TestPlanStopCloseSeatsPlansLivePiSeatFromItsTicket(t *testing.T) {
	_, req := setupLivePiStopRequest(t)
	plan, _, reason, err := planStopCloseSeats(req)
	target := req.Targets[0]
	if err != nil || reason != "" || plan == nil || target.StopState != "still_running" || target.StopSeam != "pi_bridge_shutdown" {
		t.Fatalf("live pi seat: plan=%v reason=%q err=%v target=%+v", plan, reason, err, target)
	}
	// Seat replace and remove also plan here, after the handle's ticket names
	// their new live seat; only a layout close may stop it.
	req.StopLive, req.Targets[0].StopSeam, req.Targets[0].StopState = false, "", ""
	if _, _, _, err := planStopCloseSeats(req); err != nil || req.Targets[0].StopSeam != "" || req.Targets[0].StopState != "" {
		t.Fatalf("plan without a layout close: err=%v target=%+v", err, req.Targets[0])
	}
}

// Review finding on PR 2818: amq launch starts a terminal wake whose lock names
// the seat only as resume_owner, and the planner refused every such wake.
func TestPlanStopCloseSeatsAcceptsPiWakeResumeOwnedBySeat(t *testing.T) {
	root, req := setupLivePiStopRequest(t)
	writeSeatTerminalWake(t, root, req.Root, func() bool { return true })
	plan, _, reason, err := planStopCloseSeats(req)
	if err != nil || reason != "" || plan == nil {
		t.Fatalf("seat-owned wake: plan=%v reason=%q err=%v target=%+v", plan, reason, err, req.Targets[0])
	}
	// Without a recorded seat process, a layout close or model replacement names
	// that and not the wake. Other callers keep the reason that names the wake.
	ticket, err := launch.LoadExecutionTicket(req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	ticket.TmuxPane = nil
	for stopLive, want := range map[bool]string{true: "seat_ownership_unverified", false: "wake_retire_unsupported"} {
		if _, reason, err := classifyCloseStopWake(root, "coder", &ticket, stopLive, false); err == nil || reason != want {
			t.Fatalf("seat without a recorded process, stopLive=%v: reason=%q err=%v", stopLive, reason, err)
		}
	}
}

// Review finding on PR 2818: the launch layer refused every live seat before
// its planner ran, so --stop never reached an idle Pi seat.
func TestLaunchCloseStopStopsLivePiSeatOnce(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "coder", backend)
	holder, exit := startCloseStopSeat(t)
	writeCloseStopTicket(t, root, pinned, binding, "coder", launch.PiProvider, holder)
	writePiBridgeLiveness(t, root, "coder", holder.PID)
	asked, running := 0, true
	writeSeatTerminalWake(t, root, pinned, func() bool { return running })
	stubStopPiSeat(t, func(string) string {
		asked++
		exit()
		running = false
		return ""
	})

	closeStop := func(extra ...string) (launch.LayoutCloseResult, error) {
		t.Helper()
		out, _, err := captureEnvOutput(t, func() error {
			return runLaunch(append([]string{"close", "--session", "collab", "--stop", "--json"}, extra...))
		})
		var got launch.LayoutCloseResult
		if json.Unmarshal([]byte(out), &got) != nil || len(got.Targets) != 1 {
			t.Fatalf("close --stop %v: err=%v out=%q", extra, err, out)
		}
		return got, err
	}
	preview, err := closeStop("--dry-run")
	if err != nil || preview.Outcome != "would_close" || preview.Targets[0].StopState != "would_stop" || preview.Targets[0].StopSeam != launch.StopSeamPiBridge || preview.Targets[0].WakeState != "would_exit_with_seat" || asked != 0 {
		t.Fatalf("dry run: err=%v asked=%d result=%+v", err, asked, preview)
	}
	// A real stop previews twice: before the seat stops and until it is vacant.
	backend.previewed, backend.previews = 0, 2
	got, err := closeStop()
	if err != nil || got.Outcome != "closed" || got.Binding != "removed" || got.Targets[0].StopState != "stopped" || got.Targets[0].WakeState != "none" || asked != 1 || backend.closed != 1 {
		t.Fatalf("stop: err=%v asked=%d closed=%d result=%+v", err, asked, backend.closed, got)
	}
}

// Review finding: dry-run and real close must share Claude preflight evidence.
// Linux passes because the request seam supplies the same preflight and typed outcomes.
func TestLaunchCloseStopClaudeDryRunAndStop(t *testing.T) {
	const dirty = "AMQ cannot prove that the input box of coder is empty. Exit it yourself, or press Ctrl-C in it and retry after its next AMQ doorbell."
	const pasteDirty = "AMQ cannot prove that the input box of coder is empty. Exit it yourself."
	for _, tc := range []struct {
		name, reason string
		detail       string
		remedy       string
		refuse       bool
		fresh        bool
		noWake       bool
	}{
		{name: "ready"},
		{name: "draft", reason: "seat_dirty_editor", detail: dirty, remedy: dirty, refuse: true},
		{name: "paste draft", reason: "seat_dirty_editor", detail: pasteDirty, remedy: pasteDirty, refuse: true},
		{name: "wake detail", reason: "stale_epoch", detail: "seat coder: the seat process changed before the exit request", remedy: "seat coder: the seat process changed before the exit request", refuse: true},
		{name: "fresh execution process", fresh: true},
		{name: "live seat without wake", reason: "wake_unverified", remedy: "no terminal wake is running for seat coder", refuse: true, noWake: true},
		{name: "busy", reason: "seat_busy_in_turn", detail: "claude reports that the seat is busy", remedy: "claude reports that the seat is busy", refuse: true},
		{name: "record unavailable", reason: "stop_preconditions_unproven", detail: "claude's session record is unavailable", remedy: "claude's session record is unavailable", refuse: true},
		{name: "conversation changed", reason: "stale_epoch", detail: "the Claude conversation changed", remedy: "the Claude conversation changed", refuse: true},
		{name: "invalid outcome", reason: "stop_indeterminate", detail: "the wake returned an invalid exit outcome", remedy: "the wake returned an invalid exit outcome", refuse: true},
		{name: "empty detail", reason: "stop_indeterminate", refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &fakeCloseStopBackend{}
			root, pinned, binding := setupCloseStopSession(t, "collab", "coder", backend)
			holder, exit := startCloseStopSeat(t)
			running := true
			project := filepath.Dir(filepath.Dir(root))
			writeCloseStopTicketAt(t, root, pinned, binding, "coder", launch.ClaudeProvider, holder, project, project, func(ticket *launch.ExecutionTicket) {
				ticket.ConversationID = "019c5a10-75d8-7eef-8db7-5ee77f70eaa1"
				if tc.fresh {
					ticket.TmuxPane = nil
					ticket.ExecutionProcess = &holder
				}
			})
			if !tc.noWake {
				writeSeatTerminalWake(t, root, pinned, func() bool { return running })
			}
			oldRequest := requestWakeSeatExit
			t.Cleanup(func() { requestWakeSeatExit = oldRequest })
			preflights, stops := 0, 0
			requestWakeSeatExit = func(_, handle string, request wakeControlExitRequest, preflight bool) (string, error) {
				ticket, ticketErr := launch.LoadExecutionTicket(pinned, handle)
				if ticketErr != nil || ticket.ConversationID == "" || request.SessionID != ticket.ConversationID {
					t.Fatalf("exit identity=%+v ticket=%+v err=%v", request, ticket, ticketErr)
				}
				if handle != "coder" || request.Seat != holder || request.Generation == "" {
					t.Fatalf("exit request = %+v for %s", request, handle)
				}
				if preflight {
					preflights++
					if tc.refuse {
						return tc.reason, errors.New(tc.detail)
					}
					return "", nil
				}
				stops++
				exit()
				running = false
				return "", nil
			}
			closeStop := func(dryRun bool) (launch.LayoutCloseResult, error) {
				args := []string{"close", "--session", "collab", "--stop", "--json"}
				if dryRun {
					args = append(args, "--dry-run")
				}
				out, _, err := captureEnvOutput(t, func() error { return runLaunch(args) })
				var got launch.LayoutCloseResult
				if json.Unmarshal([]byte(out), &got) != nil || len(got.Targets) != 1 {
					t.Fatalf("close: err=%v out=%q", err, out)
				}
				return got, err
			}
			wantPreflights := 1
			if tc.noWake {
				wantPreflights = 0
			}
			preview, err := closeStop(true)
			if tc.refuse {
				if err == nil || preview.Reason != tc.reason || preview.Targets[0].StopState != "still_running" || preview.Targets[0].StopPreflight != tc.reason || preflights != wantPreflights || stops != 0 || backend.closed != 0 {
					t.Fatalf("refusal: err=%v preflights=%d stops=%d result=%+v", err, preflights, stops, preview)
				}
				if tc.remedy != "" && (preview.Remedy == nil || *preview.Remedy != tc.remedy || preview.Targets[0].StopDetail != tc.remedy) {
					t.Fatalf("close changed wake refusal detail: remedy=%v err=%v", preview.Remedy, err)
				}
				if state, _ := launch.InspectHolder(holder); state != launch.LeaseValid {
					t.Fatal("read-only preflight affected the seat")
				}
				real, realErr := closeStop(false)
				if realErr == nil || real.Remedy == nil || real.Targets[0].StopDetail == "" ||
					!strings.Contains(real.Targets[0].StopDetail, "yourself") || !strings.Contains(*real.Remedy, "yourself") ||
					strings.HasSuffix(real.Targets[0].StopDetail, ": ") || stops != 0 || backend.closed != 0 {
					t.Fatalf("real refusal has no next step: result=%+v err=%v stops=%d", real, realErr, stops)
				}
				return
			}
			if err != nil || preview.Outcome != "would_close" || preview.Targets[0].StopState != "would_stop" || preview.Targets[0].StopPreflight != "ready" ||
				preview.Targets[0].ResumeCommand != "claude --resume 019c5a10-75d8-7eef-8db7-5ee77f70eaa1" || preview.StopWarning != launch.ClaudeStopWarning || preflights != 1 || stops != 0 {
				t.Fatalf("dry-run: err=%v preflights=%d stops=%d result=%+v", err, preflights, stops, preview)
			}
			backend.previewed, backend.previews = 0, 2
			got, err := closeStop(false)
			if err != nil || got.Outcome != "closed" || got.Targets[0].StopState != "stopped" || preflights != 2 || stops != 1 || backend.closed != 1 {
				t.Fatalf("stop: err=%v preflights=%d stops=%d closed=%d result=%+v", err, preflights, stops, backend.closed, got)
			}
		})
	}
}

// Review finding: a Claude preflight refusal must happen before any earlier seat stops.
// Linux passes because the stub refuses during planning, before platform request code.
func TestLaunchCloseStopClaudeRefusalStopsNoEarlierSeat(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "alpha", backend)
	alphaHolder, _ := startCloseStopSeat(t)
	claudeHolder, _ := startCloseStopSeat(t)
	binding.Resources.Resources = append(binding.Resources.Resources,
		launch.ResourceIdentity{Agent: "coder", OpaqueID: "tmux:v1:pane:%2"})
	lease, err := launch.AcquireLease(pinned, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteBinding(pinned, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	writeCloseStopTicket(t, root, pinned, binding, "alpha", launch.PiProvider, alphaHolder)
	project := filepath.Dir(filepath.Dir(root))
	writeCloseStopTicketAt(t, root, pinned, binding, "coder", launch.ClaudeProvider, claudeHolder, project, project, func(ticket *launch.ExecutionTicket) {
		ticket.TmuxPane.Pane = "%2"
	})
	writeSeatTerminalWake(t, root, pinned, func() bool { return true })
	oldRequest := requestWakeSeatExit
	t.Cleanup(func() { requestWakeSeatExit = oldRequest })
	preflights := 0
	requestWakeSeatExit = func(_, _ string, _ wakeControlExitRequest, preflight bool) (string, error) {
		preflights++
		if !preflight {
			t.Fatal("typed exit ran after a planning refusal")
		}
		return "seat_dirty_editor", errors.New("draft present")
	}
	asked := 0
	stubStopPiSeat(t, func(handle string) string {
		asked++
		return ""
	})
	dryOut, _, dryErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--dry-run", "--json"})
	})
	var dry launch.LayoutCloseResult
	if json.Unmarshal([]byte(dryOut), &dry) != nil || dryErr == nil || dry.Reason != "seat_dirty_editor" ||
		dry.Targets[1].StopPreflight != "seat_dirty_editor" || preflights != 1 || asked != 0 {
		t.Fatalf("dry-run first refusal: result=%+v err=%v preflights=%d asked=%d", dry, dryErr, preflights, asked)
	}
	preflights = 0
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
	})
	var got launch.LayoutCloseResult
	if json.Unmarshal([]byte(out), &got) != nil || err == nil || got.Reason != "seat_dirty_editor" ||
		asked != 0 || preflights != 1 || backend.closed != 0 || got.Binding != "retained" {
		t.Fatalf("err=%v asked=%d preflights=%d closed=%d result=%+v", err, asked, preflights, backend.closed, got)
	}
}

// Review finding: all preflights finish before a dry-run marks any seat would_stop.
func TestLaunchCloseStopDryRunChecksAllSeatsBeforeMarkingStops(t *testing.T) {
	setup := func(t *testing.T, secondProvider string) (*fakeCloseStopBackend, string, *fsq.DeliveryRoot) {
		backend := &fakeCloseStopBackend{}
		root, pinned, binding := setupCloseStopSession(t, "collab", "alpha", backend)
		alphaHolder, _ := startCloseStopSeat(t)
		secondHolder, _ := startCloseStopSeat(t)
		binding.Resources.Resources = append(binding.Resources.Resources, launch.ResourceIdentity{Agent: "coder", OpaqueID: "tmux:v1:pane:%2"})
		lease, err := launch.AcquireLease(pinned, binding.LaunchNonce)
		if err != nil {
			t.Fatal(err)
		}
		if err := launch.WriteBinding(pinned, lease, binding); err != nil {
			t.Fatal(err)
		}
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
		project := filepath.Dir(filepath.Dir(root))
		writeCloseStopTicket(t, root, pinned, binding, "alpha", secondProvider, alphaHolder)
		writeCloseStopTicketAt(t, root, pinned, binding, "coder", secondProvider, secondHolder, project, project, func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Pane = "%2"
		})
		return backend, root, pinned
	}
	t.Run("second pi has no bridge", func(t *testing.T) {
		backend, root, pinned := setup(t, launch.PiProvider)
		// Only the second seat lacks the bridge liveness record. The first must remain still_running.
		ticket, err := launch.LoadExecutionTicket(pinned, "alpha")
		if err != nil {
			t.Fatal(err)
		}
		holder := ticket.SeatExecHolder()
		writePiBridgeLiveness(t, root, "alpha", holder.PID)
		out, _, err := captureEnvOutput(t, func() error {
			return runLaunch([]string{"close", "--session", "collab", "--stop", "--dry-run", "--json"})
		})
		var got launch.LayoutCloseResult
		if json.Unmarshal([]byte(out), &got) != nil || err == nil || len(got.Targets) != 2 ||
			got.Targets[0].StopState != "still_running" || got.Targets[1].StopState != "still_running" || backend.closed != 0 {
			t.Fatalf("result=%+v err=%v", got, err)
		}
	})
	t.Run("every claude reason", func(t *testing.T) {
		backend, root, pinned := setup(t, launch.ClaudeProvider)
		writeSeatTerminalWake(t, root, pinned, func() bool { return true })
		oldRequest := requestWakeSeatExit
		t.Cleanup(func() { requestWakeSeatExit = oldRequest })
		asked := 0
		requestWakeSeatExit = func(_, handle string, _ wakeControlExitRequest, _ bool) (string, error) {
			asked++
			return "seat_busy_in_turn", errors.New("busy")
		}
		out, _, err := captureEnvOutput(t, func() error {
			return runLaunch([]string{"close", "--session", "collab", "--stop", "--dry-run", "--json"})
		})
		var got launch.LayoutCloseResult
		if json.Unmarshal([]byte(out), &got) != nil || err == nil || asked != 1 || len(got.Targets) != 2 ||
			got.Targets[0].StopPreflight != "wake_unverified" || got.Targets[1].StopPreflight != "seat_busy_in_turn" ||
			got.Targets[0].StopState != "still_running" || got.Targets[1].StopState != "still_running" || backend.closed != 0 {
			t.Fatalf("result=%+v err=%v asked=%d", got, err, asked)
		}
	})
}

// Review finding: classification and preflight report every Claude and Pi seat.
func TestLaunchCloseStopDryRunReportsAllSeatsAfterWakeDamage(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "alpha", backend)
	holders := map[string]launch.HolderIdentity{}
	for _, handle := range []string{"alpha", "beta", "coder", "pi"} {
		holder, _ := startCloseStopSeat(t)
		holders[handle] = holder
		if handle != "alpha" {
			binding.Resources.Resources = append(binding.Resources.Resources,
				launch.ResourceIdentity{Agent: handle, OpaqueID: "tmux:v1:pane:%" + fmt.Sprint(len(binding.Resources.Resources)+1)})
		}
	}
	lease, err := launch.AcquireLease(pinned, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteBinding(pinned, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	project := filepath.Dir(filepath.Dir(root))
	for i, handle := range []string{"alpha", "beta", "coder", "pi"} {
		provider := launch.ClaudeProvider
		if handle == "pi" {
			provider = launch.PiProvider
		}
		writeCloseStopTicketAt(t, root, pinned, binding, handle, provider, holders[handle], project, project, func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Pane = fmt.Sprintf("%%%d", i+1)
		})
	}
	writeNamedSeatTerminalWake(t, root, pinned, "beta", func() bool { return true })
	writeNamedSeatTerminalWake(t, root, pinned, "coder", func() bool { return true })
	if err := fsq.EnsureAgentDirs(root, "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentBase(root, "alpha"), ".wake.lock"), []byte(`{"partial":`), 0o600); err != nil {
		t.Fatal(err)
	}
	oldRequest := requestWakeSeatExit
	t.Cleanup(func() { requestWakeSeatExit = oldRequest })
	asked := 0
	var deadlines []time.Time
	requestWakeSeatExit = func(_, handle string, request wakeControlExitRequest, _ bool) (string, error) {
		asked++
		deadlines = append(deadlines, request.NotAfter)
		if handle == "beta" {
			return "seat_busy_in_turn", errors.New("busy")
		}
		return "", nil
	}
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--dry-run", "--json"})
	})
	var got launch.LayoutCloseResult
	if json.Unmarshal([]byte(out), &got) != nil || err == nil || asked != 2 || len(got.Targets) != 4 ||
		len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) {
		t.Fatalf("result=%+v err=%v asked=%d", got, err, asked)
	}
	want := []string{"wake_unverified", "seat_busy_in_turn", "ready", "stop_indeterminate"}
	for i, target := range got.Targets {
		if target.StopPreflight != want[i] || target.StopState != "still_running" || (i != 2 && target.StopDetail == "") {
			t.Fatalf("target %d=%+v", i, target)
		}
	}
}

func setupDamagedAndReadyClaudeSeats(t *testing.T, exitAlpha bool) (string, *fakeCloseStopBackend) {
	t.Helper()
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "alpha", backend)
	alphaHolder, exit := startCloseStopSeat(t)
	betaHolder, _ := startCloseStopSeat(t)
	if exitAlpha {
		exit()
	}
	binding.Resources.Resources = append(binding.Resources.Resources, launch.ResourceIdentity{Agent: "beta", OpaqueID: "tmux:v1:pane:%2"})
	lease, err := launch.AcquireLease(pinned, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteBinding(pinned, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	writeCloseStopTicket(t, root, pinned, binding, "alpha", launch.ClaudeProvider, alphaHolder)
	writeCloseStopTicketAt(t, root, pinned, binding, "beta", launch.ClaudeProvider, betaHolder, filepath.Dir(filepath.Dir(root)), filepath.Dir(filepath.Dir(root)), func(ticket *launch.ExecutionTicket) {
		ticket.TmuxPane.Pane = "%2"
	})
	writeNamedSeatTerminalWake(t, root, pinned, "beta", func() bool { return true })
	if err := fsq.EnsureAgentDirs(root, "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentBase(root, "alpha"), ".wake.lock"), []byte(`{"partial":`), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, backend
}

// Review finding: wake damage must not change an exited seat to still running.
func TestLaunchCloseStopWakeDamagePreservesExitedSeat(t *testing.T) {
	_, backend := setupDamagedAndReadyClaudeSeats(t, true)
	oldRequest := requestWakeSeatExit
	t.Cleanup(func() { requestWakeSeatExit = oldRequest })
	asked := 0
	requestWakeSeatExit = func(_, _ string, _ wakeControlExitRequest, _ bool) (string, error) {
		asked++
		return "", nil
	}
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--dry-run", "--json"})
	})
	var got launch.LayoutCloseResult
	if json.Unmarshal([]byte(out), &got) != nil || err == nil || asked != 1 || len(got.Targets) != 2 ||
		got.Targets[0].StopState != "already_exited" || got.Targets[1].StopState != "still_running" || backend.closed != 0 {
		t.Fatalf("result=%+v err=%v asked=%d", got, err, asked)
	}
}

// Review finding: a real close returns classification damage before any request.
func TestLaunchCloseStopRealCloseRefusesDamagedWakeBeforeRequests(t *testing.T) {
	_, backend := setupDamagedAndReadyClaudeSeats(t, false)
	oldRequest := requestWakeSeatExit
	t.Cleanup(func() { requestWakeSeatExit = oldRequest })
	asked := 0
	requestWakeSeatExit = func(_, _ string, _ wakeControlExitRequest, _ bool) (string, error) {
		asked++
		return "", nil
	}
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
	})
	var got launch.LayoutCloseResult
	if json.Unmarshal([]byte(out), &got) != nil || err == nil || got.Reason != "wake_unverified" || asked != 0 || len(got.Targets) != 2 || backend.closed != 0 {
		t.Fatalf("result=%+v err=%v asked=%d", got, err, asked)
	}
	if !strings.Contains(got.Targets[0].StopDetail, "amq wake check") || strings.Contains(got.Targets[0].StopDetail, "Exit the seat yourself") {
		t.Fatalf("classification advice=%q", got.Targets[0].StopDetail)
	}
}

// Review finding: all Claude preflights use one absolute deadline.
func TestLaunchCloseStopClaudePreflightsShareDeadline(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "alpha", backend)
	alphaHolder, _ := startCloseStopSeat(t)
	coderHolder, _ := startCloseStopSeat(t)
	binding.Resources.Resources = append(binding.Resources.Resources, launch.ResourceIdentity{Agent: "coder", OpaqueID: "tmux:v1:pane:%2"})
	lease, err := launch.AcquireLease(pinned, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteBinding(pinned, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	project := filepath.Dir(filepath.Dir(root))
	writeCloseStopTicket(t, root, pinned, binding, "alpha", launch.ClaudeProvider, alphaHolder)
	writeCloseStopTicketAt(t, root, pinned, binding, "coder", launch.ClaudeProvider, coderHolder, project, project, func(ticket *launch.ExecutionTicket) {
		ticket.TmuxPane.Pane = "%2"
	})
	writeNamedSeatTerminalWake(t, root, pinned, "alpha", func() bool { return true })
	writeNamedSeatTerminalWake(t, root, pinned, "coder", func() bool { return true })
	oldRequest := requestWakeSeatExit
	t.Cleanup(func() { requestWakeSeatExit = oldRequest })
	var deadlines []time.Time
	requestWakeSeatExit = func(_, _ string, request wakeControlExitRequest, _ bool) (string, error) {
		deadlines = append(deadlines, request.NotAfter)
		return "", nil
	}
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--dry-run", "--json"})
	})
	var got launch.LayoutCloseResult
	if json.Unmarshal([]byte(out), &got) != nil || err != nil || len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) {
		t.Fatalf("result=%+v err=%v deadlines=%v", got, err, deadlines)
	}
}

// Review finding on PR 2859: a launch without recover_exited_seats records its
// seat only as execution_process, so close released the binding of a Pi that
// outlived its pane and called it exited.
func TestLaunchCloseRefusesSeatThatOutlivedItsPane(t *testing.T) {
	backend := &fakeCloseStopBackend{absent: true}
	root, pinned, binding := setupCloseStopSession(t, "collab", "coder", backend)
	holder, exit := startCloseStopSeat(t)
	project := filepath.Dir(filepath.Dir(root))
	writeCloseStopTicketAt(t, root, pinned, binding, "coder", launch.PiProvider, holder, project, project, func(ticket *launch.ExecutionTicket) {
		ticket.RecoverExitedSeat, ticket.TmuxPane, ticket.ExecutionProcess = false, nil, &holder
	})
	closeSeat := func(args ...string) (launch.LayoutCloseResult, error) {
		t.Helper()
		out, _, err := captureEnvOutput(t, func() error {
			return runLaunch(append([]string{"close", "--session", "collab", "--json"}, args...))
		})
		var got launch.LayoutCloseResult
		if json.Unmarshal([]byte(out), &got) != nil || len(got.Targets) != 1 {
			t.Fatalf("close %v: err=%v out=%q", args, err, out)
		}
		return got, err
	}
	if got, err := closeSeat("--stop"); err == nil || got.Reason != "seat_ownership_unverified" || got.Targets[0].StopState != "still_running" || got.Binding != "retained" {
		t.Fatalf("close --stop of a live seat: err=%v result=%+v", err, got)
	}
	if got, err := closeSeat(); err == nil || got.Reason != "seat_live_or_unverified" || got.Binding != "retained" {
		t.Fatalf("close of a live seat: err=%v result=%+v", err, got)
	}
	// The record of an exited process blocks nothing.
	exit()
	if got, err := closeSeat("--stop"); err != nil || got.Outcome != "closed" || got.Targets[0].StopState != "already_exited" || got.Binding != "removed" {
		t.Fatalf("close --stop of an exited seat: err=%v result=%+v", err, got)
	}
}

// agent-message-queue-mosy: a seat recorded in another pid namespace (a
// container that shares the project folder) cannot be checked from here, so the
// refusal must say so and point at the container instead of telling the user to
// "exit the harness", which cannot help for a process in another namespace. The
// close keeps the binding and exits 6; it never claims the seat is gone.
func TestLaunchCloseOtherNamespaceNamesContainer(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "coder", backend)
	// A fixed holder in another pid namespace: InspectHolder returns at the
	// namespace gate without inspecting the pid, so no live process is needed.
	// The namespace value differs from any real one (a Linux inode number, or
	// empty on macOS/other), so the holder always reads as from another namespace.
	holder := launch.HolderIdentity{PID: 424242, ProcessStart: "start", BootID: "boot", PIDNamespace: "another-namespace"}
	writeCloseStopTicket(t, root, pinned, binding, "coder", launch.ClaudeProvider, holder)

	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--json"})
	})
	var got launch.LayoutCloseResult
	if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &got) != nil {
		t.Fatalf("close of an other-namespace seat: err=%v out=%q", err, out)
	}
	if got.Reason != "seat_live_or_unverified" || got.Binding != "retained" || backend.closed != 0 {
		t.Fatalf("other-namespace close must refuse and keep the binding: result=%+v closed=%d", got, backend.closed)
	}
	remedy := ""
	if got.Remedy != nil {
		remedy = *got.Remedy
	}
	if !strings.Contains(remedy, "container") {
		t.Fatalf("refusal must name the container: remedy=%q", remedy)
	}
	if strings.Contains(remedy, "exit the harness") {
		t.Fatalf("refusal must not say exit the harness for another namespace: remedy=%q", remedy)
	}
}

// The real Claude PTY proof found that a fresh tmux ticket has only
// ExecutionProcess; recovery and replacement add the anchored holder instead.
func TestCloseStopSeatHolderRequiresManagedExecution(t *testing.T) {
	holder := launch.HolderIdentity{PID: 123, ProcessStart: "start", BootID: "boot"}
	ticket := &launch.ExecutionTicket{Provider: launch.ClaudeProvider, ExecutionProcess: &holder}
	if got := closeStopSeatHolder(ticket); got == nil || *got != holder {
		t.Fatalf("fresh Claude holder=%+v, want exact ExecutionProcess", got)
	}
	ticket.Provider = launch.CodexProvider
	if got := closeStopSeatHolder(ticket); got != nil {
		t.Fatalf("Codex without a local server holder=%+v, want nil", got)
	}
	ticket.PreSpawnAcquire = true
	if got := closeStopSeatHolder(ticket); got == nil || *got != holder {
		t.Fatalf("managed Codex holder=%+v, want exact ExecutionProcess", got)
	}
}

// Review finding on PR 2818: when a later seat refuses, the result must name
// what each seat does, not what the plan expected.
func TestCloseStopPlanReportsEachSeatWhenLaterOneRefuses(t *testing.T) {
	root := secureTempDirForTest(t)
	targets := []launch.LayoutCloseTarget{{Handle: "first", StopState: "still_running"}, {Handle: "second", StopState: "still_running"}, {Handle: "third", StopState: "still_running"}}
	plan := &closeStopPlan{root: root}
	exits := map[string]func(){}
	for i, target := range targets {
		if err := fsq.EnsureAgentDirs(root, target.Handle); err != nil {
			t.Fatal(err)
		}
		holder, exit := startCloseStopSeat(t)
		writePiBridgeLiveness(t, root, target.Handle, holder.PID)
		exits[target.Handle] = exit
		plan.items = append(plan.items, closeStopWakeItem{index: i, handle: target.Handle, holder: holder})
	}
	stubStopPiSeat(t, func(handle string) string {
		if handle == "second" {
			exits["third"]() // ends by itself while the plan runs
			return "seat_busy_in_turn"
		}
		exits[handle]()
		return ""
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	handle, reason, err := plan.Apply(ctx, targets, nil)
	if err == nil || handle != "second" || reason != "seat_busy_in_turn" || targets[0].StopState != "stopped" || targets[1].StopState != "still_running" || targets[2].StopState != "already_exited" {
		t.Fatalf("handle=%q reason=%q err=%v targets=%+v", handle, reason, err, targets)
	}
}

func TestCloseStopPlanErrorTextPins(t *testing.T) {
	for _, tc := range []struct {
		provider string
		want     string
	}{
		{provider: launch.ClaudeProvider, want: "AMQ typed /exit into coder but it has not exited. Exit the seat yourself, then run close again."},
		{provider: launch.PiProvider, want: "refused shutdown"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			root := secureTempDirForTest(t)
			if err := fsq.EnsureAgentDirs(root, "coder"); err != nil {
				t.Fatal(err)
			}
			holder, _ := startCloseStopSeat(t)
			ticket := &launch.ExecutionTicket{Provider: tc.provider}
			plan := &closeStopPlan{root: root, items: []closeStopWakeItem{{index: 0, handle: "coder", ticket: ticket, holder: holder}}}
			targets := []launch.LayoutCloseTarget{{Handle: "coder", StopState: "still_running"}}
			oldRequest := requestWakeSeatExit
			t.Cleanup(func() { requestWakeSeatExit = oldRequest })
			requestWakeSeatExit = func(_, _ string, _ wakeControlExitRequest, _ bool) (string, error) { return "", nil }
			if tc.provider == launch.PiProvider {
				writePiBridgeLiveness(t, root, "coder", holder.PID)
				stubStopPiSeat(t, func(string) string { return "seat_busy_in_turn" })
			}
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
			defer cancel()
			_, _, err := plan.Apply(ctx, targets, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v, want text %q", err, tc.want)
			}
		})
	}
}

func TestCloseStopPlanClaudeFailureSteps(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{name: "exit unverified", want: "could not be verified"},
		{name: "before wake", want: "stop deadline expired before processing wake"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := secureTempDirForTest(t)
			if err := fsq.EnsureAgentDirs(root, "coder"); err != nil {
				t.Fatal(err)
			}
			holder, _ := startCloseStopSeat(t)
			if tc.name == "exit unverified" {
				holder.PIDNamespace = "another-namespace"
			}
			plan := &closeStopPlan{root: root, items: []closeStopWakeItem{{index: 0, handle: "coder", holder: holder,
				ticket: &launch.ExecutionTicket{Provider: launch.ClaudeProvider}}}}
			targets := []launch.LayoutCloseTarget{{Handle: "coder", StopState: "still_running"}}
			oldRequest := requestWakeSeatExit
			t.Cleanup(func() { requestWakeSeatExit = oldRequest })
			requestWakeSeatExit = func(_, _ string, _ wakeControlExitRequest, _ bool) (string, error) { return "", nil }
			ctx, cancel := context.WithCancel(context.Background())
			if tc.name == "before wake" {
				cancel()
			} else {
				defer cancel()
			}
			_, _, err := plan.Apply(ctx, targets, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "Exit the seat yourself, then run close again.") {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestClaudeRefusalRemedyDoesNotRepeatStepOrSeat(t *testing.T) {
	for _, tc := range []struct{ name, text, want string }{
		{name: "restart step", text: "seat coder: the exit command may be incomplete (busy); exit or restart the seat yourself", want: "seat coder: the exit command may be incomplete (busy); exit or restart the seat yourself"},
		{name: "seat prefix", text: "no terminal wake is running for seat coder", want: "seat coder: no terminal wake is running. Exit the seat yourself, then run close again."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := claudeDryRunRefusalRemedy("coder", "stop_indeterminate", errors.New(tc.text)).Error(); got != tc.want {
				t.Fatalf("remedy=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestLaunchCloseStopTypedRefusalRemedyNamesNextStep(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "coder", backend)
	holder, _ := startCloseStopSeat(t)
	writeCloseStopTicket(t, root, pinned, binding, "coder", launch.ClaudeProvider, holder)
	writeSeatTerminalWake(t, root, pinned, func() bool { return true })
	oldRequest := requestWakeSeatExit
	t.Cleanup(func() { requestWakeSeatExit = oldRequest })
	requestWakeSeatExit = func(_, _ string, _ wakeControlExitRequest, preflight bool) (string, error) {
		if preflight {
			return "", nil
		}
		return "seat_busy_in_turn", errors.New("claude reports that the seat is busy")
	}
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
	})
	var got launch.LayoutCloseResult
	if json.Unmarshal([]byte(out), &got) != nil || err == nil || got.Reason != "seat_busy_in_turn" || got.Remedy == nil ||
		!strings.HasSuffix(*got.Remedy, "Exit the seat yourself, then run close again.") || backend.closed != 0 {
		t.Fatalf("result=%+v err=%v", got, err)
	}
}

// A session whose seats never started has no ticket and a vacant terminal.
// Review finding on PR 2818: missing evidence alone must not read as an exit,
// and this layout must still close.
func TestLaunchCloseStopClosesNeverStartedSession(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	setupCloseStopSession(t, "collab", "coder", backend)
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
	})
	var got launch.LayoutCloseResult
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || got.Outcome != "closed" || len(got.Targets) != 1 || got.Targets[0].StopState != "already_exited" || backend.closed != 1 {
		t.Fatalf("never-started session: err=%v out=%q closed=%d", err, out, backend.closed)
	}
}

// startCloseStopSeat runs a child that stands for a seat process; exit ends it.
func startCloseStopSeat(t *testing.T) (launch.HolderIdentity, func()) {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exit := sync.OnceFunc(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	t.Cleanup(exit)
	holder, err := launch.HolderOf(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	return holder, exit
}

func stubStopPiSeat(t *testing.T, stop func(handle string) string) {
	t.Helper()
	old := stopPiSeat
	stopPiSeat = func(_ context.Context, _, handle string, _ int, _ time.Time) (string, error) {
		return stop(handle), nil
	}
	t.Cleanup(func() { stopPiSeat = old })
}

func writePiBridgeLiveness(t *testing.T, root, handle string, pid int) {
	t.Helper()
	dir := filepath.Join(root, "agents", handle, "extensions", "pi-bridge")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(map[string]any{"protocol": "amq:pi-bridge:v1", "live": true, "pid": pid, "surface": "tui",
		"session_generation": "4e357c5d-876b-453b-b521-cce00a49c6ad", "bridge_revision": 11})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bridge.liveness")
	if err := os.WriteFile(path, record, 0o600); err != nil {
		t.Fatal(err)
	}
	// The reader treats a future heartbeat as fresh, so a slow runner cannot
	// make this one stale.
	fresh := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, fresh, fresh); err != nil {
		t.Fatal(err)
	}
}

// writeSeatTerminalWake writes the lock of the terminal wake that amq launch
// starts for the coder seat; it names the seat only as resume_owner.
func writeSeatTerminalWake(t *testing.T, root string, pinned *fsq.DeliveryRoot, running func() bool) {
	t.Helper()
	ticket, err := launch.LoadExecutionTicket(pinned, "coder")
	if err != nil {
		t.Fatal(err)
	}
	holder := ticket.SeatExecHolder()
	if holder == nil {
		holder = ticket.ExecutionProcess // a fresh ticket's production writer records only this
	}
	lock := validWakeResumeLockForTest()
	lock.Root, lock.Agent, lock.WakeMode = canonicalWakeRoot(root), "coder", "paste"
	lock.BootID = holder.BootID
	lock.ResumeOwner = &wakeOwner{PID: holder.PID, ProcessStart: holder.ProcessStart, BootID: holder.BootID, SessionID: 99}
	lock.ControlSocket = wakeControlSocketPath(lock.Root, lock.Agent, lock.Generation)
	writeWakeLockForTest(t, root, "coder", lock)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		if !running() {
			return wakeProcessInfo{PID: pid}
		}
		return wakeProcessInfo{PID: pid, Running: true, StartToken: lock.ProcessStart, BootID: lock.BootID,
			Executable: lock.RunningImageEvidence.ExecutionPath, Args: []string{"amq", "wake", "--root", root, "--me", "coder"}}
	})
}

func writeNamedSeatTerminalWake(t *testing.T, root string, pinned *fsq.DeliveryRoot, handle string, running func() bool) {
	t.Helper()
	ticket, err := launch.LoadExecutionTicket(pinned, handle)
	if err != nil {
		t.Fatal(err)
	}
	holder := ticket.SeatExecHolder()
	if holder == nil {
		holder = ticket.ExecutionProcess // a fresh ticket's production writer records only this
	}
	lock := validWakeResumeLockForTest()
	lock.Root, lock.Agent, lock.WakeMode = canonicalWakeRoot(root), handle, "paste"
	lock.PID = 5151 + int(handle[0])*100 + len(handle)
	lock.BootID = holder.BootID
	lock.ResumeOwner = &wakeOwner{PID: holder.PID, ProcessStart: holder.ProcessStart, BootID: holder.BootID, SessionID: 99}
	lock.ControlSocket = wakeControlSocketPath(lock.Root, lock.Agent, lock.Generation)
	writeWakeLockForTest(t, root, handle, lock)
	previous := inspectWakeProcess
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		if pid != lock.PID {
			return previous(pid)
		}
		if !running() {
			return wakeProcessInfo{PID: pid}
		}
		return wakeProcessInfo{PID: pid, Running: true, StartToken: lock.ProcessStart, BootID: lock.BootID,
			Executable: lock.RunningImageEvidence.ExecutionPath, Args: []string{"amq", "wake", "--root", root, "--me", handle}}
	})
}

func setupLivePiStopRequest(t *testing.T) (string, launch.StopSeatsRequest) {
	t.Helper()
	root, pinned, binding := setupCloseStopSession(t, "collab", "coder", &fakeCloseStopBackend{})
	holder, _ := startCloseStopSeat(t)
	writeCloseStopTicket(t, root, pinned, binding, "coder", launch.PiProvider, holder)
	writePiBridgeLiveness(t, root, "coder", holder.PID)
	return root, launch.StopSeatsRequest{Root: pinned, Binding: binding, StopLive: true,
		Targets: []launch.LayoutCloseTarget{{Handle: "coder", Resource: "tmux:v1:pane:%1", StopState: "unknown"}}}
}

func TestLaunchCloseStopRefusesLiveChildSeatProcess(t *testing.T) {
	// Both platforms report the missing wake before any platform request.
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
	if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &got) != nil || got.Reason != "wake_unverified" || got.Binding != "retained" || len(got.Targets) != 1 || got.Targets[0].StopState != "still_running" || got.Targets[0].StopPreflight != "wake_unverified" || backend.closed != 0 {
		t.Fatalf("live claude seat under --stop: err=%v out=%q closed=%d", err, out, backend.closed)
	}
	if got.Remedy == nil || !strings.Contains(*got.Remedy, "claude") {
		t.Fatalf("refusal does not name the seat: %q", out)
	}
}

func TestLaunchCloseStopReportsLiveSeatWhenBackendRefusesClose(t *testing.T) {
	// Regression: #2665 acceptance reported a live Pi pane as already_exited
	// when the tmux vacancy preview refused close before exec identity publication.
	// Review finding on PR 2818: a pane with a process and no recorded holder
	// refuses for the missing process proof; a pane that the backend cannot
	// prove refuses for its ownership.
	for _, tc := range []struct {
		name     string
		occupied bool
		reason   string
		want     string
	}{
		{name: "occupied", occupied: true, reason: "seat_ownership_unverified", want: "still_running"},
		{name: "vacancy check failed", reason: "ownership_unverified", want: "unknown"},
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
			if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &got) != nil || got.Reason != tc.reason || got.Binding != "retained" || len(got.Targets) != 1 || got.Targets[0].StopState != tc.want || got.Targets[0].Outcome != "refused" || backend.closed != 0 {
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
