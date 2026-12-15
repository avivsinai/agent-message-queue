package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type resumeRow struct {
	Root    string `json:"root"`
	Session string `json:"session"`
	launch.RebootState
}

func runLaunchResumeAll(args []string) error {
	fs := flag.NewFlagSet("launch resume", flag.ContinueOnError)
	all := fs.Bool("all", false, "Inspect all registered launch roots and current-project sessions")
	session := fs.String("session", "", "Inspect one current-project session with --if-generation")
	generation := fs.String("if-generation", "", "Require this exact prior-boot binding generation with --session")
	dry := fs.Bool("dry-run", false, "Report eligibility without launching sessions")
	asJSON := fs.Bool("json", false, "Emit per-session results")
	usage := usageWithFlags(fs, "amq launch resume (--all | --session NAME --if-generation NONCE) [--dry-run] [--json]", "Reopen sessions whose saved terminals are all absent after a proven host reboot.", "Unindexed pre-upgrade roots outside the current project are undiscoverable.")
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
	for _, h := range hints {
		row := resumeRow{Root: h.Root, Session: h.Session}
		state, err := resumeRegistered(h, *dry, strings.TrimSpace(*generation))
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
		contextMismatch = contextMismatch || targeted && (state.Reason == "outside_session_pin" || state.Reason == "outside_selected_root")
		rows = append(rows, row)
		failed = failed || row.Status == "action_required"
	}
	if *asJSON {
		if err := writeJSON(os.Stdout, struct {
			DryRun   bool        `json:"dry_run"`
			Sessions []resumeRow `json:"sessions"`
		}{*dry, rows}); err != nil {
			return err
		}
	} else if len(rows) == 0 {
		return writeStdoutLine("No launch sessions found.")
	} else {
		for _, r := range rows {
			if err := writeStdout("%s  %s  %s  %s\n", r.Root, r.Status, r.Reason, r.Remedy); err != nil {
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

func resumeRegistered(h launch.LaunchRoot, dry bool, expectedGeneration string) (launch.RebootState, error) {
	var empty launch.RebootState
	if h.Problem != "" {
		return empty, errors.New(h.Problem)
	}
	skip := func(reason string) (launch.RebootState, error) {
		return launch.RebootState{Status: "skipped", Reason: reason}, nil
	}
	name := h.Session
	if err := validateSessionName(name); err != nil {
		return empty, err
	}
	pin, err := loadSessionPin()
	if err != nil {
		return empty, err
	}
	if pin.Present {
		mismatch, err := sessionPinMismatchWithPin(h.Root, pin)
		if err != nil {
			return empty, err
		}
		if mismatch != nil || pin.Session != name {
			return skip("outside_session_pin")
		}
	}
	if ambient := strings.TrimSpace(os.Getenv(envRoot)); ambient != "" {
		root, err := filepath.EvalSymlinks(absPath(resolveRoot(ambient)))
		if err != nil {
			return empty, err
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
			return empty, e
		}
		if canonical != p.path {
			return skip("root_changed")
		}
		if p.id != "" {
			current, e := fsq.StableTreeIdentity(canonical)
			if e != nil {
				return empty, e
			}
			if !fsq.SamePersistedTreeIdentity(p.id, current) {
				return skip("root_changed")
			}
		}
	}
	base, err := rebootProjectBase(h.Project)
	if err != nil {
		return empty, err
	}
	if h.Root != filepath.Join(base, name) {
		return empty, fmt.Errorf("session %s is outside the configured queue for %s", name, h.Project)
	}
	if err := guardDeclaredTeamLaunch(base, name); err != nil {
		return empty, err
	}
	id, err := snapshotMailboxDeliveryRoot(h.Root, false, false)
	if err != nil {
		return empty, err
	}
	root, err := fsq.OpenDeliveryRoot(h.Root, id)
	if err != nil {
		return empty, err
	}
	defer func() { _ = root.Close() }()
	if h.RootIdentity != "" {
		live, err := fsq.StableTreeIdentityInfo(root.FileInfo())
		if err != nil {
			return empty, err
		}
		if !fsq.SamePersistedTreeIdentity(h.RootIdentity, live) {
			return skip("root_changed")
		}
	}
	host, _ := launchHostname()
	state := launch.InspectReboot(root, host, launchBackends())
	if state.Status != "eligible" {
		return state, nil
	}
	if expectedGeneration != "" && state.Generation != expectedGeneration {
		return launch.RebootState{Status: "action_required", Reason: "binding_changed", Generation: state.Generation,
			Remedy: "Run amq session list --json and retry with the current eligible generation."}, nil
	}
	declaration := filepath.Join(h.Project, ".amq", "launch.json")
	data, exists, err := readOptionalRegular(declaration)
	if err != nil {
		return empty, err
	}
	if !exists {
		return empty, fmt.Errorf("launch declaration missing at %s", declaration)
	}
	cfg, err := launch.ParseProjectConfig(declaration, data)
	if err != nil {
		return empty, err
	}
	for _, agent := range cfg.Agents {
		if err := requireMailbox(h.Root, agent.Handle); err != nil {
			return empty, err
		}
	}
	req, err := sessionLaunchRequest(h.Project, name, root, cfg)
	if err != nil {
		return empty, err
	}
	req.ResumeOnly = true
	req.Launcher = launch.LauncherAuto
	req.RebootGeneration = state.Generation
	reconcile := launch.Reconcile
	expected := launch.OutcomeCreated
	if dry {
		reconcile = launch.PreviewReboot
		expected = launch.OutcomeWouldCreate
	} else {
		admission, err := admitZapGate(root.Base())
		if err != nil {
			return empty, err
		}
		defer admission.Release()
	}
	result, err := reconcile(req)
	if err != nil {
		return empty, err
	}
	if result.AggregateCode != 0 || result.Outcome != expected {
		state.Status = "action_required"
		state.Reason = result.Reason
		if state.Reason == "" {
			state.Reason = string(result.Outcome)
		}
		state.Remedy = result.Remedy
		return state, nil
	}
	if !dry {
		state.Status = "started"
	}
	return state, nil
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
