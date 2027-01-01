package board

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"time"
)

// RetroFlowReport separates recorded operation time from time between
// operations. A nil mean or share means that its evidence is unavailable.
type RetroFlowReport struct {
	Actual     RetroFlowDuration  `json:"actual"`
	NoWait     RetroFlowDuration  `json:"no_wait"`
	Stages     []RetroFlowStage   `json:"stages"`
	Scheduling RetroFlowWait      `json:"scheduling"`
	Repair     RetroFlowWait      `json:"repair"`
	Reviewers  RetroFlowReviewers `json:"reviewers"`
	Findings   *RetroFlowFindings `json:"post_delivery_findings"`
}

// RetroFlowFindings counts delivered fix-of tasks after the source delivery.
// Unknown lineages stay visible and are never included in a zero count.
type RetroFlowFindings struct {
	Count   int `json:"count"`
	Unknown int `json:"unknown"`
	Total   int `json:"total"`
}

// RetroFlowReviewers measures strict-reviewer pairing only when both the
// author and final reviewers have at least eight typed verdicts in the cohort.
// Strictness is the upper half by raw changes-requested rate, not defect skill.
type RetroFlowReviewers struct {
	Strict  int      `json:"strict"`
	Covered int      `json:"covered"`
	Total   int      `json:"total"`
	Share   *float64 `json:"share"`
}

// RetroFlowDuration reports a mean only over rows with the required evidence.
type RetroFlowDuration struct {
	MeanSeconds *float64 `json:"mean_seconds"`
	Covered     int      `json:"covered"`
	Total       int      `json:"total"`
}

// RetroFlowStage is one part of the ready-to-user timeline. Operation stages
// have zero recoverable wait by definition: their recorded durations are held
// fixed in the no-wait bound. The bound is not an optimal-schedule claim.
type RetroFlowStage struct {
	Stage        string   `json:"stage"`
	TotalSeconds float64  `json:"total_seconds"`
	WaitSeconds  float64  `json:"wait_seconds"`
	ShareOfWait  *float64 `json:"share_of_wait"`
	Operation    bool     `json:"operation"`
}

// RetroFlowWait reports queue intervals and the part with recorded evidence
// of an available seat or a busy builder, respectively.
type RetroFlowWait struct {
	TotalSeconds         float64  `json:"total_seconds"`
	SeatAvailableSeconds *float64 `json:"seat_available_seconds"`
	BuilderBusySeconds   *float64 `json:"builder_busy_seconds"`
	Covered              int      `json:"covered"`
}

type retroFlowInterval struct {
	start time.Time
	end   time.Time
	row   int
}

type retroFlowRow struct {
	session, seat                    string
	ready, started, merged, released time.Time
	operations, waits                map[string]float64
	busy                             []retroFlowInterval
	scheduling                       retroFlowInterval
	repair                           []retroFlowInterval
	actual, noWait                   float64
}

