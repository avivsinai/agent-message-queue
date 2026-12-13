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
	// ChangeRequests totals the typed changes-requested verdicts of rows with
	// known review data.
	ChangeRequests RetroDeliveryChangeRequests `json:"change_requests"`
}

// RetroDeliveryChangeRequests counts typed changes-requested review verdicts
// over the rows whose review data is known. Count is null when no row is
// covered, never 0.
type RetroDeliveryChangeRequests struct {
	Count   *int `json:"count"`
	Covered int  `json:"covered"`
	Total   int  `json:"total"`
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
	// ChangesRequested counts the delivery's review rounds with a typed
	// changes-requested verdict. It is null when review data is unknown.
	ChangesRequested *int     `json:"changes_requested"`
	Reasons          []string `json:"reasons"`
}

// RetroDeliveryCI is an exact repository-and-SHA CI match. Retries is null
// when native run IDs or the complete check set are unavailable.
type RetroDeliveryCI struct {
	Verdict string `json:"verdict"`
	Retries *int   `json:"retries"`
}

// RetroDeliveryReview is the latest accepted review cycle for one delivery.
// ReviewedAt is when the review was recorded at land; ApprovedAt, when known,
// is the actual final-GO approval time, which precedes the merge and record.
type RetroDeliveryReview struct {
	Verdict    string     `json:"verdict"`
	Round      int        `json:"round"`
	Reviewer   string     `json:"reviewer"`
	ReviewedAt time.Time  `json:"reviewed_at"`
	ApprovedAt *time.Time `json:"approved_at"`
	EventIDs   []string   `json:"event_ids"`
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

// retroDeliverySHAKey binds a land-recorded review to its delivery by the
// merge SHA both carry, so the join does not depend on timestamp order.
type retroDeliverySHAKey struct {
	task retroDeliveryTaskKey
	sha  string
}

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
	listing  team.ListResult
	err      error
}

func newRetroDeliveryRepoIndex(snapshot Snapshot) retroDeliveryRepoIndex {
	index := retroDeliveryRepoIndex{snapshot: snapshot}
	if snapshot.BaseRoot == "" {
		return index
	}
	index.listing, index.err = team.ReadAll(snapshot.BaseRoot)
	return index
}

func (i retroDeliveryRepoIndex) lookup(seat usage.RosterKey, at time.Time) retroDeliveryRepo {
	if i.err != nil {
		return retroDeliveryRepo{reason: "team_record_unavailable"}
	}
	if at.IsZero() || seat.Handle == "" {
		return retroDeliveryRepo{reason: "repo_not_declared"}
	}
	record, _, found, missingHistory := modelSeatDeclarationAt(i.listing, seat, at)
	if found {
		return i.snapshot.retroDeliveryRepoRoot(record.Repo)
	}
	if missingHistory {
		return retroDeliveryRepo{reason: "repo_history_missing"}
	}
	for _, skipped := range i.listing.Skipped {
		if strings.EqualFold(skipped.Name, seat.Session+".json") {
			return retroDeliveryRepo{reason: "team_record_unreadable"}
		}
	}
	return retroDeliveryRepo{reason: "repo_not_declared"}
}

