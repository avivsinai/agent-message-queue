package board

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

const modelHistoryIssueLimit = 3

// ModelHistory builds model-quality history from the published messages.
// Report.Window is [since, until) for the delivery cohort. Events outside it
// retain older identity and later review evidence for that cohort. Consumers
// still filter delivered_at to select tasks and modelTaskSettled for metrics.
// The caller supplies the clock. No native usage source is read again.
func (s Snapshot) ModelHistory(since, until time.Time) (ModelHistory, error) {
	s = s.publicPictureView()
	history, err := s.modelHistoryEvents(since, until)
	if err != nil {
		return history, err
	}
	tasks, findings, reviewCycles := s.projectModelEvents(history.events, history.Report.Window, history.Report.Window.Covered)
	history.Tasks, history.Findings = tasks, findings
	history.reviewCycles = reviewCycles
	history.attachModelTaskCosts(s)
	history.completeModelReport(history.events)
	return history, nil
}

// modelHistoryEvents retains native event evidence and window coverage without
// model attribution or quality projection. Delivery outcomes need only these facts.
func (s Snapshot) modelHistoryEvents(since, until time.Time) (ModelHistory, error) {
	history := ModelHistory{
		Report: ModelsReport{
			Schema: 1, Generated: until.UTC(), Models: []ModelQuality{},
			Window: ModelsWindow{Since: since.UTC(), Until: until.UTC()},
		},
		Tasks: []ModelTask{}, Findings: []ModelFinding{},
		deliveryCovered: true, deliveryOmissions: map[string]int{},
	}
	if since.IsZero() || until.IsZero() || !since.Before(until) {
		return history, errors.New("model history requires since < until")
	}
	baseline, covered := s.modelHistoryBaseline(since)
	history.deliveryCovered = covered
	if !covered {
		history.Report.Window.UnknownCode = "history_incomplete"
	}
	var events []modelEvent
	var assignments deliveryAssignmentIndex
	type messageIdentity struct {
		namespace, root, id string
	}
	seenMessages := map[messageIdentity]bool{}
	seen, unmatched := 0, 0
	keys := make([]string, 0, len(s.Messages))
	for key := range s.Messages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		message := s.Messages[key]
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil {
			covered = false
			if modelEventCandidate(message) {
				history.deliveryCovered = false
				history.InvalidEvents++
				history.addModelHistoryIssue(message.ID, "invalid creation timestamp")
			}
			continue
		}
		// Later review events can settle an in-window task. They are not
		// source events in the report window or part of its unmatched rate.
		identity := messageIdentity{namespace: message.Namespace, root: modelMessageRoot(message), id: message.ID}
		if !modelEventCandidate(message) || seenMessages[identity] {
			continue
		}
		seenMessages[identity] = true
		inWindow := at.Before(until) && !at.Before(since)
		if inWindow {
			seen++
			if message.Kind == format.KindReviewResponse && firstTaskLabel(message.Labels) == "" {
				history.untaggedReviews++
			}
		}
		event, err := parseModelEvent(message)
		if err != nil || !knownModelEventKind(event.kind) {
			if inWindow && typedModelEvent(message) {
				history.deliveryOmissions[modelEventOmissionReason(err)]++
			}
			if inWindow {
				unmatched++
			}
			if err != nil && typedModelEvent(message) {
				covered = false
				history.InvalidEvents++
				history.addModelHistoryIssue(message.ID, err.Error())
			}
			continue
		}
		event.namespace = message.Namespace
		event.root = modelMessageRoot(message)
		event.scopes = modelMessageScopes(message)
		event.thread = message.Thread
		event.taskLink = exactTaskEvidence(message, event.task)
		if event.kind == modelEventDelivered {
			if assignments == nil {
				assignments = s.deliveryAssignmentIndex()
			}
			if !event.seatExplicit {
				event.seat.Handle, event.seatReason = assignments.attribute(event)
			}
			event.seatAssignedAt = assignments.assignmentTime(event, event.seat.Handle)
		}
		events = append(events, event)
	}
	if len(s.Messages) == 0 && baseline.IsZero() && s.modelHistorySourceComplete() {
		baseline = since
	}
	if baseline.IsZero() || since.Before(baseline) {
		covered = false
		history.deliveryCovered = false
	}
	history.Report.Window.Covered = covered
	if !covered && history.Report.Window.UnknownCode == "" {
		history.Report.Window.UnknownCode = "history_incomplete"
	}
	if seen > 0 {
		history.Report.UnmatchedRate = float64(unmatched) / float64(seen)
	}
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
		return a.task < b.task
	})
	history.events = events
	return history, nil
}

