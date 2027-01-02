package board

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/taskcost"
)

// ModelsReport is the model-quality command's JSON contract. Pointers preserve
// unavailable rates and costs instead of turning them into zeroes.
type ModelsReport struct {
	Schema        int                      `json:"schema"`
	Generated     time.Time                `json:"generated"`
	Window        ModelsWindow             `json:"window"`
	UnmatchedRate float64                  `json:"unmatched_rate"`
	Models        []ModelQuality           `json:"models"`
	QualityChange *QualityChangeEvaluation `json:"quality_change,omitempty"`
	Unattributed  *ModelUnattributed       `json:"unattributed,omitempty"`
	Notes         []string                 `json:"notes,omitempty"`
	// UnclearOrder stays outside the report JSON; Notes describe it there.
	UnclearOrder ModelUnclearOrder `json:"-"`
}

// ModelUnattributed counts parsed delivered tasks without usable worker
// attribution in the report window. A nil value means there are none in the
// parsed evidence; window coverage separately describes missing history.
type ModelUnattributed struct {
	DeliveredTasks int            `json:"delivered_tasks"`
	Reasons        map[string]int `json:"reasons"`
}

// ModelUnclearOrder counts tasks that are in no model row because the order of
// their events is unclear. Only a task with a recorded delivery counts, and the
// first one must be in the report window.
type ModelUnclearOrder struct {
	DeliveredTasks int
	models         map[string]bool
}

// Hides reports whether a counted task can belong to model: a failed first
// review of that task is then missing in the rates of the model. A counted task
// without a known model can belong to each model, and a task with an alias (such
// as sonnet) to each full model name of that family.
func (u ModelUnclearOrder) Hides(model string) bool {
	if u.models[""] {
		return true
	}
	for hidden := range u.models {
		if SameModel(hidden, model) {
			return true
		}
	}
	return false
}

type ModelsWindow struct {
	Since       time.Time `json:"since"`
	Until       time.Time `json:"until"`
	Covered     bool      `json:"covered"`
	UnknownCode string    `json:"unknown_code,omitempty"`
}

type ModelQuality struct {
	Model string `json:"model"`
	Team  string `json:"team"`
	// Seat is omitted for the aggregate model/team/size report rows.
	Seat                 string          `json:"seat,omitempty"`
	Size                 string          `json:"size"`
	ConfirmedN           *int            `json:"confirmed_n"`
	ObservedN            int             `json:"observed_n,omitempty"`
	DeclaredUnconfirmedN *int            `json:"declared_unconfirmed_n"`
	Tasks                ModelTaskCounts `json:"tasks"`
	Rates                ModelRates      `json:"rates"`
	BriefChangedRounds   int             `json:"brief_changed_rounds"`
	BriefChangedRejected int             `json:"brief_changed_rejected"`
	CostPerAccepted      ModelCost       `json:"cost_per_accepted"`
	Tagged               []ModelMiss     `json:"tagged"`
}

type ModelTaskCounts struct {
	Delivered      int `json:"delivered"`
	AwaitingReview int `json:"awaiting_review"`
	PassFirst      int `json:"pass_first"`
	Fix            int `json:"fix"`
	Takeover       int `json:"takeover"`
	Escapes        int `json:"escapes"`
	FalseDone      int `json:"false_done"`
}

type ModelRates struct {
	FirstPass        *float64 `json:"first_pass"`
	ReworkRoundsMean *float64 `json:"rework_rounds_mean"`
	Takeover         *float64 `json:"takeover"`
	Escape           *float64 `json:"escape"`
	FalseDone        *float64 `json:"false_done"`
}

// ModelCost preserves the primary partial reason and separate coverage
// units. Rows are accepted usage responses. Tasks are the settled cohort in
// an aggregate report; task-level costs leave those task counts unset.
// TokenStatus, Tokens, and TokenRows track token coverage independently from
// USD pricing: unpriced rows still preserve exact attributed tokens.
type ModelCost struct {
	Status        string               `json:"status"`
	USD           *float64             `json:"usd"`
	Reason        string               `json:"reason,omitempty"`
	CostKind      string               `json:"cost_kind,omitempty"`
	PricedRows    int                  `json:"priced_rows,omitempty"`
	AcceptedRows  int                  `json:"accepted_rows,omitempty"`
	CoveredTasks  int                  `json:"covered_tasks,omitempty"`
	AcceptedTasks int                  `json:"accepted_tasks,omitempty"`
	Tokens        *taskcost.TokenUsage `json:"tokens,omitempty"`
	TokenStatus   string               `json:"token_status,omitempty"`
	TokenRows     int                  `json:"token_rows,omitempty"`
	ActiveSeconds *float64             `json:"active_seconds,omitempty"`
}

