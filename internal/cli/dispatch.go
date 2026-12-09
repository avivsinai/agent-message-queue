package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func dispatchTool(argv []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = time.Second
	raw, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s: %w", argv[0], ctx.Err())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		return raw, fmt.Errorf("%s: %s", argv[0], sanitizeForTTY(strings.TrimSpace(string(exit.Stderr))))
	}
	return raw, err
}

func runDispatch(args []string) error {
	return dispatchWithTools(args, dispatchTool)
}

func dispatchWithTools(args []string, run func([]string) ([]byte, error)) error {

	if len(args) == 0 || isHelp(args[0]) {
		return printGroupUsage(findCommand("dispatch"))
	}
	action := args[0]
	if action != "assign" && action != "move" && action != "finish" {
		return formatUnknownSubcommand("dispatch", action)
	}
	fs := flag.NewFlagSet("dispatch "+action, flag.ContinueOnError)
	common := addCommonFlags(fs)
	r := dispatch.Request{Action: action}
	var body string
	var follow, news time.Duration
	if action != "finish" {
		fs.StringVar(&r.To, "to", "", "Local assignee")
		fs.StringVar(&body, "body", "", "Brief text, @file, or - for stdin")
		fs.DurationVar(&follow, "follow-up", 0, followUpHelp)
		fs.DurationVar(&news, "news-within", 0, newsWithinHelp)
	}
	if action == "assign" {
		fs.StringVar(&r.Subject, "subject", "", "Assignment subject")
	}
	if action != "assign" {
		fs.StringVar(&r.Reason, "reason", "", "Reason for reassignment or disposition")
	}
	if action == "finish" {
		fs.IntVar(&r.PR, "pr", 0, "Associated pull request number")
		fs.StringVar(&r.Disposition, "disposition", "", "done, wontfix, or withdrawn")
	}
	tracker := fs.String("tracker", "auto", "auto, beads, or none")
	help := usageWithFlags(fs, "amq dispatch "+action+" <work-item> [options]",
		"Assign, move, or finish an item using its retained local queue thread. Retry after partial delivery to continue.",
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
	if action != "finish" {
		if err := fsq.ValidateHandle(r.To); err != nil {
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
	if action == "finish" {
		if flagWasVisited(fs, "pr") && r.PR <= 0 {
			return UsageError("--pr must be positive")
		}
		switch r.Disposition {
		case "":
		case "done", "wontfix", "withdrawn":
			if r.Reason == "" || r.PR != 0 {
				return UsageError("a disposition requires --reason and excludes --pr")
			}
		default:
			return UsageError("unknown disposition %q", r.Disposition)
		}
	}
	svc := dispatch.Services{PullRequest: func(item, ref string, n int) (source.DispatchPR, error) {
		return source.ReadDispatchPR(run, item, ref, n)
	}}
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
		if body != "" {
			r.Body, err = readBody(body, false)
			if err != nil {
				return err
			}
		}
		svc.Send = func(threadID string, msg dispatch.Message) (string, error) {
			return sendDispatchMessage(auth, step, follow, news, threadID, msg)
		}
		res, err := dispatch.Run(r, auth.deliveryFS, svc)
		if common.JSON {
			return errors.Join(err, writeJSON(os.Stdout, res))
		}
		if err != nil {
			return err
		}
		if action == "finish" {
			return writeStdout("%s: finish recorded; request closed=%t. Worktree cleanup belongs to %s.\n", sanitizeForTTY(r.Item), res.BusClosed, res.Assignee)
		}
		return writeStdout("%s: assigned to %s (request %s, tracker %s)\n", sanitizeForTTY(r.Item), res.Assignee, res.Opener, res.Tracker)
	})
}

func sendDispatchMessage(auth outgoingMessage, step []string, follow, news time.Duration, threadID string, msg dispatch.Message) (string, error) {
	args := append([]string{}, step...)
	args = append(args, "--to", msg.To, "--thread", threadID, "--subject", msg.Subject, "--kind", msg.Kind)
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
	err := runSendStep(args, nil, func(m outgoingMessage) error {
		if err := auth.deliveryFS.VerifyBase(); err != nil {
			return err
		}
		m.body = msg.Body
		out, err := sendOutgoing(m)
		if err == nil {
			id = out.ID
		}
		return errors.Join(err, out.OutboxErr, out.ClockErr)
	})
	return id, err
}