func modelEventOmissionReason(err error) string {
	if err == nil {
		return "invalid_event"
	}
	reason := err.Error()
	switch {
	case strings.Contains(reason, "task ID"), strings.Contains(reason, "task labels"):
		return "invalid_task_id"
	case strings.Contains(reason, "sha"), strings.Contains(reason, "hexadecimal"):
		return "invalid_sha"
	case strings.Contains(reason, "timestamp"):
		return "invalid_timestamp"
	default:
		return "invalid_event"
	}
}

func (h *ModelHistory) addModelHistoryIssue(id, reason string) {
	if h.Report.Window.Covered {
		h.Report.Window.Covered = false
	}
	if h.Report.Window.UnknownCode == "" {
		h.Report.Window.UnknownCode = "invalid_event"
	}
	if id == "" {
		id = "unknown-message-id"
	}
	if len(h.Issues) < modelHistoryIssueLimit {
		h.Issues = append(h.Issues, id+": "+reason)
	}
}

func knownModelEventKind(kind modelEventKind) bool {
	return kind == modelEventDelivered || kind == modelEventReviewed || kind == modelEventAudited || kind == modelEventFixOf
}

func typedModelEvent(message Message) bool {
	if value, present := message.Context["event"]; present && value != nil {
		name, ok := value.(string)
		return !ok || knownModelEvent(name)
	}
	if _, present := message.Context["fix-of"]; present {
		return true
	}
	return !legacyModelEventKind(message.Kind) && firstFixOfLabel(message.Labels) != ""
}

func (s Snapshot) modelHistorySourceComplete() bool {
	found := false
	for _, input := range s.Input.Results {
		if input.Name != "amq-history" {
			continue
		}
		found = true
		if input.Result.ReadFailed || input.Result.Status != StatusOK {
			return false
		}
	}
	return found || !s.HistoryBaseline.IsZero()
}

func (s Snapshot) modelHistoryBaseline(since time.Time) (time.Time, bool) {
	if !s.modelHistorySourceComplete() {
		return time.Time{}, false
	}
	baseline := s.HistoryBaseline
	for _, message := range s.Messages {
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil {
			return time.Time{}, false
		}
		if baseline.IsZero() || at.Before(baseline) {
			baseline = at
		}
	}
	if baseline.IsZero() {
		return time.Time{}, true
	}
	if !s.PrunedBefore.IsZero() && (baseline.IsZero() || s.PrunedBefore.Before(baseline)) {
		baseline = s.PrunedBefore
	}
	return baseline, !since.Before(baseline)
}

type modelDelivery struct {
	event modelEvent
	// Distinct candidates at the same timestamp cannot verify one SHA.
	ambiguousSHA bool
}

type modelReviewCycle struct {
	round    int
	delivery int
}

type modelReview struct {
	event    modelEvent
	cycle    modelReviewCycle
	reviewer ModelAttribution
}

type modelTaskProjection struct {
	task                ModelTask
	attribution         ModelAttribution
	deliveries          []modelDelivery
	firstModels         []string // of each seat with a delivery at the first delivery time
	fixOf               modelTaskKey
	claimKeys           map[string]bool
	deliverySeats       map[string]bool
	reviews             []modelReview
	cycles              map[modelReviewCycle]string
	escaped             bool
	orderUnknown        bool
	orderReason         string
	sizeConflict        bool
	verdictConflict     bool
	hadFix, hadTakeover bool

	// Unmarked reviews remove a cycle from this map.
	briefChangedCycles map[modelReviewCycle]bool
	briefRejected      int
}

