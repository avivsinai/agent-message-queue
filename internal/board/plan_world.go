package board

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const planHistoryLimit = 10000

// PlanWorld reduces the already acquired board evidence to the planner input.
// It starts no source read: history and activity come from this snapshot.
func (s Snapshot) PlanWorld(cfg Config, fresh Freshness) (plan.World, error) {
	project, err := fsq.StableTreeIdentity(s.BaseRoot)
	if err != nil {
		return plan.World{}, fmt.Errorf("plan project identity: %w", err)
	}
	at := fresh.At
	if at.IsZero() {
		at = s.PublishedAt
	}
	projection, err := prepareTaskActivityProjection(s, cfg, fresh, at, TaskActivityOptions{}, planProjection)
	if err != nil {
		return plan.World{}, err
	}
	model := projection.plan.model
	activity, err := projection.projectHistory(s.modelCostHistory, s.modelCostHistoryPartial, planHistoryLimit, false)
	if err != nil {
		return plan.World{}, err
	}
	seats := planSeats(s, model.Stations)
	world := plan.World{
		Project: project, Host: s.HostID, Now: at.UTC(), Generation: s.Generation,
		Items: []plan.Item{}, Seats: seats, Accounts: planAccounts(s.Usage, at),
		Machines: planMachines(s.HostID, fresh.Machine, at),
		Releases: planReleases(s, cfg, at),
		// The plan projection does not rebuild the page inbox. Keep its owner
		// question count unknown rather than printing a false zero.
		Owner:   plan.OwnerState{},
		History: []plan.HistoryRow{},
	}
	items, reviews := planItems(s, projection.plan, activity, seats, at)
	world.Items = items
	world.History = planHistory(s, model, activity, reviews, seats, at)
	applyPlanParkStates(world, s)
	return world, nil
}

func planThreadEntry(message Message) thread.Entry {
	created, _ := time.Parse(time.RFC3339Nano, message.Created)
	return thread.Entry{
		ID: message.ID, Thread: message.Thread, Kind: message.Kind, From: message.From, To: message.To,
		Labels: message.Labels, Refs: message.Refs, Context: message.Context,
		ContextError: message.ContextError, Created: message.Created, RawTime: created,
	}
}

func applyPlanParkStates(world plan.World, s Snapshot) {
	events := map[string][]thread.Entry{}
	for _, message := range s.Messages {
		item, present, err := format.ParseTaskRef(message.Context)
		if message.Context["event"] == format.DispatchParkEvent {
			item, _ = message.Context["task"].(string)
		} else if message.Kind != format.KindTodo || err != nil || !present {
			continue
		}
		if !boardcontract.IsBeadID(item) || message.Thread != format.DispatchThreadID(item) {
			continue
		}
		events[item] = append(events[item], planThreadEntry(message))
	}
	for index := range world.Items {
		item := &world.Items[index]
		entries := events[item.ID]
		if len(entries) == 0 {
			continue
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].RawTime.Equal(entries[j].RawTime) {
				return entries[i].ID < entries[j].ID
			}
			return entries[i].RawTime.Before(entries[j].RawTime)
		})
		state := boardcontract.ReduceDispatchPark(entries, item.ID)
		if !state.Parked || state.Invalid || item.Stage != plan.Building {
			continue
		}
		item.Stage = plan.Parked
		item.Parked = true
		item.ParkedSince = state.Since
		item.ParkedReason = state.Reason
	}
}

