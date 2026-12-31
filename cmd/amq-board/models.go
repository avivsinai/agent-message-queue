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

const exitModelsGateNotDue = 3

type modelsOptions struct {
	since   string
	gate    string
	auditor string
	sample  int
	tasks   bool
	json    bool
	help    bool
}

// modelsHistorySource is the collector seam. The current window and clock are
// explicit so quality verification never silently borrows another interval.
type modelsHistorySource func(board.Snapshot, time.Time, time.Time) (board.ModelHistory, error)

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
	state, _, cfg, fresh, err := readPublishedSnapshot(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board models:", err)
		return exitcode.GetExitCode(err)
	}
	if cfg.Usage.Enabled {
		store, historyErr := readHistoryViewStore()
		// No usage store exists before the first collection.
		if historyErr == nil || errors.Is(historyErr, os.ErrNotExist) {
			state = attachModelCostHistory(state, store, cfg.Usage.Config.Prices, time.Now())
		} else {
			state = state.WithModelCostHistory(nil, true)
			fmt.Fprintln(os.Stderr, "amq-board models: exact usage history is unavailable; task cost coverage is incomplete")
		}
	}
	return modelsPublishedAt(opts, state, cfg, fresh, time.Now(), func(state board.Snapshot, since, until time.Time) (board.ModelHistory, error) {
		return state.ModelHistory(since, until)
	})
}

func parseModelsOptions(args []string) (modelsOptions, int) {
	opts := modelsOptions{since: "7d"}
	flags := flag.NewFlagSet("amq-board models", flag.ContinueOnError)
	flags.StringVar(&opts.since, "since", opts.since, "measure model quality in this duration")
	flags.StringVar(&opts.gate, "gate", "", "scheduler gate: tuner or audit")
	flags.StringVar(&opts.auditor, "auditor", "", "model excluded from its own audit sample")
	flags.IntVar(&opts.sample, "sample", 0, "select this many tasks for an audit")
	flags.BoolVar(&opts.tasks, "tasks", false, "include task lineage (requires --json)")
	flags.BoolVar(&opts.json, "json", false, "print model history as JSON")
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
	if opts.gate != "" && opts.tasks {
		fmt.Fprintln(os.Stderr, "amq-board models: --gate and --tasks are exclusive")
		return opts, exitUsage
	}
	if opts.tasks && !opts.json {
		fmt.Fprintln(os.Stderr, "amq-board models: --tasks needs --json")
		return opts, exitUsage
	}
	if opts.sample != 0 && !opts.tasks {
		fmt.Fprintln(os.Stderr, "amq-board models: --sample needs --tasks and --json")
		return opts, exitUsage
	}
	if opts.sample != 0 && opts.sample < board.ModelsAuditTaskThreshold {
		fmt.Fprintf(os.Stderr, "amq-board models: --sample needs at least %d tasks\n", board.ModelsAuditTaskThreshold)
		return opts, exitUsage
	}
	return opts, 0
}

func modelsPublishedAt(opts modelsOptions, state board.Snapshot, cfg board.FileConfig, fresh board.Freshness, now time.Time, source modelsHistorySource) int {
	period, _ := board.ParseDuration(opts.since)
	if err := board.CheckFreshnessAt(board.Snapshot{Generation: state.Generation, PublishedAt: state.PublishedAt}, cfg.Board, now, fresh); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board models:", err)
		return exitGeneral
	}
	now = state.SourceObservedAt(fresh)
	if err := state.EvidenceError(); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board models:", err)
		return exitGeneral
	}
	if source == nil {
		fmt.Fprintln(os.Stderr, "amq-board models: model history collector is not linked")
		return exitGeneral
	}
	until := now
	if opts.tasks || opts.gate == "audit" {
		until = now.UTC().Truncate(period)
	}
	history, err := source(state, until.Add(-period), until)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board models:", err)
		return exitGeneral
	}
	report := history.Report
	printModelHistoryIssues(history)
	if opts.tasks {
		history.Tasks = modelsTasksInWindow(history.Tasks, report.Window)
		if history.Findings == nil {
			history.Findings = []board.ModelFinding{}
		}
		if opts.sample != 0 {
			selected, err := board.SampleTasks(history.Tasks, opts.sample, report.Window, opts.auditor)
			if err != nil {
				fmt.Fprintln(os.Stderr, "amq-board models:", err)
				return exitGeneral
			}
			history.Tasks = selected
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(history); err != nil {
			fmt.Fprintln(os.Stderr, "amq-board models:", err)
			return exitGeneral
		}
		return 0
	}
	if opts.gate != "" {
		var result board.ModelGateResult
		if opts.gate == "audit" {
			result = board.GateAudit(history, report.Window, opts.auditor)
		} else {
			result, err = state.ModelGate(report, opts.gate, now)
		}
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

func printModelHistoryIssues(history board.ModelHistory) {
	if history.InvalidEvents == 0 {
		return
	}
	ids := make([]string, 0, min(3, len(history.Issues)))
	for _, issue := range history.Issues {
		id, _, _ := strings.Cut(issue, ":")
		if id == "" {
			continue
		}
		ids = append(ids, id)
		if len(ids) == 3 {
			break
		}
	}
	if len(ids) > 0 {
		fmt.Fprintf(os.Stderr, "amq-board models: invalid model events: %s\n", strings.Join(ids, ", "))
	}
}

func modelsTasksInWindow(tasks []board.ModelTask, window board.ModelsWindow) []board.ModelTask {
	result := make([]board.ModelTask, 0, len(tasks))
	for _, task := range tasks {
		if task.DeliveredAt != nil && !task.DeliveredAt.Before(window.Since) && task.DeliveredAt.Before(window.Until) {
			result = append(result, task)
		}
	}
	return result
}
