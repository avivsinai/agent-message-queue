package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"golang.org/x/term"
)

const (
	tmuxProfileVersion      = 1
	tmuxProfileVersionRange = ">=3.2 <4.0"
	// tmuxNonceEnvironment tags a managed tmux session via new-session -e so
	// ownership queries can identify sessions from this launch generation.
	// Every later pane and window in the session inherits it, so it stays
	// separate from per-command InternalLaunchNonceEnv.
	tmuxNonceEnvironment         = "AMQ_LAUNCH_NONCE"
	tmuxPaneNonceOption          = "@amq_launch_nonce"
	tmuxEpochPrefix              = "tmux:v1:epoch:"
	ownedPaneIdentityUnavailable = "owned_pane_identity_unavailable"
	tmuxServerEpochMismatch      = "tmux_server_epoch_mismatch"
)

var (
	errOwnedPaneIdentityUnavailable = errors.New(ownedPaneIdentityUnavailable)
	errTmuxServerEpochMismatch      = errors.New(tmuxServerEpochMismatch)
)

// TmuxBackend manages one deterministic tmux session per AMQ project/session.
// The socket namespace is stable across tmux server restarts; resource IDs are
// still live tmux IDs and are never reconstructed from display names.
type TmuxBackend struct {
	binary           string
	socketName       string
	run              func(context.Context, ...string) (string, error)
	focus            func(context.Context, string) error
	openITermTab     func(context.Context, ...string) (string, error)
	hostname         func() (string, error)
	getenv           func(string) string
	uid              func() string
	terminalSize     func() (int, int, error)
	sleep            func(context.Context, time.Duration) error
	healthTimeout    time.Duration
	healthPoll       time.Duration
	socketOnce       sync.Once
	socketPathValue  string
	socketFromActive bool
}

func NewTmuxBackend(binary string) *TmuxBackend {
	if strings.TrimSpace(binary) == "" {
		binary = "tmux"
	}
	b := &TmuxBackend{
		binary: binary, hostname: os.Hostname, getenv: os.Getenv, uid: currentUserID,
		terminalSize: callerTerminalSize, sleep: sleepContext,
	}
	b.run = b.runCommand
	b.focus = b.focusResource
	b.openITermTab = runITermTabScript
	return b
}

func callerTerminalSize() (int, int, error) {
	if term.IsTerminal(int(os.Stdout.Fd())) {
		return term.GetSize(int(os.Stdout.Fd()))
	}
	return term.GetSize(int(os.Stdin.Fd()))
}

func TmuxProfile() Profile {
	return Profile{
		Backend: LauncherTMux, Platform: runtime.GOOS,
		VersionRange: tmuxProfileVersionRange, Version: tmuxProfileVersion,
		Capabilities: []Capability{CapCreate, CapInspect, CapClose, CapFocus, CapReclaim},
	}
}

func (b *TmuxBackend) Detect() DetectResult {
	profile := TmuxProfile()
	result := DetectResult{Profile: profile}
	_, err := exec.LookPath(b.binary)
	if err != nil {
		launcherUnsupported(&result, fmt.Sprintf("tmux binary %q is not on PATH: %v", b.binary, err))
		return result
	}
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	out, err := b.run(ctx, "-V")
	if err != nil {
		launcherUnsupported(&result, "tmux version: "+err.Error())
		return result
	}
	if !supportedTmuxVersion(out) {
		launcherUnsupported(&result, fmt.Sprintf("tmux version %q is outside %s", strings.TrimSpace(out), tmuxProfileVersionRange))
		return result
	}
	host, err := b.hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		launcherUnsupported(&result, "tmux host identity is unavailable")
		return result
	}
	result.Available = true
	hostID := currentHostIdentity(host)
	result.HostIdentity = hostID.identity()
	result.machine, result.hostname = hostID.machine, hostID.hostname
	result.InstanceIdentity = "tmux-socket:" + b.socketPath()
	result.Effective = append([]Capability(nil), profile.Capabilities...)
	return result
}

