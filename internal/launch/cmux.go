package launch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	cmuxProfileVersion      = 1
	cmuxProfileVersionRange = ">=0.64.3 <1.0"
	cmuxWorkspacePrefix     = "cmux:v1:workspace:"
	cmuxWindowPrefix        = "cmux:v1:window:"
	cmuxSurfacePrefix       = "cmux:v1:surface:"
	cmuxInstancePrefix      = "cmux-socket:"
	cmuxProtocolVersion     = 2
)

// CmuxBackend manages one cmux workspace per AMQ project/session generation.
type CmuxBackend struct {
	backendTiming
	binary     string
	run        func(context.Context, ...string) (string, error)
	hostname   func() (string, error)
	generation func(string) (string, error)
	cli        CmuxLocator
}

func NewCmuxBackend(binary string) *CmuxBackend {
	b := &CmuxBackend{binary: strings.TrimSpace(binary), hostname: os.Hostname, generation: cmuxSocketGeneration}
	b.run = b.runCommand
	return b
}

func cmuxProfile() Profile {
	return Profile{
		Backend: LauncherCMux, Platform: "darwin",
		VersionRange: cmuxProfileVersionRange, Version: cmuxProfileVersion,
		Capabilities: []Capability{CapCreate, CapInspect, CapClose, CapFocus, CapReclaim},
	}
}

func (b *CmuxBackend) Detect() DetectResult {
	profile := cmuxProfile()
	result := DetectResult{Profile: profile}
	if _, err := b.resolveExecutable(); err != nil {
		return result
	}
	probe := func(args ...string) (string, error) {
		ctx, cancel := b.commandCallContext()
		defer cancel()
		return b.run(ctx, args...)
	}
	if _, err := probe("ping"); err != nil {
		return result
	}
	raw, err := probe("--json", "capabilities")
	if err != nil {
		cmuxUnsupported(&result, "cmux capabilities: "+err.Error())
		return result
	}
	caps, err := parseCmuxCapabilities(raw)
	if err != nil {
		cmuxUnsupported(&result, err.Error())
		return result
	}
	host, err := b.hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		cmuxUnsupported(&result, "cmux host identity is unavailable")
		return result
	}
	socket, err := canonicalCmuxSocket(caps.SocketPath)
	if err != nil {
		cmuxUnsupported(&result, "cmux socket_path: "+err.Error())
		return result
	}
	hostID := currentHostIdentity(host)
	result.HostIdentity = hostID.identity()
	result.machine, result.hostname = hostID.machine, hostID.hostname
	result.InstanceIdentity = cmuxInstancePrefix + socket
	if !caps.ProtocolIsInt {
		cmuxUnsupported(&result, "cmux capabilities.version must be protocol integer 2")
		return result
	}
	if caps.ProtocolVersion != cmuxProtocolVersion {
		cmuxUnsupported(&result, fmt.Sprintf("cmux protocol version %d is unsupported (want %d)", caps.ProtocolVersion, cmuxProtocolVersion))
		return result
	}
	verRaw, err := probe("version")
	if err != nil {
		cmuxUnsupported(&result, "cmux version: "+err.Error())
		return result
	}
	appVersion, err := parseCmuxCLIVersion(verRaw)
	if err != nil {
		cmuxUnsupported(&result, err.Error())
		return result
	}
	if !supportedCmuxVersion(appVersion) {
		cmuxUnsupported(&result, fmt.Sprintf("cmux version %q is outside %s", appVersion, cmuxProfileVersionRange))
		return result
	}
	result.Available = true
	result.Effective = append([]Capability(nil), profile.Capabilities...)
	return result
}

func cmuxUnsupported(result *DetectResult, reason string) {
	for _, cap := range result.Profile.Capabilities {
		result.Degradations = append(result.Degradations, Degradation{Capability: cap, Reason: reason})
	}
}

