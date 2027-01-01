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
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func runLaunchClose(args []string) error {
	fs := flag.NewFlagSet("launch close", flag.ContinueOnError)
	session := fs.String("session", "", "Existing session under the current project")
	root := fs.String("root", "", "Existing named session root under the current project")
	dry := fs.Bool("dry-run", false, "Inspect without stopping seats or closing terminals")
	stop := fs.Bool("stop", false, "Stop verified idle pi, Claude and managed Codex seats. "+launch.CloseStopWarning(true, true))
	removeWorktrees := fs.Bool("remove-worktrees", false, "Remove merged, clean seat worktrees after closing; never force removal")
	wait := fs.Duration("wait", launch.DefaultCloseStopWait, "Wait deadline for --stop seat exit, wake retirement and recovery (1s..120s)")
	nonce := fs.String("if-generation", "", "Require this exact binding generation")
	jsonOut := fs.Bool("json", false, "Emit amq/launch-close/v1")
	usage := usageWithFlags(fs, "amq launch close (--session NAME | --root PATH) [--stop] [--wait DURATION] [--remove-worktrees] [--dry-run] [--if-generation NONCE] [--json]",
		"Close a vacant managed layout and release its binding. Run from the target project, outside the seats being closed.",
		"A live seat, active wake, pending journal, or uncertain terminal ownership requires operator action (exit 6).",
		"With --stop, AMQ asks idle pi seats to exit through their bridge. It checks each Claude session record and types /exit once through its verified terminal wake. Busy seats, open prompts, unverified identities and unsent pi or Claude input prevent the stop.",
		"On macOS, AMQ sends one SIGTERM to an idle native Codex process in its own managed tmux or Rex pane. It checks the saved chat, live local server and terminal wake again before acting. Use --dry-run to see the checks and resume commands.",
		"Seats stop one after another. If a later seat refuses, the layout stays open. Quit that seat by hand and run close again. AMQ verifies the owners and generations of leftover wakes before retiring or recovering them.",
		"With --remove-worktrees, seat worktrees are audited after a successful close. Only merged, clean, unlocked linked worktrees are removed without force; kept paths and reasons are reported without changing the close result.")
	// FlagSet also calls Usage on parse errors. Only an explicit help request
	// prints usage to stdout; JSON errors must remain a single document.
	handled, err := parseFlags(fs, args, func() {})
	if handled {
		usage()
		return err
	}
	if err == nil && (flagWasVisited(fs, "root") == flagWasVisited(fs, "session") || flagWasVisited(fs, "if-generation") && strings.TrimSpace(*nonce) == "") {
		err = UsageError("select exactly one of --session or --root and supply a nonblank value for --if-generation when used")
	}
	if err == nil && flagWasVisited(fs, "wait") && !*stop {
		err = UsageError("--wait requires --stop")
	}
	if err == nil && *stop && (*wait < launch.MinCloseStopWait || *wait > launch.MaxCloseStopWait) {
		err = UsageError("--wait must be between 1s and 120s")
	}
	if *root != "" {
		*session = filepath.Base(filepath.Clean(*root))
	}
	if err == nil {
		if nameErr := validateSessionName(*session); nameErr != nil {
			err = UsageError("invalid session: %v", nameErr)
		}
	}
	coordinatorRouted := false
	coordinatorProjectRoot := ""
	if err == nil && *root == "" {
		record, routed, routeErr := declaredCoordinatorTeam(*session)
		if routeErr != nil {
			err = routeErr
		} else if routed {
			if openErr := requireOpenCoordinatorTeam(record); openErr != nil {
				err = openErr
			} else {
				coordinatorRouted = true
				coordinatorProjectRoot = record.Repo
			}
		}
	}
	result := launch.NewLayoutCloseResult(*session, *dry)
	var admission *zapgate.Handle
	result.RemoveWorktrees = *removeWorktrees
	projectRoot := ""
	if err == nil && *removeWorktrees {
		if coordinatorRouted {
			projectRoot, err = canonicalLaunchCloseProjectPath(coordinatorProjectRoot)
		} else {
			projectRoot, err = discoverLaunchCloseProjectRoot()
		}
	}
	if err == nil {
		var pinned *fsq.DeliveryRoot
		if coordinatorRouted {
			pinned, err = openCoordinatorLaunchCloseSession(*session)
		} else {
			pinned, err = openLaunchCloseSession(*session, *root)
		}
		if err == nil {
			defer func() { _ = pinned.Close() }()
			if !*dry {
				var gateErr error
				admission, gateErr = admitZapGate(pinned.Base())
				if gateErr != nil {
					err = gateErr
				} else {
					defer admission.Release()
				}
			}
		}
		if err == nil {
			caller := ""
			if os.Getenv(envSession) == *session {
				caller = os.Getenv(envMe)
			}
			result = launch.CloseLayout(launch.LayoutCloseRequest{
				Root: pinned, Admission: admission, Session: *session, Generation: *nonce, DryRun: *dry,
				Stop: *stop, Wait: *wait, RemoveWorktrees: *removeWorktrees, ProjectRoot: projectRoot,
				Backends: launchBackends(), CheckRuntime: checkCloseRuntime, PlanStopSeats: planCloseWithWarning, CallerHandle: caller,
			})
			if result.ExitCode == ExitSuccess && !*dry {
				if cleanupErr := cleanupClosedStartupSignals(pinned.Base(), result.Targets); cleanupErr != nil {
					_ = writeStderr("warning: launch closed; startup signal cleanup needs attention: %v\n", cleanupErr)
				}
			}
		}
	}
	if err != nil {
		code := GetExitCode(err)
		result.ExitCode, result.Outcome = code, "error"
		result.Reason = map[int]string{ExitUsage: "invalid_invocation", ExitNotFound: "session_not_found", ExitContextMismatch: "context_mismatch", ExitError: "local_error", ExitActionRequired: "zap_admission_refused"}[code]
		why := err.Error()
		result.Remedy = &why
	}
	if *jsonOut || err != nil && !flagWasVisited(fs, "json") && (slices.Contains(args, "--json") || slices.Contains(args, "--json=true")) {
		if err := writeJSON(os.Stdout, result); err != nil {
			return err
		}
	} else {
		if result.DryRun && result.StopWarning != "" {
			if err := writeStdoutLine(result.StopWarning); err != nil {
				return err
			}
		}
		for _, target := range result.Targets {
			if target.StopPreflight != "" {
				line := target.Handle + ": " + target.StopPreflight
				if target.StopDetail != "" {
					line += ": " + target.StopDetail
				}
				if err := writeStdoutLine(line); err != nil {
					return err
				}
			}
			if target.ResumeCommand != "" && (result.DryRun || target.StopState == "stopped") {
				if err := writeStdoutLine(target.Handle + " resume: " + target.ResumeCommand); err != nil {
					return err
				}
			}
		}
		if result.ExitCode == ExitSuccess {
			if err := writeStdoutLine(result.Outcome); err != nil {
				return err
			}
			for _, worktree := range result.Worktrees {
				line := fmt.Sprintf("worktree %q: %s", worktree.Path, worktree.Outcome)
				if worktree.Reason != "" {
					line += ": " + worktree.Reason
				}
				if err := writeStdoutLine(line); err != nil {
					return err
				}
			}
			if result.WorktreeError != "" {
				return writeStdoutLine("worktrees: " + result.WorktreeError)
			}
		}
	}
	if result.ExitCode != ExitSuccess {
		why := result.Reason
		if result.Remedy != nil {
			why += ": " + *result.Remedy
		}
		return WithExitCode(result.ExitCode, errors.New(why))
	}
	return nil
}