type retroDeliveryReviewState struct {
	joinable           bool
	ambiguous          bool
	ambiguousDelivery  bool
	deliveredAt        time.Time
	deliveryHead       string
	namespace          string
	task               string
	approvals          *retroApprovalIndex
	latestRound        int
	previousReviewedAt time.Time
	rounds             map[int]*retroDeliveryReviewRound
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
	deliveryBySHA := map[retroDeliverySHAKey]int{}
	deliveryClaims := map[retroDeliveryClaimKey]bool{}
	lastDeliveries := map[retroDeliveryTaskKey]modelEvent{}
	ambiguousDeliveries := map[retroDeliveryTaskKey]bool{}
	reviews := map[int]*retroDeliveryReviewState{}
	var priorReviews []*retroDeliveryReviewState
	priorCurrent := map[retroDeliveryTaskKey]*retroDeliveryReviewState{}
	priorBySHA := map[retroDeliverySHAKey]*retroDeliveryReviewState{}
	lastReviews := map[string]time.Time{}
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
	// Pre-pass: assign the row index each in-window, joinable delivery will
	// occupy, keyed by task+merge SHA. Rows are appended only for in-window
	// deliveries in timestamp order, so the indices are stable. This lets a
	// land-recorded review bind to its delivery even when the review's
	// timestamp precedes the delivery's (a retried partial send).
	{
		rowIndex := 0
		seen := map[retroDeliveryClaimKey]bool{}
		for _, event := range events {
			if event.kind != modelEventDelivered || !event.at.Before(through) {
				continue
			}
			claim := retroDeliveryClaimKey{task: event.taskKey(), at: event.at, seat: event.seat, sha: event.sha}
			if seen[claim] {
				continue
			}
			seen[claim] = true
			inWindow := !event.at.Before(since) && event.at.Before(until)
			if inWindow && event.taskLink && event.namespace != "" && event.sha != "" {
				deliveryBySHA[retroDeliverySHAKey{task: event.taskKey(), sha: event.sha}] = rowIndex
			}
			if inWindow {
				rowIndex++
			}
		}
	}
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
			delete(priorCurrent, key)
			if event.at.Before(since) || !event.at.Before(until) {
				if event.at.Before(since) {
					prior := &retroDeliveryReviewState{joinable: true, deliveredAt: event.at, namespace: event.namespace, task: event.task, rounds: map[int]*retroDeliveryReviewRound{}}
					priorReviews = append(priorReviews, prior)
					priorCurrent[key] = prior
					if event.sha != "" && !ambiguousDeliveries[key] {
						priorBySHA[retroDeliverySHAKey{task: key, sha: event.sha}] = prior
					}
				}
				continue
			}
			row := RetroDeliveryRow{
				Task: event.task, DeliveryEventID: event.messageID, Session: event.seat.Session, Seat: event.seat.Handle,
				Size: event.size, DeliveredAt: event.at, Reasons: []string{},
			}
			joinable := event.taskLink && event.namespace != ""
			if joinable {
				current[key] = len(report.Rows)
				if event.sha != "" {
					deliveryBySHA[retroDeliverySHAKey{task: key, sha: event.sha}] = len(report.Rows)
				}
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
			// The land target recorded on the event is authoritative for the CI
			// join; the seat declaration is only the fallback for older events.
			repository := repo.repository
			repoReason := repo.reason
			if event.repository != "" {
				repository, repoReason = event.repository, ""
			}
			if repository != "" {
				row.Repository = modelStringPointer(repository)
			}
			if event.sha == "" {
				row.Reasons = append(row.Reasons, "sha_unavailable")
			} else {
				row.SHA = modelStringPointer(event.sha)
			}
			// CI runs on the reviewed head, not the squash-merge commit, so a
			// recorded head joins its checks; older events keep the merge SHA.
			ciSHA := event.sha
			if event.head != "" {
				ciSHA = event.head
			}
			if repoReason != "" {
				row.Reasons = append(row.Reasons, repoReason)
			} else if ciSHA != "" && repository != "" {
				result := ci.lookup(repository, ciSHA)
				row.CI = result.ci
				row.Reasons = append(row.Reasons, result.reasons...)
			}
			if prior := reviews[len(report.Rows)]; prior != nil {
				// A review recorded before its delivery already attached here;
				// keep its rounds while filling in the delivery facts.
				prior.joinable = joinable
				prior.ambiguousDelivery = ambiguousDeliveries[key]
				prior.deliveredAt = event.at
				prior.deliveryHead = event.head
				prior.namespace = event.namespace
				prior.task = event.task
			} else {
				reviews[len(report.Rows)] = &retroDeliveryReviewState{
					joinable: joinable, ambiguousDelivery: ambiguousDeliveries[key], deliveredAt: event.at,
					deliveryHead: event.head, namespace: event.namespace, task: event.task,
					rounds: map[int]*retroDeliveryReviewRound{},
				}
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
				// A land-recorded review carries its merge SHA: bind it only to the
				// delivery with that exact merge, so a review recorded before its
				// delivery (a retried partial send) still joins, and a review for a
				// different merge never falls back to time ownership. Legacy
				// reviews without a SHA keep the time-scoped behavior.
				if event.sha != "" {
					if index, ok := deliveryBySHA[retroDeliverySHAKey{task: scopeKey, sha: event.sha}]; ok {
						if reviews[index] == nil {
							reviews[index] = &retroDeliveryReviewState{joinable: true, rounds: map[int]*retroDeliveryReviewRound{}}
						}
						reviews[index].add(event)
						break
					}
					if prior := priorBySHA[retroDeliverySHAKey{task: scopeKey, sha: event.sha}]; prior != nil {
						prior.add(event)
						break
					}
					// No delivery in this scope matches the SHA: try the next
					// scope, never the time-scoped fallback.
					continue
				}
				index, ok := current[scopeKey]
				if !ok {
					continue
				}
				if index >= 0 {
					reviews[index].add(event)
				} else if prior := priorCurrent[scopeKey]; prior != nil {
					prior.add(event)
				}
				break
			}
		}
	}
	// Seed lower bounds from pre-window deliveries, including reviews whose
	// exact merge SHA was bound during the event pass.
	for _, prior := range priorReviews {
		if prior.latestRound > 0 {
			key := prior.namespace + "\x00" + prior.task
			at := prior.rounds[prior.latestRound].at
			if at.After(lastReviews[key]) {
				lastReviews[key] = at
			}
		}
	}
	// Build the typed final-GO evidence once, separate from the counted model
	// events, and let each delivery's review state resolve its actual approval.
	approvals := newRetroApprovalIndex(s)
	for i := range report.Rows {
		row := &report.Rows[i]
		review := reviews[i]
		review.approvals = approvals
		switch {
		case review.ambiguousDelivery:
			row.Reasons = append(row.Reasons, "ambiguous_delivery")
		case review.ambiguous:
			row.Reasons = append(row.Reasons, "ambiguous_review")
		case review.latestRound > 0:
			row.Review = review.public()
			taskKey := review.namespace + "\x00" + review.task
			review.previousReviewedAt = lastReviews[taskKey]
			if row.Review.ReviewedAt.After(lastReviews[taskKey]) {
				lastReviews[taskKey] = row.Review.ReviewedAt
			}
			count := review.changesRequested()
			row.ChangesRequested = &count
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
		report.ChangeRequests.Total++
		if row.ChangesRequested != nil {
			report.ChangeRequests.Covered++
			sum := *row.ChangesRequested
			if report.ChangeRequests.Count != nil {
				sum += *report.ChangeRequests.Count
			}
			report.ChangeRequests.Count = &sum
		}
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
		return retroDeliveryRepo{reason: "repo_not_declared"}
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
		case "repo_not_declared", "repo_history_missing", "team_record_unavailable", "team_record_unreadable",
			"repo_ambiguous", "repo_not_tracked", "sha_unavailable", "sha_not_observed",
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
		reviewer := event.seat.Handle
		if event.reviewer != "" {
			reviewer = event.reviewer
		}
		cycle.at, cycle.reviewer = event.at, reviewer
	}
	cycle.ids = append(cycle.ids, event.messageID)
	if event.round > r.latestRound {
		r.latestRound = event.round
	}
}

// changesRequested counts distinct review openers with a typed
// changes-requested response in this delivery's review window, not model
// history's coarser review rounds or a final pass record.
func (r *retroDeliveryReviewState) changesRequested() int {
	through := r.rounds[r.latestRound].at
	return r.approvals.changesRequested(r.namespace, r.task, r.previousReviewedAt, through)
}

func (r *retroDeliveryReviewState) public() *RetroDeliveryReview {
	cycle := r.rounds[r.latestRound]
	ids := append([]string(nil), cycle.ids...)
	sort.Strings(ids)
	// The actual final-GO approval time comes from typed GO evidence bound to
	// this delivery's task, namespace, selected reviewer and exact pre-merge
	// head — never from the landing record, and never delivery or merge time.
	// Missing, conflicting, ambiguous or post-record proof stays null.
	var approvedAt *time.Time
	if cycle.verdict == "pass" {
		approvedAt = r.approvals.approvalFor(r.namespace, r.task, cycle.reviewer, r.deliveryHead, cycle.at)
	}
	return &RetroDeliveryReview{
		Verdict: cycle.verdict, Round: r.latestRound, Reviewer: cycle.reviewer,
		ReviewedAt: cycle.at, ApprovedAt: approvedAt, EventIDs: ids,
	}
}