func (b *CmuxBackend) Create(req CreateRequest) (CreateResult, error) {
	if req.JoinBinding != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: placementError(PlacementUnsupportedReason)}
	}
	preview, err := resolveCreatePlacement(LauncherCMux, req)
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
		return CreateResult{}, &DefinitePreCreateError{Err: fmt.Errorf("cmux %s is unavailable", cmuxProfileVersionRange)}
	}
	socket := strings.TrimPrefix(detect.InstanceIdentity, cmuxInstancePrefix)
	generation, err := b.generation(socket)
	if err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: fmt.Errorf("verify cmux server generation: %w", err)}
	}
	nonce := req.Plan.Agents[0].LaunchNonce
	name, err := cmuxWorkspaceName(req.ProjectRoot, req.Session, nonce)
	if err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	inspectCtx, inspectCancel := b.inspectCallContext()
	before, err := b.listWorkspaceRecords(inspectCtx)
	inspectCancel()
	if err != nil {
		return CreateResult{}, err
	}
	previousSelected := cmuxSelectedWorkspaceID(before)
	var workspaceID string
	defer func() {
		b.restoreSelectedWorkspace(previousSelected, workspaceID)
	}()
	if countNamedCmuxWorkspaces(before, name) > 0 {
		return CreateResult{}, fmt.Errorf("cmux workspace %q already exists; journal recovery must classify it", name)
	}

	createCtx, createCancel := b.createCallContext()
	createRaw, err := b.runJSON(createCtx, "new-workspace", "--name", name, "--cwd", req.ProjectRoot, "--focus", "false")
	createCancel()
	if err != nil {
		return CreateResult{}, b.reconcileCreateFailure("", false, fmt.Errorf("create cmux workspace: %w", err))
	}
	if err := parseCmuxOKWorkspaceAck(createRaw); err != nil {
		return CreateResult{}, b.reconcileCreateFailure("", false, err)
	}
	resolveCtx, resolveCancel := b.inspectCallContext()
	createdWS, err := b.uniqueWorkspaceByName(resolveCtx, name)
	resolveCancel()
	if err != nil {
		return CreateResult{}, b.reconcileCreateFailure("", false, err)
	}
	workspaceID = createdWS.ID
	windowID := createdWS.WindowID
	surfaceCtx, surfaceCancel := b.inspectCallContext()
	firstSurfaces, err := b.workspaceSurfaces(surfaceCtx, workspaceID)
	surfaceCancel()
	if err != nil {
		return CreateResult{}, b.reconcileCreateFailure(workspaceID, false, err)
	}
	if len(firstSurfaces) != 1 {
		return CreateResult{}, b.reconcileCreateFailure(workspaceID, false, fmt.Errorf("cmux workspace created %d surfaces, want 1", len(firstSurfaces)))
	}
	surfaceIDs := []string{firstSurfaces[0]}
	for i, agent := range req.Plan.Agents[1:] {
		if err := b.staggerPlacement(preview, i+1); err != nil {
			return CreateResult{}, err
		}
		splitCtx, splitCancel := b.createCallContext()
		splitRaw, splitErr := b.runJSON(splitCtx, "new-split", paneSplitDirection(preview.Effective.Layout), "--workspace", workspaceID, "--surface", surfaceIDs[len(surfaceIDs)-1], "--focus", "false")
		splitCancel()
		if splitErr != nil {
			return CreateResult{}, b.reconcileCreateFailure(workspaceID, false, fmt.Errorf("create cmux split for %s: %w", agent.Handle, splitErr))
		}
		surfaceID, splitErr := parseCmuxSplitSurface(splitRaw)
		if splitErr != nil {
			return CreateResult{}, b.reconcileCreateFailure(workspaceID, false, fmt.Errorf("cmux split for %s: %w", agent.Handle, splitErr))
		}
		surfaceIDs = append(surfaceIDs, surfaceID)
	}
	if _, err := b.waitHealthy(context.Background(), workspaceID, len(surfaceIDs)); err != nil {
		return CreateResult{}, b.reconcileCreateFailure(workspaceID, false, err)
	}
	for i, agent := range req.Plan.Agents {
		line := agentCommand(req, agent)
		sendCtx, sendCancel := b.inspectCallContext()
		_, err := b.run(sendCtx, "send", "--workspace", workspaceID, "--surface", surfaceIDs[i], "--", line)
		sendCancel()
		if err != nil {
			return CreateResult{}, b.reconcileCreateFailure(workspaceID, true, fmt.Errorf("send cmux command for %s: %w", agent.Handle, err))
		}
		enterCtx, enterCancel := b.inspectCallContext()
		_, err = b.run(enterCtx, "send-key", "--workspace", workspaceID, "--surface", surfaceIDs[i], "enter")
		enterCancel()
		if err != nil {
			return CreateResult{}, b.reconcileCreateFailure(workspaceID, true, fmt.Errorf("submit cmux command for %s: %w", agent.Handle, err))
		}
	}
	resources := cmuxBindingResources(workspaceID, windowID, nonce, req.Plan, surfaceIDs)
	live, err := b.generation(socket)
	if err := verifyCloseGeneration(generation, live, err); err != nil {
		return CreateResult{}, err
	}
	resources = append(resources, ResourceIdentity{OpaqueID: closeGenerationPrefix + generation})
	if issues := agentInventoryIssues(resources, req.Plan); len(issues) != 0 {
		return CreateResult{}, fmt.Errorf("created cmux inventory differs from plan: %s", strings.Join(issues, ","))
	}
	binding := BindingRecord{
		Version: BindingVersion, Backend: LauncherCMux, HostIdentity: detect.HostIdentity,
		InstanceIdentity: detect.InstanceIdentity, Profile: detect.Profile.Identity(),
		LaunchNonce: nonce,
		Resources:   ResourceIdentitySet{Version: ResourceSetVersion, Resources: resources},
		Placement:   preview,
	}
	if err := binding.Validate(); err != nil {
		return CreateResult{}, err
	}
	return CreateResult{Outcome: OutcomeCreated, Profile: binding.Profile, Binding: binding}, nil
}

func (b *CmuxBackend) orphanCallContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), backendCreateTimeout)
}

func (b *CmuxBackend) restoreSelectedWorkspace(previousSelected, skipID string) {
	if previousSelected == "" || previousSelected == skipID {
		return
	}
	ctx, cancel := b.inspectCallContext()
	defer cancel()
	records, err := b.listWorkspaceRecords(ctx)
	if err != nil {
		return
	}
	if !slices.Contains(cmuxWorkspaceIDs(records), previousSelected) {
		return
	}
	if cmuxSelectedWorkspaceID(records) == previousSelected {
		return
	}
	_, _ = b.run(ctx, "select-workspace", "--workspace", previousSelected)
}

