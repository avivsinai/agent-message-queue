package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// InputRunner supplies input to one command while retaining the pinned
// environment and command bounds. Every send obtains a fresh text reader.
type InputRunner interface {
	WithInput(io.Reader) Runner
}

// StreamRunner streams stdout of one command up to maxOut bytes into consume
// without buffering the full output in memory.
type StreamRunner interface {
	RunStream(ctx context.Context, dir string, argv []string, maxOut int, consume func(io.Reader) error) error
}

const (
	dialogOwnerReminderInterval = time.Hour
	dialogOwnerNoticeLimit      = 3
)

// NotifyPlan carries an independently resolved live route and the snapshot's
// store. Sender and Recipients are explicit handles, not ambient seats.
// Published may hold a just-committed snapshot; Notify uses it only while the
// committed snapshot and journal still match.
type NotifyPlan struct {
	// AfterServiceGap holds time-based notices and transient source failures for one watch pass.
	AfterServiceGap bool
	// PRHeadOpen confirms current open/head evidence immediately before an
	// undelivered merge-readiness notice. Nil or false withholds that notice.
	PRHeadOpen func(context.Context, string, int, string) bool
	// SuppressPRReadiness holds merge-readiness alerts while a queued source
	// acquisition can change terminal PR state. Other floor checks still run.
	SuppressPRReadiness bool
	// DispatchNext is the command layer's fresh project dispatch.lead fact.
	// It selects only the idle-seat remedy, not the availability of work.
	DispatchNext bool
	// PullWork reads the project lead and the first claimable fleet item.
	PullWork func(context.Context) (lead, item string, err error)
	// RemoteOpenDialogs returns the machine's currently open, posted,
	// answerable remote dialogs at notice time for owner-only dialog alerts.
	// Nil or errors fall back to locate-seat with no remote claim.
	RemoteOpenDialogs func(context.Context) ([]RemoteOpenDialog, error)
	Sender, Session   string
	Recipients        []string
	Roster            []RosterEntry
	Env               Env
	Store             Store
	Config            Config
	Published         *Snapshot
	Obligations       *ObligationState
	// Memo retains the immutable request graph across quiet floor ticks.
	Memo *RequestMemo
	Now  func() time.Time
	// DiskFree reads the current queue-root volume. nil names no disk cause.
	DiskFree  DiskFreeFunc
	Projected func(Snapshot, time.Time) Model
}

func (p NotifyPlan) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

type NotifyReport struct {
	State     Snapshot
	Model     Model
	Problems  []Problem
	Err       error
	NoticeErr error
	// Evaluated reports that a real projection was produced under the lock.
	Evaluated bool
}

type deliveredEntry struct {
	Incident      string    `json:"incident"`
	To            string    `json:"to"`
	Session       string    `json:"session"`
	OriginSession string    `json:"origin_session,omitempty"`
	OriginSet     bool      `json:"origin_set,omitempty"`
	SentAt        time.Time `json:"sent_at,omitzero"`
	ResetsAt      time.Time `json:"resets_at,omitzero"`
}

type deliveredSet struct {
	Sent []deliveredEntry `json:"sent"`
}

// SessionDescription names the base queue or one named session in diagnostics.
func SessionDescription(name string) string {
	if name == "" {
		return "the base session"
	}
	return "session " + name
}

