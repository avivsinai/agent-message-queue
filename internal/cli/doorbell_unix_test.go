//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardsource "github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// The managed-seat no-doorbell gap (9v4d) needs ticket, doctor, and recovery
// evidence to agree without turning doorbell reporting into wake recovery.
func TestInspectManagedSeatDoorbell(t *testing.T) {
	root := secureTempDirForTest(t)
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ticket := doorbellTicketForTest(t, root, self)
	writeDoorbellTicketAtPath(t, root, ticket)
	pinned := openDoorbellTestRoot(t, root)
	assertState := func(want string) managedDoorbell {
		t.Helper()
		got := inspectManagedSeatDoorbell(pinned, "coder", nil)
		if got == nil || got.State != want {
			t.Fatalf("doorbell = %+v, want %s", got, want)
		}
		return *got
	}
	assertState(doorbellNoWake)

	lock := wakeLock{
		PID: 777777, Root: canonicalWakeRoot(root), Agent: "coder", ProcessStart: "12345",
		Executable: "/opt/homebrew/bin/amq", Args: []string{"amq", "wake", "--root", root, "--me", "coder"},
	}
	writeWakeLockForTest(t, root, "coder", lock)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: false}
	})
	assertState(doorbellNoWake)

	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: lock.ProcessStart, Executable: lock.Executable, Args: lock.Args}
	})
	// Doorbell presence, not recovery ownership, is the question here.
	lock.ResumeOwner = &wakeOwner{PID: self.PID + 1, ProcessStart: self.ProcessStart, BootID: self.BootID, SessionID: 100}
	lock.ResumeSchema = wakeResumeSchemaV2
	writeWakeLockForTest(t, root, "coder", lock)
	assertState(doorbellOK)

	// Capture-mode spawn_attempted is an executed seat; mint mode still needs
	// its acknowledgement before it can be called running.
	spawned := ticket
	spawned.State = launch.ExecutionSpawnAttempted
	spawned.Mode = launch.AdapterModeCapture
	if err := os.Remove(filepath.Join(fsq.AgentBase(root, "coder"), ".wake.lock")); err != nil {
		t.Fatal(err)
	}
	if got := inspectManagedTicketDoorbell(spawned, root, nil); got.State != doorbellNoWake {
		t.Fatalf("capture spawn_attempted = %+v, want no_wake", got)
	}
	spawned.Mode = launch.AdapterModeMint
	if got := inspectManagedTicketDoorbell(spawned, root, nil); got.State != doorbellNotRunning {
		t.Fatalf("mint spawn_attempted = %+v, want not_running", got)
	}

	// Legacy default-tmux tickets use the same typed holder lookup as recovery.
	legacy := ticket
	legacy.RecoverExitedSeat = false
	legacy.TmuxPane = nil
	legacy.ProviderProcess = &self
	if got := inspectManagedTicketDoorbell(legacy, root, nil); got.State != doorbellNoWake {
		t.Fatalf("live default-tmux fallback = %+v, want no_wake", got)
	}
	dead := deadSeatHolderForTest(t)
	legacy.ProviderProcess = &dead
	if got := inspectManagedTicketDoorbell(legacy, root, nil); got.State != doorbellNotRunning {
		t.Fatalf("exited default-tmux fallback = %+v, want not_running", got)
	}

	ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
	writeDoorbellTicket(t, pinned, ticket)
	assertState(doorbellNotRunning)

	ticket.TmuxPane.Exec = self
	ticket.State = launch.ExecutionPending
	writeDoorbellTicket(t, pinned, ticket)
	assertState(doorbellNotRunning)

	ticket.State = launch.ExecutionAcknowledged
	ticket.Execution = &launch.PrepareExecutionOptions{WakeMode: "disabled", AuditReason: "no injector required"}
	writeDoorbellTicket(t, pinned, ticket)
	assertState(doorbellNotApplicable)

	if err := os.WriteFile(filepath.Join(fsq.AgentBase(root, "coder"), ".wake.lock"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	ticket.Execution = nil
	writeDoorbellTicket(t, pinned, ticket)
	assertState(doorbellUnknown)
}

// Regression: a stopped seat needs its launch ticket and real process state
// to publish process-gone evidence through doctor JSON.
func TestManagedSeatProcessGoneTicketState(t *testing.T) {
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	runProcessGoneRows(t, self, []processGoneRow{
		{name: "live process", want: false},
		{name: "exited process", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, want: true},
		{name: "terminal spawn failed without a process", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.State = launch.ExecutionSpawnAttempted
			ticket.Reason = "spawn_failed"
			ticket.TmuxPane = nil
			ticket.RecoverExitedSeat = true
		}, want: true},
		// PR #2934 review: a failed spawn must not hide a seat started by hand.
		{name: "terminal spawn failed without a process with live current coop exec", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.State = launch.ExecutionSpawnAttempted
			ticket.Reason = "spawn_failed"
			ticket.TmuxPane = nil
			ticket.RecoverExitedSeat = true
		}, currentCoopExec: true, want: false},
		// A settled capture argv failure has no live process.
		{name: "pending spawn failed without a process", newTicket: func(t *testing.T, root string, holder launch.HolderIdentity) launch.ExecutionTicket {
			return codexCaptureDoorbellTicketForTest(t, root, launch.CommandsBackendName, launch.CommandsProfile().Identity())
		}, afterWrite: func(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) {
			if err := launch.FailExecutionArgv(root, ticket.Handle, ticket.LaunchNonce, errors.New("argv resolution failed")); err != nil {
				t.Fatal(err)
			}
		}, want: true},
		{name: "spawn attempted rerun without a process", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.State = launch.ExecutionSpawnAttempted
			ticket.Reason = "spawn_attempted"
			ticket.TmuxPane = nil
			ticket.RecoverExitedSeat = false
		}, want: false},
		{name: "pending launch with a live process", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.State = launch.ExecutionPending
		}, want: false},
	})
}