func buildRetroFlow(report RetroDeliveryReport) RetroFlowReport {
	flow := RetroFlowReport{Stages: []RetroFlowStage{}}
	flow.Actual.Total = len(report.Rows)
	flow.NoWait.Total = len(report.Rows)
	flow.Reviewers.Total = len(report.Rows)
	if !report.HistoryCovered {
		return flow
	}
	flow.Reviewers = retroFlowReviewerPairing(report.Rows)
	var actualTotal float64
	rows := make([]retroFlowRow, len(report.Rows))
	complete := make([]bool, len(report.Rows))
	for i, row := range report.Rows {
		if row.ReadyAt != nil && row.ReleasedAt != nil && !row.ReleasedAt.Before(*row.ReadyAt) {
			actualTotal += row.ReleasedAt.Sub(*row.ReadyAt).Seconds()
			flow.Actual.Covered++
		}
		parsed, ok := parseRetroFlowRow(row, i)
		rows[i] = parsed
		if !ok {
			continue
		}
		complete[i] = true
		flow.NoWait.Covered++
		flow.Scheduling.Covered++
		flow.Repair.Covered++
	}
	if flow.Actual.Covered > 0 {
		flow.Actual.MeanSeconds = floatPointer(actualTotal / float64(flow.Actual.Covered))
	}
	overlapKnown := true
	for i := range rows {
		if len(rows[i].busy) > 0 && !retroFlowIdentityKnown(rows[i]) {
			overlapKnown = false
			break
		}
	}
	stageNames := []string{"scheduling", "build", "review", "repair", "merge", "release"}
	totals := map[string]float64{}
	var noWaitTotal, waitTotal float64
	for i := range rows {
		if !complete[i] {
			continue
		}
		row := &rows[i]
		noWaitTotal += row.noWait
		waitTotal += row.actual - row.noWait
		for _, stage := range stageNames {
			totals[stage] += row.operations[stage] + row.waits[stage]
		}
		flow.Scheduling.TotalSeconds += row.waits["scheduling"]
		flow.Repair.TotalSeconds += row.operations["repair"]
		if retroFlowIdentityKnown(*row) {
			otherBusy := retroFlowBusyIntervals(rows, i)
			if flow.Scheduling.SeatAvailableSeconds == nil {
				flow.Scheduling.SeatAvailableSeconds = floatPointer(0)
			}
			*flow.Scheduling.SeatAvailableSeconds += retroFlowOutsideIntervals(row.scheduling, otherBusy)
			if flow.Repair.BuilderBusySeconds == nil {
				flow.Repair.BuilderBusySeconds = floatPointer(0)
			}
			for _, repair := range row.repair {
				*flow.Repair.BuilderBusySeconds += retroFlowInsideIntervals(repair, otherBusy)
			}
		}
	}
	if !overlapKnown {
		flow.Scheduling.SeatAvailableSeconds = nil
		flow.Repair.BuilderBusySeconds = nil
	}
	if flow.NoWait.Covered > 0 {
		flow.NoWait.MeanSeconds = floatPointer(noWaitTotal / float64(flow.NoWait.Covered))
		for _, stage := range stageNames {
			entry := RetroFlowStage{Stage: stage, TotalSeconds: totals[stage], Operation: stage != "scheduling" && stage != "merge" && stage != "release"}
			if entry.Operation {
				entry.WaitSeconds = 0
			} else {
				entry.WaitSeconds = totals[stage]
			}
			if waitTotal > 0 {
				entry.ShareOfWait = floatPointer(entry.WaitSeconds / waitTotal)
			}
			flow.Stages = append(flow.Stages, entry)
		}
	}
	return flow
}

