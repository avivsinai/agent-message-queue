package board

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"
)

// RetroEscapeSummary counts unique fix tasks in the accepted-review cohort.
type RetroEscapeSummary struct {
	Since      time.Time          `json:"since"`
	Until      time.Time          `json:"until"`
	Matched    int                `json:"matched"`
	Total      int                `json:"total"`
	Unknown    int                `json:"unknown"`
	Leads      []RetroLeadEscapes `json:"leads"`
	Unresolved []RetroEscapeEvent `json:"unresolved"`
}

// RetroLeadEscapes is one accepted reviewer's exact escaped-fix lineage.
type RetroLeadEscapes struct {
	Session string             `json:"session,omitempty"`
	Handle  string             `json:"handle"`
	Escapes int                `json:"escapes"`
	Matched int                `json:"matched"`
	Total   int                `json:"total"`
	Unknown int                `json:"unknown"`
	Events  []RetroEscapeEvent `json:"events"`
}

// RetroEscapeEvent is one unique fix task and its exact source event IDs.
type RetroEscapeEvent struct {
	Task           string   `json:"task"`
	FixEventIDs    []string `json:"fix_event_ids"`
	ReviewEventIDs []string `json:"review_event_ids"`
	Reason         string   `json:"reason,omitempty"`
}

type escapeTaskKey struct{ namespace, task string }
type escapeLeadKey struct{ session, handle string }

type escapeReviewRecord struct {
	id           string
	task         escapeTaskKey
	leadKey      escapeLeadKey
	verdict      string
	round        float64
	created      string
	at           time.Time
	hasTimestamp bool
}

type escapeFixRecord struct {
	task          escapeTaskKey
	display       string
	origins       map[string]bool
	ids           map[string]bool
	first         time.Time
	hasTime       bool
	fallbackFirst time.Time
	hasFallback   bool
	delivered     bool
	reason        string
}

// RetroEscapes resolves fix-of labels only inside their native message
// namespace. The final review determines the lead and cohort.
func (s Snapshot) RetroEscapes(since, until time.Time) RetroEscapeSummary {
	summary := RetroEscapeSummary{Since: since, Until: until, Leads: []RetroLeadEscapes{}, Unresolved: []RetroEscapeEvent{}}
	reviews, conflicts := s.escapeReviewRecords()
	leads := map[escapeLeadKey][]RetroEscapeEvent{}
	for _, fix := range s.escapeFixRecords() {
		if fix.reason != "" {
			event := RetroEscapeEvent{Task: fix.display, FixEventIDs: sortedEscapeIDs(fix.ids), ReviewEventIDs: []string{}, Reason: fix.reason}
			summary.appendUnresolved(event, fix, since, until)
			continue
		}
		originTask := escapeTaskKey{namespace: fix.task.namespace, task: singleEscapeOrigin(fix.origins)}
		candidates := reviews[originTask]
		event := RetroEscapeEvent{Task: fix.display, FixEventIDs: sortedEscapeIDs(fix.ids), ReviewEventIDs: escapeReviewIDs(candidates)}
		if conflicts[originTask] {
			event.Reason = "conflicting_origin"
			summary.appendUnresolved(event, fix, since, until)
			continue
		}
		finalCandidates, final := finalEscapeReview(candidates)
		event.ReviewEventIDs = escapeReviewIDs(finalCandidates)
		if final == nil {
			event.Reason = "review_missing"
			if len(candidates) > 0 {
				event.Reason = "ambiguous_origin"
			}
			summary.appendUnresolved(event, fix, since, until)
			continue
		}
		if final.verdict != "pass" {
			event.Reason = "non_pass"
			summary.appendUnresolved(event, fix, since, until)
			continue
		}
		if !final.hasTimestamp {
			event.Reason = "review_time_unknown"
			summary.appendUnresolved(event, fix, since, until)
			continue
		}
		if !escapeInWindow(final.at, true, since, until) {
			continue
		}
		event.ReviewEventIDs = []string{final.id}
		switch {
		case !fix.hasTime:
			event.Reason = "fix_time_unknown"
		case !fix.first.After(final.at):
			event.Reason = "fix_before_review"
		case final.leadKey.handle == "":
			event.Reason = "lead_unknown"
		default:
			leads[final.leadKey] = append(leads[final.leadKey], event)
			continue
		}
		// This accepted review owns the rejected lineage too, so a fix before
		// the window cannot hide the chronology failure.
		summary.Unresolved = append(summary.Unresolved, event)
	}

	keys := make([]escapeLeadKey, 0, len(leads))
	for key := range leads {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b escapeLeadKey) int {
		return cmp.Or(cmp.Compare(a.session, b.session), cmp.Compare(a.handle, b.handle))
	})
	for _, key := range keys {
		events := leads[key]
		slices.SortFunc(events, func(a, b RetroEscapeEvent) int { return cmp.Compare(a.Task, b.Task) })
		count := len(events)
		summary.Leads = append(summary.Leads, RetroLeadEscapes{
			Session: key.session, Handle: key.handle, Escapes: count,
			Matched: count, Total: count, Unknown: 0, Events: events,
		})
		summary.Matched += count
	}
	slices.SortFunc(summary.Unresolved, func(a, b RetroEscapeEvent) int {
		return cmp.Or(cmp.Compare(a.Task, b.Task), cmp.Compare(a.Reason, b.Reason))
	})
	summary.Unknown = len(summary.Unresolved)
	summary.Total = summary.Matched + summary.Unknown
	return summary
}

