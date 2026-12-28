package board

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/usage/edge"
	"github.com/avivsinai/agent-message-queue/usage/taskcost"
)

// TasksSchema names the JSON contract of the per-task activity and history export.
const TasksSchema = "amq/board-tasks/v1"

const (
	// DefaultTasksWindow is the default lookback for completed/delivered task history.
	DefaultTasksWindow = 14 * 24 * time.Hour
	// DefaultTasksLimit is the default maximum number of historical tasks emitted.
	DefaultTasksLimit = 100
	// MaxTasksLimit bounds historical task export size.
	MaxTasksLimit = 500
	// MaxActiveTasks bounds live active task export size.
	MaxActiveTasks = 256

	taskActivityReasonUnowned          = "unowned"
	taskActivityReasonAmbiguousSeat    = "ambiguous_seat"
	taskActivityReasonUsageUnavailable = "usage_history_unavailable"
)

// TaskActivityOptions bounds the per-task activity projection.
type TaskActivityOptions struct {
	Since time.Duration
	Limit int
}

// TaskActivityWindow bounds historical task completion times.
type TaskActivityWindow struct {
	Duration string    `json:"duration"`
	Since    time.Time `json:"since"`
	Until    time.Time `json:"until"`
}

// TaskActivityCoverage reports freshness, source completeness, and truncation.
type TaskActivityCoverage struct {
	HistoryComplete  bool `json:"history_complete"`
	UsageComplete    bool `json:"usage_complete"`
	BeadsPresent     bool `json:"beads_present"`
	ActiveTotal      int  `json:"active_total"`
	ActiveTruncated  bool `json:"active_truncated,omitempty"`
	HistoryTotal     int  `json:"history_total"`
	HistoryTruncated bool `json:"history_truncated,omitempty"`
}

// TaskOwner identifies one safe public seat or human owner on a task.
type TaskOwner struct {
	Session string `json:"session,omitempty"`
	Handle  string `json:"handle"`
	Kind    string `json:"kind,omitempty"`
}

// ActiveTaskActivity is one live task currently active on the board.
// Token and USD figures are in-flight lower bounds and stay nil whenever
// exclusivity or usage evidence cannot prove attribution.
type ActiveTaskActivity struct {
	CardID         string               `json:"card_id"`
	BeadID         string               `json:"bead_id,omitempty"`
	Title          string               `json:"title"`
	Stage          string               `json:"stage"`
	Owners         []TaskOwner          `json:"owners"`
	Model          string               `json:"model,omitempty"`
	StartedAt      *time.Time           `json:"started_at,omitempty"`
	ElapsedSeconds *float64             `json:"elapsed_seconds,omitempty"`
	Exclusive      bool                 `json:"exclusive"`
	InFlight       bool                 `json:"in_flight"`
	Tokens         *taskcost.TokenUsage `json:"tokens,omitempty"`
	USD            *float64             `json:"usd,omitempty"`
	CostKind       string               `json:"cost_kind,omitempty"`
	TokenStatus    string               `json:"token_status"`
	CostStatus     string               `json:"cost_status"`
	Reason         string               `json:"reason,omitempty"`
}

// HistoryTaskActivity is one completed or delivered task within the window.
type HistoryTaskActivity struct {
	CardID        string               `json:"card_id"`
	BeadID        string               `json:"bead_id,omitempty"`
	Title         string               `json:"title"`
	Outcome       string               `json:"outcome"`
	Owners        []TaskOwner          `json:"owners"`
	Model         string               `json:"model,omitempty"`
	StartedAt     *time.Time           `json:"started_at,omitempty"`
	CompletedAt   time.Time            `json:"completed_at"`
	ActiveSeconds *float64             `json:"active_seconds,omitempty"`
	WallSeconds   *float64             `json:"wall_seconds,omitempty"`
	Exclusive     bool                 `json:"exclusive"`
	Tokens        *taskcost.TokenUsage `json:"tokens,omitempty"`
	USD           *float64             `json:"usd,omitempty"`
	CostKind      string               `json:"cost_kind,omitempty"`
	TokenStatus   string               `json:"token_status"`
	CostStatus    string               `json:"cost_status"`
	Reason        string               `json:"reason,omitempty"`
}

// TaskActivityReport is the machine-readable JSON contract for live and
// historical per-task activity.
type TaskActivityReport struct {
	Schema             string                `json:"schema"`
	GeneratedAt        time.Time             `json:"generated_at"`
	PublishedAt        time.Time             `json:"published_at"`
	SnapshotAgeSeconds float64               `json:"snapshot_age_seconds"`
	Stale              bool                  `json:"stale"`
	Project            string                `json:"project,omitempty"`
	Window             TaskActivityWindow    `json:"window"`
	Coverage           TaskActivityCoverage  `json:"coverage"`
	Active             []ActiveTaskActivity  `json:"active"`
	History            []HistoryTaskActivity `json:"history"`
}

