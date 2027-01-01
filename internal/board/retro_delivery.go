package board

import (
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

// RetroDeliveryReport is the read-only delivery cohort and its join coverage.
type RetroDeliveryReport struct {
	Schema         int                 `json:"schema"`
	Since          time.Time           `json:"since"`
	Until          time.Time           `json:"until"`
	HistoryCovered bool                `json:"history_covered"`
	HistoryReason  string              `json:"history_reason,omitempty"`
	OmittedTasks   int                 `json:"omitted_tasks"`
	OmittedReasons map[string]int      `json:"omitted_reasons,omitempty"`
	Rows           []RetroDeliveryRow  `json:"rows"`
	Seats          []RetroDeliverySeat `json:"seats"`
	// ChangeRequests totals the typed changes-requested verdicts of rows with
	// known review data.
	ChangeRequests RetroDeliveryChangeRequests `json:"change_requests"`
	Flow           RetroFlowReport             `json:"flow"`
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
	ReadyAt         *time.Time           `json:"ready_at"`
	StartedAt       *time.Time           `json:"started_at"`
	StartSource     string               `json:"start_source,omitempty"`
	FirstReviewAt   *time.Time           `json:"first_review_at"`
	LastReviewAt    *time.Time           `json:"last_review_at"`
	MergedAt        *time.Time           `json:"merged_at"`
	ReleasedAt      *time.Time           `json:"released_at"`
	ReleaseReason   string               `json:"release_reason,omitempty"`
	DeliveredAt     time.Time            `json:"delivered_at"`
	Model           string               `json:"model,omitempty"`
	ModelStatus     string               `json:"model_status"`
	ModelReason     string               `json:"model_reason,omitempty"`
	Models          []string             `json:"models,omitempty"`        // each one of a mixed_models row
	HelperModels    []string             `json:"helper_models,omitempty"` // used by the seat's subagents
	ReviewRounds    *int                 `json:"review_rounds"`
	CI              *RetroDeliveryCI     `json:"ci"`
	Review          *RetroDeliveryReview `json:"review"`
	// ChangesRequested counts the delivery's review rounds with a typed
	// changes-requested verdict. It is null when review data is unknown.
	ChangesRequested *int     `json:"changes_requested"`
	Reasons          []string `json:"reasons"`

	// historyReviews retains the already joined review timings for the planner.
	// It is private projection data, not another retro output contract.
	historyReviews []retroDeliveryReviewHistory
}

type retroDeliveryReviewHistory struct {
	round        int
	verdict      string
	reviewer     string
	session      string
	requestID    string
	responseID   string
	requestedAt  time.Time
	reviewedAt   time.Time
	handoffRound int
}

func (r retroDeliveryReviewHistory) effectiveRound() int {
	if r.round != 0 {
		return r.round
	}
	return r.handoffRound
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
	// The reviewer's model between the review request and the verdict.
	ReviewerModel       string   `json:"reviewer_model,omitempty"`
	ReviewerModelStatus string   `json:"reviewer_model_status"`
	ReviewerModelReason string   `json:"reviewer_model_reason,omitempty"`
	ReviewerModels      []string `json:"reviewer_models,omitempty"`
	ReviewerHelpers     []string `json:"reviewer_helper_models,omitempty"`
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
	session  string
	at       time.Time
	ids      []string
	events   []retroDeliveryReviewHistory
}

// deliveryHistory selects deliveries in [since, until) but retains their
// later evidence through the caller's clock, including for compare windows.
func (s Snapshot) deliveryHistory(since, until, through time.Time) (report RetroDeliveryReport) {
	defer func() {
		report.Flow = buildRetroFlow(report)
		if report.HistoryCovered {
			findings := s.retroFlowPostDeliveryFindings(since, until)
			report.Flow.Findings = &findings
		}
	}()
	report = RetroDeliveryReport{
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
	report.HistoryCovered = history.deliveryCovered
	report.OmittedReasons = history.deliveryOmissions
	for _, count := range report.OmittedReasons {
		report.OmittedTasks += count
	}
	if !report.HistoryCovered {
		report.HistoryReason = history.Report.Window.UnknownCode
		if report.HistoryReason == "" || report.HistoryReason == "invalid_event" {
			report.HistoryReason = "history_incomplete"
		}
	}
	taskTimes := newRetroDeliveryTaskTimes(s)
	mergeTimes := newRetroDeliveryMergeIndex(s, through)
	reviewTimes := newRetroDeliveryReviewIndex(s)
	attribution := s.newModelAttributionContext()
	ci := newRetroDeliveryCIIndex(s.Input.Results)
	repoIndex := newRetroDeliveryRepoIndex(s)
	repos := map[retroDeliveryRepoKey]retroDeliveryRepo{}
	type deliveryRecord struct {
		row              RetroDeliveryRow
		event            modelEvent
		previousDelivery time.Time
		review           *retroDeliveryReviewState
	}
	var records []*deliveryRecord
	byClaim := map[retroDeliveryClaimKey]*deliveryRecord{}
	bySHA := map[retroDeliverySHAKey]*deliveryRecord{}
	claims := map[retroDeliveryClaimKey]bool{}
	lastDeliveries := map[retroDeliveryTaskKey]modelEvent{}
	ambiguousDeliveries := map[retroDeliveryTaskKey]bool{}
	seats := map[usage.RosterKey]*RetroDeliverySeat{}
	events := append([]modelEvent(nil), history.events...)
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
	// One full-history prepass associates every eligible delivery and review.
	// The requested time window is a projection of these records, not a second
	// review-association algorithm. Exact-SHA reviews can precede their delivery.
	for _, event := range events {
		if event.kind != modelEventDelivered || !event.at.Before(through) {
			continue
		}
		claim := retroDeliveryClaimKey{task: event.taskKey(), at: event.at, seat: event.seat, sha: event.sha}
		if claims[claim] {
			continue
		}
		claims[claim] = true
		key := event.taskKey()
		previous, hadPrevious := lastDeliveries[key]
		if hadPrevious {
			if !previous.at.Equal(event.at) {
				ambiguousDeliveries[key] = false
			} else if previous.sha != event.sha || previous.seat != event.seat {
				ambiguousDeliveries[key] = true
				for _, record := range records {
					if record.event.taskKey() == key && record.event.at.Equal(event.at) {
						record.review.ambiguousDelivery = true
					}
				}
			}
		}
		lastDeliveries[key] = event
		joinable := event.taskLink && event.namespace != ""
		record := &deliveryRecord{event: event, previousDelivery: previous.at, review: &retroDeliveryReviewState{
			joinable: joinable, ambiguousDelivery: ambiguousDeliveries[key], deliveredAt: event.at,
			deliveryHead: event.head, namespace: event.namespace, task: event.task,
			rounds: map[int]*retroDeliveryReviewRound{},
		}}
		records = append(records, record)
		byClaim[claim] = record
		if joinable && event.sha != "" && !ambiguousDeliveries[key] {
			bySHA[retroDeliverySHAKey{task: key, sha: event.sha}] = record
		}
	}
	current := map[retroDeliveryTaskKey]*deliveryRecord{}
	for _, event := range events {
		if !event.at.Before(through) {
			continue
		}
		key := event.taskKey()
		switch event.kind {
		case modelEventDelivered:
			claim := retroDeliveryClaimKey{task: key, at: event.at, seat: event.seat, sha: event.sha}
			current[key] = byClaim[claim]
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
				if record := current[scopeKey]; record != nil && !record.review.joinable {
					// A task-unlinked delivery consumes legacy ownership in its scope,
					// but cannot claim the review.
					break
				}
				if event.sha != "" {
					if record := bySHA[retroDeliverySHAKey{task: scopeKey, sha: event.sha}]; record != nil {
						record.review.add(event)
						break
					}
					continue
				}
				if record := current[scopeKey]; record != nil && !record.review.ambiguousDelivery && event.at.After(record.event.at) {
					record.review.add(event)
					break
				}
			}
		}
	}
	lastReviews := map[string]time.Time{}
	for _, record := range records {
		event := record.event
		review := record.review
		key := review.namespace + "\x00" + review.task
		if review.latestRound > 0 {
			review.previousReviewedAt = lastReviews[key]
			at := review.rounds[review.latestRound].at
			if at.After(lastReviews[key]) {
				lastReviews[key] = at
			}
		}
		if event.at.Before(since) || !event.at.Before(until) {
			continue
		}
		model := s.deliveryModel(attribution, taskTimes, event)
		startedAt, startSource := taskTimes.startedAt(event)
		row := RetroDeliveryRow{
			Task: event.task, DeliveryEventID: event.messageID, Session: event.seat.Session, Seat: event.seat.Handle,
			Size: event.size, DeliveredAt: event.at, Reasons: []string{},
			ReadyAt: taskTimes.readyAt(event), StartedAt: startedAt, StartSource: startSource,
			Model: model.Model, ModelStatus: model.Status, ModelReason: model.Reason, Models: model.Models, HelperModels: model.Helpers,
		}
		if event.seatReason != "" {
			row.Reasons = append(row.Reasons, event.seatReason)
		}
		if !event.taskLink {
			row.Reasons = append(row.Reasons, "task_link_unavailable")
		}
		if event.namespace == "" {
			row.Reasons = append(row.Reasons, "task_namespace_unavailable")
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
		repository := repo.repository
		repoReason := repo.reason
		if event.repository != "" {
			repository, repoReason = event.repository, ""
		}
		row.MergedAt = event.mergedAt
		merge := retroDeliveryMergeTimes{}
		if repository != "" {
			row.Repository = modelStringPointer(repository)
			merge = mergeTimes.lookup(repository, event.sha, event.pr)
			if row.MergedAt == nil {
				row.MergedAt = retroTimePointer(merge.mergedAt, time.Time{})
			}
		}
		if row.MergedAt != nil {
			row.ReleasedAt = retroTimePointer(merge.releasedAt, time.Time{})
			row.ReleaseReason = merge.releaseReason
			if row.ReleasedAt == nil && row.ReleaseReason == "" {
				row.ReleaseReason = "release_unavailable"
			}
		}
		if event.sha == "" {
			row.Reasons = append(row.Reasons, "sha_unavailable")
		} else {
			row.SHA = modelStringPointer(event.sha)
		}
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
		record.row = row
	}
	// Build the typed final-GO evidence once, separate from the counted model
	// events, and let each delivery's review state resolve its actual approval.
	approvals := newRetroApprovalIndex(s)
	for _, record := range records {
		if record.event.at.Before(since) || !record.event.at.Before(until) {
			continue
		}
		row := record.row
		review := record.review
		review.approvals = approvals
		row.FirstReviewAt, row.LastReviewAt, row.ReviewRounds = reviewTimes.reviewTimes(review.namespace, record.event.root, review.task, record.previousDelivery, record.event.at)
		row.historyReviews = reviewTimes.history(review, record.event.root, record.previousDelivery, record.event.at)
		if len(review.rounds) > 0 {
			count := len(review.rounds)
			if row.ReviewRounds == nil || count > *row.ReviewRounds {
				row.ReviewRounds = &count
			}
			for _, round := range review.rounds {
				if row.FirstReviewAt == nil || round.at.Before(*row.FirstReviewAt) {
					at := round.at
					row.FirstReviewAt = &at
				}
				if row.LastReviewAt == nil || round.at.After(*row.LastReviewAt) {
					at := round.at
					row.LastReviewAt = &at
				}
			}
		}
		switch {
		case review.ambiguousDelivery:
			row.Reasons = append(row.Reasons, "ambiguous_delivery")
		case review.ambiguous:
			row.Reasons = append(row.Reasons, "ambiguous_review")
		case review.latestRound > 0:
			row.Review = review.public()
			at := row.Review.ReviewedAt
			if row.Review.ApprovedAt != nil {
				at = *row.Review.ApprovedAt
			}
			row.Review.setReviewerModel(s.reviewerModel(attribution, reviewTimes,
				retroDeliveryReviewKey{namespace: review.namespace, root: record.event.root, taskRef: review.task},
				usage.RosterKey{Session: review.rounds[review.latestRound].session, Handle: row.Review.Reviewer}, at))
			count := review.changesRequested()
			row.ChangesRequested = &count
		case review.joinable:
			row.Reasons = append(row.Reasons, "not_reviewed")
		}
		sort.Strings(row.Reasons)
		record.row = row
		key := usage.RosterKey{Session: row.Session, Handle: row.Seat}
		seat := seats[key]
		if seat == nil {
			seat = &RetroDeliverySeat{Session: key.Session, Seat: key.Handle}
			seats[key] = seat
		}
		seat.add(row)
		report.Rows = append(report.Rows, row)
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
	return boardcontract.CanonicalRepoSlug(repository)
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
	cycle := r.rounds[event.round]
	if cycle == nil {
		cycle = &retroDeliveryReviewRound{ids: []string{}}
		r.rounds[event.round] = cycle
	}
	if cycle.verdict != "" && cycle.verdict != event.verdict {
		r.ambiguous = true
	}
	cycle.verdict = event.verdict
	reviewer, session := event.seat.Handle, event.seat.Session
	if event.reviewer != "" {
		reviewer = event.reviewer
		if reviewer != event.seat.Handle {
			// A third-party record names the reviewer but not the reviewer's
			// session. The direct response supplies it below when unambiguous.
			session = ""
		}
	}
	cycle.events = append(cycle.events, retroDeliveryReviewHistory{
		round: event.round, verdict: event.verdict, reviewer: reviewer, session: session,
		responseID: event.messageID, reviewedAt: event.at,
	})
	if !event.at.Before(cycle.at) {
		cycle.at, cycle.reviewer, cycle.session = event.at, reviewer, session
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

func (r *RetroDeliveryReview) setReviewerModel(model ModelAttribution) {
	r.ReviewerModel, r.ReviewerModelStatus, r.ReviewerModelReason = model.Model, model.Status, model.Reason
	r.ReviewerModels, r.ReviewerHelpers = model.Models, model.Helpers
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
