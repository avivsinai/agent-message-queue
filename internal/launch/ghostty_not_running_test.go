package launch

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// A user reported that amq launch --launcher tmux --dry-run --json opened the
// Ghostty app when the session's saved layout was a Ghostty one and Ghostty
// was not running. macOS starts an app for an AppleScript that reads its
// windows by name, and the read-only Ghostty checks did that. With Ghostty not running,
// the dry run, the reconcile before the trust check and the launch preview must
// read no window and start no app, and a real launch must still start it.

// seedStoppedGhostty writes a two-seat Ghostty session, then quits Ghostty,
// which takes its windows with it. The request holds the backend that the next
// amq command builds, which has not seen Ghostty run.
func seedStoppedGhostty(t *testing.T) (*GhosttyBackend, *fakeGhostty, ReconcileRequest) {
	t.Helper()
	_, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
	writeGhosttyMissingSeatBinding(t, request, binding)
	request.Config.RecoverExitedSeats = true
	request.Config.Agents = append(request.Config.Agents, ProjectAgentConfig{Handle: "codex", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled})
	fake.windows, fake.stopped = nil, true
	backend := nextCommandBackend(t, fake)
	request.Backends[LauncherGhostty] = backend
	return backend, fake, request
}

// nextCommandBackend is the backend that a new amq command builds around the
// same Ghostty.
func nextCommandBackend(t *testing.T, fake *fakeGhostty) *GhosttyBackend {
	backend, _ := newFakeGhosttyBackend(t)
	backend.run, backend.processStart = fake.run, fake.processStart
	return backend
}

func ghosttyOpNames(ops [][]string) []string {
	names := make([]string, 0, len(ops))
	for _, op := range ops {
		names = append(names, op[0])
	}
	return names
}

func TestGhosttyDryRunStartsNoGhostty(t *testing.T) {
	_, fake, request := seedStoppedGhostty(t)
	request.Launcher = LauncherTMux
	request.Backends[LauncherTMux] = &reconcileBackend{name: LauncherTMux}
	request.ConfirmTrust = nil
	// The reported run: the digest is not trusted, so the dry run stops at the
	// trust check, after the seat-recovery read of the saved layout.
	trustDryRunPlan(t, &request)
	if fake.started {
		t.Fatalf("the untrusted dry run started Ghostty: ops %v", fake.ops())
	}
	// A trusted dry run also detects and inspects the saved layout.
	before := len(fake.ops())
	result, err := Reconcile(request)
	if err != nil || result.Reason == "untrusted_config_digest" || fake.started {
		t.Fatalf("trusted dry run = %#v, %v; started Ghostty %v, ops %v", result, err, fake.started, fake.ops()[before:])
	}
}

