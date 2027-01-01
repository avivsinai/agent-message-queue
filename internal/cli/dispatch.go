package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

func dispatchTool(argv []string) ([]byte, error) {
	return dispatchToolWithTimeout(argv, 30*time.Second)
}

func dispatchMedianTool(argv []string) ([]byte, error) {
	return dispatchToolWithTimeout(argv, 2*time.Second)
}

func dispatchToolWithTimeout(argv []string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = time.Second
	raw, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s: %w", argv[0], ctx.Err())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		return raw, fmt.Errorf("%s: %s: %w", argv[0], sanitizeForTTY(strings.TrimSpace(string(exit.Stderr))), exit)
	}
	return raw, err
}

func readWorkspaceOrigin() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return workspace.OriginURL(ctx, ".")
}

func writeDispatchSizeWarning(action string, medianRun func([]string) ([]byte, error), result dispatch.Result) error {
	if result.Tracker != "beads" || (action != "assign" && action != "next") {
		return nil
	}
	item := sanitizeForTTY(result.Item)
	if result.EstimatedMinutes == nil {
		return writeStderr("warning: %s has no estimate; run bd update %s --estimate <minutes>.\n", item, item)
	}
	median, ok := dispatch.ProjectEstimateMedian(medianRun)
	if !ok || float64(*result.EstimatedMinutes) <= 3*median {
		return nil
	}
	return writeStderr("warning: %s has estimate %d minutes, above 3x the project median (%s minutes); split oversized work at creation.\n",
		item, *result.EstimatedMinutes, strconv.FormatFloat(median, 'f', -1, 64))
}

func runDispatch(args []string) error {
	return dispatchWithOrigin(args, dispatchTool, dispatchMedianTool, readWorkspaceOrigin, syncSharedPR)
}

