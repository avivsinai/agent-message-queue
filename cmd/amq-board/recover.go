package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

func runRecover(args []string, stdin io.Reader, stdout io.Writer) int {
	flags := flag.NewFlagSet("amq-board recover", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	apply := flags.Bool("yes", false, "complete the verified interrupted publication")
	asJSON := flags.Bool("json", false, "print the recovery plan as JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "amq-board recover: unexpected arguments")
		return exitUsage
	}
	dir, err := os.Getwd()
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		store, resolveErr := resolveStore(ctx, newEnv(dir, execRunner{}))
		err = resolveErr
		if err == nil {
			var result board.Recovery
			result, err = store.RecoverPublication(ctx, *apply)
			if err == nil {
				if *asJSON {
					err = json.NewEncoder(stdout).Encode(result)
				} else {
					_, err = fmt.Fprintf(stdout, "publication recovery: %s; journal %s (%s)\n", result.Marker, result.JournalAction, map[bool]string{true: "applied", false: "dry run; rerun with --yes"}[*apply])
				}
			}
		}
	}
	if err != nil {
		var refusal *board.RecoveryRefusal
		if *asJSON && errors.As(err, &refusal) {
			_ = json.NewEncoder(stdout).Encode(map[string]string{"error": "recovery_refused", "reason": refusal.Reason})
		} else {
			fmt.Fprintln(os.Stderr, "amq-board recover:", err)
		}
		return exitcode.GetExitCode(err)
	}
	return 0
}
