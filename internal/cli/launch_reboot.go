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
	"github.com/avivsinai/agent-message-queue/internal/remote/mailboxsetup"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

type resumeRow struct {
	Root    string `json:"root"`
	Session string `json:"session"`
	launch.RebootState
	Seats      []resumeSeatRow             `json:"seats,omitempty"`
	PhoneLinks map[string]*phoneLinkResult `json:"phone_links,omitempty"`

	targets      []resumeSeatTarget
	pendingPhone *pendingResumePhoneLink
	phoneLinks   map[string]*phoneLinkResult
}

type pendingResumePhoneLink struct {
	rootPath string
	result   launch.ReconcileResult
	cfg      launch.ProjectConfig
}

type registeredResume struct {
	state        launch.RebootState
	targets      []resumeSeatTarget
	pendingPhone *pendingResumePhoneLink
}

func runLaunchResumeAll(args []string) error {
	fs := flag.NewFlagSet("launch resume", flag.ContinueOnError)
	all := fs.Bool("all", false, "Inspect all registered launch roots and current-project sessions")
	session := fs.String("session", "", "Inspect one current-project session with --if-generation")
	generation := fs.String("if-generation", "", "Require this exact prior-boot binding generation with --session")
	dry := fs.Bool("dry-run", false, "Report eligibility without launching sessions")
	asJSON := fs.Bool("json", false, "Emit per-session results")
	sameBoot := fs.Bool("same-boot", false, "With --all, restore open bindings after crash or hand-closed terminals on the current boot")
	usage := usageWithFlags(fs, "amq launch resume (--all [--same-boot] | --session NAME --if-generation NONCE) [--dry-run] [--json]", "Restore sessions after a proven host reboot and report per-seat readiness with --all.", "With --all --same-boot, also restore crash or hand-closed terminals only when their open binding, absent layout and terminals, and ended seats are proven. A window closed by hand looks the same as a crash, so this explicit flag is required. Only Claude, Codex and Agy teams are covered. Teams with a Pi, Grok, Cursor Agent, OpenCode or ACP seat are not restored yet because coop exec cannot see a hand-restarted seat. Wrapped seats are not restored either. A seat started by hand outside amq coop exec is not seen. Sessions closed with amq launch close stay skipped. Eligible present Ghostty layouts recover only seats with stale holders from the binding's previous boot. Tabs restored under new IDs are not detected; close them by hand. Unindexed pre-upgrade roots outside the current project are undiscoverable.", "With an enrolled AMQ Remote machine-agent credential, live seats get owner mailbox bindings and phone link results as amq launch does: --all emits phone_link on each seat, and --session emits phone_links on the session. Without it, phone files and output stay unchanged.")
	if handled, err := parseFlags(fs, args, usage); handled || err != nil {
		return err
	}
	targeted := *session != ""
	if *all == targeted || fs.NArg() != 0 || targeted && strings.TrimSpace(*generation) == "" || !targeted && *generation != "" {
		return UsageError("launch resume requires --all, or --session NAME with --if-generation NONCE")
	}
	if *sameBoot && !*all {
		return UsageError("launch resume --same-boot requires --all")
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
	contextMismatch := false
	backends := launchBackends()
	for _, h := range hints {
		row := resumeRow{Root: h.Root, Session: h.Session}
		resumed, err := resumeRegistered(h, *dry, strings.TrimSpace(*generation), backends, *sameBoot)
		state := resumed.state
		if err != nil {
			state = launch.RebootState{Status: "action_required", Reason: "resume_failed", Remedy: err.Error()}
		}
		if targeted && state.Status == "skipped" {
			state.Status = "action_required"
			if state.Remedy == "" {
				state.Remedy = "Targeted resume did not start " + *session + ": " + state.Reason + ". Inspect amq session list --json and the launch binding before retrying."
			}
			if state.Reason == "outside_session_pin" || state.Reason == "outside_selected_root" {
				state.Remedy = "Run from that session's own context, or unset AM_SESSION or AM_ROOT and retry from its project."
			}
		}
		row.RebootState = state
		row.targets = resumed.targets
		row.pendingPhone = resumed.pendingPhone
		contextMismatch = contextMismatch || targeted && (state.Reason == "outside_session_pin" || state.Reason == "outside_selected_root")
		rows = append(rows, row)
	}
	if !*dry {
		linkResumedPhones(rows)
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
			seatRows := waitResumeWakeBatch(context.Background(), targets, time.Now().Add(20*time.Second), seatWakeReadyContext)
			for i, target := range targets {
				row := &rows[target.Session]
				row.Seats = append(row.Seats, seatRows[i])
				row.Seats[len(row.Seats)-1].PhoneLink = row.phoneLinks[target.Handle]
			}
		}
		mergeResumeSeatRows(rows)
	} else {
		for i := range rows {
			if len(rows[i].phoneLinks) > 0 {
				rows[i].PhoneLinks = rows[i].phoneLinks
			}
		}
	}
	if *asJSON {
		if err := writeJSON(os.Stdout, struct {
			DryRun   bool        `json:"dry_run"`
			Sessions []resumeRow `json:"sessions"`
		}{DryRun: *dry, Sessions: rows}); err != nil {
			return err
		}
	} else if len(rows) == 0 {
		return writeStdoutLine("No launch sessions found.")
	} else {
		for _, r := range rows {
			if err := writeStdout("%s  %s  %s  %s\n", r.Root, r.Status, r.Reason, sanitizeForTTY(r.Remedy)); err != nil {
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
				if err := writeResumeSeatPhoneLine(seat.Handle, seat.PhoneLink); err != nil {
					return err
				}
			}
			if len(r.Seats) == 0 && len(r.PhoneLinks) > 0 {
				handles := make([]string, 0, len(r.PhoneLinks))
				for handle := range r.PhoneLinks {
					handles = append(handles, handle)
				}
				slices.Sort(handles)
				for _, handle := range handles {
					if err := writeResumeSeatPhoneLine(handle, r.PhoneLinks[handle]); err != nil {
						return err
					}
				}
			}
		}
	}
	if contextMismatch {
		return ContextMismatchError("one or more sessions are outside the pinned context")
	}
	if resumeSessionsFailed(rows) {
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

func resumeRegistered(h launch.LaunchRoot, dry bool, expectedGeneration string, backends map[string]launch.Backend, allowSameBoot bool) (registeredResume, error) {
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
	host, _ := launchHostname()
	options := launch.RebootInspectOptions{AllowSameBoot: allowSameBoot}
	out.state = launch.InspectRebootWithOptions(root, host, backends, options)
	needsHeal := false
	if !dry {
		needsHeal = launch.NeedsRecoveredBootHeal(root, host)
	}
	var admission *zapgate.Handle
	if !dry && (out.state.Status == "eligible" || needsHeal) {
		admission, err = admitZapGate(root.Base())
		if err != nil {
			return out, err
		}
		defer admission.Release()
	}
	if !dry && needsHeal {
		healed, err := launch.HealRecoveredBoot(root, host, expectedGeneration, admission)
		if errors.Is(err, launch.ErrRecoveryBindingChanged) {
			out.state = launch.RebootState{Status: "action_required", Reason: "binding_changed", Generation: out.state.Generation,
				Remedy: "Run amq session list --json and retry with the current eligible generation."}
			return out, nil
		}
		if err != nil {
			return out, err
		}
		if healed {
			out.state = launch.InspectRebootWithOptions(root, host, backends, options)
		}
	}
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
	req.Admission = admission
	req.ResumeOnly = true
	req.AllowSameBootResume = allowSameBoot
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
		for _, agent := range result.Agents {
			if agent.ConversationDisposition != launch.DispositionResumed {
				out.state.Status = "action_required"
				out.state.Reason = launch.RebootReasonSeatRecoveryUnavailable
				out.state.Remedy = launch.SeatRecoveryUnavailableRemedy(name)
				return out, nil
			}
		}
		out.state = launch.RebootState{Status: "eligible", Reason: "recovery_not_previewed", Generation: out.state.Generation}
		return out, nil
	}
	reconcile := launch.Reconcile
	if !delegated {
		req.RebootGeneration = out.state.Generation
	} else {
		req.RecoveryGeneration = out.state.Generation
	}
	if dry {
		reconcile = launch.PreviewReboot
	}
	result, reconcileErr := reconcile(req)
	out.state, out.targets = resumeReconcileOutcome(out.state, h.Root, delegated, dry, result)
	if reconcileErr == nil && !dry && phoneLaunchOutcome(result.Outcome) {
		out.pendingPhone = &pendingResumePhoneLink{rootPath: h.Root, result: result, cfg: cfg}
	}
	if reconcileErr != nil {
		return out, reconcileErr
	}
	return out, nil
}

var resumePhoneOutcomeTimeout = launch.ExecutionOutcomeDeadline

func writeResumeSeatPhoneLine(handle string, link *phoneLinkResult) error {
	if link == nil {
		return nil
	}
	phone := link.State
	if link.State == phoneLinkLinked && link.Name != "" {
		phone = link.Name
	} else if link.Reason != "" {
		phone += " (" + link.Reason + ")"
	}
	return writeStdout("  seat %s  phone  %s\n", handle, phone)
}

func linkResumedPhones(rows []resumeRow) {
	var pending []*resumeRow
	for i := range rows {
		if rows[i].pendingPhone != nil {
			pending = append(pending, &rows[i])
		}
	}
	if len(pending) == 0 {
		return
	}
	configured, err := mailboxsetup.Configured()
	if err != nil {
		reason := sanitizeForTTY(err.Error())
		for _, row := range pending {
			row.phoneLinks = unavailablePhoneLinks(&row.pendingPhone.result, reason)
		}
		return
	}
	if !configured {
		return
	}
	deadline := time.Now().Add(resumePhoneOutcomeTimeout)
	for _, row := range pending {
		p := row.pendingPhone
		id, err := snapshotMailboxDeliveryRoot(p.rootPath, false, false)
		if err != nil {
			row.phoneLinks = unavailablePhoneLinks(&p.result, sanitizeForTTY(err.Error()))
			continue
		}
		dr, err := fsq.OpenDeliveryRoot(p.rootPath, id)
		if err != nil {
			row.phoneLinks = unavailablePhoneLinks(&p.result, sanitizeForTTY(err.Error()))
			continue
		}
		before := make(map[string]bool, len(p.result.Agents))
		for _, agent := range p.result.Agents {
			if phoneLiveAgent(agent) {
				before[agent.Handle] = true
			}
		}
		launch.ReportExecutionStarts(context.Background(), dr, &p.result, max(0, time.Until(deadline)))
		links := linkLaunchPhone(&p.result, dr, p.cfg)
		_ = dr.Close()
		for _, agent := range p.result.Agents {
			if !before[agent.Handle] || phoneLiveAgent(agent) {
				continue
			}
			reason := agent.Reason
			if reason == "" {
				reason = "execution_unconfirmed"
			}
			if links == nil {
				links = make(map[string]*phoneLinkResult)
			}
			links[agent.Handle] = &phoneLinkResult{
				State:  mailboxsetup.StateUnavailable,
				Reason: sanitizeForTTY(reason),
			}
		}
		row.phoneLinks = links
	}
}

func unavailablePhoneLinks(result *launch.ReconcileResult, reason string) map[string]*phoneLinkResult {
	if result == nil || result.Plan == nil {
		return nil
	}
	plans := make(map[string]bool, len(result.Plan.Agents))
	for _, plan := range result.Plan.Agents {
		plans[plan.Handle] = true
	}
	var out map[string]*phoneLinkResult
	for _, agent := range result.Agents {
		if !phoneLiveAgent(agent) || !plans[agent.Handle] {
			continue
		}
		if out == nil {
			out = make(map[string]*phoneLinkResult)
		}
		out[agent.Handle] = &phoneLinkResult{State: mailboxsetup.StateUnavailable, Reason: reason}
	}
	return out
}

func resumeReconcileOutcome(state launch.RebootState, root string, delegated, dry bool, result launch.ReconcileResult) (launch.RebootState, []resumeSeatTarget) {
	targets := reconcileSeatTargets(root, result.Agents)
	if delegated && result.Outcome == launch.OutcomeAttached {
		for i := range targets {
			if targets[i].Result.Code == 0 {
				targets[i].Result.Code = 6
				targets[i].Result.ConversationDisposition = launch.DispositionActionRequired
				targets[i].Result.Reason = launch.RebootReasonSeatRecoveryUnavailable
			}
		}
	}
	expected := launch.OutcomeCreated
	if delegated {
		expected = launch.OutcomeRecovered
	}
	if dry {
		expected = launch.OutcomeWouldCreate
	}
	if result.AggregateCode != 0 || result.Outcome != expected {
		state.Status = "action_required"
		state.Reason = result.Reason
		if state.Reason == "" {
			state.Reason = string(result.Outcome)
		}
		if delegated && result.Outcome == launch.OutcomeAttached {
			state.Reason = launch.RebootReasonSeatRecoveryUnavailable
		}
		state.Remedy = result.Remedy
		if result.Reason == "launcher_not_available" && result.Evidence != "" {
			state.Remedy = result.Evidence + ". " + result.Remedy
		}
		return state, targets
	}
	if !dry {
		state.Status = "started"
	}
	return state, targets
}

func mergeResumeSeatRows(rows []resumeRow) {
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
	}
}

func resumeSessionsFailed(rows []resumeRow) bool {
	for _, row := range rows {
		if row.Status == "action_required" {
			return true
		}
	}
	return false
}

func reconcileSeatTargets(root string, agents []launch.AgentReconcileResult) []resumeSeatTarget {
	targets := make([]resumeSeatTarget, 0, len(agents))
	for _, agent := range agents {
		targets = append(targets, resumeSeatTarget{Root: root, Handle: agent.Handle, Result: agent})
	}
	return targets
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
