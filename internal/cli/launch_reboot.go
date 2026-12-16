package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type resumeRow struct {
	Root    string `json:"root"`
	Session string `json:"session"`
	launch.RebootState
	Seats []resumeSeatRow `json:"seats,omitempty"`

	targets  []resumeSeatTarget
	previous []string
	current  []string
}

type registeredResume struct {
	state             launch.RebootState
	targets           []resumeSeatTarget
	previous, current []string
}

func runLaunchResumeAll(args []string) error {
	fs := flag.NewFlagSet("launch resume", flag.ContinueOnError)
	all := fs.Bool("all", false, "Inspect all registered launch roots and current-project sessions")
	session := fs.String("session", "", "Inspect one current-project session with --if-generation")
	generation := fs.String("if-generation", "", "Require this exact prior-boot binding generation with --session")
	dry := fs.Bool("dry-run", false, "Report eligibility without launching sessions")
	asJSON := fs.Bool("json", false, "Emit per-session results")
	usage := usageWithFlags(fs, "amq launch resume (--all | --session NAME --if-generation NONCE) [--dry-run] [--json]", "Restore sessions after a proven host reboot and report per-seat readiness with --all.", "Eligible present Ghostty layouts recover only seats with stale holders from the binding's previous boot. Old idle terminal IDs are listed read-only; AMQ never closes them.")
	if handled, err := parseFlags(fs, args, usage); handled || err != nil {
		return err
	}
	targeted := *session != ""
	if *all == targeted || fs.NArg() != 0 || targeted && strings.TrimSpace(*generation) == "" || !targeted && *generation != "" {
		return UsageError("launch resume requires --all, or --session NAME with --if-generation NONCE")
	}
	if targeted {
		if err := validateSessionName(*session); err != nil {
			return UsageError("invalid session: %v", err)
		}
	}
	var hints []launch.LaunchRoot
	var err error
	if targeted {
		local, localErr := currentLaunchRoots()
		if localErr != nil {
			return localErr
		}
		root, selectErr := selectLaunchResumeRoot(local, *session)
		if selectErr != nil {
			return selectErr
		}
		hints = []launch.LaunchRoot{root}
	} else {
		hints, err = launch.RegisteredLaunchRoots()
		if err != nil {
			return err
		}
		local, err := currentLaunchRoots()
		if err != nil {
			hints = append(hints, launch.LaunchRoot{Root: ".", Problem: err.Error()})
		} else {
			// Live discovery can recover a local session after its directory was replaced.
			// A different registered project at the same path needs operator resolution.
			byRoot := make(map[string]int, len(hints))
			for i, h := range hints {
				byRoot[h.Root] = i
			}
			for _, h := range local {
				if i, present := byRoot[h.Root]; present {
					if hints[i].Project != h.Project {
						hints[i].Problem = "multiple projects refer to the same session root; inspect the project declarations"
					} else {
						hints[i] = h
					}
				} else {
					hints = append(hints, h)
				}
			}
		}
	}
	slices.SortFunc(hints, func(a, b launch.LaunchRoot) int { return strings.Compare(a.Root, b.Root) })
	rows := []resumeRow{}
	failed := false
	contextMismatch := false
	backends := launchBackends()
	for _, h := range hints {
		row := resumeRow{Root: h.Root, Session: h.Session}
		resumed, err := resumeRegistered(h, *dry, strings.TrimSpace(*generation), backends)
		state := resumed.state
		if err != nil {
			state = launch.RebootState{Status: "action_required", Reason: "resume_failed", Remedy: err.Error()}
		}
		if targeted && state.Status == "skipped" {
			state.Status = "action_required"
			state.Remedy = "Targeted resume did not start " + *session + ": " + state.Reason + ". Inspect amq session list --json and the launch binding before retrying."
			if state.Reason == "outside_session_pin" || state.Reason == "outside_selected_root" {
				state.Remedy = "Run from that session's own context, or unset AM_SESSION or AM_ROOT and retry from its project."
			}
		}
		row.RebootState = state
		row.targets = resumed.targets
		row.previous, row.current = resumed.previous, resumed.current
		contextMismatch = contextMismatch || targeted && (state.Reason == "outside_session_pin" || state.Reason == "outside_selected_root")
		rows = append(rows, row)
		failed = failed || row.Status == "action_required"
	}
	if *all {
		var targets []resumeSeatTarget
		for i := range rows {
			for _, target := range rows[i].targets {
				target.Session = i
				targets = append(targets, target)
			}
		}
		if len(targets) > 0 && !*dry {
			seatRows := waitResumeWakeBatch(context.Background(), targets, time.Now().Add(20*time.Second), seatWakeReady)
			for i, target := range targets {
				rows[target.Session].Seats = append(rows[target.Session].Seats, seatRows[i])
			}
		}
		failed = mergeResumeSeatRows(rows) || failed
	}
	staleTerminals, staleScanError := resumeStaleTerminals(context.Background(), backends, rows)
	if *asJSON {
		if err := writeJSON(os.Stdout, struct {
			DryRun         bool        `json:"dry_run"`
			Sessions       []resumeRow `json:"sessions"`
			StaleTerminals []string    `json:"stale_terminals,omitempty"`
			StaleScanError string      `json:"stale_scan_error,omitempty"`
		}{DryRun: *dry, Sessions: rows, StaleTerminals: staleTerminals, StaleScanError: staleScanError}); err != nil {
			return err
		}
	} else if len(rows) == 0 {
		return writeStdoutLine("No launch sessions found.")
	} else {
		for _, r := range rows {
			if err := writeStdout("%s  %s  %s  %s\n", r.Root, r.Status, r.Reason, r.Remedy); err != nil {
				return err
			}
			for _, seat := range r.Seats {
				status := seat.Status
				if status == "failed" {
					status = "failed (look at the pane)"
				}
				if err := writeStdout("  seat %s  %s  %s\n", seat.Handle, status, seat.Reason); err != nil {
					return err
				}
			}
		}
		for _, id := range staleTerminals {
			if err := writeStdout("left %s: previous launch tab is idle; close it by hand if not needed\n", id); err != nil {
				return err
			}
		}
		if staleScanError != "" {
			if err := writeStdout("left stale terminals: stale_scan_unavailable: %s\n", staleScanError); err != nil {
				return err
			}
		}
	}
	if contextMismatch {
		return ContextMismatchError("one or more sessions are outside the pinned context")
	}
	if failed {
		return ActionRequiredError("one or more sessions require attention")
	}
	return nil
}

