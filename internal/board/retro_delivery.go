package board

import (
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

// RetroDeliveryReport is the read-only delivery cohort and its join coverage.
type RetroDeliveryReport struct {
	Schema         int                 `json:"schema"`
	Since          time.Time           `json:"since"`
	Until          time.Time           `json:"until"`
	HistoryCovered bool                `json:"history_covered"`
	HistoryReason  string              `json:"history_reason,omitempty"`
	Rows           []RetroDeliveryRow  `json:"rows"`
	Seats          []RetroDeliverySeat `json:"seats"`
}

// RetroDeliveryRow carries public delivery evidence only. RepositoryRoots and
// the native task namespace remain private join inputs, not output fields.
type RetroDeliveryRow struct {
	Task            string               `json:"task"`
	DeliveryEventID string               `json:"delivery_event_id"`
	Session         string               `json:"session,omitempty"`
	Seat            string               `json:"seat"`
	RepoLabel       *string              `json:"repo_label"`
	Repository      *string              `json:"repository"`
	SHA             *string              `json:"sha"`
	Size            *string              `json:"size"`
	DeliveredAt     time.Time            `json:"delivered_at"`
	CI              *RetroDeliveryCI     `json:"ci"`
	Review          *RetroDeliveryReview `json:"review"`
	Reasons         []string             `json:"reasons"`
}

// RetroDeliveryCI is an exact repository-and-SHA CI match. Retries is null
// when native run IDs or the complete check set are unavailable.
type RetroDeliveryCI struct {
	Verdict string `json:"verdict"`
	Retries *int   `json:"retries"`
}

// RetroDeliveryReview is the latest accepted review cycle for one delivery.
type RetroDeliveryReview struct {
	Verdict    string    `json:"verdict"`
	Round      int       `json:"round"`
	Reviewer   string    `json:"reviewer"`
	ReviewedAt time.Time `json:"reviewed_at"`
	EventIDs   []string  `json:"event_ids"`
}

// RetroDeliverySeat separates CI coverage from review coverage for one seat.
type RetroDeliverySeat struct {
	Session       string                `json:"session,omitempty"`
	Seat          string                `json:"seat"`
	HistoryReason string                `json:"history_reason,omitempty"`
	CI            RetroDeliveryCoverage `json:"ci"`
	Reviews       RetroDeliveryCoverage `json:"reviews"`
}

// RetroDeliveryCoverage counts exact matches against all cohort deliveries.
type RetroDeliveryCoverage struct {
	Matched int            `json:"matched"`
	Total   int            `json:"total"`
	Reasons map[string]int `json:"reasons"`
}

type retroDeliveryTaskKey = modelTaskKey

type retroDeliveryClaimKey struct {
	task retroDeliveryTaskKey
	at   time.Time
	seat usage.RosterKey
	sha  string
}

type retroDeliveryRepo struct {
	label, repository, reason string
	declared                  bool
}

type retroDeliveryRepoKey struct {
	seat usage.RosterKey
	at   time.Time
}

type retroDeliveryRepoIndex struct {
	snapshot Snapshot
	records  []team.Record
}

func newRetroDeliveryRepoIndex(snapshot Snapshot) retroDeliveryRepoIndex {
	index := retroDeliveryRepoIndex{snapshot: snapshot}
	if snapshot.BaseRoot == "" {
		return index
	}
	listing, err := team.ReadAll(snapshot.BaseRoot)
	if err == nil {
		index.records = listing.Teams
	}
	return index
}

func (i retroDeliveryRepoIndex) lookup(seat usage.RosterKey, at time.Time) retroDeliveryRepo {
	if at.IsZero() || seat.Handle == "" {
		return retroDeliveryRepo{reason: "repo_unavailable"}
	}
	for _, record := range i.records {
		if record.Session != seat.Session {
			continue
		}
		created, err := time.Parse(time.RFC3339, record.CreatedUTC)
		active := err == nil && !at.Before(created)
		if active && record.ClosedUTC != "" {
			closed, err := time.Parse(time.RFC3339, record.ClosedUTC)
			active = err == nil && at.Before(closed)
		}
		if !active {
			continue
		}
		matched := record.Lead.Handle == seat.Handle
		if !matched {
			for _, coder := range record.Coders {
				if coder.Handle == seat.Handle {
					matched = true
					break
				}
			}
		}
		if matched {
			return i.snapshot.retroDeliveryRepoRoot(record.Repo)
		}
	}
	return retroDeliveryRepo{reason: "repo_unavailable"}
}

type retroDeliveryReviewState struct {
	joinable          bool
	ambiguous         bool
	ambiguousDelivery bool
	deliveredAt       time.Time
	latestRound       int
	rounds            map[int]*retroDeliveryReviewRound
}

type retroDeliveryReviewRound struct {
	verdict  string
	reviewer string
	at       time.Time
	ids      []string
}

// deliveryHistory selects deliveries in [since, until) but retains their
// later evidence through the caller's clock, including for compare windows.
func (s Snapshot) deliveryHistory(since, until, through time.Time) RetroDeliveryReport {
	report := RetroDeliveryReport{
		Schema: 1, Since: since.UTC(), Until: until.UTC(),
		Rows: []RetroDeliveryRow{}, Seats: []RetroDeliverySeat{},
	}
	if since.IsZero() || until.IsZero() || through.IsZero() || !since.Before(until) || until.After(through) {
		report.HistoryReason = "history_unavailable"
		return report
	}
	history, err := s.modelHistoryEvents(since, through)
	if err != nil {
		report.HistoryReason = "history_unavailable"
		return report
	}
	report.HistoryCovered = history.Report.Window.Covered
	report.HistoryReason = history.Report.Window.UnknownCode
	if !report.HistoryCovered && report.HistoryReason == "" {
		report.HistoryReason = "history_incomplete"
	}
	ci := newRetroDeliveryCIIndex(s.Input.Results)
	repoIndex := newRetroDeliveryRepoIndex(s)
	repos := map[retroDeliveryRepoKey]retroDeliveryRepo{}
	current := map[retroDeliveryTaskKey]int{}
	deliveryClaims := map[retroDeliveryClaimKey]bool{}
	lastDeliveries := map[retroDeliveryTaskKey]modelEvent{}
	ambiguousDeliveries := map[retroDeliveryTaskKey]bool{}
	reviews := map[int]*retroDeliveryReviewState{}
	seats := map[usage.RosterKey]*RetroDeliverySeat{}
	events := append(append([]modelEvent(nil), history.events...), history.deliveryAttempts...)
	sort.Slice(events, func(i, j int) bool {
		a, b := events[i], events[j]
		if !a.at.Equal(b.at) {
			return a.at.Before(b.at)
		}
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		if a.messageID != b.messageID {
			return a.messageID < b.messageID
		}
		if a.task != b.task {
			return a.task < b.task
		}
		return a.namespace < b.namespace
	})
	for _, event := range events {
		// Model history retains later reviews for settled quality. This report
		// cannot use evidence that was not available at the caller's clock.
		if !event.at.Before(through) {
			continue
		}
		key := event.taskKey()
		switch event.kind {
		case modelEventDelivered:
			claim := retroDeliveryClaimKey{task: key, at: event.at, seat: event.seat, sha: event.sha}
			if deliveryClaims[claim] {
				continue
			}
			deliveryClaims[claim] = true
			if previous, ok := lastDeliveries[key]; ok {
				if !previous.at.Equal(event.at) {
					ambiguousDeliveries[key] = false
				} else if previous.sha != event.sha || previous.seat != event.seat {
					ambiguousDeliveries[key] = true
					if index := current[key]; index >= 0 {
						reviews[index].ambiguousDelivery = true
					}
				}
			}
			lastDeliveries[key] = event
			current[key] = -1
			if event.at.Before(since) || !event.at.Before(until) {
				continue
			}
			row := RetroDeliveryRow{
				Task: event.task, DeliveryEventID: event.messageID, Session: event.seat.Session, Seat: event.seat.Handle,
				Size: event.size, DeliveredAt: event.at, Reasons: []string{},
			}
			joinable := event.taskLink && event.namespace != ""
			if joinable {
				current[key] = len(report.Rows)
			} else {
				if !event.taskLink {
					row.Reasons = append(row.Reasons, "task_link_unavailable")
				}
				if event.namespace == "" {
					row.Reasons = append(row.Reasons, "task_namespace_unavailable")
				}
			}
			repoKey := retroDeliveryRepoKey{seat: event.seat, at: event.at}
			repo, ok := repos[repoKey]
			if !ok {
				repo = repoIndex.lookup(event.seat, event.at)
				repos[repoKey] = repo
			}
			if repo.declared {
				row.RepoLabel = modelStringPointer(repo.label)
			}
			if repo.repository != "" {
				row.Repository = modelStringPointer(repo.repository)
			}
			if event.sha == "" {
				row.Reasons = append(row.Reasons, "sha_unavailable")
			} else {
				row.SHA = modelStringPointer(event.sha)
			}
			if repo.reason != "" {
				row.Reasons = append(row.Reasons, repo.reason)
			} else if row.SHA != nil {
				result := ci.lookup(repo.repository, event.sha)
				row.CI = result.ci
				row.Reasons = append(row.Reasons, result.reasons...)
			}
			reviews[len(report.Rows)] = &retroDeliveryReviewState{
				joinable: joinable, ambiguousDelivery: ambiguousDeliveries[key], deliveredAt: event.at,
				rounds: map[int]*retroDeliveryReviewRound{},
			}
			report.Rows = append(report.Rows, row)
		case modelEventReviewed:
			if !event.taskLink || event.namespace == "" {
				continue
			}
			scopes := event.scopes
			if len(scopes) == 0 {
				root := event.root
				if root == "" {
					root = event.namespace
				}
				scopes = []modelEventScope{{root: root}}
			}
			for _, scope := range scopes {
				scopeKey := retroDeliveryTaskKey{namespace: event.namespace, root: scope.root, session: scope.session, task: event.task}
				index, ok := current[scopeKey]
				if !ok {
					continue
				}
				if index >= 0 {
					reviews[index].add(event)
				}
				break
			}
		}
	}
	for i := range report.Rows {
		row := &report.Rows[i]
		review := reviews[i]
		switch {
		case review.ambiguousDelivery:
			row.Reasons = append(row.Reasons, "ambiguous_delivery")
		case review.ambiguous:
			row.Reasons = append(row.Reasons, "ambiguous_review")
		case review.latestRound > 0:
			row.Review = review.public()
		case review.joinable:
			row.Reasons = append(row.Reasons, "not_reviewed")
		}
		sort.Strings(row.Reasons)
		key := usage.RosterKey{Session: row.Session, Handle: row.Seat}
		seat := seats[key]
		if seat == nil {
			seat = &RetroDeliverySeat{Session: key.Session, Seat: key.Handle}
			seats[key] = seat
		}
		seat.add(*row)
	}
	keys := make([]usage.RosterKey, 0, len(seats))
	for key := range seats {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Session != keys[j].Session {
			return keys[i].Session < keys[j].Session
		}
		return keys[i].Handle < keys[j].Handle
	})
	for _, key := range keys {
		seat := seats[key]
		if !report.HistoryCovered {
			seat.HistoryReason = report.HistoryReason
		}
		report.Seats = append(report.Seats, *seat)
	}
	return report
}