// ValidateNotifyRoster checks all notice identities against one live session.
func ValidateNotifyRoster(session, sender string, recipients []string, roster []RosterEntry) error {
	unknown := map[string]bool{}
	for _, handle := range append([]string{sender}, recipients...) {
		if unknown[handle] {
			return fmt.Errorf("floor identities must be distinct: %s", handle)
		}
		unknown[handle] = true
	}
	for _, entry := range roster {
		if entry.Session == session && entry.ValidHandle {
			delete(unknown, entry.Handle)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("notify handle is not in %s: %s", SessionDescription(session), strings.Join(notifySortedKeys(unknown), ", "))
	}
	return nil
}

// Notify validates every handle before its first send, under the live route,
// not under a stale snapshot. The store lock covers the entire run. Each pair
// is written atomically after its send succeeds. A crash between a send and
// its record sends that one notice again on the next run.
func Notify(ctx context.Context, plan NotifyPlan) NotifyReport {
	if plan.DiskFree == nil {
		plan.DiskFree = DiskFreeQueueRoot
	}
	if err := plan.Store.safeDirectory(); err != nil {
		return NotifyReport{Err: err}
	}
	if err := ValidateNotifyRoster(plan.Session, plan.Sender, plan.Recipients, plan.Roster); err != nil {
		return NotifyReport{Err: err}
	}
	if err := plan.Store.ensureDeliveredDir(); err != nil {
		return NotifyReport{Err: err}
	}
	var report NotifyReport
	err := lock.WithExclusiveFileLockUntil(filepath.Join(plan.Store.Dir, "notify.lock"), func() bool { return ctx.Err() != nil }, func() error {
		var held Snapshot
		if plan.Published != nil {
			held = *plan.Published
		}
		readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var state Snapshot
		var readErr error
		if plan.Obligations != nil {
			state, readErr = plan.Store.readWatchView(readCtx, held)
		} else {
			state, readErr = plan.Store.readPublication(readCtx, held, false)
		}
		report.State = state
		if readErr == nil {
			now := plan.now()
			if plan.Projected != nil {
				report.Model = plan.Projected(state, now)
			} else if plan.Obligations != nil {
				report.Model = state.ProjectCheckCached(plan.Config, now, plan.Store.Freshness(), plan.Obligations, plan.Memo)
			} else {
				report.Model = state.ProjectCheck(plan.Config, now, plan.Store.Freshness())
			}
			if err := state.EvidenceError(); err != nil {
				readErr = err
			} else {
				report.Problems, report.Err = CheckDispatchWithDisk(report.Model, plan.Config, report.Model.GeneratedAt, plan.DispatchNext, plan.DiskFree(plan.Store.BaseRoot))
			}
			report.Evaluated = readErr == nil
		}
		if len(plan.Recipients) == 0 {
			if readErr != nil {
				report.Err = readErr
			}
			return nil
		}
		delivered, err := plan.Store.readDelivered()
		if err != nil {
			return err
		}
		origins := deliveryOrigins(delivered)
		for entry, sentAt := range delivered {
			if entry.OriginSet {
				delete(delivered, entry)
				delivered[deliveryKey(entry)] = sentAt
			}
		}
		// A read timeout or cancellation is a transient pass outcome, not a
		// stale board: the watcher may still be publishing. It still skips
		// delivery, pruning, and migration (the model was not evaluated) and
		// retains delivered pairs. A transient timeout is logged once through
		// report.Err and emits no board_stale. But silence must not be
		// unbounded: if consecutive read timeouts persist past cfg.StaleAfter
		// (a stuck lock or broken store that no other path reports), the floor
		// reports board_stale naming read_timeout. The delivered ledger
		// deduplicates it (retrying a failed send, suppressing a repeat once
		// delivered, pruning on clean recovery), and the streak resets as soon
		// as a pass reads cleanly. Genuine staleness (an absent, corrupt, or
		// partly replaced snapshot) still reports board_stale.
		readTimedOut := errors.Is(readErr, context.DeadlineExceeded) || errors.Is(readErr, context.Canceled)
		now := plan.now()
		// Reset the consecutive-timeout streak on a clean read.
		if plan.Obligations != nil && readErr == nil {
			plan.Obligations.readTimeoutSince = time.Time{}
		}
		staleAfter := plan.Config.StaleAfter
		if staleAfter <= 0 {
			staleAfter = DefaultConfig().StaleAfter
		}
		stale := readErr != nil || report.Err != nil
		problems := slices.Clone(report.Problems)
		if stale {
			report.Err = errors.New("the board snapshot is absent or stale; run amq-board sync")
			if readErr != nil {
				report.Err = readErr
			}
			if readTimedOut {
				// Timeout: deliver nothing and emit no board_stale while the
				// streak is within the stale bound. Past the bound, surface
				// board_stale and let the delivered ledger deduplicate it.
				problems = nil
				if plan.Obligations != nil {
					if plan.Obligations.readTimeoutSince.IsZero() {
						plan.Obligations.readTimeoutSince = now
					}
					if now.Sub(plan.Obligations.readTimeoutSince) > staleAfter {
						problems = []Problem{{Kind: ProblemBoardStale, Text: "The board snapshot reads kept timing out (read_timeout) past the stale bound; run amq-board sync."}}
					}
				}
			} else {
				problems = []Problem{{Kind: ProblemBoardStale, Text: "The board snapshot is absent or stale; run amq-board sync."}}
			}
		}
		canPrune := !stale
		if !stale && migrateLegacyModelErrorDeliveries(delivered, report.Problems, plan.Session) {
			if err := plan.Store.writeDelivered(delivered, origins); err != nil {
				return err
			}
		}
		if !stale {
			for entry, deliveredAt := range delivered {
				problem, opened, ok := retainedDialogNotice(entry, deliveredAt, plan.Session, report.Model)
				if !ok {
					continue
				}
				for i := range report.Model.Stations {
					st := &report.Model.Stations[i]
					if st.Session == problem.Session && st.Handle == problem.Handle && (st.Dialog == nil || st.Dialog.State != "open" && st.Dialog.State != "unconfirmed") {
						st.Dialog = &SeatDialog{State: "unconfirmed", OpenedAt: opened}
						break
					}
				}
				report.Problems = append(report.Problems, problem)
			}
		}
		active := map[string]bool{}
		seenActiveSilentSeat := map[string]bool{}
		if !stale && migrateLegacySilentRequestDeliveries(delivered, report.Model.openWork, plan.Session) {
			if err := plan.Store.writeDelivered(delivered, origins); err != nil {
				return err
			}
		}
		var failures []error
		ownerAttempted := map[string]bool{}
		remoteDialogs := sync.OnceValue(func() []RemoteOpenDialog {
			if plan.RemoteOpenDialogs == nil {
				return nil
			}
			rows, err := plan.RemoteOpenDialogs(ctx)
			if err != nil {
				return nil
			}
			return rows
		})
		deliver := func(problem Problem, pair deliveredEntry, seatTargeted bool) error {
			if problem.Kind == ProblemSeatWaitsOnDialog && pair.To == reservedHuman {
				if matched, ok := matchRemoteOpenDialog(remoteDialogs(), plan.Store.BaseRoot, problem); ok {
					problem.noticeText = dialogOwnerRemoteNotice(problem.Text, Station{Session: problem.Session, Handle: problem.Handle}, matched)
				}
			}
			if err := notifySend(ctx, plan, pair.To, problem, seatTargeted); err != nil {
				return err
			}
			sentAt := plan.now()
			if problem.Kind == ProblemSeatWaitsOnDialog && pair.To == reservedHuman {
				if previous, old := delivered[pair]; old && !previous.IsZero() {
					history := pair
					history.Incident += "#reminder-" + previous.UTC().Format("20060102T150405.000000000Z")
					delivered[history] = previous
				}
			}
			delivered[deliveryKey(pair)] = sentAt
			if pair.OriginSet {
				origins[deliveryKey(pair)] = pair
			}
			return plan.Store.writeDelivered(delivered, origins)
		}
		type pullResult struct {
			lead string
			item string
			err  error
		}
		pullWork := sync.OnceValue(func() pullResult {
			if plan.PullWork == nil {
				return pullResult{}
			}
			lead, item, err := plan.PullWork(ctx)
			if err != nil {
				failures = append(failures, err)
				canPrune = false
			}
			return pullResult{lead: lead, item: item, err: err}
		})
		for _, problem := range problems {
			route, ok := noticeRoutes[problem.Kind]
			if !ok {
				return fmt.Errorf("floor problem has no notification route: %s", problem.Kind)
			}
			if plan.SuppressPRReadiness && (problem.Kind == ProblemPRReadyToMerge || problem.Kind == ProblemPRGreenNeedsApproval) {
				canPrune = false
				continue
			}
			if problem.Kind == ProblemFleetStalled && problem.CardID == modelOutageCause {
				// The outage replaces model-error notices, so it keeps their audience.
				route = noticeRoutes[ProblemSeatModelError]
			}
			if !stale && dormantProblem(report.Model, problem, now) {
				// Dormancy suppresses delivery, not incident identity or ledger
				// retention. Check keeps every obligation and its owner remedy.
				active[problem.Incident()] = true
				continue
			}
			if !stale && !activeProblemVisible(problem, seenActiveSilentSeat) {
				continue
			}
			if route == routeIdleQueue {
				// The notice names only seats that this lead can load. The
				// global floor check still reports other sessions' idle seats.
				seats := plan.ownIdleSeats(problem)
				if len(seats) == 0 {
					continue
				}
				problem.noticeText = readyQueueLowText(seats)
			}
			if !route.acceptsSession(problem.Session, plan.Session) {
				// Another lead's session owns this seat. The global floor check
				// still reports it, but this notifier does not alert another
				// session's lead.
				continue
			}
			if route == routeNews && len(plan.newsOverdueRecipients(problem)) == 0 {
				continue
			}
			if problem.Kind == ProblemSourceFailed {
				// A failed source can hide an ongoing incident for this pass.
				canPrune = false
			}
			pullable := false
			if route == routeIdleSeat {
				if slices.Contains(plan.Recipients, problem.Handle) {
					continue
				}
				if _, eligible := plan.readySeatRecipients(problem); eligible && beadsSourceHealthy(report.Model.Sources) {
					pulled := pullWork()
					if pulled.err != nil {
						continue
					}
					lead, item := pulled.lead, pulled.item
					if item != "" && lead != "" && lead != problem.Handle {
						problem.CardID = "bead:" + item
						problem.Text = fmt.Sprintf("%s is idle while fleet work is ready: %s. Run `amq dispatch next`", participantLabel(Participant{Session: problem.Session, Handle: problem.Handle}), item)
						pullable = true
					}
				}
			}
			incident := problem.Incident()
			if incident == "" {
				return fmt.Errorf("floor problem has no incident identity: %s", problem.Kind)
			}
			active[incident] = true
			if problem.Kind == ProblemPRReadyToMerge || problem.Kind == ProblemPRGreenNeedsApproval {
				// Terminal or moved-head evidence must not consume this incident:
				// a later genuinely open head at this SHA remains eligible once.
				var unread bool
				for _, recipient := range plan.Recipients {
					if _, sent := delivered[deliveryKey(plan.problemDeliveredPair(problem, recipient, false))]; !sent {
						unread = true
						break
					}
				}
				if unread && !confirmReadinessHead(ctx, plan, report.Model, problem) {
					// A terminal or moved head remains active without consuming
					// delivery. It must not hold unrelated delivered incidents open.
					continue
				}
			}
			if plan.AfterServiceGap {
				switch problem.Kind {
				case ProblemSeatSilentOnWork, ProblemNotWorked, ProblemReadyNotBegun, ProblemSourceFailed, ProblemSeatWakeDead, ProblemSeatStalled:
					continue
				case ProblemFleetStalled:
					// Quiet seats wait like the seat notices they replace. A shared model error does not.
					if problem.CardID == sharedStallCause {
						continue
					}
				}
			}
			if route == routeReview {
				// Incomplete review evidence can withhold dispatch while the same
				// head still needs its earlier reservation reconciled.
				active["review_request/"+incident] = true
			}
			if pr := problem.review; route == routeReview && pr != nil {
				if reviewer := plan.reviewRecipient(report.Model, pr.repo); reviewer != "" {
					pair := plan.deliveredPair("review_request/"+incident, reviewer)
					if err := plan.deliverReview(ctx, state, *pr, reviewer, pair, delivered, origins, now); err == nil {
						continue
					} else {
						failures = append(failures, err)
						problem.Text += ". Check the review thread before dispatching again."
					}
				} else {
					problem.Text += ". Designated reviewer unavailable; lead action needed."
				}
			}
			recipients, seatTargeted := plan.Recipients, false
			directReview := false
			switch route {
			case routeFloor, routeLocalFloor, routeIdleQueue:
				// Use the configured recipients.
			case routeFloorWithAffectedOwner:
				if problem.Kind == ProblemSeatAtLimit {
					problem.noticeText = atLimitOpenWorkNotice(problem.Text, report.Model, problem, now, plan.Sender)
				}
				if problem.Kind == ProblemSeatWaitsOnDialog {
					if st, found := stForProblem(report.Model, problem); found {
						problem.noticeText = dialogInspectionNotice(problem.Text, st)
					}
				}
				localSeat := !problem.ambiguousSession && problem.Session == plan.Session
				if localSeat && slices.Contains(recipients, problem.Handle) && !slices.Contains(recipients, reservedHuman) {
					recipients = append(slices.Clone(recipients), reservedHuman)
				}
			case routeFirstLead:
				if len(plan.Recipients) > 0 {
					recipients = plan.Recipients[:1]
				}
			case routeReview:
				directReview = true
				if problem.Handle != "" {
					recipients = plan.amqReviewRecipients(problem)
					if problem.Session == "" && plan.Session != "" && len(recipients) > 0 {
						problem.Text = fmt.Sprintf("Lead: forward this re-review to base-session reviewer %s. %s", problem.Handle, problem.Text)
						recipients = slices.Clone(plan.Recipients)
						directReview = false
					}
				}
			case routeBuilderCI:
				// An external contributor's unmapped login is not a mailbox.
				// The normal recipient check falls back to the configured lead.
				if problem.Handle != "" {
					recipients, seatTargeted = plan.readySeatRecipients(problem)
				}
			case routeReadySeat, routeSilentSeat:
				recipients, seatTargeted = plan.readySeatRecipients(problem)
			case routeIdleSeat:
				if pullable {
					recipients, seatTargeted = []string{problem.Handle}, true
				}
			case routeRequester:
				if !sourceComplete(report.Model, "github") {
					canPrune = false
					continue
				}
				recipients = plan.requesterRecipients(problem)
				if len(recipients) == 0 {
					continue
				}
			case routeStackBuilder:
				if !sourceComplete(report.Model, "github") {
					canPrune = false
					continue
				}
				recipients = plan.stackRecipients(problem)
				if len(recipients) == 0 {
					continue
				}
			case routeUnblockedBuilder:
				if problem.Session != "" && problem.Session != plan.Session {
					continue
				}
				if !sourceComplete(report.Model, "beads") {
					canPrune = false
					continue
				}
				recipients = plan.stackRecipients(problem)
				if len(recipients) == 0 {
					continue
				}
			case routeNews:
				recipients = plan.newsOverdueRecipients(problem)
			case routeFloorAndOwner:
				// A dead wake cannot read a seat nudge: the notice belongs
				// to the configured floor recipients (the owner/lead), and
				// the owner is always included so the fleet never stays
				// dark unnoticed.
				recipients = plan.Recipients
				if !slices.Contains(recipients, reservedHuman) {
					recipients = append(slices.Clone(recipients), reservedHuman)
				}
			default:
				return fmt.Errorf("invalid notification route for %s", problem.Kind)
			}
			if seatTargeted {
				pair := plan.deliveredPair(incident, problem.Handle)
				if sentAt, present := delivered[pair]; !present {
					// First contact belongs to the seat; its age is not escalation evidence.
				} else if sentAt.IsZero() || !now.Before(sentAt.Add(plan.Config.ReadyGrace)) {
					recipients, seatTargeted = plan.Recipients, false
					if route == routeSilentSeat && !slices.Contains(recipients, reservedHuman) {
						recipients = append(slices.Clone(recipients), reservedHuman)
					}
				} else {
					recipients = nil
				}
			}
			for _, recipient := range recipients {
				pair := plan.problemDeliveredPair(problem, recipient, directReview)
				lookupPair := deliveryKey(pair)
				if origin, ok := origins[lookupPair]; ok {
					pair.OriginSession = origin.OriginSession
					pair.OriginSet = true
				}
				lookupPair = deliveryKey(pair)
				if problem.Kind == ProblemAccountNearCap && problem.ResetsAt != nil {
					period := pair
					period.ResetsAt = problem.ResetsAt.UTC()
					// Older deliveries lack a reset. Bind the existing notice to
					// the observed window on first sight, without sending it again.
					if sentAt, old := delivered[lookupPair]; old {
						delete(delivered, lookupPair)
						delivered[period] = sentAt
						if err := plan.Store.writeDelivered(delivered, origins); err != nil {
							return err
						}
					}
					pair = nearCapDelivery(delivered, period)
					lookupPair = deliveryKey(pair)
				}
				if _, sent := delivered[lookupPair]; sent {
					continue
				}
				if pair.To == reservedHuman {
					ownerAttempted[pair.Incident] = true
				}
				if err := deliver(problem, pair, seatTargeted); err != nil {
					failures = append(failures, err)
				}
			}
			seatPair := plan.deliveredPair(incident, problem.Handle)
			_, seatDelivered := delivered[seatPair]
			if seatTargeted && !seatDelivered {
				// Failed seat delivery cannot withhold the incident from the lead.
				for _, recipient := range plan.Recipients {
					pair := plan.deliveredPair(incident, recipient)
					if _, sent := delivered[pair]; sent {
						continue
					}
					if err := deliver(problem, pair, false); err != nil {
						failures = append(failures, err)
					}
				}
			}
		}
		if !stale {
			// The owner deadline is independent of the lead's configured dialog wait.
			for _, st := range report.Model.Stations {
				if st.Session != plan.Session || st.Dialog == nil || st.Dialog.OpenedAt.IsZero() || now.Sub(st.Dialog.OpenedAt) < 15*time.Minute {
					continue
				}
				problem, ok := st.waitingDialogProblem(now)
				if !ok {
					continue
				}
				if noticeRoutes[problem.Kind] != routeFloorWithAffectedOwner {
					return fmt.Errorf("invalid owner reminder route for %s", problem.Kind)
				}
				problem.noticeText = dialogInspectionNotice(problem.Text, st)
				incident := problem.Incident()
				if dormantProblem(report.Model, problem, now) {
					active[incident] = true
					continue
				}
				active[incident] = true
				if ownerAttempted[incident] {
					continue
				}
				pair := plan.deliveredPair(incident, reservedHuman)
				sentAt, sent := delivered[pair]
				if dialogOwnerNoticeCount(delivered, incident, reservedHuman) >= dialogOwnerNoticeLimit || sent && (sentAt.IsZero() || now.Before(sentAt.Add(dialogOwnerReminderInterval))) {
					continue
				}
				ownerAttempted[incident] = true
				if err := deliver(problem, pair, false); err != nil {
					failures = append(failures, err)
				}
			}
			failures = retryModelErrors(ctx, plan, report.Model, modelRetryEvidence(problems), failures)
		}
		if plan.Obligations != nil {
			for incident := range plan.Obligations.readinessRefusals {
				if !active[incident] {
					delete(plan.Obligations.readinessRefusals, incident)
				}
			}
		}
		if len(unassignedReadyBeads(report.Model)) == 0 {
			// The empty queue is the incident. A seat that is busy for a
			// while does not end it; only a ready bead does.
			active[Problem{Kind: ProblemReadyQueueLow}.Incident()] = true
		}
		if canPrune {
			changed := false
			retainedSilence := openSilentRequests(report.Model)
			openHeads := openPRHeads(report.Model)
			githubIncomplete := githubSourceIncomplete(report.Model)
			reconciliationUnknown := !reconciliationSourcesReady(report.Model, plan.Config, now)

			for entry := range delivered {
				owner := entry.Session
				if origin, ok := origins[entry]; ok {
					owner = origin.OriginSession
				}
				if owner != plan.Session {
					continue
				}
				if reconciliationUnknown && strings.HasPrefix(entry.Incident, `["`+string(ProblemMergedPROpenBead)+`",`) {
					continue
				}
				if !entry.ResetsAt.IsZero() {
					if !entry.ResetsAt.Add(capResetDrift).After(now) {
						delete(delivered, entry)
						changed = true
					}
					continue
				}
				if drainClearsSilentRequest(entry, delivered[entry], report.Model.Stations) || !active[dialogBaseIncident(entry.Incident)] && !retainedSilence[entry.Incident] && !prHeadNoticeRetained(entry.Incident, openHeads, githubIncomplete) && !modelErrorNoticeRetained(entry.Incident, report.Model) && !modelOutageNoticeRetained(entry.Incident, delivered[entry], report.Model, now) {
					delete(delivered, entry)
					delete(origins, entry)
					changed = true
				}
			}
			if changed {
				if err := plan.Store.writeDelivered(delivered, origins); err != nil {
					failures = append(failures, err)
				}
			}
		}
		return errors.Join(failures...)
	})
	if err != nil {
		report.NoticeErr = err
	}
	return report
}

func (plan NotifyPlan) readySeatRecipients(problem Problem) ([]string, bool) {
	if problem.ambiguousSession || problem.Session != plan.Session || problem.Handle == "" || problem.Handle == plan.Sender || slices.Contains(plan.Recipients, problem.Handle) {
		return plan.Recipients, false
	}
	for _, entry := range plan.Roster {
		if entry.Session == plan.Session && entry.Handle == problem.Handle && entry.ValidHandle {
			return []string{problem.Handle}, true
		}
	}
	return plan.Recipients, false
}

// amqReviewRecipients delivers only to the reviewer named by the AMQ verdict.
// A remote session is an explicit route, never a reason to address Lead as the reviewer.
func (plan NotifyPlan) amqReviewRecipients(problem Problem) []string {
	if problem.Handle == "" || problem.Handle == plan.Sender {
		return nil
	}
	for _, entry := range plan.Roster {
		if entry.Session == problem.Session && entry.Handle == problem.Handle && entry.ValidHandle {
			return []string{problem.Handle}
		}
	}
	return nil
}

func (plan NotifyPlan) ownIdleSeats(problem Problem) []string {
	var seats []string
	for _, seat := range problem.idleSeats {
		if seat.Session != "" && seat.Session != plan.Session || slices.Contains(plan.Recipients, seat.Handle) {
			continue
		}
		label := seat.Handle
		if seat.Session != "" {
			label = seat.Session + "/" + label
		}
		seats = append(seats, label)
	}
	return seats
}

// newsOverdueRecipients drops any recipient who is the request's local sender
// (already notified by AMQ's --news-within follow-up timer) and keeps
// named-session news notices (including human-owed deadlines) scoped to the
// routed session.
func (plan NotifyPlan) newsOverdueRecipients(problem Problem) []string {
	ownerSession := problem.ownerSession
	if ownerSession == "" {
		ownerSession = problem.Session
	}
	if ownerSession != "" && ownerSession != plan.Session && (problem.requester.Project != "" || problem.requester.Session != plan.Session) {
		return nil
	}
	var out []string
	for _, recipient := range plan.Recipients {
		if problem.requester.Project == "" && problem.requester.Session == plan.Session && problem.requester.Handle == recipient {
			continue
		}
		out = append(out, recipient)
	}
	return out
}

func sourceComplete(m Model, name string) bool {
	for _, source := range m.Sources {
		if source.Name == name {
			return !source.ReadFailed && !source.Partial
		}
	}
	return false
}

func githubSourceIncomplete(m Model) bool {
	for _, source := range m.Sources {
		if source.Name == "github" {
			return source.ReadFailed || source.Partial
		}
	}
	return false
}

func confirmReadinessHead(ctx context.Context, plan NotifyPlan, m Model, problem Problem) bool {
	pr, ok := readinessProblemPR(m, problem)
	if !ok || plan.PRHeadOpen == nil {
		return false
	}
	if plan.Obligations == nil {
		return plan.PRHeadOpen(ctx, pr.repo, pr.number, pr.head)
	}
	if plan.Obligations.readinessRefusals == nil {
		plan.Obligations.readinessRefusals = map[string]readinessRefusal{}
	}
	// GeneratedAt is the projection clock, not source evidence: it advances
	// even when a quiet pass reads identical source data.
	observation := fmt.Sprintf("%d/%s", m.Generation, m.PublishedAt.UTC().Format(time.RFC3339Nano))
	now := plan.now()
	previous, refused := plan.Obligations.readinessRefusals[problem.Incident()]
	if refused && previous.observation == observation && now.Sub(previous.at) < readinessNegativeProbeInterval {
		return false
	}
	if plan.PRHeadOpen(ctx, pr.repo, pr.number, pr.head) {
		delete(plan.Obligations.readinessRefusals, problem.Incident())
		return true
	}
	plan.Obligations.readinessRefusals[problem.Incident()] = readinessRefusal{observation: observation, at: now}
	return false
}

func readinessProblemPR(m Model, problem Problem) (radarPR, bool) {
	for _, pr := range radarPRs(m) {
		if fmt.Sprintf("%s#%d@%s", pr.repo, pr.number, pr.head) == problem.CardID {
			return pr, true
		}
	}
	return radarPR{}, false
}

func openPRHeads(m Model) map[string]bool {
	heads := map[string]bool{}
	for _, pr := range radarPRs(m) {
		if !pr.terminal() && pr.head != "" {
			heads[fmt.Sprintf("%s#%d@%s", pr.repo, pr.number, pr.head)] = true
		}
	}
	return heads
}

// prHeadNoticeRetained keeps per-head PR notice ledger entries while that PR is
// still open at the same head SHA so transient mergeable or check flickers do
// not prune the entry and re-notify for the same (kind, PR, head).
func prHeadNoticeRetained(incident string, openHeads map[string]bool, githubIncomplete bool) bool {
	raw := strings.TrimPrefix(incident, "review_request/")
	var parts []string
	if err := json.Unmarshal([]byte(raw), &parts); err != nil || len(parts) != 2 {
		return false
	}
	switch ProblemKind(parts[0]) {
	case ProblemPRReadyToMerge, ProblemPRGreenNeedsApproval, ProblemPRCIFailed, ProblemPRUnreviewed:
		return githubIncomplete || openHeads[parts[1]]
	default:
		return false
	}
}

// requesterRecipients delivers only to the local requester in the routed
// session, never nudging the reviewer or escalating to the owner.
func (plan NotifyPlan) requesterRecipients(problem Problem) []string {
	if problem.Session != plan.Session || problem.Handle == "" || problem.Handle == plan.Sender {
		return nil
	}
	for _, entry := range plan.Roster {
		if entry.Session == plan.Session && entry.Handle == problem.Handle && entry.ValidHandle {
			return []string{problem.Handle}
		}
	}
	return nil
}

func (plan NotifyPlan) stackRecipients(problem Problem) []string {
	if problem.Session != "" && problem.Session != plan.Session || problem.Handle == plan.Sender {
		return nil
	}
	if problem.Handle == "" {
		return plan.Recipients
	}
	for _, entry := range plan.Roster {
		if entry.Session == plan.Session && entry.Handle == problem.Handle && entry.ValidHandle {
			return []string{problem.Handle}
		}
	}
	return plan.Recipients
}

func notifySend(ctx context.Context, plan NotifyPlan, recipient string, problem Problem, seatTargeted bool) error {
	in, ok := plan.Env.Run.(InputRunner)
	if !ok {
		return errors.New("floor notice runner does not support stdin")
	}
	text := problem.Text
	if problem.noticeText != "" {
		text = problem.noticeText
	}
	if recipient == reservedHuman {
		text += dialogguard.Bracket(problem.dialogWhat)
	}
	if seatTargeted {
		switch problem.Kind {
		case ProblemPRCIFailed, ProblemPRUnreviewed:
			// The mapped builder or earlier reviewer receives the exact PR text.
			// this current-head failure with its concrete check and URL.
			text = problem.Text
		case ProblemIdleSeatReadyWork:
			text = "run amq dispatch next"
		case ProblemSeatSilentOnWork:
			if problem.seatNudge != "" {
				text = problem.seatNudge
			}
		default:
			text = fmt.Sprintf("You have ready work that you did not start for %s: %s. Start it now, or tell the lead in one line why not.", age(problem.readyWait), cleanTitle(problem.readyTitle))
		}
	}
	argv := []string{"amq", "send", "--me", plan.Sender, "--to", recipient,
		"--kind", "status", "--labels", "floor", "--notify", "wake", "--subject", floorNoticeSubject(problem.Kind), "--body", "-"}
	if problem.Kind == ProblemSeatWaitsOnDialog {
		// Dialogs only: other incident keys can name an account.
		raw, err := json.Marshal(map[string]string{floorIncidentKey: problem.Incident()})
		if err != nil {
			return err
		}
		argv = append(argv, "--context", string(raw))
	}
	if problem.Kind == ProblemPRUnreviewed && problem.Handle == recipient && problem.Session != "" && problem.Session != plan.Session {
		argv = append(argv, "--session", problem.Session)
	}
	if recipient == reservedHuman && plan.Sender == reservedHuman {
		// Only the owner-run floor self-copy needs the escape: board and
		// owner on one host send to the same mailbox intentionally. Any
		// other sender must keep the ordinary self-send refusal.
		argv = append(argv, "--allow-self")
	}
	if _, err := in.WithInput(strings.NewReader(text)).Run(ctx, plan.Env.Dir, argv); err != nil {
		return fmt.Errorf("floor notice to %s: %w", recipient, err)
	}
	return nil
}

func floorNoticeSubject(kind ProblemKind) string { return "Floor: " + string(kind) }

func (plan NotifyPlan) deliveredPair(incident, recipient string) deliveredEntry {
	return deliveredEntry{Incident: incident, To: recipient, Session: plan.Session}
}

func deliveryKey(entry deliveredEntry) deliveredEntry {
	entry.OriginSession = ""
	entry.OriginSet = false
	return entry
}

func deliveryOrigins(set map[deliveredEntry]time.Time) map[deliveredEntry]deliveredEntry {
	origins := make(map[deliveredEntry]deliveredEntry)
	for entry := range set {
		if entry.OriginSet {
			origins[deliveryKey(entry)] = entry
		}
	}
	return origins
}

func (plan NotifyPlan) problemDeliveredPair(problem Problem, recipient string, seatTargeted bool) deliveredEntry {
	pair := plan.deliveredPair(problem.Incident(), recipient)
	if seatTargeted && problem.Kind == ProblemPRUnreviewed && problem.Handle == recipient && problem.Session != plan.Session {
		pair.Session = problem.Session
		pair.OriginSession = plan.Session
		pair.OriginSet = true
	}
	return pair
}

// openSilentRequests uses open obligations, not the currently quiet subset.
// Fresh usage or other work may make Check healthy without changing or
// resolving any request. The inherited seat-key form remains reserved for
// model upgrade continuity, never deleted by another session's notifier.
func openSilentRequests(model Model) map[string]bool {
	open := map[string]bool{}
	for _, ask := range model.openWork {
		if ask.Owner.Project != "" || ask.Owner.Session == "" || ask.Key == "" {
			continue
		}
		open[silentRequestIncident(ask.Owner.Session, ask.Key, ask.Owner.Handle)] = true
		open[legacySilentSeatIncident(ask.Owner.Session, ask.Owner.Handle)] = true
	}
	return open
}

func silentRequestIncident(session, request, owner string) string {
	return (Problem{Kind: ProblemSeatSilentOnWork, Session: session, Request: request, Handle: owner}).Incident()
}

func legacySilentSeatIncident(session, handle string) string {
	parts, _ := json.Marshal([]string{string(ProblemSeatSilentOnWork), session, handle})
	return string(parts)
}

// Legacy incident space identified only the seat. It can be transferred only
// when one matching open request exists; two asks do not show which one was
// observed and delivered before the upgrade. Keep ambiguous evidence intact.
func migrateLegacySilentRequestDeliveries(delivered map[deliveredEntry]time.Time, work []openWorkAsk, routedSession string) bool {
	changed := false
	for entry, sentAt := range delivered {
		if entry.Session != routedSession {
			continue
		}
		var matching []openWorkAsk
		for _, ask := range work {
			if ask.Owner.Project == "" && ask.Key != "" && ask.Owner.Session == entry.Session && entry.Incident == legacySilentSeatIncident(entry.Session, ask.Owner.Handle) {
				matching = append(matching, ask)
			}
		}
		if len(matching) != 1 {
			continue
		}
		current := deliveredEntry{Incident: silentRequestIncident(entry.Session, matching[0].Key, matching[0].Owner.Handle), To: entry.To, Session: entry.Session}
		if _, exists := delivered[current]; !exists {
			delivered[current] = sentAt
		}
		delete(delivered, entry)
		changed = true
	}
	return changed
}

// Drain is an observed action, not a timer or completion claim. A drain later
// than this request's recorded send permits a later genuine silence reminder.
func drainClearsSilentRequest(entry deliveredEntry, deliveredTime time.Time, stations []Station) bool {
	var parts []string
	if err := json.Unmarshal([]byte(entry.Incident), &parts); err != nil || len(parts) != 5 || ProblemKind(parts[0]) != ProblemSeatSilentOnWork || parts[1] != "request" {
		return false
	}
	for _, station := range stations {
		if station.Session == parts[2] && station.Handle == parts[4] && station.lastReadAt.After(deliveredTime) {
			return true
		}
	}
	return false
}

func notifySortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func (s Store) ensureDeliveredDir() error {
	if err := s.safeDirectory(); err != nil {
		return err
	}
	if info, err := os.Lstat(filepath.Join(s.Dir, "notify.lock")); err == nil && !info.Mode().IsRegular() {
		return errors.New("floor notification lock is not a regular file")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (s Store) readDelivered() (map[deliveredEntry]time.Time, error) {
	raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, "floor-notices.json"), 64<<20)
	if errors.Is(err, os.ErrNotExist) {
		return map[deliveredEntry]time.Time{}, nil
	}
	if err != nil {
		return nil, err
	}
	var doc deliveredSet
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("floor notification delivery set: %w", err)
	}
	set := make(map[deliveredEntry]time.Time, len(doc.Sent))
	for _, pair := range doc.Sent {
		if pair.Incident == "" || fsq.ValidateHandle(pair.To) != nil || fsq.ValidateHandle(pair.Session) != nil && pair.Session != "" {
			return nil, errors.New("floor notification delivery set has an invalid pair")
		}
		sentAt := pair.SentAt
		pair.SentAt = time.Time{}
		pair.ResetsAt = pair.ResetsAt.UTC()
		set[pair] = sentAt
	}
	return set, nil
}

func (s Store) writeDelivered(set map[deliveredEntry]time.Time, originIndex map[deliveredEntry]deliveredEntry) error {
	entries := make([]deliveredEntry, 0, len(set))
	for entry, sentAt := range set {
		if origin, ok := originIndex[deliveryKey(entry)]; ok {
			entry.OriginSession = origin.OriginSession
			entry.OriginSet = true
		}
		entry.SentAt = sentAt
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b deliveredEntry) int {
		if d := strings.Compare(a.Incident, b.Incident); d != 0 {
			return d
		}
		return strings.Compare(a.To, b.To)
	})
	raw, err := json.MarshalIndent(deliveredSet{Sent: entries}, "", "  ")
	if err != nil {
		return err
	}
	if _, err := s.writeFile("floor-notices.json", append(raw, '\n'), 0o600); err != nil {
		return fmt.Errorf("floor notification delivery set: %w", err)
	}
	return nil
}