func dispatchWithOrigin(args []string, run, medianRun func([]string) ([]byte, error), readOrigin func() (string, error), syncPR func(dispatch.DispatchPR) error) error {

	if len(args) == 0 || isHelp(args[0]) {
		return printGroupUsage(findCommand("dispatch"))
	}
	action := args[0]
	if action == "next" {
		return dispatchNext(args[1:], run, medianRun)
	}
	if action == "plan" {
		return dispatchPlan(args[1:], time.Now())
	}
	if action != "assign" && action != "move" && action != "park" && action != "finish" && action != "land" {
		return formatUnknownSubcommand("dispatch", action)
	}
	fs := flag.NewFlagSet("dispatch "+action, flag.ContinueOnError)
	common := addCommonFlags(fs)
	r := dispatch.Request{Action: action}
	var body string
	var follow, news time.Duration
	if action == "assign" || action == "move" {
		assigneeHelp := "Local assignee"
		if action == "assign" {
			assigneeHelp = "Local assignee or host/agent (queued, not delivered)"
		}
		fs.StringVar(&r.To, "to", "", assigneeHelp)
		fs.StringVar(&body, "body", "", "Brief text, @file, or - for stdin")
		fs.DurationVar(&follow, "follow-up", 0, followUpHelp)
		fs.DurationVar(&news, "news-within", 0, newsWithinHelp)
	}
	if action == "assign" {
		fs.StringVar(&r.Subject, "subject", "", "Assignment subject")
		fs.BoolVar(&r.Reopen, "reopen", false, "Explicitly start a new assignment after completion or a conflicting tracker assignment")
	}
	if action == "move" || action == "park" || action == "finish" {
		fs.StringVar(&r.Expect, "expect", "", "Opener message ID of the assignment to change")
		fs.StringVar(&r.Reason, "reason", "", "Reason for reassignment or disposition")
	}
	if action == "park" {
		fs.BoolVar(&r.Resume, "resume", false, "End the active wait")
	}
	if action == "land" {
		fs.StringVar(&r.Head, "head", "", "Full reviewed commit ID")
	}
	if action == "finish" || action == "land" {
		fs.IntVar(&r.PR, "pr", 0, "Associated pull request number")
	}
	if action == "finish" {
		fs.StringVar(&r.Disposition, "disposition", "", "done, wontfix, or withdrawn")
	}
	tracker := fs.String("tracker", "auto", "auto, beads, or none")
	description := "Assign, move, park, land, or finish an item using its retained local queue thread. Retry after partial delivery to continue."
	if action == "assign" {
		description += " Assign JSON includes priority and estimated_minutes when available; missing and outlier estimates warn without blocking. The optional median read is capped at 2 seconds. Remote host assignments require a sender completion or news clock; queued is not delivery."
	}
	if action == "park" {
		description += " Park records a named wait on the owner, an outside person, or an outside event and frees the worker; --resume ends that wait. Only the holder or requester may write either event. Review waiting is derived from the handover and needs no park."
	}
	if action == "finish" || action == "land" {
		description += " A verified merged PR records delivery at merge time for the assignee; an exact-head AMQ GO also records review. Replay fills missing events without duplicates. A finish by disposition records no delivery."
	}
	help := usageWithFlags(fs, "amq dispatch "+action+" <work-item> [options]",
		description,
		"Finish requires a verified merged PR or a requester/owner disposition and reason. The assignee cannot finish its own item.")
	args = args[1:]
	if len(args) == 0 {
		return UsageError("work item required")
	}
	if isHelp(args[0]) {
		help()
		return nil
	}
	r.Item = args[0]
	if done, err := parseFlags(fs, args[1:], help); done || err != nil {
		return err
	}
	if _, _, err := format.ParseTaskRef(map[string]any{format.TaskRefKey: r.Item}); err != nil {
		return UsageError("%v", err)
	}
	if flagWasVisited(fs, "expect") && (r.Expect == "" || strings.ContainsFunc(r.Expect, format.IsControl) || fsq.ValidateMessageFilename(r.Expect+".md") != nil) {
		return UsageError("--expect requires an opener message ID")
	}
	if action == "land" && (r.PR <= 0 || !format.IsValidCommitOID(r.Head)) {
		return UsageError("land requires --pr <number> and --head <full commit id>")
	}
	if err := requireMe(common.Me); err != nil {
		return err
	}
	var err error
	r.Actor, err = normalizeHandle(common.Me)
	if err != nil {
		return UsageError("--me: %v", err)
	}
	if pinned := defaultMe(); pinned != "" && pinned != r.Actor {
		return ContextMismatchError("dispatch actor does not match AM_ME")
	}
	if r.Actor == reservedHumanHandle {
		if err := guardOwnerProofWrite(resolveRoot(common.Root), r.Actor); err != nil {
			return err
		}
	}
	if action == "assign" || action == "move" {
		_, routed, routeErr := parseBridgeRecipient(r.To)
		if routeErr != nil {
			return UsageError("--to: %v", routeErr)
		}
		if routed {
			if action == "move" {
				return UsageError("remote host assignments cannot be moved; finish or withdraw the assignment, then reopen it")
			}
		} else if err := fsq.ValidateHandle(r.To); err != nil {
			return UsageError("--to: %v", err)
		}
		if follow < 0 || news < 0 {
			return UsageError("follow-up durations must be nonnegative")
		}
	}
	r.Reason = strings.TrimSpace(r.Reason)
	if action == "move" && (r.Reason == "" || len(r.Reason) > 1024) {
		return UsageError("move requires --reason (up to 1024 bytes)")
	}
	if action == "park" {
		r.Reason = strings.TrimSpace(r.Reason)
	}
	if action == "park" && ((!r.Resume && (r.Reason == "" || len(r.Reason) > 1024)) || (r.Resume && flagWasVisited(fs, "reason"))) {
		return UsageError("park requires --reason (up to 1024 bytes); --resume takes no reason")
	}
	if action == "finish" {
		if flagWasVisited(fs, "pr") && r.PR <= 0 {
			return UsageError("--pr must be positive")
		}
		switch r.Disposition {
		case "":
		case "done":
			if r.Reason == "" || r.PR != 0 {
				return UsageError("a done disposition requires --reason and excludes --pr")
			}
		case "wontfix", "withdrawn":
			if r.Reason == "" {
				return UsageError("a disposition requires --reason")
			}
		default:
			return UsageError("unknown disposition %q", r.Disposition)
		}
	}
	if err := dispatch.ValidateAssignmentTarget(r); err != nil {
		return err
	}
	svc := dispatch.Services{PullRequest: func(item, ref string, n int) (dispatch.DispatchPR, error) {
		return dispatch.ReadDispatchPR(run, readOrigin, item, ref, n, action == "finish")
	}}
	if action == "land" {
		svc.CheckLanding = func(pr dispatch.DispatchPR) error { return dispatch.ReadLandingChecks(run, pr) }
		svc.Merge = func(pr dispatch.DispatchPR) error {
			_, err := run([]string{"gh", "pr", "merge", strconv.Itoa(pr.Number), "--repo", pr.Repo, "--squash", "--match-head-commit", pr.Head})
			return err
		}
		svc.Sync = syncPR
	}
	switch *tracker {
	case "beads":
		svc.Tracker = dispatch.Beads{Run: run, Required: true}
	case "auto":
		if _, err := exec.LookPath("bd"); err == nil {
			svc.Tracker = dispatch.Beads{Run: run}
		} else if !errors.Is(err, exec.ErrNotFound) {
			return err
		}
	case "none":
	default:
		return UsageError("unknown tracker %q", *tracker)
	}
	step := []string{"--me", r.Actor, "--strict"}
	if common.rootExplicit() {
		step = append(step, "--root", common.Root)
	}
	// The outer send step validates the actor and local root even on a retry
	// where the only remaining operation is a tracker write.
	authorization := append([]string{}, step...)
	if r.To != "" {
		authorization = append(authorization, "--to", r.To)
	} else {
		authorization = append(authorization, "--to", r.Actor, "--allow-self")
	}
	return runSendStep(authorization, nil, func(auth outgoingMessage) error {
		r.Root = threadOpenScanRoot(absPath(auth.deliveryRoot))
		if err := checkAssignmentProject(auth.deliveryRoot); err != nil {
			return err
		}
		if action == "land" {
			pin, err := loadSessionPin()
			if err != nil {
				return err
			}
			base, id := localMailboxConfigAuthority(auth.deliveryRoot, pin, false)
			authority := auth.deliveryFS
			if base != "" && base != authority.Base() {
				authority, err = openConfigAuthority(base, id)
				if err != nil {
					return err
				}
				defer func() { _ = authority.Close() }()
			}
			if err := checkRemovedReviewModelOption(authority); err != nil {
				return err
			}
		}
		if body != "" {
			r.Body, err = readBody(body, false)
			if err != nil {
				return err
			}
		}
		svc.Send = func(threadID string, msg dispatch.Message) (string, error) {
			if action == "assign" && strings.Contains(msg.To, "/") && follow <= 0 && news <= 0 {
				return "", UsageError("remote assignment requires --follow-up or --news-within")
			}
			return sendDispatchMessage(auth, step, follow, news, threadID, msg)
		}
		svc.RepairClocks = func(opener thread.Entry) error {
			return repairDispatchClocks(auth, follow, news, opener)
		}
		svc.Preflight = func(recipients ...string) error {
			queue := endpointQueue{root: auth.deliveryFS, decls: roster.For(auth.deliveryRoot, classifyRoot(auth.deliveryRoot))}
			return checkEndpointSendPeers(queue, r.Actor, defaultMe(), queue, false, recipients...)
		}
		res, err := dispatch.Run(r, auth.deliveryFS, svc)
		if err != nil && action == "assign" && res.Routed && res.Opener != "" {
			err = errors.Join(err, writeRemoteDispatchInspection(auth.deliveryRoot, r.Actor, res.Opener))
		}
		if common.JSON {
			if err != nil {
				return errors.Join(err, writeJSON(os.Stdout, res))
			}
			if err := writeJSON(os.Stdout, res); err != nil {
				return err
			}
			return writeDispatchSizeWarning(action, medianRun, res)
		}
		if res.Landing != nil && res.Landing.SyncError != "" {
			if warnErr := writeStderr("warning: shared checkout sync failed: %s\n", sanitizeForTTY(res.Landing.SyncError)); warnErr != nil {
				return errors.Join(err, warnErr)
			}
		}
		if err != nil {
			if res.Landing != nil && res.Landing.Merged {
				return fmt.Errorf("PR #%d merged; %s failed: %w", r.PR, res.FailedLeg, err)
			}
			return err
		}
		if action == "park" {
			verb := "parked"
			if r.Resume {
				verb = "resumed"
			}
			return writeStdout("%s: %s (event %s).\n", sanitizeForTTY(r.Item), verb, res.ParkEvent)
		}
		if action == "land" {
			return writeStdout("%s: merged #%d at %s and recorded finish (shared checkout synced=%t, request closed=%t).\n", sanitizeForTTY(r.Item), r.PR, res.Landing.Commit, res.Landing.Synced, res.BusClosed)
		}
		if action == "finish" {
			return writeStdout("%s: finish recorded; request closed=%t. Worktree cleanup belongs to %s.\n", sanitizeForTTY(r.Item), res.BusClosed, res.Assignee)
		}
		if res.Routed {
			if err := writeStdout("%s: queued for %s (request %s, tracker %s); queued is not a delivery receipt\n", sanitizeForTTY(r.Item), res.Assignee, res.Opener, res.Tracker); err != nil {
				return err
			}
			return writeDispatchSizeWarning(action, medianRun, res)
		}
		if err := writeStdout("%s: assigned to %s (request %s, tracker %s)\n", sanitizeForTTY(r.Item), res.Assignee, res.Opener, res.Tracker); err != nil {
			return err
		}
		return writeDispatchSizeWarning(action, medianRun, res)
	})
}