func (b *CmuxBackend) reconcileCreateFailure(knownWorkspaceID string, inputSent bool, cause error) error {
	if inputSent {
		return cause
	}
	if knownWorkspaceID == "" {
		return fmt.Errorf("%w (cmux workspace ownership unknown, never guessed)", cause)
	}
	ctx, cancel := b.orphanCallContext()
	defer cancel()
	records, err := b.listWorkspaceRecords(ctx)
	if err != nil {
		return fmt.Errorf("%w (orphan workspace reconciliation failed: %v)", cause, err)
	}
	id := strings.ToLower(knownWorkspaceID)
	if !slices.Contains(cmuxWorkspaceIDs(records), id) {
		return fmt.Errorf("%w (acknowledged cmux workspace %s is absent)", cause, id)
	}
	if _, closeErr := b.run(ctx, "close-workspace", "--workspace", id); closeErr != nil {
		return fmt.Errorf("%w (close orphan %s: %v)", cause, id, closeErr)
	}
	return fmt.Errorf("%w (closed orphan cmux workspace %s)", cause, id)
}

func (b *CmuxBackend) Inspect(req InspectRequest) (InspectResult, error) {
	return inspectBinding(req.Binding, b.inspect)
}

func (b *CmuxBackend) Close(req CloseRequest) (CloseResult, error) {
	binding := req.Binding
	ids := cmuxOwnedSurfaceIDs(binding)
	refused := CloseResult{Outcome: OutcomeActionRequired, NotAttempted: ids}
	if err := binding.Validate(); err != nil {
		refused.Reason = err.Error()
		return refused, nil
	}
	if err := b.validateBindingContext(binding); err != nil {
		refused.Reason = err.Error()
		return refused, nil
	}
	workspace, nonce, err := parseCmuxWorkspaceResource(binding)
	if err != nil || nonce != binding.LaunchNonce || len(ids) != boundAgentCount(binding.Resources.Resources) {
		refused.Reason = "invalid cmux workspace or surface identity"
		return refused, nil
	}
	socket := strings.TrimPrefix(binding.InstanceIdentity, cmuxInstancePrefix)
	// A private link holds the original socket vnode through every CLI call.
	// Rebinding the public path cannot redirect a close to a replacement server.
	pinned := socket
	if req.vacant == nil || !req.vacant.preview {
		dir, err := os.MkdirTemp("/tmp", "amq-cmux-")
		if err != nil {
			refused.Reason = err.Error()
			return refused, nil
		}
		defer func() { _ = os.RemoveAll(dir) }()
		pinned = filepath.Join(dir, "s")
		if err := os.Link(socket, pinned); err != nil {
			refused.Reason = fmt.Sprintf("pin cmux socket: %v", err)
			return refused, nil
		}
	}
	generation := closeGeneration(binding)
	verify := func(path string) error {
		live, err := b.generation(path)
		return verifyCloseGeneration(generation, live, err)
	}
	scoped := *b
	scoped.run = func(ctx context.Context, args ...string) (string, error) {
		return b.run(ctx, append([]string{"--socket", pinned}, args...)...)
	}
	return ownedTerminalClose{
		vacant:  req.vacant,
		backend: "cmux", terminal: "surface", owned: ids,
		inspect: func(ctx context.Context) (InspectResult, error) {
			if err := verify(pinned); err != nil {
				return InspectResult{}, err
			}
			if req.vacant != nil {
				if err := scoped.verifySurfacesAbsent(ctx, ids); err != nil {
					return InspectResult{}, fmt.Errorf("exit the bound cmux surfaces and retry: %w", err)
				}
				return InspectResult{Status: InspectAbsent}, nil
			}
			return scoped.inspect(ctx, binding)
		},
		closeTerminal: func(ctx context.Context, id string) error {
			if err := verify(pinned); err != nil {
				return fmt.Errorf("%w: %v", errCloseRefused, err)
			}
			_, err := scoped.run(ctx, "close-surface", "--workspace", workspace, "--surface", id)
			return err
		},
		verifyAbsent: func(ctx context.Context, ids []string) error {
			if err := scoped.verifySurfacesAbsent(ctx, ids); err != nil {
				return err
			}
			return verify(socket)
		},
	}.run(), nil
}

func (b *CmuxBackend) Focus(req FocusRequest) (FocusResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	inspection, err := b.inspect(ctx, req.Binding)
	if err != nil || inspection.Status != InspectPresent {
		if err != nil {
			return FocusResult{}, err
		}
		return FocusResult{Outcome: OutcomeActionRequired, Reason: inspection.Evidence}, nil
	}
	workspaceID, _, err := parseCmuxWorkspaceResource(req.Binding)
	if err != nil {
		return FocusResult{}, err
	}
	if _, err := b.run(ctx, "select-workspace", "--workspace", workspaceID); err != nil {
		return FocusResult{}, err
	}
	if windowID := cmuxWindowID(req.Binding); windowID != "" {
		if _, err := b.run(ctx, "focus-window", "--window", windowID); err != nil {
			return FocusResult{}, err
		}
	}
	return FocusResult{Outcome: OutcomeAttached}, nil
}

