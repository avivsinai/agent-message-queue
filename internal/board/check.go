package board

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ProblemKind names one rule of Check.
type ProblemKind string

const (
	ProblemSeatStalled        ProblemKind = "seat_stalled"
	ProblemSeatAtLimit        ProblemKind = "seat_at_limit"
	ProblemAccountNearCap     ProblemKind = "account_near_cap"
	ProblemReadyNotBegun      ProblemKind = "ready_not_started"
	ProblemNotWorked          ProblemKind = "in_progress_not_worked"
	ProblemReplyOverdue       ProblemKind = "reply_overdue"
	ProblemNewsOverdue        ProblemKind = "news_overdue"
	ProblemInstructionOverdue ProblemKind = "instruction_overdue"
	ProblemPromiseOverdue     ProblemKind = "promise_overdue"
	ProblemBoardStale         ProblemKind = "board_stale"
	ProblemSourceFailed       ProblemKind = "source_failed"
	// ProblemDecisionWithoutOptions: a decision task waits on the owner and
	// no question carries its options, so the owner cannot decide. The
	// notifier tells the lead once per task.
	ProblemDecisionWithoutOptions ProblemKind = "decision_without_options"
	// ProblemSeatWaitsOnDialog is a seat whose terminal shows a prompt a
	// person must answer: an open prompt past DialogWait, or an unconfirmed
	// marker past it too - the marker still exists, so the seat may still
	// wait.
	ProblemSeatWaitsOnDialog ProblemKind = "seat_waits_on_dialog"
	// ProblemDoorWithoutGo: a one-way-door task reached In review or
	// Shipped and no answered question names it, so the owner never gave
	// the go. The notifier tells the lead once per task.
	ProblemDoorWithoutGo ProblemKind = "door_without_go"
	// ProblemIdleSeatReadyWork: a live seat has no in-progress or ready card
	// and no open todo while an unassigned ready bead waits to be claimed.
	ProblemIdleSeatReadyWork ProblemKind = "idle_seat_ready_work"
	// ProblemReadyQueueLow: zero unassigned ready beads remain while at least
	// one live seat sits idle with no active card or open todo.
	ProblemReadyQueueLow ProblemKind = "ready_queue_low"
	// ProblemPRReadyToMerge identifies one green current head approved by
	// GitHub or an exact-head AMQ GO. AMQ GO does not change GitHub reviewDecision.
	ProblemPRReadyToMerge       ProblemKind = "pr_ready_to_merge"
	ProblemPRGreenNeedsApproval ProblemKind = "pr_green_needs_approval"
	ProblemPRCIFailed           ProblemKind = "pr_ci_failed"
	ProblemMergedPROpenBead     ProblemKind = "merged_pr_open_bead"
	// ProblemMergedPRReviewOpen identifies open review requests whose exact
	// bound head merged onto the default branch; the floor stops nudging the
	// reviewer and shows the requester one stale-resolved command instead.
	ProblemMergedPRReviewOpen ProblemKind = "merged_pr_review_open"
	// ProblemCardUnblocked and ProblemStackBaseMerged deliver each recorded transition to its assigned builder.
	ProblemCardUnblocked   ProblemKind = "card_unblocked"
	ProblemStackBaseMerged ProblemKind = "stack_base_merged"
	// ProblemPRUnreviewed means no review has been requested or submitted
	// for over an hour, regardless of the PR's GitHub author.
	ProblemPRUnreviewed ProblemKind = "pr_unreviewed"
	// ProblemPRReviewRounds asks the lead to rule or choose a fresh reviewer
	// after three changes-requested rounds on one review lineage.
	ProblemPRReviewRounds ProblemKind = "pr_review_rounds"
	ProblemSeatModelError ProblemKind = "seat_model_error"
	// ProblemSeatSilentOnWork: a seat holds an open todo/review_request or an
	// in-progress bead with an expired lease and shows no activity past
	// liveness_window, or keeps wake-eligible unread mail past liveness_window
	// without draining.
	ProblemSeatSilentOnWork ProblemKind = "seat_silent_on_work"
	ProblemFleetStalled     ProblemKind = "fleet_stalled"
	// ProblemSeatWakeDead: a fleet seat that owns open work has no live wake
	// and shows no evidence inside liveness_window, so its wake died instead
	// of the seat going quiet. One fleet-wide drop is a single problem, not
	// one per seat; the remedy names amq wake check, never an automatic
	// restart (restart_capability stays the wake command's own contract).
	ProblemSeatWakeDead ProblemKind = "seat_wake_dead"
	// ProblemSeatOverWIP: a seat owns more StageInProgress cards than cfg.WIP.PerSeat.
	ProblemSeatOverWIP ProblemKind = "seat_over_wip"
	// ProblemBoardOverWIP: total distinct StageInProgress cards across the board exceed cfg.WIP.Board.
	ProblemBoardOverWIP ProblemKind = "board_over_wip"
)

// Incident identifies one delivered observation. Changing rendered prose,
// an age, or a limit's example card does not create another incident.
func (p Problem) Incident() string {
	parts := []string{string(p.Kind)}
	switch p.Kind {
	case ProblemSeatModelError:
		parts = append(parts, p.Session, p.Handle, p.modelStop.Model, modelErrorNoticeClass(p.modelStop))
	case ProblemSeatStalled, ProblemSeatAtLimit, ProblemSeatOverWIP:
		parts = append(parts, p.Session, p.Handle)
	case ProblemSeatSilentOnWork:
		if p.Request != "" {
			parts = append(parts, "request", p.Session, p.Request, p.Handle)
		} else {
			parts = append(parts, "card", p.Session, p.Handle, p.CardID)
		}
	case ProblemAccountNearCap:
		// Delivery tracks the reset window separately from this account identity.
		parts = append(parts, p.Account)
	case ProblemSourceFailed:
		parts = append(parts, p.Source)
	case ProblemSeatWaitsOnDialog:
		// CardID is the marker's own opened_at as parsed, never derived
		// from a read time: one prompt notices once; a later prompt on
		// the same seat notices again. A marker with no opened_at shares
		// the "unknown" key, so one incident covers it.
		parts = append(parts, p.Session, p.Handle, p.CardID)
	case ProblemReadyNotBegun, ProblemNotWorked, ProblemDecisionWithoutOptions, ProblemDoorWithoutGo, ProblemIdleSeatReadyWork, ProblemFleetStalled:
		parts = append(parts, p.Session, p.Handle, p.CardID)
	case ProblemMergedPRReviewOpen:
		parts = append(parts, p.Session, p.Handle, p.CardID, p.Request)
	case ProblemPRReadyToMerge, ProblemPRGreenNeedsApproval, ProblemPRCIFailed, ProblemMergedPROpenBead, ProblemCardUnblocked, ProblemStackBaseMerged:
		parts = append(parts, p.CardID)
	case ProblemPRUnreviewed:
		parts = append(parts, p.CardID)
	case ProblemPRReviewRounds:
		parts = append(parts, p.Session, p.Request, p.CardID, fmt.Sprint(p.Rounds))
	case ProblemReplyOverdue, ProblemNewsOverdue, ProblemInstructionOverdue:
		parts = append(parts, p.Request)
	case ProblemPromiseOverdue:
		parts = append(parts, p.Request, p.CardID)
	case ProblemSeatWakeDead:
		// One incident per affected handle set: a fleet-wide drop notifies
		// once, a seat that later dies alone notifies once, and the same
		// dead set never re-notifies while it stays dead.
		parts = append(parts, p.Session, p.Handle)
	case ProblemBoardStale, ProblemReadyQueueLow, ProblemBoardOverWIP:
	default:
		return ""
	}
	raw, err := json.Marshal(parts)
	if err != nil {
		return ""
	}
	return string(raw)
}

