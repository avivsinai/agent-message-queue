package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/wip"
)

// metricsSchema names the JSON contract of a metrics export document.
const metricsSchema = "amq/board-metrics/v1"

const defaultMetricsWindow = "14d"

// A dimension above this limit is left out whole: a subset would mislead and an
// unbounded label set would overload the collector. The other dimensions stay.
const maxMetricsRows = 256

type metricsOptions struct {
	help   bool
	since  string
	format string
	out    string
}

func parseMetricsOptions(args []string) (metricsOptions, int) {
	opts := metricsOptions{since: defaultMetricsWindow, format: "prom"}
	flags := flag.NewFlagSet("amq-board metrics", flag.ContinueOnError)
	flags.StringVar(&opts.since, "since", opts.since, "measure request and model history in this duration")
	flags.StringVar(&opts.format, "format", opts.format, "output format: prom or json")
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
		fmt.Fprintf(os.Stderr, "amq-board metrics: unexpected arguments: %s\n", strings.Join(flags.Args(), " "))
		return opts, exitUsage
	}
	if opts.format != "prom" && opts.format != "json" {
		fmt.Fprintf(os.Stderr, "amq-board metrics: --format must be prom or json, got %q\n", opts.format)
		return opts, exitUsage
	}
	period, err := board.ParseDuration(opts.since)
	if err != nil || period <= 0 {
		fmt.Fprintf(os.Stderr, "amq-board metrics: --since needs a positive duration, got %q\n", opts.since)
		return opts, exitUsage
	}
	return opts, 0
}

// metricsWindow bounds the measured request and model history.
type metricsWindow struct {
	Duration string    `json:"duration"`
	Since    time.Time `json:"since"`
	Until    time.Time `json:"until"`
}

// metricsActiveWork mirrors the shared boardcontract active-work summary
// without card IDs so metrics stay free of task identifiers.
type metricsActiveWork struct {
	Active          int            `json:"active"`
	Waiting         int            `json:"waiting"`
	TotalCounted    int            `json:"total_counted"`
	NotCountedTotal int            `json:"not_counted_total"`
	NotCounted      map[string]int `json:"not_counted"`
}

// metricsWIPSignal captures one dynamic WIP signal reading without task IDs.
type metricsWIPSignal struct {
	Signal           string   `json:"signal"`
	SubSignal        string   `json:"sub_signal,omitempty"`
	Pressure         float64  `json:"pressure"`
	ExternalPressure *float64 `json:"external_pressure,omitempty"`
	Bottleneck       bool     `json:"bottleneck"`
	WaitSeconds      *float64 `json:"wait_seconds,omitempty"`
	BaselineSeconds  *float64 `json:"baseline_seconds,omitempty"`
}

// metricsWIPSeat captures one seat's learned dynamic WIP target and signals.
type metricsWIPSeat struct {
	Seat       string             `json:"seat"`
	Target     int                `json:"target"`
	Pressure   float64            `json:"pressure"`
	Bottleneck string             `json:"bottleneck,omitempty"`
	Signals    []metricsWIPSignal `json:"signals,omitempty"`
}

// metricsWIP mirrors the published wip.Decision without task identifiers.
type metricsWIP struct {
	Profile    string             `json:"profile"`
	Alpha      float64            `json:"alpha"`
	Target     int                `json:"target"`
	Pressure   float64            `json:"pressure"`
	Bottleneck string             `json:"bottleneck,omitempty"`
	IdleSlots  int                `json:"idle_slots"`
	Signals    []metricsWIPSignal `json:"signals,omitempty"`
	Seats      []metricsWIPSeat   `json:"seats,omitempty"`
}

// metricsBoardHealth is the published snapshot's own health. A nil owner wait
// means the amq-history source did not measure it; the metric is then omitted,
// never faked as zero.
type metricsBoardHealth struct {
	SnapshotAgeSeconds  float64           `json:"snapshot_age_seconds"`
	SnapshotStale       bool              `json:"snapshot_stale"`
	FloorProblems       *int              `json:"floor_problems,omitempty"`
	OwnerWaiting        *int              `json:"owner_waiting,omitempty"`
	OwnerOldestWaitSecs *float64          `json:"owner_oldest_wait_seconds,omitempty"`
	ActiveWork          metricsActiveWork `json:"active_work"`
	WIP                 *metricsWIP       `json:"wip,omitempty"`
}