// SHORTCUT: direct lookup keeps this path small; restore an ID index if marked reviews become common.
func briefChangeMatches(messages map[string]Message, event modelEvent, deliverySeats map[string]bool, after time.Time) bool {
	for _, message := range messages {
		if message.ID != event.briefChanged || message.Namespace != event.namespace || message.ContextError != "" ||
			deliverySeats[message.From] || message.Context["event"] == "delivered" || legacyModelDelivery(message) || firstTaskLabel(message.Labels) == "" {
			continue
		}
		contextTask, ok := message.Context["task"].(string)
		if raw, present := message.Context["task"]; present && raw != nil && !ok {
			continue
		}
		task, err := modelEventTaskID(contextTask, message.Labels)
		if err != nil || task != event.task {
			continue
		}
		for _, label := range message.Labels {
			if strings.HasPrefix(label, "task:fix-of:") {
				continue
			}
			if id, ok := strings.CutPrefix(label, "task:"); ok && id != event.task {
				task = ""
				break
			}
		}
		if task == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil || !at.After(after) || !at.Before(event.at) {
			continue
		}
		for _, other := range modelMessageScopes(message) {
			for _, scope := range modelEventJoinScopes(event) {
				if scope == other {
					return true
				}
			}
		}
	}
	return false
}

func newModelTaskProjection(key modelTaskKey) *modelTaskProjection {
	return &modelTaskProjection{
		task:        ModelTask{Task: key.task, key: key, ModelStatus: ModelUnknown, ModelReason: "delivery_missing", Cost: ModelCost{Status: "unavailable"}},
		attribution: ModelAttribution{Status: ModelUnknown, Reason: "delivery_missing"},
		claimKeys:   map[string]bool{}, deliverySeats: map[string]bool{}, cycles: map[modelReviewCycle]string{},
		briefChangedCycles: map[modelReviewCycle]bool{},
	}
}

func ensureModelTaskProjection(byID map[modelTaskKey]*modelTaskProjection, key modelTaskKey) *modelTaskProjection {
	if projection := byID[key]; projection != nil {
		return projection
	}
	projection := newModelTaskProjection(key)
	byID[key] = projection
	return projection
}

func modelEventJoinScopes(event modelEvent) []modelEventScope {
	if len(event.scopes) > 0 {
		return event.scopes
	}
	root := event.root
	if root == "" {
		root = event.namespace
	}
	return []modelEventScope{{root: root}}
}

func joinedModelTaskProjection(byID map[modelTaskKey]*modelTaskProjection, retained map[modelTaskKey]bool, event modelEvent, late, requireSHA bool) *modelTaskProjection {
	for _, scope := range modelEventJoinScopes(event) {
		key := modelTaskKey{namespace: event.namespace, root: scope.root, session: scope.session, task: event.task}
		projection := byID[key]
		if projection == nil || late && !retained[key] && !retained[projection.fixOf] {
			continue
		}
		if requireSHA && (projection.task.SHA == nil || event.sha != *projection.task.SHA) {
			continue
		}
		return projection
	}
	return nil
}

func (s Snapshot) projectModelEvents(events []modelEvent, window ModelsWindow, covered bool) ([]ModelTask, []ModelFinding, []retroReviewCycle) {
	var attribution modelAttributionContext
	if len(events) > 0 {
		attribution = s.newModelAttributionContext()
	}
	return s.projectAttributedEvents(events, window, covered, attribution)
}