func planCards(model Model) []Card {
	indexed := model.FlowCards()
	out := make([]Card, 0, len(indexed))
	for _, card := range indexed {
		out = append(out, card)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

type planReviewRequest struct {
	item     string
	reviewer string
	opened   time.Time
}

type planHandoverProjection struct {
	requests map[string][]planReviewRequest
	held     map[string]bool
}

// planReviewHandovers retains current builder handovers after non-verdict
// responses close their obligations. All current-head readers remain visible;
// malformed evidence and a repair from any reader hold the builder instead.
func planReviewHandovers(s Snapshot, model Model, cards []Card, identity planSeatIdentity, itemIDs map[string]string) planHandoverProjection {
	requestsByID := map[string]Request{}
	for _, list := range [][]Request{model.Requests.Recent, model.Requests.Older, model.Requests.Undated} {
		for _, request := range list {
			if request.Message.Kind == format.KindReviewRequest {
				requestsByID[request.Message.ID] = request
			}
		}
	}
	evidence := map[string][]thread.Entry{}
	requestCards := map[string][]string{}
	for _, message := range s.Messages {
		entry := planThreadEntry(message)
		switch message.Kind {
		case format.KindTodo:
			item, present, err := format.ParseTaskRef(message.Context)
			if err == nil && present && itemIDs[item] != "" && message.Thread == format.DispatchThreadID(item) {
				evidence[item] = append(evidence[item], entry)
			}
		case format.KindReviewRequest:
			prRef, _ := parseHandoffPullRequestRef(message.Context)
			ask := openWorkAsk{taskRef: taskRefFromContext(message.Context)}
			for _, card := range cards {
				if planAskMatchesCard(ask, card, prRef) {
					evidence[card.ID] = append(evidence[card.ID], entry)
					requestCards[message.ID] = append(requestCards[message.ID], card.ID)
				}
			}
		}
	}
	for _, message := range s.Messages {
		if message.Kind != format.KindReviewResponse {
			continue
		}
		for _, ref := range message.Refs {
			for _, cardID := range requestCards[ref] {
				evidence[cardID] = append(evidence[cardID], planThreadEntry(message))
			}
		}
	}
	projection := planHandoverProjection{requests: map[string][]planReviewRequest{}, held: map[string]bool{}}
	for cardID, entries := range evidence {
		for i := range entries {
			if entries[i].Kind != format.KindTodo && entries[i].Kind != format.KindReviewRequest {
				continue
			}
			context := make(map[string]any, len(entries[i].Context)+1)
			for key, value := range entries[i].Context {
				context[key] = value
			}
			context[format.TaskRefKey] = cardID
			entries[i].Context = context
			if entries[i].Kind == format.KindTodo {
				entries[i].Thread = format.DispatchThreadID(cardID)
			}
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].RawTime.Equal(entries[j].RawTime) {
				return entries[i].ID < entries[j].ID
			}
			return entries[i].RawTime.Before(entries[j].RawTime)
		})
		handover := boardcontract.ReduceReviewHandover(entries, cardID)
		if handover.Repair || handover.Invalid {
			projection.held[cardID] = true
		}
		if !handover.HandedOver {
			continue
		}
		builder := ""
		for _, card := range cards {
			if card.ID != cardID {
				continue
			}
			for _, owner := range card.Owners {
				if owner.Kind == OwnerAgent {
					builder, _ = identity.workID(owner.Session, owner.Handle)
					break
				}
			}
		}
		if builder == "" {
			continue
		}
		reviewers := map[string]bool{}
		var pending []planReviewRequest
		valid := true
		for _, requestID := range handover.RequestIDs {
			request, ok := requestsByID[requestID]
			if !ok || request.Sender == nil || identity.id(request.Sender.Session, request.Sender.Handle) != builder {
				valid = false
				break
			}
			opened, _ := messageTime(request.Message)
			for _, recipient := range request.Recipients {
				reviewer := identity.id(recipient.Session, recipient.Handle)
				if reviewer == "" || reviewers[reviewer] {
					continue
				}
				reviewers[reviewer] = true
				pending = append(pending, planReviewRequest{item: itemIDs[cardID], reviewer: reviewer, opened: opened})
			}
		}
		if valid {
			projection.requests[cardID] = pending
		}
	}
	return projection
}