func parseRetroFlowRow(row RetroDeliveryRow, index int) (retroFlowRow, bool) {
	parsed := retroFlowRow{operations: map[string]float64{}, waits: map[string]float64{}, session: row.Session, seat: row.Seat}
	if row.StartedAt == nil || len(row.historyReviews) == 0 {
		return parsed, false
	}
	parsed.started = *row.StartedAt
	reviews := make([]retroDeliveryReviewHistory, 0, len(row.historyReviews))
	for _, review := range row.historyReviews {
		// Land-time verdict records have no request time. A direct handoff, when
		// present, supplies the operation interval; the verdict remains evidence.
		if review.requestedAt.IsZero() {
			continue
		}
		reviews = append(reviews, review)
	}
	if len(reviews) == 0 {
		return parsed, false
	}
	sort.SliceStable(reviews, func(i, j int) bool {
		if reviews[i].effectiveRound() != reviews[j].effectiveRound() {
			return reviews[i].effectiveRound() < reviews[j].effectiveRound()
		}
		if !reviews[i].requestedAt.Equal(reviews[j].requestedAt) {
			return reviews[i].requestedAt.Before(reviews[j].requestedAt)
		}
		return reviews[i].responseID < reviews[j].responseID
	})
	if reviews[0].requestedAt.IsZero() || reviews[0].requestedAt.Before(parsed.started) {
		return parsed, false
	}
	parsed.operations["build"] = reviews[0].requestedAt.Sub(parsed.started).Seconds()
	parsed.busy = append(parsed.busy, retroFlowInterval{start: parsed.started, end: reviews[0].requestedAt, row: index})
	var lastReviewed time.Time
	for at := 0; at < len(reviews); {
		end := at + 1
		for end < len(reviews) && reviews[end].effectiveRound() == reviews[at].effectiveRound() {
			end++
		}
		requested, reviewed := reviews[at].requestedAt, reviews[at].reviewedAt
		for _, review := range reviews[at:end] {
			if review.requestedAt.IsZero() || review.reviewedAt.IsZero() || review.reviewedAt.Before(review.requestedAt) {
				return parsed, false
			}
			if review.requestedAt.Before(requested) {
				requested = review.requestedAt
			}
			if review.reviewedAt.After(reviewed) {
				reviewed = review.reviewedAt
			}
		}
		if reviewed.Before(requested) {
			return parsed, false
		}
		lastReviewed = reviewed
		parsed.operations["review"] += reviewed.Sub(requested).Seconds()
		if end < len(reviews) {
			next := reviews[end].requestedAt
			if next.IsZero() || next.Before(reviewed) {
				return parsed, false
			}
			repair := retroFlowInterval{start: reviewed, end: next, row: index}
			parsed.repair = append(parsed.repair, repair)
			parsed.busy = append(parsed.busy, repair)
			parsed.operations["repair"] += next.Sub(reviewed).Seconds()
		}
		at = end
	}
	if row.ReadyAt == nil || row.MergedAt == nil || row.ReleasedAt == nil {
		return parsed, false
	}
	parsed.ready, parsed.merged, parsed.released = *row.ReadyAt, *row.MergedAt, *row.ReleasedAt
	if parsed.started.Before(parsed.ready) || parsed.merged.Before(parsed.started) || parsed.released.Before(parsed.merged) || lastReviewed.After(parsed.merged) {
		return parsed, false
	}
	parsed.waits["merge"] = parsed.merged.Sub(lastReviewed).Seconds()
	parsed.scheduling = retroFlowInterval{start: parsed.ready, end: parsed.started, row: index}
	parsed.waits["scheduling"] = parsed.started.Sub(parsed.ready).Seconds()
	parsed.waits["release"] = parsed.released.Sub(parsed.merged).Seconds()
	parsed.actual = parsed.released.Sub(parsed.ready).Seconds()
	parsed.noWait = parsed.operations["build"] + parsed.operations["review"] + parsed.operations["repair"]
	if parsed.noWait > parsed.actual {
		return parsed, false
	}
	return parsed, true
}

func retroFlowIdentityKnown(row retroFlowRow) bool {
	return row.session != "" && row.seat != ""
}

func retroFlowBusyIntervals(rows []retroFlowRow, except int) []retroFlowInterval {
	var intervals []retroFlowInterval
	if !retroFlowIdentityKnown(rows[except]) {
		return nil
	}
	for i := range rows {
		if i == except || len(rows[i].busy) == 0 || !retroFlowIdentityKnown(rows[i]) || rows[i].session != rows[except].session || rows[i].seat != rows[except].seat {
			continue
		}
		intervals = append(intervals, rows[i].busy...)
	}
	return mergeRetroFlowIntervals(intervals)
}

func mergeRetroFlowIntervals(intervals []retroFlowInterval) []retroFlowInterval {
	sort.Slice(intervals, func(i, j int) bool { return intervals[i].start.Before(intervals[j].start) })
	merged := intervals[:0]
	for _, interval := range intervals {
		if !interval.end.After(interval.start) {
			continue
		}
		if len(merged) == 0 || interval.start.After(merged[len(merged)-1].end) {
			merged = append(merged, interval)
			continue
		}
		if interval.end.After(merged[len(merged)-1].end) {
			merged[len(merged)-1].end = interval.end
		}
	}
	return merged
}

func retroFlowInsideIntervals(interval retroFlowInterval, others []retroFlowInterval) float64 {
	var seconds float64
	for _, other := range others {
		start, end := interval.start, interval.end
		if other.start.After(start) {
			start = other.start
		}
		if other.end.Before(end) {
			end = other.end
		}
		if end.After(start) {
			seconds += end.Sub(start).Seconds()
		}
	}
	return seconds
}