func rebootProjectBase(project string) (string, error) {
	base := filepath.Join(project, defaultCoopRoot)
	rc, err := routeWalker().FindAmqrc(project)
	if err != nil && !errors.Is(err, errAmqrcNotFound) {
		return "", err
	}
	if rc.Config.Root != "" {
		base = rc.Config.Root
		if !filepath.IsAbs(base) {
			base = filepath.Join(rc.Dir, base)
		}
	}
	return filepath.EvalSymlinks(base)
}

func currentLaunchRoots() ([]launch.LaunchRoot, error) {
	declaration, present, err := findProjectLaunchJSONPath()
	if err != nil {
		return nil, err
	}
	var project string
	if present {
		project = filepath.Dir(filepath.Dir(declaration))
	} else if rc, err := findAndLoadAmqrc(); err == nil {
		project = rc.Dir
	} else if !errors.Is(err, errAmqrcNotFound) {
		return nil, err
	} else if base := detectAgentMailDir(); base != "" {
		project = filepath.Dir(absPath(base))
	} else {
		return nil, nil
	}
	project, err = filepath.EvalSymlinks(project)
	if err != nil {
		return nil, err
	}
	base, err := rebootProjectBase(project)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}
	var local []launch.LaunchRoot
	for _, e := range entries {
		item, _, skip := classifySessionChild(base, e.Name())
		if skip || item.Kind != sessionKindCanonical {
			continue
		}
		local = append(local, launch.LaunchRoot{Session: item.Name, Project: project, Root: item.Path})
	}
	return local, nil
}

func selectLaunchResumeRoot(hints []launch.LaunchRoot, session string) (launch.LaunchRoot, error) {
	var selected launch.LaunchRoot
	found := false
	for _, h := range hints {
		if h.Session != session {
			continue
		}
		if found {
			return launch.LaunchRoot{}, UsageError("session %s is declared by more than one root", session)
		}
		selected, found = h, true
	}
	if !found {
		return launch.LaunchRoot{}, NotFoundError("launch session %q not found in the current project", session)
	}
	return selected, nil
}