// A managed queue can be pinned while the seat changes directory. Bind the
// tracker and GitHub origin selected by cwd to the queue's configured project.
func checkAssignmentProject(root string) error {
	rc, err := findAmqrcForRoot(root)
	if errors.Is(err, errAmqrcNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return checkAssignmentProjectConfig(rc)
}

func checkAssignmentProjectConfig(rc amqrcResult) error {
	if rc.Dir == "" {
		return nil
	}
	if _, inGit := gitWorktreeRootFrom(rc.Dir); !inGit {
		return nil
	}
	project, err := workspace.List(rc.Dir)
	if err != nil {
		return err
	}
	current, err := workspace.List(".")
	if err != nil {
		return err
	}
	if len(current) == 0 || len(project) == 0 || current[0] != project[0] {
		return fmt.Errorf("current repository differs from the assignment queue project at %s", rc.Dir)
	}
	return nil
}

func syncSharedPR(pr dispatch.DispatchPR) error {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	return workspace.SyncMerged(ctx, ".", pr.Origin, pr.Base, pr.Commit)
}

func sendDispatchMessage(auth outgoingMessage, step []string, follow, news time.Duration, threadID string, msg dispatch.Message) (string, error) {
	args := append([]string{}, step...)
	args = append(args, "--to", msg.To, "--thread", threadID, "--subject", msg.Subject, "--kind", msg.Kind)
	if msg.To == auth.me && (msg.Context[format.DispatchPullRequester] != nil || strings.HasPrefix(msg.Label, "task:")) {
		args = append(args, "--allow-self")
	}
	if msg.Ref != "" {
		args = append(args, "--refs", msg.Ref)
	}
	if msg.Label != "" {
		args = append(args, "--labels", msg.Label)
	}
	if msg.Notify != "" {
		args = append(args, "--notify", msg.Notify)
	}
	if msg.Context != nil {
		raw, err := json.Marshal(msg.Context)
		if err != nil {
			return "", err
		}
		args = append(args, "--context", string(raw))
	}
	if msg.Kind == format.KindTodo {
		args = append(args, "--follow-up", follow.String(), "--news-within", news.String())
	}
	var id string
	err := runAdmittedSendStep(args, nil, &auth, func(m outgoingMessage) error {
		if err := auth.deliveryFS.VerifyBase(); err != nil {
			return err
		}
		m.body = msg.Body
		out, err := sendOutgoingAuthorized(m)
		id = out.ID
		if m.targetHost != "" && !out.OutboxWritten {
			id = ""
		}
		return errors.Join(err, out.OutboxErr, out.ClockErr)
	})
	return id, err
}