// The current coop-exec record of a seat whose ticket process ended decides
// whether doctor reports the seat gone.
func TestManagedSeatProcessGoneCoopExec(t *testing.T) {
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	runProcessGoneRows(t, self, []processGoneRow{
		// A hand-restarted live coop seat vetoes the stale ticket holder.
		{name: "exited ticket process with live current coop exec", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, currentCoopExec: true, want: false},
		{name: "default-tmux Codex capture with live current coop exec", newTicket: func(t *testing.T, root string, holder launch.HolderIdentity) launch.ExecutionTicket {
			return codexCaptureDoorbellTicketForTest(t, root, launch.LauncherTMux, "default")
		}, afterWrite: func(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) {
			acknowledgeDoorbellTicketForTest(t, root, ticket, self)
		}, currentCoopExec: true, want: false},
		{name: "ghostty with live current coop exec", newTicket: ghosttyDoorbellTicketForTest, afterWrite: func(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) {
			acknowledgeDoorbellTicketForTest(t, root, ticket, self)
		}, currentCoopExec: true, want: false},
		{name: "exited ticket process with unverified current coop exec", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, currentCoopExec: true, unverifiedCoopExec: true, want: false},
		{name: "exited ticket process with live current coop exec under another root", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, currentCoopExec: true, otherCoopExecRoot: true, want: true},
		// PR #2934 review: coop exec --root <symlink>, checked through the real path, is live.
		{name: "exited ticket process with live coop exec through a symlinked root", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, symlinkCoopExec: true, wantState: doorbellNoWake, want: false},
		{name: "unverified coop exec does not hide a live one through a symlinked root", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, currentCoopExec: true, unverifiedCoopExec: true, symlinkCoopExec: true, wantState: doorbellNoWake, want: false},
		{name: "unreadable coop exec record through a symlinked root", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, symlinkCoopExec: true, afterWrite: func(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) {
			dir := filepath.Join(os.Getenv("HOME"), ".amq", "exec-records", "records")
			names, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(names) != 1 {
				t.Fatalf("exec records = %d, want one", len(names))
			}
			if err := os.WriteFile(filepath.Join(dir, names[0].Name()), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, wantState: doorbellUnknown, forbidReasonPath: true},
		// PR #2934 review: incomplete coop-exec reads are unknown and never leak paths.
		{name: "unreadable current coop exec marker", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, currentCoopExec: true, afterWrite: func(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) {
			if os.Geteuid() == 0 {
				t.Skip("root ignores filesystem permission denials")
			}
			dir := filepath.Join(os.Getenv("HOME"), ".amq", "exec-records", "current")
			names, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				if filepath.Ext(name.Name()) != ".json" {
					continue
				}
				path := filepath.Join(dir, name.Name())
				if err := os.Chmod(path, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
			}
		}, wantState: doorbellUnknown, forbidReasonPath: true},
		{name: "unreadable current coop exec records directory", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, currentCoopExec: true, afterWrite: func(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) {
			if os.Geteuid() == 0 {
				t.Skip("root ignores filesystem permission denials")
			}
			path := filepath.Join(os.Getenv("HOME"), ".amq", "exec-records", "records")
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
		}, wantState: doorbellUnknown, forbidReasonPath: true},
	})
}

// Only a ticket that belongs to the current launch binding reports its seat
// gone.
func TestManagedSeatProcessGoneBinding(t *testing.T) {
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	runProcessGoneRows(t, self, []processGoneRow{
		// PR #2934 review: a closed or replaced launch must not mark its old seat
		// gone, and it keeps the doorbell that the seat process gives.
		{name: "closed launch seats can become dormant again", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, afterWrite: func(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) {
			if err := os.Remove(filepath.Join(root.Base(), "meta", "launch", "binding.json")); err != nil {
				t.Fatal(err)
			}
		}, wantState: doorbellNotRunning},
		{name: "older execution ticket does not belong to current binding", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, afterWrite: func(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) {
			ticket.LaunchNonce = "019c5a10-75d8-7eef-8db7-5ee77f70eabd"
			writeDoorbellBinding(t, root, ticket, nil)
		}, wantState: doorbellNotRunning},
		{name: "execution ticket handle is absent from current binding", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, afterWrite: func(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) {
			writeDoorbellBinding(t, root, ticket, func(binding *launch.BindingRecord) {
				binding.Resources.Resources[0].Agent = "other"
			})
		}, wantState: doorbellNotRunning},
		{name: "current binding belongs to another host", mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, afterWrite: func(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) {
			writeDoorbellBinding(t, root, ticket, func(binding *launch.BindingRecord) {
				binding.HostIdentity = "pr-2934-foreign-host"
			})
		}, wantState: doorbellUnknown},
		// PR #2934 review: launch recovery and seat replace give the ticket a
		// new nonce, so the seat matches the binding by its recorded layout.
		{name: "exited recovered seat matches current binding layout", newTicket: recoveredDoorbellTicketForTest, mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, afterWrite: writeRecoveredDoorbellBinding, want: true},
		{name: "exited replaced seat matches current binding layout", newTicket: replacedDoorbellTicketForTest, mutate: func(ticket *launch.ExecutionTicket) {
			ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
		}, afterWrite: writeReplacedDoorbellBinding, want: true},
		{name: "living replaced seat keeps the no-wake warning", newTicket: replacedDoorbellTicketForTest,
			afterWrite: writeReplacedDoorbellBinding, wantState: doorbellNoWake},
	})
}

// processGoneRow is one managed seat that doctor --ops reads.
type processGoneRow struct {
	name               string
	newTicket          func(*testing.T, string, launch.HolderIdentity) launch.ExecutionTicket
	mutate             func(*launch.ExecutionTicket)
	afterWrite         func(*testing.T, *fsq.DeliveryRoot, launch.ExecutionTicket)
	currentCoopExec    bool
	unverifiedCoopExec bool
	otherCoopExecRoot  bool
	symlinkCoopExec    bool
	want               bool
	wantState          string
	forbidReasonPath   bool
}

// runProcessGoneRows checks the doorbell that doctor --ops JSON gives each
// row. Every row sets its own HOME, so the rows run one after another.
func runProcessGoneRows(t *testing.T, self launch.HolderIdentity, rows []processGoneRow) {
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			root := secureTempDirForTest(t)
			pinned := openDoorbellTestRoot(t, root)
			if err := fsq.EnsureAgentDirs(root, "coder"); err != nil {
				t.Fatal(err)
			}
			if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"coder"}}, true); err != nil {
				t.Fatal(err)
			}
			ticket := doorbellTicketForTest(t, root, self)
			if tc.newTicket != nil {
				ticket = tc.newTicket(t, root, self)
			}
			if tc.mutate != nil {
				tc.mutate(&ticket)
			}
			if tc.currentCoopExec {
				markerHolder := self
				if tc.unverifiedCoopExec {
					// A seat started in a container: another pid namespace and another pid.
					markerHolder = launch.HolderIdentity{PID: 42, ProcessStart: self.ProcessStart, BootID: self.BootID, PIDNamespace: "4026532301"}
				}
				markerRoot := ticket.SessionRoot
				if tc.otherCoopExecRoot {
					markerRoot = filepath.Join(t.TempDir(), "collab")
					if err := fsq.EnsureRootDirs(markerRoot); err != nil {
						t.Fatal(err)
					}
				}
				publishCoopExecForTest(t, ticket, markerHolder, markerRoot)
			}
			if tc.symlinkCoopExec {
				alias := filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(ticket.SessionRoot, alias); err != nil {
					t.Fatal(err)
				}
				publishCoopExecForTest(t, ticket, self, alias)
			}
			writeDoorbellTicket(t, pinned, ticket)
			if tc.afterWrite != nil {
				tc.afterWrite(t, pinned, ticket)
			}
			got := doctorManagedDoorbellForTest(t, root)
			if got == nil {
				t.Fatal("doorbell is nil")
			}
			if tc.wantState != "" && got.State != tc.wantState {
				t.Errorf("doorbell state = %q, want %q", got.State, tc.wantState)
			}
			data, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var fields struct {
				ProcessGone bool `json:"process_gone"`
			}
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			if fields.ProcessGone != tc.want {
				t.Errorf("doorbell JSON = %s, process_gone = %t, want %t", data, fields.ProcessGone, tc.want)
			}
			if tc.forbidReasonPath && strings.Contains(got.Reason, os.Getenv("HOME")) {
				t.Errorf("doorbell reason leaks a local path: %q", got.Reason)
			}
		})
	}
}

