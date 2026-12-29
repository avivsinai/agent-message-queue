package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

const defaultTasksWindow = "14d"

type tasksOptions struct {
	help  bool
	since string
	limit int
	out   string
	json  bool
}

func parseTasksOptions(args []string) (tasksOptions, int) {
	opts := tasksOptions{since: defaultTasksWindow, limit: board.DefaultTasksLimit}
	flags := flag.NewFlagSet("amq-board tasks", flag.ContinueOnError)
	flags.StringVar(&opts.since, "since", opts.since, "include tasks finished within this duration")
	flags.IntVar(&opts.limit, "limit", opts.limit, "maximum finished tasks to emit")
	flags.BoolVar(&opts.json, "json", false, "emit JSON (schema amq/board-tasks/v1)")
	out := metricsPathFlag(flags, "out", validateMetricsOutPath)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			opts.help = true
			return opts, 0
		}
		return opts, exitUsage
	}
	opts.out = *out
	if flags.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "amq-board tasks: unexpected arguments: %s\n", strings.Join(flags.Args(), " "))
		return opts, exitUsage
	}
	period, err := board.ParseDuration(opts.since)
	if err != nil || period <= 0 {
		fmt.Fprintf(os.Stderr, "amq-board tasks: --since needs a positive duration, got %q\n", opts.since)
		return opts, exitUsage
	}
	if opts.limit < 1 || opts.limit > board.MaxTasksLimit {
		fmt.Fprintf(os.Stderr, "amq-board tasks: --limit must be between 1 and %d, got %d\n", board.MaxTasksLimit, opts.limit)
		return opts, exitUsage
	}
	return opts, 0
}

func runTasks(args []string) int {
	opts, code := parseTasksOptions(args)
	if code != 0 || opts.help {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	state, _, cfg, fresh, err := readPublishedSnapshot(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board tasks:", err)
		return exitcode.GetExitCode(err)
	}
	now := time.Now()
	period, _ := board.ParseDuration(opts.since)
	taskOpts := board.TaskActivityOptions{Since: period, Limit: opts.limit}
	projection, err := board.PrepareTaskActivity(state, cfg.Board, fresh, now, taskOpts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board tasks:", err)
		return exitGeneral
	}
	history := modelCostHistory{}
	if cfg.Usage.Enabled {
		store, historyErr := readHistoryViewStore()
		if historyErr == nil {
			history, historyErr = readModelCostHistory(store, cfg.Usage.Config.Prices, nil, projection.HistoryFilter())
		}
		if historyErr != nil {
			history.rows = nil
			history.partial = true
		}
	}
	report, err := projection.Project(history.rows, history.partial)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board tasks:", err)
		return exitGeneral
	}
	if err := writeTasksReport(report, opts); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board tasks:", err)
		return exitGeneral
	}
	return 0
}

func exportTasks(state board.Snapshot, cfg board.Config, fresh board.Freshness, now time.Time, opts tasksOptions) error {
	period, err := board.ParseDuration(opts.since)
	if err != nil || period <= 0 {
		return errors.New("invalid tasks window")
	}
	report, err := state.ProjectTaskActivity(cfg, fresh, now, board.TaskActivityOptions{
		Since: period,
		Limit: opts.limit,
	})
	if err != nil {
		return err
	}
	return writeTasksReport(report, opts)
}

func writeTasksReport(report board.TaskActivityReport, opts tasksOptions) error {
	data, err := renderTasks(report, opts.json)
	if err != nil {
		return err
	}
	if opts.out != "" {
		return writeMetricsFile(opts.out, data)
	}
	_, err = os.Stdout.Write(data)
	return err
}

func renderTasks(report board.TaskActivityReport, asJSON bool) ([]byte, error) {
	if asJSON {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(data, '\n'), nil
	}
	return []byte(renderTasksText(report)), nil
}

func renderTasksText(report board.TaskActivityReport) string {
	var b strings.Builder
	stale := ""
	if report.Stale {
		stale = " [stale]"
	}
	fmt.Fprintf(&b, "Tasks (window %s, active %d, history %d)%s\n",
		report.Window.Duration, len(report.Active), len(report.History), stale)
	if len(report.Active) > 0 {
		b.WriteString("Active:\n")
		for _, item := range report.Active {
			label := item.CardID
			if item.BeadID != "" {
				label = item.BeadID
			}
			fmt.Fprintf(&b, "  [%s] %s: %s", item.Stage, label, item.Title)
			if owners := formatTaskOwners(item.Owners); owners != "" {
				fmt.Fprintf(&b, " · %s", owners)
			}
			if item.Model != "" {
				fmt.Fprintf(&b, " · %s", item.Model)
			}
			if item.ElapsedSeconds != nil {
				fmt.Fprintf(&b, " · %s", formatTaskSeconds(*item.ElapsedSeconds))
			}
			if item.Tokens != nil {
				fmt.Fprintf(&b, " · %d tok", item.Tokens.Total)
			}
			if item.USD != nil {
				fmt.Fprintf(&b, " · $%s", strconv.FormatFloat(*item.USD, 'f', 2, 64))
			}
			if item.Reason != "" {
				fmt.Fprintf(&b, " (%s)", item.Reason)
			}
			b.WriteByte('\n')
		}
	}
	if len(report.History) > 0 {
		b.WriteString("History:\n")
		for _, item := range report.History {
			label := item.CardID
			if item.BeadID != "" {
				label = item.BeadID
			}
			fmt.Fprintf(&b, "  [%s] %s: %s", item.Outcome, label, item.Title)
			if owners := formatTaskOwners(item.Owners); owners != "" {
				fmt.Fprintf(&b, " · %s", owners)
			}
			if item.Model != "" {
				fmt.Fprintf(&b, " · %s", item.Model)
			}
			if item.ActiveSeconds != nil {
				fmt.Fprintf(&b, " · active %s", formatTaskSeconds(*item.ActiveSeconds))
			} else if item.WallSeconds != nil {
				fmt.Fprintf(&b, " · wall %s", formatTaskSeconds(*item.WallSeconds))
			}
			if item.Tokens != nil {
				fmt.Fprintf(&b, " · %d tok", item.Tokens.Total)
			}
			if item.USD != nil {
				fmt.Fprintf(&b, " · $%s", strconv.FormatFloat(*item.USD, 'f', 2, 64))
			}
			if item.Reason != "" {
				fmt.Fprintf(&b, " (%s)", item.Reason)
			}
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func formatTaskOwners(owners []board.TaskOwner) string {
	if len(owners) == 0 {
		return ""
	}
	parts := make([]string, 0, len(owners))
	for _, o := range owners {
		if o.Session != "" {
			parts = append(parts, o.Session+"/"+o.Handle)
		} else {
			parts = append(parts, o.Handle)
		}
	}
	return strings.Join(parts, ",")
}

func formatTaskSeconds(secs float64) string {
	d := (time.Duration(secs) * time.Second).Round(time.Second)
	return d.String()
}
