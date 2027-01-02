package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type fakeGhostty struct {
	mu         sync.Mutex
	log        [][]string
	generation string
	version    string
	windows    []fakeGhosttyWindow
	seq        int
	fail       string
	unhealthy  bool
	processes  string
	reuseNext  string
	// newTabError closes every window at one Apple event boundary in new-tab.
	newTabError string
	// stopped is a Ghostty that does not run. Like macOS, the fake starts it
	// for launch and for every script that reads or changes windows by name,
	// and records that it did. The process script and /bin/ps never start it.
	stopped bool
	started bool
	// startPolls is how many process checks after a start still see no
	// Ghostty, and busyPolls how many window lists after that still get no
	// answer, as during a slow cold start.
	startPolls, busyPolls int
	// pidStartOffset, in seconds after the saved start, is when another
	// process that holds the pid of a stopped Ghostty started (0: none).
	pidStartOffset float64
	// hidden is a Ghostty that runs while the process lookup returns an
	// empty list, as when macOS blocks the lookup.
	hidden bool
	// runningVersion is the version of the copy that runs, when it is not the
	// copy whose bundle Detect reads.
	runningVersion string
}

type fakeGhosttyWindow struct {
	id        string
	tabID     string
	terminals []string
	extraTabs []fakeGhosttyTab
}

type fakeGhosttyTab struct {
	id        string
	terminals []string
}

func fakeGhosttyAllTerminals(window fakeGhosttyWindow) []string {
	ids := slices.Clone(window.terminals)
	for _, tab := range window.extraTabs {
		ids = append(ids, tab.terminals...)
	}
	return ids
}

func (f *fakeGhostty) closeTab(windowID, tabID string) {
	keptWindows := f.windows[:0]
	for _, window := range f.windows {
		if window.id != windowID {
			keptWindows = append(keptWindows, window)
			continue
		}
		if window.tabID == tabID {
			window.tabID, window.terminals = "", nil
		}
		keptTabs := window.extraTabs[:0]
		for _, tab := range window.extraTabs {
			if tab.id != tabID {
				keptTabs = append(keptTabs, tab)
			}
		}
		window.extraTabs = keptTabs
		if window.tabID != "" || len(window.extraTabs) > 0 {
			keptWindows = append(keptWindows, window)
		}
	}
	f.windows = keptWindows
}

func (f *fakeGhostty) closeTerminal(windowID, terminalID string) error {
	want := strings.ToUpper(terminalID)
	for i := range f.windows {
		window := &f.windows[i]
		if window.id != windowID {
			continue
		}
		matches := 0
		for _, id := range fakeGhosttyAllTerminals(*window) {
			if strings.ToUpper(id) == want {
				matches++
			}
		}
		if matches != 1 {
			return errors.New("ghostty terminal is not unique in the bound window")
		}
		window.terminals = slices.DeleteFunc(window.terminals, func(id string) bool { return strings.ToUpper(id) == want })
		if len(window.terminals) == 0 {
			window.tabID = ""
		}
		for j := range window.extraTabs {
			tab := &window.extraTabs[j]
			tab.terminals = slices.DeleteFunc(tab.terminals, func(id string) bool { return strings.ToUpper(id) == want })
		}
		window.extraTabs = slices.DeleteFunc(window.extraTabs, func(tab fakeGhosttyTab) bool { return len(tab.terminals) == 0 })
		if window.tabID == "" && len(window.extraTabs) == 0 {
			f.windows = slices.Delete(f.windows, i, i+1)
		}
		return nil
	}
	return errors.New("ghostty window is absent")
}

func fakeGhosttyNewTabFallsBack(stage string) bool {
	script, err := ghosttyScript("new-tab")
	if err != nil {
		return false
	}
	tryAt := strings.Index(script, "\n\t\ttry")
	errorAt := strings.Index(script, "\n\t\ton error")
	target := "set win to front window"
	if stage == "create" {
		target = "new tab in win"
	}
	targetAt := strings.Index(script, target)
	zeroAt := strings.Index(script, "if (count of windows) is 0 then")
	windowAt := strings.Index(script, "set win to new window with configuration cfg")
	return tryAt >= 0 && targetAt > tryAt && errorAt > targetAt && zeroAt > errorAt && windowAt > zeroAt
}