func (summary *RetroEscapeSummary) appendUnresolved(event RetroEscapeEvent, fix escapeFixRecord, since, until time.Time) {
	if !fix.hasTime && event.Reason != "fix_not_delivered" {
		event.Reason = "fix_time_unknown"
	}
	at, known := fix.first, fix.hasTime
	if !known {
		at, known = fix.fallbackFirst, fix.hasFallback
	}
	if escapeInWindow(at, known, since, until) {
		summary.Unresolved = append(summary.Unresolved, event)
	}
}

func (s Snapshot) escapeReviewRecords() (map[escapeTaskKey][]escapeReviewRecord, map[escapeTaskKey]bool) {
	byID := map[string]escapeReviewRecord{}
	reviews := map[escapeTaskKey][]escapeReviewRecord{}
	conflicts := map[escapeTaskKey]bool{}
	for _, message := range s.Messages {
		review, ok := escapeReviewFromMessage(message)
		if !ok {
			continue
		}
		id := message.Namespace + "\x00" + message.ID
		if previous, found := byID[id]; found {
			if previous != review {
				conflicts[review.task] = true
			}
			continue
		}
		byID[id] = review
		reviews[review.task] = append(reviews[review.task], review)
	}
	for task := range reviews {
		slices.SortFunc(reviews[task], func(a, b escapeReviewRecord) int { return cmp.Compare(a.id, b.id) })
	}
	return reviews, conflicts
}