// Problem is one floor problem: a seat or a card that does not move, or
// an account condition that needs a decision.
type Problem struct {
	Kind    ProblemKind `json:"kind"`
	Session string      `json:"session,omitempty"`
	Handle  string      `json:"handle,omitempty"`
	CardID  string      `json:"card_id,omitempty"`
	Request string      `json:"request,omitempty"`
	Rounds  int         `json:"rounds,omitempty"`
	Source  string      `json:"source,omitempty"`
	// Account and ResetsAt carry an account problem's identity: one
	// notice per account per reset period.
	Account  string     `json:"account,omitempty"`
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	Text     string     `json:"text"`
	// summary puts the reply deadline and subject ahead of routing detail.
	summary string
	// words is Text without its remedy command and fix is that command: the
	// page shows the words and copies the command, never showing it. Text
	// keeps both for the terminal and for agents. A fix with a placeholder,
	// such as <reason>, is never copied: the page shows manual, a plain
	// sentence, instead.
	words, fix, manual string
	// unattributed is typed account state, never inferred from the raw key.
	unattributed bool
	// noticeText overrides Text for floor mail notices when check --json
	// retains a fuller list than the short message body should carry.
	noticeText       string
	dialogWhat       string
	promptID         string
	readyTitle       string
	readyWait        time.Duration
	seatNudge        string
	idleSeats        []Participant
	requester        Participant
	ownerSession     string
	review           *radarPR
	ambiguousSession bool
	modelStop        ModelStop
	// groupedRetryEvidence retains exact original model errors when one
	// shared incident replaces their notices. It never enters JSON.
	groupedRetryEvidence []Problem
}

// plainWords is the problem in words with no command.
func (p Problem) plainWords() string {
	if p.words != "" {
		return p.words
	}
	return p.Text
}

// decisionOwnerItem says a decision task is the owner's to make: a human
// assignee, or no assignee at all. An agent-owned decision is that agent's
// work.
func decisionOwnerItem(c Card) bool {
	if len(c.Owners) == 0 {
		return true
	}
	for _, o := range c.Owners {
		if o.Kind == OwnerHuman {
			return true
		}
	}
	return false
}

// seenDecisionQuestions collects the task references open questions name in
// context.task_ref; Check has no message map, so the model's asks carry it.
func seenDecisionQuestions(m Model) map[string]bool {
	return m.SeenTasks
}

// Check lists the floor problems of a projected model. It is pure.
// requesterUnreachable reports whether the ask's requester project is one
// the board has already recorded as unreachable, so its overdue rule stays
// silent.
func requesterUnreachable(ask Ask, unreachable []UnreachableRequester) bool {
	if ask.From.Project == "" {
		return false
	}
	for _, u := range unreachable {
		if u.Project == ask.From.Project {
			return true
		}
	}
	return false
}

func (st Station) waitingDialogProblem(now time.Time) (Problem, bool) {
	d := st.Dialog
	if d == nil || (d.State != "open" && d.State != "unconfirmed") {
		return Problem{}, false
	}
	seat := st.Handle
	if st.Session != "" {
		seat = st.Session + "/" + seat
	}
	p := Problem{Kind: ProblemSeatWaitsOnDialog, Session: st.Session, Handle: st.Handle, dialogWhat: d.What, promptID: d.PromptID}
	if d.OpenedAt.IsZero() {
		if d.State == "open" {
			return Problem{}, false
		}
		p.CardID = "unknown"
		p.Text = seat + " may still wait on a prompt, opened at an unknown time, not confirmed"
		return p, true
	}
	p.CardID = d.OpenedAt.UTC().Format(time.RFC3339)
	wait := age(now.Sub(d.OpenedAt))
	if d.State == "unconfirmed" {
		p.Text = fmt.Sprintf("%s may still wait on a prompt, opened %s ago, not confirmed", seat, wait)
	} else {
		p.Text = fmt.Sprintf("%s waits on a prompt, %s", seat, wait)
	}
	return p, true
}

func seatHoldsTrackerCard(cards map[string]*Card, seat string) bool {
	for _, card := range cards {
		for _, item := range card.Items {
			if TrackerItemHeld(item, seat) {
				return true
			}
		}
	}
	return false
}

func Check(m Model, cfg Config, now time.Time) ([]Problem, error) {
	return check(m, cfg, cfg.ReadyGrace, now, false, nil)
}

// checkDispatch is Check with the project's dispatch lead explicitly resolved
// by the command layer. The command never enters a public serialization
// struct or the pure projection. Other check behavior and incident keys stay
// the same; only the idle-seat remedy selects the supported pull operation.
func checkDispatch(m Model, cfg Config, now time.Time, dispatchNext bool) ([]Problem, error) {
	return CheckDispatchWithDisk(m, cfg, now, dispatchNext, nil)
}

// CheckDispatchWithDisk also evaluates the current disk reading at the
// snapshot's root. The reading is live evidence, not a source result: it can
// change between publications. A failed read leaves the shared-activity fact
// available without claiming a disk cause.
func CheckDispatchWithDisk(m Model, cfg Config, now time.Time, dispatchNext bool, diskFreeBytes *uint64) ([]Problem, error) {
	return check(m, cfg, cfg.ReadyGrace, now, dispatchNext, diskFreeBytes)
}