func fakeGhosttyNewTabHandlesMissingValue() bool {
	script, err := ghosttyScript("new-tab")
	if err != nil {
		return false
	}
	missingAt := strings.Index(script, "if win is missing value then set makeWindow to true")
	createAt := strings.Index(script, "new tab in win")
	return missingAt >= 0 && createAt > missingAt
}

func fakeGhosttyTabMissingAnswer() string {
	script, err := ghosttyScript("tab-terminals")
	if err != nil {
		return ""
	}
	_, rest, found := strings.Cut(script, `if (count of found) is 0 then return "`)
	if !found {
		return ""
	}
	answer, _, _ := strings.Cut(rest, `"`)
	return answer
}

func (f *fakeGhostty) run(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(args) == 0 {
		return "", errors.New("missing ghostty op")
	}
	f.log = append(f.log, append([]string(nil), args...))
	op := args[0]
	if f.fail == op || f.fail == "*" {
		return "", errors.New("injected failure")
	}
	// Route each op as runCommand does.
	switch _, err := ghosttyScript(op); {
	case slices.Contains(ghosttyProcessOps, op) || op == "terminal-processes":
	case err != nil:
		return "", err
	case f.stopped:
		f.stopped, f.started = false, true
	}
	listed := !f.stopped && !f.hidden
	if listed && f.started && f.startPolls > 0 && (op == "app-running" || op == "app-version") {
		f.startPolls--
		listed = false
	}
	version := f.version
	if !f.stopped && f.runningVersion != "" {
		version = f.runningVersion
	}
	switch op {
	case "app-running":
		return strconv.FormatBool(listed), nil
	case "app-version":
		return strconv.FormatBool(listed) + " " + version, nil
	case "app-generation":
		if !listed {
			return "", errors.New("Ghostty process is missing or ambiguous")
		}
		return f.generation, nil
	case "launch":
		return "", nil
	case "new-tab":
		fallbackHandled := false
		if f.newTabError != "" {
			stage := f.newTabError
			f.newTabError = ""
			f.windows = nil
			if !fakeGhosttyNewTabFallsBack(stage) {
				return "", fmt.Errorf("ghostty %s failed after its window closed", stage)
			}
			fallbackHandled = true
		}
		if len(f.windows) == 0 && !fallbackHandled && !fakeGhosttyNewTabHandlesMissingValue() {
			return "", errors.New("new tab in missing value")
		}
		f.seq++
		tabID := fmt.Sprintf("tab-%d", f.seq)
		term := f.nextUUID()
		if len(f.windows) == 0 {
			windowID := f.reuseNext
			if windowID == "" {
				windowID = fmt.Sprintf("tab-group-%d", f.seq)
			}
			f.reuseNext = ""
			f.windows = append(f.windows, fakeGhosttyWindow{id: windowID, tabID: tabID, terminals: []string{term}})
			return windowID + "|" + tabID + "|" + term + "|window", nil
		}
		window := &f.windows[0]
		window.extraTabs = append(window.extraTabs, fakeGhosttyTab{id: tabID, terminals: []string{term}})
		return window.id + "|" + tabID + "|" + term + "|tab", nil
	case "split":
		parent := args[1]
		for i := range f.windows {
			window := &f.windows[i]
			for _, id := range window.terminals {
				if id == strings.ToUpper(parent) || id == parent {
					term := f.nextUUID()
					window.terminals = append(window.terminals, term)
					return term, nil
				}
			}
			for tabIndex := range window.extraTabs {
				tab := &window.extraTabs[tabIndex]
				for _, id := range tab.terminals {
					if id == strings.ToUpper(parent) || id == parent {
						term := f.nextUUID()
						tab.terminals = append(tab.terminals, term)
						return term, nil
					}
				}
			}
		}
		return "", errors.New("ghostty terminal not unique")
	case "list-windows":
		if f.busyPolls > 0 {
			f.busyPolls--
			return "", errors.New("Ghostty got an error: Application isn't running")
		}
		ids := make([]string, 0, len(f.windows))
		for _, window := range f.windows {
			ids = append(ids, window.id)
		}
		return strings.Join(ids, ","), nil
	case "tab-terminals":
		for _, window := range f.windows {
			if window.id != args[1] {
				continue
			}
			if window.tabID == args[2] {
				return strings.Join(window.terminals, ","), nil
			}
			for _, tab := range window.extraTabs {
				if tab.id == args[2] {
					return strings.Join(tab.terminals, ","), nil
				}
			}
			return fakeGhosttyTabMissingAnswer(), nil
		}
		return "", nil
	case "terminal-processes":
		if args[1] != "ttys005" || f.processes == "" {
			return "", errors.New("terminal process table unavailable")
		}
		return f.processes, nil
	case "terminal-count":
		if f.unhealthy {
			return "0", nil
		}
		want := strings.ToUpper(args[1])
		count := 0
		for _, window := range f.windows {
			for _, id := range fakeGhosttyAllTerminals(window) {
				if strings.ToUpper(id) == want {
					count++
				}
			}
		}
		return strconv.Itoa(count), nil
	case "input-text", "send-key-enter", "send-control-c", "focus-terminal", "main-layout", "name-overrides":
		return "ok", nil
	case "close-terminal":
		if len(args) < 4 {
			return "", errors.New("close-terminal requires terminal, window, and generation")
		}
		if args[3] != f.generation {
			return "", errors.New("Ghostty process generation changed")
		}
		if err := f.closeTerminal(args[2], args[1]); err != nil {
			return "", err
		}
		return "ok", nil
	default:
		return "", fmt.Errorf("unknown ghostty op %q", op)
	}
}