func doctorManagedDoorbellForTest(t *testing.T, root string) *managedDoorbell {
	t.Helper()
	hideHarnessesForTest(t)
	stdout, _, err := captureEnvOutput(t, func() error {
		return runDoctor([]string{"--root", root, "--ops", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var decoded doctorResult
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Ops == nil || len(decoded.Ops.Agents) != 1 {
		t.Fatalf("doctor ops agents = %+v, want only coder", decoded.Ops)
	}
	return decoded.Ops.Agents[0].Doorbell
}

// publishCoopExecForTest writes the record that coop exec --root <root>
// writes for the seat of ticket, with holder as its process.
func publishCoopExecForTest(t *testing.T, ticket launch.ExecutionTicket, holder launch.HolderIdentity, root string) {
	t.Helper()
	// The start time of this process: a fake holder's start token has the
	// Darwin shape, which the Linux reader does not parse.
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	startUnix, err := launch.ProcessStartUnix(self)
	if err != nil {
		t.Fatal(err)
	}
	id := harnessidentity.IdentityFromEnv(buildCoopExecEnvironment(nil, root, ticket.Handle, coopSessionIdentity(root, "", root)))
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness: ticket.Provider, Holder: holder, StartUnix: startUnix,
		Root: id.Root, BaseRoot: id.BaseRoot, Session: id.Session, Me: id.Me,
		RootID: id.RootID, BaseRootID: id.BaseRootID,
	}); err != nil {
		t.Fatal(err)
	}
}

// hideHarnessesForTest gives doctor an empty PATH, so it runs no installed
// harness, such as claude --version for the dialog hook check.
func hideHarnessesForTest(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
}

func openDoorbellTestRoot(t *testing.T, root string) *fsq.DeliveryRoot {
	t.Helper()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pinned.Close() })
	return pinned
}