func planCloseWithWarning(req launch.StopSeatsRequest) (launch.StopSeatPlan, string, string, error) {
	plan, handle, reason, err := planStopCloseSeats(req)
	if err == nil && !req.DryRun {
		if warning, handle := launchCloseStopWarning(req.Targets); warning != "" {
			if err := writeStderr("%s\n", warning); err != nil {
				return nil, handle, "stop_warning_failed", err
			}
		}
	}
	return plan, handle, reason, err
}

func launchCloseStopWarning(targets []launch.LayoutCloseTarget) (string, string) {
	handle := ""
	for _, target := range targets {
		if target.StopSeam == launch.StopSeamClaudeTerminal || target.StopSeam == launch.StopSeamCodexSignal {
			handle = target.Handle
			break
		}
	}
	return launch.CloseStopWarning(
		slices.ContainsFunc(targets, func(target launch.LayoutCloseTarget) bool {
			return target.StopSeam == launch.StopSeamClaudeTerminal
		}),
		slices.ContainsFunc(targets, func(target launch.LayoutCloseTarget) bool {
			return target.StopSeam == launch.StopSeamCodexSignal
		}),
	), handle
}

func discoverLaunchCloseProjectRoot() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	if path, present, err := findProjectLaunchJSONPath(); err != nil {
		return "", err
	} else if present {
		return canonicalLaunchCloseProjectPath(filepath.Dir(filepath.Dir(path)))
	}
	if rc, err := findAndLoadAmqrc(); err == nil && rc.Dir != "" {
		return canonicalLaunchCloseProjectPath(rc.Dir)
	} else if err != nil && !errors.Is(err, errAmqrcNotFound) {
		return "", err
	}
	if base := detectAgentMailDir(); base != "" {
		if !filepath.IsAbs(base) {
			base = filepath.Join(cwd, base)
		}
		return canonicalLaunchCloseProjectPath(filepath.Dir(base))
	}
	return canonicalLaunchCloseProjectPath(cwd)
}

func canonicalLaunchCloseProjectPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(absolute)
}

func openLaunchCloseSession(session, explicitRoot string) (*fsq.DeliveryRoot, error) {
	return openLaunchCloseSessionRoute(session, explicitRoot, false)
}

func openCoordinatorLaunchCloseSession(session string) (*fsq.DeliveryRoot, error) {
	return openLaunchCloseSessionRoute(session, "", true)
}