func (b *TmuxBackend) Create(req CreateRequest) (CreateResult, error) {
	preview, err := ResolvePlacement(LauncherTMux, req.Placement)
	if err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	if req.Placement != nil && !preview.Supported {
		return CreateResult{}, &DefinitePreCreateError{Err: placementError(PlacementUnsupportedReason)}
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
		return CreateResult{}, &DefinitePreCreateError{Err: fmt.Errorf("tmux %s is unavailable", tmuxProfileVersionRange)}
	}
	if req.JoinBinding != nil {
		if req.Placement != nil {
			return CreateResult{}, &DefinitePreCreateError{Err: placementError(PlacementUnsupportedReason)}
		}
		return b.joinExistingSession(req, detect)
	}
	if req.Placement != nil {
		// Dispatch on the resolved effective target so a main declaration that
		// left the target empty routes through the backend's legacy default.
		switch preview.Effective.Target {
		case PlacementTargetSession:
			return b.createSessionLayout(req, detect, preview)
		case PlacementTargetNewWindow:
			return b.createNewWindowLayout(req, detect, preview)
		case PlacementTargetCurrentWindow:
			return b.createCurrentWindowLayout(req, detect, preview)
		default:
			return CreateResult{}, &DefinitePreCreateError{Err: placementError(PlacementUnsupportedReason)}
		}
	}
	name, err := tmuxSessionName(req.ProjectRoot, req.Session)
	if err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	present, err := b.hasSession(ctx, name)
	if err != nil {
		return CreateResult{}, err
	}
	if present {
		return CreateResult{}, b.sessionNameTaken(name)
	}

	first := req.Plan.Agents[0]
	firstLine := agentCommand(req, first)
	out, err := b.runNewSessionWithTransientRetry(ctx, b.args("new-session", "-d", "-P", "-F", tmuxFormat("session_id", "window_id", "pane_id"),
		"-s", name, "-n", tmuxWindowTitle(req, first, false), "-e", tmuxNonceEnvironment+"="+first.LaunchNonce, firstLine)...)
	if err != nil {
		return CreateResult{}, fmt.Errorf("create tmux session: %w", err)
	}
	fields := strings.Split(strings.TrimSpace(out), tmuxFieldSeparator)
	if len(fields) != 3 || fields[0] == "" || fields[1] == "" || !tmuxPaneID(fields[2]) {
		return CreateResult{}, fmt.Errorf("tmux create returned invalid resource identities %q", strings.TrimSpace(out))
	}
	sessionID, windowID, paneID := fields[0], fields[1], fields[2]
	windowIDs := []string{windowID}
	if err := b.markWindow(ctx, windowID, first.Handle); err != nil {
		return CreateResult{}, err
	}
	if err := b.markPane(ctx, paneID, first, first.LaunchNonce, req.Plan.RecoverExitedSeats); err != nil {
		return CreateResult{}, err
	}
	for _, agent := range req.Plan.Agents[1:] {
		createdWindow, createErr := b.run(ctx, b.args("new-window", "-d", "-P", "-F", tmuxFormat("window_id", "pane_id"),
			"-t", "="+name, "-n", tmuxWindowTitle(req, agent, false), agentCommand(req, agent))...)
		if createErr != nil {
			return CreateResult{}, fmt.Errorf("create tmux window for %s: %w", agent.Handle, createErr)
		}
		windowFields := strings.Split(strings.TrimSpace(createdWindow), tmuxFieldSeparator)
		if len(windowFields) != 2 || windowFields[0] == "" || !tmuxPaneID(windowFields[1]) {
			return CreateResult{}, fmt.Errorf("tmux returned no window identity for %s", agent.Handle)
		}
		if err := b.markWindow(ctx, windowFields[0], agent.Handle); err != nil {
			return CreateResult{}, err
		}
		if err := b.markPane(ctx, windowFields[1], agent, agent.LaunchNonce, req.Plan.RecoverExitedSeats); err != nil {
			return CreateResult{}, err
		}
		windowIDs = append(windowIDs, windowFields[0])
	}
	resources, err := b.liveResources(ctx, name)
	if err != nil {
		return CreateResult{}, fmt.Errorf("revalidate created tmux session: %w", err)
	}
	if issues := tmuxAgentInventoryIssues(resources, req.Plan, 1); len(issues) != 0 {
		return CreateResult{}, fmt.Errorf("created tmux inventory differs from plan: %s", strings.Join(issues, ","))
	}
	if resources[0].OpaqueID != tmuxSessionResource(sessionID, name) {
		return CreateResult{}, fmt.Errorf("created tmux session identity changed before binding")
	}
	created, err := b.createdBinding(detect, first.LaunchNonce, resources, preview)
	if err != nil {
		return CreateResult{}, err
	}
	for _, id := range windowIDs {
		b.protectWindowTitle(ctx, id)
	}
	return created, nil
}

func (b *TmuxBackend) Inspect(req InspectRequest) (InspectResult, error) {
	return inspectBinding(req.Binding, func(ctx context.Context, binding BindingRecord) (InspectResult, error) {
		return b.inspect(ctx, binding, req.Root)
	})
}

