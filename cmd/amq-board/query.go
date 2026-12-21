package main

import (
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
)

var queryCommands = []string{"review-models", "reviewer-capacity", "stale-settled"}

func runBoardQuery(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintf(os.Stderr, "Usage: amq-board query <%s> --root DIR [options]\n", strings.Join(queryCommands, "|"))
		if len(args) == 0 {
			return exitUsage
		}
		return 0
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "review-models":
		return runQueryReviewModels(rest, stdin, stdout)
	case "reviewer-capacity":
		return runQueryReviewerCapacity(rest, stdout)
	case "stale-settled":
		return runQueryStaleSettled(rest, stdout)
	default:
		fmt.Fprintf(os.Stderr, "amq-board query: unknown query %q\n", sub)
		return exitUsage
	}
}

func runQueryReviewModels(args []string, stdin io.Reader, stdout io.Writer) int {
	fs := flag.NewFlagSet("amq-board query review-models", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", "", "canonical base AMQ root")
	identity := fs.String("identity", "", "expected physical identity of --root")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if strings.TrimSpace(*root) == "" {
		fmt.Fprintln(os.Stderr, "amq-board query review-models: --root is required")
		return exitUsage
	}
	var events []boardcontract.ReviewModelEvent
	if stdin != nil {
		raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
		if err != nil {
			fmt.Fprintf(os.Stderr, "amq-board query review-models: read stdin: %v\n", err)
			return exitGeneral
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &events); err != nil {
				fmt.Fprintf(os.Stderr, "amq-board query review-models: parse events: %v\n", err)
				return exitUsage
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := board.QueryReviewModels(ctx, *root, *identity, events)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitGeneral
	}
	if err := json.NewEncoder(stdout).Encode(resp); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitGeneral
	}
	return 0
}

func runQueryReviewerCapacity(args []string, stdout io.Writer) int {
	fs := flag.NewFlagSet("amq-board query reviewer-capacity", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", "", "canonical base AMQ root")
	identity := fs.String("identity", "", "expected physical identity of --root")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if strings.TrimSpace(*root) == "" {
		fmt.Fprintln(os.Stderr, "amq-board query reviewer-capacity: --root is required")
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := board.QueryReviewerCapacity(ctx, *root, *identity)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitGeneral
	}
	if err := json.NewEncoder(stdout).Encode(resp); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitGeneral
	}
	return 0
}

func runQueryStaleSettled(args []string, stdout io.Writer) int {
	fs := flag.NewFlagSet("amq-board query stale-settled", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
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
		fmt.Fprintln(os.Stderr, "amq-board query stale-settled: --root, --me, and --target-root are required")
		return exitUsage
	}
	budget := 60 * time.Second
	if *dryRun {
		budget = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	resp, err := board.QueryStaleSettled(ctx, *root, *identity, *me, *session, *targetRoot, owedBy, *dryRun)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitGeneral
	}
	if err := json.NewEncoder(stdout).Encode(resp); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitGeneral
	}
	return 0
}