func planItems(s Snapshot, projection *taskActivityPlan, activity TaskActivityReport, seats []plan.Seat, now time.Time) ([]plan.Item, map[string][]planReviewRequest) {
	model := projection.model
	host := s.HostID
	identity := newPlanSeatIdentity(host, seats)
	cards := planCards(model)
	itemIDs := planItemIDs(cards)
	active := make(map[string]ActiveTaskActivity, len(activity.Active))
	for _, row := range activity.Active {
		active[row.CardID] = row
	}
	started := make(map[string]bool, len(activity.History))
	for _, row := range activity.History {
		started[row.CardID], started[row.BeadID] = true, true
	}
	for _, events := range projection.index.events {
		for _, event := range events {
			started[event.ID] = true
		}
	}
	requests := map[string][]planReviewRequest{}
	for _, ask := range model.openWork {
		if ask.Kind != "review_request" || ask.Owner.Handle == "" {
			continue
		}
		prRef, _ := parseHandoffPullRequestRef(s.messageEnvelope(ask.Key).Context)
		for _, card := range cards {
			if !planAskMatchesCard(ask, card, prRef) {
				continue
			}
			reviewer := identity.id(ask.Owner.Session, ask.Owner.Handle)
			if reviewer == "" {
				continue
			}
			requests[card.ID] = append(requests[card.ID], planReviewRequest{
				item: itemIDs[card.ID], reviewer: reviewer, opened: ask.Opened,
			})
		}
	}
	handover := planReviewHandovers(s, model, cards, identity, itemIDs)
	for cardID := range handover.held {
		delete(requests, cardID)
	}
	handedOver := handover.requests
	for cardID, handover := range handedOver {
		for _, request := range handover {
			if !slices.ContainsFunc(requests[cardID], func(existing planReviewRequest) bool { return existing.reviewer == request.reviewer }) {
				requests[cardID] = append(requests[cardID], request)
			}
		}
	}
	cardByTask := map[string]string{}
	for _, card := range cards {
		for _, id := range planCardTaskIDs(card) {
			cardByTask[id] = itemIDs[card.ID]
		}
	}
	items := make([]plan.Item, 0, len(cards))
	for _, card := range cards {
		stage, blocked, owner := planCardStage(card)
		if stage == "" {
			continue
		}
		if stage == plan.Building && len(handedOver[card.ID]) > 0 {
			stage = plan.Review
		}
		approved := card.Stage == StageInReview && stage == plan.Merge
		if approved {
			// Collect every requested and active reader before an approval can
			// promote the card to merge work.
			stage = plan.Review
		}
		authors := planCardAuthors(card, identity)
		item := plan.Item{
			ID: itemIDs[card.ID], Title: card.Title, Stage: stage,
			OpenedAt: card.OpenedAt,
			Class:    plan.SizeUnknown, Priority: plan.PriorityUnknown,
			NeedsOwner: owner, OwnerGate: owner && planCardOneWay(card),
			Reviews: 1,
		}
		if priority, known := recordedPriority(card); known {
			item.Priority = plan.Priority(priority)
		}
		item.Authors = authors
		knownPerson := slices.ContainsFunc(card.Owners, func(owner Owner) bool {
			return owner.Kind == OwnerHuman || owner.Kind == OwnerContributor
		})
		item.AuthorUnknown = len(authors) == 0 && !knownPerson
		if item.OpenedAt.IsZero() {
			item.OpenedAt = openedAt(cardMembers(card))
		}
		for _, owner := range card.Owners {
			if owner.Kind != OwnerAgent {
				continue
			}
			holder, agent := identity.workID(owner.Session, owner.Handle)
			item.Holder = holder
			item.HolderUnknown = holder == "" && agent && (stage == plan.Building || stage == plan.Review || stage == plan.Rework)
			if stage == plan.Ready {
				item.Assignee, item.AssigneeName = holder, owner.Handle
				if item.Assignee == "" {
					item.Assignee = identity.id(owner.Session, owner.Handle)
				}
			}
			break
		}
		if stage == plan.Rework {
			for _, owner := range card.Owners {
				if owner.Kind == OwnerContributor || owner.Kind == OwnerUnmapped {
					item.ExternalAuthor = clean(owner.Display)
					if item.ExternalAuthor == "" {
						item.ExternalAuthor = clean(owner.Handle)
					}
					break
				}
			}
		}
		for _, evidence := range card.itemsEvidence("open_blocker") {
			id := evidence.Value
			if mapped := cardByTask[id]; mapped != "" {
				id = mapped
			}
			item.Blockers = append(item.Blockers, id)
		}
		if blocked && len(item.Blockers) == 0 && !owner {
			// A blocked card without a resolved blocker is not ready work. The
			// unknown ID keeps that fact explicit without inventing a blocker.
			item.Blockers = []string{"unknown:" + item.ID}
		}
		row, working := active[card.ID]
		if stage == plan.Ready && !working && len(item.Blockers) == 0 && len(requests[card.ID]) == 0 &&
			!started[card.ID] && !started[item.ID] && planNeverStarted(card) {
			item.ReadySince = (Station{}).readySince(card)
		}
		for _, verdict := range card.ReviewVerdicts {
			if !verdict.Historical {
				if id := identity.id(verdict.Seat.Session, verdict.Seat.Handle); id != "" {
					item.Read = append(item.Read, id)
				}
			}
		}
		if working && (stage == plan.Building || stage == plan.Rework || stage == plan.Review) {
			for _, seat := range row.Owners {
				if seat.Kind != "agent" {
					continue
				}
				id, agent := identity.workID(seat.Session, seat.Handle)
				// An assignee is the builder, not a reader. In review only a
				// non-author's recorded activity is reader evidence; in rework
				// only an author's recorded activity is repair evidence.
				author := slices.Contains(item.Authors, id) || id != "" && item.Holder == id
				working := stage == plan.Building || stage == plan.Review && !author || stage == plan.Rework && author
				if id != "" && working {
					item.Working = append(item.Working, id)
				} else if agent && working {
					item.HolderUnknown = true
				}
			}
		}
		required := map[string]bool{}
		for _, id := range item.Read {
			required[id] = true
		}
		for _, request := range requests[card.ID] {
			required[request.reviewer] = true
			item.Asked = append(item.Asked, request.reviewer)
		}
		if stage == plan.Review {
			for _, id := range item.Working {
				required[id] = true
			}
			item.Reviews = max(1, len(required))
			outstanding := false
			for _, id := range append(slices.Clone(item.Asked), item.Working...) {
				if !slices.Contains(item.Read, id) {
					outstanding = true
					break
				}
			}
			if approved && !outstanding {
				item.Stage = plan.Merge
			}
		}
		planEventTimes(&item, card, requests[card.ID], row, now)
		item.Authors = sortedStrings(item.Authors)
		item.Blockers = sortedStrings(item.Blockers)
		item.Read = sortedStrings(item.Read)
		item.Asked = sortedStrings(item.Asked)
		item.Working = sortedStrings(item.Working)
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items, requests
}

// itemsEvidence returns only this card's typed evidence values.
func (c Card) itemsEvidence(field string) []Evidence {
	var out []Evidence
	for _, item := range c.Items {
		for _, evidence := range item.Evidence {
			if evidence.Field == field {
				out = append(out, evidence)
			}
		}
	}
	return out
}

func planCardStage(card Card) (plan.Stage, bool, bool) {
	if card.Cancelled || card.Historical || card.Stage == StageShipped || isEpicCard(card) {
		return "", false, false
	}
	owner := planCardNeedsOwner(card)
	negative := slices.ContainsFunc(cardMembers(card), func(item Item) bool {
		return slices.Contains(forgeStateWords(item), "changes requested")
	}) || slices.ContainsFunc(card.ReviewVerdicts, func(verdict ReviewVerdict) bool {
		return !verdict.Historical && !planVerdictPass(verdict.Verdict)
	})
	positive := slices.ContainsFunc(cardMembers(card), func(item Item) bool {
		return slices.Contains(forgeStateWords(item), "approved")
	}) || slices.ContainsFunc(card.ReviewVerdicts, func(verdict ReviewVerdict) bool {
		return !verdict.Historical && planVerdictPass(verdict.Verdict)
	})
	if owner {
		return plan.Owner, false, true
	}
	switch card.Stage {
	case StageInProgress:
		return plan.Building, false, owner
	case StageInReview:
		if negative {
			return plan.Rework, false, owner
		}
		if positive {
			return plan.Merge, false, owner
		}
		return plan.Review, false, owner
	case StageBlocked:
		return plan.Ready, true, owner
	case StageBacklog:
		return plan.Backlog, false, owner
	case StageReady:
		return plan.Ready, false, owner
	}
	return "", false, false
}

func planCardNeedsOwner(card Card) bool {
	if slices.Contains(card.Flags, FlagNeedsYou) || slices.ContainsFunc(card.Items, needsHuman) {
		return true
	}
	for _, item := range card.Items {
		if item.Ref.Kind != RefBead || item.State == StateDone {
			continue
		}
		if card.Stage == StageReady && item.State == StateQueued && item.Owner.Kind == OwnerHuman {
			return true
		}
		for _, evidence := range item.Evidence {
			if evidence.Field == "issue_type" && evidence.Value == "decision" {
				return true
			}
		}
	}
	return false
}

func planCardOneWay(card Card) bool {
	for _, item := range card.Items {
		for _, evidence := range item.Evidence {
			if evidence.Field == FieldDoor && evidence.Value == format.DoorOneWay {
				return true
			}
		}
	}
	return false
}

// The last edit bounds how long a queued task has waited. It does not
// establish when a build or a review started.
func planNeverStarted(card Card) bool {
	if !recordedStart(&card).IsZero() || len(card.ReviewVerdicts) != 0 {
		return false
	}
	queued := false
	for _, it := range card.Items {
		if ForgeType(it) == ForgePullRequest || it.State == StateActive || it.State == StateDone {
			return false
		}
		queued = queued || it.Ref.Kind == RefBead && it.State == StateQueued
	}
	return queued
}

func planEventTimes(item *plan.Item, card Card, requests []planReviewRequest, active ActiveTaskActivity, now time.Time) {
	record := func(at time.Time, event string) {
		if !at.IsZero() && !at.After(now) && !at.Before(item.LastEventAt) {
			item.LastEventAt, item.LastEvent = at, event
		}
	}
	item.Since = card.StageEntered
	for _, member := range card.Items {
		record(member.UpdatedAt, "work updated")
	}
	// Activity can fall back to the card's last edit. That fallback cannot
	// date an actual start, even for a card in progress.
	if active.StartedAt != nil && (!active.StartedAt.Equal(card.StageSince) || !card.StageEntered.IsZero() || !recordedStart(&card).IsZero()) {
		record(*active.StartedAt, "work started")
		if item.Stage == plan.Building && item.Since.IsZero() {
			item.Since = *active.StartedAt
		}
	}
	// An approval is activity, not a fresh start for an outstanding reader.
	var firstRequest, firstRepair, lastApproval time.Time
	for _, request := range requests {
		record(request.opened, "review requested")
		if !request.opened.IsZero() && !request.opened.After(now) && (firstRequest.IsZero() || request.opened.Before(firstRequest)) {
			firstRequest = request.opened
		}
	}
	for _, verdict := range card.ReviewVerdicts {
		if verdict.Historical || verdict.Created.IsZero() || verdict.Created.After(now) {
			continue
		}
		record(verdict.Created, "review verdict")
		if pass, known := planPass(verdict.Verdict); known {
			if pass {
				lastApproval = later(lastApproval, verdict.Created)
			} else if firstRepair.IsZero() || verdict.Created.Before(firstRepair) {
				firstRepair = verdict.Created
			}
		}
	}
	switch item.Stage {
	case plan.Review:
		if item.Since.IsZero() {
			item.Since = firstRequest
		}
	case plan.Rework:
		// StageEntered dates the board's entire review, including any repair.
		item.Since = firstRepair
	case plan.Merge:
		item.Since = later(item.Since, lastApproval)
	}
}

// planItemIDs names work by its published PR number or bead ID. Internal
// card IDs remain join keys; ambiguous short PR numbers retain their full
// forge identity so two repositories cannot collapse into one planner item.
func planItemIDs(cards []Card) map[string]string {
	candidates := map[string]string{}
	full := map[string]string{}
	counts := map[string]int{}
	for _, card := range cards {
		var pulls, beads []string
		for _, item := range card.Items {
			switch {
			case item.Ref.Kind == RefForge && ForgeType(item) == ForgePullRequest && item.State != StateDone:
				pulls = append(pulls, item.Ref.ID)
			case item.Ref.Kind == RefBead:
				beads = append(beads, item.Ref.ID)
			}
		}
		sort.Strings(pulls)
		sort.Strings(beads)
		id := card.ID
		if len(pulls) != 0 {
			full[card.ID] = pulls[0]
			if _, number, ok := strings.Cut(pulls[0], "#"); ok && number != "" {
				id = "#" + number
			} else {
				id = pulls[0]
			}
		} else if len(beads) != 0 {
			id = beads[0]
			full[card.ID] = beads[0]
		} else {
			full[card.ID] = card.ID
		}
		candidates[card.ID] = id
		counts[id]++
	}
	for cardID, id := range candidates {
		if counts[id] > 1 {
			candidates[cardID] = full[cardID]
		}
	}
	return candidates
}

type planSeatIdentity struct {
	host     string
	byID     map[string]plan.Seat
	byHandle map[string][]string
}

func newPlanSeatIdentity(host string, seats []plan.Seat) planSeatIdentity {
	identity := planSeatIdentity{host: host, byID: map[string]plan.Seat{}, byHandle: map[string][]string{}}
	for _, seat := range seats {
		if seat.Host != host || seat.Handle == "" {
			continue
		}
		id := plan.SeatID(host, seat.Session, seat.Handle)
		identity.byID[id] = seat
		if !slices.Contains(identity.byHandle[seat.Handle], id) {
			identity.byHandle[seat.Handle] = append(identity.byHandle[seat.Handle], id)
		}
	}
	return identity
}

// id resolves a session-less handle only when the roster and external usage
// identities have one answer. An explicit identity must also be a known seat;
// forge people and unregistered names never become planner workers.
func (identity planSeatIdentity) id(session, handle string) string {
	handle = strings.TrimSpace(handle)
	if handle == "" {
		return ""
	}
	if session != "" {
		id := plan.SeatID(identity.host, session, handle)
		if _, ok := identity.byID[id]; ok {
			return id
		}
		return ""
	}
	matches := identity.byHandle[handle]
	if len(matches) == 1 {
		return matches[0]
	}
	return ""
}

// workID resolves a holder only when that identity can safely consume the
// seat's capacity. A recorded session wins. Without one, exactly one live
// local agent with the handle wins; zero or several leave the holder unknown.
// The boolean is false for a handle that is not a recorded agent seat.
func (identity planSeatIdentity) workID(session, handle string) (string, bool) {
	handle = strings.TrimSpace(handle)
	if handle == "" {
		return "", false
	}
	if session != "" {
		id := plan.SeatID(identity.host, session, handle)
		_, known := identity.byID[id]
		if known {
			return id, true
		}
		return "", true
	}
	matches := identity.byHandle[handle]
	if len(matches) == 0 {
		return "", false
	}
	live := ""
	for _, id := range matches {
		seat := identity.byID[id]
		if seat.External || seat.Workers <= 0 {
			continue
		}
		if live != "" {
			return "", true
		}
		live = id
	}
	return live, true
}

func planCardAuthors(card Card, identity planSeatIdentity) []string {
	var out []string
	for _, owner := range card.Owners {
		if owner.Kind != OwnerAgent || strings.TrimSpace(owner.Handle) == "" {
			continue
		}
		if owner.Session != "" {
			if id := identity.id(owner.Session, owner.Handle); id != "" {
				out = append(out, id)
			}
			continue
		}
		// Authorship is a safety exclusion, not a capacity assignment. When
		// several sessions use one handle, every matching seat may be the
		// author; resolving none would let the author review their own work.
		out = append(out, identity.byHandle[strings.TrimSpace(owner.Handle)]...)
	}
	return out
}

func planCardTaskIDs(card Card) []string {
	out := []string{card.ID, cardTaskID(&card)}
	out = append(out, card.Aliases...)
	for _, ref := range card.Refs {
		if ref.Kind == RefBead {
			out = append(out, ref.ID)
		}
	}
	return out
}

func planAskMatchesCard(ask openWorkAsk, card Card, prRef string) bool {
	ids := planCardTaskIDs(card)
	if ask.taskRef != "" && slices.Contains(ids, ask.taskRef) || ask.BeadID != "" && slices.Contains(ids, ask.BeadID) {
		return true
	}
	if prRef != "" {
		for _, ref := range card.Refs {
			if ref.Kind == RefForge && ref.ID == prRef {
				return true
			}
		}
	}
	return false
}

func planSeats(s Snapshot, stations []Station) []plan.Seat {
	live := map[string]int{}
	for _, station := range stations {
		processGone := station.Doorbell != nil && station.Doorbell.ProcessGone
		if station.Handle == "" || !station.Wake.Live || station.Wake.Parked || processGone {
			continue
		}
		live[plan.SeatID(s.HostID, station.Session, station.Handle)]++
	}
	byID := map[string]plan.Seat{}
	conflict := map[string]bool{}
	for _, named := range s.Input.Results {
		for _, entry := range named.Result.Roster {
			if entry.Handle == "" || entry.Human {
				continue
			}
			workers := live[plan.SeatID(s.HostID, entry.Session, entry.Handle)]
			seat := plan.Seat{Host: s.HostID, Session: entry.Session, Handle: entry.Handle, Workers: workers, Role: entry.Role}
			id := plan.SeatID(seat.Host, seat.Session, seat.Handle)
			old := byID[id].Role
			if entry.LaunchIdentityConflict || old != "" && seat.Role != "" && old != seat.Role {
				conflict[id] = true
			}
			if seat.Role == "" {
				seat.Role = old
			}
			byID[id] = seat
		}
	}
	accountFor := map[string]string{}
	ambiguous := map[string]bool{}
	if s.Usage != nil {
		for _, account := range s.Usage.Accounts {
			for _, worker := range account.Workers {
				id := plan.SeatID(s.HostID, worker.Session, worker.Handle)
				if previous, ok := accountFor[id]; ok && previous != account.Key {
					ambiguous[id] = true
					continue
				}
				accountFor[id] = account.Key
				if _, ok := byID[id]; !ok && worker.Handle != "" {
					byID[id] = plan.Seat{Host: s.HostID, Session: worker.Session, Handle: worker.Handle, Workers: 1, External: true}
				}
			}
		}
	}
	out := make([]plan.Seat, 0, len(byID))
	for id, seat := range byID {
		if conflict[id] || seat.Role != "release" && seat.Role != "lead" {
			seat.Role = ""
		}
		if !ambiguous[id] {
			seat.Account = accountFor[id]
		}
		out = append(out, seat)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := plan.SeatID(out[i].Host, out[i].Session, out[i].Handle), plan.SeatID(out[j].Host, out[j].Session, out[j].Handle)
		return a < b
	})
	return out
}