func resumeRegistered(h launch.LaunchRoot, dry bool, expectedGeneration string, backends map[string]launch.Backend) (registeredResume, error) {
	var out registeredResume
	if h.Problem != "" {
		return out, errors.New(h.Problem)
	}
	skip := func(reason string) (registeredResume, error) {
		out.state = launch.RebootState{Status: "skipped", Reason: reason}
		return out, nil
	}
	name := h.Session
	if err := validateSessionName(name); err != nil {
		return out, err
	}
	pin, err := loadSessionPin()
	if err != nil {
		return out, err
	}
	if pin.Present {
		mismatch, err := sessionPinMismatchWithPin(h.Root, pin)
		if err != nil {
			return out, err
		}
		if mismatch != nil || pin.Session != name {
			return skip("outside_session_pin")
		}
	}
	if ambient := strings.TrimSpace(os.Getenv(envRoot)); ambient != "" {
		root, err := filepath.EvalSymlinks(absPath(resolveRoot(ambient)))
		if err != nil {
			return out, err
		}
		if root != h.Root && root != filepath.Dir(h.Root) {
			return skip("outside_selected_root")
		}
	}
	for _, p := range []struct{ path, id string }{{h.Project, h.ProjectIdentity}, {h.Root, h.RootIdentity}} {
		canonical, e := filepath.EvalSymlinks(p.path)
		if errors.Is(e, os.ErrNotExist) {
			return skip("root_missing")
		}
		if e != nil {
			return out, e
		}
		if canonical != p.path {
			return skip("root_changed")
		}
		if p.id != "" {
			current, e := fsq.StableTreeIdentity(canonical)
			if e != nil {
				return out, e
			}
			if !fsq.SamePersistedTreeIdentity(p.id, current) {
				return skip("root_changed")
			}
		}
	}
	base, err := rebootProjectBase(h.Project)
	if err != nil {
		return out, err
	}
	if h.Root != filepath.Join(base, name) {
		return out, fmt.Errorf("session %s is outside the configured queue for %s", name, h.Project)
	}
	if err := guardDeclaredTeamLaunch(base, name); err != nil {
		return out, err
	}
	id, err := snapshotMailboxDeliveryRoot(h.Root, false, false)
	if err != nil {
		return out, err
	}
	root, err := fsq.OpenDeliveryRoot(h.Root, id)
	if err != nil {
		return out, err
	}
	defer func() { _ = root.Close() }()
	if h.RootIdentity != "" {
		live, err := fsq.StableTreeIdentityInfo(root.FileInfo())
		if err != nil {
			return out, err
		}
		if !fsq.SamePersistedTreeIdentity(h.RootIdentity, live) {
			return skip("root_changed")
		}
	}
	if binding, err := launch.LoadBinding(root); err == nil {
		out.previous = ghosttyBindingTerminalIDs(binding)
		out.current = append([]string(nil), out.previous...)
	}
	host, _ := launchHostname()
	out.state = launch.InspectReboot(root, host, backends)
	if out.state.Status != "eligible" {
		return out, nil
	}
	if expectedGeneration != "" && out.state.Generation != expectedGeneration {
		out.state = launch.RebootState{Status: "action_required", Reason: "binding_changed", Generation: out.state.Generation,
			Remedy: "Run amq session list --json and retry with the current eligible generation."}
		return out, nil
	}
	delegated := out.state.Reason == launch.RebootReasonPresentLayoutSeatRecovery
	declaration := filepath.Join(h.Project, ".amq", "launch.json")
	data, exists, err := readOptionalRegular(declaration)
	if err != nil {
		return out, err
	}
	if !exists {
		return out, fmt.Errorf("launch declaration missing at %s", declaration)
	}
	cfg, err := launch.ParseProjectConfig(declaration, data)
	if err != nil {
		return out, err
	}
	for _, agent := range cfg.Agents {
		if err := requireMailbox(h.Root, agent.Handle); err != nil {
			return out, err
		}
	}
	req, err := sessionLaunchRequest(h.Project, name, root, cfg)
	if err != nil {
		return out, err
	}
	req.ResumeOnly = true
	req.Launcher = launch.LauncherAuto
	if delegated && dry {
		req.RebootGeneration = out.state.Generation
		result, err := launch.PreviewReboot(req)
		if err != nil {
			return out, err
		}
		if result.AggregateCode != 0 {
			out.state.Status = "action_required"
			out.state.Reason = result.Reason
			out.state.Remedy = result.Remedy
			return out, nil
		}
		out.state = launch.RebootState{Status: "skipped", Reason: "recovery_not_previewed"}
		return out, nil
	}
	reconcile := launch.Reconcile
	expected := launch.OutcomeCreated
	if delegated {
		expected = launch.OutcomeRecovered
	} else {
		req.RebootGeneration = out.state.Generation
	}
	if dry {
		reconcile = launch.PreviewReboot
		expected = launch.OutcomeWouldCreate
	} else {
		admission, err := admitZapGate(root.Base())
		if err != nil {
			return out, err
		}
		defer admission.Release()
	}
	result, reconcileErr := reconcile(req)
	out.targets = reconcileSeatTargets(h.Root, result.Agents)
	if binding, err := launch.LoadBinding(root); err == nil {
		out.current = ghosttyBindingTerminalIDs(binding)
	}
	if delegated && result.Outcome != launch.OutcomeRecovered {
		for i := range out.targets {
			if out.targets[i].Result.Code == 0 {
				out.targets[i].Result.Code = 6
				out.targets[i].Result.ConversationDisposition = launch.DispositionActionRequired
				out.targets[i].Result.Reason = launch.RebootReasonSeatRecoveryUnavailable
			}
		}
	}
	if reconcileErr != nil {
		return out, reconcileErr
	}
	if result.AggregateCode != 0 || result.Outcome != expected {
		out.state.Status = "action_required"
		out.state.Reason = result.Reason
		if out.state.Reason == "" {
			out.state.Reason = string(result.Outcome)
		}
		if delegated && result.Outcome == launch.OutcomeAttached {
			out.state.Reason = launch.RebootReasonSeatRecoveryUnavailable
		}
		out.state.Remedy = result.Remedy
		return out, nil
	}
	if !dry {
		out.state.Status = "started"
	}
	return out, nil
}

