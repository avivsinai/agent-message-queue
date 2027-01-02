package launch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	ghosttyProfileVersion       = 1
	ghosttyProfileVersionRange  = ">=1.3.0 <2.0"
	ghosttyBundleID             = "com.mitchellh.ghostty"
	ghosttyInstancePrefix       = "ghostty-app:"
	ghosttyWindowPrefix         = "ghostty:v1:window:"
	ghosttyTabPrefix            = "ghostty:v1:tab:"
	ghosttyTerminalPrefix       = "ghostty:v1:terminal:"
	ghosttyTabMissingAnswer     = "tab-missing"
	ghosttyCloseTerminalsRemedy = "close this team's terminals by hand, then run the same command again"
)

var (
	errGhosttyTabMissing = errors.New("ghostty tab is missing")
	errGhosttyTabAbsent  = errors.New("ghostty tab and its bound terminals are absent")
	errGhosttyTabUnknown = errors.New("bound terminals remain outside this team's Ghostty tab")
)

type ghosttyGeneration struct {
	windowID  string
	tabID     string
	terminals []string
}

// GhosttyBackend manages one Ghostty window per AMQ project/session generation
// on macOS via AppleScript.
type GhosttyBackend struct {
	backendTiming
	run         func(context.Context, ...string) (string, error)
	ttyColumns  func(string) (int, error)
	logf        func(string, ...any)
	hostname    func() (string, error)
	getenv      func(string) string
	mu          sync.Mutex
	generations map[string]ghosttyGeneration
	// seenRunning records that this backend saw Ghostty run. Reads skip the
	// process check while it is set, and each Detect sets it again.
	// SHORTCUT: if Ghostty quits during one command, a later read can start it
	// again. Upgrade path: put the running check inside the read scripts, once
	// that is proven against a real Ghostty.
	seenRunning atomic.Bool
	// processStart is the kernel start token of a pid ("" when none runs).
	processStart func(int) string
}

func NewGhosttyBackend() *GhosttyBackend {
	b := &GhosttyBackend{
		ttyColumns: readGhosttyTTYColumns, logf: log.Printf,
		hostname: os.Hostname, getenv: os.Getenv,
		processStart: func(pid int) string { return inspectProcess(pid).StartToken },
		generations:  make(map[string]ghosttyGeneration),
	}
	b.run = b.runCommand
	return b
}

func ghosttyProfile() Profile {
	return Profile{
		Backend: LauncherGhostty, Platform: "darwin",
		VersionRange: ghosttyProfileVersionRange, Version: ghosttyProfileVersion,
		Capabilities: []Capability{CapCreate, CapInspect, CapClose, CapFocus, CapReclaim},
	}
}

func (b *GhosttyBackend) Detect() DetectResult {
	profile := ghosttyProfile()
	result := DetectResult{Profile: profile}
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	// Asking the app would start it. The app bundle holds the version that the
	// app reports.
	raw, err := b.run(ctx, "app-version")
	if err != nil {
		launcherUnsupported(&result, err.Error())
		return result
	}
	running, raw, _ := strings.Cut(raw, " ")
	b.seenRunning.Store(running == "true")
	host, err := b.hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		launcherUnsupported(&result, "ghostty host identity is unavailable")
		return result
	}
	hostID := currentHostIdentity(host)
	result.HostIdentity = hostID.identity()
	result.machine, result.hostname = hostID.machine, hostID.hostname
	result.InstanceIdentity = ghosttyInstancePrefix + ghosttyBundleID
	if !supportedGhosttyVersion(raw) {
		reason := fmt.Sprintf("ghostty version %q is outside %s", strings.TrimSpace(raw), ghosttyProfileVersionRange)
		launcherUnsupported(&result, reason)
		return result
	}
	result.Available = true
	result.Effective = append([]Capability(nil), profile.Capabilities...)
	return result
}

type ghosttyMainSplit struct {
	Seat      int
	Parent    int
	Direction string
}

// ghosttyMainSplitPlan creates the bottom row before splitting the lead. Unlike
// tmux, Ghostty has no full-span split flag, so the first coder owns that row.
func ghosttyMainSplitPlan(seats, consultants int) []ghosttyMainSplit {
	plan := make([]ghosttyMainSplit, 0, seats-1)
	if consultants == 0 {
		for i, split := range mainSplitPlan(seats, 0) {
			plan = append(plan, ghosttyMainSplit{Seat: i + 1, Parent: split.Parent, Direction: split.Direction})
		}
		return plan
	}
	if seats > consultants+1 {
		plan = append(plan, ghosttyMainSplit{Seat: consultants + 1, Parent: 0, Direction: "down"})
	}
	for seat := 1; seat <= consultants; seat++ {
		plan = append(plan, ghosttyMainSplit{Seat: seat, Parent: seat - 1, Direction: "right"})
	}
	for seat := consultants + 2; seat < seats; seat++ {
		plan = append(plan, ghosttyMainSplit{Seat: seat, Parent: seat - 1, Direction: "right"})
	}
	return plan
}

// ghosttySeatSplitTarget splits the nearest live top-row seat to the left of
// a consultant. Other seats retain the last-live-pane recovery behavior.
func (b *GhosttyBackend) ghosttySeatSplitTarget(plan Plan, binding BindingRecord, handle string, live []string) (string, string, error) {
	if len(live) == 0 {
		return "", "", errors.New("ghostty recovery has no surviving terminal to split")
	}
	parent, direction := live[len(live)-1], paneSplitDirection(binding.Placement.Effective.Layout)
	layout := binding.Placement.Effective
	consultants := layout.ConsultantCount()
	if layout.Layout != PlacementLayoutMain || consultants == 0 {
		return parent, direction, nil
	}
	seat := -1
	for i, agent := range plan.Agents {
		if agent.Handle == handle {
			seat = i
			break
		}
	}
	if seat < 0 {
		return "", "", fmt.Errorf("ghostty recovery seat %s is absent from the launch plan", handle)
	}
	if seat < 1 || seat > consultants {
		return parent, direction, nil
	}
	for parentSeat := seat - 1; parentSeat >= 0; parentSeat-- {
		_, parentID, err := ghosttySeatIndex(binding, plan.Agents[parentSeat].Handle)
		if err != nil {
			return "", "", fmt.Errorf("locate Ghostty consultant row parent: %w", err)
		}
		if !slices.Contains(live, parentID) {
			continue
		}
		if parentSeat != seat-1 {
			logf := b.logf
			if logf == nil {
				logf = log.Printf
			}
			logf("ghostty consultant recovery for %s: left neighbor is not live; splitting nearest live top-row seat %s right", handle, plan.Agents[parentSeat].Handle)
		}
		return parentID, "right", nil
	}
	logf := b.logf
	if logf == nil {
		logf = log.Printf
	}
	logf("ghostty consultant recovery for %s: no live top-row seat; splitting the last live pane", handle)
	return parent, direction, nil
}

