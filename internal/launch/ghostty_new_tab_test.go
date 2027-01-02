//go:build !windows

package launch

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func ghosttyNewTabRequest(t *testing.T, session, nonce string) CreateRequest {
	t.Helper()
	project := t.TempDir()
	return CreateRequest{
		ProjectRoot: project, Session: session, Plan: ghosttyTestPlan(project, nonce),
		AMQPath: writeGhosttySleepAMQ(t), Root: tmuxTestRoot(t, "claude", "codex"),
	}
}

func createGhosttyNewTabBinding(t *testing.T, backend *GhosttyBackend, session, nonce string) CreateResult {
	t.Helper()
	created, err := backend.Create(ghosttyNewTabRequest(t, session, nonce))
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func addGhosttySiblingTeamTab(fake *fakeGhostty) fakeGhosttyTab {
	sibling := fakeGhosttyTab{id: "sibling-team-tab", terminals: []string{fake.nextUUID()}}
	fake.windows[0].extraTabs = append(fake.windows[0].extraTabs, fakeGhosttyTab{id: sibling.id, terminals: slices.Clone(sibling.terminals)})
	return sibling
}

func requireGhosttySiblingTeamTab(t *testing.T, fake *fakeGhostty, want fakeGhosttyTab) {
	t.Helper()
	for _, window := range fake.windows {
		for _, tab := range window.extraTabs {
			if tab.id == want.id && slices.Equal(tab.terminals, want.terminals) {
				return
			}
		}
	}
	t.Fatalf("sibling team tab changed: windows = %#v, want %#v", fake.windows, want)
}

func removeGhosttyTestTabResource(binding *BindingRecord) {
	binding.Resources.Resources = slices.DeleteFunc(binding.Resources.Resources, func(resource ResourceIdentity) bool {
		_, ok := strings.CutPrefix(resource.OpaqueID, ghosttyTabPrefix)
		return ok && resource.Agent == ""
	})
}

func TestGhosttySurfaceChoiceUsesExistingPlacementSchema(t *testing.T) {
	backend, _ := newFakeGhosttyBackend(t)
	first := createGhosttyNewTabBinding(t, backend, "team-one", "019c5a10-75d8-7eef-8db7-5ee77f70f020")
	second := createGhosttyNewTabBinding(t, backend, "team-two", "019c5a10-75d8-7eef-8db7-5ee77f70f021")
	data, err := json.Marshal(first.Binding)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"new_window":`) {
		t.Fatalf("binding adds a strict-schema field: %s", data)
	}
	if first.Binding.Placement.Effective.Target != PlacementTargetNewWindow || second.Binding.Placement.Effective.Target != PlacementTargetCurrentWindow {
		t.Fatalf("effective surfaces = %q/%q, want new_window/current_window", first.Binding.Placement.Effective.Target, second.Binding.Placement.Effective.Target)
	}
}

func TestGhosttyCreateUsesFrontWindowTabAndTeamTitle(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	first := createGhosttyNewTabBinding(t, backend, "team-one", "019c5a10-75d8-7eef-8db7-5ee77f70f001")
	second := createGhosttyNewTabBinding(t, backend, "team-two", "019c5a10-75d8-7eef-8db7-5ee77f70f002")
	if len(fake.windows) != 1 || len(fake.windows[0].extraTabs) != 1 {
		t.Fatalf("windows = %#v, want one window with two tabs", fake.windows)
	}
	windowID, _, err := parseGhosttyWindowResource(second.Binding)
	if err != nil {
		t.Fatal(err)
	}
	firstWindowID, _, _ := parseGhosttyWindowResource(first.Binding)
	tabID := ghosttyJournalTab(LaunchJournal{Binding: &second.Binding})
	if windowID != firstWindowID || tabID != fake.windows[0].extraTabs[0].id {
		t.Fatalf("binding window/tab = %q/%q, want %q/%q", windowID, tabID, firstWindowID, fake.windows[0].extraTabs[0].id)
	}
	calls := fake.ops()
	if indexOfGhosttyOp(calls, "new-window") >= 0 || indexOfGhosttyOp(calls, "new-tab") < 0 {
		t.Fatalf("create ops = %v, want one atomic create operation per team", calls)
	}
	if !first.NewWindow || second.NewWindow {
		t.Fatalf("recorded surfaces = first new window %v, second new window %v", first.NewWindow, second.NewWindow)
	}
	wantTitle := []string{"name-overrides", windowID, tabID, "team-two"}
	if !slices.ContainsFunc(calls, func(call []string) bool { return slices.Equal(call, wantTitle) }) {
		t.Fatalf("title op %v absent from %v", wantTitle, calls)
	}
}

func TestGhosttyCreateFallsBackToWindowWhenFrontWindowCloses(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	fake.windows = []fakeGhosttyWindow{{id: "front-window", tabID: "front-tab", terminals: []string{fake.nextUUID()}}}
	run := backend.run
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "new-tab" {
			fake.windows = nil
		}
		return run(ctx, args...)
	}
	created := createGhosttyNewTabBinding(t, backend, "team", "019c5a10-75d8-7eef-8db7-5ee77f70f014")
	if len(fake.windows) != 1 || fake.windows[0].id == "front-window" {
		t.Fatalf("create did not fall back to a new window: %#v", fake.windows)
	}
	if indexOfGhosttyOp(fake.ops(), "new-window") >= 0 {
		t.Fatalf("window fallback used a second create operation: %v", fake.ops())
	}
	if !created.NewWindow {
		t.Fatalf("create did not record the new window: %#v", created)
	}
}

// Review finding: Ghostty returns missing value for front window with no windows, and launch must create a window.
func TestGhosttyCreateWithNoWindowsReturnsCreatedWindow(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	fake.windows = nil
	created := createGhosttyNewTabBinding(t, backend, "team", "019c5a10-75d8-7eef-8db7-5ee77f70f026")
	if !created.NewWindow || created.Outcome != OutcomeCreated || len(fake.windows) != 1 {
		t.Fatalf("zero-window create = %#v, windows %#v", created, fake.windows)
	}
}

// Review finding: a front window that closes before lookup must fall back to a new window.
func TestGhosttyCreateRecoversWhenFrontWindowDisappearsBeforeLookup(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	fake.windows = []fakeGhosttyWindow{{id: "front-window", tabID: "front-tab", terminals: []string{fake.nextUUID()}}}
	fake.newTabError = "front"
	created := createGhosttyNewTabBinding(t, backend, "team", "019c5a10-75d8-7eef-8db7-5ee77f70f024")
	if !created.NewWindow || len(fake.windows) != 1 || fake.windows[0].id == "front-window" {
		t.Fatalf("front-window fallback = %#v, windows %#v", created, fake.windows)
	}
}

// Review finding: an error after tab creation starts must stay unknown instead of opening a duplicate team.
func TestGhosttyCreateStaysUnknownWhenWindowDisappearsDuringTabCreate(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	fake.windows = []fakeGhosttyWindow{{id: "front-window", tabID: "front-tab", terminals: []string{fake.nextUUID()}}}
	fake.newTabError = "create"
	_, err := backend.Create(ghosttyNewTabRequest(t, "team", "019c5a10-75d8-7eef-8db7-5ee77f70f025"))
	if err == nil || !strings.Contains(err.Error(), "ghostty tab creation is unacknowledged; unknown, never guessed") {
		t.Fatalf("Create error = %v, want unacknowledged unknown", err)
	}
	if len(fake.windows) != 0 {
		t.Fatalf("uncertain tab create opened a fallback window: %#v", fake.windows)
	}
}

func TestGhosttyCreateParseFailureKeepsWindowAttempt(t *testing.T) {
	backend, _ := newFakeGhosttyBackend(t)
	run := backend.run
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "new-tab" {
			return "invalid", nil
		}
		return run(ctx, args...)
	}
	_, err := backend.Create(ghosttyNewTabRequest(t, "team", "019c5a10-75d8-7eef-8db7-5ee77f70f015"))
	if err == nil || !strings.Contains(err.Error(), "no new ghostty window appeared") {
		t.Fatalf("Create error = %v, want the original window attempt", err)
	}
}

func TestGhosttyCreateBindsActualFrontWindow(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	fake.windows = []fakeGhosttyWindow{
		{id: "window-a", tabID: "tab-a", terminals: []string{fake.nextUUID()}},
		{id: "window-b", tabID: "tab-b", terminals: []string{fake.nextUUID()}},
	}
	run := backend.run
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "new-tab" {
			fake.windows[0], fake.windows[1] = fake.windows[1], fake.windows[0]
		}
		return run(ctx, args...)
	}
	created := createGhosttyNewTabBinding(t, backend, "team", "019c5a10-75d8-7eef-8db7-5ee77f70f003")
	windowID, _, err := parseGhosttyWindowResource(created.Binding)
	if err != nil {
		t.Fatal(err)
	}
	if windowID != "window-b" || len(fake.windows[0].extraTabs) != 1 {
		t.Fatalf("bound window = %q, windows = %#v, returned front-window IDs must win", windowID, fake.windows)
	}
}

func TestGhosttyCloseLastTab(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	created := createGhosttyNewTabBinding(t, backend, "team", "019c5a10-75d8-7eef-8db7-5ee77f70f004")
	inspection, err := backend.Inspect(InspectRequest{Binding: created.Binding, Root: tmuxTestRoot(t, "claude", "codex")})
	if err != nil || inspection.Status != InspectPresent {
		t.Fatalf("Inspect = %#v, %v", inspection, err)
	}
	before := len(fake.ops())
	closed, err := backend.Close(CloseRequest{Binding: created.Binding, Root: tmuxTestRoot(t, "claude", "codex")})
	if err != nil || closed.Outcome != OutcomeClosed || fake.windowCount() != 0 {
		t.Fatalf("Close = %#v, %v, windows = %#v", closed, err, fake.windows)
	}
	calls := fake.ops()[before:]
	if indexOfGhosttyOp(calls, "close-window") >= 0 || indexOfGhosttyOp(calls, "close-tab") >= 0 {
		t.Fatalf("last terminal close also closed its container: %v", calls)
	}
}

// Review finding: a generation change at the first terminal close must refuse without closing a terminal.
func TestGhosttyCloseRefusesGenerationChangeBeforeTerminalClose(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	created := createGhosttyNewTabBinding(t, backend, "team", "019c5a10-75d8-7eef-8db7-5ee77f70f023")
	run := backend.run
	changed := false
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "close-terminal" && !changed {
			fake.generation = "732:1700000099.25"
			changed = true
		}
		return run(ctx, args...)
	}
	closed, err := backend.Close(CloseRequest{Binding: created.Binding, Root: tmuxTestRoot(t, "claude", "codex")})
	if err != nil || closed.Outcome != OutcomeActionRequired || !changed {
		t.Fatalf("Close = %#v, %v, generation observed %v", closed, err, changed)
	}
	if len(fake.windows) != 1 || !sameStringSet(fakeGhosttyAllTerminals(fake.windows[0]), ghosttyBoundTerminals(created.Binding)) {
		t.Fatalf("generation refusal closed a terminal: %#v", fake.windows)
	}
}

func TestGhosttyCloseTabPreservesSiblingTeam(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	first := createGhosttyNewTabBinding(t, backend, "team-one", "019c5a10-75d8-7eef-8db7-5ee77f70f005")
	second := createGhosttyNewTabBinding(t, backend, "team-two", "019c5a10-75d8-7eef-8db7-5ee77f70f006")
	if len(fake.windows) != 1 || len(fake.windows[0].extraTabs) != 1 {
		t.Fatalf("teams do not share a window: %#v", fake.windows)
	}
	inspection, err := backend.Inspect(InspectRequest{Binding: second.Binding, Root: tmuxTestRoot(t, "claude", "codex")})
	if err != nil || inspection.Status != InspectPresent {
		t.Fatalf("Inspect = %#v, %v", inspection, err)
	}
	before := len(fake.ops())
	closed, err := backend.Close(CloseRequest{Binding: second.Binding, Root: tmuxTestRoot(t, "claude", "codex")})
	if err != nil || closed.Outcome != OutcomeClosed {
		t.Fatalf("Close = %#v, %v", closed, err)
	}
	firstWindowID, _, _ := parseGhosttyWindowResource(first.Binding)
	if len(fake.windows) != 1 || fake.windows[0].id != firstWindowID || len(fake.windows[0].extraTabs) != 0 ||
		!sameStringSet(fake.windows[0].terminals, ghosttyBoundTerminals(first.Binding)) {
		t.Fatalf("sibling team changed: %#v", fake.windows)
	}
	calls := fake.ops()[before:]
	if indexOfGhosttyOp(calls, "close-window") >= 0 || indexOfGhosttyOp(calls, "close-tab") >= 0 {
		t.Fatalf("tab terminal close used a container-wide op: %v", calls)
	}
}

func TestGhosttyCreateFailureClosesOnlyOwnedTerminals(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	first := createGhosttyNewTabBinding(t, backend, "team-one", "019c5a10-75d8-7eef-8db7-5ee77f70f007")
	before := len(fake.ops())
	fake.fail = "split"
	_, err := backend.Create(ghosttyNewTabRequest(t, "team-two", "019c5a10-75d8-7eef-8db7-5ee77f70f008"))
	if err == nil {
		t.Fatal("Create succeeded despite split failure")
	}
	firstWindowID, _, _ := parseGhosttyWindowResource(first.Binding)
	if len(fake.windows) != 1 || fake.windows[0].id != firstWindowID || len(fake.windows[0].extraTabs) != 0 ||
		!sameStringSet(fake.windows[0].terminals, ghosttyBoundTerminals(first.Binding)) {
		t.Fatalf("cleanup changed sibling team: %#v", fake.windows)
	}
	calls := fake.ops()[before:]
	if indexOfGhosttyOp(calls, "close-terminal") < 0 || indexOfGhosttyOp(calls, "close-tab") >= 0 || indexOfGhosttyOp(calls, "close-window") >= 0 {
		t.Fatalf("cleanup ops = %v, want only owned terminal closes", calls)
	}
}

func TestGhosttyCreateFailurePreservesOwnerSplitInNewTab(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	createGhosttyNewTabBinding(t, backend, "team-one", "019c5a10-75d8-7eef-8db7-5ee77f70f016")
	ownerTerminal := fake.nextUUID()
	run := backend.run
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		out, err := run(ctx, args...)
		if len(args) > 0 && args[0] == "new-tab" && err == nil {
			tabs := fake.windows[0].extraTabs
			tabs[len(tabs)-1].terminals = append(tabs[len(tabs)-1].terminals, ownerTerminal)
		}
		return out, err
	}
	fake.fail = "split"
	_, err := backend.Create(ghosttyNewTabRequest(t, "team-two", "019c5a10-75d8-7eef-8db7-5ee77f70f017"))
	if err == nil {
		t.Fatal("Create succeeded despite split failure")
	}
	for _, window := range fake.windows {
		for _, tab := range window.extraTabs {
			if slices.Contains(tab.terminals, ownerTerminal) {
				return
			}
		}
	}
	t.Fatalf("failed-create cleanup closed the owner's split: %#v", fake.windows)
}

func TestGhosttyNewWindowFailurePreservesSiblingTab(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	run := backend.run
	var sibling fakeGhosttyTab
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		out, err := run(ctx, args...)
		if len(args) > 0 && args[0] == "new-tab" && err == nil {
			sibling = addGhosttySiblingTeamTab(fake)
		}
		return out, err
	}
	fake.fail = "split"
	before := len(fake.ops())
	_, err := backend.Create(ghosttyNewTabRequest(t, "team", "019c5a10-75d8-7eef-8db7-5ee77f70f00d"))
	if err == nil {
		t.Fatal("Create succeeded despite split failure")
	}
	requireGhosttySiblingTeamTab(t, fake, sibling)
	calls := fake.ops()[before:]
	if indexOfGhosttyOp(calls, "close-terminal") < 0 || indexOfGhosttyOp(calls, "close-tab") >= 0 || indexOfGhosttyOp(calls, "close-window") >= 0 {
		t.Fatalf("cleanup ops = %v, want only owned terminal closes", calls)
	}
}

func TestGhosttyLostTabCreateAcknowledgementClosesNothing(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	createGhosttyNewTabBinding(t, backend, "team-one", "019c5a10-75d8-7eef-8db7-5ee77f70f009")
	run := backend.run
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		out, err := run(ctx, args...)
		if len(args) > 0 && args[0] == "new-tab" && err == nil {
			return "", errors.New("create acknowledgement lost")
		}
		return out, err
	}
	before := len(fake.ops())
	_, err := backend.Create(ghosttyNewTabRequest(t, "team-two", "019c5a10-75d8-7eef-8db7-5ee77f70f00a"))
	if err == nil {
		t.Fatal("Create succeeded despite lost acknowledgement")
	}
	if len(fake.windows) != 1 || len(fake.windows[0].extraTabs) != 1 {
		t.Fatalf("unknown tab was not preserved: %#v", fake.windows)
	}
	calls := fake.ops()[before:]
	if indexOfGhosttyOp(calls, "close-tab") >= 0 || indexOfGhosttyOp(calls, "close-window") >= 0 || indexOfGhosttyOp(calls, "close-terminal") >= 0 {
		t.Fatalf("unknown create closed a resource: %v", calls)
	}
}

func TestGhosttyReclaimTabIgnoresSiblingTeam(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	createGhosttyNewTabBinding(t, backend, "team-one", "019c5a10-75d8-7eef-8db7-5ee77f70f00b")
	req := ghosttyNewTabRequest(t, "team-two", "019c5a10-75d8-7eef-8db7-5ee77f70f00c")
	second, err := backend.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.windows) != 1 || len(fake.windows[0].extraTabs) != 1 {
		t.Fatalf("teams do not share a window: %#v", fake.windows)
	}
	detect := backend.Detect()
	journal := LaunchJournal{
		Phase: JournalCreated, ProjectIdentity: req.ProjectRoot, Session: req.Session, Plan: req.Plan,
		LaunchNonce: req.Plan.Agents[0].LaunchNonce, Backend: LauncherGhostty,
		HostIdentity: detect.HostIdentity, InstanceIdentity: detect.InstanceIdentity, Profile: detect.Profile.Identity(),
		Binding: &second.Binding, Placement: second.Binding.Placement,
	}
	journal.RootIdentity, err = canonicalIdentity(req.Root.Base())
	if err != nil {
		t.Fatal(err)
	}
	reclaimed, err := backend.Reclaim(ReclaimRequest{Context: context.Background(), Journal: journal, Root: req.Root})
	if err != nil || reclaimed.Status != ReclaimAdoptable || !slices.Equal(reclaimed.Resources, second.Binding.Resources.Resources) {
		t.Fatalf("Reclaim = %#v, %v", reclaimed, err)
	}
}

func closeGhosttyTestTeamTab(t *testing.T, fake *fakeGhostty, binding BindingRecord) {
	t.Helper()
	windowID, _, err := parseGhosttyWindowResource(binding)
	if err != nil {
		t.Fatal(err)
	}
	tabID, err := ghosttyTabResource(binding)
	if err != nil || tabID == "" {
		t.Fatalf("tab identity = %q, err = %v", tabID, err)
	}
	fake.closeTab(windowID, tabID)
}

func TestGhosttyScriptTextCoversRealTabAnswers(t *testing.T) {
	t.Run("missing tab", func(t *testing.T) {
		script, err := ghosttyScript("tab-terminals")
		if err != nil || !strings.Contains(script, `return "tab-missing"`) {
			t.Fatalf("tab-terminals script does not return the missing-tab sentinel: %q, %v", script, err)
		}
	})
	// Review finding: a thrown front-window lookup must not read an unset win variable.
	t.Run("front window variable initialized", func(t *testing.T) {
		script, err := ghosttyScript("new-tab")
		if err != nil {
			t.Fatal(err)
		}
		initAt := strings.Index(script, "set win to missing value")
		tryAt := strings.Index(script, "\n\t\ttry")
		readAt := strings.Index(script, "set win to front window")
		if initAt < 0 || tryAt < 0 || readAt < 0 || initAt > tryAt || initAt > readAt {
			t.Fatalf("new-tab must initialize win before try and its first read: %q", script)
		}
	})
	t.Run("atomic create", func(t *testing.T) {
		script, err := ghosttyScript("new-tab")
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{`if (count of windows) is 0 then`, `set surface to "window"`, `set surface to "tab"`, `& "|" & surface`} {
			if !strings.Contains(script, want) {
				t.Fatalf("new-tab script lacks %q: %q", want, script)
			}
		}
	})
}

func TestGhosttyClosedSharedTabIsAbsent(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	createGhosttyNewTabBinding(t, backend, "team-one", "019c5a10-75d8-7eef-8db7-5ee77f70f010")
	req := ghosttyNewTabRequest(t, "team-two", "019c5a10-75d8-7eef-8db7-5ee77f70f011")
	second, err := backend.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	closeGhosttyTestTeamTab(t, fake, second.Binding)
	if len(fake.windows) != 1 {
		t.Fatalf("closing the shared tab closed the window: %#v", fake.windows)
	}
	inspection, err := backend.Inspect(InspectRequest{Binding: second.Binding, Root: req.Root})
	if err != nil || inspection.Status != InspectAbsent {
		t.Fatalf("Inspect = %#v, %v, want absent", inspection, err)
	}
	rootIdentity, err := canonicalIdentity(req.Root.Base())
	if err != nil {
		t.Fatal(err)
	}
	reclaimed, err := backend.Reclaim(ReclaimRequest{Context: context.Background(), Root: req.Root, Journal: LaunchJournal{
		RootIdentity: rootIdentity, LaunchNonce: second.Binding.LaunchNonce, Plan: req.Plan, Binding: &second.Binding,
	}})
	if err != nil || reclaimed.Status != ReclaimAbsent {
		t.Fatalf("Reclaim = %#v, %v, want absent", reclaimed, err)
	}
}

func TestGhosttyClosedSharedTabRelaunches(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	first := createGhosttyNewTabBinding(t, backend, "team-one", "019c5a10-75d8-7eef-8db7-5ee77f70f012")
	req := ghosttyNewTabRequest(t, "team-two", "019c5a10-75d8-7eef-8db7-5ee77f70f013")
	second, err := backend.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	closeGhosttyTestTeamTab(t, fake, second.Binding)
	recreated, err := backend.Create(req)
	if err != nil || recreated.Outcome != OutcomeCreated {
		t.Fatalf("relaunch = %#v, %v, want created", recreated, err)
	}
	firstWindowID, _, err := parseGhosttyWindowResource(first.Binding)
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.windows) != 1 || fake.windows[0].id != firstWindowID ||
		!sameStringSet(fake.windows[0].terminals, ghosttyBoundTerminals(first.Binding)) || len(fake.windows[0].extraTabs) != 1 {
		t.Fatalf("relaunch changed team one or did not recreate team two: %#v", fake.windows)
	}
}

func TestGhosttyClosedSharedTabHasNoEmptyRefusal(t *testing.T) {
	_, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
	sibling := addGhosttySiblingTeamTab(fake)
	writeGhosttyMissingSeatBinding(t, request, binding)
	closeGhosttyTestTeamTab(t, fake, binding)
	got, err := Reconcile(request)
	if got.AggregateCode == 6 && got.Remedy == "" {
		t.Fatalf("refusal has an empty remedy: %#v", got)
	}
	if err != nil || got.AggregateCode != 0 || got.Outcome != OutcomeCreated {
		t.Fatalf("relaunch = %#v, %v, want created", got, err)
	}
	requireGhosttySiblingTeamTab(t, fake, sibling)
}

func dragGhosttyTestMainTabToNewWindow(t *testing.T, fake *fakeGhostty, binding BindingRecord) {
	t.Helper()
	tabID, err := ghosttyTabResource(binding)
	if err != nil {
		t.Fatal(err)
	}
	window := &fake.windows[0]
	if window.tabID != tabID {
		t.Fatalf("main tab = %q, want %q", window.tabID, tabID)
	}
	dragged := fakeGhosttyWindow{id: "dragged-window", tabID: window.tabID, terminals: slices.Clone(window.terminals)}
	window.tabID, window.terminals = "", nil
	fake.windows = append(fake.windows, dragged)
}

func restoreGhosttyDraggedTab(t *testing.T, fake *fakeGhostty, binding BindingRecord) {
	t.Helper()
	windowID, _, err := parseGhosttyWindowResource(binding)
	if err != nil {
		t.Fatal(err)
	}
	tabID, err := ghosttyTabResource(binding)
	if err != nil {
		t.Fatal(err)
	}
	var moved fakeGhosttyTab
	found := false
	keptWindows := fake.windows[:0]
	for _, window := range fake.windows {
		if window.tabID == tabID {
			moved = fakeGhosttyTab{id: tabID, terminals: slices.Clone(window.terminals)}
			window.tabID, window.terminals = "", nil
			found = true
		}
		keptTabs := window.extraTabs[:0]
		for _, tab := range window.extraTabs {
			if tab.id == tabID {
				moved = fakeGhosttyTab{id: tab.id, terminals: slices.Clone(tab.terminals)}
				found = true
				continue
			}
			keptTabs = append(keptTabs, tab)
		}
		window.extraTabs = keptTabs
		if window.tabID != "" || len(window.extraTabs) > 0 {
			keptWindows = append(keptWindows, window)
		}
	}
	if !found {
		t.Fatalf("dragged tab %q not found", tabID)
	}
	fake.windows = keptWindows
	for i := range fake.windows {
		if fake.windows[i].id != windowID {
			continue
		}
		if fake.windows[i].tabID == "" {
			fake.windows[i].tabID, fake.windows[i].terminals = moved.id, moved.terminals
		} else {
			fake.windows[i].extraTabs = append(fake.windows[i].extraTabs, moved)
		}
		return
	}
	fake.windows = append(fake.windows, fakeGhosttyWindow{id: windowID, tabID: moved.id, terminals: moved.terminals})
}

func requireGhosttyDraggedTabRemedy(t *testing.T, got ReconcileResult, err error, project string) {
	t.Helper()
	if err != nil || got.AggregateCode != 6 {
		t.Fatalf("result = %#v, %v, want action-required", got, err)
	}
	for _, want := range []string{"let surviving seats finish their turns", "close this team's terminals by hand", relaunchCommand(project, "collab", LauncherGhostty)} {
		if !strings.Contains(got.Remedy, want) {
			t.Fatalf("remedy = %q, want %q", got.Remedy, want)
		}
	}
}

func TestGhosttyDraggedTabInspectRefusalHasRemedy(t *testing.T) {
	_, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
	addGhosttySiblingTeamTab(fake)
	writeGhosttyMissingSeatBinding(t, request, binding)
	dragGhosttyTestMainTabToNewWindow(t, fake, binding)
	got, err := Reconcile(request)
	requireGhosttyDraggedTabRemedy(t, got, err, request.ProjectRoot)
	if got.Reason != "inspect_unknown" {
		t.Fatalf("reason = %q, want inspect_unknown", got.Reason)
	}
}

func TestGhosttyDraggedTabReclaimRefusalHasRemedy(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	request := reconcileFixture(t, backend)
	request.HostIdentity = ""
	request.AMQPath = writeGhosttySleepAMQ(t)
	crash := errors.New("injected crash")
	request.CrashHook = func(step string) error {
		if step == "backend_created" {
			return crash
		}
		return nil
	}
	if _, err := Reconcile(request); !errors.Is(err, crash) {
		t.Fatalf("first Reconcile error = %v", err)
	}
	journal, err := LoadJournal(request.Root)
	if err != nil || journal.CandidateBinding == nil {
		t.Fatalf("journal = %#v, %v", journal, err)
	}
	addGhosttySiblingTeamTab(fake)
	dragGhosttyTestMainTabToNewWindow(t, fake, *journal.CandidateBinding)
	request.CrashHook = nil
	got, err := Reconcile(request)
	requireGhosttyDraggedTabRemedy(t, got, err, request.ProjectRoot)
	if got.Reason != "ghostty_orphan_unclassified" {
		t.Fatalf("reason = %q, want ghostty_orphan_unclassified", got.Reason)
	}
}

func TestGhosttyMergedWindowDoesNotDuplicateTeam(t *testing.T) {
	_, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
	writeGhosttyMissingSeatBinding(t, request, binding)
	window := fake.windows[0]
	fake.windows = []fakeGhosttyWindow{{id: "merged-window", tabID: window.tabID, terminals: slices.Clone(window.terminals)}}
	got, err := Reconcile(request)
	requireGhosttyDraggedTabRemedy(t, got, err, request.ProjectRoot)
	if got.Reason != "inspect_unknown" || len(fake.windows) != 1 {
		t.Fatalf("merged-window relaunch = %#v, windows = %#v", got, fake.windows)
	}
}

// Review finding: close keeps terminal-close advice, but focus must restore the moved tab and then attach.
func TestGhosttyDraggedTabCloseAndFocusRemedies(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	created := createGhosttyNewTabBinding(t, backend, "team", "019c5a10-75d8-7eef-8db7-5ee77f70f022")
	addGhosttySiblingTeamTab(fake)
	dragGhosttyTestMainTabToNewWindow(t, fake, created.Binding)
	closed, err := backend.Close(CloseRequest{Binding: created.Binding, Root: tmuxTestRoot(t, "claude", "codex")})
	if err != nil || closed.Outcome != OutcomeActionRequired || !strings.HasPrefix(closed.Reason, "2 ") ||
		!strings.Contains(closed.Reason, "close this team's terminals by hand") || !strings.HasSuffix(closed.Reason, "then run the same command again") {
		t.Fatalf("Close = %#v, %v, want count-first terminal-close remedy", closed, err)
	}
	focused, err := backend.Focus(FocusRequest{Binding: created.Binding, Root: tmuxTestRoot(t, "claude", "codex")})
	windowID, _, _ := parseGhosttyWindowResource(created.Binding)
	wantRemedy := "move this team's tab or moved terminal back into Ghostty window " + windowID + ", then run the same command again"
	if err != nil || focused.Outcome != OutcomeActionRequired || !strings.HasPrefix(focused.Reason, "2 ") ||
		!strings.Contains(focused.Reason, wantRemedy) || strings.Contains(focused.Reason, "close this team's terminals") {
		t.Fatalf("Focus = %#v, %v, want non-destructive move-back remedy", focused, err)
	}
	restoreGhosttyDraggedTab(t, fake, created.Binding)
	focused, err = backend.Focus(FocusRequest{Binding: created.Binding, Root: tmuxTestRoot(t, "claude", "codex")})
	if err != nil || focused.Outcome != OutcomeAttached {
		t.Fatalf("Focus after restoring tab = %#v, %v, want attached", focused, err)
	}
}

// Review finding: a missing original window needs whole-team recovery after turns finish, not an impossible move-back.
func TestGhosttyFocusWithMissingWindowUsesWholeTeamRecovery(t *testing.T) {
	backend, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
	writeGhosttyMissingSeatBinding(t, request, binding)
	dragGhosttyTestMainTabToNewWindow(t, fake, binding)
	fake.windows = fake.windows[1:]
	focused, err := backend.Focus(FocusRequest{Binding: binding, Root: request.Root, ProjectRoot: request.ProjectRoot, Session: request.Session})
	want := ghosttyRecreateTabRemedy(request.ProjectRoot, request.Session)
	if err != nil || focused.Outcome != OutcomeActionRequired || !strings.Contains(focused.Reason, want) || strings.Contains(focused.Reason, "move this team's tab") {
		t.Fatalf("Focus = %#v, %v, want whole-team recovery %q", focused, err, want)
	}
	tabID, err := ghosttyTabResource(binding)
	if err != nil {
		t.Fatal(err)
	}
	fake.closeTab("dragged-window", tabID)
	got, err := Reconcile(request)
	if err != nil || got.AggregateCode != 0 || got.Outcome != OutcomeCreated {
		t.Fatalf("whole-team recovery = %#v, %v, want created", got, err)
	}
}

func TestGhosttyNoSavedConversationRemedyNamesTeamTab(t *testing.T) {
	remedy := noSavedConversationRemedy([]string{"codex"}, "project", "collab", LauncherGhostty)
	if !strings.Contains(remedy, "this team's tab") || strings.Contains(remedy, "this session's window") {
		t.Fatalf("remedy names the shared window: %q", remedy)
	}
}

func TestGhosttyOrphanRecoveryNamesWindowAndCleanup(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	request := reconcileFixture(t, backend)
	request.HostIdentity = ""
	request.AMQPath = writeGhosttySleepAMQ(t)
	crash := errors.New("injected crash")
	request.CrashHook = func(step string) error {
		if step == "backend_created" {
			return crash
		}
		return nil
	}
	if _, err := Reconcile(request); !errors.Is(err, crash) {
		t.Fatalf("first Reconcile error = %v", err)
	}
	journal, err := LoadJournal(request.Root)
	if err != nil || journal.CandidateBinding == nil {
		t.Fatalf("journal = %#v, %v", journal, err)
	}
	windowID, _, err := parseGhosttyWindowResource(*journal.CandidateBinding)
	if err != nil {
		t.Fatal(err)
	}
	fake.fail = "list-windows"
	request.CrashHook = nil
	got, err := Reconcile(request)
	if err != nil || got.Reason != "ghostty_orphan_unclassified" {
		t.Fatalf("recovery = %#v, %v", got, err)
	}
	for _, want := range []string{windowID, "close the untitled team tab", "amq cleanup --launch-journal --root " + shellQuote(request.Root.Base())} {
		if !strings.Contains(got.Remedy, want) {
			t.Fatalf("remedy = %q, want %q", got.Remedy, want)
		}
	}
}

func TestGhosttyRecoveryRemedyNamesTeamTab(t *testing.T) {
	backend, _ := newFakeGhosttyBackend(t)
	created := createGhosttyNewTabBinding(t, backend, "team", "019c5a10-75d8-7eef-8db7-5ee77f70f018")
	journal := LaunchJournal{
		Session: "collab", ProjectIdentity: "project", RootIdentity: "root",
		GhosttySeat: &ghosttySeatIntent{Handle: "codex", Baseline: created.Binding},
	}
	remedy := journal.ghosttyRecoveryRemedy()
	if !strings.Contains(remedy, "this team's tab for a partial split") || !strings.Contains(remedy, "closing this team's tab") {
		t.Fatalf("remedy names the shared window instead of the team tab: %q", remedy)
	}
}

func TestGhosttyJournalRecoveryPreservesNewWindow(t *testing.T) {
	backend, _ := newFakeGhosttyBackend(t)
	request := reconcileFixture(t, backend)
	request.HostIdentity = ""
	request.AMQPath = writeGhosttySleepAMQ(t)
	crash := errors.New("injected crash")
	request.CrashHook = func(step string) error {
		if step == "backend_created" {
			return crash
		}
		return nil
	}
	if _, err := Reconcile(request); !errors.Is(err, crash) {
		t.Fatalf("first Reconcile error = %v", err)
	}
	request.CrashHook = nil
	got, err := Reconcile(request)
	if err != nil || got.AggregateCode != 0 || !got.NewWindow {
		t.Fatalf("recovered result = %#v, %v, want new-window surface", got, err)
	}
}

func TestGhosttyJoinIgnoresSiblingTab(t *testing.T) {
	_, fake, request, _ := seedGhosttyJoinBackendRequest(t)
	fake.windows[0].extraTabs = append(fake.windows[0].extraTabs, fakeGhosttyTab{id: "sibling-tab", terminals: []string{fake.nextUUID()}})
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("join with sibling tab = %+v, %v", result, err)
	}
}

func TestGhosttyReplaceSeatPreservesSiblingTeamTab(t *testing.T) {
	f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
	sibling := addGhosttySiblingTeamTab(f.base.fake)
	result := ReplaceSeat(f.replace)
	if result.ExitCode != 0 || result.Outcome != "replaced" {
		t.Fatalf("ReplaceSeat = %+v", result)
	}
	requireGhosttySiblingTeamTab(t, f.base.fake, sibling)
}

func TestGhosttyRemoveSeatPreservesSiblingTeamTab(t *testing.T) {
	f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
	sibling := addGhosttySiblingTeamTab(f.base.fake)
	result := RemoveSeat(f.remove)
	if result.ExitCode != 0 || result.Outcome != "removed" {
		t.Fatalf("RemoveSeat = %+v", result)
	}
	requireGhosttySiblingTeamTab(t, f.base.fake, sibling)
}

func TestGhosttySeatRecoveryPreservesSiblingTeamTab(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "neighbor")
	sibling := addGhosttySiblingTeamTab(f.fake)
	f.closeSeatTerminal(t, "first")
	f.markSeatProcessExited(t, "first")
	result, err := Reconcile(f.request)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeRecovered {
		t.Fatalf("Reconcile = %+v, %v", result, err)
	}
	requireGhosttySiblingTeamTab(t, f.fake, sibling)
}

func TestGhosttyPaneRecoveryDoesNotUseTerminalFromSiblingTab(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "neighbor")
	binding := f.binding(t)
	_, neighborTerminal, err := ghosttySeatIndex(binding, "neighbor")
	if err != nil {
		t.Fatal(err)
	}
	f.fake.windows[0].terminals = slices.DeleteFunc(f.fake.windows[0].terminals, func(id string) bool { return id == neighborTerminal })
	sibling := fakeGhosttyTab{id: "sibling-team-tab", terminals: []string{neighborTerminal}}
	f.fake.windows[0].extraTabs = append(f.fake.windows[0].extraTabs, sibling)
	f.markSeatProcessExited(t, "neighbor")
	candidates := ghosttyPresentSeatCandidates(f.request, binding, nil)
	if len(candidates) != 0 {
		t.Fatalf("recovery candidates from another tab = %+v", candidates)
	}
	requireGhosttySiblingTeamTab(t, f.fake, sibling)
}

func TestGhosttyBindingWithoutTabIsInvalid(t *testing.T) {
	backend, _ := newFakeGhosttyBackend(t)
	created := createGhosttyNewTabBinding(t, backend, "team", "019c5a10-75d8-7eef-8db7-5ee77f70f019")
	removeGhosttyTestTabResource(&created.Binding)
	inspection, err := backend.Inspect(InspectRequest{Binding: created.Binding, Root: tmuxTestRoot(t, "claude", "codex")})
	if err != nil || inspection.Status != InspectUnknown || !inspection.ActionRequired || !strings.Contains(inspection.Evidence, "tab identity") {
		t.Fatalf("Inspect = %#v, %v, want invalid tab identity", inspection, err)
	}
}