type ModelMiss struct {
	Miss     string         `json:"miss"`
	Count    int            `json:"count"`
	Examples []ModelExample `json:"examples"`
}

type ModelExample struct {
	Task        string  `json:"task"`
	MsgID       string  `json:"msg_id"`
	SHA         string  `json:"sha"`
	Repo        *string `json:"repo"`
	Team        string  `json:"team"`
	LeadVerdict string  `json:"lead_verdict"`
	Severity    string  `json:"sev"`
	InBrief     bool    `json:"in_brief"`
}

type modelsPage struct {
	Available bool
	Empty     bool
	Since     string
	Until     string
	// Window is the page's "Dec 2 – Dec 9"; Since and Until stay in the
	// text face.
	Window   string
	Coverage string
	// CoverageNote is the page's plain sentence for an incomplete window;
	// Coverage keeps the reason code for the text and JSON faces.
	CoverageNote string
	Unmatched    string
	Models       []modelQualityRow
	Notes        []string
	EmptyText    string
	// Nothing says a complete model history holds nothing to report: no
	// model row, no task without attribution, no unmatched message and no
	// note. Only then a page with no spend leaves the section out.
	Nothing bool
}

type modelQualityRow struct {
	Name, Team, Size string
	Delivered        int
	Attribution      modelMetric
	FirstPass        modelMetric
	Rework           modelMetric
	BriefChanged     modelMetric
	Takeover         modelMetric
	Escapes          modelMetric
	FalseDone        modelMetric
	Cost             modelMetric
	Misses           []modelMissView
}

type modelMetric struct {
	Value, Detail string
}

type modelMissView struct {
	Code, Label, Count string
	Examples           []modelExampleView
}

type modelExampleView struct {
	Task, SHA, FullSHA string
	Verdict, Severity  string
	Brief, Team, Repo  string
}

func modelsViewFields(m Model) map[string]any {
	return map[string]any{"models": m.Models}
}

// MarshalJSON keeps every board face's arrays stable, including model.json.
func (report ModelsReport) MarshalJSON() ([]byte, error) {
	type wire ModelsReport
	if report.Models == nil {
		report.Models = []ModelQuality{}
	}
	return json.Marshal(wire(report))
}

func (model ModelQuality) MarshalJSON() ([]byte, error) {
	type wire ModelQuality
	if model.Tagged == nil {
		model.Tagged = []ModelMiss{}
	}
	return json.Marshal(wire(model))
}

func (miss ModelMiss) MarshalJSON() ([]byte, error) {
	type wire ModelMiss
	if miss.Examples == nil {
		miss.Examples = []ModelExample{}
	}
	return json.Marshal(wire(miss))
}

// MarshalJSON exposes a worktree label on board faces. Only the task-detail
// command exposes the machine-local path used for local audit work.
func (example ModelExample) MarshalJSON() ([]byte, error) {
	type wire ModelExample
	if example.Repo != nil {
		label := modelRepoName(example.Repo)
		example.Repo = &label
	}
	return json.Marshal(wire(example))
}