func retroFlowOutsideIntervals(interval retroFlowInterval, others []retroFlowInterval) float64 {
	return interval.end.Sub(interval.start).Seconds() - retroFlowInsideIntervals(interval, others)
}

type retroFlowReviewerRate struct {
	key      string
	verdicts int
	rejected int
	strict   bool
}

func retroFlowReviewerPairing(rows []RetroDeliveryRow) RetroFlowReviewers {
	result := RetroFlowReviewers{Total: len(rows)}
	rates := map[string]*retroFlowReviewerRate{}
	for _, row := range rows {
		duplicates := duplicateFinalApprovalOutcomes(row)
		for _, review := range row.historyReviews {
			if duplicates[review.responseID] || review.reviewer == "" || review.verdict != "pass" && review.verdict != "fix" {
				continue
			}
			key := review.session + "/" + review.reviewer
			rate := rates[key]
			if rate == nil {
				rate = &retroFlowReviewerRate{key: key}
				rates[key] = rate
			}
			rate.verdicts++
			if review.verdict == "fix" {
				rate.rejected++
			}
		}
	}
	qualified := make([]*retroFlowReviewerRate, 0, len(rates))
	for _, rate := range rates {
		if rate.verdicts >= 8 {
			qualified = append(qualified, rate)
		}
	}
	sort.Slice(qualified, func(i, j int) bool {
		a, b := float64(qualified[i].rejected)/float64(qualified[i].verdicts), float64(qualified[j].rejected)/float64(qualified[j].verdicts)
		if a != b {
			return a > b
		}
		return qualified[i].key < qualified[j].key
	})
	for i := 0; i < (len(qualified)+1)/2; i++ {
		qualified[i].strict = true
	}
	for _, row := range rows {
		author := rates[row.Session+"/"+row.Seat]
		if author == nil || author.verdicts < 8 || author.strict || len(row.historyReviews) == 0 {
			continue
		}
		highest := 0
		for _, review := range row.historyReviews {
			highest = max(highest, review.effectiveRound())
		}
		finalReviewers := map[string]bool{}
		known := true
		strict := false
		duplicates := duplicateFinalApprovalOutcomes(row)
		for _, review := range row.historyReviews {
			if duplicates[review.responseID] || review.effectiveRound() != highest || finalReviewers[review.session+"/"+review.reviewer] {
				continue
			}
			finalReviewers[review.session+"/"+review.reviewer] = true
			reviewer := rates[review.session+"/"+review.reviewer]
			if reviewer == nil || reviewer.verdicts < 8 {
				known = false
				break
			}
			strict = strict || reviewer.strict
		}
		if !known || len(finalReviewers) == 0 {
			continue
		}
		result.Covered++
		if strict {
			result.Strict++
		}
	}
	if result.Covered > 0 {
		result.Share = floatPointer(float64(result.Strict) / float64(result.Covered))
	}
	return result
}

func (s Snapshot) retroFlowPostDeliveryFindings(since, until time.Time) RetroFlowFindings {
	var result RetroFlowFindings
	reviews, conflicts := s.escapeReviewRecords()
	deliveries := map[escapeTaskKey][]time.Time{}
	invalidDelivery := map[escapeTaskKey]bool{}
	for _, message := range s.Messages {
		if message.ContextError != "" || message.Context["event"] != "delivered" {
			continue
		}
		task, _ := message.Context["task"].(string)
		if task == "" || !slices.Contains(message.Labels, "task:"+task) {
			continue
		}
		key := escapeTaskKey{namespace: message.Namespace, task: task}
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil {
			invalidDelivery[key] = true
			continue
		}
		deliveries[key] = append(deliveries[key], at)
	}
	for _, fix := range s.escapeFixRecords() {
		at, known := fix.first, fix.hasTime
		if !known {
			at, known = fix.fallbackFirst, fix.hasFallback
		}
		if !escapeInWindow(at, known, since, until) {
			continue
		}
		result.Total++
		if fix.reason != "" || !fix.hasTime || len(fix.origins) != 1 {
			result.Unknown++
			continue
		}
		origin := escapeTaskKey{namespace: fix.task.namespace, task: singleEscapeOrigin(fix.origins)}
		_, final := finalEscapeReview(reviews[origin])
		if conflicts[origin] || final == nil || final.verdict != "pass" || !final.hasTimestamp || !fix.first.After(final.at) {
			result.Unknown++
			continue
		}
		afterDelivery := false
		for _, deliveredAt := range deliveries[origin] {
			if fix.first.After(deliveredAt) {
				afterDelivery = true
				break
			}
		}
		if afterDelivery {
			result.Count++
		} else if len(deliveries[origin]) == 0 || invalidDelivery[origin] {
			result.Unknown++
		}
	}
	return result
}