// check evaluates readiness at a supplied grace without changing Check's
// public threshold. Unexported routing fields never enter Problem's JSON.
func check(m Model, cfg Config, readyGrace time.Duration, now time.Time, dispatchNext bool, diskFreeBytes *uint64) ([]Problem, error) {
	if err := CheckFreshnessAt(Snapshot{Generation: m.Generation, PublishedAt: m.PublishedAt}, cfg, now, m.freshness); err != nil {
		return nil, err
	}
	cards := map[string]*Card{}
	for col := range m.Columns {
		for i := range m.Columns[col].Cards {
			c := &m.Columns[col].Cards[i]
			cards[c.ID] = c
		}
	}
	totalInProgress := 0
	for _, c := range cards {
		if c.Stage == StageInProgress {
			totalInProgress++
		}
	}
	problems := []Problem{}
	if cfg.WIP.Board > 0 && totalInProgress > cfg.WIP.Board {
		problems = append(problems, Problem{
			Kind: ProblemBoardOverWIP,
			Text: fmt.Sprintf("board has %d in-progress card(s), exceeding WIP limit of %d", totalInProgress, cfg.WIP.Board),
		})
	}
	for _, src := range m.Sources {
		if !src.ReadFailed {
			// Partial coverage is a successful read with named limits;
			// disabled has no source error of its own.
			continue
		}
		text := fmt.Sprintf("source %s did not read: %s; the board may miss its cards", src.Name, clean(sourceGap(publicNativeSource(src))))
		problems = append(problems, Problem{Kind: ProblemSourceFailed, Source: src.Name, Text: text})
	}
	problems = append(problems, accountNearCap(m, now)...)
	seen := map[string]bool{}
	add := func(st Station, kind ProblemKind, id string, text string) *Problem {
		dedupID := id
		if kind == ProblemSeatStalled || kind == ProblemSeatAtLimit || kind == ProblemSeatSilentOnWork || kind == ProblemSeatOverWIP {
			dedupID = ""
		}
		key := string(kind) + "\x00" + st.Handle + "\x00" + dedupID
		if st.HandleSessions > 0 {
			if seen[key] {
				return nil
			}
			seen[key] = true
			st.Session = ""
		}
		problem := Problem{Kind: kind, Session: st.Session, Handle: st.Handle, CardID: id, Text: text, ambiguousSession: st.HandleSessions > 0}
		problems = append(problems, problem)
		return &problems[len(problems)-1]
	}
	readyBeads := unassignedReadyBeads(m)
	var idleSeats []Station
	var idleLabels []string
	seenIdleLabel := map[string]bool{}
	recordIdle := func(st Station, seat string) {
		idleSeats = append(idleSeats, st)
		if !seenIdleLabel[seat] {
			seenIdleLabel[seat] = true
			idleLabels = append(idleLabels, seat)
		}
	}
	var withdrawals map[Participant]*seatWithdrawals
	identities := newProjectIdentityCache()
	for _, st := range m.Stations {
		seat := st.Handle
		if st.HandleSessions == 0 && st.Session != "" {
			seat = st.Session + "/" + seat
		}
		dialogSeat := st.Handle
		if st.Session != "" {
			dialogSeat = st.Session + "/" + dialogSeat
		}
		if p, ok := st.waitingDialogProblem(now); ok && (st.Dialog.OpenedAt.IsZero() || now.Sub(st.Dialog.OpenedAt) > cfg.DialogWait) {
			problems = append(problems, p)
		}
		switch st.State {
		case StationModelError:
			stopLine := dialogSeat + " stopped: model error: " + st.StateWhy
			if st.ModelStop.Retry {
				stopLine += " · Automatic connection retries are on."
			}
			problems = append(problems, Problem{
				Kind:       ProblemSeatModelError,
				Session:    st.Session,
				Handle:     st.Handle,
				Text:       stopLine + modelErrorAssignments(m, st, cards),
				words:      stopLine,
				fix:        modelErrorInspectCommand(m, st, openWorkForSeat(m, st)),
				noticeText: modelErrorNoticeBody(stopLine, m, st),
				modelStop:  st.ModelStop,
			})
		case StationStalled:
			text := fmt.Sprintf("%s: unread mail waits and the seat shows no activity since it arrived (%s)", seat, st.StateWhy)
			if doorbell := doorbellDeliverySummary(st.DoorbellDelivery, now); doorbell != "" {
				text += " · " + doorbell
			}
			add(st, ProblemSeatStalled, "", text)
		case StationLimit:
			limit := "its plan limit"
			if st.Limit != nil && st.Limit.ResetsAt != nil {
				limit += " (resets " + weekdayTime(*st.Limit.ResetsAt, now) + ")"
			}
			if len(st.Now) > 0 {
				first := st.Now[0]
				title := first
				if card, ok := cards[first]; ok {
					title = card.Title
				}
				add(st, ProblemSeatAtLimit, first, fmt.Sprintf("%s is at %s and owns %d current card(s), first: %s", seat, limit, len(st.Now), title))
			} else if owed := len(openWorkForSeat(m, st)); owed > 0 {
				add(st, ProblemSeatAtLimit, "", fmt.Sprintf("%s is at %s and owes %d open request(s)", seat, limit, owed))
			}
		case StationWorking:
			hasStarted, hasReady := seatCardState(cards, st)
			if seatIdleForPull(m, st, hasStarted, hasReady, cfg, readyGrace, now) {
				recordIdle(st, seat)
			}
		case StationQuiet, StationOff, StationNotMeasured:
			// A free seat has no card in progress. A seat whose work is not
			// measured never reads as neglecting ready work; its unread-mail
			// stall, above, is evidence by itself.
			hasStarted, hasReady := seatCardState(cards, st)
			for _, id := range st.Now {
				card, ok := cards[id]
				if !ok {
					continue
				}
				title := card.Title
				switch card.Stage {
				case StageReady:
					if !hasStarted && st.readyNeglected(*card, m.Stations, readyGrace, now) {
						added := add(st, ProblemReadyNotBegun, id, fmt.Sprintf("%s is %s and has ready work unstarted for %s with no activity in the past %s: %s", seat, st.State.Title(), age(now.Sub(st.readySince(*card))), age(readyGrace), title))
						if added != nil {
							added.readyTitle, added.readyWait = title, now.Sub(st.readySince(*card))
						}
					}
				case StageInProgress:
					if st.workObserved() && !card.StageSince.IsZero() && now.Sub(card.StageSince) > cfg.LivenessWindow &&
						!st.cardOwnerActive(*card, m.Stations, cfg.LivenessWindow, now) {
						add(st, ProblemNotWorked, id, fmt.Sprintf("%s is in progress for %s, and its owner %s shows no activity in the past %s (%s)", title, age(now.Sub(card.StageSince)), seat, age(cfg.LivenessWindow), st.StateWhy))
					}
				}
			}
			if seatIdleForPull(m, st, hasStarted, hasReady, cfg, readyGrace, now) {
				recordIdle(st, seat)
			}
		}
		if cfg.WIP.PerSeat > 0 {
			seenCard := map[string]bool{}
			inProgressCount := 0
			var firstID, firstTitle string
			for _, id := range st.Now {
				if seenCard[id] {
					continue
				}
				card, ok := cards[id]
				if !ok || card.Stage != StageInProgress {
					continue
				}
				seenCard[id] = true
				if inProgressCount == 0 {
					firstID = id
					firstTitle = cleanTitle(card.Title)
					if firstTitle == "" {
						firstTitle = id
					}
				}
				inProgressCount++
			}
			if inProgressCount > cfg.WIP.PerSeat {
				add(st, ProblemSeatOverWIP, firstID, fmt.Sprintf("%s holds %d in-progress card(s), exceeding per-seat WIP limit of %d, first: %s", seat, inProgressCount, cfg.WIP.PerSeat, firstTitle))
			}
		}
		for _, silent := range checkSeatSilentOnWork(m, st, seat, dialogSeat, cards, cfg, now) {
			if silent.Request != "" {
				if withdrawals == nil {
					withdrawals = indexWithdrawals(m.openWork)
				}
				owner := Participant{Session: st.Session, Handle: st.Handle}
				withdrawals[owner].advise(&silent, identities)
			}
			if silent.CardID != "" && silent.Request == "" {
				if added := add(st, ProblemSeatSilentOnWork, silent.CardID, silent.Text); added != nil {
					added.seatNudge, added.words, added.fix, added.manual = silent.seatNudge, silent.words, silent.fix, silent.manual
				}
			} else {
				problems = append(problems, silent)
			}
		}
	}
	boardAtWIPCap := cfg.WIP.Board > 0 && totalInProgress >= cfg.WIP.Board
	if len(idleSeats) > 0 && !boardAtWIPCap {
		if len(readyBeads) > 0 {
			top := readyBeads[0]
			for _, st := range idleSeats {
				seat := st.Handle
				if st.HandleSessions == 0 && st.Session != "" {
					seat = st.Session + "/" + seat
				}
				fix := claimCommandForSeat(top, st.Handle)
				remedy := fix
				if dispatchNext {
					fix = "amq dispatch next"
					remedy = "Run `" + fix + "`"
				}
				stateLabel := st.State.Title()
				if st.State == StationWorking {
					stateLabel = "idle"
				}
				words := fmt.Sprintf("%s is %s with no active work while ready work waits: %s", seat, stateLabel, cleanTitle(top.Title))
				if p := add(st, ProblemIdleSeatReadyWork, top.ID, words+" ("+remedy+")"); p != nil {
					p.words, p.fix = words, fix
				}
			}
		} else if beadsSourceHealthy(m.Sources) {
			slices.Sort(idleLabels)
			verb := "is"
			if len(idleLabels) > 1 {
				verb = "are"
			}
			problems = append(problems, Problem{
				Kind:      ProblemReadyQueueLow,
				Text:      fmt.Sprintf("no unassigned ready beads remain while %s %s idle with no active card or open todo", strings.Join(idleLabels, ", "), verb),
				idleSeats: idleSeatParticipants(idleSeats),
			})
		}
	}
	problems = append(problems, checkDeadWakes(m, problems, cfg, now)...)
	for _, ask := range m.Asks {
		replyBy := ask.ReplyBy
		if replyBy.IsZero() {
			replyBy = ask.reminderBy
		}
		if replyBy.IsZero() || !replyBy.Before(now) || ask.mergedHead {
			continue
		}
		// A requester this project cannot route to cannot be answered by
		// anyone here; the fact shows once per project on the Requests view
		// and the Floor, so it is never a check problem.
		if requesterUnreachable(ask, m.UnreachableRequesters) {
			continue
		}
		wait := age(now.Sub(replyBy))
		from := clean(participantLabel(ask.From))
		subject := cleanTitle(ask.Subject)
		problem := Problem{Kind: ProblemReplyOverdue, Request: ask.Key}
		switch {
		case !ask.Human:
			problem.Handle, problem.Session = ask.Owner.Handle, ask.Owner.Session
			owner := ask.Owner.Handle
			if ask.Owner.Session != "" {
				owner = ask.Owner.Session + "/" + owner
			}
			problem.Text = fmt.Sprintf("%s owes a reply to %s for %s: %s", clean(owner), from, wait, subject)
			problem.summary = fmt.Sprintf("%s · %s · %s · from %s", clean(owner), wait, subject, from)
		case ask.Ruling:
			problem.Text = fmt.Sprintf("a ruling passed its overrule time %s ago; %s reads the thread, then takes the stated default: %s", wait, from, subject)
			problem.summary = fmt.Sprintf("Owner ruling · %s · %s · from %s", wait, subject, from)
		case ask.Kind == "question":
			problem.Text = fmt.Sprintf("a question to the owner was due %s ago; %s reads the thread and follows up: %s", wait, from, subject)
			problem.summary = fmt.Sprintf("Owner question · %s · %s · from %s", wait, subject, from)
		default:
			continue
		}
		problems = append(problems, problem)
	}
	for _, col := range m.Columns {
		if col.ID != ColumnWaiting {
			continue
		}
		for _, card := range col.Cards {
			// One predicate with the Inbox fold: a question that names the
			// task carries the decision, so there is nothing to raise. The
			// problem is a decision the owner must make: only an owner item
			// (human-assigned, or no assignee) qualifies; a decision an
			// agent owns is that agent's work.
			if !decisionOwnerItem(card) || !decisionNeedsOptions(card, seenDecisionQuestions(m)) {
				continue
			}
			handle, session := "", ""
			if len(card.Owners) > 0 {
				handle = card.Owners[0].Handle
				session = card.Owners[0].Session
			}
			problems = append(problems, Problem{
				Kind: ProblemDecisionWithoutOptions, CardID: card.ID, Handle: handle, Session: session,
				ambiguousSession: len(card.Owners) > 0 && ownerSessionUnresolved(m, card.Owners[0]),
				Text:             fmt.Sprintf("%s waits on a decision, and no question carries its options: the owner cannot answer it", cleanTitle(card.Title)),
			})
		}
	}
	// A one-way-door task that reached review or shipped without an answered
	// question that names it is a floor problem, once per task.
	problems = append(problems, doorWithoutGo(m)...)
	for _, ask := range m.Asks {
		if ask.NewsBy.IsZero() || !ask.NewsBy.Before(now) || ask.OwnerReplied || ask.closedBead || ask.mergedHead {
			continue
		}
		// An unreachable requester is one fact, never an agent's news debt.
		if requesterUnreachable(ask, m.UnreachableRequesters) {
			continue
		}
		owner, subject, wait := participantLabel(ask.Owner), cleanTitle(ask.Subject), overdueAge(now.Sub(ask.NewsBy))
		problem := Problem{Kind: ProblemNewsOverdue, Request: ask.Key,
			Text:         fmt.Sprintf("no reply seen from %s about %s: %s", owner, subject, wait),
			summary:      fmt.Sprintf("%s · %s · %s", owner, wait, subject),
			requester:    ask.From,
			ownerSession: ask.Owner.Session}
		if !ask.Human {
			problem.Handle, problem.Session = ask.Owner.Handle, ask.Owner.Session
		}
		problems = append(problems, problem)
	}
	if reconciliationSourcesReady(m, cfg, now) {
		for _, col := range m.Columns {
			for _, card := range col.Cards {
				if problem, ok := mergedPROpenBead(card, now); ok {
					problems = append(problems, problem)
				}
			}
		}
	}
	problems = append(problems, mergedReviewProblems(m)...)
	problems = append(problems, ownerInstructionProblems(m, now)...)
	problems = append(problems, promiseProblems(m, now)...)
	problems = append(problems, radarProblems(m, cfg, now)...)
	slices.SortStableFunc(problems, func(a, b Problem) int {
		return cmp.Compare(problemSeverity(a.Kind), problemSeverity(b.Kind))
	})
	return groupSharedStalls(m, cfg, now, problems, diskFreeBytes), nil
}