func doorbellTicketForTest(t *testing.T, root string, holder launch.HolderIdentity) launch.ExecutionTicket {
	t.Helper()
	return doorbellSeatTicketForTest(t, root, holder, doorbellLayoutNonce, "%1")
}

const (
	// doorbellLayoutNonce is the layout of every doorbell test seat.
	doorbellLayoutNonce = "019c5a10-75d8-7eef-8db7-5ee77f70eabb"
	// doorbellSeatNonce is the ticket nonce that launch recovery or seat
	// replace gives a seat of that layout.
	doorbellSeatNonce = "019c5a10-75d8-7eef-8db7-5ee77f70eac1"
)

// recoveredDoorbellTicketForTest is the ticket that launch recovery leaves:
// its own nonce, and the pane anchor that the seat wrapper records with the
// layout nonce of the binding.
func recoveredDoorbellTicketForTest(t *testing.T, root string, holder launch.HolderIdentity) launch.ExecutionTicket {
	t.Helper()
	return doorbellSeatTicketForTest(t, root, holder, doorbellSeatNonce, "%1")
}

// replacedDoorbellTicketForTest is the ticket that seat replace leaves: a new
// pane anchor and the seat layout association that seat replace writes.
func replacedDoorbellTicketForTest(t *testing.T, root string, holder launch.HolderIdentity) launch.ExecutionTicket {
	t.Helper()
	ticket := doorbellSeatTicketForTest(t, root, holder, doorbellSeatNonce, "%2")
	ticket.SeatLayoutNonce, ticket.SeatResource = doorbellLayoutNonce, "tmux:v1:pane:%2"
	return ticket
}

// writeRecoveredDoorbellBinding keeps the layout binding, which launch
// recovery does not change.
func writeRecoveredDoorbellBinding(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) {
	t.Helper()
	writeDoorbellBinding(t, root, ticket, func(binding *launch.BindingRecord) {
		binding.LaunchNonce = doorbellLayoutNonce
	})
}

// writeReplacedDoorbellBinding writes the binding that seat replace publishes:
// the same layout, the new pane, and a new revision that differs from the
// ticket nonce.
func writeReplacedDoorbellBinding(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) {
	t.Helper()
	writeDoorbellBinding(t, root, ticket, func(binding *launch.BindingRecord) {
		binding.LaunchNonce = doorbellLayoutNonce
		binding.Revision = "019c5a10-75d8-7eef-8db7-5ee77f70eac2"
		binding.Resources.Resources[0].OpaqueID = "tmux:v1:pane:%2"
	})
}

func doorbellSeatTicketForTest(t *testing.T, root string, holder launch.HolderIdentity, nonce, pane string) launch.ExecutionTicket {
	t.Helper()
	provider := writeExecutableScriptForTest(t, "claude", "#!/bin/sh\nexit 0\n")
	amq := writeExecutableScriptForTest(t, "amq", "#!/bin/sh\nexit 0\n")
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle: "coder", LaunchNonce: nonce,
		Mode: launch.AdapterModeMint, Provider: launch.ClaudeProvider, Backend: launch.LauncherTMux, Profile: "default",
		ProjectRoot: root, SessionRoot: root, Cwd: root,
		ProviderExecutable: provider, AMQExecutable: amq, TargetArgv: []string{provider},
		State: launch.ExecutionAcknowledged, Reason: "acknowledged",
	})
	if err != nil {
		t.Fatal(err)
	}
	ticket.RecoverExitedSeat = true
	ticket.TmuxPane = &launch.TmuxSeatProcess{
		Session: "$1", Window: "@1", Pane: pane, LayoutNonce: doorbellLayoutNonce,
		Server: holder, PaneProcess: holder, Exec: holder,
	}
	return ticket
}