func floatPointer(value float64) *float64 { return &value }

// WriteRetroFlow prints aggregate timing evidence without task or seat names.
func WriteRetroFlow(w io.Writer, flow RetroFlowReport) error {
	if flow.Actual.Total == 0 {
		return nil
	}
	if _, err := fmt.Fprintln(w, "\nFlow (released tasks):"); err != nil {
		return err
	}
	writeDuration := func(name string, metric RetroFlowDuration) error {
		value := "unknown"
		if metric.MeanSeconds != nil {
			value = (time.Duration(*metric.MeanSeconds) * time.Second).Round(time.Second).String()
		}
		_, err := fmt.Fprintf(w, "  %s: %s (coverage %d/%d)\n", name, value, metric.Covered, metric.Total)
		return err
	}
	if err := writeDuration("actual ready to user", flow.Actual); err != nil {
		return err
	}
	if err := writeDuration("same operations, no queue", flow.NoWait); err != nil {
		return err
	}
	for _, stage := range flow.Stages {
		share := "unknown"
		if stage.ShareOfWait != nil {
			share = fmt.Sprintf("%.1f%%", *stage.ShareOfWait*100)
		}
		if _, err := fmt.Fprintf(w, "  %s: %s; share of between-operation wait %s\n", stage.Stage,
			(time.Duration(stage.TotalSeconds) * time.Second).Round(time.Second), share); err != nil {
			return err
		}
	}
	if flow.Scheduling.Covered > 0 {
		available := "unknown"
		if flow.Scheduling.SeatAvailableSeconds != nil {
			available = (time.Duration(*flow.Scheduling.SeatAvailableSeconds) * time.Second).Round(time.Second).String()
		}
		if _, err := fmt.Fprintf(w, "  ready-to-start with no other recorded build/repair: %s of %s\n",
			available, (time.Duration(flow.Scheduling.TotalSeconds) * time.Second).Round(time.Second)); err != nil {
			return err
		}
	}
	if flow.Repair.Covered > 0 {
		busy := "unknown"
		if flow.Repair.BuilderBusySeconds != nil {
			busy = (time.Duration(*flow.Repair.BuilderBusySeconds) * time.Second).Round(time.Second).String()
		}
		if _, err := fmt.Fprintf(w, "  repair time overlapping another build/repair by its seat: %s of %s\n",
			busy, (time.Duration(flow.Repair.TotalSeconds) * time.Second).Round(time.Second)); err != nil {
			return err
		}
	}
	reviewerShare := "unknown"
	if flow.Reviewers.Share != nil {
		reviewerShare = fmt.Sprintf("%.1f%%", *flow.Reviewers.Share*100)
	}
	if _, err := fmt.Fprintf(w, "  non-strict author with strict final reviewer: %s (%d/%d covered of %d deliveries; raw verdict strictness)\n",
		reviewerShare, flow.Reviewers.Strict, flow.Reviewers.Covered, flow.Reviewers.Total); err != nil {
		return err
	}
	findings := "unknown"
	if flow.Findings != nil {
		findings = fmt.Sprintf("%d (%d unknown of %d fix tasks)", flow.Findings.Count, flow.Findings.Unknown, flow.Findings.Total)
	}
	_, err := fmt.Fprintf(w, "  delivered fix-of lineages after source delivery: %s\n", findings)
	return err
}