// problemSeverity ranks problem kinds from most severe to least severe so
// amq-board check, the text view, and the Floor's capped HTML list share one
// ordering rule.
func problemSeverity(k ProblemKind) int {
	switch k {
	case ProblemDoorWithoutGo:
		return 1
	case ProblemBoardStale:
		return 2
	case ProblemSourceFailed:
		return 3
	case ProblemFleetStalled, ProblemSeatWaitsOnDialog:
		return 4
	case ProblemSeatWakeDead:
		return 4
	case ProblemSeatAtLimit, ProblemSeatModelError:
		return 5
	case ProblemAccountNearCap:
		return 6
	case ProblemSeatStalled:
		return 7
	case ProblemSeatSilentOnWork:
		return 8
	case ProblemDecisionWithoutOptions:
		return 9
	case ProblemNotWorked:
		return 10
	case ProblemReadyNotBegun, ProblemBoardOverWIP, ProblemSeatOverWIP:
		return 11
	case ProblemIdleSeatReadyWork:
		return 12
	case ProblemReadyQueueLow:
		return 13
	case ProblemPRCIFailed:
		return 14
	case ProblemReplyOverdue, ProblemInstructionOverdue, ProblemPromiseOverdue:
		return 15
	case ProblemPRReadyToMerge, ProblemPRGreenNeedsApproval, ProblemMergedPROpenBead, ProblemMergedPRReviewOpen:
		return 16
	case ProblemNewsOverdue:
		return 17
	case ProblemPRUnreviewed:
		return 18
	case ProblemCardUnblocked, ProblemStackBaseMerged:
		return 19
	default:
		return 20
	}
}