func modelsViewPage(m Model) modelsPage {
	if m.Models == nil {
		return modelsPage{}
	}
	report := m.Models
	page := modelsPage{
		Available: true,
		Empty:     len(report.Models) == 0,
		Since:     modelsTime(report.Window.Since),
		Until:     modelsTime(report.Window.Until),
		Window:    pageDay(report.Window.Since.Local(), m.GeneratedAt) + " – " + pageDay(report.Window.Until.Local(), m.GeneratedAt),
		Coverage:  "complete",
		Unmatched: modelsPercent(&report.UnmatchedRate),
		Models:    make([]modelQualityRow, 0, len(report.Models)),
		Notes:     append([]string(nil), report.Notes...),
		EmptyText: "No model activity in this window.",
	}
	unattributed := report.Unattributed != nil && report.Unattributed.DeliveredTasks > 0
	if page.Empty && unattributed {
		page.EmptyText = "No attributed model rows in this window."
	}
	page.Nothing = page.Empty && report.Window.Covered && !unattributed && report.UnmatchedRate == 0 && len(report.Notes) == 0
	if !report.Window.Covered {
		page.Coverage = "incomplete"
		page.CoverageNote = "Some model history is missing."
		if report.Window.UnknownCode != "" {
			page.Coverage += " (" + report.Window.UnknownCode + ")"
		}
	}
	for _, model := range report.Models {
		n := model.Tasks.Delivered
		row := modelQualityRow{
			Name: model.Model, Team: model.Team, Size: model.Size, Delivered: n,
			Attribution: modelsAttribution(model),
			FirstPass:   modelsRate(model.Rates.FirstPass, model.Tasks, fmt.Sprintf("%d passed first", model.Tasks.PassFirst)),
			Rework:      modelsRework(model.Rates.ReworkRoundsMean, model.Tasks),
			BriefChanged: modelMetric{Value: fmt.Sprintf("%d %s", model.BriefChangedRounds,
				modelHistoryPlural(model.BriefChangedRounds, "round"))},
			Takeover:  modelsRate(model.Rates.Takeover, model.Tasks, fmt.Sprintf("%d takeover", model.Tasks.Takeover)),
			Escapes:   modelsRate(model.Rates.Escape, model.Tasks, fmt.Sprintf("%d escapes", model.Tasks.Escapes)),
			FalseDone: modelsRate(model.Rates.FalseDone, model.Tasks, fmt.Sprintf("%d false done", model.Tasks.FalseDone)),
			Cost:      modelsCost(model.CostPerAccepted),
			Misses:    make([]modelMissView, 0, len(model.Tagged)),
		}
		for _, miss := range model.Tagged {
			view := modelMissView{
				Code: miss.Miss, Label: modelMissLabel(miss.Miss),
				Count:    fmt.Sprintf("%d findings", miss.Count),
				Examples: make([]modelExampleView, 0, len(miss.Examples)),
			}
			if miss.Count == 1 {
				view.Count = "1 finding"
			}
			for _, example := range miss.Examples {
				sha := example.SHA
				if len(sha) > 12 {
					sha = sha[:12]
				}
				brief := "not in brief"
				if example.InBrief {
					brief = "in brief"
				}
				view.Examples = append(view.Examples, modelExampleView{
					Task: example.Task, SHA: sha, FullSHA: example.SHA,
					Verdict: example.LeadVerdict, Severity: example.Severity,
					Brief: brief, Team: example.Team, Repo: modelRepoLabel(example.Repo),
				})
			}
			row.Misses = append(row.Misses, view)
		}
		page.Models = append(page.Models, row)
	}
	return page
}

func modelsTime(t time.Time) string {
	return t.UTC().Format("2 Jan 2006 15:04 UTC")
}

func modelsAttribution(model ModelQuality) modelMetric {
	n := model.Tasks.Delivered
	if model.ConfirmedN == nil || model.DeclaredUnconfirmedN == nil {
		return modelMetric{Value: "attribution not recorded"}
	}
	confirmed, declared := *model.ConfirmedN, *model.DeclaredUnconfirmedN
	if n < 0 || confirmed < 0 || declared < 0 || model.ObservedN < 0 || confirmed > n-declared-model.ObservedN {
		return modelMetric{Value: "attribution unknown", Detail: "inconsistent counts"}
	}
	metric := modelMetric{
		Value:  fmt.Sprintf("%d of %d confirmed", confirmed, n),
		Detail: fmt.Sprintf("%d declared unconfirmed", declared),
	}
	if model.ObservedN > 0 {
		metric.Detail = fmt.Sprintf("%d observed · %s", model.ObservedN, metric.Detail)
	}
	return metric
}

func modelsRate(rate *float64, tasks ModelTaskCounts, detail string) modelMetric {
	metric := modelMetric{Value: modelsPercent(rate), Detail: modelsTaskDenominator(tasks)}
	if rate != nil {
		metric.Detail += " · " + detail
	}
	return metric
}

func modelsRework(rounds *float64, tasks ModelTaskCounts) modelMetric {
	metric := modelMetric{Value: "unavailable", Detail: modelsTaskDenominator(tasks)}
	if rounds == nil {
		return metric
	}
	unit := "rounds"
	if *rounds == 1 {
		unit = "round"
	}
	metric.Value = strconv.FormatFloat(*rounds, 'f', -1, 64) + " " + unit
	return metric
}

func modelsTaskDenominator(tasks ModelTaskCounts) string {
	return fmt.Sprintf("n=%d (%d awaiting review)", tasks.Delivered, tasks.AwaitingReview)
}

func modelsPercent(rate *float64) string {
	if rate == nil {
		return "unavailable"
	}
	value := strconv.FormatFloat(*rate*100, 'f', 1, 64)
	return strings.TrimSuffix(value, ".0") + "%"
}