func codexCaptureDoorbellTicketForTest(t *testing.T, root, backend, profile string) launch.ExecutionTicket {
	t.Helper()
	provider := writeExecutableScriptForTest(t, "codex", "#!/bin/sh\nexit 0\n")
	amq := writeExecutableScriptForTest(t, "amq", "#!/bin/sh\nexit 0\n")
	notify, err := json.Marshal([]string{amq, "__codex-notify", "--root", root, "--handle", "coder"})
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle: "coder", LaunchNonce: "019c5a10-75d8-7eef-8db7-5ee77f70eabb",
		Mode: launch.AdapterModeCapture, Provider: launch.CodexProvider, ProviderVersion: launch.CodexDaemonMinimumVersion,
		Backend: backend, Profile: profile, ProjectRoot: root, SessionRoot: root, Cwd: root,
		ProviderExecutable: provider, AMQExecutable: amq, TargetArgv: []string{provider, "-c", "notify=" + string(notify)}, State: launch.ExecutionPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func ghosttyDoorbellTicketForTest(t *testing.T, root string, holder launch.HolderIdentity) launch.ExecutionTicket {
	t.Helper()
	ticket := doorbellTicketForTest(t, root, holder)
	ticket.Backend = launch.LauncherGhostty
	ticket.Profile = (launch.Profile{Backend: launch.LauncherGhostty, Platform: "darwin", Version: 1}).Identity()
	ticket.TmuxPane = nil
	ticket.RecoverExitedSeat = false
	ticket.State = launch.ExecutionPending
	ticket.Reason = ""
	data, err := json.Marshal(ticket)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record["ghostty_seat"] = map[string]any{"layout": ticket.LaunchNonce}
	data, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &ticket); err != nil {
		t.Fatal(err)
	}
	if err := ticket.Validate(); err != nil {
		t.Fatal(err)
	}
	return ticket
}

func acknowledgeDoorbellTicketForTest(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket, live launch.HolderIdentity) {
	t.Helper()
	lease, err := launch.AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := lease.Release(); err != nil {
			t.Errorf("release launch lease: %v", err)
		}
	}()
	if err := lease.LockHandles(ticket.Handle); err != nil {
		t.Fatal(err)
	}
	ticket, err = launch.CompareAndSwapExecutionTicket(root, lease, ticket.Handle, launch.ExecutionPending, launch.ExecutionSpawnAttempted, "spawn_attempted")
	if err != nil {
		t.Fatal(err)
	}
	if ticket.Mode == launch.AdapterModeCapture {
		ticket.ProviderProcess = &live
		if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
			t.Fatal(err)
		}
	}
	ticket, err = launch.CompareAndSwapExecutionTicket(root, lease, ticket.Handle, launch.ExecutionSpawnAttempted, launch.ExecutionAcknowledged, "child_spawn_acknowledged")
	if err != nil {
		t.Fatal(err)
	}
	if ticket.LauncherExecutableIdentity == "" {
		t.Fatal("acknowledgement did not record launcher executable identity")
	}
	stale := live
	stale.BootID = "00000000-0000-4000-8000-000000000000"
	if live.BootID == stale.BootID {
		stale.BootID = "11111111-1111-4111-8111-111111111111"
	}
	ticket.ExecutionProcess = &stale
	if ticket.ProviderProcess != nil {
		ticket.ProviderProcess = &stale
	}
	if ticket.GhosttySeat != nil {
		ticket.GhosttySeat.Holder = &stale
	}
	if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
}

func writeDoorbellTicketAtPath(t *testing.T, root string, ticket launch.ExecutionTicket) {
	t.Helper()
	pinned := openDoorbellTestRoot(t, root)
	writeDoorbellTicket(t, pinned, ticket)
}

func writeDoorbellTicket(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) {
	t.Helper()
	lease, err := launch.AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(ticket.Handle); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	writeDoorbellBinding(t, root, ticket, nil)
}

func writeDoorbellBinding(t *testing.T, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket, mutate func(*launch.BindingRecord)) {
	t.Helper()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	lease, err := launch.AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := lease.Release(); err != nil {
			t.Errorf("release launch lease: %v", err)
		}
	}()
	if err := lease.LockHandles(ticket.Handle); err != nil {
		t.Fatal(err)
	}
	binding := launch.BindingRecord{
		Version: launch.BindingVersion, Backend: ticket.Backend, HostIdentity: host,
		InstanceIdentity: "doorbell-test-instance", Profile: ticket.Profile, LaunchNonce: ticket.LaunchNonce,
		Resources: launch.ResourceIdentitySet{Version: launch.ResourceSetVersion, Resources: []launch.ResourceIdentity{{
			OpaqueID: "tmux:v1:pane:%1", Agent: ticket.Handle,
		}}},
	}
	if mutate != nil {
		mutate(&binding)
	}
	if err := launch.WriteBinding(root, lease, binding); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorOpsReportsManagedDoorbell(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "coder"); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"coder"}}, true); err != nil {
		t.Fatal(err)
	}
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ticket := doorbellTicketForTest(t, root, self)
	writeDoorbellTicketAtPath(t, root, ticket)
	result := runOpsChecks(root, "test_source", false)
	if len(result.Agents) != 1 || result.Agents[0].Doorbell == nil || result.Agents[0].Doorbell.State != doorbellNoWake {
		t.Fatalf("agent doorbell = %+v, want no_wake", result.Agents)
	}
	var hint *opsHint
	for i := range result.Hints {
		if result.Hints[i].Code == "no_wake" {
			hint = &result.Hints[i]
		}
	}
	if hint == nil || hint.ManagedDoorbell == nil || hint.ManagedDoorbell.Remedy != "remedy: amq wake check --root "+shellQuoteArg(root)+" --me coder" {
		t.Fatalf("doorbell hint = %+v", hint)
	}
	stdout, _, err := captureEnvOutput(t, func() error { return runDoctor([]string{"--root", root}) })
	if err != nil || !strings.Contains(stdout, "coder: running without a doorbell") || !strings.Contains(stdout, "remedy: amq wake check --root "+shellQuoteArg(root)+" --me coder") {
		t.Fatalf("plain doctor: err=%v stdout=%s", err, stdout)
	}
	stdout, _, err = captureEnvOutput(t, func() error { return runDoctor([]string{"--root", root, "--json", "--ops"}) })
	if err != nil {
		t.Fatal(err)
	}
	var decoded doctorResult
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Ops == nil || len(decoded.Ops.Agents) != 1 || decoded.Ops.Agents[0].Doorbell == nil || decoded.Ops.Agents[0].Doorbell.State != doorbellNoWake {
		t.Fatalf("doctor JSON = %+v", decoded.Ops)
	}
}