func (b *GhosttyBackend) Create(req CreateRequest) (CreateResult, error) {
	if req.JoinBinding != nil {
		return b.addDeclaredSeat(req, *req.JoinBinding)
	}
	preview, err := resolveCreatePlacement(LauncherGhostty, req)
	if err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	if err := validateCreate(req); err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	amqPath := req.AMQPath
	if strings.TrimSpace(amqPath) == "" {
		amqPath = "amq"
	}
	resolvedAMQ, err := exec.LookPath(amqPath)
	if err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: fmt.Errorf("resolve amq executable: %w", err)}
	}
	if resolvedAMQ, err = filepath.EvalSymlinks(resolvedAMQ); err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: fmt.Errorf("resolve amq executable identity: %w", err)}
	}
	req.AMQPath = resolvedAMQ
	detect := b.Detect()
	if !detect.Available {
		return CreateResult{}, &DefinitePreCreateError{Err: fmt.Errorf("ghostty %s is unavailable", ghosttyProfileVersionRange)}
	}
	// Detect starts no app, and the generation check needs a running Ghostty.
	if !b.seenRunning.Load() {
		if err := b.startGhostty(); err != nil {
			return CreateResult{}, &DefinitePreCreateError{Err: fmt.Errorf("start Ghostty: %w", err)}
		}
	}
	generation, err := b.run(context.Background(), "app-generation")
	if err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: fmt.Errorf("verify Ghostty process generation: %w", err)}
	}
	if generation == "" {
		return CreateResult{}, &DefinitePreCreateError{Err: fmt.Errorf("missing Ghostty process generation")}
	}
	nonce := req.Plan.Agents[0].LaunchNonce
	inspectCtx, inspectCancel := b.inspectCallContext()
	if existing, err := b.generationWindow(inspectCtx, nonce); err != nil {
		inspectCancel()
		return CreateResult{}, err
	} else if existing != "" {
		inspectCancel()
		return CreateResult{}, fmt.Errorf("ghostty window for launch nonce %s already exists; journal recovery must classify it", nonce)
	}
	before, err := b.listWindowIDs(inspectCtx)
	inspectCancel()
	if err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: fmt.Errorf("snapshot ghostty windows before create: %w", err)}
	}
	newWindow := len(before) == 0
	createCtx, createCancel := b.createCallContext()
	created, err := b.run(createCtx, "new-tab", req.ProjectRoot)
	createCancel()
	if err != nil {
		return CreateResult{}, b.reconcileCreateFailure(before, "", "", generation, nil, newWindow, false, fmt.Errorf("create ghostty surface: %w", err))
	}
	windowID, tabID, firstTerminal, createdNewWindow, err := parseGhosttyCreatedWindow(created)
	if err != nil {
		return CreateResult{}, b.reconcileCreateFailure(before, "", "", generation, nil, newWindow, false, err)
	}
	newWindow = createdNewWindow
	terminalIDs := make([]string, len(req.Plan.Agents))
	terminalIDs[0] = firstTerminal
	mainPlan := ghosttyMainSplitPlan(len(req.Plan.Agents), preview.Effective.ConsultantCount())
	for i := 1; i < len(req.Plan.Agents); i++ {
		split := ghosttyMainSplit{Seat: i, Parent: i - 1, Direction: paneSplitDirection(preview.Effective.Layout)}
		if preview.Effective.Layout == PlacementLayoutMain {
			split = mainPlan[i-1]
		}
		agent := req.Plan.Agents[split.Seat]
		parent, direction := split.Parent, split.Direction
		if err := b.staggerPlacement(preview, i+1); err != nil {
			return CreateResult{}, err
		}
		splitSnapCtx, splitSnapCancel := b.inspectCallContext()
		splitBefore, snapErr := b.listWindowIDs(splitSnapCtx)
		splitSnapCancel()
		if snapErr != nil {
			return CreateResult{}, b.reconcileCreateFailure(before, windowID, tabID, generation, terminalIDs, newWindow, false, fmt.Errorf("snapshot ghostty windows before split: %w", snapErr))
		}
		splitCtx, splitCancel := b.createCallContext()
		splitRaw, splitErr := b.run(splitCtx, "split", terminalIDs[parent], req.ProjectRoot, direction)
		splitCancel()
		if splitErr != nil {
			return CreateResult{}, b.reconcileCreateFailure(splitBefore, windowID, tabID, generation, terminalIDs, newWindow, false, fmt.Errorf("create ghostty split for %s: %w", agent.Handle, splitErr))
		}
		terminalID, splitErr := parseGhosttyTerminalID(splitRaw)
		if splitErr != nil {
			return CreateResult{}, b.reconcileCreateFailure(splitBefore, windowID, tabID, generation, terminalIDs, newWindow, false, fmt.Errorf("ghostty split for %s: %w", agent.Handle, splitErr))
		}
		terminalIDs[split.Seat] = terminalID
	}
	if err := b.waitHealthy(context.Background(), terminalIDs); err != nil {
		return CreateResult{}, b.reconcileCreateFailure(before, windowID, tabID, generation, terminalIDs, newWindow, false, err)
	}
	if err := b.layoutCreatedTerminals(windowID, preview.Effective, terminalIDs); err != nil {
		return CreateResult{}, b.reconcileCreateFailure(before, windowID, tabID, generation, terminalIDs, newWindow, false, err)
	}
	for i, agent := range req.Plan.Agents {
		line := agentCommand(req, agent)
		inputCtx, inputCancel := b.inspectCallContext()
		_, err := b.run(inputCtx, "input-text", terminalIDs[i], line)
		inputCancel()
		if err != nil {
			return CreateResult{}, b.reconcileCreateFailure(before, windowID, tabID, generation, terminalIDs, newWindow, true, fmt.Errorf("send ghostty command for %s: %w", agent.Handle, err))
		}
		enterCtx, enterCancel := b.inspectCallContext()
		_, err = b.run(enterCtx, "send-key-enter", terminalIDs[i])
		enterCancel()
		if err != nil {
			return CreateResult{}, b.reconcileCreateFailure(before, windowID, tabID, generation, terminalIDs, newWindow, true, fmt.Errorf("submit ghostty command for %s: %w", agent.Handle, err))
		}
	}
	resources := ghosttyBindingResources(windowID, tabID, nonce, req.Plan, terminalIDs)
	live, err := b.run(context.Background(), "app-generation")
	if err := verifyCloseGeneration(generation, live, err); err != nil {
		return CreateResult{}, err
	}
	resources = append(resources, ResourceIdentity{OpaqueID: closeGenerationPrefix + generation})
	if issues := agentInventoryIssues(resources, req.Plan); len(issues) != 0 {
		return CreateResult{}, fmt.Errorf("created ghostty inventory differs from plan: %s", strings.Join(issues, ","))
	}
	binding := BindingRecord{
		Version: BindingVersion, Backend: LauncherGhostty, HostIdentity: detect.HostIdentity,
		InstanceIdentity: detect.InstanceIdentity, Profile: detect.Profile.Identity(),
		LaunchNonce: nonce,
		Resources:   ResourceIdentitySet{Version: ResourceSetVersion, Resources: resources},
		Placement:   preview,
	}
	if !newWindow {
		binding.Placement.Effective.Target = PlacementTargetCurrentWindow
	}
	if err := binding.Validate(); err != nil {
		return CreateResult{}, err
	}
	if req.PersistCandidate != nil {
		if err := req.PersistCandidate(binding); err != nil {
			return CreateResult{}, fmt.Errorf("persist ghostty candidate binding: %w", err)
		}
	}
	b.rememberGeneration(binding)
	if err := b.nameCreatedTerminals(context.Background(), windowID, tabID, req, terminalIDs); err != nil {
		b.warnGhosttyTitle(err)
	}
	return CreateResult{Outcome: OutcomeCreated, Profile: binding.Profile, Binding: binding, NewWindow: newWindow}, nil
}

func (b *GhosttyBackend) warnGhosttyTitle(err error) {
	logf := b.logf
	if logf == nil {
		logf = log.Printf
	}
	logf("ghostty name override failed; launch continues without AMQ titles: %v", err)
}

func (b *GhosttyBackend) nameCreatedTerminals(ctx context.Context, windowID, tabID string, req CreateRequest, terminalIDs []string) error {
	if len(req.Titles) == 0 && tabID == "" {
		return nil
	}
	args := []string{"name-overrides", windowID, tabID, req.Session}
	for i, agent := range req.Plan.Agents {
		title := req.Titles[agent.Handle]
		if title == "" {
			continue
		}
		args = append(args, terminalIDs[i], title)
	}
	if len(args) == 4 && tabID == "" {
		return nil
	}
	ctx, cancel := titleContext(ctx)
	defer cancel()
	_, err := b.run(ctx, args...)
	return err
}

func (b *GhosttyBackend) nameReplacementTerminal(ctx context.Context, session string, seat plannedAgent, terminalID string) {
	title, err := titleForPlanned(session, seat)
	if err != nil {
		b.warnGhosttyTitle(err)
		return
	}
	req := CreateRequest{Session: session, Plan: Plan{Agents: []AgentPlan{seat.plan}}, Titles: map[string]string{seat.plan.Handle: title}}
	if err := b.nameCreatedTerminals(ctx, "", "", req, []string{terminalID}); err != nil {
		b.warnGhosttyTitle(err)
	}
}

const ghosttyEqualizeRefused = "ghostty equalize refused"

