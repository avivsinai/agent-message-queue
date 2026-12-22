package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

func queryErrorExitCode(ctx context.Context, err error) int {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return exitcode.ExitTimeout
	}
	return exitGeneral
}

const maxBoardQueryStdin = 1 << 20

type boardQueryCommand struct {
	name string
	run  func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int
}

var boardQueryCommands = []boardQueryCommand{
	{name: "coordinator", run: func(ctx context.Context, args []string, _ io.Reader, stdout, stderr io.Writer) int {
		return runQueryCoordinator(ctx, args, stdout, stderr)
	}},
	{name: "review-models", run: runQueryReviewModels},
	{name: "reviewer-capacity", run: func(ctx context.Context, args []string, _ io.Reader, stdout, stderr io.Writer) int {
		return runQueryReviewerCapacity(ctx, args, stdout, stderr)
	}},
	{name: "stale-settled", run: func(ctx context.Context, args []string, _ io.Reader, stdout, stderr io.Writer) int {
		return runQueryStaleSettled(ctx, args, stdout, stderr)
	}},
}

func boardQueryUsageList() string {
	names := make([]string, len(boardQueryCommands))
	for i, cmd := range boardQueryCommands {
		names[i] = cmd.name
	}
	return strings.Join(names, "|")
}

func runBoardQuery(args []string, stdin io.Reader, stdout io.Writer) int {
	return runBoardQueryIO(args, stdin, stdout, os.Stderr)
}

func runBoardQueryIO(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runBoardQueryContext(context.Background(), args, stdin, stdout, stderr)
}

func runBoardQueryContext(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		_, _ = fmt.Fprintf(stderr, "Usage: amq-board query <%s> --root DIR [options]\n", boardQueryUsageList())
		if len(args) == 0 {
			return exitUsage
		}
		return 0
	}
	sub := args[0]
	rest := args[1:]
	for _, cmd := range boardQueryCommands {
		if cmd.name == sub {
			return cmd.run(ctx, rest, stdin, stdout, stderr)
		}
	}
	_, _ = fmt.Fprintf(stderr, "amq-board query: unknown query %q\n", sub)
	return exitUsage
}

func runQueryCoordinator(parent context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("amq-board query coordinator", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "", "canonical base AMQ root")
	identity := fs.String("identity", "", "expected physical identity of --root")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if strings.TrimSpace(*root) == "" {
		_, _ = fmt.Fprintln(stderr, "amq-board query coordinator: --root is required")
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	resp, err := board.QueryCoordinator(ctx, *root, *identity)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return queryErrorExitCode(ctx, err)
	}
	if err := json.NewEncoder(stdout).Encode(resp); err != nil {
		_, _ = fmt.Fprintln(stderr, board.PublicCommandDetail("amq-board query coordinator: write output", err))
		return exitGeneral
	}
	return 0
}

func runQueryReviewModels(parent context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("amq-board query review-models", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "", "canonical base AMQ root")
	identity := fs.String("identity", "", "expected physical identity of --root")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if strings.TrimSpace(*root) == "" {
		_, _ = fmt.Fprintln(stderr, "amq-board query review-models: --root is required")
		return exitUsage
	}
	var events []boardcontract.ReviewModelEvent
	if stdin != nil {
		raw, err := io.ReadAll(io.LimitReader(stdin, maxBoardQueryStdin+1))
		if err != nil {
			_, _ = fmt.Fprintln(stderr, board.PublicCommandDetail("amq-board query review-models: read stdin", err))
			return exitGeneral
		}
		if len(raw) > maxBoardQueryStdin {
			_, _ = fmt.Fprintf(stderr, "amq-board query review-models: stdin exceeds %d bytes\n", maxBoardQueryStdin)
			return exitGeneral
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &events); err != nil {
				_, _ = fmt.Fprintln(stderr, "amq-board query review-models: invalid JSON input")
				return exitGeneral
			}
		}
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	resp, err := board.QueryReviewModels(ctx, *root, *identity, events)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return queryErrorExitCode(ctx, err)
	}
	if err := json.NewEncoder(stdout).Encode(resp); err != nil {
		_, _ = fmt.Fprintln(stderr, board.PublicCommandDetail("amq-board query review-models: write output", err))
		return exitGeneral
	}
	return 0
}

func runQueryReviewerCapacity(parent context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("amq-board query reviewer-capacity", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "", "canonical base AMQ root")
	identity := fs.String("identity", "", "expected physical identity of --root")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if strings.TrimSpace(*root) == "" {
		_, _ = fmt.Fprintln(stderr, "amq-board query reviewer-capacity: --root is required")
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	resp, err := board.QueryReviewerCapacity(ctx, *root, *identity)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return queryErrorExitCode(ctx, err)
	}
	if err := json.NewEncoder(stdout).Encode(resp); err != nil {
		_, _ = fmt.Fprintln(stderr, board.PublicCommandDetail("amq-board query reviewer-capacity: write output", err))
		return exitGeneral
	}
	return 0
}

func runQueryStaleSettled(parent context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("amq-board query stale-settled", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "", "canonical base AMQ root")
	identity := fs.String("identity", "", "expected physical identity of --root")
	me := fs.String("me", "", "caller handle")
	session := fs.String("session", "", "caller session")
	targetRoot := fs.String("target-root", "", "caller queue root")
	dryRun := fs.Bool("dry-run", false, "read view without freshness enforcement")
	var owedBy []string
	fs.Func("owed-by", "filter to participant handle (repeatable)", func(v string) error {
		owedBy = append(owedBy, v)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if strings.TrimSpace(*root) == "" || strings.TrimSpace(*me) == "" || strings.TrimSpace(*targetRoot) == "" {
		_, _ = fmt.Fprintln(stderr, "amq-board query stale-settled: --root, --me, and --target-root are required")
		return exitUsage
	}
	budget := 60 * time.Second
	if *dryRun {
		budget = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	resp, err := board.QueryStaleSettled(ctx, *root, *identity, *me, *session, *targetRoot, owedBy, *dryRun)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return queryErrorExitCode(ctx, err)
	}
	if err := json.NewEncoder(stdout).Encode(resp); err != nil {
		_, _ = fmt.Fprintln(stderr, board.PublicCommandDetail("amq-board query stale-settled: write output", err))
		return exitGeneral
	}
	return 0
}
