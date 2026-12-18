package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type retroAssignment struct {
	target float64
	period time.Duration
}

func parseRetroAssign(metric, target, owner, seat, window string, compare bool) (retroAssignment, error) {
	if metric == "" || owner == "" || target == "" || compare || (seat != "" && !validRetroSeat(seat)) {
		return retroAssignment{}, errors.New("usage: amq-board retro --assign <metric> --target <value> --owner <handle> [--seat <seat>] [--window 14d]")
	}
	if owner == thread.HumanHandle || fsq.ValidateHandle(owner) != nil {
		return retroAssignment{}, errors.New("owner must be a non-reserved AMQ handle")
	}
	n, err := strconv.ParseFloat(target, 64)
	if err != nil {
		return retroAssignment{}, fmt.Errorf("invalid target %q", target)
	}
	period, err := board.ParseDuration(window)
	if err != nil {
		return retroAssignment{}, err
	}
	if err := board.ValidateRetroFixParameters(metric, seat, n, period); err != nil {
		return retroAssignment{}, err
	}
	return retroAssignment{target: n, period: period}, nil
}

func validRetroSeat(seat string) bool {
	return !strings.ContainsAny(seat, "\r\n\x00") && strings.TrimSpace(seat) == seat && seat != ""
}

func assignRetroFix(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, metric string, target float64, owner, seat string, period time.Duration, cfg board.Config, matches func(context.Context) bool) (board.RetroFixBaseline, board.AnswerResult) {
	var fix board.RetroFixBaseline
	var result board.AnswerResult
	var duplicate string
	if err := env.Run.(execRunner).amqValidate(ctx); err != nil || !matches(ctx) {
		return fix, board.AnswerResult{Reason: "owner AMQ identity changed; retry assignment"}
	}
	// Lock after refresh: duplicate detection and the baseline share one source.
	err := store.WithAnswerSnapshot(ctx, func(state board.Snapshot) {
		acquisition := board.Acquisition{ProjectID: state.ProjectID, Input: state.Input}
		acquisition.Input.Now = env.Now()
		acquisition = refreshHistory(ctx, env, store, state, acquisition)
		fresh, err := store.PublishPass(ctx, acquisition, state, env.Now)
		if err != nil {
			result.Reason = "assignment could not refresh AMQ history: " + err.Error()
			return
		}
		state = fresh
		fix, err = state.NewRetroFixBaseline(metric, seat, target, period, cfg, env.Now())
		if err != nil {
			result.Reason = err.Error()
			return
		}
		duplicate, err = openRetroFix(state, env.Now(), metric, seat)
		if err != nil {
			result.Reason = err.Error()
			return
		}
		if duplicate != "" {
			result.Reason = "an open retro-fix already exists for this metric and seat: " + duplicate
			return
		}
		q, err := newRetroFixRequest(owner, fix, env.Now())
		if err != nil {
			result.Reason = err.Error()
			return
		}
		result = submitOwnerSend(ctx, store, env, state, q, matches)
	})
	if err != nil && result.Reason == "" {
		result.Reason = "assignment could not lock the published board"
	}
	return fix, result
}

// openRetroFix ignores prose and accepts only an open typed AMQ request.
func openRetroFix(state board.Snapshot, now time.Time, metric, seat string) (string, error) {
	for _, report := range state.RetroFixReports(time.Time{}, time.Time{}, board.DefaultConfig(), now) {
		if report.Closed {
			continue
		}
		if report.Code == "invalid_metadata" {
			return "", fmt.Errorf("existing retro-fix %s has invalid metadata: %s", report.Key, report.Problem)
		}
		if !report.Open {
			continue
		}
		if report.Code == "invalid_metadata" {
			return "", fmt.Errorf("existing retro-fix %s has invalid metadata: %s", report.Key, report.Problem)
		}
		if report.Open && report.Baseline.Metric == board.RetroMetric(metric) && report.Baseline.Seat == seat {
			return report.ID, nil
		}
	}
	return "", nil
}

func newBoardActionID(now time.Time) (string, error) {
	random := make([]byte, 6)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("mint owner action id: %w", err)
	}
	return fmt.Sprintf("A-%08x-%s", uint64(now.Unix()/60), hex.EncodeToString(random)), nil
}

func newRetroFixRequest(owner string, fix board.RetroFixBaseline, now time.Time) (board.AnswerRequest, error) {
	actionID, err := newBoardActionID(now)
	if err != nil {
		return board.AnswerRequest{}, err
	}
	context, err := json.Marshal(board.NewRetroFixContext(fix))
	if err != nil {
		return board.AnswerRequest{}, err
	}
	scope := " fleet"
	if fix.Seat != "" {
		scope = " seat " + fix.Seat
	}
	body := fmt.Sprintf("Retro fix %s (%s): baseline %v; target %s. Use a complete window after this assignment.\n", fix.Metric, scope, fix.Baseline, board.FormatRetroFixTarget(fix))
	return board.AnswerRequest{
		Action:   board.ActionSendHandle,
		ActionID: actionID,
		Handle:   owner, Kind: "todo", Text: body,
		Context: context, Labels: []string{board.RetroFixEvent},
	}, nil
}

func installedOwnerVersion(ctx context.Context, env board.Env) string {
	out, err := env.Run.Run(ctx, env.Dir, []string{"amq", "--version"})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func runRetroAssign(ctx context.Context, metric, target, owner, seat, window string) int {
	params, err := parseRetroAssign(metric, target, owner, seat, window, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitUsage
	}
	dir, err := os.Getwd()
	if err != nil {
		return exitGeneral
	}
	store, env, err := resolveOwnerBoardContext(ctx, newEnv(dir, execRunner{}))
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitcode.GetExitCode(err)
	}
	if code := runSync(nil); code != 0 {
		return code
	}
	state, err := store.ReadView(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	cfg, warnings := loadConfig(dir)
	if len(warnings) != 0 {
		fmt.Fprintln(os.Stderr, "amq-board: board configuration could not be read")
		return exitGeneral
	}
	started := installedOwnerVersion(ctx, env)
	if started == "" {
		fmt.Fprintln(os.Stderr, "amq-board: installed AMQ is unavailable")
		return exitGeneral
	}
	fix, result := assignRetroFix(ctx, store, env, state, metric, params.target, owner, seat, params.period, cfg.Board,
		func(ctx context.Context) bool { return installedOwnerVersion(ctx, env) == started })
	if result.Reason != "" || result.Indeterminate || result.ID == "" {
		if result.Reason == "" {
			result.Reason = fmt.Sprintf("owner send did not report delivery: %+v", result)
		}
		fmt.Fprintln(os.Stderr, "amq-board:", result.Reason)
		if result.CheckThread != "" {
			fmt.Fprintln(os.Stderr, result.CheckThread)
		}
		return exitGeneral
	}
	fmt.Printf("Assigned %s to %s: baseline %v; target %s. Todo %s.\n", metric, owner, fix.Baseline, board.FormatRetroFixTarget(fix), result.ID)
	return 0
}