func (b *GhosttyBackend) layoutCreatedTerminals(windowID string, layout Placement, ids []string) error {
	if layout.Layout != PlacementLayoutMain || len(ids) < 2 {
		return nil
	}
	if layout.ConsultantCount() > 0 {
		if err := b.layoutGhosttyConsultants(windowID, layout, ids); err != nil {
			logf := b.logf
			if logf == nil {
				logf = log.Printf
			}
			logf("ghostty consultant ratio was not applied: window %s; retaining the split tree: %v; measured columns %v", windowID, err, b.ghosttyColumnsForLog(ids))
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	call := append([]string{"main-layout"}, ids...)
	if _, err := b.run(ctx, call...); err != nil {
		if strings.Contains(err.Error(), ghosttyEqualizeRefused) {
			logf := b.logf
			if logf == nil {
				logf = log.Printf
			}
			logf("ghostty main layout was not applied; retaining the split tree: %v; measured columns %v", err, b.ghosttyColumnsForLog(ids))
			return nil
		}
		return fmt.Errorf("realize owned ghostty main layout: %w", err)
	}
	return nil
}

func (b *GhosttyBackend) reconcileCreateFailure(before []string, knownWindowID, knownTabID, generation string, knownTerminalIDs []string, newWindow, inputSent bool, cause error) error {
	if inputSent {
		return cause
	}
	ctx, cancel := b.inspectCallContext()
	defer cancel()
	listed, err := b.listWindowIDs(ctx)
	if err != nil {
		return fmt.Errorf("%w (orphan window reconciliation failed: %v)", cause, err)
	}
	newIDs := ghosttyIDsNotIn(listed, before)
	if knownWindowID == "" {
		if len(newIDs) == 0 {
			if !newWindow {
				return fmt.Errorf("%w (ghostty tab creation is unacknowledged; unknown, never guessed)", cause)
			}
			return fmt.Errorf("%w (no new ghostty window appeared)", cause)
		}
		return fmt.Errorf("%w (unacknowledged ghostty windows %s; unknown, never guessed)", cause, strings.Join(newIDs, ","))
	}
	if !slices.Contains(listed, knownWindowID) {
		return fmt.Errorf("%w (acknowledged ghostty window %s is absent)", cause, knownWindowID)
	}
	for _, id := range knownTerminalIDs {
		if id == "" {
			continue
		}
		if _, closeErr := b.run(ctx, "close-terminal", id, knownWindowID, generation); closeErr != nil {
			return fmt.Errorf("%w (close orphan terminal %s: %v)", cause, id, closeErr)
		}
	}
	extras := make([]string, 0, len(newIDs))
	for _, id := range newIDs {
		if id != knownWindowID {
			extras = append(extras, id)
		}
	}
	if len(extras) > 0 {
		return fmt.Errorf("%w (closed known orphan terminals in tab %s; ambiguous extra windows %s, unknown, never guessed)", cause, knownTabID, strings.Join(extras, ","))
	}
	return fmt.Errorf("%w (closed known orphan ghostty terminals in tab %s)", cause, knownTabID)
}

func ghosttyIDsNotIn(listed, before []string) []string {
	out := make([]string, 0)
	for _, id := range listed {
		if !slices.Contains(before, id) {
			out = append(out, id)
		}
	}
	return out
}

func (b *GhosttyBackend) Inspect(req InspectRequest) (InspectResult, error) {
	return inspectBinding(req.Binding, b.inspect)
}

func (b *GhosttyBackend) Close(req CloseRequest) (CloseResult, error) {
	binding := req.Binding
	windowID, nonce, err := parseGhosttyWindowResource(binding)
	if err != nil {
		return CloseResult{Outcome: OutcomeActionRequired, Reason: err.Error()}, nil
	}
	generation := closeGeneration(binding)
	verify := func(ctx context.Context) error {
		live, err := b.run(ctx, "app-generation")
		return verifyCloseGeneration(generation, live, err)
	}
	ids := ghosttyBoundTerminals(binding)
	result := ownedTerminalClose{
		vacant:  req.vacant,
		backend: "ghostty", terminal: "terminal", owned: ids,
		inspect: func(ctx context.Context) (InspectResult, error) {
			if err := verify(ctx); err != nil {
				return InspectResult{}, err
			}
			if len(ids) != boundAgentCount(binding.Resources.Resources) {
				return InspectResult{}, fmt.Errorf("invalid bound Ghostty terminal")
			}
			if req.vacant != nil {
				if err := b.validateBindingContext(binding); err != nil {
					return InspectResult{}, err
				}
				if nonce != binding.LaunchNonce {
					return InspectResult{}, errors.New("bound Ghostty window nonce differs from the launch generation")
				}
				count, err := b.countLiveTerminals(ctx, ids)
				if err != nil {
					return InspectResult{}, err
				}
				if count != 0 {
					return InspectResult{}, fmt.Errorf("exit the %d remaining bound Ghostty terminals and retry", count)
				}
				return InspectResult{Status: InspectAbsent}, nil
			}
			inspection, err := b.inspect(ctx, binding)
			if inspection.ghosttyTabMissing {
				inspection.Evidence += "; " + ghosttyCloseTerminalsRemedy
			}
			return inspection, err
		},
		closeTerminal: func(ctx context.Context, id string) error {
			_, err := b.run(ctx, "close-terminal", id, windowID, generation)
			return err
		},
		verifyAbsent: func(ctx context.Context, ids []string) error {
			count, err := b.countLiveTerminals(ctx, ids)
			if err != nil {
				return err
			}
			if count != 0 {
				return fmt.Errorf("%d bound Ghostty terminals are still live", count)
			}
			return verify(ctx)
		},
	}.run()
	if result.Outcome == OutcomeClosed {
		b.forgetGeneration(binding.LaunchNonce, windowID)
	}
	return result, nil
}

func (b *GhosttyBackend) Focus(req FocusRequest) (FocusResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	inspection, err := b.inspect(ctx, req.Binding)
	if err != nil || inspection.Status != InspectPresent {
		if err != nil {
			return FocusResult{}, err
		}
		if inspection.ghosttyTabMissing {
			windowID, _, parseErr := parseGhosttyWindowResource(req.Binding)
			if parseErr == nil {
				remedy := ghosttyRestoreMovedLayoutRemedy(windowID)
				if inspection.ghosttyWindowMissing {
					remedy = ghosttyRecreateTabRemedy(req.ProjectRoot, req.Session)
				}
				inspection.Evidence += "; " + remedy
			}
		}
		return FocusResult{Outcome: OutcomeActionRequired, Reason: inspection.Evidence}, nil
	}
	terminalID := firstGhosttyTerminalID(req.Binding)
	if terminalID == "" {
		return FocusResult{Outcome: OutcomeActionRequired, Reason: "ghostty binding has no terminal identity"}, nil
	}
	if _, err := b.run(ctx, "focus-terminal", terminalID); err != nil {
		return FocusResult{}, err
	}
	return FocusResult{Outcome: OutcomeAttached}, nil
}

func (b *GhosttyBackend) Reclaim(req ReclaimRequest) (ReclaimResult, error) {
	parent := req.Context
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, backendCommandTimeout)
	defer cancel()
	if req.Root == nil {
		return ReclaimResult{}, fmt.Errorf("missing pinned session root")
	}
	rootIdentity, err := canonicalIdentity(req.Root.Base())
	if err != nil || rootIdentity != req.Journal.RootIdentity {
		return ReclaimResult{Status: ReclaimForeign, Evidence: "journal session root does not match the pinned root"}, nil
	}
	if req.Journal.RootPhysical != "" {
		physical, physicalErr := fsq.StableTreeIdentityInfo(req.Root.FileInfo())
		if physicalErr != nil || !fsq.SamePersistedTreeIdentity(req.Journal.RootPhysical, physical) {
			return ReclaimResult{Status: ReclaimForeign, Evidence: "journal session root identity changed"}, nil
		}
	}
	want, windowID, err := ghosttyJournalTerminals(req.Journal)
	if err != nil {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: err.Error()}, nil
	}
	if len(want) == 0 {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: "journal has no ghostty terminal identities"}, nil
	}
	listed, err := b.listWindowIDs(ctx)
	if err != nil {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: err.Error()}, nil
	}
	if windowID != "" && !slices.Contains(listed, windowID) {
		if saved := cmp.Or(req.Journal.Binding, req.Journal.CandidateBinding); saved != nil && b.savedGhosttyHidden(closeGeneration(*saved)) {
			return ReclaimResult{Status: ReclaimUnknown, Evidence: ghosttyHiddenEvidence}, nil
		}
		live, liveErr := b.countLiveTerminals(ctx, want)
		if liveErr != nil {
			return ReclaimResult{Status: ReclaimUnknown, Evidence: liveErr.Error()}, nil
		}
		if live == 0 {
			return ReclaimResult{Status: ReclaimAbsent, Evidence: "journaled ghostty terminals are absent"}, nil
		}
		return ReclaimResult{Status: ReclaimUnknown, Evidence: fmt.Errorf("%d %w", live, errGhosttyTabUnknown).Error(), ghosttyTabMissing: true}, nil
	}
	if windowID == "" {
		return ReclaimResult{Status: ReclaimIncomplete, Evidence: "journal has no ghostty window identity"}, nil
	}
	saved := cmp.Or(req.Journal.Binding, req.Journal.CandidateBinding)
	live, err := b.bindingTerminals(ctx, *saved)
	if errors.Is(err, errGhosttyTabAbsent) {
		return ReclaimResult{Status: ReclaimAbsent, Evidence: err.Error()}, nil
	}
	if errors.Is(err, errGhosttyTabUnknown) {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: err.Error(), ghosttyTabMissing: true}, nil
	}
	if err != nil {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: err.Error()}, nil
	}
	if !sameStringSet(live, want) {
		return ReclaimResult{
			Status: ReclaimIncomplete, Evidence: "ghostty terminal inventory differs from journal",
			Resources: ghosttyBindingResources(windowID, ghosttyJournalTab(req.Journal), req.Journal.LaunchNonce, req.Journal.Plan, live),
		}, nil
	}
	resources := ghosttyBindingResources(windowID, ghosttyJournalTab(req.Journal), req.Journal.LaunchNonce, req.Journal.Plan, live)
	resources = withJournalGeneration(resources, req.Journal)
	issues := agentInventoryIssues(resources, req.Journal.Plan)
	if len(issues) != 0 {
		return ReclaimResult{
			Status: ReclaimIncomplete, Evidence: "ghostty window inventory differs from plan: " + strings.Join(issues, ","),
			Resources: resources,
		}, nil
	}
	detect := b.Detect()
	binding := BindingRecord{
		Version: BindingVersion, Backend: LauncherGhostty, HostIdentity: req.Journal.HostIdentity,
		InstanceIdentity: req.Journal.InstanceIdentity, Profile: req.Journal.Profile,
		LaunchNonce: req.Journal.LaunchNonce,
		Resources:   ResourceIdentitySet{Version: ResourceSetVersion, Resources: resources},
		Placement:   saved.Placement,
	}
	if !detect.Available || compareHostIdentity(binding.HostIdentity, detect.hostIdentity()) != identityMatch ||
		detect.InstanceIdentity != binding.InstanceIdentity || ghosttyProfile().Identity() != binding.Profile {
		return ReclaimResult{Status: ReclaimForeign, Evidence: "ghostty runtime identity changed", Resources: resources}, nil
	}
	return ReclaimResult{Status: ReclaimAdoptable, Evidence: "ghostty window and terminal UUIDs match the complete journal plan", Resources: resources, Binding: binding}, nil
}