func modelsMissRate(rate *float64, settled int) string {
	findings := int(math.Round(*rate * float64(settled)))
	return fmt.Sprintf("%s (%d %s / %d %s)", modelsPercent(rate), findings,
		modelHistoryPlural(findings, "finding"), settled, modelHistoryPlural(settled, "settled task"))
}

func modelsCost(cost ModelCost) modelMetric {
	metric := modelMetric{Value: "unavailable"}
	if cost.USD == nil || cost.Status == "unavailable" {
		if cost.Reason == modelCostReasonNotRead {
			metric.Value = modelCostTextReason(cost.Reason)
		} else if cost.Reason != "" {
			metric.Detail = modelCostTextReason(cost.Reason)
		}
	} else {
		metric.Value = "$" + strconv.FormatFloat(*cost.USD, 'f', 2, 64)
		if cost.Status == "partial" {
			metric.Detail = "lower bound · " + modelCostTextReason(cost.Reason)
		}
		if cost.CostKind != "" {
			if metric.Detail != "" {
				metric.Detail += " · "
			}
			metric.Detail += cost.CostKind
		}
		setCostCoverage(&metric, cost)
		return metric
	}
	setCostCoverage(&metric, cost)
	return metric
}

// setCostCoverage distinguishes accepted tasks from their usage responses.
// Empty fields from older reports preserve their established display.
func setCostCoverage(metric *modelMetric, cost ModelCost) {
	var coverage []string
	if cost.AcceptedTasks > 0 {
		coverage = append(coverage, strconv.Itoa(cost.CoveredTasks)+" of "+strconv.Itoa(cost.AcceptedTasks)+" accepted tasks with cost")
	}
	if cost.AcceptedRows > 0 {
		coverage = append(coverage, strconv.Itoa(cost.PricedRows)+" of "+strconv.Itoa(cost.AcceptedRows)+" responses priced")
	}
	if text := strings.Join(coverage, " · "); text != "" {
		if metric.Detail != "" {
			metric.Detail += " · "
		}
		metric.Detail += text
	}
}

func modelMissLabel(code string) string {
	labels := map[string]string{
		"X1": "Tests missing or weak",
		"X2": "Edge or error path",
		"X3": "Ignored a brief requirement",
		"X4": "Changed what was not asked",
		"X5": "False claim",
		"X6": "Security or guard gap",
		"X7": "Quality-bar miss",
		"X8": "Docs not updated",
	}
	if label := labels[code]; label != "" {
		return label
	}
	return "Unclassified miss"
}

func modelRepoLabel(repo *string) string {
	if repo == nil {
		return "repo unavailable"
	}
	return "repo " + modelRepoName(repo)
}

func modelRepoName(repo *string) string {
	label := filepath.Base(filepath.Clean(*repo))
	if label == "" || label == "." || label == ".." || label == string(filepath.Separator) {
		return "unavailable"
	}
	return label
}

func qualityMeasurementRate(measurement QualityMeasurement) string {
	if measurement.Rate == nil {
		return "unknown"
	}
	text := modelsMissRate(measurement.Rate, measurement.N)
	if measurement.Verified && measurement.pendingReviews > 0 {
		text += fmt.Sprintf(" (%d not settled)", measurement.pendingReviews)
	}
	return text
}

func qualityReviewStatus(measurement QualityMeasurement, open bool) string {
	switch {
	case open:
		return ""
	case measurement.waitingReviews:
		return fmt.Sprintf("in progress (waiting for %d reviews)", measurement.pendingReviews)
	case measurement.pendingReviews > 0 && !measurement.Verified:
		return fmt.Sprintf("unknown (%d tasks not settled)", measurement.pendingReviews)
	default:
		return ""
	}
}

// WriteModelsText renders the same report as the board's Models view.
func WriteModelsText(w io.Writer, m Model) error {
	var text strings.Builder
	writeModelsText(&text, m)
	_, err := io.WriteString(w, text.String())
	return err
}