// The board's new-team view and amq team new preview a launch through Prepare,
// which detects and inspects the session's saved layout.
func TestGhosttyLaunchPreviewStartsNoGhostty(t *testing.T) {
	backend, fake, request := seedStoppedGhostty(t)
	binding, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	// Prepare reads a session root named after the session.
	sessionRoot := filepath.Join(t.TempDir(), request.Session)
	if err := fsq.EnsureRootDirs(sessionRoot); err != nil {
		t.Fatal(err)
	}
	writePrepareBinding(t, sessionRoot, binding)
	before := len(fake.ops())
	_, err = Prepare(context.Background(), PrepareRequest{
		Target:        PrepareTarget{ProjectRoot: request.ProjectRoot, SessionRoot: sessionRoot, Session: request.Session},
		SubjectSchema: SubjectSchemaV2, Launcher: LauncherCommands, IntentDigest: "sha256:" + string(bytes.Repeat([]byte{'b'}, 64)),
		Participants: []PrepareParticipant{{Handle: "operator", Runnable: false}},
	}, PrepareDependencies{
		Backends:     map[string]Backend{LauncherCommands: &prepareTestBackend{}, LauncherGhostty: backend},
		AdapterFor:   func(provider, executable string) HarnessAdapter { return prepareTestAdapter{provider: provider} },
		HostIdentity: request.HostIdentity,
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if fake.started {
		t.Fatalf("the launch preview started Ghostty: ops %v", fake.ops()[before:])
	}
}

// A dry run after an interrupted launch classifies the launch journal, which
// reads the journaled Ghostty window and terminals.
func TestGhosttyDryRunWithLaunchJournalStartsNoGhostty(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	request := reconcileFixture(t, backend)
	request.HostIdentity = ""
	crash := errors.New("injected crash")
	request.CrashHook = func(stage string) error {
		if stage == "journal_created" {
			return crash
		}
		return nil
	}
	if _, err := Reconcile(request); !errors.Is(err, crash) {
		t.Fatalf("interrupted launch error = %v", err)
	}
	if _, err := LoadJournal(request.Root); err != nil {
		t.Fatalf("launch journal: %v", err)
	}
	fake.windows, fake.stopped = nil, true
	request.Backends[LauncherGhostty] = nextCommandBackend(t, fake)
	request.CrashHook, request.ConfirmTrust, request.DryRun = nil, nil, true
	before := len(fake.ops())
	if _, err := Reconcile(request); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if fake.started {
		t.Fatalf("the dry run started Ghostty: ops %v", fake.ops()[before:])
	}
}

// A real launch starts a Ghostty that does not run, once, before its first
// window, and waits until its process runs and it answers a window list,
// sleeping between the checks. Later reads skip the process check. It does
// not start a running Ghostty again. A Ghostty that quit after the same
// command saw it run is started again.
func TestGhosttyCreateStartsGhosttyOnce(t *testing.T) {
	testGhosttyCreateStart(t, []ghosttyCreateStartRow{
		{name: "not running", stopped: true, starts: 1},
		{name: "slow cold start", stopped: true, startPolls: 3, starts: 1},
		{name: "process shows before the app answers", stopped: true, startPolls: 1, busyPolls: 2, starts: 1},
		{name: "running", starts: 0},
		{name: "quit after the command saw it run", stopped: true, starts: 1, sameCommand: true},
	})
}

// Before its first window, a real launch refuses when the copy that runs is
// too old, or when within the create limit no process appears or the app
// never answers. The refusal names the last error.
func TestGhosttyCreateRefusesAFailedStart(t *testing.T) {
	testGhosttyCreateStart(t, []ghosttyCreateStartRow{
		{name: "started copy too old", stopped: true, runningVersion: "1.2.0", starts: 1, refused: "outside"},
		{name: "no process appears", stopped: true, startPolls: math.MaxInt, limit: 100 * time.Millisecond, starts: 1, refused: "did not start"},
		{name: "app never answers", stopped: true, busyPolls: math.MaxInt, limit: 100 * time.Millisecond, starts: 1, refused: "Application isn't running"},
	})
}

type ghosttyCreateStartRow struct {
	name           string
	stopped        bool
	runningVersion string
	startPolls     int
	busyPolls      int
	limit          time.Duration
	starts         int
	refused        string
	// sameCommand keeps the backend that saw Ghostty run before it quit.
	sameCommand bool
}

func testGhosttyCreateStart(t *testing.T, rows []ghosttyCreateStartRow) {
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			backend, fake := newFakeGhosttyBackend(t)
			request := reconcileFixture(t, backend)
			if !tc.sameCommand {
				backend = nextCommandBackend(t, fake)
			}
			backend.createTimeout = cmp.Or(tc.limit, 500*time.Millisecond)
			sleeps := 0
			backend.sleep = func(ctx context.Context, d time.Duration) error {
				sleeps++
				return sleepContext(ctx, d)
			}
			fake.stopped, fake.runningVersion = tc.stopped, tc.runningVersion
			fake.startPolls, fake.busyPolls = tc.startPolls, tc.busyPolls
			before := len(fake.ops())
			plan := ghosttyTestPlan(request.ProjectRoot, "019c5a10-75d8-7eef-8db7-5ee77f70a300")
			_, err := backend.Create(CreateRequest{ProjectRoot: request.ProjectRoot, Session: request.Session, Plan: plan, AMQPath: writeGhosttySleepAMQ(t), Root: request.Root})
			var refused *DefinitePreCreateError
			if (err != nil) != (tc.refused != "") || (err != nil && (!errors.As(err, &refused) || !strings.Contains(err.Error(), tc.refused))) {
				t.Fatalf("Create err = %v", err)
			}
			ops := ghosttyOpNames(fake.ops()[before:])
			starts := 0
			for _, op := range ops {
				if op == "launch" {
					starts++
				}
			}
			start, window := slices.Index(ops, "launch"), slices.Index(ops, "new-window")
			if starts != tc.starts || (tc.refused != "" && window != -1) || (tc.refused == "" && start > window) ||
				(start != -1 && slices.Contains(ops[start:], "app-running")) {
				t.Fatalf("Create ran %d starts, ops %v", starts, ops)
			}
			// One sleep after each check that found Ghostty not ready. With a
			// limit, no more sleeps than the limit holds at the 10 ms poll.
			wrongSleeps := sleeps != tc.startPolls+tc.busyPolls
			if tc.limit != 0 {
				wrongSleeps = sleeps > int(tc.limit/(10*time.Millisecond))+1
			}
			if wrongSleeps {
				t.Fatalf("Create slept %d times, ops %v", sleeps, ops)
			}
		})
	}
}