func (b *GhosttyBackend) inspect(ctx context.Context, binding BindingRecord) (InspectResult, error) {
	if err := binding.Validate(); err != nil {
		return InspectResult{}, err
	}
	if err := b.validateBindingContext(binding); err != nil {
		return InspectResult{}, err
	}
	windowID, nonce, err := parseGhosttyWindowResource(binding)
	if err != nil {
		return InspectResult{}, err
	}
	if nonce != binding.LaunchNonce {
		return InspectResult{Status: InspectUnknown, Evidence: "ghostty window nonce differs from binding", ActionRequired: true}, nil
	}
	want := ghosttyBoundTerminals(binding)
	if len(want) == 0 {
		return InspectResult{}, fmt.Errorf("ghostty binding has no terminal identities")
	}
	listed, err := b.listWindowIDs(ctx)
	if err != nil {
		return InspectResult{}, err
	}
	generation := closeGeneration(binding)
	if !slices.Contains(listed, windowID) {
		if b.savedGhosttyHidden(generation) {
			return InspectResult{Status: InspectUnknown, Evidence: ghosttyHiddenEvidence, ActionRequired: true}, nil
		}
		if !b.seenRunning.Load() {
			return InspectResult{Status: InspectAbsent, Evidence: "ghostty window is absent"}, nil
		}
		live, liveErr := b.countLiveTerminals(ctx, want)
		if liveErr != nil {
			return InspectResult{Status: InspectUnknown, Evidence: liveErr.Error(), ActionRequired: true}, nil
		}
		if live > 0 {
			return InspectResult{Status: InspectUnknown, Evidence: fmt.Errorf("%d %w", live, errGhosttyTabUnknown).Error(), ActionRequired: true, ghosttyTabMissing: true, ghosttyWindowMissing: true}, nil
		}
		return InspectResult{Status: InspectAbsent, Evidence: "ghostty window is absent"}, nil
	}
	liveGeneration, err := b.run(ctx, "app-generation")
	if generation == "" || err != nil || liveGeneration == "" {
		return InspectResult{Status: InspectUnknown, Evidence: "ghostty application generation could not be verified", ActionRequired: true}, nil
	}
	if liveGeneration != generation {
		return InspectResult{Status: InspectAbsent, Evidence: "ghostty application generation changed"}, nil
	}
	live, err := b.bindingTerminals(ctx, binding)
	if errors.Is(err, errGhosttyTabAbsent) {
		return InspectResult{Status: InspectAbsent, Evidence: err.Error()}, nil
	}
	if errors.Is(err, errGhosttyTabUnknown) {
		return InspectResult{Status: InspectUnknown, Evidence: err.Error(), ActionRequired: true, ghosttyTabMissing: true}, nil
	}
	if err != nil {
		return InspectResult{}, err
	}
	if !sameStringSet(live, want) {
		return InspectResult{Status: InspectUnknown, Evidence: "ghostty window exists but terminal inventory differs from binding", ActionRequired: true, MissingSeats: ghosttyMissingSeats(binding, live), ghosttyUnbound: ghosttyIDsNotIn(live, want)}, nil
	}
	return InspectResult{Status: InspectPresent, Evidence: "ghostty window and terminal inventory match"}, nil
}

// ghosttyMissingSeats distinguishes a strict-subset live inventory from every
// other mismatch. It runs after Inspect has validated the binding context and
// nonce, so foreign surfaces and unreadable or ambiguous states cannot acquire
// a seat-recovery remedy.
func ghosttyMissingSeats(binding BindingRecord, live []string) []GhosttySeatEvidence {
	// Empty and repeated inventories are indeterminate: a window may have
	// closed between enumeration and inspection, or Ghostty may have repeated
	// an id. Neither proves a unique strict subset of live bound seats.
	if len(live) == 0 {
		return nil
	}
	liveSet := make(map[string]bool, len(live))
	for _, id := range live {
		if liveSet[id] {
			return nil
		}
		liveSet[id] = true
	}
	bound := make(map[string]string)
	boundHandles := make(map[string]bool)
	for _, resource := range binding.Resources.Resources {
		if resource.Agent == "" {
			continue
		}
		id, err := parseGhosttyTerminalResource(resource.OpaqueID)
		if err != nil {
			return nil
		}
		if _, duplicateID := bound[id]; duplicateID || boundHandles[resource.Agent] {
			return nil
		}
		bound[id] = resource.Agent
		boundHandles[resource.Agent] = true
	}
	for id := range liveSet {
		if _, ok := bound[id]; !ok {
			return nil
		}
	}
	windowID, _, err := parseGhosttyWindowResource(binding)
	if err != nil {
		return nil
	}
	missing := make([]GhosttySeatEvidence, 0)
	for id, handle := range bound {
		if !liveSet[id] {
			missing = append(missing, GhosttySeatEvidence{Handle: handle, TabGroup: windowID})
		}
	}
	slices.SortFunc(missing, func(a, b GhosttySeatEvidence) int {
		if cmp := strings.Compare(a.Handle, b.Handle); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.TabGroup, b.TabGroup)
	})
	return missing
}