func beadsSourceHealthy(sources []SourceView) bool {
	for _, src := range sources {
		if src.Name == "beads" {
			return !src.ReadFailed && src.Status == StatusOK
		}
	}
	return false
}

func participantMatchesSeat(p Participant, st Station) bool {
	return p.Project == "" && p.Handle == st.Handle && p.Session == st.Session
}

// ownerSessionUnresolved preserves an unqualified owner that the roster
// cannot map to exactly one session. An empty Session can still name a
// unique base-root mailbox; multiple or no matches remain ambiguous.
func ownerSessionUnresolved(m Model, owner Owner) bool {
	if owner.Handle == "" || owner.Session != "" {
		return false
	}
	sessions := map[string]bool{}
	for _, roster := range m.Roster {
		for _, agents := range [][]RosterAgent{roster.Agents, roster.Quiet} {
			for _, agent := range agents {
				if agent.Handle == owner.Handle {
					sessions[agent.Session] = true
				}
			}
		}
	}
	if len(sessions) > 0 {
		return len(sessions) != 1
	}
	return !slices.ContainsFunc(m.Stations, func(st Station) bool {
		return st.Session == "" && st.Handle == owner.Handle && st.HandleSessions == 1
	})
}

// checkDeadWakes flags seats whose wake died while they still own open
// work or unread mail: no live wake, no evidence inside liveness_window.
// A seat that merely went quiet keeps its recent evidence and is not here.
// One dead seat names its own remedy; several dead seats in one session
// read as one fleet-wide drop so the owner gets a single notice, not a
// flood. The remedy is always the wake check/recovery commands, never an
// automatic restart: restart_capability stays the wake command's own
// contract.
// prior carries the pass's already-computed problems. A dead seat whose
// silence or stall problem already alerts keeps that single notice, but
// the wake-check remedy is appended to it: silence guidance alone never
// tells the owner the seat cannot drain until its wake is restored. Only
// seats with no other problem produce a standalone dead-wake problem.
func checkDeadWakes(m Model, prior []Problem, cfg Config, now time.Time) []Problem {
	silenced := map[string]int{}
	for i := range prior {
		switch prior[i].Kind {
		case ProblemSeatSilentOnWork, ProblemSeatStalled:
			silenced[prior[i].Session+"\x00"+prior[i].Handle] = i
		}
	}
	var dead []Station
	for _, st := range m.Stations {
		if st.Wake.Live || st.Wake.Parked || !st.Counted {
			continue
		}
		// A managed seat proven to have no doorbell alerts immediately: it
		// cannot drain even before its first activity or assigned work.
		noDoorbell := st.Doorbell != nil && st.Doorbell.State == "no_wake"
		// Model errors, limits and confirmed dialogs already alert with
		// their own remedy; the dead-wake fact adds nothing there.
		switch st.State {
		case StationModelError, StationLimit, StationDialog:
			continue
		}
		// A just-started seat has not had time to show anything yet; its
		// absence is not a death. A seat with recent evidence is quiet,
		// not dark: its wake may be intentionally off.
		if !noDoorbell && !st.StartedAt.IsZero() && now.Sub(st.StartedAt) < cfg.LivenessWindow {
			continue
		}
		latest := seatLatestEvidence(st)
		if !noDoorbell && !latest.IsZero() && now.Sub(latest) <= cfg.LivenessWindow {
			continue
		}
		// Only a seat that owns open work or holds unread mail can go dark
		// on the fleet; an idle seat with no wake is dormant, not an
		// incident. Unread mail counts even without an open ask: the seat
		// cannot drain it while its wake is dead.
		if !noDoorbell && len(openWorkForSeat(m, st)) == 0 && len(st.Now) == 0 && st.Unread == 0 {
			continue
		}
		dead = append(dead, st)
	}
	if len(dead) == 0 {
		return nil
	}
	seatName := func(st Station) string {
		if st.Session != "" {
			return st.Session + "/" + st.Handle
		}
		return st.Handle
	}
	wakeCheck := func(st Station) string { return wakeCheckCommand(st.Session, st.Handle) }
	remedy := func(st Station) string { return wakeRemedy("Run", wakeCheck(st)) }
	// A seat whose silence or stall problem already alerts keeps that one
	// notice, enriched with the wake remedy; the rest aggregate per session.
	var problems []Problem
	bySession := map[string][]Station{}
	for _, st := range dead {
		if i, ok := silenced[st.Session+"\x00"+st.Handle]; ok {
			dead := " Its wake is dead: the seat cannot drain or act until it is restored."
			// The page keeps a withdrawal sentence (manual) beside the
			// wake check it now copies.
			prior[i].words, prior[i].fix = strings.TrimSuffix(prior[i].plainWords(), ".")+"."+dead, wakeCheck(st)
			prior[i].Text += dead + " " + remedy(st)
			continue
		}
		bySession[st.Session] = append(bySession[st.Session], st)
	}
	sessions := make([]string, 0, len(bySession))
	for session := range bySession {
		sessions = append(sessions, session)
	}
	slices.Sort(sessions)
	for _, session := range sessions {
		seats := bySession[session]
		if len(seats) == 1 {
			st := seats[0]
			latest := seatLatestEvidence(st)
			silence := "no activity observed"
			if !latest.IsZero() {
				silence = "no activity for " + age(now.Sub(latest))
			}
			words := fmt.Sprintf("%s lost its wake and shows %s; %s and cannot drain mail or act until its wake is restored.",
				seatName(st), silence, deadSeatWork(m, st))
			problems = append(problems, Problem{
				Kind:    ProblemSeatWakeDead,
				Session: session,
				Handle:  st.Handle,
				Text:    words + " " + remedy(st),
				words:   words,
				fix:     wakeCheck(st),
			})
			continue
		}
		names := make([]string, 0, len(seats))
		for _, st := range seats {
			names = append(names, st.Handle)
		}
		slices.Sort(names)
		words := fmt.Sprintf("%s: %d seats lost their wakes together (%s) and show no recent activity; the fleet cannot act until wakes are restored.",
			session, len(seats), strings.Join(names, ", "))
		problems = append(problems, Problem{
			Kind:    ProblemSeatWakeDead,
			Session: session,
			Handle:  strings.Join(names, ","),
			Text:    words + " " + wakeRemedy("Diagnose each with", wakeCheckCommand(session, "<handle>")),
			words:   words,
			fix:     wakeCheckCommand(session, "<handle>"),
			manual:  "The coordinator checks the wake of each seat.",
		})
	}
	return problems
}

