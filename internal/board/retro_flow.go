package board

import (
	"sort"
	"time"
)

// RetroFlowReport keeps each stage's evidence independent of the other stages.
type RetroFlowReport struct {
	Total      int              `json:"total"`
	Actual     RetroFlowMean    `json:"actual"`
	WaitShare  *float64         `json:"wait_share"`
	WaitRows   int              `json:"wait_rows"`
	Stages     []RetroFlowStage `json:"stages"`
	Idle       RetroFlowPart    `json:"ready_while_seat_free"`
	RepairBusy RetroFlowPart    `json:"repair_while_builder_busy"`
}
type RetroFlowMean struct {
	MeanSeconds *float64 `json:"mean_seconds"`
	Covered     int      `json:"covered"`
}
type RetroFlowStage struct {
	Stage string `json:"stage"`
	Wait  bool   `json:"wait"`
	RetroFlowMean
}
type RetroFlowPart struct {
	Seconds   *float64 `json:"seconds"`
	OfSeconds *float64 `json:"of_seconds"`
	Covered   int      `json:"covered"`
	Reason    string   `json:"reason"`
}
type retroFlowInterval struct{ start, end time.Time }
type retroFlowRound struct {
	requested, reviewed time.Time
	known               bool
}
type retroFlowRow struct {
	session, seat                    string
	ready, started, merged, released time.Time
	duration                         [6]float64
	known                            [6]bool
	busy, repairs                    []retroFlowInterval
	unknownBusy                      bool
	lifeStart, lifeEnd               time.Time
}

var retroFlowStageNames = [6]string{"ready", "build", "review", "repair", "merge", "release"}