// metricsSeat is one seat's request history. Nil medians mean no reply or
// completion was measured in the window; the metrics are then omitted.
type metricsSeat struct {
	Session           string   `json:"session,omitempty"`
	Seat              string   `json:"seat"`
	Requests          int      `json:"requests"`
	Open              int      `json:"open_requests"`
	ReworkRoundsTotal int      `json:"rework_rounds_total"`
	ReworkRoundsMax   int      `json:"rework_rounds_max"`
	FollowupsTotal    int      `json:"followups_total"`
	FirstReplyMedian  *float64 `json:"first_reply_median_seconds,omitempty"`
	DoneMedian        *float64 `json:"done_median_seconds,omitempty"`
}

// metricsReviewSeat counts one seat's typed review verdicts. Covered is false
// when history coverage is unknown; verdict metrics are then omitted.
type metricsReviewSeat struct {
	Session  string `json:"session,omitempty"`
	Seat     string `json:"seat"`
	Pass     int    `json:"pass"`
	Fix      int    `json:"fix"`
	Takeover int    `json:"takeover"`
}

type metricsReviews struct {
	Covered bool                `json:"covered"`
	Seats   []metricsReviewSeat `json:"seats"`
}

// metricsModel is one model's quality in the window. Nil rates and cost mean
// unavailable; those metrics are omitted. Every rate is unavailable while a
// delivered task in the window has no model, because each denominator could
// miss that task. A task with an unclear event order does the same to the rates
// of its own model.
type metricsModel struct {
	Model              string   `json:"model"`
	DeliveredTasks     int      `json:"delivered_tasks"`
	FirstPassRatio     *float64 `json:"first_pass_ratio,omitempty"`
	MeanReworkRounds   *float64 `json:"mean_rework_rounds,omitempty"`
	TakeoverRatio      *float64 `json:"takeover_ratio,omitempty"`
	EscapeRatio        *float64 `json:"escape_ratio,omitempty"`
	CostPerAcceptedUSD *float64 `json:"cost_per_accepted_usd,omitempty"`
}

// metricsLeftOut counts the tasks delivered in the window that have no model row
// and that ModelUnattributedTasks does not count. The fields are the complete
// list of reasons; a task counts once. The refused name itself never leaves the
// board.
type metricsLeftOut struct {
	NameRefused  int `json:"name_refused"`
	OrderUnclear int `json:"order_unclear"`
}

// metricsReport is the complete machine-readable metrics export shared by the
// CLI and the sync export hook. A nil ModelUnattributedTasks or
// ModelLeftOutTasks means the window is not covered. Omitted names each
// dimension left out by maxMetricsRows.
type metricsReport struct {
	Schema      string             `json:"schema"`
	GeneratedAt time.Time          `json:"generated_at"`
	PublishedAt time.Time          `json:"published_at"`
	Project     string             `json:"project,omitempty"`
	Window      metricsWindow      `json:"window"`
	Board       metricsBoardHealth `json:"board"`
	Seats       []metricsSeat      `json:"seats"`
	Reviews     *metricsReviews    `json:"reviews,omitempty"`
	Models      []metricsModel     `json:"models"`

	ModelUnattributedTasks *int            `json:"model_unattributed_tasks,omitempty"`
	ModelLeftOutTasks      *metricsLeftOut `json:"model_left_out_tasks,omitempty"`
	Omitted                []string        `json:"omitted,omitempty"`
}

// omission describes the dimensions left out, or is empty when all are present.
func (r metricsReport) omission() string {
	if len(r.Omitted) == 0 {
		return ""
	}
	return fmt.Sprintf("metrics left out %s: more than %d rows", strings.Join(r.Omitted, ", "), maxMetricsRows)
}