// One Inspect runs the process check once. With Ghostty running, Detect's
// check covers the reads, so Inspect runs the same four scripts as before the
// check existed. With Ghostty stopped, the saved window reads as absent, also
// when another process reuses the saved pid. When the process lookup comes
// back empty but the saved Ghostty process still runs, the window reads as
// unknown.
func TestGhosttyInspectChecksProcessOnce(t *testing.T) {
	for _, tc := range []struct {
		name            string
		stopped, hidden bool
		pidStartOffset  float64
		status          InspectStatus
		ops             []string
	}{
		{"running", false, false, 0, InspectPresent, []string{"app-version", "list-windows", "app-generation", "window-terminals"}},
		{"stopped", true, false, 0, InspectAbsent, []string{"app-version", "app-running"}},
		{"stopped, saved pid reused", true, false, 3600, InspectAbsent, []string{"app-version", "app-running"}},
		// Outside the 1 s window that covers launch date against kernel start.
		{"stopped, saved pid reused 1.5 s later", true, false, 1.5, InspectAbsent, []string{"app-version", "app-running"}},
		{"process lookup empty", false, true, 0, InspectUnknown, []string{"app-version", "app-running"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
			fake.stopped, fake.hidden, fake.pidStartOffset = tc.stopped, tc.hidden, tc.pidStartOffset
			before := len(fake.ops())
			inspected, err := nextCommandBackend(t, fake).Inspect(InspectRequest{Root: request.Root, Binding: binding})
			ops := ghosttyOpNames(fake.ops()[before:])
			if err != nil || inspected.Status != tc.status || !slices.Equal(ops, tc.ops) {
				t.Fatalf("Inspect = %#v, %v; ops %v", inspected, err, ops)
			}
		})
	}
}