func (s Snapshot) retroDeliveryRepoRoot(root string) retroDeliveryRepo {
	if root == "" || filepath.Clean(root) == "." {
		return retroDeliveryRepo{reason: "repo_unavailable"}
	}
	label := modelRepoName(&root)
	repository, reason := s.retroRepositoryName(root)
	return retroDeliveryRepo{label: label, repository: repository, reason: reason, declared: true}
}

func (s Snapshot) retroRepositoryName(root string) (string, string) {
	root = filepath.Clean(root)
	matches := map[string]bool{}
	for _, result := range s.Input.Results {
		for path, repository := range result.Result.RepositoryRoots {
			canonical, ok := canonicalRetroRepository(repository)
			if filepath.Clean(path) != root || !ok {
				continue
			}
			matches[canonical] = true
		}
	}
	if len(matches) == 1 {
		for repository := range matches {
			return repository, ""
		}
	}
	if len(matches) > 1 {
		return "", "repo_ambiguous"
	}
	return "", "repo_not_tracked"
}

func canonicalRetroRepository(repository string) (string, bool) {
	normalized := NormalizeRepos([]string{repository})
	if len(normalized) != 1 || !strings.EqualFold(normalized[0], repository) {
		return "", false
	}
	return normalized[0], true
}

func (s *RetroDeliverySeat) add(row RetroDeliveryRow) {
	s.CI.Total++
	s.Reviews.Total++
	if row.CI != nil {
		s.CI.Matched++
	}
	if row.Review != nil {
		s.Reviews.Matched++
	}
	if s.CI.Reasons == nil {
		s.CI.Reasons = map[string]int{}
	}
	if s.Reviews.Reasons == nil {
		s.Reviews.Reasons = map[string]int{}
	}
	for _, reason := range row.Reasons {
		switch reason {
		case "repo_unavailable", "repo_ambiguous", "repo_not_tracked", "sha_unavailable", "sha_not_observed",
			"no_checks", "checks_truncated", "check_run_id_unavailable", "ci_unavailable", "ci_stale", "ambiguous_checks":
			s.CI.Reasons[reason]++
		case "task_link_unavailable", "task_namespace_unavailable", "ambiguous_delivery", "ambiguous_review", "not_reviewed":
			s.Reviews.Reasons[reason]++
		}
	}
}

func (r *retroDeliveryReviewState) add(event modelEvent) {
	if !event.at.After(r.deliveredAt) {
		return
	}
	cycle := r.rounds[event.round]
	if cycle == nil {
		cycle = &retroDeliveryReviewRound{ids: []string{}}
		r.rounds[event.round] = cycle
	}
	if cycle.verdict != "" && cycle.verdict != event.verdict {
		r.ambiguous = true
	}
	cycle.verdict = event.verdict
	if !event.at.Before(cycle.at) {
		cycle.at, cycle.reviewer = event.at, event.seat.Handle
	}
	cycle.ids = append(cycle.ids, event.messageID)
	if event.round > r.latestRound {
		r.latestRound = event.round
	}
}

func (r *retroDeliveryReviewState) public() *RetroDeliveryReview {
	cycle := r.rounds[r.latestRound]
	ids := append([]string(nil), cycle.ids...)
	sort.Strings(ids)
	return &RetroDeliveryReview{
		Verdict: cycle.verdict, Round: r.latestRound, Reviewer: cycle.reviewer,
		ReviewedAt: cycle.at, EventIDs: ids,
	}
}