func planAccounts(view *UsageView, now time.Time) []plan.Account {
	if view == nil {
		return nil
	}
	out := make([]plan.Account, 0, len(view.Accounts))
	for _, account := range view.Accounts {
		if account.Key == "" {
			continue
		}
		row := plan.Account{ID: account.Key, Windows: []plan.Window{}}
		for _, limit := range account.Limits {
			if window, ok := planWindow(limit, now); ok {
				row.Windows = append(row.Windows, window)
			}
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	for i := range out {
		sort.Slice(out[i].Windows, func(a, b int) bool { return out[i].Windows[a].Name < out[i].Windows[b].Name })
	}
	return out
}

func planWindow(limit usage.Limit, now time.Time) (plan.Window, bool) {
	if limit.Kind != "window" || limit.Status != "fresh" || limit.UsedPercent == nil || limit.WindowMinutes <= 0 || limit.ResetsAt == nil {
		return plan.Window{}, false
	}
	percent := *limit.UsedPercent
	readAt, reset := limit.AsOf.UTC(), limit.ResetsAt.UTC()
	if percent < 0 || percent > 100 || readAt.IsZero() || readAt.After(now) || !reset.After(now) {
		return plan.Window{}, false
	}
	used := percent / 100
	name := limit.Name
	if name == "" {
		name = limit.Kind
	}
	return plan.Window{Name: name, Period: time.Duration(limit.WindowMinutes) * time.Minute, Used: &used, ReadAt: readAt, Reset: reset}, true
}

func planMachines(host string, load MachineLoad, now time.Time) []plan.Machine {
	if load.At.IsZero() || load.At.After(now) || now.Sub(load.At) > machineLoadOldAfter || !load.LoadKnown || load.Cores <= 0 {
		return nil
	}
	value, cores := load.Load1, load.Cores
	return []plan.Machine{{Host: host, Load: &value, Cores: &cores, ReadAt: load.At.UTC()}}
}

func planHistory(s Snapshot, model Model, activity TaskActivityReport, requests map[string][]planReviewRequest, seats []plan.Seat, now time.Time) []plan.HistoryRow {
	identity := newPlanSeatIdentity(s.HostID, seats)
	rows := make([]plan.HistoryRow, 0, len(activity.History))
	accounts := map[string]string{}
	for _, seat := range seats {
		accounts[plan.SeatID(seat.Host, seat.Session, seat.Handle)] = seat.Account
	}
	var deliveries []RetroDeliveryRow
	if !s.HistoryBaseline.IsZero() && !s.HistoryBaseline.After(now) {
		deliveries = s.deliveryHistory(s.HistoryBaseline, now, now).Rows
	}
	projectedDeliveries := make([][]plan.HistoryRow, len(deliveries))
	deliveredWithBuild := map[string]bool{}
	seenHandoffs := map[planDeliveryHandoff]bool{}
	for i, row := range deliveries {
		projected := planDeliveryHistory(row, s.HostID, identity, accounts, seats)
		filtered := projected[:0]
		for _, history := range projected {
			if history.Kind == plan.Build && !history.HoursUnknown {
				deliveredWithBuild[row.Task] = true
				if handoff, ok := planDeliveryHandoffKey(row); ok {
					if seenHandoffs[handoff] {
						// Redelivery retains evidence but does not add a second build
						// for the same assignment and exact head.
						continue
					}
					seenHandoffs[handoff] = true
				}
			}
			filtered = append(filtered, history)
		}
		projectedDeliveries[i] = filtered
	}
	for _, row := range activity.History {
		if deliveredWithBuild[row.BeadID] || deliveredWithBuild[row.CardID] {
			// A measured delivery build replaces activity. Without one, activity
			// remains the fallback instead of losing the task on both paths.
			continue
		}
		if !row.Exclusive || row.ActiveSeconds == nil || *row.ActiveSeconds <= 0 || row.StartedAt == nil {
			continue
		}
		history := plan.HistoryRow{Kind: plan.Build, Size: plan.SizeUnknown, Hours: *row.ActiveSeconds / 3600, StartedAt: row.StartedAt.UTC(), FinishedAt: row.CompletedAt.UTC()}
		for _, owner := range row.Owners {
			if owner.Kind == "agent" {
				history.Account = accounts[identity.id(owner.Session, owner.Handle)]
				break
			}
		}
		rows = append(rows, history)
	}
	for _, card := range planCards(model) {
		for _, verdict := range card.ReviewVerdicts {
			if verdict.Historical || verdict.Created.IsZero() {
				continue
			}
			pass, known := planPass(verdict.Verdict)
			if !known {
				continue
			}
			reviewer := identity.id(verdict.Seat.Session, verdict.Seat.Handle)
			rows = append(rows, plan.HistoryRow{
				Kind: plan.Inspect, Size: plan.SizeUnknown, HoursUnknown: true,
				Reviews: max(1, len(requests[card.ID])), Reviewer: reviewer, Pass: &pass,
				StartedAt: verdict.Created.UTC(), FinishedAt: verdict.Created.UTC(),
			})
		}
	}
	for _, projected := range projectedDeliveries {
		rows = append(rows, projected...)
	}
	sort.SliceStable(rows, func(i, j int) bool { return planHistoryFinished(rows[i]).After(planHistoryFinished(rows[j])) })
	if len(rows) > planHistoryLimit {
		rows = rows[:planHistoryLimit]
	}
	return rows
}

type planDeliveryHandoff struct {
	task, session, seat, repository, sha string
	startedAt                            time.Time
}

func planDeliveryHandoffKey(row RetroDeliveryRow) (planDeliveryHandoff, bool) {
	if row.StartedAt == nil || row.SHA == nil || *row.SHA == "" {
		return planDeliveryHandoff{}, false
	}
	repository := row.RepoLabel
	if row.Repository != nil {
		repository = row.Repository
	}
	key := planDeliveryHandoff{
		task: row.Task, session: row.Session, seat: row.Seat, sha: *row.SHA, startedAt: row.StartedAt.UTC(),
	}
	if repository != nil {
		key.repository = *repository
	}
	return key, true
}

// duplicateFinalApprovalOutcomes identifies the land-time public record of a
// direct exact-head GO. Both records remain visible in retro, but they are one
// reader outcome. Without the direct GO, the model record remains the fallback.
func duplicateFinalApprovalOutcomes(row RetroDeliveryRow) map[string]bool {
	final := row.Review
	if final == nil || final.ApprovedAt == nil {
		return nil
	}
	direct := false
	for _, review := range row.historyReviews {
		pass, known := planPass(review.verdict)
		if known && pass && review.requestID != "" && review.reviewer == final.Reviewer && review.reviewedAt.Equal(*final.ApprovedAt) {
			direct = true
			break
		}
	}
	if !direct {
		return nil
	}
	out := map[string]bool{}
	for _, review := range row.historyReviews {
		pass, known := planPass(review.verdict)
		if known && pass && review.requestID == "" && review.responseID != "" &&
			review.round == final.Round && review.reviewer == final.Reviewer && review.reviewedAt.Equal(final.ReviewedAt) {
			out[review.responseID] = true
		}
	}
	return out
}

func planReviewGroup(review retroDeliveryReviewHistory) string {
	if review.round > 0 {
		return fmt.Sprintf("model:%d", review.round)
	}
	if review.requestID != "" {
		return "request:" + review.requestID
	}
	return ""
}

func planReviewRound(review retroDeliveryReviewHistory) int {
	if review.round > 0 {
		return review.round
	}
	return review.handoffRound
}

func planDeliveryHistory(row RetroDeliveryRow, host string, identity planSeatIdentity, accounts map[string]string, seats []plan.Seat) []plan.HistoryRow {
	size := planHistorySize(row.Size)
	account := accounts[identity.id(row.Session, row.Seat)]
	out := []plan.HistoryRow{}
	var firstRequest time.Time
	for _, review := range row.historyReviews {
		if review.requestID != "" && !review.requestedAt.IsZero() && (firstRequest.IsZero() || review.requestedAt.Before(firstRequest)) {
			firstRequest = review.requestedAt
		}
	}
	if row.StartedAt != nil {
		end := firstRequest
		if end.IsZero() && row.FirstReviewAt == nil && len(row.historyReviews) == 0 {
			end = row.DeliveredAt
		}
		if !end.IsZero() && !end.Before(*row.StartedAt) {
			out = append(out, plan.HistoryRow{
				Account: account, Kind: plan.Build, Size: size,
				Hours: end.Sub(*row.StartedAt).Hours(), StartedAt: row.StartedAt.UTC(), FinishedAt: end.UTC(),
			})
		}
	}

	// A duration row represents the whole review round. Verdict rows carry no
	// duration, so two readers contribute two outcomes but only one stage time.
	// Model rounds and exact AMQ request handoffs use separate group identities.
	durationGroups := map[string][]retroDeliveryReviewHistory{}
	verdicts := map[string]retroDeliveryReviewHistory{}
	groupReviewers := map[string]map[string]bool{}
	duplicateApprovals := duplicateFinalApprovalOutcomes(row)
	for _, review := range row.historyReviews {
		group := planReviewGroup(review)
		if group != "" && review.reviewer != "" {
			if groupReviewers[group] == nil {
				groupReviewers[group] = map[string]bool{}
			}
			groupReviewers[group][review.reviewer] = true
		}
		if _, typed := planPass(review.verdict); typed && review.requestID != "" && !review.requestedAt.IsZero() && !review.reviewedAt.Before(review.requestedAt) {
			durationGroups[group] = append(durationGroups[group], review)
		}
		if _, known := planPass(review.verdict); !known || group == "" || duplicateApprovals[review.responseID] {
			continue
		}
		key := group + "\x00" + review.reviewer
		if previous, ok := verdicts[key]; !ok || review.reviewedAt.After(previous.reviewedAt) {
			verdicts[key] = review
		}
	}
	durationKeys := make([]string, 0, len(durationGroups))
	for key := range durationGroups {
		durationKeys = append(durationKeys, key)
	}
	sort.Strings(durationKeys)
	for _, key := range durationKeys {
		group := durationGroups[key]
		knownReaders := map[string]bool{}
		for _, review := range group {
			if review.reviewer != "" {
				knownReaders[review.reviewer] = true
			}
		}
		if len(knownReaders) < len(groupReviewers[key]) {
			// A partial reader set does not measure the whole review round.
			continue
		}
		start, end := group[0].requestedAt, group[0].reviewedAt
		reviewers := map[string]bool{}
		for _, review := range group[1:] {
			if review.requestedAt.Before(start) {
				start = review.requestedAt
			}
			if review.reviewedAt.After(end) {
				end = review.reviewedAt
			}
		}
		for _, review := range group {
			reviewers[review.reviewer] = true
		}
		reviews := max(1, len(reviewers))
		if len(groupReviewers[key]) > reviews {
			reviews = len(groupReviewers[key])
		}
		history := plan.HistoryRow{
			Kind: plan.Inspect, Size: size, Hours: end.Sub(start).Hours(),
			StartedAt: start.UTC(), FinishedAt: end.UTC(), Reviews: reviews, Round: planReviewRound(group[0]),
		}
		if len(reviewers) == 1 {
			for reviewer := range reviewers {
				id := planHistoryReviewer(host, group[0].session, reviewer, seats)
				history.Account = accounts[id]
			}
		}
		out = append(out, history)
	}
	verdictKeys := make([]string, 0, len(verdicts))
	for key := range verdicts {
		verdictKeys = append(verdictKeys, key)
	}
	sort.Strings(verdictKeys)
	for _, key := range verdictKeys {
		review := verdicts[key]
		pass, _ := planPass(review.verdict)
		reviewer := planHistoryReviewer(host, review.session, review.reviewer, seats)
		out = append(out, plan.HistoryRow{
			Account: accounts[reviewer], Kind: plan.Inspect, Size: size, HoursUnknown: true,
			StartedAt: review.reviewedAt.UTC(), FinishedAt: review.reviewedAt.UTC(),
			Reviews: max(1, len(groupReviewers[planReviewGroup(review)])), Round: planReviewRound(review), Reviewer: reviewer, Pass: &pass,
		})
	}

	negativeGroups := map[string]bool{}
	for _, review := range verdicts {
		if pass, known := planPass(review.verdict); known && !pass {
			negativeGroups[planReviewGroup(review)] = true
		}
	}
	repairGroups := make([]string, 0, len(negativeGroups))
	for group := range negativeGroups {
		repairGroups = append(repairGroups, group)
	}
	sort.Strings(repairGroups)
	for _, group := range repairGroups {
		var start, end time.Time
		round := 0
		for _, review := range verdicts {
			if planReviewGroup(review) == group && review.reviewedAt.After(start) {
				start, round = review.reviewedAt, planReviewRound(review)
			}
		}
		for _, review := range row.historyReviews {
			if review.requestID != "" && review.requestedAt.After(start) && (end.IsZero() || review.requestedAt.Before(end)) {
				end = review.requestedAt
			}
		}
		if !start.IsZero() && !end.IsZero() {
			out = append(out, plan.HistoryRow{
				Account: account, Kind: plan.Repair, Size: size, Hours: end.Sub(start).Hours(),
				StartedAt: start.UTC(), FinishedAt: end.UTC(), Round: round,
			})
		}
	}
	if row.MergedAt != nil && row.ReleasedAt != nil && row.ReleasedAt.After(*row.MergedAt) {
		out = append(out, plan.HistoryRow{
			Kind: plan.Release, Size: size, Hours: row.ReleasedAt.Sub(*row.MergedAt).Hours(), StartedAt: row.MergedAt.UTC(), FinishedAt: row.ReleasedAt.UTC(),
		})
	}
	return out
}

// planHistoryReviewer resolves a delivery review's bare handle against the
// capacity seats. The delivery row's session belongs to its builder, so it is
// only a hint; an ambiguous reviewer handle has no per-seat estimate.
func planHistoryReviewer(host, session, handle string, seats []plan.Seat) string {
	handle = strings.TrimSpace(handle)
	if handle == "" {
		return ""
	}
	if session != "" {
		for _, seat := range seats {
			if seat.Host == host && seat.Session == session && seat.Handle == handle {
				return plan.SeatID(host, session, handle)
			}
		}
	}
	resolved := ""
	for _, seat := range seats {
		if seat.Host != host || seat.Handle != handle {
			continue
		}
		id := plan.SeatID(host, seat.Session, seat.Handle)
		if resolved != "" && resolved != id {
			return ""
		}
		resolved = id
	}
	return resolved
}

func planHistoryFinished(row plan.HistoryRow) time.Time {
	if !row.FinishedAt.IsZero() {
		return row.FinishedAt
	}
	return row.StartedAt
}

func planHistorySize(size *string) plan.Size {
	if size == nil {
		return plan.SizeUnknown
	}
	switch strings.ToUpper(strings.TrimSpace(*size)) {
	case "S", "SMALL":
		return plan.Small
	case "M", "MEDIUM":
		return plan.Medium
	case "L", "LARGE":
		return plan.Large
	default:
		return plan.SizeUnknown
	}
}

func planPass(verdict string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(verdict)) {
	case "go", "pass", "passed", "approve", "approved":
		return true, true
	case "no_go", "no-go", "fix", "fail", "failed", "reject", "rejected", "changes_requested":
		return false, true
	default:
		return false, false
	}
}

func planVerdictPass(verdict string) bool {
	pass, known := planPass(verdict)
	return known && pass
}

func sortedStrings(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}
