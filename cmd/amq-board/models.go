package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

const exitModelsGateNotDue = 3

type modelsOptions struct {
	since string
	gate  string
	json  bool
	help  bool
}

// modelsReportSource is the collector seam. The current window and clock are
// explicit so quality verification never silently borrows another interval.
type modelsReportSource func(board.Snapshot, time.Time, time.Time) (board.ModelsReport, error)

func runModels(args []string) int {
	opts, code := parseModelsOptions(args)
	if code != 0 {
		return code
	}
	if opts.help {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	state, cfg, fresh, err := readPublishedSnapshot(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board models:", err)
		return exitGeneral
	}
	// SHORTCUT: PR2's collector supplies the source; a standalone quality
	// build fails visibly rather than fabricating model history.
	return modelsPublishedAt(opts, state, cfg, fresh, time.Now(), nil)
}

func parseModelsOptions(args []string) (modelsOptions, int) {
	opts := modelsOptions{since: "7d"}
	flags := flag.NewFlagSet("amq-board models", flag.ContinueOnError)
	flags.StringVar(&opts.since, "since", opts.since, "measure model quality in this duration")
	flags.StringVar(&opts.gate, "gate", "", "scheduler gate: tuner or audit")
	flags.BoolVar(&opts.json, "json", false, "print the model report as JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			opts.help = true
			return opts, 0
		}
		return opts, exitUsage
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "amq-board models: unexpected arguments: %s\n", strings.Join(flags.Args(), " "))
		return opts, exitUsage
	}
	period, err := board.ParseDuration(opts.since)
	if err != nil || period <= 0 {
		fmt.Fprintf(os.Stderr, "amq-board models: --since needs a positive duration, got %q\n", opts.since)
		return opts, exitUsage
	}
	if opts.gate != "" && opts.gate != "tuner" && opts.gate != "audit" {
		fmt.Fprintf(os.Stderr, "amq-board models: --gate must be tuner or audit, got %q\n", opts.gate)
		return opts, exitUsage
	}
	return opts, 0
}

func modelsPublishedAt(opts modelsOptions, state board.Snapshot, cfg board.FileConfig, fresh board.Freshness, now time.Time, source modelsReportSource) int {
	period, _ := board.ParseDuration(opts.since)
	if err := board.CheckFreshnessAt(board.Snapshot{Generation: state.Generation, PublishedAt: state.PublishedAt}, cfg.Board, now, fresh); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board models:", err)
		return exitGeneral
	}
	if err := state.EvidenceError(); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board models:", err)
		return exitGeneral
	}
	if source == nil {
		fmt.Fprintln(os.Stderr, "amq-board models: model history collector is not linked")
		return exitGeneral
	}
	report, err := source(state, now.Add(-period), now)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board models:", err)
		return exitGeneral
	}
	if opts.gate != "" {
		result, err := state.ModelGate(report, opts.gate, now)
		if err != nil {
			fmt.Fprintln(os.Stderr, "amq-board models:", err)
			return exitGeneral
		}
		if opts.json {
			if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
				fmt.Fprintln(os.Stderr, "amq-board models:", err)
				return exitGeneral
			}
		} else if result.Due {
			fmt.Printf("models --gate %s: due", opts.gate)
			if result.Model != "" {
				fmt.Printf(" · %s %s · %d findings", result.Model, result.Miss, result.Count)
			}
			fmt.Println()
		} else {
			fmt.Printf("models --gate %s: not due (%s)\n", opts.gate, result.Reason)
		}
		if !result.Due {
			return exitModelsGateNotDue
		}
		return 0
	}
	if err := state.AttachQualityChange(&report, now); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board models:", err)
		return exitGeneral
	}
	if opts.json {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintln(os.Stderr, "amq-board models:", err)
			return exitGeneral
		}
		return 0
	}
	if err := board.WriteModelsText(os.Stdout, board.Model{Models: &report}); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board models:", err)
		return exitGeneral
	}
	return 0
}
