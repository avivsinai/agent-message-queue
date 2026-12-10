package board

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// RetroEscapeSummary counts unique fix tasks. Unknown origins stay outside
// lead totals; their source events and reason codes remain visible.
type RetroEscapeSummary struct {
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

// RetroEscapeEvent is one unique fix task and all of its source event IDs.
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
	created      string
	at           time.Time
	hasTimestamp bool
}

type escapeFixRecord struct {
	task       escapeTaskKey
	display    string
	origins    map[string]bool
	ids        map[string]bool
	first      time.Time
	hasTime    bool
	resolution *RetroEscapeEvent
}

// RetroEscapes resolves fix-of labels only inside their native message
// namespace. One accepted pass determines both the lead and the cohort.
func (s Snapshot) RetroEscapes(since, until time.Time) RetroEscapeSummary {
	reviews, conflicts := s.escapeReviewRecords()
	fixes := s.escapeFixRecords()
	leads := map[escapeLeadKey][]RetroEscapeEvent{}
	unresolved := []RetroEscapeEvent{}
	for _, fix := range fixes {
		if fix.resolution != nil {
			event := *fix.resolution
			event.Task = fix.display
			if escapeInWindow(fix.first, fix.hasTime, since, until) {
				unresolved = append(unresolved, event)
			}
			continue
		}
		originTask := escapeTaskKey{namespace: fix.task.namespace, task: singleEscapeOrigin(fix.origins)}
		candidates := reviews[originTask]
		event := RetroEscapeEvent{Task: fix.display, FixEventIDs: sortedEscapeIDs(fix.ids), ReviewEventIDs: escapeReviewIDs(candidates)}
		if conflicts[originTask] {
			event.Reason = "conflicting_origin"
			if !fix.hasTime {
				event.Reason = "fix_time_unknown"
			}
			if escapeInWindow(fix.first, fix.hasTime, since, until) {
				unresolved = append(unresolved, event)
			}
			continue
		}
		accepted := []escapeReviewRecord{}
		for _, review := range candidates {
			if review.verdict == "pass" {
				accepted = append(accepted, review)
			}
		}
		if len(accepted) == 1 {
			review := accepted[0]
			if review.hasTimestamp && !escapeInWindow(review.at, true, since, until) {
				continue
			}
			if review.hasTimestamp && review.leadKey.handle != "" {
				leads[review.leadKey] = append(leads[review.leadKey], event)
				continue
			}
		}
		reason := "review_missing"
		switch {
		case len(candidates) > 0 && len(accepted) == 0:
			reason = "non_pass"
		case len(accepted) > 1:
			reason = "ambiguous_origin"
		case len(accepted) == 1 && !accepted[0].hasTimestamp:
			reason = "review_time_unknown"
		case len(accepted) == 1 && accepted[0].leadKey.handle == "":
			reason = "lead_unknown"
		}
		event.Reason = reason
		if !fix.hasTime {
			event.Reason = "fix_time_unknown"
		}
		if escapeInWindow(fix.first, fix.hasTime, since, until) {
			unresolved = append(unresolved, event)
		}
	}

	summary := RetroEscapeSummary{Leads: []RetroLeadEscapes{}, Unresolved: unresolved}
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
	slices.SortFunc(unresolved, func(a, b RetroEscapeEvent) int {
		return cmp.Or(cmp.Compare(a.Task, b.Task), cmp.Compare(a.Reason, b.Reason))
	})
	summary.Unresolved = unresolved
	summary.Unknown = len(unresolved)
	summary.Total = summary.Matched + summary.Unknown
	return summary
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
	at, err := time.Parse(time.RFC3339Nano, message.Created)
	return escapeReviewRecord{
		id: message.ID, task: escapeTaskKey{namespace: message.Namespace, task: task},
		leadKey: escapeLeadKey{session: message.Session, handle: message.From}, verdict: verdict,
		created: message.Created, at: at, hasTimestamp: err == nil,
	}, true
}

func (s Snapshot) escapeFixRecords() map[escapeTaskKey]escapeFixRecord {
	fixes := map[escapeTaskKey]escapeFixRecord{}
	for _, message := range s.Messages {
		origins := escapeOriginLabels(message.Labels)
		if len(origins) == 0 {
			continue
		}
		task, _ := message.Context["task"].(string)
		display := task
		if message.ContextError != "" || message.Context["event"] != "delivered" || task == "" || !slices.Contains(message.Labels, "task:"+task) {
			for _, label := range message.Labels {
				if nativeTask, found := strings.CutPrefix(label, "task:"); found {
					display = nativeTask
					break
				}
			}
			task = "\x00" + message.ID
		}
		key := escapeTaskKey{namespace: message.Namespace, task: task}
		fix := fixes[key]
		if fix.ids == nil {
			fix.task, fix.display, fix.origins, fix.ids = key, display, map[string]bool{}, map[string]bool{}
		}
		for origin := range origins {
			fix.origins[origin] = true
		}
		fix.ids[message.ID] = true
		if at, err := time.Parse(time.RFC3339Nano, message.Created); err == nil && (!fix.hasTime || at.Before(fix.first)) {
			fix.first, fix.hasTime = at, true
		}
		fix.resolution = nil
		if len(fix.origins) > 1 {
			fix.resolution = &RetroEscapeEvent{Task: display, Reason: "conflicting_fix_of"}
		}
		fixes[key] = fix
	}
	for key, fix := range fixes {
		if fix.resolution == nil {
			continue
		}
		fix.resolution.FixEventIDs = sortedEscapeIDs(fix.ids)
		fix.resolution.ReviewEventIDs = []string{}
		if !fix.hasTime {
			fix.resolution.Reason = "fix_time_unknown"
		}
		fixes[key] = fix
	}
	return fixes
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

// WriteRetroEscapes writes one matched line per lead and a bounded summary of
// unresolved origins. It never prints message bodies.
func WriteRetroEscapes(w io.Writer, summary RetroEscapeSummary) error {
	for _, lead := range summary.Leads {
		name := retroSeatLabel(lead.Session, lead.Handle, false)
		if _, err := fmt.Fprintf(w, "%s: %d escape%s (%d of %d fix-of task%s matched)\n", name, lead.Escapes, plural(lead.Escapes), lead.Matched, lead.Total, plural(lead.Total)); err != nil {
			return err
		}
	}
	if summary.Unknown > 0 {
		reasons := map[string]bool{}
		for _, event := range summary.Unresolved {
			reasons[event.Reason] = true
		}
		ordered := sortedEscapeIDs(reasons)
		if _, err := fmt.Fprintf(w, "unknown origins: %d fix-of task%s · %s\n", summary.Unknown, plural(summary.Unknown), strings.Join(ordered, ", ")); err != nil {
			return err
		}
	}
	return nil
}
