package board

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

// retroDeliveryTaskTimes retains recorded dispatch and tracker times. A
// missing record stays nil; delivery time is never substituted for either.
type retroDeliveryTaskTimeKey struct {
	namespace string
	root      string
	task      string
}

type retroDeliveryStartedKey struct {
	namespace string
	task      string
}

type retroDeliveryTaskTimes struct {
	ready   map[retroDeliveryTaskTimeKey]time.Time
	started map[retroDeliveryStartedKey]time.Time
}

func newRetroDeliveryTaskTimes(s Snapshot) retroDeliveryTaskTimes {
	index := retroDeliveryTaskTimes{ready: map[retroDeliveryTaskTimeKey]time.Time{}, started: map[retroDeliveryStartedKey]time.Time{}}
	for _, message := range s.Messages {
		if message.Kind != format.KindTodo || message.ContextError != "" {
			continue
		}
		task, present, err := format.ParseTaskRef(message.Context)
		if err != nil || !present || message.Thread != format.DispatchThreadID(task) {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil {
			continue
		}
		at = at.UTC()
		key := retroDeliveryTaskTimeKey{namespace: message.Namespace, root: modelMessageRoot(message), task: task}
		if previous, ok := index.ready[key]; !ok || at.Before(previous) {
			index.ready[key] = at
		}
	}
	startedConflict := map[retroDeliveryStartedKey]bool{}
	for _, alias := range s.Facts {
		fact := alias.Fact
		if fact.Ref.Kind != RefBead {
			continue
		}
		for _, evidence := range fact.Evidence {
			if evidence.Field != "started_at" {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, evidence.Value)
			if err != nil || at.IsZero() {
				continue
			}
			at = at.UTC()
			key := retroDeliveryStartedKey{namespace: fact.Namespace, task: fact.Ref.ID}
			if previous, ok := index.started[key]; ok && !previous.Equal(at) {
				startedConflict[key] = true
			} else {
				index.started[key] = at
			}
		}
	}
	for key := range startedConflict {
		delete(index.started, key)
	}
	return index
}

func retroTimePointer(at time.Time, before time.Time) *time.Time {
	if at.IsZero() || !before.IsZero() && at.After(before) {
		return nil
	}
	return &at
}

func (index retroDeliveryTaskTimes) readyAt(event modelEvent) *time.Time {
	return retroTimePointer(index.ready[retroDeliveryTaskTimeKey{namespace: event.namespace, root: event.root, task: event.task}], event.at)
}

func (index retroDeliveryTaskTimes) startedAt(event modelEvent) (*time.Time, string) {
	if at := retroTimePointer(index.started[retroDeliveryStartedKey{namespace: event.namespace, task: event.task}], event.at); at != nil {
		return at, "recorded"
	}
	if at := retroTimePointer(event.seatAssignedAt, event.at); at != nil {
		return at, "assigned"
	}
	return nil, ""
}

// deliveryModel is the model that did a delivered task, between the builder's
// latest assignment (or the first dispatch without one) and its delivery. The
// retro delivery rows and the Models report both ask it.
func (s Snapshot) deliveryModel(ctx modelAttributionContext, times retroDeliveryTaskTimes, event modelEvent) ModelAttribution {
	if event.seatReason != "" {
		return ModelAttribution{Status: ModelUnknown, Reason: event.seatReason}
	}
	var dispatched time.Time
	if at := times.readyAt(event); at != nil {
		dispatched = *at
	}
	if event.seatAssignedAt.After(dispatched) {
		dispatched = event.seatAssignedAt
	}
	return s.reportModelAt(ctx, event.seat, dispatched, event.at)
}

type retroDeliveryMergeKey struct {
	repository string
	sha        string
	pr         int
}

type retroDeliveryMergeTimes struct {
	sha           string
	mergedAt      time.Time
	releasedAt    time.Time
	releaseReason string
}

type retroDeliveryMergeIndex struct {
	bySHA       map[retroDeliveryMergeKey]retroDeliveryMergeTimes
	byPR        map[retroDeliveryMergeKey]retroDeliveryMergeTimes
	shaConflict map[retroDeliveryMergeKey]bool
	prConflict  map[retroDeliveryMergeKey]bool
}

func newRetroDeliveryMergeIndex(s Snapshot, through time.Time) retroDeliveryMergeIndex {
	index := retroDeliveryMergeIndex{
		bySHA: map[retroDeliveryMergeKey]retroDeliveryMergeTimes{}, byPR: map[retroDeliveryMergeKey]retroDeliveryMergeTimes{},
		shaConflict: map[retroDeliveryMergeKey]bool{}, prConflict: map[retroDeliveryMergeKey]bool{},
	}
	for _, result := range s.Input.Results {
		for _, item := range result.Result.Items {
			if item.Ref.Kind != RefForge || item.Reason.Field != "mergedAt" || item.Reason.Since.IsZero() {
				continue
			}
			repository, number, ok := retroDeliveryForgeRef(item.Ref.ID)
			if !ok {
				continue
			}
			times := retroDeliveryMergeTimes{mergedAt: item.Reason.Since.UTC(), sha: evidenceValue(item, "merge_sha")}
			if times.mergedAt.After(through) {
				continue
			}
			times.releasedAt, times.releaseReason = retroDeliveryReleaseEvidence(item, times.mergedAt, through)
			sha := evidenceValue(item, "merge_sha")
			if validModelSHA(sha) == nil {
				key := retroDeliveryMergeKey{repository: repository, sha: sha}
				if previous, exists := index.bySHA[key]; exists && previous != times {
					index.shaConflict[key] = true
					delete(index.bySHA, key)
				} else if !index.shaConflict[key] {
					index.bySHA[key] = times
				}
			}
			key := retroDeliveryMergeKey{repository: repository, pr: number}
			if previous, exists := index.byPR[key]; exists && previous != times {
				index.prConflict[key] = true
				delete(index.byPR, key)
			} else if !index.prConflict[key] {
				index.byPR[key] = times
			}
		}
	}
	return index
}

func retroDeliveryReleaseEvidence(item Item, mergedAt, through time.Time) (time.Time, string) {
	raw := evidenceValue(item, "released_at")
	if raw == "" {
		if reason := evidenceValue(item, "release_reason"); reason != "" {
			return time.Time{}, reason
		}
		return time.Time{}, "release_unavailable"
	}
	releasedAt, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || releasedAt.IsZero() {
		return time.Time{}, "release_time_unavailable"
	}
	releasedAt = releasedAt.UTC()
	if !mergedAt.IsZero() && !releasedAt.After(mergedAt) {
		return time.Time{}, "release_time_invalid"
	}
	if !through.IsZero() && releasedAt.After(through) {
		return time.Time{}, "released_after_window"
	}
	return releasedAt, ""
}

func (i retroDeliveryMergeIndex) lookup(repository, sha string, pr int) retroDeliveryMergeTimes {
	shaKey := retroDeliveryMergeKey{repository: repository, sha: sha}
	if times, ok := i.bySHA[shaKey]; ok && sha != "" && !i.shaConflict[shaKey] {
		return times
	}
	prKey := retroDeliveryMergeKey{repository: repository, pr: pr}
	if i.prConflict[prKey] {
		return retroDeliveryMergeTimes{}
	}
	times := i.byPR[prKey]
	if sha != "" && times.sha != "" && times.sha != sha {
		return retroDeliveryMergeTimes{}
	}
	return times
}

func retroDeliveryForgeRef(id string) (string, int, bool) {
	base, rawNumber, ok := strings.Cut(id, "#")
	if !ok {
		return "", 0, false
	}
	number, err := strconv.Atoi(rawNumber)
	if err != nil || number <= 0 {
		return "", 0, false
	}
	repository, ok := canonicalRetroRepository(strings.TrimPrefix(base, "github.com/"))
	return repository, number, ok
}

type retroDeliveryReviewKey struct {
	namespace string
	root      string
	taskRef   string
}

type retroDeliveryReviewResponse struct {
	requestID   string
	responseID  string
	reviewer    string
	session     string
	requestedAt time.Time
	at          time.Time
}

type retroDeliveryReviewIndex struct {
	byTask         map[retroDeliveryReviewKey][]retroDeliveryReviewResponse
	requestsByTask map[retroDeliveryReviewKey][]retroDeliveryReviewRequest
}

type retroDeliveryReviewRequest struct {
	id        string
	thread    string
	taskRef   string
	namespace string
	root      string
	at        time.Time
	to        map[string]bool
}

// newRetroDeliveryReviewIndex joins exact review responses to their requests.
// A response without a typed verdict still proves a review time and round; it
// never supplies a verdict or approval.
func newRetroDeliveryReviewIndex(s Snapshot) retroDeliveryReviewIndex {
	requests := map[string]retroDeliveryReviewRequest{}
	invalidRequests := map[string]bool{}
	for _, message := range s.Messages {
		if message.Kind != format.KindReviewRequest || message.ID == "" || message.ContextError != "" {
			continue
		}
		taskRef, present, err := format.ParseTaskRef(message.Context)
		if err != nil || !present {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil {
			continue
		}
		to := map[string]bool{}
		for _, handle := range message.To {
			to[handle] = true
		}
		requestKey := message.Namespace + "\x00" + modelMessageRoot(message) + "\x00" + message.ID
		if invalidRequests[requestKey] {
			continue
		}
		candidate := retroDeliveryReviewRequest{
			id: message.ID, thread: message.Thread, taskRef: taskRef,
			namespace: message.Namespace, root: modelMessageRoot(message), at: at.UTC(), to: to,
		}
		if previous, exists := requests[requestKey]; exists {
			same := previous.thread == candidate.thread && previous.taskRef == candidate.taskRef &&
				previous.at.Equal(candidate.at) && len(previous.to) == len(candidate.to)
			for handle := range previous.to {
				same = same && candidate.to[handle]
			}
			if !same {
				delete(requests, requestKey)
				invalidRequests[requestKey] = true
			}
			continue
		}
		requests[requestKey] = candidate
	}
	index := retroDeliveryReviewIndex{
		byTask:         map[retroDeliveryReviewKey][]retroDeliveryReviewResponse{},
		requestsByTask: map[retroDeliveryReviewKey][]retroDeliveryReviewRequest{},
	}
	for _, request := range requests {
		key := retroDeliveryReviewKey{namespace: request.namespace, root: request.root, taskRef: request.taskRef}
		index.requestsByTask[key] = append(index.requestsByTask[key], request)
	}
	seen := map[string]bool{}
	for _, message := range s.Messages {
		if message.Kind != format.KindReviewResponse || message.ID == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil {
			continue
		}
		for _, ref := range message.Refs {
			requestKey := message.Namespace + "\x00" + modelMessageRoot(message) + "\x00" + ref
			request, ok := requests[requestKey]
			if !ok || message.Thread != request.thread || !request.to[message.From] || at.Before(request.at) {
				continue
			}
			responseID := message.Namespace + "\x00" + message.ID
			if seen[responseID+"\x00"+request.id] {
				continue
			}
			seen[responseID+"\x00"+request.id] = true
			key := retroDeliveryReviewKey{namespace: request.namespace, root: request.root, taskRef: request.taskRef}
			index.byTask[key] = append(index.byTask[key], retroDeliveryReviewResponse{
				requestID: request.id, responseID: message.ID, reviewer: message.From, session: message.Session, requestedAt: request.at, at: at.UTC(),
			})
		}
	}
	return index
}

// reviewTimes summarizes distinct review requests with a direct response in
// this delivery's window. The response, not its request, supplies the time.
func (idx retroDeliveryReviewIndex) reviewTimes(namespace, root, taskRef string, after, through time.Time) (first, last *time.Time, rounds *int) {
	requests := map[string]bool{}
	var firstAt, lastAt time.Time
	for _, response := range idx.byTask[retroDeliveryReviewKey{namespace: namespace, root: root, taskRef: taskRef}] {
		if !after.IsZero() && !response.at.After(after) || response.at.After(through) {
			continue
		}
		requests[response.requestID] = true
		if firstAt.IsZero() || response.at.Before(firstAt) {
			firstAt = response.at
		}
		if lastAt.IsZero() || response.at.After(lastAt) {
			lastAt = response.at
		}
	}
	if len(requests) == 0 {
		return nil, nil, nil
	}
	count := len(requests)
	return &firstAt, &lastAt, &count
}

// history retains the same direct responses used by reviewTimes and joins
// their typed round and verdict when the response itself carried that event.
// Conflicting typed verdicts remove outcomes, not the measured timings.
func (idx retroDeliveryReviewIndex) history(review *retroDeliveryReviewState, root string, after, through time.Time) []retroDeliveryReviewHistory {
	var responses []retroDeliveryReviewResponse
	for _, response := range idx.byTask[retroDeliveryReviewKey{namespace: review.namespace, root: root, taskRef: review.task}] {
		if !after.IsZero() && !response.at.After(after) || response.at.After(through) {
			continue
		}
		responses = append(responses, response)
	}
	sort.Slice(responses, func(i, j int) bool {
		if !responses[i].requestedAt.Equal(responses[j].requestedAt) {
			return responses[i].requestedAt.Before(responses[j].requestedAt)
		}
		if responses[i].requestID != responses[j].requestID {
			return responses[i].requestID < responses[j].requestID
		}
		if responses[i].responseID != responses[j].responseID {
			return responses[i].responseID < responses[j].responseID
		}
		return responses[i].reviewer < responses[j].reviewer
	})
	eligibleRequests := map[string]bool{}
	for _, response := range responses {
		eligibleRequests[response.requestID] = true
	}
	for _, request := range idx.requestsByTask[retroDeliveryReviewKey{namespace: review.namespace, root: root, taskRef: review.task}] {
		if !after.IsZero() && !request.at.After(after) || request.at.After(through) {
			continue
		}
		eligibleRequests[request.id] = true
	}
	requests := make([]retroDeliveryReviewRequest, 0, len(eligibleRequests))
	for _, request := range idx.requestsByTask[retroDeliveryReviewKey{namespace: review.namespace, root: root, taskRef: review.task}] {
		if eligibleRequests[request.id] {
			requests = append(requests, request)
		}
	}
	sort.Slice(requests, func(i, j int) bool {
		if !requests[i].at.Equal(requests[j].at) {
			return requests[i].at.Before(requests[j].at)
		}
		return requests[i].id < requests[j].id
	})
	handoffRounds := map[string]int{}
	for _, request := range requests {
		handoffRounds[request.id] = len(handoffRounds) + 1
	}
	// Structured AMQ verdicts are authoritative for their exact opener head,
	// including an earlier changes-requested head before the delivered head.
	// Model events remain valid when they match the same direct response.
	type verdictEvidence struct {
		verdict string
		at      time.Time
		session string
	}
	typed := map[string]verdictEvidence{}
	conflicting := map[string]bool{}
	if review.approvals != nil {
		for key, evidence := range review.approvals.byKey {
			if key.namespace != review.namespace || key.taskRef != review.task {
				continue
			}
			for _, verdict := range evidence {
				if verdict.root != root || verdict.requestID == "" || verdict.response == "" {
					continue
				}
				pair := verdict.requestID + "\x00" + verdict.response + "\x00" + verdict.reviewer
				if previous, ok := typed[pair]; ok && previous.verdict != verdict.verdict {
					conflicting[pair] = true
					continue
				}
				typed[pair] = verdictEvidence{verdict: verdict.verdict, at: verdict.requestedAt, session: verdict.session}
			}
		}
	}
	out := make([]retroDeliveryReviewHistory, 0, len(responses)+len(review.rounds))
	matched := map[string]bool{}
	for _, response := range responses {
		entry := retroDeliveryReviewHistory{
			reviewer: response.reviewer, session: response.session,
			requestID: response.requestID, responseID: response.responseID,
			requestedAt: response.requestedAt, reviewedAt: response.at,
			handoffRound: handoffRounds[response.requestID],
		}
		if !review.ambiguous {
			for round, cycle := range review.rounds {
				found := false
				for _, id := range cycle.ids {
					if id == response.responseID {
						found = true
						break
					}
				}
				if found {
					entry.round, entry.verdict = round, cycle.verdict
					matched[response.responseID] = true
					break
				}
			}
		}
		pair := response.requestID + "\x00" + response.responseID + "\x00" + response.reviewer
		if verdict, ok := typed[pair]; ok && !conflicting[pair] && verdict.at.Equal(response.requestedAt) &&
			(verdict.session == "" || response.session == "" || verdict.session == response.session) {
			entry.verdict = verdict.verdict
		}
		out = append(out, entry)
	}
	answeredRequests := map[string]bool{}
	for _, response := range responses {
		answeredRequests[response.requestID] = true
	}
	for _, request := range requests {
		if answeredRequests[request.id] {
			continue
		}
		// An unanswered handoff ends repair work, but has no reviewer, verdict,
		// response time, or learned review duration.
		out = append(out, retroDeliveryReviewHistory{
			requestID: request.id, requestedAt: request.at, handoffRound: handoffRounds[request.id],
		})
	}
	if !review.ambiguous {
		for _, cycle := range review.rounds {
			for _, event := range cycle.events {
				if matched[event.responseID] {
					continue
				}
				out = append(out, event)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		left, right := a.round, b.round
		if left == 0 {
			left = a.handoffRound
		}
		if right == 0 {
			right = b.handoffRound
		}
		if left != right {
			return left < right
		}
		if !a.reviewedAt.Equal(b.reviewedAt) {
			return a.reviewedAt.Before(b.reviewedAt)
		}
		if a.reviewer != b.reviewer {
			return a.reviewer < b.reviewer
		}
		if a.requestID != b.requestID {
			return a.requestID < b.requestID
		}
		return a.responseID < b.responseID
	})
	return out
}

// reviewerModel is the model that a reviewer used between the review request
// and its last answer by at. Without a recorded request it is the model in
// use at at. The retro delivery rows and the Models report both ask it.
func (s Snapshot) reviewerModel(ctx modelAttributionContext, reviews retroDeliveryReviewIndex, task retroDeliveryReviewKey, reviewer usage.RosterKey, at time.Time) ModelAttribution {
	responses := reviews.byTask[task]
	if reviewer.Session == "" {
		sessions := map[string]bool{}
		for _, response := range responses {
			if response.reviewer == reviewer.Handle && !response.at.After(at) {
				sessions[response.session] = true
			}
		}
		if len(sessions) != 1 {
			return ModelAttribution{Status: ModelUnknown, Reason: "model_history_missing"}
		}
		for session := range sessions {
			reviewer.Session = session
		}
	}
	var requested, answered time.Time
	for _, response := range responses {
		if response.reviewer == reviewer.Handle && response.session == reviewer.Session && !response.at.After(at) && response.at.After(answered) {
			requested, answered = response.requestedAt, response.at
		}
	}
	if answered.IsZero() {
		answered = at
	}
	return s.reportModelAt(ctx, reviewer, requested, answered)
}