// ghosttyMissingSeatRemedy formats the human and JSON remedy from a validated
// inspection result. It never observes or mutates the terminal.
func ghosttyMissingSeatRemedy(missing []GhosttySeatEvidence, project, session string) string {
	if len(missing) == 0 {
		return ""
	}
	handles := make([]string, len(missing))
	for i, seat := range missing {
		handles[i] = seat.Handle
	}
	return "missing seat(s) " + strings.Join(handles, ", ") + " in Ghostty window " + missing[0].TabGroup + "; " + ghosttyRecreateTabRemedy(project, session)
}

func relaunchCommand(project, session, launcher string) string {
	command := "cd " + shellQuote(project) + " && amq launch --session " + shellQuote(session)
	if launcher != "" {
		command += " --launcher " + shellQuote(launcher)
	}
	return command
}

func ghosttyRecreateTabRemedy(project, session string) string {
	return "let surviving seats finish their turns, close this team's tab, then run " + relaunchCommand(project, session, LauncherGhostty) + " from a separate terminal to recreate the fleet with saved conversations"
}

func ghosttyRestoreMovedLayoutRemedy(windowID string) string {
	return "move this team's tab or moved terminal back into Ghostty window " + windowID + ", then run the same command again"
}

func ghosttyMissingTabRemedy(project, session string) string {
	return "let surviving seats finish their turns, close this team's terminals by hand, then run " + relaunchCommand(project, session, LauncherGhostty)
}

func ghosttyOrphanRemedy(journal LaunchJournal, root string) string {
	target := "the untitled team tab created by the interrupted launch"
	if saved := cmp.Or(journal.Binding, journal.CandidateBinding); saved != nil {
		if windowID, _, _ := parseGhosttyWindowResource(*saved); windowID != "" {
			target = "the untitled team tab in Ghostty window " + windowID
		}
	}
	return "close " + target + ", then run amq cleanup --launch-journal --root " + shellQuote(root)
}

func noSavedConversationRemedy(handles []string, project, session, launcher string) string {
	joined := strings.Join(handles, ", ")
	command := relaunchCommand(project, session, launcher) + " --allow-fresh-fallback"
	container := "this session's window"
	if launcher == LauncherGhostty {
		container = "this team's tab"
	}
	return "seat(s) " + joined + " have no saved conversation to resume; if " + container + " is open, let the other seats finish their turns and close it; then run " + command + " from a separate terminal: saved seats resume and " + joined + " start a new conversation"
}

func setNoSavedConversationResultRemedy(result *ReconcileResult, project, session, launcher string, recoverExited bool) {
	if result.AggregateCode != 6 || result.Remedy != "" {
		return
	}
	handles := staleConversationHandles(result.Agents)
	if len(handles) == 0 {
		return
	}
	if recoverExited {
		result.Remedy = seatReplaceRecoveryRemedies(session, handles)
		return
	}
	result.Remedy = noSavedConversationRemedy(handles, project, session, launcher)
}

func staleConversationHandles(agents []AgentReconcileResult) []string {
	var handles []string
	for _, agent := range agents {
		if agent.Reason == ReasonStaleConversation {
			handles = append(handles, agent.Handle)
		}
	}
	return handles
}

func (b *GhosttyBackend) validateBindingContext(binding BindingRecord) error {
	return checkBindingContext(binding, LauncherGhostty, ghosttyProfile(), b.hostname,
		func() string { return b.Detect().InstanceIdentity }, "ghostty AppleScript is unreachable")
}

func (b *GhosttyBackend) waitHealthy(parent context.Context, terminalIDs []string) error {
	timeout, poll := b.healthBudget()
	deadline := time.Now().Add(timeout)
	for {
		ready := true
		var lastErr error
		for _, id := range terminalIDs {
			ctx, cancel := context.WithTimeout(parent, backendCommandTimeout)
			raw, err := b.run(ctx, "terminal-count", id)
			cancel()
			if err != nil {
				lastErr = err
				ready = false
				break
			}
			count, err := strconv.Atoi(strings.TrimSpace(raw))
			if err != nil || count != 1 {
				ready = false
				if err != nil {
					lastErr = err
				}
				break
			}
		}
		if ready {
			return nil
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return fmt.Errorf("ghostty surface readiness timed out: %w", lastErr)
			}
			return fmt.Errorf("ghostty surface readiness timed out before sending commands")
		}
		if err := b.doSleep(parent, poll); err != nil {
			return err
		}
	}
}

// ghosttyRunning reports whether Ghostty runs. It reads the process list, so
// it never starts Ghostty. macOS starts a Ghostty that does not run for any
// AppleScript addressed to it by name, so each read below checks this first:
// with no Ghostty there are no windows or terminals to read.
func (b *GhosttyBackend) ghosttyRunning(ctx context.Context) (bool, error) {
	if b.seenRunning.Load() {
		return true, nil
	}
	raw, err := b.run(ctx, "app-running")
	if err != nil {
		return false, fmt.Errorf("check that Ghostty runs: %w", err)
	}
	running, err := strconv.ParseBool(raw)
	if running {
		b.seenRunning.Store(true)
	}
	return running, err
}

const (
	ghosttyHiddenEvidence = "ghostty process list is empty, but the saved ghostty process still runs"
	// ghosttyStartTolerance, in seconds, covers the gap between the app's
	// launch date in a saved generation and the kernel's start time.
	ghosttyStartTolerance = 1.0
	ghosttyHiddenRemedy   = "AMQ cannot see Ghostty in the list of running apps, but the saved Ghostty process still runs; run the launch from a terminal in the desktop session"
)

// savedGhosttyHidden reports that the process check saw no Ghostty while the
// process of the saved generation still runs: the same pid, started at the
// same time. The process lookup can return an empty list when macOS blocks
// it, so a live window can look absent. A live pid alone does not prove the
// same process, because macOS reuses pids, most often after a reboot.
func (b *GhosttyBackend) savedGhosttyHidden(generation string) bool {
	pid, start, _ := strings.Cut(generation, ":")
	n, err := strconv.Atoi(pid)
	if err != nil || b.seenRunning.Load() {
		return false
	}
	saved, savedErr := strconv.ParseFloat(start, 64)
	live, liveErr := strconv.ParseFloat(b.processStart(n), 64)
	return savedErr == nil && liveErr == nil && math.Abs(live-saved) < ghosttyStartTolerance
}

// startGhostty starts a stopped Ghostty and waits until its process runs and
// it answers a script by name, then checks the version of the copy that runs.
// AppleScript answers `get version` itself and starts no app, so the start is
// an explicit launch. A cold start can take longer than one command's limit,
// so the launch and the wait share the create limit (backendCreateTimeout, 30 s).
func (b *GhosttyBackend) startGhostty() error {
	ctx, cancel := b.createCallContext()
	defer cancel()
	if _, err := b.run(ctx, "launch"); err != nil {
		return err
	}
	_, poll := b.healthBudget()
	for {
		raw, err := b.run(ctx, "app-version")
		if err != nil {
			return err
		}
		if running, version, _ := strings.Cut(raw, " "); running == "true" {
			if !supportedGhosttyVersion(version) {
				return fmt.Errorf("version %q is outside %s", strings.TrimSpace(version), ghosttyProfileVersionRange)
			}
			// The process shows before the app answers a script by name.
			if _, err = b.run(ctx, "list-windows"); err == nil {
				b.seenRunning.Store(true)
				return nil
			}
		}
		if sleepErr := b.doSleep(ctx, poll); sleepErr != nil {
			return fmt.Errorf("ghostty did not start: %w", cmp.Or(err, sleepErr))
		}
	}
}

func (b *GhosttyBackend) listWindowIDs(ctx context.Context) ([]string, error) {
	if running, err := b.ghosttyRunning(ctx); err != nil || !running {
		return nil, err
	}
	raw, err := b.run(ctx, "list-windows")
	if err != nil {
		return nil, fmt.Errorf("list ghostty windows: %w", err)
	}
	return splitGhosttyIDs(raw), nil
}