var (
	taskProjectIDPattern = regexp.MustCompile(`^project-[a-f0-9]{32}$`)
	taskSafeIDPattern    = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63}$`)
	taskSafeModelPattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.:/-]{0,63}$`)
	taskNativeIDPattern  = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{24,}`)
)

func safeTaskID(id string) bool {
	return taskSafeIDPattern.MatchString(id) && !taskNativeIDPattern.MatchString(id)
}

func safeTaskModel(model string) bool {
	return taskSafeModelPattern.MatchString(model) &&
		!strings.Contains(model, "..") &&
		!strings.Contains(model, ":/") &&
		!taskNativeIDPattern.MatchString(model)
}

func sanitizeTaskTitle(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	inEscape := false
	lastSpace := true
	for _, r := range raw {
		if inEscape {
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '\a' {
				inEscape = false
			}
			continue
		}
		if r == '\x1b' {
			inEscape = true
			continue
		}
		if r == '\u200b' || r == '\ufeff' || (r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069') {
			continue
		}
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

func publicTaskCardID(id string) string {
	if safeTaskID(id) {
		return id
	}
	sum := sha256.Sum256([]byte("amq-task:" + id))
	return "task-" + hex.EncodeToString(sum[:8])
}

func normalizeTaskActivityOptions(opts TaskActivityOptions) (TaskActivityOptions, error) {
	if opts.Since == 0 {
		opts.Since = DefaultTasksWindow
	}
	if opts.Since < 0 {
		return TaskActivityOptions{}, errors.New("invalid tasks window")
	}
	if opts.Limit == 0 {
		opts.Limit = DefaultTasksLimit
	}
	if opts.Limit < 1 || opts.Limit > MaxTasksLimit {
		return TaskActivityOptions{}, errors.New("invalid tasks limit")
	}
	return opts, nil
}

type taskSeatResolver struct {
	mapping       usage.Mapping
	refsBySeat    map[usage.RosterKey][]usage.SessionRef
	mappedHandle  map[string][]usage.RosterKey
	rosterHandle  map[string][]usage.RosterKey
	rosterModel   map[usage.RosterKey]string
	observations  map[usage.RosterKey][]usage.ModelObservation
	seatKeysByKey map[usage.RosterKey][]modelCostSeatKey
}

func newTaskSeatResolver(s Snapshot, model Model, index modelCostEventIndex) taskSeatResolver {
	mapping := UsageMapping(s.nativeConversations())
	refsBySeat := map[usage.RosterKey][]usage.SessionRef{}
	mappedSet := map[string]map[usage.RosterKey]bool{}
	for ref, seat := range mapping {
		if ref.Harness == "" || ref.ID == "" || seat.Handle == "" {
			continue
		}
		refsBySeat[seat] = append(refsBySeat[seat], ref)
		if mappedSet[seat.Handle] == nil {
			mappedSet[seat.Handle] = map[usage.RosterKey]bool{}
		}
		mappedSet[seat.Handle][seat] = true
	}
	for seat, refs := range refsBySeat {
		sort.Slice(refs, func(i, j int) bool {
			if refs[i].Harness != refs[j].Harness {
				return refs[i].Harness < refs[j].Harness
			}
			return refs[i].ID < refs[j].ID
		})
		refsBySeat[seat] = refs
	}
	mappedHandle := map[string][]usage.RosterKey{}
	for handle, set := range mappedSet {
		keys := make([]usage.RosterKey, 0, len(set))
		for k := range set {
			keys = append(keys, k)
		}
		sortRosterKeys(keys)
		mappedHandle[handle] = keys
	}
	rosterSet := map[string]map[usage.RosterKey]bool{}
	rosterModel := map[usage.RosterKey]string{}
	addRoster := func(entry RosterEntry) {
		if entry.Handle == "" {
			return
		}
		key := usage.RosterKey{Session: entry.Session, Handle: entry.Handle}
		if rosterSet[entry.Handle] == nil {
			rosterSet[entry.Handle] = map[usage.RosterKey]bool{}
		}
		rosterSet[entry.Handle][key] = true
		if m := NormalizeModelID(entry.Model); m != "" && safeTaskModel(m) {
			if _, exists := rosterModel[key]; !exists {
				rosterModel[key] = m
			}
		}
	}
	for _, sess := range model.Roster {
		for _, a := range sess.Agents {
			addRoster(a.RosterEntry)
		}
		for _, a := range sess.Quiet {
			addRoster(a.RosterEntry)
		}
	}
	for _, nr := range s.Input.Results {
		if nr.Name != "amq" {
			continue
		}
		for _, entry := range nr.Result.Roster {
			addRoster(entry)
		}
	}
	rosterHandle := map[string][]usage.RosterKey{}
	for handle, set := range rosterSet {
		keys := make([]usage.RosterKey, 0, len(set))
		for k := range set {
			keys = append(keys, k)
		}
		sortRosterKeys(keys)
		rosterHandle[handle] = keys
	}
	observations := map[usage.RosterKey][]usage.ModelObservation{}
	for _, obs := range s.ModelObservations {
		if obs.Handle == "" || obs.Model == "" {
			continue
		}
		key := usage.RosterKey{Session: obs.Session, Handle: obs.Handle}
		observations[key] = append(observations[key], obs)
	}
	for key, list := range observations {
		sort.Slice(list, func(i, j int) bool { return list[i].At.Before(list[j].At) })
		observations[key] = list
	}
	seatKeysSet := map[usage.RosterKey]map[modelCostSeatKey]bool{}
	addSeatKey := func(sk modelCostSeatKey) {
		if seatKeysSet[sk.seat] == nil {
			seatKeysSet[sk.seat] = map[modelCostSeatKey]bool{}
		}
		seatKeysSet[sk.seat][sk] = true
	}
	for sk := range index.events {
		addSeatKey(sk)
	}
	for _, seats := range index.participants {
		for sk := range seats {
			addSeatKey(sk)
		}
	}
	seatKeysByKey := map[usage.RosterKey][]modelCostSeatKey{}
	for rk, set := range seatKeysSet {
		list := make([]modelCostSeatKey, 0, len(set))
		for sk := range set {
			list = append(list, sk)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].root < list[j].root })
		seatKeysByKey[rk] = list
	}
	return taskSeatResolver{
		mapping:       mapping,
		refsBySeat:    refsBySeat,
		mappedHandle:  mappedHandle,
		rosterHandle:  rosterHandle,
		rosterModel:   rosterModel,
		observations:  observations,
		seatKeysByKey: seatKeysByKey,
	}
}

func sortRosterKeys(keys []usage.RosterKey) {
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Session != keys[j].Session {
			return keys[i].Session < keys[j].Session
		}
		return keys[i].Handle < keys[j].Handle
	})
}

func (r taskSeatResolver) resolveOwner(owner Owner) (seat usage.RosterKey, known bool, ambiguous bool) {
	if owner.Kind != OwnerAgent || owner.Handle == "" {
		return usage.RosterKey{}, false, false
	}
	if owner.Session != "" {
		return usage.RosterKey{Session: owner.Session, Handle: owner.Handle}, true, false
	}
	if mapped := r.mappedHandle[owner.Handle]; len(mapped) == 1 {
		return mapped[0], true, false
	} else if len(mapped) > 1 {
		return usage.RosterKey{}, false, true
	}
	if roster := r.rosterHandle[owner.Handle]; len(roster) == 1 {
		return roster[0], true, false
	} else if len(roster) > 1 {
		return usage.RosterKey{}, false, true
	}
	return usage.RosterKey{Handle: owner.Handle}, true, false
}

func (r taskSeatResolver) singleAgentSeat(owners []Owner) (seat usage.RosterKey, ok bool, reason string) {
	var agentOwners []Owner
	for _, o := range owners {
		if o.Kind == OwnerAgent && o.Handle != "" {
			agentOwners = append(agentOwners, o)
		}
	}
	if len(agentOwners) == 0 {
		return usage.RosterKey{}, false, taskActivityReasonUnowned
	}
	var resolved []usage.RosterKey
	for _, o := range agentOwners {
		seat, known, ambiguous := r.resolveOwner(o)
		if ambiguous {
			return usage.RosterKey{}, false, taskActivityReasonAmbiguousSeat
		}
		if !known {
			continue
		}
		if !slices.Contains(resolved, seat) {
			resolved = append(resolved, seat)
		}
	}
	if len(resolved) == 0 {
		return usage.RosterKey{}, false, taskActivityReasonUnowned
	}
	if len(resolved) > 1 {
		return usage.RosterKey{}, false, taskcost.ReasonNotExclusive
	}
	return resolved[0], true, ""
}

func (r taskSeatResolver) modelForSeat(seat usage.RosterKey, at time.Time) string {
	if obs := r.observations[seat]; len(obs) > 0 {
		for i := len(obs) - 1; i >= 0; i-- {
			if !at.IsZero() && obs[i].At.After(at) {
				continue
			}
			if m := NormalizeModelID(obs[i].Model); m != "" && safeTaskModel(m) {
				return m
			}
		}
	}
	if m := r.rosterModel[seat]; m != "" && safeTaskModel(m) {
		return m
	}
	return ""
}

func cardBeadID(card Card) string {
	for _, ref := range card.Refs {
		if ref.Kind == RefBead && ref.ID != "" && safeTaskID(ref.ID) {
			return ref.ID
		}
	}
	return ""
}

func cardTaskLookupID(card Card) string {
	if bead := cardBeadID(card); bead != "" {
		return bead
	}
	return card.ID
}

func cardStartedAt(card Card) time.Time {
	var earliest time.Time
	for _, item := range card.Items {
		if t := evidenceAt(item, "started_at"); !t.IsZero() {
			if earliest.IsZero() || t.Before(earliest) {
				earliest = t
			}
		}
	}
	if !earliest.IsZero() {
		return earliest.UTC()
	}
	if !card.Historical && !card.StageSince.IsZero() {
		return card.StageSince.UTC()
	}
	return time.Time{}
}

func cardCompletedAt(card Card) time.Time {
	var latest time.Time
	for _, item := range card.Items {
		if t := closeTime(item); !t.IsZero() && t.After(latest) {
			latest = t
		}
	}
	if !latest.IsZero() {
		return latest.UTC()
	}
	if !card.StageSince.IsZero() {
		return card.StageSince.UTC()
	}
	if !card.UpdatedAt.IsZero() {
		return card.UpdatedAt.UTC()
	}
	return time.Time{}
}

func publicTaskOwners(owners []Owner) []TaskOwner {
	out := make([]TaskOwner, 0, len(owners))
	seen := map[TaskOwner]bool{}
	for _, owner := range owners {
		var item TaskOwner
		switch owner.Kind {
		case OwnerAgent:
			if owner.Handle == "" || fsq.ValidateHandle(owner.Handle) != nil || !safeTaskID(owner.Handle) {
				continue
			}
			session := ""
			if owner.Session != "" && safeTaskID(owner.Session) {
				session = owner.Session
			}
			item = TaskOwner{Session: session, Handle: owner.Handle, Kind: "agent"}
		case OwnerHuman:
			item = TaskOwner{Handle: "you", Kind: "human"}
		default:
			continue
		}
		if seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

func activeCardStage(card Card, colID Column) string {
	if card.Stage != "" {
		return string(card.Stage)
	}
	switch colID {
	case ColumnInFlight:
		return string(StageInProgress)
	case ColumnBlocked:
		return string(StageBlocked)
	case ColumnWaiting:
		return string(FlagNeedsYou)
	default:
		return string(colID)
	}
}

func isWorkingStage(stage string) bool {
	return stage == string(StageInProgress) || stage == string(StageInReview)
}

func cardOutcome(card Card) string {
	if card.Cancelled {
		return "cancelled"
	}
	if card.Stage == StageShipped {
		return "shipped"
	}
	for _, item := range card.Items {
		if item.Ref.Kind == RefForge && ForgeType(item) == ForgePullRequest && item.State == StateDone {
			return "shipped"
		}
	}
	return "closed"
}

type seatCardEntry struct {
	id       string
	beadID   string
	active   bool
	working  bool
	start    time.Time
	end      time.Time
	hasStart bool
	hasEnd   bool
}

func seatSpanExclusive(seat usage.RosterKey, selfCardID, selfBeadID string, span taskcost.Span, seatCards map[usage.RosterKey][]seatCardEntry, index modelCostEventIndex, resolver taskSeatResolver, observed time.Time) bool {
	if span.Start.IsZero() || !span.Start.Before(span.End) {
		return false
	}
	sameCard := func(e seatCardEntry) bool {
		if selfCardID != "" && e.id == selfCardID {
			return true
		}
		if selfBeadID != "" && e.beadID == selfBeadID {
			return true
		}
		return false
	}
	for _, entry := range seatCards[seat] {
		if sameCard(entry) {
			continue
		}
		if entry.active {
			if !entry.working {
				continue
			}
			if !entry.hasStart {
				// Another active working task on the same seat has an unknown
				// start; it may overlap span, so fail closed.
				return false
			}
			end := observed
			if end.IsZero() || !entry.start.Before(end) {
				end = span.End
			}
			if spansOverlapSimple(span, taskcost.Span{Start: entry.start, End: end}) {
				return false
			}
			continue
		}
		// Historical card on the same seat.
		if entry.hasStart && entry.hasEnd && entry.start.Before(entry.end) {
			if spansOverlapSimple(span, taskcost.Span{Start: entry.start, End: entry.end}) {
				return false
			}
			continue
		}
		if entry.hasEnd && entry.end.After(span.Start) {
			// Finished after this span began with an unknown start: could have
			// overlapped this span. Fail closed.
			return false
		}
	}
	// Check AMQ event intervals for any other task on this seat.
	for _, sk := range resolver.seatKeysByKey[seat] {
		events := index.events[sk]
		if len(events) == 0 {
			continue
		}
		byTask := taskcost.ExclusiveIntervalsByTask(events)
		for taskID, res := range byTask {
			if taskID == selfCardID || (selfBeadID != "" && taskID == selfBeadID) {
				continue
			}
			for _, other := range res.Spans {
				if spansOverlapSimple(span, other) {
					return false
				}
			}
		}
		for taskID, openIv := range taskcost.OpenIntervalsByTask(events, observed) {
			if taskID == selfCardID || (selfBeadID != "" && taskID == selfBeadID) {
				continue
			}
			if spansOverlapSimple(span, openIv.Span) {
				return false
			}
		}
	}
	return true
}

func spansOverlapSimple(a, b taskcost.Span) bool {
	if !a.End.IsZero() && !b.Start.Before(a.End) {
		return false
	}
	if !b.End.IsZero() && !a.Start.Before(b.End) {
		return false
	}
	return true
}

func mergeHistoryFilterWindows(windows map[usage.SessionRef][]usage.HistoryWindow) {
	for ref, list := range windows {
		sort.Slice(list, func(i, j int) bool {
			if !list[i].Since.Equal(list[j].Since) {
				return list[i].Since.Before(list[j].Since)
			}
			return list[i].Until.Before(list[j].Until)
		})
		merged := list[:0]
		for _, next := range list {
			if next.Since.IsZero() && next.Until.IsZero() {
				merged = []usage.HistoryWindow{{}}
				break
			}
			if len(merged) == 0 {
				merged = append(merged, next)
				continue
			}
			last := &merged[len(merged)-1]
			if last.Until.IsZero() || !next.Since.After(last.Until) {
				if last.Until.IsZero() || next.Until.IsZero() || next.Until.After(last.Until) {
					last.Until = next.Until
				}
				continue
			}
			merged = append(merged, next)
		}
		windows[ref] = merged
	}
}

// TaskActivityHistoryFilter returns the bounded response-row filter needed to
// attribute tokens and USD for ProjectTaskActivity without reading unrelated
// conversations or unbounded transcript history.
func TaskActivityHistoryFilter(s Snapshot, cfg Config, fresh Freshness, now time.Time, opts TaskActivityOptions) (usage.HistoryResponseFilter, error) {
	opts, err := normalizeTaskActivityOptions(opts)
	if err != nil {
		return usage.HistoryResponseFilter{}, err
	}
	empty := usage.HistoryResponseFilter{Windows: map[usage.SessionRef][]usage.HistoryWindow{}}
	observed := s.SourceObservedAt(fresh)
	if observed.IsZero() {
		return empty, nil
	}
	windowSince := observed.Add(-opts.Since).UTC()
	windowUntil := observed.UTC()

	model := s.ProjectFresh(cfg, now, "", fresh)
	index := newModelCostEventIndex(s.Messages)
	resolver := newTaskSeatResolver(s, model, index)

	filter := usage.HistoryResponseFilter{Windows: map[usage.SessionRef][]usage.HistoryWindow{}}
	addSeatWindow := func(seat usage.RosterKey, start, end time.Time) {
		if start.IsZero() || !start.Before(end) {
			return
		}
		for _, ref := range resolver.refsBySeat[seat] {
			filter.Windows[ref] = append(filter.Windows[ref], usage.HistoryWindow{Since: start, Until: end})
		}
	}

	// Cover settled model-history tasks in the window.
	if mh, err := s.modelHistoryEvents(windowSince, windowUntil); err == nil {
		mh.Tasks, mh.Findings, mh.reviewCycles = s.projectAttributedEvents(mh.events, mh.Report.Window, mh.Report.Window.Covered, s.publishedAttribution())
		mhFilter := modelCostHistoryFilter(resolver.mapping, index, mh.Tasks, mh.Report.Window, modelCostIntervalCache{})
		for ref, wins := range mhFilter.Windows {
			filter.Windows[ref] = append(filter.Windows[ref], wins...)
		}
	}

	// Cover active cards.
	for _, col := range model.Columns {
		if col.ID != ColumnInFlight && col.ID != ColumnBlocked && col.ID != ColumnWaiting {
			continue
		}
		for _, card := range col.Cards {
			if card.Cancelled || card.Historical {
				continue
			}
			seat, ok, _ := resolver.singleAgentSeat(card.Owners)
			if !ok {
				continue
			}
			start := cardStartedAt(card)
			if openStart := earliestOpenEventStart(index, resolver, seat, cardTaskLookupID(card), observed); !openStart.IsZero() {
				start = openStart
			}
			if !start.IsZero() && start.Before(observed) {
				addSeatWindow(seat, start, observed)
			}
		}
	}

	// Cover historical cards in the window.
	for _, card := range model.Historical {
		completed := cardCompletedAt(card)
		if completed.IsZero() || completed.Before(windowSince) || completed.After(windowUntil) {
			continue
		}
		seat, ok, _ := resolver.singleAgentSeat(card.Owners)
		if !ok {
			continue
		}
		start := cardStartedAt(card)
		if !start.IsZero() && start.Before(completed) {
			addSeatWindow(seat, start, completed)
		}
		for _, sk := range resolver.seatKeysByKey[seat] {
			iv := taskcost.ExclusiveIntervalsByTask(index.events[sk])[cardTaskLookupID(card)]
			for i, span := range iv.Spans {
				if i < len(iv.Exclusive) && iv.Exclusive[i] {
					addSeatWindow(seat, span.Start, span.End)
				}
			}
		}
	}

	mergeHistoryFilterWindows(filter.Windows)
	return filter, nil
}

func earliestOpenEventStart(index modelCostEventIndex, resolver taskSeatResolver, seat usage.RosterKey, taskID string, observed time.Time) time.Time {
	var earliest time.Time
	for _, sk := range resolver.seatKeysByKey[seat] {
		if openIv, ok := taskcost.OpenIntervalsByTask(index.events[sk], observed)[taskID]; ok {
			if earliest.IsZero() || openIv.Span.Start.Before(earliest) {
				earliest = openIv.Span.Start
			}
		}
	}
	return earliest
}

func earliestEventSpanStart(spans []taskcost.Span) time.Time {
	var earliest time.Time
	for _, span := range spans {
		if !span.Start.IsZero() && (earliest.IsZero() || span.Start.Before(earliest)) {
			earliest = span.Start
		}
	}
	return earliest
}

// ProjectTaskActivity builds a bounded, privacy-safe report of live active
// tasks and recent historical tasks with attributed tokens, USD, and duration.
func (s Snapshot) ProjectTaskActivity(cfg Config, fresh Freshness, now time.Time, opts TaskActivityOptions) (TaskActivityReport, error) {
	opts, err := normalizeTaskActivityOptions(opts)
	if err != nil {
		return TaskActivityReport{}, err
	}
	observed := s.SourceObservedAt(fresh)
	if observed.IsZero() {
		return TaskActivityReport{}, errors.New("no published snapshot")
	}
	if err := s.EvidenceError(); err != nil {
		return TaskActivityReport{}, err
	}
	s = s.publicPictureView()
	windowSince := observed.Add(-opts.Since).UTC()
	windowUntil := observed.UTC()

	model := s.ProjectFresh(cfg, now, "", fresh)
	report := TaskActivityReport{
		Schema:             TasksSchema,
		GeneratedAt:        now.UTC(),
		PublishedAt:        s.PublishedAt.UTC(),
		SnapshotAgeSeconds: max(0, now.Sub(observed).Seconds()),
		Stale:              model.Stale,
		Window: TaskActivityWindow{
			Duration: opts.Since.String(),
			Since:    windowSince,
			Until:    windowUntil,
		},
		Coverage: TaskActivityCoverage{
			UsageComplete: s.modelCostHistory != nil && !s.modelCostHistoryPartial,
			BeadsPresent:  beadsSourcePresent(model),
		},
		Active:  []ActiveTaskActivity{},
		History: []HistoryTaskActivity{},
	}
	if taskProjectIDPattern.MatchString(s.ProjectID) {
		report.Project = s.ProjectID
	}

	// Build AMQ ModelHistory for the window with exact settled task costs.
	mh, err := s.modelHistoryEvents(windowSince, windowUntil)
	if err != nil {
		return TaskActivityReport{}, err
	}
	mh.Tasks, mh.Findings, mh.reviewCycles = s.projectAttributedEvents(mh.events, mh.Report.Window, mh.Report.Window.Covered, s.publishedAttribution())
	mh.attachModelTaskCosts(s)
	report.Coverage.HistoryComplete = mh.Report.Window.Covered

	index := newModelCostEventIndex(s.Messages)
	resolver := newTaskSeatResolver(s, model, index)
	intervalCache := modelCostIntervalCache{}

	// Pre-sort attached usage rows per SessionRef once.
	sortedRows := make(map[usage.SessionRef][]edge.HistoryLine, len(s.modelCostHistory))
	for ref, lines := range s.modelCostHistory {
		if len(lines) == 0 {
			continue
		}
		cp := slices.Clone(lines)
		sort.SliceStable(cp, func(i, j int) bool { return cp[i].At.Before(cp[j].At) })
		sortedRows[ref] = cp
	}

	// Index active & historical cards per seat for concurrency/exclusivity checks.
	seatCards := map[usage.RosterKey][]seatCardEntry{}
	type rawActiveCard struct {
		card  Card
		colID Column
		stage string
	}
	var activeCards []rawActiveCard
	for _, col := range model.Columns {
		if col.ID != ColumnInFlight && col.ID != ColumnBlocked && col.ID != ColumnWaiting {
			continue
		}
		for _, card := range col.Cards {
			if card.Cancelled || card.Historical {
				continue
			}
			stage := activeCardStage(card, col.ID)
			activeCards = append(activeCards, rawActiveCard{card: card, colID: col.ID, stage: stage})
			if seat, ok, _ := resolver.singleAgentSeat(card.Owners); ok {
				start := cardStartedAt(card)
				if openStart := earliestOpenEventStart(index, resolver, seat, cardTaskLookupID(card), observed); !openStart.IsZero() {
					start = openStart
				}
				seatCards[seat] = append(seatCards[seat], seatCardEntry{
					id:       card.ID,
					beadID:   cardBeadID(card),
					active:   true,
					working:  isWorkingStage(stage),
					start:    start,
					hasStart: !start.IsZero(),
				})
			}
		}
	}
	for _, card := range model.Historical {
		if seat, ok, _ := resolver.singleAgentSeat(card.Owners); ok {
			start := cardStartedAt(card)
			end := cardCompletedAt(card)
			seatCards[seat] = append(seatCards[seat], seatCardEntry{
				id:       card.ID,
				beadID:   cardBeadID(card),
				active:   false,
				start:    start,
				end:      end,
				hasStart: !start.IsZero(),
				hasEnd:   !end.IsZero(),
			})
		}
	}

	usageAttached := s.modelCostHistory != nil

	// 1. Project active tasks.
	for _, ac := range activeCards {
		card := ac.card
		beadID := cardBeadID(card)
		lookupID := cardTaskLookupID(card)
		owners := publicTaskOwners(card.Owners)
		item := ActiveTaskActivity{
			CardID:      publicTaskCardID(card.ID),
			BeadID:      beadID,
			Title:       sanitizeTaskTitle(card.Title),
			Stage:       ac.stage,
			Owners:      owners,
			InFlight:    true,
			TokenStatus: taskcost.TokenStatusUnavailable,
			CostStatus:  taskcost.StatusUnavailable,
		}
		seat, seatOK, seatReason := resolver.singleAgentSeat(card.Owners)
		if seatOK {
			item.Model = resolver.modelForSeat(seat, observed)
		}

		// Determine start time (AMQ event open/earliest span > bead started_at > card.StageSince).
		var amqSeatKey modelCostSeatKey
		var hasAMQSeat bool
		var amqOpen taskcost.OpenInterval
		var hasAMQOpen bool
		var amqClosed taskcost.IntervalResult
		if seatOK {
			for _, sk := range resolver.seatKeysByKey[seat] {
				if openIv, ok := taskcost.OpenIntervalsByTask(index.events[sk], observed)[lookupID]; ok {
					amqSeatKey = sk
					hasAMQSeat = true
					amqOpen = openIv
					hasAMQOpen = true
					amqClosed = intervalCache.forTask(index, sk, lookupID)
					break
				}
			}
		}

		start := cardStartedAt(card)
		if hasAMQOpen {
			if earliest := earliestEventSpanStart(amqClosed.Spans); !earliest.IsZero() && earliest.Before(amqOpen.Span.Start) {
				start = earliest.UTC()
			} else {
				start = amqOpen.Span.Start.UTC()
			}
		}
		if !start.IsZero() {
			t := start.UTC()
			item.StartedAt = &t
			elapsed := max(0, observed.Sub(t).Seconds())
			item.ElapsedSeconds = &elapsed
		}

		// Attribute live tokens & USD only when seat exclusivity is proven.
		switch {
		case !seatOK:
			item.Reason = seatReason
		case start.IsZero():
			item.Reason = modelCostReasonStartUnknown
		case !isWorkingStage(ac.stage) && !hasAMQOpen:
			// Blocked or waiting task without an open AMQ work interval is not
			// actively consuming exclusive seat work right now.
			item.Reason = taskcost.ReasonNoRows
		default:
			openSpan := taskcost.Span{Start: start, End: observed}
			if hasAMQOpen {
				openSpan = amqOpen.Span
			}
			exclusive := seatSpanExclusive(seat, card.ID, beadID, openSpan, seatCards, index, resolver, observed)
			if hasAMQOpen {
				exclusive = exclusive && amqOpen.Exclusive && amqOpen.Valid && !index.isBad(modelCostTaskKey{root: amqSeatKey.root, id: lookupID}, amqSeatKey)
			}
			item.Exclusive = exclusive
			if !exclusive {
				item.Reason = taskcost.ReasonNotExclusive
				break
			}
			if !usageAttached {
				if s.modelCostHistoryPartial {
					item.Reason = modelCostReasonHistoryPartial
				} else {
					item.Reason = taskActivityReasonUsageUnavailable
				}
				break
			}
			var parts []taskcost.TaskCostResult
			if hasAMQSeat {
				for i, closedSpan := range amqClosed.Spans {
					if i < len(amqClosed.Exclusive) && amqClosed.Exclusive[i] {
						parts = append(parts, seatSpanCost(seat, closedSpan, resolver.refsBySeat[seat], sortedRows, false))
					}
				}
			}
			parts = append(parts, seatSpanCost(seat, openSpan, resolver.refsBySeat[seat], sortedRows, true))
			combined := combineModelCostIntervals(parts)
			if s.modelCostHistoryPartial {
				combined = modelTaskCostWithPartialHistory(combined)
			}
			item.Tokens = combined.Tokens
			item.USD = combined.USD
			item.CostKind = combined.CostKind
			item.TokenStatus = combined.TokenStatus
			item.CostStatus = combined.Status
			item.Reason = combined.Reason
		}
		report.Active = append(report.Active, item)
	}

	// 2. Index ModelHistory tasks in the window for joining and standalone AMQ tasks.
	mhByTask := map[string]ModelTask{}
	mhOrder := make([]string, 0, len(mh.Tasks))
	for _, mt := range mh.Tasks {
		completed := modelTaskCompletedAt(mt)
		if completed.IsZero() || completed.Before(windowSince) || completed.After(windowUntil) {
			continue
		}
		if _, exists := mhByTask[mt.Task]; !exists {
			mhByTask[mt.Task] = mt
			mhOrder = append(mhOrder, mt.Task)
		}
	}
	consumedMH := map[string]bool{}

	// 3. Project historical board cards in [windowSince, windowUntil].
	for _, card := range model.Historical {
		completed := cardCompletedAt(card)
		if completed.IsZero() || completed.Before(windowSince) || completed.After(windowUntil) {
			continue
		}
		beadID := cardBeadID(card)
		lookupID := cardTaskLookupID(card)
		if mt, matched := matchModelTask(mhByTask, beadID, card.ID); matched {
			consumedMH[mt.Task] = true
			report.History = append(report.History, historyFromModelTask(mt, &card, index, intervalCache, resolver, usageAttached, s.modelCostHistoryPartial))
			continue
		}
		owners := publicTaskOwners(card.Owners)
		item := HistoryTaskActivity{
			CardID:      publicTaskCardID(card.ID),
			BeadID:      beadID,
			Title:       sanitizeTaskTitle(card.Title),
			Outcome:     cardOutcome(card),
			Owners:      owners,
			CompletedAt: completed.UTC(),
			TokenStatus: taskcost.TokenStatusUnavailable,
			CostStatus:  taskcost.StatusUnavailable,
		}
		seat, seatOK, seatReason := resolver.singleAgentSeat(card.Owners)
		if seatOK {
			item.Model = resolver.modelForSeat(seat, completed)
		}

		// Prefer AMQ event intervals if present for this card; else fall back
		// to the bead's [started_at, completed_at) span with strict exclusivity.
		var amqSeatKey modelCostSeatKey
		var amqIntervals taskcost.IntervalResult
		hasAMQSpans := false
		if seatOK {
			for _, sk := range resolver.seatKeysByKey[seat] {
				iv := intervalCache.forTask(index, sk, lookupID)
				if len(iv.Spans) > 0 {
					amqSeatKey = sk
					amqIntervals = iv
					hasAMQSpans = true
					break
				}
			}
		}

		start := cardStartedAt(card)
		if hasAMQSpans {
			if earliest := earliestEventSpanStart(amqIntervals.Spans); !earliest.IsZero() {
				start = earliest.UTC()
			}
		}
		if !start.IsZero() {
			t := start.UTC()
			item.StartedAt = &t
			if !completed.Before(t) {
				wall := completed.Sub(t).Seconds()
				item.WallSeconds = &wall
			}
		}

		switch {
		case !seatOK:
			item.Reason = seatReason
		case hasAMQSpans:
			allExcl := amqIntervals.Valid && !index.isBad(modelCostTaskKey{root: amqSeatKey.root, id: lookupID}, amqSeatKey)
			var activeSecs float64
			for i, span := range amqIntervals.Spans {
				activeSecs += span.End.Sub(span.Start).Seconds()
				if i >= len(amqIntervals.Exclusive) || !amqIntervals.Exclusive[i] {
					allExcl = false
				}
			}
			if activeSecs > 0 {
				item.ActiveSeconds = &activeSecs
			}
			item.Exclusive = allExcl
			if !allExcl {
				item.Reason = taskcost.ReasonNotExclusive
				break
			}
			if !usageAttached {
				if s.modelCostHistoryPartial {
					item.Reason = modelCostReasonHistoryPartial
				} else {
					item.Reason = taskActivityReasonUsageUnavailable
				}
				break
			}
			parts := make([]taskcost.TaskCostResult, 0, len(amqIntervals.Spans))
			for _, span := range amqIntervals.Spans {
				parts = append(parts, seatSpanCost(seat, span, resolver.refsBySeat[seat], sortedRows, false))
			}
			combined := combineModelCostIntervals(parts)
			if s.modelCostHistoryPartial {
				combined = modelTaskCostWithPartialHistory(combined)
			}
			item.Tokens = combined.Tokens
			item.USD = combined.USD
			item.CostKind = combined.CostKind
			item.TokenStatus = combined.TokenStatus
			item.CostStatus = combined.Status
			item.Reason = combined.Reason
		case start.IsZero():
			item.Reason = modelCostReasonStartUnknown
		case !start.Before(completed):
			item.Reason = taskcost.ReasonNoRows
		default:
			span := taskcost.Span{Start: start, End: completed}
			exclusive := seatSpanExclusive(seat, card.ID, beadID, span, seatCards, index, resolver, observed)
			item.Exclusive = exclusive
			if !exclusive {
				item.Reason = taskcost.ReasonNotExclusive
				break
			}
			if !usageAttached {
				if s.modelCostHistoryPartial {
					item.Reason = modelCostReasonHistoryPartial
				} else {
					item.Reason = taskActivityReasonUsageUnavailable
				}
				break
			}
			combined := seatSpanCost(seat, span, resolver.refsBySeat[seat], sortedRows, false)
			if s.modelCostHistoryPartial {
				combined = modelTaskCostWithPartialHistory(combined)
			}
			item.Tokens = combined.Tokens
			item.USD = combined.USD
			item.CostKind = combined.CostKind
			item.TokenStatus = combined.TokenStatus
			item.CostStatus = combined.Status
			item.Reason = combined.Reason
		}
		report.History = append(report.History, item)
	}

	// 4. Append non-Beads / standalone AMQ ModelHistory tasks not already covered by a card.
	for _, taskID := range mhOrder {
		if consumedMH[taskID] {
			continue
		}
		mt := mhByTask[taskID]
		report.History = append(report.History, historyFromModelTask(mt, nil, index, intervalCache, resolver, usageAttached, s.modelCostHistoryPartial))
	}

	// 5. Sort & bound Active (working stages first, newest started_at first, card_id tie-break).
	sort.Slice(report.Active, func(i, j int) bool {
		a, b := report.Active[i], report.Active[j]
		wa, wb := isWorkingStage(a.Stage), isWorkingStage(b.Stage)
		if wa != wb {
			return wa
		}
		switch {
		case a.StartedAt != nil && b.StartedAt != nil && !a.StartedAt.Equal(*b.StartedAt):
			return a.StartedAt.After(*b.StartedAt)
		case a.StartedAt != nil && b.StartedAt == nil:
			return true
		case a.StartedAt == nil && b.StartedAt != nil:
			return false
		default:
			return a.CardID < b.CardID
		}
	})
	report.Coverage.ActiveTotal = len(report.Active)
	if len(report.Active) > MaxActiveTasks {
		report.Active = report.Active[:MaxActiveTasks]
		report.Coverage.ActiveTruncated = true
	}

	// 6. Sort & bound History (newest-first by CompletedAt, card_id tie-break).
	sort.Slice(report.History, func(i, j int) bool {
		a, b := report.History[i], report.History[j]
		if !a.CompletedAt.Equal(b.CompletedAt) {
			return a.CompletedAt.After(b.CompletedAt)
		}
		return a.CardID < b.CardID
	})
	report.Coverage.HistoryTotal = len(report.History)
	if len(report.History) > opts.Limit {
		report.History = report.History[:opts.Limit]
		report.Coverage.HistoryTruncated = true
	}
	return report, nil
}

func beadsSourcePresent(model Model) bool {
	for _, src := range model.Sources {
		if src.Name == "beads" && !src.HomeAbsent && !src.ReadFailed && src.Status == StatusOK {
			return true
		}
	}
	return false
}

func seatSpanCost(seat usage.RosterKey, span taskcost.Span, refs []usage.SessionRef, rows map[usage.SessionRef][]edge.HistoryLine, inFlight bool) taskcost.TaskCostResult {
	result := taskcost.TaskCostResult{
		Status:      taskcost.StatusUnavailable,
		Reason:      taskcost.ReasonNoRows,
		TokenStatus: taskcost.TokenStatusUnavailable,
		InFlight:    inFlight,
	}
	if seat.Handle == "" || span.Start.IsZero() || !span.Start.Before(span.End) {
		return result
	}
	result.DurationSeconds = span.End.Sub(span.Start).Seconds()
	for _, ref := range refs {
		var part taskcost.TaskCostResult
		if inFlight {
			part = taskcost.SortedOpenTaskCost(rows[ref], ref.ID, span.Start, span.End)
		} else {
			part = taskcost.SortedTaskCost(rows[ref], ref.ID, span.Start, span.End)
		}
		if part.AcceptedRows == 0 {
			continue
		}
		result.AcceptedRows += part.AcceptedRows
		result.PricedRows += part.PricedRows
		result.TokenRows += part.TokenRows
		if part.Tokens != nil {
			result.Tokens = taskcost.AddTokenUsagePtr(result.Tokens, part.Tokens)
		}
		if part.USD != nil {
			if result.USD == nil {
				zero := 0.0
				result.USD = &zero
			}
			*result.USD += *part.USD
		}
		result.Reason = mergeModelCostReason(result.Reason, part.Reason)
		result.CostKind = mergeModelCostKind(result.CostKind, part.CostKind)
	}
	if result.AcceptedRows == 0 {
		return result
	}
	result.TokenStatus = taskcost.TokenCoverageStatus(result.TokenRows, result.AcceptedRows)
	if inFlight && result.TokenStatus == taskcost.TokenStatusOK {
		result.TokenStatus = taskcost.TokenStatusPartial
	}
	if result.PricedRows == 0 {
		result.Status = taskcost.StatusUnavailable
		result.Reason = taskcost.ReasonUnpricedRows
		return result
	}
	if result.PricedRows == result.AcceptedRows {
		if inFlight {
			result.Status = taskcost.StatusPartial
			result.Reason = taskcost.ReasonInFlight
		} else {
			result.Status = taskcost.StatusOK
			result.Reason = ""
		}
	} else {
		result.Status = taskcost.StatusPartial
		result.Reason = taskcost.ReasonUnpricedRows
	}
	return result
}

func modelTaskCompletedAt(mt ModelTask) time.Time {
	if mt.SettledAt != nil && !mt.SettledAt.IsZero() {
		return mt.SettledAt.UTC()
	}
	if mt.DeliveredAt != nil && !mt.DeliveredAt.IsZero() {
		return mt.DeliveredAt.UTC()
	}
	return time.Time{}
}

func matchModelTask(mhByTask map[string]ModelTask, beadID, cardID string) (ModelTask, bool) {
	if beadID != "" {
		if mt, ok := mhByTask[beadID]; ok {
			return mt, true
		}
	}
	if mt, ok := mhByTask[cardID]; ok {
		return mt, true
	}
	return ModelTask{}, false
}

func historyFromModelTask(mt ModelTask, card *Card, index modelCostEventIndex, intervals modelCostIntervalCache, resolver taskSeatResolver, usageAttached, usagePartial bool) HistoryTaskActivity {
	completed := modelTaskCompletedAt(mt)
	if completed.IsZero() && card != nil {
		completed = cardCompletedAt(*card)
	}
	cardID := publicTaskCardID(mt.Task)
	beadID := ""
	title := sanitizeTaskTitle(mt.Task)
	var owners []TaskOwner
	if card != nil {
		cardID = publicTaskCardID(card.ID)
		beadID = cardBeadID(*card)
		if t := sanitizeTaskTitle(card.Title); t != "" {
			title = t
		}
		owners = publicTaskOwners(card.Owners)
	}
	if len(owners) == 0 && mt.Seat != "" && fsq.ValidateHandle(mt.Seat) == nil && safeTaskID(mt.Seat) {
		session := ""
		if mt.key.session != "" && safeTaskID(mt.key.session) {
			session = mt.key.session
		}
		owners = []TaskOwner{{Session: session, Handle: mt.Seat, Kind: "agent"}}
	}
	if owners == nil {
		owners = []TaskOwner{}
	}
	outcome := "delivered"
	if mt.FinalVerdict != nil && *mt.FinalVerdict != "" {
		outcome = *mt.FinalVerdict
	}
	modelName := ""
	if ModelAttributionUsable(mt.Model, mt.ModelStatus) && safeTaskModel(mt.Model) {
		modelName = mt.Model
	} else if mt.Seat != "" {
		rk := usage.RosterKey{Session: mt.key.session, Handle: mt.Seat}
		modelName = resolver.modelForSeat(rk, completed)
	}

	var start time.Time
	exclusive := false
	taskKey := modelCostTaskKey{root: mt.seatRoot, id: mt.Task}
	if worker, found := index.seatInTask(taskKey, mt.Seat); found {
		iv := intervals.forTask(index, worker, mt.Task)
		if earliest := earliestEventSpanStart(iv.Spans); !earliest.IsZero() {
			start = earliest.UTC()
		}
		if len(iv.Spans) > 0 && iv.Valid && !index.isBad(taskKey, worker) {
			exclusive = true
			for _, ex := range iv.Exclusive {
				if !ex {
					exclusive = false
					break
				}
			}
		}
	}
	if start.IsZero() && card != nil {
		start = cardStartedAt(*card)
	}

	item := HistoryTaskActivity{
		CardID:        cardID,
		BeadID:        beadID,
		Title:         title,
		Outcome:       outcome,
		Owners:        owners,
		Model:         modelName,
		CompletedAt:   completed.UTC(),
		ActiveSeconds: mt.Cost.ActiveSeconds,
		Exclusive:     exclusive,
		Tokens:        mt.Cost.Tokens,
		USD:           mt.Cost.USD,
		CostKind:      mt.Cost.CostKind,
		TokenStatus:   mt.Cost.TokenStatus,
		CostStatus:    mt.Cost.Status,
		Reason:        mt.Cost.Reason,
	}
	if item.TokenStatus == "" {
		item.TokenStatus = taskcost.TokenStatusUnavailable
	}
	if item.CostStatus == "" {
		item.CostStatus = taskcost.StatusUnavailable
	}
	if !usageAttached && item.CostStatus == taskcost.StatusUnavailable && item.TokenStatus == taskcost.TokenStatusUnavailable && item.Reason == "" {
		if usagePartial {
			item.Reason = modelCostReasonHistoryPartial
		} else {
			item.Reason = taskActivityReasonUsageUnavailable
		}
	}
	if !start.IsZero() {
		t := start.UTC()
		item.StartedAt = &t
		if !completed.Before(t) {
			wall := completed.Sub(t).Seconds()
			item.WallSeconds = &wall
		}
	}
	return item
}