func (s Snapshot) projectAttributedEvents(events []modelEvent, window ModelsWindow, covered bool, attribution modelAttributionContext) ([]ModelTask, []ModelFinding, []retroReviewCycle) {
	retained := map[modelTaskKey]bool{}
	for _, event := range events {
		if event.kind == modelEventDelivered && event.fixOf == "" && modelTimeInWindow(event.at, window) {
			retained[event.taskKey()] = true
		}
	}
	times, reviews := newRetroDeliveryTaskTimes(s), newRetroDeliveryReviewIndex(s)
	byID := map[modelTaskKey]*modelTaskProjection{}
	for _, event := range events {
		// Later non-review evidence belongs only to the delivery cohort and
		// its fix lineages. Late reviews are checked against each candidate
		// projection below, so another session's lineage cannot admit them.
		late := !event.at.Before(window.Until)
		if late && event.kind != modelEventReviewed && event.kind != modelEventAudited && !retained[event.taskKey()] && !retained[event.keyForTask(event.fixOf)] {
			continue
		}
		if event.kind == modelEventFixOf {
			s.noteModelEscape(byID, event)
			continue
		}
		if event.kind == modelEventReviewed || event.kind == modelEventAudited {
			projection := joinedModelTaskProjection(byID, retained, event, late, event.kind == modelEventAudited)
			if projection != nil {
				if event.kind == modelEventReviewed {
					projection.noteModelReview(s, attribution, reviews, event)
				} else {
					projection.task.Audited = true
				}
			} else if !late {
				// No existing delivery has a copy of this evidence. Preserve the
				// order diagnosis in its canonical session only.
				projection = ensureModelTaskProjection(byID, event.taskKey())
				if event.kind == modelEventReviewed {
					projection.noteModelReview(s, attribution, reviews, event)
				}
			}
			continue
		}
		projection := ensureModelTaskProjection(byID, event.taskKey())
		s.noteModelDelivery(byID, projection, event, attribution, times)
	}
	projections := make([]*modelTaskProjection, 0, len(byID))
	for _, projection := range byID {
		projection.finish(covered)
		projections = append(projections, projection)
	}
	sort.Slice(projections, func(i, j int) bool {
		a, b := projections[i].task.DeliveredAt, projections[j].task.DeliveredAt
		if a == nil && b != nil {
			return false
		}
		if a != nil && b == nil {
			return true
		}
		if a != nil && b != nil && !a.Equal(*b) {
			return a.Before(*b)
		}
		if projections[i].task.Task != projections[j].task.Task {
			return projections[i].task.Task < projections[j].task.Task
		}
		aKey, bKey := projections[i].task.key, projections[j].task.key
		if aKey.namespace != bKey.namespace {
			return aKey.namespace < bKey.namespace
		}
		if aKey.root != bKey.root {
			return aKey.root < bKey.root
		}
		return aKey.session < bKey.session
	})
	tasks := make([]ModelTask, 0, len(projections))
	var findings []ModelFinding
	var reviewCycles []retroReviewCycle
	for _, projection := range projections {
		tasks = append(tasks, projection.task)
		for _, review := range projection.reviews {
			// Delivery quality retains late reviews. Retro review cycles remain
			// bounded by the report's exclusive end.
			if review.event.at.Before(window.Until) {
				reviewCycles = append(reviewCycles, retroReviewEvidence(review, projection.deliveries))
			}
		}
		for _, review := range projection.reviews {
			for _, tag := range review.event.findings {
				at := review.event.at
				inBrief := tag.inBrief
				findings = append(findings, ModelFinding{
					Task: projection.task.Task, Model: projection.task.Model, ModelStatus: projection.task.ModelStatus,
					ModelReason: projection.task.ModelReason, LeadModel: review.reviewer.Model, LeadModelStatus: review.reviewer.Status,
					Miss: tag.miss, MsgID: review.event.messageID, Round: review.event.round, Severity: tag.severity,
					InBrief: &inBrief, Lead: review.event.seat.Handle, ReviewedAt: &at,
					key: projection.task.key, delivery: review.cycle.delivery, verdict: review.event.verdict,
				})
			}
		}
	}
	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].ReviewedAt.Equal(*findings[j].ReviewedAt) {
			return findings[i].MsgID < findings[j].MsgID
		}
		return findings[i].ReviewedAt.Before(*findings[j].ReviewedAt)
	})
	return tasks, findings, reviewCycles
}

func (s Snapshot) noteModelEscape(byID map[modelTaskKey]*modelTaskProjection, event modelEvent) {
	if event.fixOf == "" {
		return
	}
	original := ensureModelTaskProjection(byID, event.keyForTask(event.fixOf))
	original.escaped = true
	if len(original.deliveries) == 0 || !original.deliveries[0].event.at.Before(event.at) {
		original.markOrderUnknown("original_delivery_missing")
	}
}

func (s Snapshot) noteModelDelivery(byID map[modelTaskKey]*modelTaskProjection, projection *modelTaskProjection, event modelEvent, attribution modelAttributionContext, times retroDeliveryTaskTimes) {
	projection.deliverySeats[event.seat.Handle] = true
	projection.fixOf = event.keyForTask(event.fixOf)
	if event.fixOf != "" {
		s.noteModelEscape(byID, event)
	}
	key := event.at.Format(time.RFC3339Nano) + "\x00" + event.seat.Session + "\x00" + event.seat.Handle + "\x00" + event.sha
	if projection.claimKeys[key] {
		return
	}
	projection.claimKeys[key] = true
	if len(projection.deliveries) == 0 {
		at := event.at
		projection.task.DeliveredAt = &at
		projection.task.SHA = modelStringPointer(event.sha)
		projection.task.Size = event.size
		projection.task.Seat = event.seat.Handle
		projection.task.seatRoot = event.root
		projection.attribution = s.deliveryModel(attribution, times, event)
		projection.firstModels = []string{projection.attribution.usableModel()}
		projection.claimAttribution()
	} else if event.at.Equal(projection.deliveries[0].event.at) {
		first := projection.deliveries[0].event
		if event.seat != first.seat || event.sha != first.sha {
			projection.markOrderUnknown("conflicting_deliveries")
			projection.firstModels = append(projection.firstModels, s.deliveryModel(attribution, times, event).usableModel())
		}
		if !sameModelSize(first.size, event.size) {
			projection.sizeConflict = true
		}
	}
	ambiguous := false
	if len(projection.deliveries) > 0 && event.at.Equal(projection.deliveries[len(projection.deliveries)-1].event.at) {
		for i := range projection.deliveries {
			delivery := &projection.deliveries[i]
			if delivery.event.at.Equal(event.at) && delivery.event.sha != event.sha {
				delivery.ambiguousSHA = true
				ambiguous = true
			}
		}
	}
	projection.deliveries = append(projection.deliveries, modelDelivery{event: event, ambiguousSHA: ambiguous})
}