func (b *GhosttyBackend) bindingTerminals(ctx context.Context, binding BindingRecord) ([]string, error) {
	windowID, _, err := parseGhosttyWindowResource(binding)
	if err != nil {
		return nil, err
	}
	tabID, err := ghosttyTabResource(binding)
	if err != nil {
		return nil, err
	}
	ids, err := b.tabTerminals(ctx, windowID, tabID)
	if !errors.Is(err, errGhosttyTabMissing) {
		return ids, err
	}
	live, liveErr := b.countLiveTerminals(ctx, ghosttyBoundTerminals(binding))
	if liveErr != nil {
		return nil, liveErr
	}
	if live == 0 {
		return nil, errGhosttyTabAbsent
	}
	return nil, fmt.Errorf("%d %w", live, errGhosttyTabUnknown)
}

func (b *GhosttyBackend) tabTerminals(ctx context.Context, windowID, tabID string) ([]string, error) {
	if running, err := b.ghosttyRunning(ctx); err != nil || !running {
		return nil, err
	}
	raw, err := b.run(ctx, "tab-terminals", windowID, tabID)
	if err != nil {
		return nil, fmt.Errorf("list ghostty tab terminals: %w", err)
	}
	if strings.TrimSpace(raw) == ghosttyTabMissingAnswer {
		return nil, errGhosttyTabMissing
	}
	return normalizeGhosttyTerminalIDs(raw, "tab")
}

func normalizeGhosttyTerminalIDs(raw, container string) ([]string, error) {
	ids := splitGhosttyIDs(raw)
	for i, id := range ids {
		normalized, err := normalizeGhosttyUUID(id)
		if err != nil {
			return nil, fmt.Errorf("ghostty %s terminal: %w", container, err)
		}
		ids[i] = normalized
	}
	return ids, nil
}

func (b *GhosttyBackend) countLiveTerminals(ctx context.Context, ids []string) (int, error) {
	if running, err := b.ghosttyRunning(ctx); err != nil || !running {
		return 0, err
	}
	live := 0
	for _, id := range ids {
		raw, err := b.run(ctx, "terminal-count", id)
		if err != nil {
			return 0, err
		}
		count, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return 0, err
		}
		if count < 0 {
			return 0, fmt.Errorf("negative Ghostty terminal count for %s", id)
		}
		if count > 0 {
			live++
		}
	}
	return live, nil
}

func (b *GhosttyBackend) runCommand(ctx context.Context, args ...string) (string, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, backendCommandTimeout)
		defer cancel()
	}
	if len(args) == 0 {
		return "", fmt.Errorf("ghostty op is required")
	}
	if args[0] == "terminal-processes" {
		if len(args) != 2 || args[1] == "" {
			return "", fmt.Errorf("terminal-processes requires a tty")
		}
		output, err := exec.CommandContext(ctx, "/bin/ps", "-t", args[1], "-o", "pid=,ppid=,pgid=,tpgid=,comm=").Output()
		if err != nil {
			return string(output), fmt.Errorf("read terminal process table: %w", err)
		}
		return string(output), nil
	}
	if runtime.GOOS != "darwin" {
		return "", fmt.Errorf("ghostty backend requires macOS")
	}
	if args[0] == "process-tty" {
		if len(args) != 2 {
			return "", fmt.Errorf("process-tty requires a holder PID")
		}
		output, err := exec.CommandContext(ctx, "/bin/ps", "-p", args[1], "-o", "tty=").Output()
		if err != nil {
			return "", fmt.Errorf("read holder controlling terminal: %w", err)
		}
		return strings.TrimSpace(string(output)), nil
	}
	if slices.Contains(ghosttyProcessOps, args[0]) {
		output, err := exec.CommandContext(ctx, "osascript", append([]string{"-l", "JavaScript", "-e", GhosttyProcessScript}, args...)...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("ghostty %s: %w: %s", args[0], err, strings.TrimSpace(string(output)))
		}
		return strings.TrimSpace(string(output)), nil
	}
	script, err := ghosttyScript(args[0])
	if err != nil {
		return "", err
	}
	cmdArgs := append([]string{"-e", script}, args[1:]...)
	cmd := exec.CommandContext(ctx, "osascript", cmdArgs...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("osascript %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func ghosttyScript(op string) (string, error) {
	switch op {
	case "launch":
		return `tell application "Ghostty" to launch`, nil
	case "new-tab":
		return `
on run argv
	set cwd to item 1 of argv
	tell application "Ghostty"
		set cfg to new surface configuration
		set initial working directory of cfg to cwd
		set makeWindow to false
		set win to missing value
		try
			set win to front window
		on error errMsg number errNum
			if (count of windows) is 0 then
				set makeWindow to true
			else
				error errMsg number errNum
			end if
		end try
		if win is missing value then set makeWindow to true
		if makeWindow then
			set win to new window with configuration cfg
			set newTab to selected tab of win
			set surface to "window"
		else
			set newTab to new tab in win with configuration cfg
			set surface to "tab"
		end if
		set term to terminal 1 of newTab
		return (id of win) & "|" & (id of newTab) & "|" & (id of term) & "|" & surface
	end tell
end run
`, nil
	case "resize-split":
		return `
on run argv
	set targetID to item 1 of argv
	set direction to item 2 of argv
	set amount to item 3 of argv
	tell application "Ghostty"
		set matches to terminals whose id is targetID
		if (count of matches) is not 1 then error "ghostty terminal not unique"
		if direction is not "left" and direction is not "right" then error "invalid split resize direction"
		set accepted to perform action ("resize_split:" & direction & "," & amount) on (item 1 of matches)
		if accepted is not true then error "ghostty resize refused"
		return "ok"
	end tell
end run
`, nil
	case "main-layout":
		return `
on run argv
	tell application "Ghostty"
		repeat with rawID in argv
			set matches to terminals whose id is rawID
			if (count of matches) is not 1 then error "ghostty terminal not unique"
		end repeat
		set matches to terminals whose id is (item 1 of argv)
		set accepted to perform action "equalize_splits" on (item 1 of matches)
		if accepted is not true then error "` + ghosttyEqualizeRefused + `"
		return "ok"
	end tell
end run
`, nil
	case "terminal-tty":
		return `
on run argv
	tell application "Ghostty"
		set matches to terminals whose id is (item 1 of argv)
		if (count of matches) is not 1 then error "ghostty terminal not unique"
		return tty of item 1 of matches
	end tell
end run
`, nil
	case "split":
		return `
on run argv
	set targetID to item 1 of argv
	set cwd to item 2 of argv
	tell application "Ghostty"
		set cfg to new surface configuration
		set initial working directory of cfg to cwd
		set matches to terminals whose id is targetID
		if (count of matches) is not 1 then error "ghostty terminal not unique"
		set dir to "right"
		if (count of argv) is greater than 2 then set dir to item 3 of argv
		if dir is "down" then
			set newTerm to split (item 1 of matches) direction down with configuration cfg
		else
			set newTerm to split (item 1 of matches) direction right with configuration cfg
		end if
		return id of newTerm
	end tell
end run
`, nil
	case "list-windows":
		return `
tell application "Ghostty"
	set ids to {}
	repeat with w in windows
		set end of ids to id of w
	end repeat
	set AppleScript's text item delimiters to ","
	return ids as text
end tell
`, nil
	case "tab-terminals":
		return `
on run argv
	set winID to item 1 of argv
	set tabID to item 2 of argv
	tell application "Ghostty"
		set wins to windows whose id is winID
		if (count of wins) is 0 then return ""
		set found to tabs of (item 1 of wins) whose id is tabID
		if (count of found) is 0 then return "tab-missing"
		set ids to {}
		repeat with t in terminals of (item 1 of found)
			set end of ids to id of t
		end repeat
		set AppleScript's text item delimiters to ","
		return ids as text
	end tell
end run
`, nil
	case "terminal-count":
		return `
on run argv
	tell application "Ghostty"
		return count of (terminals whose id is (item 1 of argv))
	end tell
end run
`, nil
	case "input-text":
		return `
on run argv
	set targetID to item 1 of argv
	set payload to item 2 of argv
	tell application "Ghostty"
		set matches to terminals whose id is targetID
		if (count of matches) is not 1 then error "ghostty terminal not unique"
		input text payload to (item 1 of matches)
	end tell
end run
`, nil
	case "name-overrides":
		return `
on run argv
	set winID to item 1 of argv
	set tabID to item 2 of argv
	set tabTitle to item 3 of argv
	tell application "Ghostty"
		if tabID is not "" then
			set wins to windows whose id is winID
			if (count of wins) is not 1 then error "ghostty window not unique"
			set found to tabs of (item 1 of wins) whose id is tabID
			if (count of found) is not 1 then error "ghostty tab not unique"
			set name override of (item 1 of found) to tabTitle
		end if
		set i to 4
		repeat while i < (count of argv)
			set matches to terminals whose id is (item i of argv)
			if (count of matches) is not 1 then error "ghostty terminal not unique"
			set name override of (item 1 of matches) to (item (i + 1) of argv)
			set i to i + 2
		end repeat
		return "ok"
	end tell
end run
`, nil
	case "send-control-c":
		return `
on run argv
	tell application "Ghostty"
		set matches to terminals whose id is (item 1 of argv)
		if (count of matches) is not 1 then error "ghostty terminal not unique"
		send key "c" modifiers "control" to (item 1 of matches)
	end tell
end run
`, nil
	case "send-key-enter":
		return `
on run argv
	tell application "Ghostty"
		set matches to terminals whose id is (item 1 of argv)
		if (count of matches) is not 1 then error "ghostty terminal not unique"
		send key "enter" to (item 1 of matches)
	end tell
end run
`, nil
	case "focus-terminal":
		return `
on run argv
	tell application "Ghostty"
		set matches to terminals whose id is (item 1 of argv)
		if (count of matches) is not 1 then error "ghostty terminal not unique"
		focus (item 1 of matches)
	end tell
end run
`, nil
	default:
		return "", fmt.Errorf("unknown ghostty op %q", op)
	}
}

func parseGhosttyCreatedWindow(raw string) (string, string, string, bool, error) {
	parts := strings.Split(strings.TrimSpace(raw), "|")
	if len(parts) != 4 {
		return "", "", "", false, fmt.Errorf("ghostty create returned invalid identities %q", strings.TrimSpace(raw))
	}
	windowID, err := parseGhosttyOpaqueID(parts[0])
	if err != nil {
		return "", "", "", false, fmt.Errorf("ghostty window id: %w", err)
	}
	tabID, err := parseGhosttyOpaqueID(parts[1])
	if err != nil {
		return "", "", "", false, fmt.Errorf("ghostty tab id: %w", err)
	}
	terminalID, err := parseGhosttyTerminalID(parts[2])
	if err != nil {
		return "", "", "", false, err
	}
	var newWindow bool
	switch parts[3] {
	case "window":
		newWindow = true
	case "tab":
	default:
		return "", "", "", false, fmt.Errorf("ghostty create returned invalid surface %q", parts[3])
	}
	return windowID, tabID, terminalID, newWindow, nil
}

func parseGhosttyTerminalID(raw string) (string, error) {
	return normalizeGhosttyUUID(strings.TrimSpace(raw))
}

func parseGhosttyOpaqueID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" || strings.Contains(id, "/") || strings.Contains(id, "..") {
		return "", fmt.Errorf("invalid ghostty identity %q", raw)
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return "", fmt.Errorf("invalid ghostty identity %q", raw)
	}
	return id, nil
}