func (b *TmuxBackend) Close(req CloseRequest) (CloseResult, error) {
	binding := req.Binding
	panes := tmuxOwnedPaneIDs(binding)
	handles := tmuxPersistedPaneHandles(binding)
	epoch := parseTmuxEpoch(binding)
	started := tmuxServerStart(binding)
	launcher := binding.Placement.Effective.LauncherPane
	var placement tmuxClosePlacement
	return ownedTerminalClose{
		vacant:  req.vacant,
		backend: "tmux", terminal: "pane", owned: panes,
		checkVacant: func(ctx context.Context, pane string) error {
			dead, err := b.run(ctx, b.args("display-message", "-p", "-t", pane, "#{pane_dead}")...)
			if err != nil {
				return err
			}
			if strings.TrimSpace(dead) != "1" {
				return terminalOccupiedError{terminal: "tmux pane " + pane}
			}
			return nil
		},
		inspect: func(ctx context.Context) (InspectResult, error) {
			if !validUUID(binding.LaunchNonce) || !positiveTmuxNumber(epoch) || !positiveTmuxNumber(started) {
				return InspectResult{}, otherTmuxServer(binding)
			}
			current := binding
			if req.vacant != nil {
				if err := b.validateBindingContext(binding); err != nil {
					return InspectResult{}, err
				}
				if err := binding.Validate(); err != nil {
					return InspectResult{}, err
				}
				if len(handles) != len(panes) || len(handles) != boundAgentCount(binding.Resources.Resources) {
					return InspectResult{}, errOwnedPaneIdentityUnavailable
				}
				var err error
				current, placement, err = b.vacantPaneInventory(ctx, binding, req.vacant)
				if err != nil {
					return InspectResult{}, err
				}
				if len(req.vacant.absent) == len(panes) {
					return InspectResult{Status: InspectAbsent}, nil
				}
			}
			inspected, err := b.inspect(ctx, current, req.Root)
			if err != nil || inspected.ActionRequired || (inspected.Status != InspectPresent && inspected.Status != InspectAbsent) {
				return inspected, err
			}
			if len(handles) != len(panes) || len(panes) != boundAgentCount(binding.Resources.Resources) {
				return InspectResult{}, errOwnedPaneIdentityUnavailable
			}
			if inspected.Status == InspectAbsent {
				return inspected, nil
			}
			for _, pane := range tmuxOwnedPaneIDs(current) {
				if handles[pane] == "" || pane == launcher {
					return InspectResult{}, errOwnedPaneIdentityUnavailable
				}
				ok, err := b.paneAuthenticated(ctx, pane, handles[pane], binding.LaunchNonce)
				if err != nil {
					return InspectResult{}, err
				}
				if !ok {
					return InspectResult{}, errOwnedPaneIdentityUnavailable
				}
			}
			return inspected, nil
		},
		closeTerminal: func(ctx context.Context, pane string) error {
			return b.closeBoundPane(ctx, pane, handles[pane], binding.LaunchNonce, epoch, started, placement)
		},
		verifyAbsent: func(ctx context.Context, owned []string) error {
			out, err := b.run(ctx, b.args("list-panes", "-a", "-F", tmuxFormat("pid", "start_time", "pane_id"))...)
			if gone, err := b.ownedPanesGone(binding, out, err); gone || err != nil {
				return err
			}
			seenLauncher := false
			for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
				fields := strings.Split(line, tmuxFieldSeparator)
				if len(fields) != 3 || fields[0] != epoch || fields[1] != started || !tmuxPaneID(fields[2]) {
					return otherTmuxServer(binding)
				}
				if slices.Contains(owned, fields[2]) {
					return fmt.Errorf("bound tmux pane %s is still live", fields[2])
				}
				if fields[2] == launcher {
					seenLauncher = true
				}
			}
			if launcher != "" && !seenLauncher {
				return errors.New("launcher pane missing after close")
			}
			return nil
		},
	}.run(), nil
}