func buildRetroFlow(report RetroDeliveryReport) RetroFlowReport {
	flow := RetroFlowReport{Total: len(report.Rows), Stages: make([]RetroFlowStage, 6)}
	for i, name := range retroFlowStageNames {
		flow.Stages[i].Stage, flow.Stages[i].Wait = name, i == 0 || i == 4 || i == 5
	}
	rows := make([]retroFlowRow, len(report.Rows))
	var actualTotal, waitTotal, completeActual float64
	var stageTotals [6]float64
	for i, row := range report.Rows {
		rows[i] = parseRetroFlowRow(row)
		parsed := &rows[i]
		allKnown := true
		for stage := range retroFlowStageNames {
			allKnown = allKnown && parsed.known[stage]
			if parsed.known[stage] {
				flow.Stages[stage].Covered++
				stageTotals[stage] += parsed.duration[stage]
			}
		}
		if parsed.ready.IsZero() || parsed.released.IsZero() || parsed.released.Before(parsed.ready) {
			continue
		}
		actual := parsed.released.Sub(parsed.ready).Seconds()
		actualTotal += actual
		flow.Actual.Covered++
		if allKnown {
			flow.WaitRows++
			completeActual += actual
			waitTotal += parsed.duration[0] + parsed.duration[4] + parsed.duration[5]
		}
	}
	if flow.Actual.Covered > 0 {
		flow.Actual.MeanSeconds = floatPointer(actualTotal / float64(flow.Actual.Covered))
	}
	for i := range flow.Stages {
		if flow.Stages[i].Covered > 0 {
			flow.Stages[i].MeanSeconds = floatPointer(stageTotals[i] / float64(flow.Stages[i].Covered))
		}
	}
	if completeActual > 0 {
		flow.WaitShare = floatPointer(waitTotal / completeActual)
	}
	flow.Idle = retroFlowOverlap(rows, true, report.HistoryCovered)
	flow.RepairBusy = retroFlowOverlap(rows, false, report.HistoryCovered)
	return flow
}
func parseRetroFlowRow(row RetroDeliveryRow) retroFlowRow {
	parsed := retroFlowRow{session: row.Session, seat: row.Seat}
	if row.ReadyAt != nil {
		parsed.ready = *row.ReadyAt
	}
	if row.StartedAt != nil {
		parsed.started = *row.StartedAt
	}
	if row.MergedAt != nil {
		parsed.merged = *row.MergedAt
	}
	if row.ReleasedAt != nil {
		parsed.released = *row.ReleasedAt
	}
	setRetroFlowStage(&parsed, 0, parsed.ready, parsed.started)
	setRetroFlowStage(&parsed, 5, parsed.merged, parsed.released)
	reviews := make([]retroDeliveryReviewHistory, 0, len(row.historyReviews))
	for _, review := range row.historyReviews {
		if !review.requestedAt.IsZero() {
			reviews = append(reviews, review)
		}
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
	if len(reviews) > 0 {
		setRetroFlowStage(&parsed, 1, parsed.started, reviews[0].requestedAt)
		if parsed.known[1] {
			parsed.busy = append(parsed.busy, retroFlowInterval{start: parsed.started, end: reviews[0].requestedAt})
		}
	}
	var rounds []retroFlowRound
	reviewKnown := len(reviews) > 0
	for at := 0; at < len(reviews); {
		end := at + 1
		for end < len(reviews) && reviews[end].effectiveRound() == reviews[at].effectiveRound() {
			end++
		}
		current := retroFlowRound{requested: reviews[at].requestedAt, reviewed: reviews[at].reviewedAt, known: true}
		for _, review := range reviews[at:end] {
			current.known = current.known && !review.reviewedAt.IsZero() && !review.reviewedAt.Before(review.requestedAt)
			if review.requestedAt.Before(current.requested) {
				current.requested = review.requestedAt
			}
			if review.reviewedAt.After(current.reviewed) {
				current.reviewed = review.reviewedAt
			}
		}
		reviewKnown = reviewKnown && current.known
		rounds = append(rounds, current)
		at = end
	}
	repairKnown := reviewKnown
	for i, current := range rounds {
		parsed.duration[2] += current.reviewed.Sub(current.requested).Seconds()
		if i+1 == len(rounds) {
			continue
		}
		next := rounds[i+1].requested
		repairKnown = repairKnown && !next.Before(current.reviewed)
		if !next.Before(current.reviewed) {
			parsed.repairs = append(parsed.repairs, retroFlowInterval{start: current.reviewed, end: next})
			parsed.duration[3] += next.Sub(current.reviewed).Seconds()
		}
	}
	parsed.known[2], parsed.known[3] = reviewKnown, repairKnown
	if !repairKnown {
		parsed.repairs = nil
		parsed.duration[3] = 0
	}
	parsed.busy = append(parsed.busy, parsed.repairs...)
	if len(rounds) > 0 && rounds[len(rounds)-1].known {
		setRetroFlowStage(&parsed, 4, rounds[len(rounds)-1].reviewed, parsed.merged)
	}
	parsed.unknownBusy = !parsed.known[1] || !parsed.known[3]
	parsed.lifeStart = earliestRetroFlowTime(parsed.ready, parsed.started)
	if len(reviews) > 0 {
		parsed.lifeStart = earliestRetroFlowTime(parsed.lifeStart, reviews[0].requestedAt)
	}
	parsed.lifeEnd = parsed.released
	if parsed.lifeEnd.IsZero() {
		parsed.lifeEnd = parsed.merged
	}
	return parsed
}
func setRetroFlowStage(row *retroFlowRow, stage int, start, end time.Time) {
	row.known[stage] = !start.IsZero() && !end.IsZero() && !end.Before(start)
	if row.known[stage] {
		row.duration[stage] = end.Sub(start).Seconds()
	}
}
func earliestRetroFlowTime(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}
func retroFlowOverlap(rows []retroFlowRow, ready, historyCovered bool) RetroFlowPart {
	if !historyCovered {
		return RetroFlowPart{Reason: "the history is incomplete"}
	}
	for _, row := range rows {
		if row.seat == "" {
			return RetroFlowPart{Reason: "a task has no seat name"}
		}
	}
	var seconds, ofSeconds float64
	covered := 0
	for i := range rows {
		stage := 3
		if ready {
			stage = 0
		}
		if !rows[i].known[stage] {
			continue
		}
		targets := rows[i].repairs
		if ready {
			targets = []retroFlowInterval{{start: rows[i].ready, end: rows[i].started}}
		}
		var others []retroFlowInterval
		uncertain := false
		for j := range rows {
			if i == j || rows[i].session != rows[j].session || rows[i].seat != rows[j].seat {
				continue
			}
			others = append(others, rows[j].busy...)
			for _, target := range targets {
				uncertain = uncertain || rows[j].unknownBusy && retroFlowCanOverlap(rows[j], target)
			}
		}
		if uncertain {
			return RetroFlowPart{Reason: "another task has an incomplete build or repair interval"}
		}
		others = mergeRetroFlowIntervals(others)
		for _, target := range targets {
			inside := retroFlowInsideIntervals(target, others)
			duration := target.end.Sub(target.start).Seconds()
			ofSeconds += duration
			if ready {
				seconds += duration - inside
			} else {
				seconds += inside
			}
		}
		covered++
	}
	if covered == 0 {
		return RetroFlowPart{Reason: map[bool]string{true: "no recorded ready intervals", false: "no recorded repair intervals"}[ready]}
	}
	return RetroFlowPart{Seconds: floatPointer(seconds), OfSeconds: floatPointer(ofSeconds), Covered: covered}
}
func retroFlowCanOverlap(row retroFlowRow, target retroFlowInterval) bool {
	return target.end.After(target.start) && (row.lifeStart.IsZero() || row.lifeStart.Before(target.end)) && (row.lifeEnd.IsZero() || row.lifeEnd.After(target.start))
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
		} else if interval.end.After(merged[len(merged)-1].end) {
			merged[len(merged)-1].end = interval.end
		}
	}
	return merged
}
func retroFlowInsideIntervals(interval retroFlowInterval, others []retroFlowInterval) float64 {
	var result float64
	for _, other := range others {
		start, end := interval.start, interval.end
		if other.start.After(start) {
			start = other.start
		}
		if other.end.Before(end) {
			end = other.end
		}
		if end.After(start) {
			result += end.Sub(start).Seconds()
		}
	}
	return result
}
func floatPointer(value float64) *float64 { return &value }