// The journal of an interrupted launch, read by a new command. With Ghostty
// stopped, its terminals are absent, also when another process reuses the
// saved pid. When the process lookup comes back empty but the saved Ghostty
// process still runs, Reclaim answers unknown, as Inspect does, also for a
// journal whose generation is only in its candidate binding.
func TestGhosttyReclaimReadsAnEmptyProcessListWithALiveProcessAsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		hidden               bool
		pidStartOffset       float64
		candidateBindingOnly bool
		status               ReclaimStatus
	}{
		{"stopped", false, 0, false, ReclaimAbsent},
		{"stopped, saved pid reused", false, 3600, false, ReclaimAbsent},
		{"process lookup empty", true, 0, false, ReclaimUnknown},
		{"process lookup empty, candidate binding only", true, 0, true, ReclaimUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
			journal := LaunchJournal{Phase: JournalCreated, Backend: LauncherGhostty, LaunchNonce: binding.LaunchNonce, Binding: &binding}
			if tc.candidateBindingOnly {
				journal.Binding, journal.CandidateBinding = nil, &binding
			}
			var err error
			if journal.RootIdentity, err = canonicalIdentity(request.Root.Base()); err != nil {
				t.Fatal(err)
			}
			fake.stopped, fake.hidden, fake.pidStartOffset = !tc.hidden, tc.hidden, tc.pidStartOffset
			reclaimed, err := nextCommandBackend(t, fake).Reclaim(ReclaimRequest{Journal: journal, Root: request.Root})
			if err != nil || reclaimed.Status != tc.status {
				t.Fatalf("Reclaim = %#v, %v", reclaimed, err)
			}
		})
	}
}

// When the process lookup comes back empty but the saved Ghostty process
// still runs, the refusal of the saved layout, by a dry run and by a launch,
// and of an interrupted launch's journal names the way out.
func TestGhosttyHiddenProcessRefusalsNameTheRemedy(t *testing.T) {
	t.Run("saved layout", func(t *testing.T) {
		_, fake, request := seedStoppedGhostty(t)
		request.ConfirmTrust = nil
		trustDryRunPlan(t, &request)
		fake.stopped, fake.hidden = false, true
		for _, dryRun := range []bool{true, false} {
			request.DryRun = dryRun
			result, err := Reconcile(request)
			if err != nil || result.Reason != "inspect_unknown" || result.Remedy != ghosttyHiddenRemedy {
				t.Fatalf("dry run %v = %#v, %v", dryRun, result, err)
			}
		}
	})
	t.Run("interrupted launch journal", func(t *testing.T) {
		backend, fake := newFakeGhosttyBackend(t)
		request := reconcileFixture(t, backend)
		request.HostIdentity = ""
		crash := errors.New("injected crash")
		request.CrashHook = func(stage string) error {
			if stage == "journal_created" {
				return crash
			}
			return nil
		}
		if _, err := Reconcile(request); !errors.Is(err, crash) {
			t.Fatalf("interrupted launch error = %v", err)
		}
		fake.windows, fake.hidden = nil, true
		request.Backends[LauncherGhostty] = nextCommandBackend(t, fake)
		request.CrashHook = nil
		result, err := Reconcile(request)
		if err != nil || result.Reason != "ghostty_orphan_unclassified" || result.Remedy != ghosttyHiddenRemedy {
			t.Fatalf("launch = %#v, %v", result, err)
		}
	})
}

// When the process check fails, a dry run treats Ghostty as not available and
// makes no call addressed to the app by name, which would start it.
func TestGhosttyDryRunWithFailedProcessCheckAsksNoAppByName(t *testing.T) {
	backend, fake, request := seedStoppedGhostty(t)
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		if slices.Contains(ghosttyProcessOps, args[0]) {
			return "", errors.New("the process script failed")
		}
		return fake.run(ctx, args...)
	}
	request.Launcher = LauncherTMux
	request.Backends[LauncherTMux] = &reconcileBackend{name: LauncherTMux}
	request.ConfirmTrust = nil
	before := len(fake.ops())
	// The reported untrusted run, then a trusted run, which also detects.
	trustDryRunPlan(t, &request)
	if _, err := Reconcile(request); err != nil {
		t.Fatalf("trusted dry run: %v", err)
	}
	if ops := fake.ops()[before:]; len(ops) != 0 {
		t.Fatalf("the dry run asked Ghostty by name: ops %v", ops)
	}
}