func (b *TmuxBackend) Focus(req FocusRequest) (FocusResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	inspection, err := b.inspect(ctx, req.Binding, req.Root)
	if err != nil || inspection.Status != InspectPresent {
		if err != nil {
			return FocusResult{}, err
		}
		return FocusResult{Outcome: OutcomeActionRequired, Reason: inspection.Evidence}, nil
	}
	sessionID, name, err := parseTmuxSessionResource(req.Binding)
	if err != nil {
		panes := tmuxOwnedPaneIDs(req.Binding)
		if len(panes) == 0 {
			return FocusResult{}, err
		}
		if _, focusErr := b.run(ctx, b.args("select-pane", "-t", panes[0])...); focusErr != nil {
			return FocusResult{}, focusErr
		}
		return FocusResult{Outcome: OutcomeAttached}, nil
	}
	if strings.TrimSpace(b.getenv("TMUX")) != "" {
		clients, err := b.run(ctx, b.args("list-clients", "-F", "#{client_name}")...)
		if err == nil && strings.TrimSpace(clients) == "" {
			return FocusResult{Outcome: OutcomeAttached, Evidence: "no tmux client is attached; from a terminal outside tmux, run tmux " + commandLine("", nil, b.args("attach-session", "-t", "="+name))}, nil
		}
	}
	if strings.TrimSpace(b.getenv("TMUX")) == "" && !req.Interactive {
		evidence := "this run has no terminal for a person; from a terminal outside tmux, run tmux " + commandLine("", nil, b.args("attach-session", "-t", "="+name))
		if req.ITermTab {
			evidence = b.requestITermTab(ctx, req.Binding, sessionID, evidence)
		}
		return FocusResult{Outcome: OutcomeAttached, Evidence: evidence}, nil
	}
	if err := b.focus(ctx, sessionID); err != nil {
		return FocusResult{}, err
	}
	return FocusResult{Outcome: OutcomeAttached}, nil
}

func (b *TmuxBackend) focusResource(ctx context.Context, sessionID string) error {
	if strings.TrimSpace(b.getenv("TMUX")) != "" {
		_, err := b.run(ctx, b.args("switch-client", "-t", sessionID)...)
		return err
	}
	cmd := exec.Command(b.binary, b.args("attach-session", "-t", sessionID)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func (b *TmuxBackend) Reclaim(req ReclaimRequest) (ReclaimResult, error) {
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
	target := journalLayoutTarget(req.Journal)
	switch target {
	case PlacementTargetNewWindow, PlacementTargetCurrentWindow:
		return b.reclaimOwnedLayout(ctx, req, target)
	}
	name, err := tmuxSessionName(req.Journal.ProjectIdentity, req.Journal.Session)
	if err != nil {
		return ReclaimResult{}, err
	}
	present, err := b.hasSession(ctx, name)
	if err != nil {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: err.Error()}, nil
	}
	if !present {
		ids, markerErr := b.sessionIDsWithNonce(ctx, req.Journal.LaunchNonce)
		if markerErr != nil {
			return ReclaimResult{Status: ReclaimUnknown, Evidence: markerErr.Error()}, nil
		}
		if len(ids) != 0 {
			return ReclaimResult{Status: ReclaimUnknown, Evidence: "tmux session launch nonce matches the journal but the deterministic name is absent"}, nil
		}
		return ReclaimResult{Status: ReclaimAbsent, Evidence: "deterministic tmux session and launch nonce are absent"}, nil
	}
	nonce, err := b.sessionNonce(ctx, name)
	if err != nil {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: err.Error()}, nil
	}
	if nonce != req.Journal.LaunchNonce {
		return ReclaimResult{Status: ReclaimForeign, Evidence: "tmux session nonce does not match the journal"}, nil
	}
	if req.Journal.Binding != nil {
		if err := b.checkBindingEpoch(ctx, *req.Journal.Binding); err != nil {
			return ReclaimResult{Status: ReclaimUnknown, Evidence: tmuxServerEpochMismatch}, nil
		}
	}
	resources, err := b.liveResources(ctx, name)
	if err != nil {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: err.Error()}, nil
	}
	issues := tmuxAgentInventoryIssues(resources, req.Journal.Plan, 1)
	if len(issues) != 0 {
		return ReclaimResult{
			Status: ReclaimIncomplete, Evidence: "tmux session inventory differs from plan: " + strings.Join(issues, ","),
			Resources: resources,
		}, nil
	}
	resources = withJournalGeneration(resources, req.Journal)
	binding := BindingRecord{
		Version: BindingVersion, Backend: LauncherTMux, HostIdentity: req.Journal.HostIdentity,
		InstanceIdentity: req.Journal.InstanceIdentity, Profile: req.Journal.Profile,
		LaunchNonce: req.Journal.LaunchNonce,
		Resources:   ResourceIdentitySet{Version: ResourceSetVersion, Resources: resources},
		Placement:   req.Journal.Placement,
	}
	host, hostErr := b.hostname()
	instance := "tmux-socket:" + b.socketPath()
	if hostErr != nil || compareHostIdentity(binding.HostIdentity, currentHostIdentity(host)) != identityMatch || instance != binding.InstanceIdentity || TmuxProfile().Identity() != binding.Profile {
		return ReclaimResult{Status: ReclaimForeign, Evidence: "tmux runtime identity changed", Resources: resources}, nil
	}
	return ReclaimResult{Status: ReclaimAdoptable, Evidence: "tmux session and nonce match the complete journal plan", Resources: resources, Binding: binding}, nil
}