func writeModelsText(b *strings.Builder, m Model) {
	page := modelsViewPage(m)
	if !page.Available {
		b.WriteString("Model metrics are not recorded in this snapshot.\n")
		return
	}
	fmt.Fprintf(b, "Window: %s – %s · coverage %s · unmatched %s\n", page.Since, page.Until, page.Coverage, page.Unmatched)
	for _, note := range page.Notes {
		b.WriteString(note + "\n")
	}
	if page.Empty {
		b.WriteString(page.EmptyText + "\n")
	}
	for _, model := range page.Models {
		fmt.Fprintf(b, "%s (team %s, size %s)\n", clean(model.Name), clean(model.Team), model.Size)
		fmt.Fprintf(b, "  Attribution: %s", model.Attribution.Value)
		if model.Attribution.Detail != "" {
			fmt.Fprintf(b, " (%s)", model.Attribution.Detail)
		}
		b.WriteString("\n")
		for _, metric := range []struct {
			name  string
			value modelMetric
		}{
			{"First pass", model.FirstPass}, {"Rework", model.Rework},
			{"Brief changes", model.BriefChanged},
			{"Takeover", model.Takeover}, {"Escapes", model.Escapes},
			{"False done", model.FalseDone}, {"Cost per accepted task", model.Cost},
		} {
			fmt.Fprintf(b, "  %s: %s", metric.name, metric.value.Value)
			if metric.value.Detail != "" {
				fmt.Fprintf(b, " (%s)", metric.value.Detail)
			}
			b.WriteString("\n")
		}
		if len(model.Misses) == 0 {
			b.WriteString("  Top misses: none\n")
			continue
		}
		b.WriteString("  Top misses:\n")
		for _, miss := range model.Misses {
			fmt.Fprintf(b, "    %s %s: %s\n", miss.Code, miss.Label, miss.Count)
			for _, example := range miss.Examples {
				fmt.Fprintf(b, "      %s · %s · %s · %s severity · %s · team %s · %s\n",
					clean(example.Task), example.SHA, example.Verdict, example.Severity, example.Brief, clean(example.Team), clean(example.Repo))
			}
		}
	}
	if change := m.Models.QualityChange; change != nil {
		baseline := qualityMeasurementRate(change.Baseline)
		current := qualityMeasurementRate(change.Current)
		fmt.Fprintf(b, "Quality change: %s %s · %s -> %s\n", clean(change.Change.Model), clean(change.Change.Miss), baseline, current)
		fmt.Fprintf(b, "  Recorded baseline: %s.\n", modelsMissRate(&change.Change.BaselineRate, change.Change.BaselineN))
		if bar := change.Change.KeepBar; bar != nil && change.MaxMissRate != nil {
			maximum := *change.MaxMissRate
			fmt.Fprintf(b, "  Keep bar: miss rate at most %.1f%% (%d weeks, %.1f x %.1f%% weekly swing, history sufficient %t).\n",
				100*maximum, bar.HistoryWeeks, bar.SwingMultiplier, 100*bar.WeeklySwing, bar.HistorySufficient)
		}
		if change.Verdict == "bar_changed" && change.BarChangeCause != "" {
			fmt.Fprintf(b, "  Verdict: bar_changed (%s).\n", change.BarChangeCause)
		} else if change.Verdict != "" {
			fmt.Fprintf(b, "  Verdict: %s.\n", change.Verdict)
		}
		fmt.Fprintf(b, "  Verification window: %s – %s · verified %t\n", modelsTime(change.Current.Since), modelsTime(change.Current.Until), change.Current.Verified)
		fmt.Fprintf(b, "  Template %s · %s\n", clean(change.Change.Template), clean(change.Change.Edit))
		baselineStatus := qualityReviewStatus(change.Baseline, false)
		currentStatus := qualityReviewStatus(change.Current, change.open)
		if baselineStatus != "" {
			fmt.Fprintf(b, "  Baseline %s.\n", baselineStatus)
		}
		if currentStatus != "" {
			fmt.Fprintf(b, "  Current %s.\n", currentStatus)
		}
		switch {
		case change.open && change.ReviewDue:
			fmt.Fprintf(b, "  Review due at 30 settled tasks (%d so far) or %s; current rate verified after %s; record no rate before then.\n", change.TasksSinceStart, modelsTime(change.Change.Started.Add(QualityChangeMaxAge)), modelsTime(change.Current.Until))
		case change.open:
			fmt.Fprintf(b, "  Review due at 30 settled tasks (%d so far) or %s.\n", change.TasksSinceStart, modelsTime(change.Change.Started.Add(QualityChangeMaxAge)))
		case change.ReviewDue && (change.Baseline.waitingReviews || change.Current.waitingReviews):
		case change.ReviewDue && change.Baseline.Rate != nil && change.Current.Rate != nil:
			if change.Verdict == "" {
				b.WriteString("  Keep or roll back now.\n")
			}
		case change.ReviewDue:
			b.WriteString("  Comparison unknown.\n")
		case change.Baseline.Rate != nil && change.Current.Rate != nil:
			b.WriteString("  Comparison ready; review not due.\n")
		default:
			b.WriteString("  Comparison unknown.\n")
		}
	}
}