// wakeCheckCommand is the wake check for one seat, or for "<handle>" in a
// session. A base-session seat gets no empty --session flag.
func wakeCheckCommand(session, handle string) string {
	if session != "" {
		return "amq --session " + session + " wake check --me " + handle + " --json"
	}
	return "amq wake check --me " + handle + " --json"
}

// wakeRemedy is the terminal sentence that names a wake check command.
func wakeRemedy(verb, command string) string {
	return verb + " `" + command + "` and follow its restart/recover-owner remedy (restart_capability=agent_safe only)."
}

// deadSeatWork describes what the dark seat still owes, so an unread-mail
// trigger never reads as open work it does not hold.
func deadSeatWork(m Model, st Station) string {
	hasWork := len(openWorkForSeat(m, st)) > 0 || len(st.Now) > 0
	switch {
	case hasWork && st.Unread > 0:
		return "it still owns open work and unread mail"
	case hasWork:
		return "it still owns open work"
	case st.Unread > 0:
		return "it still holds unread mail"
	default:
		return "it is running"
	}
}

func openWorkForSeat(m Model, st Station) []openWorkAsk {
	seen := map[string]bool{}
	var out []openWorkAsk
	for _, ask := range m.openWork {
		if !participantMatchesSeat(ask.Owner, st) {
			continue
		}
		if ask.Key != "" {
			if seen[ask.Key] {
				continue
			}
			seen[ask.Key] = true
		}
		out = append(out, ask)
	}
	for _, ask := range m.Asks {
		if !ask.isOpenAgentWork() || !participantMatchesSeat(ask.Owner, st) {
			continue
		}
		if ask.Key != "" {
			if seen[ask.Key] {
				continue
			}
			seen[ask.Key] = true
		}
		out = append(out, openWorkAsk{
			Key:     ask.Key,
			Kind:    ask.Kind,
			Subject: ask.Subject,
			Owner:   ask.Owner,
			Opened:  ask.Opened,
		})
	}
	slices.SortFunc(out, func(a, b openWorkAsk) int {
		if a.Opened.IsZero() != b.Opened.IsZero() {
			if a.Opened.IsZero() {
				return 1
			}
			return -1
		}
		return cmp.Or(a.Opened.Compare(b.Opened), cmp.Compare(a.Key, b.Key))
	})
	return out
}

func hasOpenWork(m Model, st Station) bool {
	return len(openWorkForSeat(m, st)) > 0
}

func seatCardState(cards map[string]*Card, st Station) (hasStarted, hasReady bool) {
	hasStarted = seatHoldsTrackerCard(cards, st.Handle)
	for _, id := range st.Now {
		if card, ok := cards[id]; ok {
			switch card.Stage {
			case StageInProgress:
				hasStarted = true
			case StageReady:
				hasReady = true
			}
		}
	}
	return hasStarted, hasReady
}

// seatIdleForPull reports whether a live builder holds no card, unread mail,
// open request, or active turn and is eligible to pull ready work. A measured
// Working seat qualifies once its latest non-presence evidence is at least
// readyGrace old; in_progress_not_worked keeps LivenessWindow.
func seatIdleForPull(m Model, st Station, hasStarted, hasReady bool, cfg Config, readyGrace time.Duration, now time.Time) bool {
	availableBuilder := st.Role != "reviewer" && (st.Role == "" || teamCoder(st.Role))
	if !availableBuilder || !st.Wake.Live || !st.Counted || st.Eligible != 0 || hasStarted || hasReady || hasOpenWork(m, st) || st.hasProvenDoorbellWork() {
		return false
	}
	if st.State == StationWorking {
		grace := readyGrace
		if grace <= 0 {
			grace = DefaultConfig().ReadyGrace
		}
		latest := seatLatestEvidence(st)
		if latest.IsZero() || now.Sub(latest) < grace || st.hasActiveHookTurn(now, FreshnessWindow(cfg)) {
			return false
		}
		return true
	}
	return st.State == StationQuiet || st.State == StationNotMeasured
}

func workKindLabel(kind string) string {
	if kind == "review_request" {
		return "review request"
	}
	return kind
}

func seatLatestEvidence(st Station) time.Time {
	at := st.EvidenceAt
	if st.WorkActivity.After(at) {
		at = st.WorkActivity
	}
	if st.lastReadAt.After(at) {
		at = st.lastReadAt
	}
	return at
}

func seatUndrainedMail(st Station, cfg Config, now time.Time) (time.Duration, bool) {
	if !st.Counted || st.Eligible <= 0 {
		return 0, false
	}
	arrived := st.eligibleArrived
	if arrived.IsZero() && st.OldestEligibleUnreadAgeSeconds > 0 {
		arrived = now.Add(-seconds(st.OldestEligibleUnreadAgeSeconds))
	}
	if arrived.IsZero() {
		return 0, false
	}
	oldest := now.Sub(arrived)
	if oldest <= cfg.LivenessWindow {
		return 0, false
	}
	if !st.lastReadAt.IsZero() && !st.lastReadAt.Before(arrived) {
		return 0, false
	}
	return oldest, true
}

func expiredBeadLease(st Station, cards map[string]*Card, now time.Time) (*Card, time.Time) {
	var best *Card
	var bestExp time.Time
	for _, id := range st.Now {
		card, ok := cards[id]
		if !ok || card.Stage != StageInProgress {
			continue
		}
		for _, item := range card.Items {
			if item.Ref.Kind != RefBead || item.State != StateActive {
				continue
			}
			for _, ev := range item.Evidence {
				if ev.Field != FieldLeaseExpiresAt || ev.At.IsZero() || !ev.At.Before(now) {
					continue
				}
				if best == nil || ev.At.Before(bestExp) || (ev.At.Equal(bestExp) && card.ID < best.ID) {
					best, bestExp = card, ev.At
				}
			}
		}
	}
	return best, bestExp
}

func handleActiveElsewhere(stations []Station, st Station, window time.Duration, now time.Time) bool {
	for _, other := range stations {
		if other.Handle != st.Handle || other.Session == st.Session {
			continue
		}
		if other.State == StationWorking {
			return true
		}
		if latest := seatLatestEvidence(other); !latest.IsZero() && now.Sub(latest) <= window {
			return true
		}
	}
	return false
}

func overdueAge(d time.Duration) string {
	mins := int(d / time.Minute)
	if mins < 1 {
		mins = 1
	}
	return fmt.Sprintf("overdue %d min", mins)
}

// withdrawWords is the page sentence for the owner's withdrawal: its command
// needs the owner's reason, so the page does not copy it.
const withdrawWords = "You can withdraw the request in the terminal. It needs your reason."

type seatWithdrawals struct {
	count int
	byKey map[string]*openWorkAsk
	bulk  map[string]string
}