func (b *CmuxBackend) Reclaim(req ReclaimRequest) (ReclaimResult, error) {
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
	name, err := cmuxWorkspaceName(req.Journal.ProjectIdentity, req.Journal.Session, req.Journal.LaunchNonce)
	if err != nil {
		return ReclaimResult{}, err
	}
	matches, err := b.namedWorkspaces(ctx, name)
	if err != nil {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: err.Error()}, nil
	}
	if req.Journal.Phase == JournalIntent {
		if len(matches) == 0 {
			return ReclaimResult{Status: ReclaimAbsent, Evidence: "deterministic cmux workspace is absent"}, nil
		}
		return ReclaimResult{Status: ReclaimForeign, Evidence: "journal intent must not adopt a same-name cmux workspace"}, nil
	}
	if len(matches) == 0 {
		return ReclaimResult{Status: ReclaimAbsent, Evidence: "deterministic cmux workspace is absent"}, nil
	}
	if len(matches) != 1 {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: fmt.Sprintf("ambiguous cmux workspaces named %q", name)}, nil
	}
	workspace := matches[0]
	if workspace.WindowID == "" {
		return ReclaimResult{Status: ReclaimIncomplete, Evidence: "cmux workspace has no window identity"}, nil
	}
	surfaceIDs, err := b.workspaceSurfaces(ctx, workspace.ID)
	if err != nil {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: err.Error()}, nil
	}
	resources := cmuxBindingResources(workspace.ID, workspace.WindowID, req.Journal.LaunchNonce, req.Journal.Plan, surfaceIDs)
	resources = withJournalGeneration(resources, req.Journal)
	issues := agentInventoryIssues(resources, req.Journal.Plan)
	if len(issues) != 0 {
		return ReclaimResult{
			Status: ReclaimIncomplete, Evidence: "cmux workspace inventory differs from plan: " + strings.Join(issues, ","),
			Resources: resources,
		}, nil
	}
	detect := b.Detect()
	binding := BindingRecord{
		Version: BindingVersion, Backend: LauncherCMux, HostIdentity: req.Journal.HostIdentity,
		InstanceIdentity: req.Journal.InstanceIdentity, Profile: req.Journal.Profile,
		LaunchNonce: req.Journal.LaunchNonce,
		Resources:   ResourceIdentitySet{Version: ResourceSetVersion, Resources: resources},
		Placement:   req.Journal.Placement,
	}
	if !detect.Available || compareHostIdentity(binding.HostIdentity, detect.hostIdentity()) != identityMatch ||
		detect.InstanceIdentity != binding.InstanceIdentity || cmuxProfile().Identity() != binding.Profile {
		return ReclaimResult{Status: ReclaimForeign, Evidence: "cmux runtime identity changed", Resources: resources}, nil
	}
	return ReclaimResult{Status: ReclaimAdoptable, Evidence: "cmux workspace and nonce match the complete journal plan", Resources: resources, Binding: binding}, nil
}

func (b *CmuxBackend) inspect(ctx context.Context, binding BindingRecord) (InspectResult, error) {
	if err := binding.Validate(); err != nil {
		return InspectResult{}, err
	}
	if err := b.validateBindingContext(binding); err != nil {
		return InspectResult{}, err
	}
	workspaceID, nonce, err := parseCmuxWorkspaceResource(binding)
	if err != nil {
		return InspectResult{}, err
	}
	if nonce != binding.LaunchNonce {
		return InspectResult{Status: InspectUnknown, Evidence: "cmux workspace nonce differs from binding", ActionRequired: true}, nil
	}
	listed, err := b.listWorkspaces(ctx)
	if err != nil {
		return InspectResult{}, err
	}
	if !slices.Contains(listed, workspaceID) {
		return InspectResult{Status: InspectAbsent, Evidence: "cmux workspace is absent"}, nil
	}
	live, err := b.workspaceSurfaces(ctx, workspaceID)
	if err != nil {
		return InspectResult{}, err
	}
	want := map[string]string{}
	for _, resource := range binding.Resources.Resources {
		if resource.Agent != "" {
			id, parseErr := parseCmuxSurfaceResource(resource.OpaqueID)
			if parseErr != nil {
				return InspectResult{}, parseErr
			}
			want[id] = resource.Agent
		}
	}
	if len(live) != len(want) {
		return InspectResult{Status: InspectUnknown, Evidence: "cmux resource inventory differs from binding", ActionRequired: true}, nil
	}
	liveSet := map[string]bool{}
	for _, id := range live {
		liveSet[id] = true
	}
	for id := range want {
		if !liveSet[id] {
			return InspectResult{Status: InspectUnknown, Evidence: "cmux resource identity differs from binding", ActionRequired: true}, nil
		}
	}
	return InspectResult{Status: InspectPresent, Evidence: "cmux workspace and surface inventory match"}, nil
}

func (b *CmuxBackend) validateBindingContext(binding BindingRecord) error {
	return checkBindingContext(binding, LauncherCMux, cmuxProfile(), b.hostname,
		func() string { return b.Detect().InstanceIdentity }, "cmux socket is unreachable")
}

func (b *CmuxBackend) waitHealthy(parent context.Context, workspaceID string, want int) (bool, error) {
	timeout, poll := b.healthBudget()
	deadline := time.Now().Add(timeout)
	didSelect := false
	for {
		ctx, cancel := context.WithTimeout(parent, backendCommandTimeout)
		raw, err := b.runJSON(ctx, "surface-health", "--workspace", workspaceID)
		if err == nil {
			ready, needSelect, readyErr := cmuxSurfacesHealthy(raw, want)
			if readyErr != nil {
				cancel()
				return didSelect, readyErr
			}
			if ready {
				cancel()
				return didSelect, nil
			}
			if needSelect && !didSelect {
				if _, selErr := b.run(ctx, "select-workspace", "--workspace", workspaceID); selErr != nil {
					cancel()
					return false, selErr
				}
				didSelect = true
			}
		}
		cancel()
		if time.Now().After(deadline) {
			if err != nil {
				return didSelect, fmt.Errorf("cmux surface readiness timed out: %w", err)
			}
			return didSelect, fmt.Errorf("cmux surface readiness timed out before sending commands")
		}
		if err := b.doSleep(parent, poll); err != nil {
			return didSelect, err
		}
	}
}