// processStart is the kernel start token of pid: the start in the fake's
// generation while that Ghostty runs, or a later start when another process
// reuses its pid.
func (f *fakeGhostty) processStart(pid int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	ghosttyPID, start, _ := strings.Cut(f.generation, ":")
	switch {
	case strconv.Itoa(pid) != ghosttyPID:
		return ""
	case !f.stopped:
		return start
	case f.pidStartOffset != 0:
		saved, _ := strconv.ParseFloat(start, 64)
		return strconv.FormatFloat(saved+f.pidStartOffset, 'f', 9, 64)
	}
	return ""
}

func (f *fakeGhostty) nextUUID() string {
	f.seq++
	return fmt.Sprintf("019C5A10-75D8-7EEF-8DB7-%012X", f.seq)
}

func (f *fakeGhostty) windowCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.windows)
}

func (f *fakeGhostty) ops() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.log))
	copy(out, f.log)
	return out
}

func newFakeGhosttyBackend(t *testing.T) (*GhosttyBackend, *fakeGhostty) {
	t.Helper()
	fake := &fakeGhostty{version: "1.3.1", generation: "731:1700000000.125"}
	backend := NewGhosttyBackend()
	backend.hostname = func() (string, error) { return "host.test", nil }
	backend.run, backend.processStart = fake.run, fake.processStart
	backend.healthTimeout = time.Second
	backend.healthPoll = 10 * time.Millisecond
	return backend, fake
}

func ghosttyTestPlan(project, nonce string) Plan {
	return Plan{Version: PlanVersion, Agents: []AgentPlan{
		{Handle: "claude", Argv: []string{"/bin/sleep", "60"}, Cwd: project, AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh, LaunchNonce: nonce, ConversationID: "019c5a10-75d8-7eef-8db7-5ee77f70e7a6"},
		{Handle: "codex", Argv: []string{"/bin/sleep", "60"}, Cwd: project, AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh, LaunchNonce: nonce, ConversationID: "019c5a10-75d8-7eef-8db7-5ee77f70e7a7"},
	}}
}