func escapeReviewFromMessage(message Message) (escapeReviewRecord, bool) {
	if message.ContextError != "" || message.Context["event"] != "reviewed" || message.ID == "" {
		return escapeReviewRecord{}, false
	}
	task, _ := message.Context["task"].(string)
	if task == "" || !slices.Contains(message.Labels, "task:"+task) {
		return escapeReviewRecord{}, false
	}
	verdict, _ := message.Context["verdict"].(string)
	if verdict != "pass" && verdict != "fix" && verdict != "takeover" {
		return escapeReviewRecord{}, false
	}
	round, ok := message.Context["round"].(float64)
	if !ok || round < 1 || math.Trunc(round) != round {
		return escapeReviewRecord{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, message.Created)
	return escapeReviewRecord{
		id: message.ID, task: escapeTaskKey{namespace: message.Namespace, task: task},
		leadKey: escapeLeadKey{session: message.Session, handle: message.From}, verdict: verdict, round: round,
		created: message.Created, at: at, hasTimestamp: err == nil,
	}, true
}

// finalEscapeReview takes the highest round, then the newest timestamp. A
// same-lead, same-verdict resend is one verdict; a different tied record is
// ambiguous. The selected slice supplies only final event IDs.
func finalEscapeReview(records []escapeReviewRecord) ([]escapeReviewRecord, *escapeReviewRecord) {
	highest := 0.0
	for _, record := range records {
		highest = max(highest, record.round)
	}
	finalists := []escapeReviewRecord{}
	for _, record := range records {
		if record.round == highest {
			finalists = append(finalists, record)
		}
	}
	for i, record := range finalists {
		if i > 0 && (record.leadKey != finalists[0].leadKey || record.verdict != finalists[0].verdict) {
			return finalists, nil
		}
	}
	var latest time.Time
	haveLatest := false
	for _, record := range finalists {
		if record.hasTimestamp && (!haveLatest || record.at.After(latest)) {
			latest, haveLatest = record.at, true
		}
	}
	latestRecords := []escapeReviewRecord{}
	for _, record := range finalists {
		if haveLatest && record.hasTimestamp && record.at.Equal(latest) || !haveLatest {
			latestRecords = append(latestRecords, record)
		}
	}
	if len(latestRecords) == 0 {
		return finalists, nil
	}
	return latestRecords, &latestRecords[0]
}

func (s Snapshot) escapeFixRecords() map[escapeTaskKey]escapeFixRecord {
	fixes := map[escapeTaskKey]escapeFixRecord{}
	for _, message := range s.Messages {
		if len(escapeOriginLabels(message.Labels)) == 0 {
			continue
		}
		display, ok := escapeTaskLabel(message.Labels)
		if !ok {
			continue
		}
		key := escapeTaskKey{namespace: message.Namespace, task: display}
		fix := fixes[key]
		if fix.ids == nil {
			fix.task, fix.display, fix.origins, fix.ids = key, display, map[string]bool{}, map[string]bool{}
		}
		fix.ids[message.ID] = true
		at, timeErr := time.Parse(time.RFC3339Nano, message.Created)
		if timeErr == nil && (!fix.hasFallback || at.Before(fix.fallbackFirst)) {
			fix.fallbackFirst, fix.hasFallback = at, true
		}
		task, _ := message.Context["task"].(string)
		if message.ContextError == "" && message.Context["event"] == "delivered" && task == display {
			fix.delivered = true
			for origin := range escapeOriginLabels(message.Labels) {
				fix.origins[origin] = true
			}
			if timeErr == nil && (!fix.hasTime || at.Before(fix.first)) {
				fix.first, fix.hasTime = at, true
			}
		}
		fixes[key] = fix
	}
	for key, fix := range fixes {
		switch {
		case !fix.delivered || len(fix.origins) == 0:
			fix.reason = "fix_not_delivered"
		case len(fix.origins) > 1:
			fix.reason = "conflicting_fix_of"
		}
		fixes[key] = fix
	}
	return fixes
}

func escapeTaskLabel(labels []string) (string, bool) {
	task := ""
	for _, label := range labels {
		candidate, found := strings.CutPrefix(label, "task:")
		if !found || candidate == "" {
			continue
		}
		if task != "" && task != candidate {
			return "", false
		}
		task = candidate
	}
	return task, task != ""
}

func escapeOriginLabels(labels []string) map[string]bool {
	origins := map[string]bool{}
	for _, label := range labels {
		if origin, found := strings.CutPrefix(label, "fix-of:"); found {
			origins[origin] = true
		}
	}
	return origins
}

func singleEscapeOrigin(origins map[string]bool) string {
	for origin := range origins {
		return origin
	}
	return ""
}

func escapeReviewIDs(reviews []escapeReviewRecord) []string {
	ids := make([]string, 0, len(reviews))
	for _, review := range reviews {
		ids = append(ids, review.id)
	}
	slices.Sort(ids)
	return ids
}

func sortedEscapeIDs(set map[string]bool) []string {
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func escapeInWindow(at time.Time, known bool, since, until time.Time) bool {
	return !known || !at.Before(since) && at.Before(until)
}

// WriteRetroEscapes prints fleet coverage once, then one line per lead and
// the unresolved reasons. It emits nothing when there are no fix tasks.
func WriteRetroEscapes(w io.Writer, summary RetroEscapeSummary) error {
	if summary.Total == 0 {
		return nil
	}
	if _, err := fmt.Fprintf(w, "escapes by accepted review [%s, %s): %d of %d fix-of tasks matched, %d unknown\n",
		summary.Since.Format(time.RFC3339), summary.Until.Format(time.RFC3339), summary.Matched, summary.Total, summary.Unknown); err != nil {
		return err
	}
	for _, lead := range summary.Leads {
		name := retroSeatLabel(lead.Session, lead.Handle, false)
		if _, err := fmt.Fprintf(w, "%s: %d escape%s\n", name, lead.Escapes, plural(lead.Escapes)); err != nil {
			return err
		}
	}
	if summary.Unknown > 0 {
		reasons := map[string]bool{}
		for _, event := range summary.Unresolved {
			reasons[event.Reason] = true
		}
		if _, err := fmt.Fprintf(w, "unknown origin reasons: %s\n", strings.Join(sortedEscapeIDs(reasons), ", ")); err != nil {
			return err
		}
	}
	return nil
}