func (b *CmuxBackend) workspaceSurfaces(ctx context.Context, workspaceID string) ([]string, error) {
	raw, err := b.runJSON(ctx, "list-panes", "--workspace", workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list cmux panes: %w", err)
	}
	panes, err := parseCmuxPaneIDs(raw)
	if err != nil {
		return nil, err
	}
	if len(panes) == 0 {
		return nil, fmt.Errorf("cmux workspace has no panes")
	}
	var terminals []string
	for _, pane := range panes {
		paneRaw, paneErr := b.runJSON(ctx, "list-pane-surfaces", "--workspace", workspaceID, "--pane", pane)
		if paneErr != nil {
			return nil, fmt.Errorf("list cmux pane surfaces: %w", paneErr)
		}
		ids, paneErr := parseCmuxTerminalSurfaceIDs(paneRaw)
		if paneErr != nil {
			return nil, paneErr
		}
		terminals = append(terminals, ids...)
	}
	if len(terminals) == 0 {
		return nil, fmt.Errorf("cmux workspace has no terminal surfaces")
	}
	return terminals, nil
}

func (b *CmuxBackend) uniqueWorkspaceByName(ctx context.Context, name string) (cmuxListedWorkspace, error) {
	matches, err := b.namedWorkspaces(ctx, name)
	if err != nil {
		return cmuxListedWorkspace{}, err
	}
	switch len(matches) {
	case 0:
		return cmuxListedWorkspace{}, fmt.Errorf("no cmux workspace named %q appeared", name)
	case 1:
		return matches[0], nil
	default:
		ids := make([]string, 0, len(matches))
		for _, workspace := range matches {
			ids = append(ids, strings.ToLower(workspace.ID))
		}
		return cmuxListedWorkspace{}, fmt.Errorf("ambiguous cmux workspaces named %q: %s; unknown, never guessed", name, strings.Join(ids, ","))
	}
}

func (b *CmuxBackend) namedWorkspaces(ctx context.Context, name string) ([]cmuxListedWorkspace, error) {
	records, err := b.listWorkspaceRecords(ctx)
	if err != nil {
		return nil, err
	}
	return namedCmuxWorkspaces(records, name), nil
}

func (b *CmuxBackend) listWorkspaces(ctx context.Context) ([]string, error) {
	records, err := b.listWorkspaceRecords(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(records))
	for _, workspace := range records {
		ids = append(ids, strings.ToLower(workspace.ID))
	}
	return ids, nil
}

func (b *CmuxBackend) listWorkspaceRecords(ctx context.Context) ([]cmuxListedWorkspace, error) {
	raw, err := b.runJSON(ctx, "list-workspaces")
	if err != nil {
		return nil, fmt.Errorf("list cmux workspaces: %w", err)
	}
	return parseCmuxWorkspaceList(raw)
}

func (b *CmuxBackend) runJSON(ctx context.Context, args ...string) (string, error) {
	full := append([]string{"--id-format", "uuids", "--json"}, args...)
	return b.run(ctx, full...)
}