func normalizeGhosttyUUID(raw string) (string, error) {
	id := strings.ToUpper(strings.TrimSpace(raw))
	if !validUUID(id) {
		return "", fmt.Errorf("not a UUID: %q", raw)
	}
	return id, nil
}

func ghosttyBindingResources(windowID, tabID, nonce string, plan Plan, terminalIDs []string) []ResourceIdentity {
	resources := []ResourceIdentity{{OpaqueID: ghosttyWindowPrefix + windowID + ":" + nonce}}
	if tabID != "" {
		resources = append(resources, ResourceIdentity{OpaqueID: ghosttyTabPrefix + tabID})
	}
	for i, agent := range plan.Agents {
		if i < len(terminalIDs) {
			resources = append(resources, ResourceIdentity{OpaqueID: ghosttyTerminalPrefix + terminalIDs[i], Agent: agent.Handle})
		}
	}
	return resources
}

func ghosttyTabResource(binding BindingRecord) (string, error) {
	tabID := ""
	for _, resource := range binding.Resources.Resources {
		raw, ok := strings.CutPrefix(resource.OpaqueID, ghosttyTabPrefix)
		if !ok || resource.Agent != "" {
			continue
		}
		id, err := parseGhosttyOpaqueID(raw)
		if err != nil || tabID != "" {
			return "", fmt.Errorf("binding has no valid unique ghostty tab identity")
		}
		tabID = id
	}
	if tabID == "" {
		return "", fmt.Errorf("binding has no valid unique ghostty tab identity")
	}
	return tabID, nil
}

func parseGhosttyWindowResource(binding BindingRecord) (string, string, error) {
	for _, resource := range binding.Resources.Resources {
		rest, ok := strings.CutPrefix(resource.OpaqueID, ghosttyWindowPrefix)
		if !ok || resource.Agent != "" {
			continue
		}
		windowID, nonce, found := strings.Cut(rest, ":")
		if !found {
			return "", "", fmt.Errorf("binding has no valid ghostty window identity")
		}
		id, err := parseGhosttyOpaqueID(windowID)
		if err != nil || !validUUID(nonce) {
			return "", "", fmt.Errorf("binding has no valid ghostty window identity")
		}
		return id, nonce, nil
	}
	return "", "", fmt.Errorf("binding has no valid ghostty window identity")
}

