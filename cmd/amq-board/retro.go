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
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

func runRetro(args []string) int {
	flags := flag.NewFlagSet("amq-board retro", flag.ContinueOnError)
	since := flags.String("since", "14d", "measure requests opened in this duration")
	compare := flags.Bool("compare", false, "compare with the preceding equal-length window")
	reviews := flags.Bool("reviews", false, "include typed reviewer verdict cycles")
	asJSON := flags.Bool("json", false, "print request history as JSON")
	assign := flags.String("assign", "", "assign a typed fix metric: closed, seat_done_median, seat_done_max, owner_wait_total, owner_wait_max")
	target := flags.String("target", "", "numerical target for --assign")
	owner := flags.String("owner", "", "owner handle for the assigned fix")
	seat := flags.String("seat", "", "optional seat scope, required for seat wait metrics")
	window := flags.String("window", "14d", "baseline and verification duration with --assign")
	gate := flags.String("gate", "", "check a proposal gate: owner-audit")
	auditBatch := flags.Bool("owner-audit-batch", false, "emit one owner-audit batch without sending it")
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
	if *gate != "" || *auditBatch {
		if (*gate != "" && *gate != "owner-audit") || (*auditBatch && (*gate != "" || !*asJSON)) || *assign != "" || *compare || *reviews || *since != "14d" || *target != "" || *owner != "" || *seat != "" || *window != "14d" {
			fmt.Fprintln(os.Stderr, "amq-board retro: owner-audit gates accept only --json with the default window")
			return exitUsage
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		state, _, cfg, fresh, err := readPublishedSnapshot(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "amq-board retro:", err)
			return exitcode.GetExitCode(err)
		}
		return retroOwnerAuditAt(state, cfg, fresh, time.Now(), *asJSON, *auditBatch)
	}
	if *assign != "" {
		if *reviews {
			fmt.Fprintln(os.Stderr, "amq-board retro: --assign does not accept --reviews")
			return exitUsage
		}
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
		return exitcode.GetExitCode(err)
	}
	return retroPublishedAtReviews(state, cfg, *since, *asJSON, *compare, *reviews, fresh, time.Now())
}

func retroPublished(state board.Snapshot, cfg board.FileConfig, since string, asJSON bool, now time.Time) int {
	return retroPublishedAt(state, cfg, since, asJSON, false, board.Freshness{}, now)
}

func retroPublishedAt(state board.Snapshot, cfg board.FileConfig, since string, asJSON, compare bool, fresh board.Freshness, now time.Time) int {
	return retroPublishedAtReviews(state, cfg, since, asJSON, compare, false, fresh, now)
}

func retroPublishedAtReviews(state board.Snapshot, cfg board.FileConfig, since string, asJSON, compare, reviews bool, fresh board.Freshness, now time.Time) int {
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
	reviewFor := func(since, until time.Time) (board.RetroReviewReport, bool) {
		report, reportErr := state.RetroReviewReport(since, until)
		if reportErr != nil {
			fmt.Fprintln(os.Stderr, "amq-board retro:", reportErr)
			return report, false
		}
		return report, true
	}
	if compare {
		comparison := state.RetroComparison(now.Add(-period), now, cfg.Board)
		currentRoutes, previousRoutes := retroAskRoutesForCompare(state, comparison.Current, comparison.Previous)
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if reviews {
				current, currentOK := reviewFor(comparison.Current.Since, comparison.Current.Until)
				previous, previousOK := reviewFor(comparison.Previous.Since, comparison.Previous.Until)
				if !currentOK || !previousOK {
					return exitGeneral
				}
				comparison.Current.Reviews = &current
				comparison.Previous.Reviews = &previous
			}
			err = enc.Encode(struct {
				Schema      string    `json:"schema"`
				GeneratedAt time.Time `json:"generated_at"`
				PublishedAt time.Time `json:"published_at"`
				board.RetroComparison
				CurrentAskRoutes      []retroAskRouteSeat `json:"current_ask_routes"`
				PreviousAskRoutes     []retroAskRouteSeat `json:"previous_ask_routes"`
				CurrentAskRouteFacts  retroAskRouteFacts  `json:"current_ask_route_facts"`
				PreviousAskRouteFacts retroAskRouteFacts  `json:"previous_ask_route_facts"`
			}{
				Schema: board.RetroComparisonSchema, GeneratedAt: now, PublishedAt: state.SourceObservedAt(fresh),
				RetroComparison: comparison, CurrentAskRoutes: currentRoutes.routes, PreviousAskRoutes: previousRoutes.routes,
				CurrentAskRouteFacts: currentRoutes.facts, PreviousAskRouteFacts: previousRoutes.facts,
			})
		} else {
			err = state.WriteRetroComparison(os.Stdout, comparison, since)
			if err == nil {
				err = writeRetroAskRoutes(os.Stdout, currentRoutes, "Current ask routes:")
			}
			if err == nil {
				err = writeRetroAskRoutes(os.Stdout, previousRoutes, "Previous ask routes:")
			}
			if reviews && err == nil {
				current, currentOK := reviewFor(comparison.Current.Since, comparison.Current.Until)
				previous, previousOK := reviewFor(comparison.Previous.Since, comparison.Previous.Until)
				if !currentOK || !previousOK {
					return exitGeneral
				}
				if err = board.WriteRetroReviewText(os.Stdout, current); err == nil {
					err = board.WriteRetroReviewText(os.Stdout, previous)
				}
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "amq-board retro:", err)
			return exitGeneral
		}
		return 0
	}
	view := state.Retro(now.Add(-period), now, cfg.Board)
	askRoutes := retroAskRoutes(state, view.Since, now)
	if asJSON {
		view.OwnerAudits = state.ProjectOwnerAudits()
		if reviews {
			report, ok := reviewFor(view.Since, now)
			if !ok {
				return exitGeneral
			}
			view.Reviews = &report
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(struct {
			Schema      string    `json:"schema"`
			GeneratedAt time.Time `json:"generated_at"`
			PublishedAt time.Time `json:"published_at"`
			board.RetroView
			AskRoutes     []retroAskRouteSeat `json:"ask_routes"`
			AskRouteFacts retroAskRouteFacts  `json:"ask_route_facts"`
		}{
			Schema: board.RetroSchema, GeneratedAt: now, PublishedAt: state.SourceObservedAt(fresh),
			RetroView: view, AskRoutes: askRoutes.routes, AskRouteFacts: askRoutes.facts,
		})
	} else {
		err = state.WriteRetroText(os.Stdout, view, since)
		if err == nil {
			err = board.WriteRetroFixReports(os.Stdout, state.RetroFixReports(view.Since, now, cfg.Board, now))
		}
		if err == nil {
			err = writeRetroAskRoutes(os.Stdout, askRoutes, "Ask routes:")
		}
		if reviews && err == nil {
			report, ok := reviewFor(view.Since, now)
			if !ok {
				return exitGeneral
			}
			err = board.WriteRetroReviewText(os.Stdout, report)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board retro:", err)
		return exitGeneral
	}
	return 0
}