// One opener can have several recipients. Index by recipient first and
// count every eligible obligation, including those without a silence row.
func indexWithdrawals(asks []openWorkAsk) map[Participant]*seatWithdrawals {
	seats := make(map[Participant]*seatWithdrawals)
	for i := range asks {
		ask := &asks[i]
		if ask.Owner.Project != "" || ask.Thread == "" || ask.Requester == "" || !filepath.IsAbs(ask.root) || hasControl(ask.root) {
			continue
		}
		seat := seats[ask.Owner]
		if seat == nil {
			seat = &seatWithdrawals{byKey: make(map[string]*openWorkAsk)}
			seats[ask.Owner] = seat
		}
		seat.count++
		seat.byKey[ask.Key] = ask
	}
	return seats
}

// Silence selects copy-only advice. A bulk command belongs to one seat
// and root for this check only. The next check revalidates the root.
func (seat *seatWithdrawals) advise(p *Problem, identities projectIdentityCache) {
	if seat == nil {
		return
	}
	ask := seat.byKey[p.Request]
	if ask == nil {
		return
	}
	p.words, p.manual = p.Text, withdrawWords
	if seat.count >= 3 {
		p.fix = seat.bulk[ask.root]
		if p.fix == "" {
			if seat.bulk == nil {
				seat.bulk = make(map[string]string)
			}
			p.fix = projectCommandCached(identities, ask.root, ask.Owner.Session, reservedHuman, []string{
				"amq", "thread", "settle", "--me", "user", "--owed-by", ask.Owner.Handle, "--all-requesters", "--reason", "<reason>",
			})
			seat.bulk[ask.root] = p.fix
		}
		p.Text += "; withdraw all (owner): " + p.fix + " (dry run; append --yes to write)"
		return
	}
	p.fix = projectCommandCached(identities, ask.root, ask.Owner.Session, reservedHuman, []string{
		"amq", "thread", "settle", "--me", "user", "--requester", ask.Requester, "--thread", ask.Thread,
		"--owed-by", ask.Owner.Handle, "--older-than", "0", "--reason", "<reason>",
	})
	p.Text += "; withdraw (owner): " + p.fix + " (" + projectFolderHint + ")"
}

func checkSeatSilentOnWork(m Model, st Station, seat, dialogSeat string, cards map[string]*Card, cfg Config, now time.Time) []Problem {
	switch st.State {
	case StationDialog, StationModelError, StationLimit, StationStalled:
		return nil
	case StationUnknown:
		if !st.Counted {
			return nil
		}
	}
	workAsks := openWorkForSeat(m, st)
	expiredCard, leaseExp := expiredBeadLease(st, cards, now)
	if expiredCard != nil && st.HandleSessions > 0 && handleActiveElsewhere(m.Stations, st, cfg.LivenessWindow, now) {
		expiredCard, leaseExp = nil, time.Time{}
	}
	if len(workAsks) == 0 && expiredCard == nil {
		return nil
	}
	// A seat that stays in one turn past liveness_window without draining
	// wake-eligible unread mail stays Working (or NotMeasured/Unknown) and
	// never triggers StationStalled; catch it here while it holds work.
	if st.State != StationOff {
		if oldestEligible, undrained := seatUndrainedMail(st, cfg, now); undrained {
			unread := unreadLine(st.Eligible, oldestEligible, st.Passive)
			unblocked := slices.DeleteFunc(slices.Clone(workAsks), func(ask openWorkAsk) bool { return ask.blocked })
			if len(unblocked) > 0 {
				var out []Problem
				for _, ask := range unblocked {
					kind := workKindLabel(ask.Kind)
					subject := cleanTitle(ask.Subject)
					out = append(out, Problem{
						Kind:      ProblemSeatSilentOnWork,
						Session:   st.Session,
						Handle:    st.Handle,
						Request:   ask.Key,
						Text:      fmt.Sprintf("%s holds open %s %q with %s undrained (no drain since mail arrived)", dialogSeat, kind, subject, unread),
						seatNudge: fmt.Sprintf("Open %s %q: %s undrained. Run `amq drain --for-turn`, then reply with status.", kind, subject, unread),
					})
				}
				return out
			}
			if expiredCard == nil {
				return nil
			}
			title := cleanTitle(expiredCard.Title)
			return []Problem{{
				Kind:      ProblemSeatSilentOnWork,
				Session:   st.Session,
				Handle:    st.Handle,
				CardID:    expiredCard.ID,
				Text:      fmt.Sprintf("%s holds %s (bead lease expired %s ago) with %s undrained (no drain since mail arrived)", seat, title, age(now.Sub(leaseExp)), unread),
				seatNudge: fmt.Sprintf("Bead lease for %s expired %s ago; %s undrained. Finish or pause the turn, run `amq drain --for-turn`, and post status.", title, age(now.Sub(leaseExp)), unread),
			}}
		}
	}
	if st.State == StationWorking {
		return nil
	}
	latest := seatLatestEvidence(st)
	if !latest.IsZero() && now.Sub(latest) <= cfg.LivenessWindow {
		return nil
	}
	silenceClause := "with no activity observed"
	if !latest.IsZero() {
		silenceClause = "and shows no mail or usage for " + age(now.Sub(latest))
	}
	var out []Problem
	for _, ask := range workAsks {
		if ask.blocked || ask.Opened.IsZero() || now.Sub(ask.Opened) <= cfg.LivenessWindow {
			continue
		}
		kind := workKindLabel(ask.Kind)
		subject := cleanTitle(ask.Subject)
		openedAge := age(now.Sub(ask.Opened))
		out = append(out, Problem{
			Kind:      ProblemSeatSilentOnWork,
			Session:   st.Session,
			Handle:    st.Handle,
			Request:   ask.Key,
			Text:      fmt.Sprintf("%s holds open %s %q (%s) %s", dialogSeat, kind, subject, openedAge, silenceClause),
			seatNudge: fmt.Sprintf("Open %s %q, opened %s ago. Run `amq drain --for-turn`, post status, or report a blocker.", kind, subject, openedAge),
		})
	}
	if len(out) > 0 {
		return out
	}
	if expiredCard != nil {
		title := cleanTitle(expiredCard.Title)
		expiredAge := age(now.Sub(leaseExp))
		return []Problem{{
			Kind:      ProblemSeatSilentOnWork,
			Session:   st.Session,
			Handle:    st.Handle,
			CardID:    expiredCard.ID,
			Text:      fmt.Sprintf("%s holds %s with bead lease expired %s ago %s", seat, title, expiredAge, silenceClause),
			seatNudge: fmt.Sprintf("Bead lease for %s expired %s ago, inactive. Heartbeat or post status, or unclaim if stopped.", title, expiredAge),
		}}
	}
	return nil
}

func claimBeadCommand(card Card) string {
	for _, a := range card.Actions {
		if a.Label == "claim bead" && a.IsContext() {
			return a.Command
		}
	}
	return ""
}

// claimCommandForSeat binds the card's claim action to the target seat's
// validated AMQ handle so claiming never falls back to a shared git/OS user.
func claimCommandForSeat(card Card, handle string) string {
	for _, a := range card.Actions {
		if a.Label != "claim bead" || !a.IsContext() {
			continue
		}
		if validHandle(handle) && a.root != "" && len(a.Argv) >= 7 && a.Argv[0] == "sh" && a.Argv[1] == "-c" && a.Argv[2] == seatClaimExec {
			command := "bd --actor " + seatActorLiteral + " " + Quote(a.Argv[4:])
			return projectBeadCommand(a.root, a.session, handle, command)
		}
		return a.Command
	}
	return ""
}