func openLaunchCloseSessionRoute(session, explicitRoot string, coordinatorRouted bool) (*fsq.DeliveryRoot, error) {
	base := detectAgentMailDir()
	rc, err := findAndLoadAmqrc()
	switch {
	case err == nil && rc.Config.Root != "":
		base = teamProjectBase(rc.QueueRoot())
	case err != nil && !errors.Is(err, errAmqrcNotFound):
		return nil, err
	}
	// A queue outside any project tree is named only by the managed pin. The
	// pin checks below still verify its session and tree identities.
	if base == "" {
		pin, err := loadSessionPin()
		if err != nil {
			return nil, err
		}
		if pin.IdentityPin {
			base = pin.BaseRoot
		}
	}
	if base == "" {
		return nil, NotFoundError("the current project has no queue root")
	}
	base = absPath(resolveRoot(base))
	target := filepath.Join(base, session)
	if explicitRoot != "" {
		actual, realBase := canonicalDiagnosticPath(explicitRoot), canonicalDiagnosticPath(base)
		realTarget := filepath.Join(realBase, session)
		if actual == base || actual == realBase {
			return nil, UsageError("--root must select a named session")
		}
		if actual != target && actual != realTarget {
			return nil, ContextMismatchError("session root %s is outside project base %s", actual, base)
		}
	}
	pin, err := loadSessionPin()
	if err != nil {
		return nil, err
	}
	if coordinatorRouted {
		if !pin.IdentityPin || pin.Session == "" || pin.Session == session || pin.BaseRoot != base {
			return nil, ContextMismatchError("coordinator route does not match the managed hub pin")
		}
		if err := verifyRootUnderBase(pin.BaseRoot, pin.BaseRootID, pin.Session, pin.ExpectedRoot, pin.RootID); err != nil {
			return nil, err
		}
	} else {
		mismatch, err := sessionPinMismatchWithPin(target, pin)
		if err != nil {
			return nil, err
		}
		if mismatch != nil {
			return nil, ContextMismatchError("refusing launch close: %s", mismatch.Error())
		}
		if pin.Present && (pin.Session != session || pin.BaseRoot != base) {
			return nil, ContextMismatchError("selected session differs from the managed pin")
		}
	}
	if ambient := strings.TrimSpace(os.Getenv(envRoot)); ambient != "" {
		source := absPath(resolveRoot(ambient))
		mismatch := coordinatorRouted && source != pin.ExpectedRoot
		if !coordinatorRouted {
			mismatch = source != base && source != target || pin.Present && source != pin.ExpectedRoot
		}
		if mismatch {
			return nil, ContextMismatchError("AM_ROOT differs from the selected project or session")
		}
	}
	if _, err := resolveSessionRoot(base, session); err != nil {
		return nil, err
	}
	baseID, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		return nil, err
	}
	if pin.IdentityPin && verifyTreeIdentityInfo(baseID.FileInfo(), pin.BaseRootID) != TreeRelationSame {
		return nil, ContextMismatchError("project base identity changed")
	}
	parent, err := fsq.OpenDeliveryRoot(base, baseID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	child, err := parent.OpenDirectChild(session)
	if err != nil {
		return nil, err
	}
	if !coordinatorRouted && pin.IdentityPin && verifyTreeIdentityInfo(child.FileInfo(), pin.RootID) != TreeRelationSame {
		_ = child.Close()
		return nil, ContextMismatchError("session root identity changed")
	}
	state, err := child.ClassifyLayout()
	if err != nil || state != fsq.LayoutInitialized {
		_ = child.Close()
		if err != nil {
			return nil, err
		}
		return nil, NotFoundError("%s is not an initialized session", session)
	}
	return child, nil
}

func checkCloseRuntime(root *fsq.DeliveryRoot, targets []launch.LayoutCloseTarget) (string, string, error) {
	handles := make(map[string]bool, len(targets))
	for _, t := range targets {
		handles[t.Handle] = true
		wake := inspectWakeLock(root.Base(), t.Handle)
		if !wake.Exists && wake.Status == wakeLockMissing || wakeLockStaleFromProcessExamination(wake) {
			continue
		}
		return t.Handle, "wake_active_or_unverified", fmt.Errorf("wake is %s; inspect %s", wake.Status, wakeInspectRemedy(root.Base(), t.Handle))
	}
	// A managed exec can outlive its terminal. Match records by the pinned
	// queue identity so another session with the same handle cannot interfere.
	record, observation, err := launch.InspectRegisteredExecs(root, handles)
	if err != nil {
		return "", "runtime_unverified", err
	}
	if observation.State == launch.ManagedExecNotRunning {
		return "", "", nil
	}
	if launch.RunsUnderProcess(record.Holder) {
		return record.Me, "caller_in_target_session", errors.New("run close from outside the targeted seat")
	}
	_, why := launch.InspectHolder(record.Holder)
	return record.Me, "seat_live_or_unverified", launch.SeatExitRefusal(record.Me, record.Holder, why)
}