func runMetrics(args []string) int {
	opts, code := parseMetricsOptions(args)
	if code != 0 || opts.help {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	state, _, cfg, fresh, err := readPublishedSnapshot(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board metrics:", err)
		return exitcode.GetExitCode(err)
	}
	omission, err := exportMetrics(state, cfg.Board, fresh, time.Now(), opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board metrics:", err)
		return exitGeneral
	}
	if omission != "" {
		fmt.Fprintln(os.Stderr, "amq-board metrics:", omission)
	}
	return 0
}

// exportMetrics writes the export and returns the omission the caller reports.
func exportMetrics(state board.Snapshot, cfg board.Config, fresh board.Freshness, now time.Time, opts metricsOptions) (string, error) {
	report, err := buildMetricsReport(state, cfg, fresh, now, opts.since)
	if err != nil {
		return "", err
	}
	data, err := renderMetrics(report, opts.format)
	if err != nil {
		return "", err
	}
	if opts.out != "" {
		err = writeMetricsFile(opts.out, data)
	} else {
		_, err = os.Stdout.Write(data)
	}
	return report.omission(), err
}

// buildMetricsReport projects the published snapshot into the metrics export.
// It reads no source and starts no inference: every number comes from the
// published report paths (retro, review report, model history) or the floor
// check. now is the caller's clock; observed is the snapshot's completed pass.
func buildMetricsReport(state board.Snapshot, cfg board.Config, fresh board.Freshness, now time.Time, since string) (metricsReport, error) {
	period, err := board.ParseDuration(since)
	if err != nil || period <= 0 {
		return metricsReport{}, errors.New("invalid metrics window")
	}
	observed := state.SourceObservedAt(fresh)
	if observed.IsZero() {
		return metricsReport{}, errors.New("no published snapshot")
	}
	report := metricsReport{Schema: metricsSchema, GeneratedAt: now.UTC(), PublishedAt: state.PublishedAt.UTC(),
		Window: metricsWindow{Duration: period.String(), Since: observed.Add(-period).UTC(), Until: observed.UTC()},
		Seats:  []metricsSeat{}, Models: []metricsModel{}}
	if board.SafePublicProject(state.ProjectID) {
		report.Project = state.ProjectID
	}
	model := state.ProjectCheck(cfg, now, fresh)
	notCounted := make(map[string]int, len(boardcontract.ActiveWorkReasons))
	for _, reason := range boardcontract.ActiveWorkReasons {
		notCounted[string(reason)] = model.ActiveWork.UncountedCount(reason)
	}
	report.Board = metricsBoardHealth{
		SnapshotAgeSeconds: max(0, now.Sub(observed).Seconds()),
		SnapshotStale:      model.Stale,
		ActiveWork: metricsActiveWork{
			Active:          model.ActiveWork.Active,
			Waiting:         model.ActiveWork.Waiting,
			TotalCounted:    model.ActiveWork.TotalCounted,
			NotCountedTotal: model.ActiveWork.NotCountedTotal,
			NotCounted:      notCounted,
		},
		WIP: metricsWIPFromDecision(model.WIP),
	}
	if problems, e := board.Check(model, cfg, now); e == nil {
		n := len(problems)
		report.Board.FloorProblems = &n
	}
	if err := state.EvidenceError(); err != nil {
		return metricsReport{}, err
	}
	retro, reviews, models, err := state.PublishedMetricsHistory(report.Window.Since, observed, cfg)
	if err != nil {
		return metricsReport{}, err
	}
	if wait := retro.OwnerWait; wait != nil && !wait.LowerBound {
		report.Board.OwnerWaiting = &wait.WaitingNow
		if wait.WaitingNow > 0 {
			report.Board.OwnerOldestWaitSecs = knownMetric(&wait.OldestNowSeconds)
		}
	}
	for _, seat := range retro.Seats {
		if seat.Human || !board.SafePublicSeat(seat.Session, seat.Handle) {
			continue
		}
		row := metricsSeat{
			Session: seat.Session, Seat: seat.Handle,
			Requests:          seat.Requests,
			Open:              seat.Open,
			ReworkRoundsTotal: seat.Rounds,
			ReworkRoundsMax:   seat.RoundsMax,
			FollowupsTotal:    seat.FollowUps,
		}
		if seat.Replied > 0 {
			row.FirstReplyMedian = knownMetric(&seat.FirstReplyMedian)
		}
		if seat.Closed > 0 {
			row.DoneMedian = knownMetric(&seat.DoneMedian)
		}
		report.Seats = append(report.Seats, row)
	}
	report.Reviews = metricsReviewsFromReport(reviews)
	if models.Window.Covered {
		unattributed := 0
		if models.Unattributed != nil {
			unattributed = models.Unattributed.DeliveredTasks
		}
		report.ModelUnattributedTasks = &unattributed
		leftOut := metricsLeftOut{OrderUnclear: models.UnclearOrder.DeliveredTasks}
		report.ModelLeftOutTasks = &leftOut
		for _, quality := range models.Models {
			if !board.SafePublicModel(quality.Model) {
				leftOut.NameRefused += quality.Tasks.Delivered
				continue
			}
			row := metricsModel{Model: quality.Model, DeliveredTasks: quality.Tasks.Delivered}
			if unattributed > 0 || models.UnclearOrder.Hides(quality.Model) {
				report.Models = append(report.Models, row)
				continue
			}
			row.FirstPassRatio = knownMetric(quality.Rates.FirstPass)
			row.MeanReworkRounds = knownMetric(quality.Rates.ReworkRoundsMean)
			row.TakeoverRatio = knownMetric(quality.Rates.Takeover)
			row.EscapeRatio = knownMetric(quality.Rates.Escape)
			if quality.CostPerAccepted.Status == "ok" {
				row.CostPerAcceptedUSD = knownMetric(quality.CostPerAccepted.USD)
			}
			report.Models = append(report.Models, row)
		}
	}
	if len(report.Seats) > maxMetricsRows {
		report.Seats, report.Omitted = []metricsSeat{}, append(report.Omitted, "seats")
	}
	if len(report.Reviews.Seats) > maxMetricsRows {
		report.Reviews.Seats, report.Omitted = []metricsReviewSeat{}, append(report.Omitted, "reviews")
	}
	if len(report.Models) > maxMetricsRows {
		report.Models, report.Omitted = []metricsModel{}, append(report.Omitted, "models")
	}
	return report, nil
}

func metricsWIPFromDecision(dec *wip.Decision) *metricsWIP {
	if dec == nil || dec.At.IsZero() {
		return nil
	}
	out := &metricsWIP{
		Profile:    string(dec.Profile.Normalized()),
		Alpha:      dec.Alpha,
		Target:     dec.Board.Target,
		Pressure:   dec.Board.X,
		Bottleneck: string(dec.Board.Bottleneck.Signal),
		IdleSlots:  dec.IdleSlots,
		Signals:    metricsWIPSignals(dec.Board),
	}
	seatNames := make([]string, 0, len(dec.Seats))
	for name := range dec.Seats {
		seatNames = append(seatNames, name)
	}
	sort.Strings(seatNames)
	for _, name := range seatNames {
		if !board.SafePublicSeat("", name) {
			continue
		}
		sc := dec.Seats[name]
		out.Seats = append(out.Seats, metricsWIPSeat{
			Seat:       name,
			Target:     sc.Target,
			Pressure:   sc.X,
			Bottleneck: string(sc.Bottleneck.Signal),
			Signals:    metricsWIPSignals(sc),
		})
	}
	return out
}

func metricsWIPSignals(sc wip.Scope) []metricsWIPSignal {
	var out []metricsWIPSignal
	for _, sig := range sc.Signals {
		if !sig.Active {
			continue
		}
		row := metricsWIPSignal{
			Signal:     string(sig.Signal),
			SubSignal:  safeWIPExternalLabel(sig.SubSignal),
			Pressure:   sig.Pressure,
			Bottleneck: sc.Bottleneck.Signal == sig.Signal && sig.Signal != wip.SignalNone,
		}
		if sig.Signal == wip.SignalExternal {
			raw := sig.Util
			row.ExternalPressure = knownMetric(&raw)
		}
		if sig.Observed > 0 || sig.Baseline > 0 {
			obsSec := sig.Observed.Seconds()
			baseSec := sig.Baseline.Seconds()
			row.WaitSeconds = &obsSec
			row.BaselineSeconds = &baseSec
		}
		out = append(out, row)
	}
	return out
}

func metricsReviewsFromReport(reviews board.RetroReviewReport) *metricsReviews {
	// Nil seats mean unknown history coverage; verdict metrics stay omitted.
	converted := &metricsReviews{Covered: reviews.Seats != nil, Seats: []metricsReviewSeat{}}
	for _, seat := range reviews.Seats {
		if !board.SafePublicSeat(seat.Session, seat.Handle) {
			continue
		}
		converted.Seats = append(converted.Seats, metricsReviewSeat{
			Session: seat.Session, Seat: seat.Handle, Pass: seat.Go, Fix: seat.ChangesRequested, Takeover: seat.Hold,
		})
	}
	return converted
}

// knownMetric keeps a measured value and refuses NaN or Inf.
func knownMetric(rate *float64) *float64 {
	if rate == nil || math.IsNaN(*rate) || math.IsInf(*rate, 0) {
		return nil
	}
	known := *rate
	return &known
}

// safeWIPExternalLabel enforces the 64-character public ASCII identifier policy
// on external pressure signal names so arbitrary strings never enter Prometheus labels.
func safeWIPExternalLabel(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 64 {
		return ""
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == ':' {
			continue
		}
		return ""
	}
	return s
}

func renderMetrics(report metricsReport, format string) ([]byte, error) {
	switch format {
	case "json":
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(data, '\n'), nil
	default:
		return []byte(renderPrometheusMetrics(report)), nil
	}
}

// renderPrometheusMetrics writes the Prometheus text exposition. Unknown
// values (nil pointers, NaN, Inf) are omitted. Labels are
// limited to the safe whitelist: project, session, seat, model, verdict, reason and window.
func renderPrometheusMetrics(report metricsReport) string {
	var b strings.Builder
	var families []*promFamily
	newPromFamily := func(name, help string) *promFamily {
		f := &promFamily{name: name, help: help}
		families = append(families, f)
		return f
	}
	boardLabels := []promLabel{}
	if report.Project != "" {
		boardLabels = append(boardLabels, promLabel{Name: "project", Value: report.Project})
	}
	age := newPromFamily("amq_board_snapshot_age_seconds", "Age of the published board snapshot in seconds.")
	age.add(boardLabels, report.Board.SnapshotAgeSeconds)
	stale := newPromFamily("amq_board_snapshot_stale", "1 when the published snapshot is older than the liveness window.")
	if report.Board.SnapshotStale {
		stale.add(boardLabels, 1)
	} else {
		stale.add(boardLabels, 0)
	}
	problems := newPromFamily("amq_board_floor_problems", "Floor problems projected from the published snapshot.")
	if report.Board.FloorProblems != nil {
		problems.add(boardLabels, float64(*report.Board.FloorProblems))
	}
	waiting := newPromFamily("amq_board_owner_waiting", "Owner requests waiting on the owner; omitted when amq-history did not measure them.")
	if report.Board.OwnerWaiting != nil {
		waiting.add(boardLabels, float64(*report.Board.OwnerWaiting))
	}
	oldest := newPromFamily("amq_board_owner_oldest_wait_seconds", "Seconds the oldest waiting owner request has waited; omitted when amq-history did not measure it.")
	if report.Board.OwnerOldestWaitSecs != nil {
		oldest.add(boardLabels, *report.Board.OwnerOldestWaitSecs)
	}
	wipActive := newPromFamily("amq_board_wip_active", "Counted active execution work items on the board.")
	wipActive.add(boardLabels, float64(report.Board.ActiveWork.Active))
	wipWaiting := newPromFamily("amq_board_wip_waiting", "Counted waiting work items (in review) on the board.")
	wipWaiting.add(boardLabels, float64(report.Board.ActiveWork.Waiting))
	wipNotCounted := newPromFamily("amq_board_wip_not_counted", "Uncounted in-progress work items on the board, by reason=epic|blocked|owner|merged_open|paused|stale.")
	for _, reason := range boardcontract.ActiveWorkReasons {
		labels := append(append([]promLabel{}, boardLabels...), promLabel{Name: "reason", Value: string(reason)})
		wipNotCounted.add(labels, float64(report.Board.ActiveWork.NotCounted[string(reason)]))
	}
	wipTarget := newPromFamily("amq_board_wip_target", "Learned dynamic WIP target for the board or seat scope.")
	wipPressure := newPromFamily("amq_board_wip_pressure", "Normalized dynamic WIP pressure in [-1, 1] per scope and signal.")
	wipBottleneck := newPromFamily("amq_board_wip_bottleneck", "1 when signal is the active bottleneck for its scope, 0 otherwise.")
	wipIdleSlots := newPromFamily("amq_board_wip_idle_slots", "Open dynamic WIP slots while the ready queue is empty.")
	wipWaitSeconds := newPromFamily("amq_board_wip_wait_seconds", "Observed Kaplan-Meier median queue wait in seconds per wait signal.")
	wipBaselineSeconds := newPromFamily("amq_board_wip_baseline_seconds", "Learned rolling block-min baseline wait in seconds per wait signal.")
	wipExternalPressure := newPromFamily("amq_board_wip_external_pressure", "Raw external compute pressure in [0, 1] reported by wip-pressure.json.")
	if w := report.Board.WIP; w != nil {
		boardScopeLabels := append(append([]promLabel{}, boardLabels...), promLabel{Name: "scope", Value: "board"})
		wipTarget.add(boardScopeLabels, float64(w.Target))
		wipIdleSlots.add(boardLabels, float64(w.IdleSlots))
		for _, sig := range w.Signals {
			sigLabels := append(append([]promLabel{}, boardScopeLabels...), promLabel{Name: "signal", Value: sig.Signal})
			wipPressure.add(sigLabels, sig.Pressure)
			if sig.Bottleneck {
				wipBottleneck.add(sigLabels, 1)
			} else {
				wipBottleneck.add(sigLabels, 0)
			}
			if sig.ExternalPressure != nil {
				extName := sig.SubSignal
				if extName == "" {
					extName = "external"
				}
				extLabels := append(append([]promLabel{}, boardLabels...), promLabel{Name: "signal", Value: extName})
				wipExternalPressure.add(extLabels, *sig.ExternalPressure)
			}
			waitLabels := append(append([]promLabel{}, boardLabels...), promLabel{Name: "signal", Value: sig.Signal})
			if sig.WaitSeconds != nil {
				wipWaitSeconds.add(waitLabels, *sig.WaitSeconds)
			}
			if sig.BaselineSeconds != nil {
				wipBaselineSeconds.add(waitLabels, *sig.BaselineSeconds)
			}
		}
		for _, seat := range w.Seats {
			scopeLabels := append(append([]promLabel{}, boardLabels...),
				promLabel{Name: "scope", Value: "seat"},
				promLabel{Name: "seat", Value: seat.Seat},
			)
			wipTarget.add(scopeLabels, float64(seat.Target))
			for _, sig := range seat.Signals {
				sigLabels := append(append([]promLabel{}, scopeLabels...), promLabel{Name: "signal", Value: sig.Signal})
				wipPressure.add(sigLabels, sig.Pressure)
				if sig.Bottleneck {
					wipBottleneck.add(sigLabels, 1)
				} else {
					wipBottleneck.add(sigLabels, 0)
				}
			}
		}
	}
	windowLabels := append(boardLabels, promLabel{"window", report.Window.Duration})
	seatLabels := func(session, seat string) []promLabel {
		labels := append([]promLabel{}, windowLabels...)
		if session != "" {
			labels = append(labels, promLabel{"session", session})
		}
		return append(labels, promLabel{"seat", seat})
	}
	requests := newPromFamily("amq_seat_requests", "Requests owned by this seat in the window.")
	open := newPromFamily("amq_seat_open_requests", "Open requests owned by this seat in the window.")
	rounds := newPromFamily("amq_seat_rework_rounds_total", "Rework rounds recorded for this seat's requests in the window.")
	roundsMax := newPromFamily("amq_seat_rework_rounds_max", "Maximum rework rounds on one request of this seat in the window.")
	followups := newPromFamily("amq_seat_followups_total", "Follow-up notices for this seat's requests in the window.")
	firstReply := newPromFamily("amq_seat_first_reply_median_seconds", "Median seconds to first reply for this seat in the window; omitted when no reply was measured.")
	done := newPromFamily("amq_seat_done_median_seconds", "Median seconds to done for this seat in the window; omitted when no completion was measured.")
	for _, seat := range report.Seats {
		labels := seatLabels(seat.Session, seat.Seat)
		requests.add(labels, float64(seat.Requests))
		open.add(labels, float64(seat.Open))
		rounds.add(labels, float64(seat.ReworkRoundsTotal))
		roundsMax.add(labels, float64(seat.ReworkRoundsMax))
		followups.add(labels, float64(seat.FollowupsTotal))
		if seat.FirstReplyMedian != nil {
			firstReply.add(labels, *seat.FirstReplyMedian)
		}
		if seat.DoneMedian != nil {
			done.add(labels, *seat.DoneMedian)
		}
	}
	verdicts := newPromFamily("amq_seat_review_verdicts", "Typed review verdicts per seat: verdict=pass|fix|takeover.")
	if report.Reviews != nil && report.Reviews.Covered {
		for _, seat := range report.Reviews.Seats {
			for _, verdict := range []struct {
				name  string
				value int
			}{{"pass", seat.Pass}, {"fix", seat.Fix}, {"takeover", seat.Takeover}} {
				labels := append(seatLabels(seat.Session, seat.Seat), promLabel{Name: "verdict", Value: verdict.name})
				verdicts.add(labels, float64(verdict.value))
			}
		}
	}
	unattributed := newPromFamily("amq_model_unattributed_tasks", "Tasks delivered in the window without a known model; model ratios are omitted when above 0.")
	if report.ModelUnattributedTasks != nil {
		unattributed.add(windowLabels, float64(*report.ModelUnattributedTasks))
	}
	leftOut := newPromFamily("amq_model_left_out_tasks", "Tasks delivered in the window that are in no model row, by reason=name_refused|order_unclear.")
	if report.ModelLeftOutTasks != nil {
		for _, reason := range []struct {
			name  string
			value int
		}{{"name_refused", report.ModelLeftOutTasks.NameRefused}, {"order_unclear", report.ModelLeftOutTasks.OrderUnclear}} {
			leftOut.add(append(append([]promLabel{}, windowLabels...), promLabel{Name: "reason", Value: reason.name}), float64(reason.value))
		}
	}
	modelDelivered := newPromFamily("amq_model_delivered_tasks", "Tasks delivered by this model in the window.")
	modelFirstPass := newPromFamily("amq_model_first_pass_ratio", "Share of settled tasks that passed first; omitted when unavailable.")
	modelRework := newPromFamily("amq_model_mean_rework_rounds", "Mean rework rounds per settled task; omitted when unavailable.")
	modelTakeover := newPromFamily("amq_model_takeover_ratio", "Share of settled tasks taken over; omitted when unavailable.")
	modelEscape := newPromFamily("amq_model_escape_ratio", "Share of settled tasks that escaped; omitted when unavailable.")
	modelCost := newPromFamily("amq_model_cost_per_accepted_usd", "USD cost per accepted task; omitted when usage history did not price it.")
	for _, model := range report.Models {
		labels := append(append([]promLabel{}, windowLabels...), promLabel{Name: "model", Value: model.Model})
		modelDelivered.add(labels, float64(model.DeliveredTasks))
		if model.FirstPassRatio != nil {
			modelFirstPass.add(labels, *model.FirstPassRatio)
		}
		if model.MeanReworkRounds != nil {
			modelRework.add(labels, *model.MeanReworkRounds)
		}
		if model.TakeoverRatio != nil {
			modelTakeover.add(labels, *model.TakeoverRatio)
		}
		if model.EscapeRatio != nil {
			modelEscape.add(labels, *model.EscapeRatio)
		}
		if model.CostPerAcceptedUSD != nil {
			modelCost.add(labels, *model.CostPerAcceptedUSD)
		}
	}
	for _, family := range families {
		family.render(&b)
	}
	return b.String()
}

type promLabel struct {
	Name  string
	Value string
}

// promFamily collects the samples of one metric family and renders its HELP
// and TYPE header once, ahead of the family's samples. A family with no known
// sample renders nothing: an unavailable metric stays absent.
type promFamily struct {
	name, help string
	samples    []promSample
}

type promSample struct {
	labels []promLabel
	value  float64
}

func (f *promFamily) add(labels []promLabel, value float64) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return
	}
	f.samples = append(f.samples, promSample{labels: labels, value: value})
}