func unassignedReadyBeads(m Model) []Card {
	parents := map[taskRef]bool{}
	for _, column := range m.Columns {
		for _, card := range column.Cards {
			for _, item := range card.Items {
				if item.Source != "beads" || item.State == StateDone || item.State == StatePlanned {
					continue
				}
				for _, relation := range item.Relations {
					if !relation.Inferred && relation.Basis == "parent-child" && relation.To.Kind == RefBead {
						parents[taskRef{item.Namespace, relation.To}] = true
					}
				}
			}
		}
	}
	var out []Card
	for _, column := range m.Columns {
		if column.ID != ColumnUnclaimed {
			continue
		}
		for _, card := range column.Cards {
			if len(card.Owners) > 0 || isEpic(card) || isKnownParent(card, parents) || claimBeadCommand(card) == "" {
				continue
			}
			isOpenBead := false
			for _, item := range card.Items {
				if item.Ref.Kind == RefBead && item.State == StateOpenUnowned {
					isOpenBead = true
					break
				}
			}
			if isOpenBead {
				out = append(out, card)
			}
		}
	}
	slices.SortFunc(out, func(a, b Card) int {
		ap, ak := recordedPriority(a)
		bp, bk := recordedPriority(b)
		if ak != bk {
			if ak {
				return -1
			}
			return 1
		}
		if ap != bp {
			return cmp.Compare(ap, bp)
		}
		as, bs := a.Reason.Since, b.Reason.Since
		if as.IsZero() != bs.IsZero() {
			if !as.IsZero() {
				return -1
			}
			return 1
		}
		if !as.Equal(bs) {
			if as.Before(bs) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

func idleSeatParticipants(seats []Station) []Participant {
	out := make([]Participant, 0, len(seats))
	for _, seat := range seats {
		out = append(out, Participant{Session: seat.Session, Handle: seat.Handle})
	}
	return out
}

// A fresh board publication may still contain an old cached GitHub read.
func reconciliationSourcesReady(m Model, cfg Config, now time.Time) bool {
	var github, beads bool
	for _, src := range m.Sources {
		if src.Name != "github" && src.Name != "beads" {
			continue
		}
		if src.Status != StatusOK || src.Partial || src.ReadFailed || src.ObservedAt.IsZero() ||
			src.ObservedAt.After(now) || now.Sub(src.ObservedAt) > FreshnessWindow(cfg) {
			return false
		}
		if src.Name == "github" {
			github = true
		} else {
			beads = true
		}
	}
	return github && beads
}

// Flow already joined the linked PRs. A closed issue or a merge into a stack
// branch can also place a card in Shipped, so require the actual merge facts.
func mergedPROpenBead(card Card, now time.Time) (Problem, bool) {
	if len(card.Items) == 0 {
		return Problem{}, false
	}
	bead := card.Items[0]
	if bead.Ref.Kind != RefBead || bead.Source != "beads" || evidenceValue(bead, "status") != "in_progress" {
		return Problem{}, false
	}
	var candidates []string
	number := ""
	pastGrace := false
	for _, it := range card.Items {
		if it.Source != "github" || ForgeType(it) != ForgePullRequest {
			continue
		}
		if it.State != StateDone {
			return Problem{}, false
		}
		pr, ok := radarFromItem(it)
		if !ok || pr.mergedAt.IsZero() || evidenceValue(it, "default_base_merge") != "true" {
			continue
		}
		number = fmt.Sprint(pr.number)
		candidates = append(candidates, pr.repo+"#"+number)
		pastGrace = pastGrace || now.Sub(pr.mergedAt) > 10*time.Minute
	}
	if !pastGrace {
		return Problem{}, false
	}
	manual := ""
	if len(candidates) > 1 {
		slices.Sort(candidates)
		number = "<accepted-PR-number>"
		manual = "The coordinator finishes it with the pull request that was accepted."
	}
	fix := "amq dispatch finish " + bead.Ref.ID + " --pr " + number
	head := fmt.Sprintf("%s (%s) is still in progress after a default-branch merge: %s. Verify any pending live acceptance, ", bead.Ref.ID, cleanTitle(card.Title), strings.Join(candidates, ", "))
	return Problem{Kind: ProblemMergedPROpenBead, CardID: card.ID,
		Text:   head + "run `" + fix + "` for the accepted PR, or track a follow-up repair PR.",
		words:  head + "finish it for the accepted PR, or track a follow-up repair PR.",
		fix:    fix,
		manual: manual}, true
}

// mergedReviewProblems turns open exact-head merged review requests into one
// concise line per (requester, merged PR) naming amq thread settle
// --stale-resolved, instead of nudging the reviewer or offering owner
// withdrawal.
func mergedReviewProblems(m Model) []Problem {
	if len(m.mergedReviews) == 0 {
		return nil
	}
	type groupKey struct {
		requester Participant
		prRef     string
	}
	var order []groupKey
	groups := map[groupKey][]mergedReviewAsk{}
	for _, mr := range m.mergedReviews {
		if mr.Requester.Project != "" || mr.Requester.Handle == "" {
			continue
		}
		k := groupKey{requester: mr.Requester, prRef: mr.PR.RefID}
		if _, exists := groups[k]; !exists {
			order = append(order, k)
		}
		groups[k] = append(groups[k], mr)
	}
	out := make([]Problem, 0, len(order))
	for _, k := range order {
		items := groups[k]
		first := items[0]
		keys := make([]string, 0, len(items))
		ids := make([]string, 0, len(items))
		for _, it := range items {
			keys = append(keys, it.Key)
			ids = append(ids, it.ID)
		}
		cmd := projectCommand(first.root, first.Requester.Session, first.Requester.Handle,
			[]string{"amq", "thread", "settle", "--stale-resolved", "--me", first.Requester.Handle})
		reqLabel := participantLabel(first.Requester)
		var words string
		if len(items) == 1 {
			words = fmt.Sprintf("Merged %s#%d at %s settles %s's review request to %s (%s)",
				first.PR.Repo, first.PR.Number, shortCommitOID(first.PR.MergeCommit),
				reqLabel, participantLabel(first.Owner), first.ID)
		} else {
			words = fmt.Sprintf("Merged %s#%d at %s settles %d review requests from %s (%s)",
				first.PR.Repo, first.PR.Number, shortCommitOID(first.PR.MergeCommit),
				len(items), reqLabel, strings.Join(ids, ", "))
		}
		out = append(out, Problem{
			Kind:    ProblemMergedPRReviewOpen,
			Session: first.Requester.Session,
			Handle:  first.Requester.Handle,
			CardID:  fmt.Sprintf("%s#%d@%s", first.PR.Repo, first.PR.Number, first.PR.MergeCommit),
			Request: strings.Join(keys, ","),
			Text:    words + "; run: " + cmd,
			words:   words,
			fix:     cmd,
		})
	}
	return out
}
