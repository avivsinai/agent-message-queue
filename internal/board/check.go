package board

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// ProblemKind names one rule of Check.
type ProblemKind string

const (
	ProblemSeatStalled    ProblemKind = "seat_stalled"
	ProblemSeatAtLimit    ProblemKind = "seat_at_limit"
	ProblemAccountNearCap ProblemKind = "account_near_cap"
	ProblemReadyNotBegun  ProblemKind = "ready_not_started"
	ProblemNotWorked      ProblemKind = "in_progress_not_worked"
	ProblemReplyOverdue   ProblemKind = "reply_overdue"
	ProblemNewsOverdue    ProblemKind = "news_overdue"
	ProblemBoardStale     ProblemKind = "board_stale"
	ProblemSourceFailed   ProblemKind = "source_failed"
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
)

// Incident identifies one delivered observation. Changing rendered prose,
// an age, or a limit's example card does not create another incident.
func (p Problem) Incident() string {
	parts := []string{string(p.Kind)}
	switch p.Kind {
	case ProblemSeatStalled, ProblemSeatAtLimit:
		parts = append(parts, p.Session, p.Handle)
	case ProblemAccountNearCap:
		// A provider's reset timestamp can move by a second inside one
		// period. A below-cap pass clears the delivered record instead.
		parts = append(parts, p.Account)
	case ProblemSourceFailed:
		parts = append(parts, p.Source)
	case ProblemSeatWaitsOnDialog:
		// CardID is the marker's own opened_at as parsed, never derived
		// from a read time: one prompt notices once; a later prompt on
		// the same seat notices again. A marker with no opened_at shares
		// the "unknown" key, so one incident covers it.
		parts = append(parts, p.Session, p.Handle, p.CardID)
	case ProblemReadyNotBegun, ProblemNotWorked, ProblemDecisionWithoutOptions, ProblemDoorWithoutGo, ProblemIdleSeatReadyWork:
		parts = append(parts, p.Session, p.Handle, p.CardID)
	case ProblemReplyOverdue, ProblemNewsOverdue:
		parts = append(parts, p.Request)
	case ProblemBoardStale, ProblemReadyQueueLow:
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
	Source  string      `json:"source,omitempty"`
	// Account and ResetsAt carry an account problem's identity: one
	// notice per account per reset period.
	Account  string     `json:"account,omitempty"`
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	Text     string     `json:"text"`
	// summary puts the reply deadline and subject ahead of routing detail.
	summary          string
	readyTitle       string
	readyWait        time.Duration
	claimCommand     string
	idleHandles      []string
	ambiguousSession bool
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

func Check(m Model, cfg Config, now time.Time) ([]Problem, error) {
	return check(m, cfg, cfg.ReadyGrace, now)
}

// check evaluates readiness at a supplied grace without changing Check's
// public threshold. Unexported routing fields never enter Problem's JSON.
func check(m Model, cfg Config, readyGrace time.Duration, now time.Time) ([]Problem, error) {
	if err := CheckFreshnessAt(Snapshot{Generation: m.Generation, PublishedAt: m.PublishedAt}, cfg, now, m.freshness); err != nil {
		return nil, err
	}
	type cardAt struct{ card *Card }
	cards := map[string]cardAt{}
	for col := range m.Columns {
		for i := range m.Columns[col].Cards {
			c := &m.Columns[col].Cards[i]
			cards[c.ID] = cardAt{card: c}
		}
	}
	problems := []Problem{}
	for _, src := range m.Sources {
		if !src.ReadFailed {
			// Partial coverage is a successful read with named limits;
			// disabled has no source error of its own.
			continue
		}
		text := fmt.Sprintf("source %s did not read: %s; the board may miss its cards", src.Name, clean(sourceGap(src).Gap))
		problems = append(problems, Problem{Kind: ProblemSourceFailed, Source: src.Name, Text: text})
	}
	problems = append(problems, accountNearCap(m, now)...)
	seen := map[string]bool{}
	add := func(st Station, kind ProblemKind, id string, text string) *Problem {
		key := string(kind) + "\x00" + st.Handle + "\x00" + id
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
	addSeat := func(st Station, id, text string) *Problem {
		problem := Problem{Kind: ProblemSeatWaitsOnDialog, Session: st.Session, Handle: st.Handle, CardID: id, Text: text}
		problems = append(problems, problem)
		return &problems[len(problems)-1]
	}
	readyBeads := unassignedReadyBeads(m)
	var idleSeats []Station
	var idleLabels []string
	var idleHandles []string
	seenIdleLabel := map[string]bool{}
	seenIdleHandle := map[string]bool{}
	for _, st := range m.Stations {
		seat := st.Handle
		if st.HandleSessions == 0 && st.Session != "" {
			seat = st.Session + "/" + seat
		}
		dialogSeat := st.Handle
		if st.Session != "" {
			dialogSeat = st.Session + "/" + dialogSeat
		}
		if d := st.Dialog; d != nil && (d.State == "open" || d.State == "unconfirmed") {
			if wait := now.Sub(d.OpenedAt); !d.OpenedAt.IsZero() && wait > cfg.DialogWait {
				text := fmt.Sprintf("%s waits on a prompt, %s", dialogSeat, age(wait))
				if d.State == "unconfirmed" {
					text = fmt.Sprintf("%s may still wait on a prompt, opened %s ago, not confirmed", dialogSeat, age(wait))
				}
				addSeat(st, d.OpenedAt.UTC().Format(time.RFC3339), text)
			} else if d.State == "unconfirmed" && d.OpenedAt.IsZero() {
				// A marker with no opened_at (a corrupt one) shares one
				// unknown key per seat, so it notices once, not again.
				addSeat(st, "unknown",
					fmt.Sprintf("%s may still wait on a prompt, opened at an unknown time, not confirmed", dialogSeat))
			}
		}
		switch st.State {
		case StationStalled:
			add(st, ProblemSeatStalled, "", fmt.Sprintf("%s: unread mail waits and the seat shows no activity since it arrived (%s)", seat, st.StateWhy))
		case StationLimit:
			if len(st.Now) > 0 {
				first := st.Now[0]
				title := first
				if row, ok := cards[first]; ok {
					title = row.card.Title
				}
				add(st, ProblemSeatAtLimit, first, fmt.Sprintf("%s is at its plan limit and owns %d current card(s), first: %s", seat, len(st.Now), title))
			}
		case StationQuiet, StationOff, StationNotMeasured:
			// A free seat has no card in progress. A seat whose work is not
			// measured never reads as neglecting ready work; its unread-mail
			// stall, above, is evidence by itself.
			hasStarted := false
			hasReady := false
			for _, id := range st.Now {
				if row, ok := cards[id]; ok {
					switch row.card.Stage {
					case StageInProgress:
						hasStarted = true
					case StageReady:
						hasReady = true
					}
				}
			}
			for _, id := range st.Now {
				row, ok := cards[id]
				if !ok {
					continue
				}
				card := row.card
				title := card.Title
				switch card.Stage {
				case StageReady:
					if st.WorkMeasured && !hasStarted && st.readyNeglected(*card, readyGrace, now) {
						added := add(st, ProblemReadyNotBegun, id, fmt.Sprintf("%s is %s and has ready work unstarted for %s with no activity in that time: %s", seat, st.State.Title(), age(now.Sub(st.readySince(*card))), title))
						if added != nil {
							added.readyTitle, added.readyWait = title, now.Sub(st.readySince(*card))
						}
					}
				case StageInProgress:
					if st.workObserved() && !card.StageSince.IsZero() && now.Sub(card.StageSince) > cfg.LivenessWindow {
						add(st, ProblemNotWorked, id, fmt.Sprintf("%s is in progress for %s, and its owner %s shows no work for %s (%s)", title, age(now.Sub(card.StageSince)), seat, age(now.Sub(st.WorkActivity)), st.StateWhy))
					}
				}
			}
			if st.Wake.Live && (st.State == StationQuiet || st.State == StationNotMeasured) && st.Eligible == 0 && !hasStarted && !hasReady && !hasOpenTodo(m, st) {
				idleSeats = append(idleSeats, st)
				if !seenIdleLabel[seat] {
					seenIdleLabel[seat] = true
					idleLabels = append(idleLabels, seat)
				}
				if !seenIdleHandle[st.Handle] {
					seenIdleHandle[st.Handle] = true
					idleHandles = append(idleHandles, st.Handle)
				}
			}
		}
	}
	if len(idleSeats) > 0 {
		if len(readyBeads) > 0 {
			top := readyBeads[0]
			for _, st := range idleSeats {
				seat := st.Handle
				if st.HandleSessions == 0 && st.Session != "" {
					seat = st.Session + "/" + seat
				}
				claimCmd := claimCommandForSeat(top, st.Handle)
				added := add(st, ProblemIdleSeatReadyWork, top.ID, fmt.Sprintf("%s is %s with no active work while ready work waits: %s (%s)", seat, st.State.Title(), cleanTitle(top.Title), claimCmd))
				if added != nil {
					added.readyTitle = top.Title
					added.claimCommand = claimCmd
				}
			}
		} else if beadsSourceHealthy(m.Sources) {
			slices.Sort(idleLabels)
			slices.Sort(idleHandles)
			verb := "is"
			if len(idleLabels) > 1 {
				verb = "are"
			}
			problems = append(problems, Problem{
				Kind:        ProblemReadyQueueLow,
				Text:        fmt.Sprintf("no unassigned ready beads remain while %s %s idle with no active card or open todo", strings.Join(idleLabels, ", "), verb),
				idleHandles: idleHandles,
			})
		}
	}
	for _, ask := range m.Asks {
		if ask.ReplyBy.IsZero() || !ask.ReplyBy.Before(now) {
			continue
		}
		// A requester this project cannot route to cannot be answered by
		// anyone here; the fact shows once per project on the Requests view
		// and the Floor, so it is never a check problem.
		if requesterUnreachable(ask, m.UnreachableRequesters) {
			continue
		}
		wait := age(now.Sub(ask.ReplyBy))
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
				Text: fmt.Sprintf("%s waits on a decision, and no question carries its options: the owner cannot answer it", cleanTitle(card.Title)),
			})
		}
	}
	// A one-way-door task that reached review or shipped without an answered
	// question that names it is a floor problem, once per task.
	problems = append(problems, doorWithoutGo(m)...)
	for _, ask := range m.Asks {
		if ask.NewsBy.IsZero() || !ask.NewsBy.Before(now) || ask.OwnerReplied {
			continue
		}
		// An unreachable requester is one fact, never an agent's news debt.
		if requesterUnreachable(ask, m.UnreachableRequesters) {
			continue
		}
		owner, subject, wait := participantLabel(ask.Owner), cleanTitle(ask.Subject), age(now.Sub(ask.NewsBy))
		problem := Problem{Kind: ProblemNewsOverdue, Request: ask.Key,
			Text:    fmt.Sprintf("no reply seen from %s about %s: %s", owner, subject, wait),
			summary: fmt.Sprintf("%s · %s · %s", owner, wait, subject)}
		if !ask.Human {
			problem.Handle, problem.Session = ask.Owner.Handle, ask.Owner.Session
		}
		problems = append(problems, problem)
	}
	slices.SortStableFunc(problems, func(a, b Problem) int {
		return cmp.Compare(problemSeverity(a.Kind), problemSeverity(b.Kind))
	})
	return problems, nil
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
	case ProblemSeatWaitsOnDialog:
		return 4
	case ProblemSeatAtLimit:
		return 5
	case ProblemAccountNearCap:
		return 6
	case ProblemSeatStalled:
		return 7
	case ProblemDecisionWithoutOptions:
		return 8
	case ProblemNotWorked:
		return 9
	case ProblemReadyNotBegun:
		return 10
	case ProblemIdleSeatReadyWork:
		return 11
	case ProblemReadyQueueLow:
		return 12
	case ProblemReplyOverdue:
		return 13
	case ProblemNewsOverdue:
		return 14
	default:
		return 15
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

func hasOpenTodo(m Model, st Station) bool {
	for p := range m.openTodos {
		if p.Project == "" && p.Handle == st.Handle && (st.HandleSessions > 0 || p.Session == st.Session) {
			return true
		}
	}
	for _, ask := range m.Asks {
		if !ask.Human && ask.Kind == "todo" && ask.Owner.Project == "" && ask.Owner.Handle == st.Handle && (st.HandleSessions > 0 || ask.Owner.Session == st.Session) {
			return true
		}
	}
	return false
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
		if validHandle(handle) && len(a.Argv) >= 7 && a.Argv[0] == "sh" && a.Argv[1] == "-c" && a.Argv[2] == seatClaimExec {
			argv := make([]string, 0, 3+len(a.Argv)-4)
			argv = append(argv, "bd", "--actor", handle)
			argv = append(argv, a.Argv[4:]...)
			return Quote(argv)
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
