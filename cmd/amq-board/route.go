package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/route"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

type routeCommand struct {
	bead string
	json bool
	board.RouteOptions
}

func runRoute(args []string, _ io.Reader, stdout io.Writer) int {
	command, err := parseRoute(args, os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board route:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	state, _, cfg, fresh, err := readPublishedSnapshot(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board route:", err)
		return exitcode.GetExitCode(err)
	}
	now := time.Now()
	if err := board.CheckFreshnessAt(state, cfg.Board, now, fresh); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board route:", err)
		return exitGeneral
	}
	if cfg.Usage.Enabled {
		store, historyErr := readHistoryViewStore()
		if historyErr == nil {
			state, _, historyErr = attachModelCostHistory(state, store, cfg.Usage.Config.Prices, nil)
		}
		if historyErr != nil {
			state = state.WithModelCostHistory(nil, true)
		}
	}
	report, err := state.RouteReport(cfg.Board, fresh, now, command.bead, command.RouteOptions)
	if err == nil {
		err = writeRoute(stdout, report, command.json)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board route:", err)
		return exitcode.GetExitCode(err)
	}
	return 0
}

// parseRoute accepts flags before and after the bead ID.
func parseRoute(args []string, stderr io.Writer) (routeCommand, error) {
	command := routeCommand{}
	flags := flag.NewFlagSet("amq-board route", flag.ContinueOnError)
	flags.SetOutput(stderr)
	since := flags.String("since", "30d", "use tasks delivered or withdrawn within this duration")
	flags.Float64Var(&command.Gamma, "gamma", 0, "clean deliveries that one USD is worth")
	flags.Float64Var(&command.StartupMinutes, "startup-minutes", 0, "minutes added to the work time of each task")
	flags.Float64Var(&command.ReservePercent, "reserve-percent", 1, "percent of each plan window that one task is expected to use")
	flags.BoolVar(&command.json, "json", false, "emit JSON (schema "+board.RouteSchema+")")
	for rest := args; ; {
		if err := flags.Parse(rest); err != nil {
			return command, err
		}
		if flags.NArg() == 0 {
			break
		}
		if command.bead != "" {
			return command, fmt.Errorf("unexpected argument %q", flags.Arg(0))
		}
		command.bead, rest = flags.Arg(0), flags.Args()[1:]
	}
	if command.bead == "" {
		return command, errors.New("name one ready bead: amq-board route <bead-id> [--json]")
	}
	period, err := board.ParseDuration(*since)
	if err != nil || period <= 0 {
		return command, fmt.Errorf("--since needs a positive duration, got %q", *since)
	}
	command.Since = period
	for _, value := range []float64{command.Gamma, command.StartupMinutes, command.ReservePercent} {
		if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
			return command, errors.New("--gamma, --startup-minutes and --reserve-percent must be finite and not negative")
		}
	}
	if command.ReservePercent < 0.01 || command.ReservePercent > 100 {
		return command, errors.New("--reserve-percent must be between 0.01 and 100")
	}
	return command, nil
}

func writeRoute(w io.Writer, report board.RouteReport, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	_, err := io.WriteString(w, renderRoute(report))
	return err
}

// maxRouteGains bounds the gains that the text prints for one account. JSON
// has all of them.
const maxRouteGains = 10

func renderRoute(report board.RouteReport) string {
	var b strings.Builder
	coverage := "complete"
	if !report.Window.Covered {
		coverage = "incomplete (" + report.Window.UnknownCode + ")"
	}
	fmt.Fprintf(&b, "Route %s: class %s, %d other ready tasks\n", report.TaskID, report.Class, report.OtherReady)
	fmt.Fprintf(&b, "Window: %s to %s, coverage %s, left out: %d without a model, %d without a class\n",
		report.Window.Since.Format(time.RFC3339), report.Window.Until.Format(time.RFC3339), coverage, report.Unattributed, report.Unclassified)
	recommended := "none"
	if report.Recommended != nil {
		recommended = report.Recommended.Model + " on " + routeAccount(report.Recommended.Account)
	}
	fmt.Fprintf(&b, "Recommended: %s\n\n", recommended)
	table := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "model\taccount\ts\tn\tpending\tmu\tp_hat\tminutes\tdeliveries_per_hr\tk\topportunity_cost\tnet_score\tcost_usd\tcost_status\treason")
	for _, row := range report.Candidates {
		minutes := routeNumber(row.Minutes)
		if row.ClassMinutes {
			minutes += "*"
		}
		_, _ = fmt.Fprintf(table, "%s\t%s\t%d\t%d\t%d\t%.4f\t%.4f\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			row.Model, routeAccount(row.Account), row.Clean, row.Matured, row.Pending, row.Prior, row.PHat, minutes,
			routeNumber(row.DeliveriesPerHour), routeCount(row.Quanta), routeNumber(row.OpportunityCost), routeNumber(row.NetScore),
			routeNumber(row.CostUSD), routeCost(row), row.Reason)
	}
	_ = table.Flush()
	b.WriteByte('\n')
	for _, account := range report.Accounts {
		left := "unknown"
		if account.LeftPercent != nil {
			left = strconv.FormatFloat(*account.LeftPercent, 'f', 2, 64) + "% left"
		}
		gains := make([]string, 0, maxRouteGains+1)
		for i, gain := range account.Gains {
			if i == maxRouteGains {
				gains = append(gains, fmt.Sprintf("and %d more", len(account.Gains)-i))
				break
			}
			gains = append(gains, fmt.Sprintf("%s %.4f", gain.Task, gain.Value))
		}
		if len(gains) == 0 {
			gains = append(gains, "none")
		}
		fmt.Fprintf(&b, "%s: %s, k=%s, gains of other ready tasks: %s\n", account.Account, left, routeCount(account.Quanta), strings.Join(gains, ", "))
	}
	fmt.Fprintf(&b, `
p_hat = (s + 4*mu) / (n + 4); mu = clean rate of the other models in the class, else 0.5
deliveries_per_hr = 60 * (p_hat - %g*cost_usd) / (minutes + %g); * = mean of the class
k = floor(percent left / %g); opportunity_cost = k-th largest gain, 0 when fewer than k
net_score = deliveries_per_hr - opportunity_cost
`, report.Gamma, report.StartupMinutes, report.ReservePercent)
	return b.String()
}

func routeAccount(account string) string {
	if account == "" {
		return "unknown"
	}
	return account
}

func routeNumber(value *float64) string {
	if value == nil {
		return "-"
	}
	return strconv.FormatFloat(*value, 'f', 4, 64)
}

func routeCount(value *int) string {
	if value == nil {
		return "-"
	}
	return strconv.Itoa(*value)
}

func routeCost(row route.Row) string {
	if row.CostUnavailable {
		return fmt.Sprintf("%s (%d of %d)", row.CostStatus, row.Costed, row.Matured)
	}
	return row.CostStatus
}
