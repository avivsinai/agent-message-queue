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

func runRetro(args []string) int {
	flags := flag.NewFlagSet("amq-board retro", flag.ContinueOnError)
	since := flags.String("since", "14d", "measure requests opened in this duration")
	compare := flags.Bool("compare", false, "compare with the preceding equal-length window")
	asJSON := flags.Bool("json", false, "print request history as JSON")
	assign := flags.String("assign", "", "assign a typed fix metric: closed, seat_done_median, seat_done_max, owner_wait_total, owner_wait_max")
	target := flags.String("target", "", "numerical target for --assign")
	owner := flags.String("owner", "", "owner handle for the assigned fix")
	seat := flags.String("seat", "", "optional seat scope, required for seat wait metrics")
	window := flags.String("window", "14d", "baseline and verification duration with --assign")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "amq-board retro: unexpected arguments: %s\n", strings.Join(flags.Args(), " "))
		return exitUsage
	}
	if *assign != "" {
		if *asJSON || *compare {
			fmt.Fprintln(os.Stderr, "amq-board retro: --assign does not accept --json or --compare")
			return exitUsage
		}
		return runRetroAssign(context.Background(), *assign, *target, *owner, *seat, *window)
	}
	if *target != "" || *owner != "" || *seat != "" || *window != "14d" {
		fmt.Fprintln(os.Stderr, "amq-board retro: --target, --owner, --seat and --window require --assign")
		return exitUsage
	}
	period, err := board.ParseDuration(*since)
	if err != nil || period <= 0 {
		fmt.Fprintf(os.Stderr, "amq-board retro: --since needs a positive duration, got %q\n", *since)
		return exitUsage
	}
	if *compare && period > board.RetroComparisonMaxPeriod {
		fmt.Fprintf(os.Stderr, "amq-board retro: --compare cannot form two adjacent windows from %q\n", *since)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	state, _, cfg, fresh, err := readPublishedSnapshot(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board retro:", err)
		return exitGeneral
	}
	return retroPublishedAt(state, cfg, *since, *asJSON, *compare, fresh, time.Now())
}

func retroPublished(state board.Snapshot, cfg board.FileConfig, since string, asJSON bool, now time.Time) int {
	return retroPublishedAt(state, cfg, since, asJSON, false, board.Freshness{}, now)
}

func retroPublishedAt(state board.Snapshot, cfg board.FileConfig, since string, asJSON, compare bool, fresh board.Freshness, now time.Time) int {
	period, _ := board.ParseDuration(since)
	// Retro reports measured history, not a deliberately historical view:
	// over-age input refuses through check's binding.
	if err := board.CheckFreshnessAt(board.Snapshot{Generation: state.Generation, PublishedAt: state.PublishedAt}, cfg.Board, now, fresh); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board retro:", err)
		return exitGeneral
	}
	if err := state.EvidenceError(); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board retro:", err)
		return exitGeneral
	}
	var err error
	if compare {
		comparison := state.RetroComparison(now.Add(-period), now, cfg.Board)
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			err = enc.Encode(struct {
				Schema      string    `json:"schema"`
				GeneratedAt time.Time `json:"generated_at"`
				PublishedAt time.Time `json:"published_at"`
				board.RetroComparison
			}{board.RetroComparisonSchema, now, state.SourceObservedAt(fresh), comparison})
		} else {
			err = state.WriteRetroComparison(os.Stdout, comparison, since)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "amq-board retro:", err)
			return exitGeneral
		}
		return 0
	}
	view := state.Retro(now.Add(-period), now, cfg.Board)
	if asJSON {
		view.OwnerAudits = state.ProjectOwnerAudits()
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(struct {
			Schema      string    `json:"schema"`
			GeneratedAt time.Time `json:"generated_at"`
			PublishedAt time.Time `json:"published_at"`
			board.RetroView
		}{board.RetroSchema, now, state.SourceObservedAt(fresh), view})
	} else {
		err = state.WriteRetroText(os.Stdout, view, since)
		if err == nil {
			err = board.WriteRetroFixReports(os.Stdout, state.RetroFixReports(view.Since, now, cfg.Board, now))
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board retro:", err)
		return exitGeneral
	}
	return 0
}