func sameModelSize(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func (projection *modelTaskProjection) noteModelReview(s Snapshot, attribution modelAttributionContext, reviews retroDeliveryReviewIndex, event modelEvent) {
	// A review recorded by the landing actor names the seat whose GO was
	// verified; attribute the reviewer model and lead to that seat while the
	// event keeps the sender's provenance.
	reviewerSeat := event.seat
	if event.reviewer != "" {
		reviewerSeat.Handle = event.reviewer
	}
	if len(projection.deliveries) > 0 {
		delivery := projection.deliveries[len(projection.deliveries)-1].event
		after := delivery.recordedAt
		for i := len(projection.reviews) - 1; i >= 0; i-- {
			if previous := projection.reviews[i].event; previous.round != event.round {
				if previous.at.After(after) {
					after = previous.at
				}
				break
			}
		}
		if event.briefChanged != "" {
			event.briefOK = briefChangeMatches(s.Messages, event, projection.deliverySeats, after)
		}
	}
	if event.briefChanged != "" && !event.briefOK {
		projection.briefRejected++
	}
	review := modelReview{event: event, reviewer: s.reviewerModel(attribution, reviews,
		retroDeliveryReviewKey{namespace: event.namespace, root: projection.task.key.root, taskRef: event.task}, reviewerSeat, event.at)}
	if len(projection.deliveries) > 0 && event.briefOK {
		review.cycle = modelReviewCycle{round: event.round, delivery: len(projection.deliveries)}
		if _, counted := projection.cycles[review.cycle]; !counted {
			projection.briefChangedCycles[review.cycle] = true
			if !projection.verdictConflict {
				projection.task.FinalVerdict = modelStringPointer(event.verdict)
				projection.task.SettledAt = nil
			}
		}
		projection.reviews = append(projection.reviews, review)
		return
	}
	if len(projection.deliveries) == 0 {
		projection.markOrderUnknown("review_before_delivery")
	} else {
		review.cycle = modelReviewCycle{round: event.round, delivery: len(projection.deliveries)}
		delete(projection.briefChangedCycles, review.cycle)
		switch event.verdict {
		case "fix":
			projection.hadFix = true
		case "takeover":
			projection.hadTakeover = true
		}
		previous, seen := projection.cycles[review.cycle]
		if seen && previous != event.verdict {
			projection.verdictConflict = true
			last := projection.reviews[len(projection.reviews)-1]
			if last.event.at.Equal(event.at) {
				projection.markOrderUnknown("conflicting_review_times")
			}
		}
		if !seen {
			if projection.task.FirstVerdict == nil {
				projection.task.FirstVerdict = modelStringPointer(event.verdict)
				projection.task.Lead = modelStringPointer(reviewerSeat.Handle)
				projection.task.leadRoot = event.root
			}
			projection.cycles[review.cycle] = event.verdict
		}
		if seen || len(projection.cycles) == 1 {
			// A duplicate verdict does not add a round. A later verdict in the
			// same cycle can supersede a provisional lead decision.
			projection.cycles[review.cycle] = event.verdict
		}
		if !projection.verdictConflict {
			wasSettled := modelTaskSettled(projection.task)
			projection.task.FinalVerdict = modelStringPointer(event.verdict)
			switch {
			case !modelTaskSettled(projection.task):
				projection.task.SettledAt = nil
			case !wasSettled:
				at := event.at
				projection.task.SettledAt = &at
			}
		}
	}
	if event.falseDone {
		projection.task.FalseDone = true
	}
	projection.reviews = append(projection.reviews, review)
}

func (projection *modelTaskProjection) markOrderUnknown(reason string) {
	if projection.orderReason == "" {
		projection.orderReason = reason
	}
	projection.orderUnknown = true
}

func (projection *modelTaskProjection) claimAttribution() {
	a := projection.attribution
	projection.task.Model = a.Model
	projection.task.ModelStatus = a.Status
	projection.task.ModelReason = a.Reason
	projection.task.Team = a.Team
	projection.task.RepoLabel = a.RepoLabel
	projection.task.Repo = nil
	if a.Repo != nil {
		projection.task.Repo = modelStringPointer(*a.Repo)
	}
}

func (projection *modelTaskProjection) finish(covered bool) {
	if projection.orderUnknown {
		if at := projection.task.DeliveredAt; at != nil {
			projection.task.unclear = &modelUnclearDelivery{at: *at, models: projection.firstModels}
		}
		projection.attribution = ModelAttribution{Status: ModelUnknown, Reason: projection.orderReason}
		projection.claimAttribution()
		projection.task.Seat, projection.task.Size = "", nil
		projection.task.DeliveredAt, projection.task.SHA = nil, nil
	} else if projection.sizeConflict {
		projection.task.Size = nil
	}
	task := &projection.task
	task.fix, task.takeover = projection.hadFix, projection.hadTakeover
	if len(projection.deliveries) > 0 {
		escaped := false
		if projection.escaped {
			escaped = true
		} else if !covered {
			task.Escaped = nil
		}
		if task.Escaped == nil && (projection.escaped || covered) {
			task.Escaped = &escaped
		}
		task.Rounds = len(projection.cycles)
		task.BriefChangedRounds = len(projection.briefChangedCycles)
		task.briefRejected = projection.briefRejected
	}
	if projection.verdictConflict {
		task.FinalVerdict = nil
		task.SettledAt = nil
	}
	if projection.orderUnknown {
		task.Escaped = nil
		if projection.escaped {
			task.Escaped = modelBoolPointer(true)
		}
	}
	if task.Cost.Status == "" {
		task.Cost = ModelCost{Status: "unavailable"}
	}
}

func modelStringPointer(value string) *string {
	copy := value
	return &copy
}

func modelBoolPointer(value bool) *bool { return &value }

type modelQualityAggregate struct {
	row            ModelQuality
	rounds         int
	unknownEscapes bool
	misses         map[string]*ModelMiss
	missOrder      []string
	seenFindings   map[string]bool
	modelCost      modelCostAggregate
}

type modelCostAggregate struct {
	USD                         float64
	Reason, CostKind            string
	AcceptedTasks, CoveredTasks int
	AcceptedRows, PricedRows    int
	HasUSD, Incomplete          bool
}

func aggregateModelQuality(history ModelHistory) []ModelQuality {
	groups := map[string]*modelQualityAggregate{}
	var order []string
	for _, task := range history.Tasks {
		if task.DeliveredAt == nil || !modelTimeInWindow(*task.DeliveredAt, history.Report.Window) || !ModelAttributionUsable(task.Model, task.ModelStatus) {
			continue
		}
		key := NormalizeModelID(task.Model) + "\x00" + task.Team
		group := groups[key]
		if group == nil {
			confirmed, unconfirmed := 0, 0
			group = &modelQualityAggregate{
				row:    ModelQuality{Model: task.Model, Team: task.Team, Size: "all", ConfirmedN: &confirmed, DeclaredUnconfirmedN: &unconfirmed, CostPerAccepted: ModelCost{Status: "unavailable"}, Tagged: []ModelMiss{}},
				misses: map[string]*ModelMiss{}, seenFindings: map[string]bool{},
			}
			groups[key] = group
			order = append(order, key)
		}
		group.addTask(task)
	}
	for _, task := range SettledModelTasks(history.Tasks, history.Report.Window) {
		if !ModelAttributionUsable(task.Model, task.ModelStatus) {
			continue
		}
		key := NormalizeModelID(task.Model) + "\x00" + task.Team
		if group := groups[key]; group != nil {
			group.addModelTaskCost(task)
		}
	}
	for _, finding := range history.Findings {
		if finding.ReviewedAt == nil || finding.Round <= 0 || !ModelAttributionUsable(finding.Model, finding.ModelStatus) {
			continue
		}
		if finding.InBrief == nil {
			continue
		}
		for _, task := range history.Tasks {
			if task.Task != finding.Task || task.key != finding.key || task.DeliveredAt == nil || !modelTimeInWindow(*task.DeliveredAt, history.Report.Window) || !modelTaskSettled(task) || task.Model != finding.Model || task.ModelStatus != finding.ModelStatus {
				continue
			}
			key := NormalizeModelID(task.Model) + "\x00" + task.Team
			if group := groups[key]; group != nil {
				group.addFinding(finding, task)
			}
			break
		}
	}
	rows := make([]ModelQuality, 0, len(order))
	for _, key := range order {
		group := groups[key]
		group.finish()
		rows = append(rows, group.row)
	}
	return rows
}

func (group *modelQualityAggregate) addTask(task ModelTask) {
	group.row.Tasks.Delivered++
	switch task.ModelStatus {
	case ModelConfirmed:
		(*group.row.ConfirmedN)++
	case ModelObserved:
		group.row.ObservedN++
	case ModelDeclaredUnconfirmed:
		(*group.row.DeclaredUnconfirmedN)++
	}
	if !modelTaskSettled(task) {
		group.row.Tasks.AwaitingReview++
		return
	}
	group.row.BriefChangedRounds += task.BriefChangedRounds
	group.row.BriefChangedRejected += task.briefRejected
	if task.FirstVerdict != nil && *task.FirstVerdict == "pass" {
		group.row.Tasks.PassFirst++
	}
	if task.fix {
		group.row.Tasks.Fix++
	}
	if task.takeover {
		group.row.Tasks.Takeover++
	}
	if task.Escaped == nil {
		group.unknownEscapes = true
	} else if *task.Escaped {
		group.row.Tasks.Escapes++
	}
	if task.FalseDone {
		group.row.Tasks.FalseDone++
	}
	group.rounds += task.Rounds
}

func (group *modelQualityAggregate) addFinding(finding ModelFinding, task ModelTask) {
	key := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d\x00%d\x00%s", finding.key.namespace, finding.key.root, finding.key.session, finding.Task, finding.delivery, finding.Round, finding.Miss)
	if group.seenFindings[key] {
		return
	}
	group.seenFindings[key] = true
	miss := group.misses[finding.Miss]
	if miss == nil {
		miss = &ModelMiss{Miss: finding.Miss, Examples: []ModelExample{}}
		group.misses[finding.Miss] = miss
		group.missOrder = append(group.missOrder, finding.Miss)
	}
	miss.Count++
	example := ModelExample{Task: task.Task, MsgID: finding.MsgID, Team: task.Team, LeadVerdict: finding.verdict, Severity: finding.Severity, InBrief: *finding.InBrief}
	if task.RepoLabel != "" {
		example.Repo = modelStringPointer(task.RepoLabel)
	}
	if task.SHA != nil {
		example.SHA = *task.SHA
	}
	if len(miss.Examples) < 3 {
		miss.Examples = append([]ModelExample{example}, miss.Examples...)
	}
}

func (group *modelQualityAggregate) finish() {
	tasks := &group.row.Tasks
	n := tasks.Delivered - tasks.AwaitingReview
	group.row.Rates.FirstPass = modelRateValue(tasks.PassFirst, n)
	group.row.Rates.Takeover = modelRateValue(tasks.Takeover, n)
	if !group.unknownEscapes {
		group.row.Rates.Escape = modelRateValue(tasks.Escapes, n)
	}
	group.row.Rates.FalseDone = modelRateValue(tasks.FalseDone, n)
	if n > 0 {
		value := float64(group.rounds) / float64(n)
		group.row.Rates.ReworkRoundsMean = &value
	}
	for _, code := range group.missOrder {
		group.row.Tagged = append(group.row.Tagged, *group.misses[code])
	}
	sort.SliceStable(group.row.Tagged, func(i, j int) bool { return group.row.Tagged[i].Count > group.row.Tagged[j].Count })
	group.finishModelTaskCost()
}

func modelRateValue(count, total int) *float64 {
	if total == 0 {
		return nil
	}
	value := float64(count) / float64(total)
	return &value
}

func modelTimeInWindow(at time.Time, window ModelsWindow) bool {
	return !at.Before(window.Since) && at.Before(window.Until)
}