func (f *promFamily) render(b *strings.Builder) {
	if len(f.samples) == 0 {
		return
	}
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s gauge\n", f.name, f.help, f.name)
	for _, sample := range f.samples {
		if len(sample.labels) == 0 {
			fmt.Fprintf(b, "%s %s\n", f.name, promFloat(sample.value))
			continue
		}
		parts := make([]string, 0, len(sample.labels))
		for _, label := range sample.labels {
			parts = append(parts, label.Name+"=\""+promEscapeLabel(label.Value)+"\"")
		}
		fmt.Fprintf(b, "%s{%s} %s\n", f.name, strings.Join(parts, ","), promFloat(sample.value))
	}
}

func promFloat(value float64) string {
	return strconv.FormatFloat(value, 'g', -1, 64)
}

// promEscapeLabel escapes a label value the way the exposition format requires:
// backslash, double quote and newline.
func promEscapeLabel(value string) string {
	var b strings.Builder
	for _, r := range value {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Resolve service paths during installation so a login restart cannot
// reinterpret a relative file name in a different working directory. resolve is
// metricsFilePath where a bad destination must not stop the command, and
// validateMetricsOutPath where the destination is checked before any work.
func metricsPathFlag(flags *flag.FlagSet, name string, resolve func(string) (string, error)) *string {
	var out string
	help := "write the output atomically to FILE"
	if name == "metrics-out" {
		help = "write Prometheus metrics atomically to FILE"
	}
	flags.Func(name, help, func(path string) error {
		abs, err := resolve(path)
		if err == nil {
			out = abs
		}
		return err
	})
	return &out
}

// metricsFilePath makes path absolute and refuses an empty or folder-shaped
// argument. It does not read the file system.
func metricsFilePath(path string) (string, error) {
	if strings.TrimSpace(path) == "" || strings.ContainsAny(path, "\r\n\x00") || os.IsPathSeparator(path[len(path)-1]) || filepath.Base(path) == "." || filepath.Base(path) == ".." {
		return "", errors.New("output requires a file path")
	}
	return filepath.Abs(path)
}

func validateMetricsOutPath(path string) (string, error) {
	abs, err := metricsFilePath(path)
	if err != nil {
		return "", err
	}
	parent, err := os.Stat(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	if !parent.IsDir() {
		return "", errors.New("output parent is not a directory")
	}
	info, err := os.Lstat(abs)
	if err == nil && !info.Mode().IsRegular() {
		return "", errors.New("output must be a regular file")
	}
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	return abs, nil
}

func writeMetricsFile(path string, data []byte) error {
	abs, err := validateMetricsOutPath(path)
	if err != nil {
		return err
	}
	_, err = fsq.WriteFileAtomicFollowLinks(filepath.Dir(abs), filepath.Base(abs), data, 0o600)
	return err
}