func writeGhosttySleepAMQ(t *testing.T) string {
	t.Helper()
	fakeAMQ := filepath.Join(t.TempDir(), "amq")
	if err := os.WriteFile(fakeAMQ, []byte("#!/bin/sh\nexec /bin/sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return fakeAMQ
}

func TestGhosttyBackendLifecycleAndRecovery(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	project := t.TempDir()
	root := tmuxTestRoot(t, "claude", "codex")
	fakeAMQ := writeGhosttySleepAMQ(t)
	nonce := "019c5a10-75d8-7eef-8db7-5ee77f70e7a5"
	plan := ghosttyTestPlan(project, nonce)

	detect := backend.Detect()
	if !detect.Available || detect.Profile.Identity() != "ghostty/darwin/v1" || detect.InstanceIdentity != ghosttyInstancePrefix+ghosttyBundleID {
		t.Fatalf("Detect = %#v", detect)
	}
	if strings.Contains(detect.InstanceIdentity, "1.3") {
		t.Fatalf("instance identity leaked version: %q", detect.InstanceIdentity)
	}

	created, err := backend.Create(CreateRequest{ProjectRoot: project, Session: "collab", Plan: plan, AMQPath: fakeAMQ, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if created.Outcome != OutcomeCreated || countGhosttyAgentResources(created.Binding) != 2 {
		t.Fatalf("Create = %#v", created)
	}
	assertNoGhosttyCommandOp(t, fake)

	inspection, err := backend.Inspect(InspectRequest{Binding: created.Binding, Root: root})
	if err != nil || inspection.Status != InspectPresent {
		t.Fatalf("Inspect = %#v, %v", inspection, err)
	}
	focused, err := backend.Focus(FocusRequest{Binding: created.Binding, Root: root})
	if err != nil || focused.Outcome != OutcomeAttached {
		t.Fatalf("Focus = %#v, %v", focused, err)
	}
	focusFound := false
	for _, op := range fake.ops() {
		if len(op) == 2 && op[0] == "focus-terminal" && op[1] == fake.windows[0].terminals[0] {
			focusFound = true
		}
	}
	if !focusFound {
		t.Fatal("Focus did not select the created terminal")
	}

	journal := LaunchJournal{
		Phase: JournalCreated, ProjectIdentity: project, Session: "collab", Plan: plan, LaunchNonce: nonce,
		HostIdentity: detect.HostIdentity, InstanceIdentity: detect.InstanceIdentity,
		Backend: LauncherGhostty, Profile: detect.Profile.Identity(),
		Binding: &created.Binding, Placement: created.Binding.Placement,
	}
	journal.RootIdentity, err = canonicalIdentity(root.Base())
	if err != nil {
		t.Fatal(err)
	}
	journal.RootPhysical, _ = fsq.StableTreeIdentityInfo(root.FileInfo())
	reclaimed, err := backend.Reclaim(ReclaimRequest{Context: context.Background(), Journal: journal, Root: root})
	if err != nil || reclaimed.Status != ReclaimAdoptable || countGhosttyAgentResources(BindingRecord{Resources: ResourceIdentitySet{Resources: reclaimed.Resources}}) != 2 {
		t.Fatalf("Reclaim = %#v, %v", reclaimed, err)
	}
	createdWindow, _, err := parseGhosttyWindowResource(created.Binding)
	if err != nil {
		t.Fatal(err)
	}
	reclaimedWindow, _, err := parseGhosttyWindowResource(reclaimed.Binding)
	if err != nil || reclaimedWindow != createdWindow {
		t.Fatalf("Reclaim window = %q, %v, want %q", reclaimedWindow, err, createdWindow)
	}
	if !reflect.DeepEqual(reclaimed.Binding.Placement, created.Binding.Placement) {
		t.Fatalf("Reclaim placement = %#v, want %#v", reclaimed.Binding.Placement, created.Binding.Placement)
	}
	if !reflect.DeepEqual(reclaimed.Binding.Resources, created.Binding.Resources) {
		t.Fatalf("Reclaim resources = %#v, want %#v", reclaimed.Binding.Resources, created.Binding.Resources)
	}
	// Reclaim accepts a journal written before a reboot renumbered the volume's device (audit 2026-11-10).
	rebooted := journal
	rebooted.RootPhysical = renumberedDevice(journal.RootPhysical)
	if afterReboot, err := backend.Reclaim(ReclaimRequest{Context: context.Background(), Journal: rebooted, Root: root}); err != nil || afterReboot.Status != ReclaimAdoptable {
		t.Fatalf("Reclaim after reboot = %#v, %v", afterReboot, err)
	}

	intent := journal
	intent.Binding = nil
	unknown, err := backend.Reclaim(ReclaimRequest{Context: context.Background(), Journal: intent, Root: root})
	if err != nil || unknown.Status != ReclaimUnknown {
		t.Fatalf("pre-ID Reclaim = %#v, %v", unknown, err)
	}

	foreignBinding := created.Binding
	foreignBinding.InstanceIdentity = "ghostty-app:foreign"
	foreignInspection, err := backend.Inspect(InspectRequest{Binding: foreignBinding, Root: root})
	if err != nil || foreignInspection.Status != InspectUnknown {
		t.Fatalf("foreign Inspect = %#v, %v", foreignInspection, err)
	}

	closed, err := backend.Close(CloseRequest{Binding: created.Binding, Root: root})
	if err != nil || closed.Outcome != OutcomeClosed {
		t.Fatalf("Close = %#v, %v", closed, err)
	}
	absent, err := backend.Inspect(InspectRequest{Binding: created.Binding, Root: root})
	if err != nil || absent.Status != InspectAbsent {
		t.Fatalf("Inspect after Close = %#v, %v", absent, err)
	}
}

func TestGhosttyManagedCreateCrashHooksNeverSilentlyOrphan(t *testing.T) {
	for _, stage := range []string{
		"journal_written", "backend_created", "evidence_written", "journal_created",
		"conversations_written", "binding_written", "journal_cleared",
	} {
		t.Run(stage, func(t *testing.T) {
			backend, fake := newFakeGhosttyBackend(t)
			req := reconcileFixture(t, backend)
			req.HostIdentity = ""
			crash := errors.New("injected crash")
			fired := false
			req.CrashHook = func(got string) error {
				if got == stage && !fired {
					fired = true
					return crash
				}
				return nil
			}
			if _, err := Reconcile(req); !errors.Is(err, crash) {
				t.Fatalf("first reconcile error=%v", err)
			}
			journal, journalErr := LoadJournal(req.Root)
			if stage == "journal_written" {
				if journalErr != nil || journal.CandidateBinding != nil || fake.windowCount() != 0 {
					t.Fatalf("pre-create crash journal=%#v err=%v windows=%d", journal, journalErr, fake.windowCount())
				}
			} else if stage == "backend_created" {
				if journalErr != nil || journal.CandidateBinding == nil || countGhosttyAgentResources(*journal.CandidateBinding) != 1 {
					t.Fatalf("backend-created marker journal=%#v err=%v", journal, journalErr)
				}
			} else if journalErr != nil && stage != "journal_cleared" {
				t.Fatalf("journal after %s: %v", stage, journalErr)
			}

			req.CrashHook = nil
			result, err := Reconcile(req)
			if err != nil {
				t.Fatal(err)
			}
			if stage == "journal_written" {
				// Review finding: a lost pre-create answer must name the launch-journal cleanup command.
				if result.AggregateCode != 6 || result.Outcome != OutcomeActionRequired || result.Reason != "ghostty_orphan_unclassified" {
					t.Fatalf("unclassified orphan result=%#v", result)
				}
				if !strings.Contains(result.Remedy, "amq cleanup --launch-journal") {
					t.Fatalf("unclassified orphan remedy = %q, want launch-journal cleanup", result.Remedy)
				}
				return
			}
			if stage == "journal_cleared" {
				if result.AggregateCode != 6 || result.Reason != "binding_present_without_resumable_conversation" {
					t.Fatalf("journal-cleared recovery result=%#v", result)
				}
				return
			}
			if result.AggregateCode != 0 {
				t.Fatalf("recovery result=%#v", result)
			}
		})
	}
}

func TestGhosttyCreateSendsExactLineAfterHealthGate(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	project := t.TempDir()
	root := tmuxTestRoot(t, "claude", "codex")
	fakeAMQ := writeGhosttySleepAMQ(t)
	plan := ghosttyTestPlan(project, "019c5a10-75d8-7eef-8db7-5ee77f70e8a5")
	created, err := backend.Create(CreateRequest{ProjectRoot: project, Session: "collab", Plan: plan, AMQPath: fakeAMQ, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	calls := fake.ops()
	if indexOfGhosttyOp(calls, "input-text") < indexOfGhosttyOp(calls, "terminal-count") {
		t.Fatalf("sent text before health: %v", calls)
	}
	wantAMQ, err := filepath.EvalSymlinks(fakeAMQ)
	if err != nil {
		t.Fatal(err)
	}
	want := agentCommand(CreateRequest{ProjectRoot: project, Session: "collab", Plan: plan, AMQPath: wantAMQ, Root: root}, plan.Agents[0])
	found := false
	for _, argv := range calls {
		if len(argv) >= 3 && argv[0] == "input-text" && argv[2] == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("exact command line not sent: want %q in %v", want, calls)
	}
	_ = created
}

// agent-message-queue-z99p: close must account for every bound terminal,
// including a terminal still present outside its original window.
func TestGhosttyCloseRefusesUncertainLayout(t *testing.T) {
	for _, scenario := range []string{"changed inventory", "moved terminals", "restarted app"} {
		t.Run(scenario, func(t *testing.T) {
			backend, fake := newFakeGhosttyBackend(t)
			project := t.TempDir()
			req := CreateRequest{ProjectRoot: project, Session: "collab", Plan: ghosttyTestPlan(project, testLaunchNonce), AMQPath: writeGhosttySleepAMQ(t), Root: tmuxTestRoot(t, "claude", "codex")}
			created, err := backend.Create(req)
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "changed inventory":
				fake.windows[0].terminals = append(fake.windows[0].terminals, fake.nextUUID())
			case "moved terminals":
				fake.windows[0].id = "other-window"
			case "restarted app":
				fake.generation = "732:1700000012.25"
			}
			before := len(fake.ops())
			closed, err := backend.Close(CloseRequest{Binding: created.Binding, Root: req.Root})
			if err != nil || closed.Outcome != OutcomeActionRequired || closed.Reason == "" || indexOfGhosttyOp(fake.ops()[before:], "close-terminal") >= 0 {
				t.Fatalf("Close = %#v, %v; calls %v", closed, err, fake.ops()[before:])
			}
		})
	}
}

// agent-message-queue-z99p: a failure after the first close used to discard its effect.
func TestGhosttyCloseReportsInterruptedBatch(t *testing.T) {
	b, fake := newFakeGhosttyBackend(t)
	project := t.TempDir()
	req := CreateRequest{ProjectRoot: project, Session: "collab", Plan: ghosttyTestPlan(project, testLaunchNonce), AMQPath: writeGhosttySleepAMQ(t), Root: tmuxTestRoot(t, "claude", "codex")}
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	ids := ghosttyBoundTerminals(created.Binding)
	b.run = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "close-terminal" && args[1] == ids[1] {
			return "", errors.New("close acknowledgement lost")
		}
		return fake.run(ctx, args...)
	}
	closed, err := b.Close(CloseRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || closed.Outcome != OutcomeActionRequired || !reflect.DeepEqual(closed.Closed, ids[:1]) || !reflect.DeepEqual(closed.Uncertain, ids[1:]) {
		t.Fatalf("Close = %#v, %v", closed, err)
	}
}

func TestGhosttyListWindowsErrorIsUnknownNotAbsent(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	project := t.TempDir()
	root := tmuxTestRoot(t, "claude")
	plan := ghosttyTestPlan(project, "019c5a10-75d8-7eef-8db7-5ee77f70efa5")
	plan.Agents = plan.Agents[:1]
	created, err := backend.Create(CreateRequest{ProjectRoot: project, Session: "collab", Plan: plan, AMQPath: writeGhosttySleepAMQ(t), Root: root})
	if err != nil {
		t.Fatal(err)
	}
	before := len(fake.ops())
	fake.fail = "list-windows"
	inspection, err := backend.Inspect(InspectRequest{Binding: created.Binding, Root: root})
	if err != nil || inspection.Status != InspectUnknown || !inspection.ActionRequired {
		t.Fatalf("Inspect = %#v, %v, want unknown action-required", inspection, err)
	}
	closed, err := backend.Close(CloseRequest{Binding: created.Binding, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if closed.Outcome != OutcomeActionRequired {
		t.Fatalf("Close = %#v, want action-required", closed)
	}
	if indexOfGhosttyOp(fake.ops()[before:], "close-window") >= 0 || indexOfGhosttyOp(fake.ops()[before:], "close-terminal") >= 0 {
		t.Fatalf("list-windows failure closed a window or terminal: %v", fake.ops()[before:])
	}
	fake.fail = ""
	present, err := backend.Inspect(InspectRequest{Binding: created.Binding, Root: root})
	if err != nil || present.Status != InspectPresent {
		t.Fatalf("window after list failure = %#v, %v", present, err)
	}
}

func TestReconcileAutoSelectsGhosttyWhenInsideGhostty(t *testing.T) {
	tmux := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	ghostty := &reconcileBackend{name: LauncherGhostty, inspect: InspectAbsent}
	req := reconcileFixture(t, tmux)
	req.Launcher = LauncherAuto
	req.Preferences = []string{LauncherTMux, LauncherGhostty}
	req.Backends[LauncherGhostty] = ghostty
	t.Setenv("TERM_PROGRAM", "ghostty")
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Backend != LauncherGhostty || ghostty.creates != 1 || tmux.creates != 0 {
		t.Fatalf("result=%#v ghostty creates=%d tmux creates=%d", result, ghostty.creates, tmux.creates)
	}
}

func TestGhosttyPlacementRowsPassesDown(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	project := t.TempDir()
	root := tmuxTestRoot(t, "claude", "codex")
	plan := ghosttyTestPlan(project, "019c5a10-75d8-7eef-8db7-5ee77f70eea6")
	created, err := backend.Create(CreateRequest{
		ProjectRoot: project, Session: "collab", Plan: plan, AMQPath: writeGhosttySleepAMQ(t), Root: root,
		Placement: &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutRows},
	})
	if err != nil {
		t.Fatal(err)
	}
	foundDown := false
	for _, argv := range fake.ops() {
		if len(argv) > 0 && argv[0] == "split" {
			if len(argv) < 4 || argv[3] != "down" {
				t.Fatalf("rows split argv = %v, want direction down", argv)
			}
			foundDown = true
		}
	}
	if !foundDown {
		t.Fatalf("rows placement issued no split: %v", fake.ops())
	}
	if created.Binding.Placement.Effective.Layout != PlacementLayoutRows {
		t.Fatalf("binding placement = %#v", created.Binding.Placement)
	}
	if _, err := backend.Create(CreateRequest{
		ProjectRoot: project, Session: "collab", Plan: plan, AMQPath: writeGhosttySleepAMQ(t), Root: root,
		Placement: &Placement{Target: PlacementTargetCurrentWindow, Layout: PlacementLayoutColumns, LauncherPane: "%1"},
	}); err == nil || !strings.Contains(err.Error(), PlacementUnsupportedReason) {
		t.Fatalf("unsupported ghostty tuple error = %v", err)
	}
}

func countGhosttyAgentResources(binding BindingRecord) int {
	count := 0
	for _, resource := range binding.Resources.Resources {
		if resource.Agent != "" {
			count++
		}
	}
	return count
}

func assertNoGhosttyCommandOp(t *testing.T, fake *fakeGhostty) {
	t.Helper()
	for _, argv := range fake.ops() {
		for _, arg := range argv {
			if arg == "command" || strings.Contains(arg, "configuration.command") {
				t.Fatalf("ghostty invoked with command: %v", argv)
			}
		}
	}
}

func indexOfGhosttyOp(calls [][]string, op string) int {
	for i, argv := range calls {
		if len(argv) > 0 && argv[0] == op {
			return i
		}
	}
	return -1
}

func TestGhosttyCrashAfterWindowIsUncertain(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	fake.fail = "split"
	project := t.TempDir()
	root := tmuxTestRoot(t, "claude", "codex")
	_, err := backend.Create(CreateRequest{ProjectRoot: project, Session: "collab", Plan: ghosttyTestPlan(project, "019c5a10-75d8-7eef-8db7-5ee77f70eca5"), AMQPath: writeGhosttySleepAMQ(t), Root: root})
	var definite *DefinitePreCreateError
	if err == nil || errors.As(err, &definite) {
		t.Fatalf("Create error = %v, want uncertain post-create failure", err)
	}
	if fake.windowCount() != 0 {
		t.Fatalf("split failure left orphan windows: %d", fake.windowCount())
	}
}

func TestGhosttyPlacementStaggersBetweenSplits(t *testing.T) {
	backend, _ := newFakeGhosttyBackend(t)
	var sleeps []time.Duration
	backend.sleep = func(ctx context.Context, delay time.Duration) error {
		sleeps = append(sleeps, delay)
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	project := t.TempDir()
	root := tmuxTestRoot(t, "claude", "codex")
	plan := ghosttyTestPlan(project, "019c5a10-75d8-7eef-8db7-5ee77f70eea7")
	started := time.Now()
	if _, err := backend.Create(CreateRequest{
		ProjectRoot: project, Session: "collab", Plan: plan, AMQPath: writeGhosttySleepAMQ(t), Root: root,
		Placement: &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutColumns, StaggerMS: 250},
	}); err != nil {
		t.Fatal(err)
	}
	if len(sleeps) != 1 || sleeps[0] != 250*time.Millisecond {
		t.Fatalf("ghostty stagger sleeps = %v", sleeps)
	}
	if elapsed := time.Since(started); elapsed < 250*time.Millisecond {
		t.Fatalf("ghostty stagger elapsed %s, want at least 250ms", elapsed)
	}
}

func TestGhosttyMainUsesDeclarationSplitTree(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Ghostty main layout dispatch is macOS-only")
	}
	backend, fake := newFakeGhosttyBackend(t)
	plan := ghosttyTestPlan(t.TempDir(), "019c5a10-75d8-7eef-8db7-5ee77f703000")
	for i := 2; i < 6; i++ {
		plan.Agents = append(plan.Agents, AgentPlan{
			Handle: fmt.Sprintf("seat%d", i), Argv: []string{"/bin/sleep", "60"}, Cwd: plan.Agents[0].Cwd,
			AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh, LaunchNonce: plan.Agents[0].LaunchNonce,
			ConversationID: fmt.Sprintf("019c5a10-75d8-7eef-8db7-5ee77f703%03d", i),
		})
	}
	created, err := backend.Create(CreateRequest{
		ProjectRoot: plan.Agents[0].Cwd, Session: "collab", Root: tmuxTestRoot(t, "claude", "codex", "seat2", "seat3", "seat4", "seat5"), Plan: plan,
		AMQPath:   writeGhosttySleepAMQ(t),
		Placement: &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutMain},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, call := range fake.ops() {
		if call[0] == "split" {
			got = append(got, call[1]+" "+call[3])
		}
	}
	want := []string{
		fake.windows[0].terminals[0] + " down",
		fake.windows[0].terminals[1] + " right",
		fake.windows[0].terminals[2] + " right",
		fake.windows[0].terminals[3] + " right",
		fake.windows[0].terminals[4] + " right",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("split tree = %#v, want %#v", got, want)
	}
	for i, agent := range plan.Agents {
		if created.Binding.Resources.Resources[i+2].Agent != agent.Handle || !strings.HasSuffix(created.Binding.Resources.Resources[i+2].OpaqueID, fake.windows[0].terminals[i]) {
			t.Fatalf("declaration order lost at %d: %#v", i, created.Binding.Resources.Resources)
		}
	}
	if reason := created.Binding.Placement.ReasonCode; reason != "" {
		t.Fatalf("native main fell back: %q", reason)
	}
}