func mergeResumeSeatRows(rows []resumeRow) bool {
	failed := false
	for i := range rows {
		reason, bad := resumeSeatFailure(rows[i].Seats)
		if !bad {
			continue
		}
		if rows[i].Status != "action_required" {
			rows[i].Status = "action_required"
			rows[i].Reason = "seat_not_ready"
			rows[i].Remedy = reason
		}
		failed = true
	}
	return failed
}

func reconcileSeatTargets(root string, agents []launch.AgentReconcileResult) []resumeSeatTarget {
	targets := make([]resumeSeatTarget, 0, len(agents))
	for _, agent := range agents {
		targets = append(targets, resumeSeatTarget{Root: root, Handle: agent.Handle, Result: agent})
	}
	return targets
}

func ghosttyBindingTerminalIDs(binding launch.BindingRecord) []string {
	if binding.Backend != launch.LauncherGhostty {
		return nil
	}
	seen := map[string]bool{}
	var ids []string
	for _, resource := range binding.Resources.Resources {
		const prefix = "ghostty:v1:terminal:"
		if !strings.HasPrefix(resource.OpaqueID, prefix) || seen[resource.OpaqueID] {
			continue
		}
		seen[resource.OpaqueID] = true
		ids = append(ids, strings.TrimPrefix(resource.OpaqueID, prefix))
	}
	slices.Sort(ids)
	return ids
}

func staleTerminalCandidates(rows []resumeRow) []string {
	previous, current := map[string]bool{}, map[string]bool{}
	for _, row := range rows {
		for _, id := range row.previous {
			previous[id] = true
		}
		for _, id := range row.current {
			current[id] = true
		}
	}
	var candidates []string
	for id := range previous {
		if !current[id] {
			candidates = append(candidates, id)
		}
	}
	slices.Sort(candidates)
	return candidates
}

func resumeStaleTerminals(ctx context.Context, backends map[string]launch.Backend, rows []resumeRow) ([]string, string) {
	candidates := staleTerminalCandidates(rows)
	if len(candidates) == 0 {
		return nil, ""
	}
	backend, ok := backends[launch.LauncherGhostty].(*launch.GhosttyBackend)
	if !ok {
		return nil, "Ghostty backend unavailable"
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	idle, err := backend.IdleTerminals(probeCtx, candidates)
	if err != nil {
		return nil, err.Error()
	}
	return idle, ""
}

func sessionRebootStatus(path, host string, backends map[string]launch.Backend) launch.RebootState {
	id, err := fsq.SnapshotDeliveryRoot(path)
	if err == nil {
		var root *fsq.DeliveryRoot
		root, err = fsq.OpenDeliveryRoot(path, id)
		if err == nil {
			defer func() { _ = root.Close() }()
			return launch.InspectReboot(root, host, backends)
		}
	}
	return launch.RebootState{Status: "action_required", Reason: "root_unverified", Remedy: err.Error()}
}