func ghosttyBoundTerminals(binding BindingRecord) []string {
	var ids []string
	for _, resource := range binding.Resources.Resources {
		if resource.Agent == "" {
			continue
		}
		id, err := parseGhosttyTerminalResource(resource.OpaqueID)
		if err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

func parseGhosttyTerminalResource(opaqueID string) (string, error) {
	id, ok := strings.CutPrefix(opaqueID, ghosttyTerminalPrefix)
	if !ok {
		return "", fmt.Errorf("invalid ghostty terminal identity %q", opaqueID)
	}
	return normalizeGhosttyUUID(id)
}

func firstGhosttyTerminalID(binding BindingRecord) string {
	ids := ghosttyBoundTerminals(binding)
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

func ghosttyJournalTerminals(journal LaunchJournal) ([]string, string, error) {
	binding := journal.Binding
	if binding == nil {
		binding = journal.CandidateBinding
	}
	if binding == nil {
		return nil, "", nil
	}
	windowID, _, err := parseGhosttyWindowResource(*binding)
	if err != nil {
		windowID = ""
	}
	return ghosttyBoundTerminals(*binding), windowID, nil
}

func ghosttyJournalTab(journal LaunchJournal) string {
	binding := journal.Binding
	if binding == nil {
		binding = journal.CandidateBinding
	}
	if binding == nil {
		return ""
	}
	tabID, _ := ghosttyTabResource(*binding)
	return tabID
}

var ghosttyVersionPattern = regexp.MustCompile(`(\d+)\.(\d+)(?:\.(\d+))?`)

func supportedGhosttyVersion(raw string) bool {
	match := ghosttyVersionPattern.FindStringSubmatch(raw)
	if match == nil {
		return false
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	return major == 1 && minor >= 3
}

func splitGhosttyIDs(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	ids := make([]string, 0, len(parts))
	for _, part := range parts {
		if id := strings.TrimSpace(part); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func sameStringSet(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	counts := make(map[string]int, len(left))
	for _, id := range left {
		counts[id]++
	}
	for _, id := range right {
		counts[id]--
		if counts[id] < 0 {
			return false
		}
	}
	return true
}

func (b *GhosttyBackend) rememberGeneration(binding BindingRecord) {
	tabID, _ := ghosttyTabResource(binding)
	windowID, _, _ := parseGhosttyWindowResource(binding)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.generations == nil {
		b.generations = make(map[string]ghosttyGeneration)
	}
	b.generations[binding.LaunchNonce] = ghosttyGeneration{
		windowID: windowID, tabID: tabID, terminals: slices.Clone(ghosttyBoundTerminals(binding)),
	}
}

func (b *GhosttyBackend) forgetGeneration(nonce, windowID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.generations[nonce].windowID == windowID {
		delete(b.generations, nonce)
	}
}

func (b *GhosttyBackend) generationWindow(ctx context.Context, nonce string) (string, error) {
	b.mu.Lock()
	saved := b.generations[nonce]
	b.mu.Unlock()
	if saved.windowID == "" {
		return "", nil
	}
	listed, err := b.listWindowIDs(ctx)
	if err != nil {
		return "", err
	}
	if !slices.Contains(listed, saved.windowID) {
		b.forgetGeneration(nonce, saved.windowID)
		return "", nil
	}
	if saved.tabID != "" {
		_, tabErr := b.tabTerminals(ctx, saved.windowID, saved.tabID)
		if errors.Is(tabErr, errGhosttyTabMissing) {
			live, liveErr := b.countLiveTerminals(ctx, saved.terminals)
			if liveErr != nil {
				return "", liveErr
			}
			if live == 0 {
				b.forgetGeneration(nonce, saved.windowID)
				return "", nil
			}
		} else if tabErr != nil {
			return "", tabErr
		}
	}
	return saved.windowID, nil
}

// ghosttyProcessOps run GhosttyProcessScript, which finds Ghostty by its bundle id
// in the process list. Unlike the ghosttyScript ops, which address the app by
// name, they never start Ghostty.
var ghosttyProcessOps = []string{"app-running", "app-version", "app-generation", "close-terminal"}

// GhosttyProcessScript addresses Apple events to one verified running process.
// Launch and keepalive share this process lookup and generation rule. A read
// verifies the generation after the event; close verifies the saved generation
// before dispatch. Process-list and bundle reads never start Ghostty.
const GhosttyProcessScript = `
ObjC.import('AppKit');
function four(code) {
  return Array.from(code).reduce((value, ch) => value * 256 + ch.charCodeAt(0), 0);
}
function specifier(want, form, selected, parent) {
  const desc = $.NSAppleEventDescriptor;
  const spec = desc.recordDescriptor;
  spec.setDescriptorForKeyword(desc.descriptorWithTypeCode(four(want)), four('want'));
  spec.setDescriptorForKeyword(desc.descriptorWithEnumCode(four(form)), four('form'));
  spec.setDescriptorForKeyword(selected, four('seld'));
  spec.setDescriptorForKeyword(parent, four('from'));
  return spec.coerceToDescriptorType(four('obj '));
}
function property(code, parent) {
  return specifier('prop', 'prop', $.NSAppleEventDescriptor.descriptorWithTypeCode(four(code)), parent);
}
function byID(kind, id, parent) {
  return specifier(kind, 'ID  ', $.NSAppleEventDescriptor.descriptorWithString(id), parent);
}
function idEquals(value) {
  const desc = $.NSAppleEventDescriptor;
  const examined = desc.descriptorWithDescriptorTypeBytesLength(four('exmn'), null, 0);
  const test = desc.recordDescriptor;
  test.setDescriptorForKeyword(desc.descriptorWithEnumCode(four('=   ')), four('relo'));
  test.setDescriptorForKeyword(property('ID  ', examined), four('obj1'));
  test.setDescriptorForKeyword(desc.descriptorWithString(value), four('obj2'));
  return test.coerceToDescriptorType(four('cmpd'));
}
function identity() {
  const apps = $.NSRunningApplication.runningApplicationsWithBundleIdentifier('com.mitchellh.ghostty');
  if (Number(apps.count) === 0) return null;
  if (Number(apps.count) !== 1) throw Error('Ghostty process is ambiguous');
  const app = apps.objectAtIndex(0);
  const pid = Number(app.processIdentifier);
  const started = Number(app.launchDate.timeIntervalSince1970);
  if (!(pid > 0 && started > 0)) throw Error('Ghostty process generation unavailable');
  return {pid: pid, started: started};
}
function requireSameIdentity(before) {
  const after = identity();
  if (!after || after.pid !== before.pid || after.started !== before.started)
    throw Error('Ghostty process generation changed');
}
function read(target, spec, operation) {
  const desc = $.NSAppleEventDescriptor;
  const event = desc.appleEventWithEventClassEventIDTargetDescriptorReturnIDTransactionID(
    four('core'), four(operation || 'getd'), target, -1, 0);
  if (operation === 'cnte') {
    event.setParamDescriptorForKeyword(desc.descriptorWithTypeCode(four(spec.kind)), four('kocl'));
    event.setParamDescriptorForKeyword(spec.filter || desc.nullDescriptor, four('----'));
  } else {
    event.setParamDescriptorForKeyword(spec, four('----'));
  }
  const error = Ref();
  const reply = event.sendEventWithOptionsTimeoutError(3, 4, error);
  if (!reply || reply.isNil()) throw Error('Ghostty read failed');
  const errn = reply.paramDescriptorForKeyword(four('errn'));
  if (errn && !errn.isNil() && Number(errn.int32Value) !== 0)
    throw Error('Ghostty read failed with Apple event error ' + Number(errn.int32Value));
  const value = reply.paramDescriptorForKeyword(four('----'));
  if (!value || value.isNil()) throw Error('Ghostty read returned no value');
  return value;
}
function run(argv) {
  const bundleID = 'com.mitchellh.ghostty';
  const apps = $.NSRunningApplication.runningApplicationsWithBundleIdentifier(bundleID);
  const running = Number(apps.count) > 0;
  if (argv[0] === 'app-running') return String(running);
  if (argv[0] === 'app-version') {
    const url = running ? apps.objectAtIndex(0).bundleURL : $.NSWorkspace.sharedWorkspace.URLForApplicationWithBundleIdentifier(bundleID);
    if (url.isNil()) throw Error('Ghostty is not installed');
    return running + ' ' + ObjC.unwrap($.NSBundle.bundleWithURL(url).objectForInfoDictionaryKey('CFBundleShortVersionString'));
  }
  const before = identity();
  const desc = $.NSAppleEventDescriptor;
  if (argv[0] === 'discover' || argv[0] === 'probe') {
    if (!before) return 'false';
    const target = desc.descriptorWithProcessIdentifier(before.pid);
    if (argv[0] === 'discover') {
      const root = desc.nullDescriptor;
      const window = property('GFWn', root);
      const tab = property('GWsT', window);
      const terminal = property('GTfT', tab);
      const value = read(target, property('ID  ', terminal));
      requireSameIdentity(before);
      return ObjC.unwrap(value.stringValue);
    }
    const wanted = String(argv[1]).toUpperCase();
    const filter = specifier('Gtrm', 'test', idEquals(wanted), desc.nullDescriptor);
    const countValue = read(target, {kind: 'cobj', filter: filter}, 'cnte');
    requireSameIdentity(before);
    const matches = Number(countValue.int32Value);
    if (matches === 1) return 'ok';
    if (matches === 0) throw Error('no Ghostty terminal with id: ' + wanted);
    throw Error('ambiguous Ghostty terminal id: ' + wanted);
  }
  if (!before) throw Error('Ghostty process is missing or ambiguous');
  const generation = before.pid + ':' + before.started;
  if (argv[0] === 'app-generation') return generation;
  if (argv[3] !== generation) throw Error('Ghostty process generation changed');
  const target = desc.descriptorWithProcessIdentifier(before.pid);
  const event = desc.appleEventWithEventClassEventIDTargetDescriptorReturnIDTransactionID(
    four('Ghst'), four('Clos'), target, -1, 0);
  const window = byID('Gwnd', argv[2], desc.nullDescriptor);
  event.setParamDescriptorForKeyword(byID('Gtrm', argv[1], window), four('----'));
  const error = Ref();
  const reply = event.sendEventWithOptionsTimeoutError(3, 4, error);
  if (!reply || reply.isNil() || Number(reply.paramDescriptorForKeyword(four('errn')).int32Value || 0) !== 0)
    throw Error('Ghostty did not confirm the terminal close');
  return 'closed';
}
`