func (b *CmuxBackend) runCommand(ctx context.Context, args ...string) (string, error) {
	path, err := b.resolveExecutable()
	if err != nil {
		return "", err
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, backendCommandTimeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, path, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("cmux %s: %w: %s", strings.Join(redactCmuxArgs(args), " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func (b *CmuxBackend) resolveExecutable() (string, error) {
	if strings.TrimSpace(b.binary) != "" {
		return filepath.Clean(b.binary), nil
	}
	return b.cli.Resolve()
}

type cmuxCapabilities struct {
	SocketPath      string
	ProtocolVersion int
	ProtocolIsInt   bool
}

type cmuxListedWorkspace struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	WindowID string `json:"window_id"`
	Selected bool   `json:"selected"`
}

type cmuxHealthSurface struct {
	Type     string `json:"type"`
	InWindow *bool  `json:"in_window"`
}

func parseCmuxCapabilities(raw string) (cmuxCapabilities, error) {
	var parsed struct {
		SocketPath string          `json:"socket_path"`
		Version    json.RawMessage `json:"version"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return cmuxCapabilities{}, fmt.Errorf("parse cmux capabilities: %w", err)
	}
	if strings.TrimSpace(parsed.SocketPath) == "" {
		return cmuxCapabilities{}, fmt.Errorf("cmux capabilities missing socket_path")
	}
	caps := cmuxCapabilities{SocketPath: parsed.SocketPath}
	version := bytes.TrimSpace(parsed.Version)
	if len(version) == 0 || string(version) == "null" {
		return cmuxCapabilities{}, fmt.Errorf("cmux capabilities missing version")
	}
	if version[0] == '"' {
		return caps, nil
	}
	if err := json.Unmarshal(version, &caps.ProtocolVersion); err != nil {
		return cmuxCapabilities{}, fmt.Errorf("parse cmux capabilities version: %w", err)
	}
	caps.ProtocolIsInt = true
	return caps, nil
}

func parseCmuxWorkspaceList(raw string) ([]cmuxListedWorkspace, error) {
	var parsed struct {
		WindowID   string                `json:"window_id"`
		Workspaces []cmuxListedWorkspace `json:"workspaces"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, fmt.Errorf("parse cmux workspaces: %w", err)
	}
	if parsed.Workspaces == nil {
		return nil, fmt.Errorf("cmux workspaces list is missing")
	}
	envelopeWindow := strings.TrimSpace(parsed.WindowID)
	if envelopeWindow != "" {
		id, err := normalizeCmuxUUID(envelopeWindow)
		if err != nil {
			return nil, fmt.Errorf("cmux workspaces window_id: %w", err)
		}
		envelopeWindow = id
	}
	for i, workspace := range parsed.Workspaces {
		id, err := normalizeCmuxUUID(workspace.ID)
		if err != nil {
			return nil, fmt.Errorf("cmux workspaces[%d]: %w", i, err)
		}
		parsed.Workspaces[i].ID = id
		windowID := strings.TrimSpace(workspace.WindowID)
		if windowID == "" {
			parsed.Workspaces[i].WindowID = envelopeWindow
			continue
		}
		windowID, err = normalizeCmuxUUID(windowID)
		if err != nil {
			return nil, fmt.Errorf("cmux workspaces[%d] window_id: %w", i, err)
		}
		parsed.Workspaces[i].WindowID = windowID
	}
	return parsed.Workspaces, nil
}

func parseCmuxOKWorkspaceAck(raw string) error {
	if strings.Contains(strings.TrimSuffix(raw, "\n"), "\n") {
		return fmt.Errorf("parse cmux new-workspace: extra line")
	}
	line := strings.TrimSpace(raw)
	if !strings.HasPrefix(line, "OK workspace:") {
		return fmt.Errorf("parse cmux new-workspace: want OK workspace: ack, got %q", line)
	}
	if strings.TrimSpace(strings.TrimPrefix(line, "OK workspace:")) == "" {
		return fmt.Errorf("parse cmux new-workspace: missing workspace ref")
	}
	return nil
}

func parseCmuxSplitSurface(raw string) (string, error) {
	var parsed struct {
		SurfaceID string `json:"surface_id"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return "", fmt.Errorf("parse cmux new-split: %w", err)
	}
	id, err := normalizeCmuxUUID(parsed.SurfaceID)
	if err != nil {
		return "", fmt.Errorf("cmux new-split surface_id: %w", err)
	}
	return id, nil
}

func parseCmuxPaneIDs(raw string) ([]string, error) {
	var parsed struct {
		Panes []struct {
			ID string `json:"id"`
		} `json:"panes"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, fmt.Errorf("parse cmux panes: %w", err)
	}
	if parsed.Panes == nil {
		return nil, fmt.Errorf("cmux panes list is missing")
	}
	ids := make([]string, 0, len(parsed.Panes))
	for i, pane := range parsed.Panes {
		id, err := normalizeCmuxUUID(pane.ID)
		if err != nil {
			return nil, fmt.Errorf("cmux panes[%d]: %w", i, err)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func parseCmuxTerminalSurfaceIDs(raw string) ([]string, error) {
	var parsed struct {
		Surfaces []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"surfaces"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, fmt.Errorf("parse cmux pane surfaces: %w", err)
	}
	if parsed.Surfaces == nil {
		return nil, fmt.Errorf("cmux pane surfaces list is missing")
	}
	var ids []string
	for i, surface := range parsed.Surfaces {
		if surface.Type != "terminal" {
			continue
		}
		id, err := normalizeCmuxUUID(surface.ID)
		if err != nil {
			return nil, fmt.Errorf("cmux pane surfaces[%d]: %w", i, err)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func cmuxSurfacesHealthy(raw string, want int) (bool, bool, error) {
	var parsed struct {
		Surfaces []cmuxHealthSurface `json:"surfaces"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return false, false, fmt.Errorf("parse cmux surface-health: %w", err)
	}
	if parsed.Surfaces == nil {
		return false, false, fmt.Errorf("cmux surface-health list is missing")
	}
	var terminals []cmuxHealthSurface
	for _, surface := range parsed.Surfaces {
		if surface.Type != "" && surface.Type != "terminal" {
			continue
		}
		terminals = append(terminals, surface)
	}
	if len(terminals) != want {
		return false, false, nil
	}
	needSelect := false
	for i, surface := range terminals {
		if surface.InWindow == nil {
			return false, false, fmt.Errorf("cmux surface-health[%d]: in_window is required", i)
		}
		if !*surface.InWindow {
			needSelect = true
		}
	}
	if needSelect {
		return false, true, nil
	}
	return true, false, nil
}

func namedCmuxWorkspaces(records []cmuxListedWorkspace, name string) []cmuxListedWorkspace {
	var matches []cmuxListedWorkspace
	for _, workspace := range records {
		if workspace.Title == name {
			matches = append(matches, workspace)
		}
	}
	return matches
}

func countNamedCmuxWorkspaces(records []cmuxListedWorkspace, name string) int {
	return len(namedCmuxWorkspaces(records, name))
}

func cmuxSelectedWorkspaceID(records []cmuxListedWorkspace) string {
	for _, workspace := range records {
		if workspace.Selected {
			return strings.ToLower(workspace.ID)
		}
	}
	return ""
}

func cmuxWorkspaceIDs(records []cmuxListedWorkspace) []string {
	ids := make([]string, 0, len(records))
	for _, workspace := range records {
		ids = append(ids, strings.ToLower(workspace.ID))
	}
	return ids
}

func normalizeCmuxUUID(id string) (string, error) {
	id = strings.ToLower(strings.TrimSpace(id))
	if !validUUID(id) {
		return "", fmt.Errorf("id %q is not a UUID", id)
	}
	return id, nil
}

func canonicalCmuxSocket(path string) (string, error) {
	cleaned := filepath.Clean(strings.TrimSpace(path))
	if !filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("cmux socket path must be absolute")
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return resolved, nil
	}
	return cleaned, nil
}

func parseCmuxCLIVersion(raw string) (string, error) {
	if strings.Contains(strings.TrimSuffix(raw, "\n"), "\n") {
		return "", fmt.Errorf("parse cmux version: extra line")
	}
	line := strings.TrimSpace(raw)
	fields := strings.Fields(line)
	if len(fields) < 2 || fields[0] != "cmux" {
		return "", fmt.Errorf("parse cmux version: %q", line)
	}
	version := fields[1]
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return "", fmt.Errorf("parse cmux version: %q", line)
	}
	for _, part := range parts {
		if part == "" {
			return "", fmt.Errorf("parse cmux version: %q", line)
		}
		if _, err := strconv.Atoi(part); err != nil {
			return "", fmt.Errorf("parse cmux version: %q", line)
		}
	}
	rest := fields[2:]
	switch len(rest) {
	case 0:
		return version, nil
	case 1:
		if !strings.HasPrefix(rest[0], "(") || !strings.HasSuffix(rest[0], ")") {
			return "", fmt.Errorf("parse cmux version: %q", line)
		}
		return version, nil
	case 2:
		if !strings.HasPrefix(rest[0], "(") || !strings.HasSuffix(rest[0], ")") ||
			!strings.HasPrefix(rest[1], "[") || !strings.HasSuffix(rest[1], "]") {
			return "", fmt.Errorf("parse cmux version: %q", line)
		}
		return version, nil
	default:
		return "", fmt.Errorf("parse cmux version: %q", line)
	}
}

func supportedCmuxVersion(raw string) bool {
	parts := strings.Split(strings.TrimSpace(raw), ".")
	if len(parts) != 3 {
		return false
	}
	major, errMajor := strconv.Atoi(parts[0])
	minor, errMinor := strconv.Atoi(parts[1])
	patch, errPatch := strconv.Atoi(parts[2])
	if errMajor != nil || errMinor != nil || errPatch != nil || major != 0 {
		return false
	}
	if minor > 64 {
		return true
	}
	return minor == 64 && patch >= 3
}

func cmuxWorkspaceName(projectRoot, session, nonce string) (string, error) {
	return launchWindowName(projectRoot, session, nonce)
}

func cmuxBindingResources(workspaceID, windowID, nonce string, plan Plan, surfaceIDs []string) []ResourceIdentity {
	resources := []ResourceIdentity{{OpaqueID: cmuxWorkspacePrefix + workspaceID + ":" + nonce}}
	if windowID != "" {
		resources = append(resources, ResourceIdentity{OpaqueID: cmuxWindowPrefix + windowID})
	}
	for i, agent := range plan.Agents {
		if i < len(surfaceIDs) {
			resources = append(resources, ResourceIdentity{OpaqueID: cmuxSurfacePrefix + surfaceIDs[i], Agent: agent.Handle})
		}
	}
	return resources
}

func parseCmuxWorkspaceResource(binding BindingRecord) (string, string, error) {
	for _, resource := range binding.Resources.Resources {
		rest, ok := strings.CutPrefix(resource.OpaqueID, cmuxWorkspacePrefix)
		if !ok || resource.Agent != "" {
			continue
		}
		uuid, nonce, found := strings.Cut(rest, ":")
		if !found {
			return "", "", fmt.Errorf("binding has no valid cmux workspace identity")
		}
		id, err := normalizeCmuxUUID(uuid)
		if err != nil || !validUUID(nonce) {
			return "", "", fmt.Errorf("binding has no valid cmux workspace identity")
		}
		return id, nonce, nil
	}
	return "", "", fmt.Errorf("binding has no valid cmux workspace identity")
}

func parseCmuxSurfaceResource(opaqueID string) (string, error) {
	id, ok := strings.CutPrefix(opaqueID, cmuxSurfacePrefix)
	if !ok {
		return "", fmt.Errorf("invalid cmux surface identity %q", opaqueID)
	}
	return normalizeCmuxUUID(id)
}

func cmuxOwnedSurfaceIDs(binding BindingRecord) []string {
	ids := make([]string, 0)
	for _, resource := range binding.Resources.Resources {
		if resource.Agent == "" {
			continue
		}
		id, err := parseCmuxSurfaceResource(resource.OpaqueID)
		if err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

type cmuxTreeSurface struct {
	ID   string
	Type string
}

type cmuxTreeWorkspace struct {
	ID       string
	WindowID string
	Selected bool
	Surfaces []cmuxTreeSurface
}

type cmuxAllTree struct {
	Workspaces []cmuxTreeWorkspace
	Surfaces   map[string]struct{}
}

// allTree queries the complete all-window cmux tree. Unlike list-workspaces
// (which defaults to the current window), tree --all sees every window.
func (b *CmuxBackend) allTree(ctx context.Context) (cmuxAllTree, error) {
	raw, err := b.runJSON(ctx, "tree", "--all")
	if err != nil {
		return cmuxAllTree{}, err
	}
	return parseCmuxAllTree(raw)
}

func parseCmuxAllTree(raw string) (cmuxAllTree, error) {
	var parsed struct {
		Windows []struct {
			ID         string `json:"id"`
			Workspaces []struct {
				ID       string `json:"id"`
				WindowID string `json:"window_id"`
				Selected bool   `json:"selected"`
				Panes    []struct {
					Surfaces []struct {
						ID   string `json:"id"`
						Type string `json:"type"`
					} `json:"surfaces"`
				} `json:"panes"`
			} `json:"workspaces"`
		} `json:"windows"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return cmuxAllTree{}, err
	}
	incomplete := errors.New("incomplete cmux all-window surface inventory")
	if parsed.Windows == nil {
		return cmuxAllTree{}, incomplete
	}
	out := cmuxAllTree{Surfaces: make(map[string]struct{})}
	for _, w := range parsed.Windows {
		if w.Workspaces == nil {
			return cmuxAllTree{}, incomplete
		}
		winID := strings.TrimSpace(w.ID)
		if winID != "" {
			norm, err := normalizeCmuxUUID(winID)
			if err != nil {
				return cmuxAllTree{}, err
			}
			winID = norm
		}
		for _, ws := range w.Workspaces {
			if ws.Panes == nil {
				return cmuxAllTree{}, incomplete
			}
			wsID := strings.TrimSpace(ws.ID)
			if wsID != "" {
				norm, err := normalizeCmuxUUID(wsID)
				if err != nil {
					return cmuxAllTree{}, err
				}
				wsID = norm
			}
			wsWinID := strings.TrimSpace(ws.WindowID)
			if wsWinID != "" {
				norm, err := normalizeCmuxUUID(wsWinID)
				if err != nil {
					return cmuxAllTree{}, err
				}
				wsWinID = norm
			} else {
				wsWinID = winID
			}
			rec := cmuxTreeWorkspace{ID: wsID, WindowID: wsWinID, Selected: ws.Selected}
			for _, p := range ws.Panes {
				if p.Surfaces == nil {
					return cmuxAllTree{}, incomplete
				}
				for _, surface := range p.Surfaces {
					id, err := normalizeCmuxUUID(surface.ID)
					if err != nil {
						return cmuxAllTree{}, err
					}
					out.Surfaces[id] = struct{}{}
					rec.Surfaces = append(rec.Surfaces, cmuxTreeSurface{ID: id, Type: surface.Type})
				}
			}
			out.Workspaces = append(out.Workspaces, rec)
		}
	}
	return out, nil
}

// list-workspaces defaults to a single window. Only a complete all-window
// tree can prove a surface has disappeared from the server.
func (b *CmuxBackend) verifySurfacesAbsent(ctx context.Context, owned []string) error {
	tree, err := b.allTree(ctx)
	if err != nil {
		return err
	}
	for _, ws := range tree.Workspaces {
		for _, surface := range ws.Surfaces {
			if slices.Contains(owned, surface.ID) {
				return fmt.Errorf("bound cmux surface %s is still live", surface.ID)
			}
		}
	}
	return nil
}

func cmuxWindowID(binding BindingRecord) string {
	for _, resource := range binding.Resources.Resources {
		id, ok := strings.CutPrefix(resource.OpaqueID, cmuxWindowPrefix)
		if ok && resource.Agent == "" {
			if normalized, err := normalizeCmuxUUID(id); err == nil {
				return normalized
			}
		}
	}
	return ""
}

// agentInventoryIssues compares the live per-agent surfaces with the plan:
// zero surfaces is missing, more than one is duplicate.
func agentInventoryIssues(resources []ResourceIdentity, plan Plan) []string {
	expected := make(map[string]bool, len(plan.Agents))
	for _, agent := range plan.Agents {
		expected[agent.Handle] = true
	}
	live := make(map[string]int, len(resources))
	issues := make([]string, 0)
	for _, resource := range resources {
		if resource.Agent != "" {
			live[resource.Agent]++
			if !expected[resource.Agent] {
				issues = append(issues, "unexpected:"+resource.Agent)
			}
		}
	}
	for _, agent := range plan.Agents {
		switch live[agent.Handle] {
		case 0:
			issues = append(issues, "missing:"+agent.Handle)
		case 1:
		default:
			issues = append(issues, "duplicate:"+agent.Handle)
		}
	}
	return issues
}

func redactCmuxArgs(args []string) []string {
	out := append([]string(nil), args...)
	for i, arg := range out {
		if arg == "--password" && i+1 < len(out) {
			out[i+1] = "<redacted>"
		}
	}
	return out
}

// CmuxBundleCLI is where the cmux app installs its CLI.
const CmuxBundleCLI = "/Applications/cmux.app/Contents/Resources/bin/cmux"

// CmuxLocator finds the cmux CLI for launch and keepalive. Nil fields use the
// OS.
type CmuxLocator struct {
	Getenv       func(string) string
	LookPath     func(string) (string, error)
	UserHomeDir  func() (string, error)
	IsExecutable func(string) bool
}

// Resolve returns the cmux CLI. CMUX_BUNDLED_CLI_PATH comes first: cmux sets
// it in its own terminals to the CLI of the running app, which a PATH entry
// of another version must not shadow. Then PATH, then the app bundle in
// /Applications or ~/Applications.
func (l CmuxLocator) Resolve() (string, error) {
	getenv := l.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	lookPath := l.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	userHomeDir := l.UserHomeDir
	if userHomeDir == nil {
		userHomeDir = os.UserHomeDir
	}
	if bundled := strings.TrimSpace(getenv("CMUX_BUNDLED_CLI_PATH")); bundled != "" && l.Executable(bundled) {
		return filepath.Clean(bundled), nil
	}
	if path, err := lookPath("cmux"); err == nil {
		return filepath.Clean(path), nil
	}
	candidates := []string{CmuxBundleCLI}
	if home, err := userHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		candidates = append(candidates, filepath.Join(home, "Applications", "cmux.app", "Contents", "Resources", "bin", "cmux"))
	}
	for _, candidate := range candidates {
		if l.Executable(candidate) {
			return filepath.Clean(candidate), nil
		}
	}
	return "", errors.New("cmux CLI not found")
}

// Executable reports whether path is a file with an execute bit.
func (l CmuxLocator) Executable(path string) bool {
	if l.IsExecutable != nil {
		return l.IsExecutable(path)
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0
}