// PR #2934 review: an unreadable exec record must not put the local home
// path in doctor JSON or in the board roster built from that doctor output.
func TestDoctorOpsUnreadableExecRecordsOmitsLocalPath(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores filesystem permission denials")
	}
	t.Setenv("HOME", t.TempDir())
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "coder"); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"coder"}}, true); err != nil {
		t.Fatal(err)
	}
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ticket := doorbellTicketForTest(t, root, self)
	ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
	writeDoorbellTicketAtPath(t, root, ticket)
	publishCoopExecForTest(t, ticket, self, root)
	records := filepath.Join(os.Getenv("HOME"), ".amq", "exec-records", "records")
	if err := os.Chmod(records, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(records, 0o700) })
	hideHarnessesForTest(t)

	stdout, _, err := captureEnvOutput(t, func() error {
		return runDoctor([]string{"--root", root, "--ops", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var decoded doctorResult
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Ops == nil || len(decoded.Ops.Agents) != 1 || decoded.Ops.Agents[0].Doorbell == nil {
		t.Fatalf("doctor doorbell = %+v", decoded.Ops)
	}
	if reason := decoded.Ops.Agents[0].Doorbell.Reason; reason != "current coop-exec records are unreadable" || strings.Contains(reason, os.Getenv("HOME")) {
		t.Errorf("doctor doorbell reason = %q, want fixed text without a local path", reason)
	}
	envDoc, err := json.Marshal(map[string]any{"base_root": root, "project": "p", "peers": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	sessionDoc, err := json.Marshal(map[string]any{"sessions": []any{}, "base": map[string]any{"path": root, "agents": []string{"coder"}}})
	if err != nil {
		t.Fatal(err)
	}
	result := boardsource.BuildAMQ(boardsource.AMQCapture{
		Env: envDoc, SessionList: sessionDoc, Who: []byte(`[{"name":"","agents":[{"handle":"coder"}]}]`),
		Doctor: map[string][]byte{"": []byte(stdout)}, DoctorErr: map[string]error{},
		ThreadOpen: []byte(`{"schema":"amq/thread-open/v1","items":[]}`), ObservedAt: time.Now(),
	})
	if result.Status != board.StatusOK || len(result.Roster) != 1 {
		t.Fatalf("board source result = %+v", result)
	}
	boardJSON, err := json.Marshal(board.Model{Roster: []board.RosterSession{{Agents: []board.RosterAgent{{RosterEntry: result.Roster[0]}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(boardJSON), os.Getenv("HOME")) {
		t.Errorf("board JSON leaks the local home path: %s", boardJSON)
	}
}

func TestCoopOptionalWakeWarningNamesRemedy(t *testing.T) {
	_, stderr, err := captureEnvOutput(t, func() error {
		return handleCoopWakeSetupFailure(false, wakeLockInspection{}, "start wake", "coder", errors.New("exited"))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"start wake: exited", "remedy: amq wake check --me coder"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr = %q, missing %q", stderr, want)
		}
	}
	if err := handleCoopWakeSetupFailure(true, wakeLockInspection{}, "start wake", "coder", errors.New("exited")); err == nil {
		t.Fatal("--require-wake accepted an unavailable wake")
	}
}

func TestCoopOptionalWakeLateReadyWarningNamesRemedy(t *testing.T) {
	readyPath := filepath.Join(secureTempDirForTest(t), "wake-ready")
	_, stderr, err := captureEnvOutput(t, func() error {
		readyErr := waitForWakeReadyWithOwner(nil, readyPath, "", "coder", nil, 20*time.Millisecond)
		if readyErr == nil {
			t.Fatal("late wake was ready")
		}
		warnOptionalWakeLateReady("coder", readyErr)
		return nil
	})
	if err != nil || !strings.Contains(stderr, "warning: failed to prepare amq wake") || !strings.Contains(stderr, managedDoorbellRemedyFor("coder")) {
		t.Fatalf("err=%v stderr=%q", err, stderr)
	}
}

// PR #2934 review: the board reads doctor --facts, which left out the
// doorbell, so a seat whose process ended never showed Off on the board.
func TestDoctorFactsShowsExitedSeatOffOnBoard(t *testing.T) {
	project, base, root := doorbellFactsProjectForTest(t)
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ticket := doorbellTicketForTest(t, root, self)
	ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
	writeDoorbellTicketAtPath(t, root, ticket)
	hideHarnessesForTest(t)

	now := time.Now()
	result := boardsource.AMQ{}.Read(context.Background(), board.Env{
		Dir: project, Now: func() time.Time { return now }, Run: inProcessAMQRunner{t: t},
	})
	if result.Status != board.StatusOK || len(result.Roster) != 1 || result.Roster[0].Doorbell == nil || !result.Roster[0].Doorbell.ProcessGone {
		t.Fatalf("board source roster = %+v (%s)", result.Roster, result.Detail)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	state, err := store.CommitState(context.Background(), board.Acquisition{ProjectID: initial.ProjectID, Input: board.Input{
		Now: now, Results: []board.NamedResult{{Name: "amq", Result: result}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	model := state.Project(board.DefaultConfig(), now, "test")
	if len(model.Stations) != 1 || model.Stations[0].Handle != "coder" || model.Stations[0].State != board.StationOff {
		t.Fatalf("stations = %+v, want coder Off", model.Stations)
	}
}

// PR #2934 review: a read error that passes between the board's commands
// leaves a pass that is not complete. session list and doctor cannot read the
// agents folder and leave the seat out, while thread open, run after the
// folder is readable again, succeeds. The seat keeps its first process-gone
// time, so a send after that time still proves a hand restart.
func TestDoctorFactsKeepProcessGoneTimeAcrossAPassingReadError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores filesystem permission denials")
	}
	project, base, root := doorbellFactsProjectForTest(t)
	if err := fsq.EnsureAgentDirs(root, "lead"); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"coder", "lead"}}, true); err != nil {
		t.Fatal(err)
	}
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ticket := doorbellTicketForTest(t, root, self)
	ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
	writeDoorbellTicketAtPath(t, root, ticket)
	hideHarnessesForTest(t)
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	agents := filepath.Join(root, "agents")
	t.Cleanup(func() { _ = os.Chmod(agents, 0o700) })
	read := func(now time.Time, run board.Runner) board.Result {
		t.Helper()
		result := boardsource.AMQ{}.Read(context.Background(), board.Env{Dir: project, Now: func() time.Time { return now }, Run: run})
		if state, err = store.CommitState(context.Background(), board.Acquisition{ProjectID: state.ProjectID, Input: board.Input{
			Now: now, Results: []board.NamedResult{{Name: "amq", Result: result}},
		}}); err != nil {
			t.Fatal(err)
		}
		return result
	}
	coderGone := func(e board.RosterEntry) bool {
		return e.Handle == "coder" && e.Doorbell != nil && e.Doorbell.ProcessGone
	}
	if first := read(time.Now().Add(-time.Second), inProcessAMQRunner{t: t}); !slices.ContainsFunc(first.Roster, coderGone) {
		t.Fatalf("first pass roster = %+v (%s), want coder process-gone", first.Roster, first.Detail)
	}
	if err := runSend([]string{"--root", root, "--me", "coder", "--to", "lead", "--body", "back after a restart by hand"}); err != nil {
		t.Fatal(err)
	}
	passing := read(time.Now(), agentsUnreadableRunner{inProcessAMQRunner{t: t}, agents})
	if passing.Status == board.StatusOK || passing.ReadFailed || slices.ContainsFunc(passing.Roster, func(e board.RosterEntry) bool { return e.Handle == "coder" }) {
		t.Fatalf("pass with the passing read error: status %s, read failed %t, roster %+v; want degraded, not failed, without coder", passing.Status, passing.ReadFailed, passing.Roster)
	}
	last := time.Now().Add(time.Second)
	if again := read(last, inProcessAMQRunner{t: t}); !slices.ContainsFunc(again.Roster, coderGone) {
		t.Fatalf("last pass roster = %+v (%s), want coder process-gone", again.Roster, again.Detail)
	}
	stations := state.Project(board.DefaultConfig(), last, "test").Stations
	i := slices.IndexFunc(stations, func(st board.Station) bool { return st.Handle == "coder" })
	if i < 0 {
		t.Fatalf("no coder station in %d stations", len(stations))
	}
	if stations[i].State == board.StationOff {
		t.Fatalf("coder station is Off (%s), want not Off: it sent after the first process-gone reading", stations[i].StateWhy)
	}
}

// agentsUnreadableRunner makes one session's agents folder unreadable while
// session list, who and doctor run, and readable again for every other
// command.
type agentsUnreadableRunner struct {
	inProcessAMQRunner
	agents string
}

func (r agentsUnreadableRunner) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	mode := os.FileMode(0o700)
	if len(argv) > 1 && (argv[1] == "session" || argv[1] == "who" || argv[1] == "doctor") {
		mode = 0
	}
	if err := os.Chmod(r.agents, mode); err != nil {
		return nil, err
	}
	return r.inProcessAMQRunner.Run(ctx, dir, argv)
}

func (r agentsUnreadableRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

// inProcessAMQRunner answers the board's read-only amq commands with this
// build's real commands. The launch close preview would ask the terminal
// backend, so it is left unavailable.
type inProcessAMQRunner struct{ t *testing.T }

func (r inProcessAMQRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	if len(argv) < 2 || argv[0] != "amq" || argv[1] == "launch" {
		return nil, fmt.Errorf("%v is not available in this test", argv)
	}
	stdout, _, err := captureEnvOutput(r.t, func() error {
		return Run(append([]string{"--no-update-check"}, argv[1:]...), "test")
	})
	return []byte(stdout), err
}

func (r inProcessAMQRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

// PR #2934 review: an unreadable wake lock put its local path into the
// doorbell reason, which the facts view now brings to the board.
func TestDoctorUnreadableWakeLockReasonOmitsPath(t *testing.T) {
	_, _, root := doorbellFactsProjectForTest(t)
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	writeDoorbellTicketAtPath(t, root, doorbellTicketForTest(t, root, self))
	// The lock reader refuses mode 0 before it opens the file, so this lock
	// is unreadable for root too.
	lockPath := filepath.Join(fsq.AgentBase(root, "coder"), ".wake.lock")
	if err := os.WriteFile(lockPath, []byte("{}"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockPath, 0o600) })
	hideHarnessesForTest(t)
	const want = "wake lock is unverified"

	stdout, _, err := captureEnvOutput(t, func() error {
		return runDoctor([]string{"--root", root, "--ops", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var ops doctorResult
	if err := json.Unmarshal([]byte(stdout), &ops); err != nil {
		t.Fatal(err)
	}
	if ops.Ops == nil || len(ops.Ops.Agents) != 1 || ops.Ops.Agents[0].Doorbell == nil {
		t.Fatalf("doctor --ops = %+v, want one doorbell", ops.Ops)
	}
	if got := ops.Ops.Agents[0].Doorbell.Reason; got != want {
		t.Errorf("doctor --ops doorbell reason = %q, want %q", got, want)
	}

	stdout, _, err = captureEnvOutput(t, func() error {
		return runDoctor([]string{"--facts", "--all-sessions", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var facts map[string]doctorFactsRow
	if err := json.Unmarshal([]byte(stdout), &facts); err != nil {
		t.Fatal(err)
	}
	row := facts[root]
	if row.Ops == nil || len(row.Ops.Agents) != 1 || row.Ops.Agents[0].Doorbell == nil {
		t.Fatalf("doctor --facts row = %+v, want one doorbell", row.Ops)
	}
	if got := row.Ops.Agents[0].Doorbell.Reason; got != want {
		t.Errorf("doctor --facts doorbell reason = %q, want %q", got, want)
	}
	if strings.Contains(stdout, lockPath) {
		t.Errorf("doctor --facts leaks the wake lock path: %s", stdout)
	}
}

// doorbellFactsProjectForTest makes a project whose base root has one
// session with a configured coder mailbox, selected through the environment
// as the board runs doctor --facts.
func doorbellFactsProjectForTest(t *testing.T) (project, base, root string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	for _, key := range []string{envSession, envGlobalRoot, envRootID, envBaseRootID} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	project = secureTempDirForTest(t)
	t.Chdir(project)
	base = filepath.Join(project, defaultCoopRoot)
	root = filepath.Join(base, "collab")
	if err := fsq.EnsureRootDirs(base); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "coder"); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"coder"}}, true); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envRoot, root)
	t.Setenv(envBaseRoot, base)
	return project, base, root
}

// One doctor run reads the current coop-exec markers once, and every ended
// seat it checks uses that scan. A marker that turns unreadable after the
// scan changes only the next run.
func TestManagedDoorbellsShareOneCoopExecScan(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := secureTempDirForTest(t)
	pinned := openDoorbellTestRoot(t, root)
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ticket := doorbellTicketForTest(t, root, self)
	ticket.TmuxPane.Exec = deadSeatHolderForTest(t)
	writeDoorbellTicket(t, pinned, ticket)
	publishCoopExecForTest(t, ticket, ticket.TmuxPane.Exec, root)
	scan := new(harnessidentity.ExecCurrentScan)
	if got := inspectManagedSeatDoorbell(pinned, "coder", scan); got == nil || got.State != doorbellNotRunning {
		t.Fatalf("first seat doorbell = %+v, want not_running", got)
	}
	// A marker of another seat that turns unreadable after the scan.
	marker := filepath.Join(os.Getenv("HOME"), ".amq", "exec-records", "current", strings.Repeat("0", 32)+".json")
	if err := os.WriteFile(marker, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := inspectManagedSeatDoorbell(pinned, "coder", scan); got == nil || got.State != doorbellNotRunning {
		t.Fatalf("next seat doorbell = %+v, want not_running from the shared scan", got)
	}
	if got := inspectManagedSeatDoorbell(pinned, "coder", nil); got == nil || got.State != doorbellUnknown || got.Reason != "current coop-exec records are unreadable" {
		t.Fatalf("doorbell with a new scan = %+v, want unknown: an unreadable marker can belong to this seat", got)
	}
}
