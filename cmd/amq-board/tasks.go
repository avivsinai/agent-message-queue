package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"golang.org/x/text/unicode/norm"
)

const defaultTasksWindow = "14d"

type tasksOptions struct {
	help         bool
	since        string
	limit        int
	out          string
	metricsOut   string
	refreshAfter time.Duration
	json         bool
}

func parseTasksOptions(args []string) (tasksOptions, int) {
	opts := tasksOptions{since: defaultTasksWindow, limit: board.DefaultTasksLimit}
	flags := flag.NewFlagSet("amq-board tasks", flag.ContinueOnError)
	flags.StringVar(&opts.since, "since", opts.since, "include tasks finished within this duration")
	flags.IntVar(&opts.limit, "limit", opts.limit, "maximum finished tasks to emit")
	flags.BoolVar(&opts.json, "json", false, "emit JSON (schema amq/board-tasks/v1)")
	flags.Func("request-refresh-after", "ask the watcher for a source pass when the snapshot reaches this age (0 disables)", func(value string) error {
		after, err := board.ParseDuration(value)
		opts.refreshAfter = after
		return err
	})
	out := metricsPathFlag(flags, "out", validateMetricsOutPath)
	metricsOut := metricsPathFlag(flags, "metrics-out", validateMetricsOutPath)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			opts.help = true
			return opts, 0
		}
		return opts, exitUsage
	}
	opts.out = *out
	opts.metricsOut = *metricsOut
	if err := checkTaskOutputs(opts.out, opts.metricsOut); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board tasks:", err)
		return opts, exitUsage
	}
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

// Compare the directories as well as the names. The files need not exist yet,
// and two paths may reach the same directory through different links.
func checkTaskOutputs(tasks, metrics string) error {
	if tasks == "" || metrics == "" {
		return nil
	}
	taskName := norm.NFC.String(filepath.Base(tasks))
	metricsName := norm.NFC.String(filepath.Base(metrics))
	if !strings.EqualFold(taskName, metricsName) {
		return nil
	}
	a, err := os.Stat(filepath.Dir(tasks))
	if err != nil {
		return err
	}
	b, err := os.Stat(filepath.Dir(metrics))
	if err != nil {
		return err
	}
	if os.SameFile(a, b) {
		return errors.New("--out and --metrics-out must name different files")
	}
	return nil
}

func runTasks(args []string) int {
	opts, code := parseTasksOptions(args)
	if code != 0 || opts.help {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	state, store, cfg, fresh, err := readPublishedSnapshot(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board tasks:", err)
		return exitcode.GetExitCode(err)
	}
	now := time.Now()
	// Metrics use the published view alone. Only tasks can attach local usage history.
	if opts.metricsOut != "" {
		omission, err := exportMetrics(state, cfg.Board, fresh, now, metricsOptions{since: opts.since, format: "prom", out: opts.metricsOut})
		if err != nil {
			fmt.Fprintln(os.Stderr, "amq-board tasks: --metrics-out:", err)
			return exitGeneral
		}
		if omission != "" {
			fmt.Fprintln(os.Stderr, "amq-board tasks:", omission)
		}
	}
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
	// The watcher owns acquisition. A request cannot change the pass
	// that supplied this export or make an older reading look fresh.
	if opts.refreshAfter > 0 && state.Generation != 0 && now.Sub(state.SourceObservedAt(fresh)) >= opts.refreshAfter {
		if err := requestRefresh(&store, state.Generation, now); err != nil {
			fmt.Fprintln(os.Stderr, "amq-board tasks: requesting a source pass:", err)
		}
	}
	return 0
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
