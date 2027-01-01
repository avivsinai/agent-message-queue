package dispatch

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

var errClaimLost = errors.New("item is no longer claimable")

// A pull spans a Beads claim and two local deliveries. Persist the intended
// item before claiming so a retry can finish delivery even after a process exit.
type pendingPull struct {
	Item string `json:"item"`
	Lead string `json:"lead"`
}

// FollowRequest carries the published plan into dispatch without giving the
// dispatch package filesystem or planstore responsibilities. BudgetFresh is
// true only when World is readable, belongs to this project, and is within the
// Work page's freshness window.
type FollowRequest struct {
	World       plan.World
	Move        *plan.Move
	BudgetFresh bool
	Fallback    string
}

func Next(r Request, fs *fsq.DeliveryRoot, beads Beads, send func(string, Message) (string, error)) (Result, error) {
	dir := filepath.Join("extensions", "dispatch", "pull")
	lock, err := fs.OpenLockFile(dir, r.Actor+".lock", 0600)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = lock.Close() }()
	var result Result
	err = fsq.WithExclusiveFileLock(lock, func() error {
		name := r.Actor + ".json"
		path := filepath.Join(dir, name)
		clearPending := func() error {
			if err := fs.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return fs.SyncDir(dir)
		}
		svc := Services{Tracker: beads, Send: send}
		var planned *plan.Move
		fallback := ""
		var budgetUnknown []string
		if r.Follow != nil {
			fallback = r.Follow.Fallback
			if r.Follow.Move != nil {
				move := *r.Follow.Move
				planned = &move
			}
			if !r.Follow.BudgetFresh {
				budgetUnknown = append(budgetUnknown, "no fresh readable plan budget; no login usage limit was counted")
			} else if !plan.HasKnownAccountBudget(r.Follow.World, followSeatID(r)) {
				budgetUnknown = append(budgetUnknown, "usage is unknown for this login; no login usage limit was counted")
			}
		}
		decorate := func() {
			result.PlanMove = planned
			result.PlanFallback = fallback
			result.PlanBudgetUnknown = append([]string(nil), budgetUnknown...)
		}
		raw, readErr := fs.ReadRegularNoFollow(path)
		if readErr == nil {
			var pending pendingPull
			if err := json.Unmarshal(raw, &pending); err != nil {
				return err
			}
			if pending.Lead != r.PullLead {
				return exitcode.ActionRequiredError("pending pull of %s names lead %s; restore dispatch.lead before retrying", pending.Item, pending.Lead)
			}
			card, err := beads.Resolve(pending.Item)
			if err != nil {
				return err
			}
			if card.Assignee == r.Actor && card.Status == "in_progress" {
				r.Item = card.ID
				svc.resumePull = true
				planned = nil
				fallback = fmt.Sprintf("pending pull of %s resumed; plan selection was not used", pending.Item)
				budgetUnknown = nil
				result, err = Run(r, fs, svc)
				decorate()
				if err != nil {
					return err
				}
				return clearPending()
			}
			if err := clearPending(); err != nil {
				return err
			}
		} else if !errors.Is(readErr, os.ErrNotExist) {
			return readErr
		}
		active, err := beads.ActiveFor(r.Actor)
		if err != nil {
			return err
		}
		var counted, excluded []string
		excludedIDs := map[string]bool{}
		for _, card := range active {
			if card.excludedReason == "" {
				counted = append(counted, card.ID)
			} else {
				excluded = append(excluded, fmt.Sprintf("%s (%s)", card.ID, card.excludedReason))
				excludedIDs[card.ID] = true
			}
		}
		scan, err := thread.CollectAll([]thread.ScanRoot{r.Root}, time.Time{}, nil, nil)
		if err != nil {
			return err
		}
		cutoff := time.Now().Add(-thread.DefaultObligationMaxAge)
		reduction := thread.ReduceObligations([]thread.ScanRoot{r.Root}, scan.Entries, cutoff, nil)
		owner := thread.Participant{Handle: r.Actor, Session: r.Root.Session}
		seen := map[string]bool{}
		released := map[string]bool{}
		var held, repairs []string
		openBuilds := 0
		handoffRequired := false
		addWork := func(item string) {
			if seen[item] || excludedIDs[item] {
				return
			}
			seen[item] = true
			state := workWaiting(scan.Entries, item, r.Actor)
			handoffRequired = handoffRequired || state.handoffRequired
			if !state.openBuild() {
				released[item] = true
				return
			}
			openBuilds++
			if state.repair {
				repairs = append(repairs, item)
			}
			if state.released() {
				released[item] = true
				return
			}
			held = append(held, item)
		}
		for _, item := range counted {
			addWork(item)
		}
		for _, ob := range reduction.Obligations {
			if !ob.Open() || ob.Owner != owner || ob.Opener.Kind != format.KindTodo {
				continue
			}
			item, ok, parseErr := format.ParseTaskRef(ob.Opener.Context)
			if parseErr == nil && ok && ob.Opener.Thread == format.DispatchThreadID(item) {
				addWork(item)
			}
		}
		if len(repairs) > 0 {
			slices.Sort(repairs)
			return exitcode.ActionRequiredError("repair rejected work before a new build: %s", strings.Join(repairs, ", "))
		}
		if len(held) > 0 {
			slices.Sort(held)
			message := r.Actor + " already holds " + strings.Join(held, ", ")
			if handoffRequired {
				message += "; hand the work over with amq handoff"
			}
			if len(excluded) > 0 {
				slices.Sort(excluded)
				message += "; not counted: " + strings.Join(excluded, ", ")
			}
			return exitcode.ActionRequiredError("%s", message)
		}
		for item := range released {
			excludedIDs[item] = true
		}
		if err := checkIdleRequests(r, reduction.Obligations, excludedIDs); err != nil {
			return err
		}
		if openBuilds >= plan.OpenBuildsPerWorker {
			return exitcode.ActionRequiredError("seat has %d open builds (limit %d per seat); one must merge or be parked first", openBuilds, plan.OpenBuildsPerWorker)
		}
		if planned != nil && planned.Verb != plan.Build {
			reason := planned.Because.String()
			if reason == "" {
				reason = "the published plan requires this move before a new build"
			}
			result.Item = planned.Item
			decorate()
			move := strings.TrimSpace(string(planned.Verb) + " " + planned.Item)
			return exitcode.ActionRequiredError("plan %s: %s", move, reason)
		}

		claimCards := func(cards []Card) (bool, error) {
			for _, card := range cards[:min(3, len(cards))] {
				r.Item = card.ID
				svc.claimPull = func() (bool, error) {
					return withLoginBudget(r, fs, beads, func() (bool, error) {
						raw, err := json.Marshal(pendingPull{Item: r.Item, Lead: r.PullLead})
						if err != nil {
							return false, err
						}
						if _, err := fs.WriteFileAtomic(dir, name, raw, 0600); err != nil {
							return false, err
						}
						if err := fs.SyncDirChain(dir); err != nil {
							return false, err
						}
						return beads.Claim(r.Item, r.Actor)
					})
				}
				var claimErr error
				result, claimErr = Run(r, fs, svc)
				decorate()
				if claimErr != nil && !errors.Is(claimErr, errClaimLost) {
					return false, claimErr
				}
				if cleanErr := clearPending(); cleanErr != nil {
					return false, cleanErr
				}
				if claimErr == nil {
					return true, nil
				}
			}
			return false, nil
		}
		var cards []Card
		if planned != nil {
			cards = []Card{{ID: planned.Item}}
		} else {
			cards, err = beads.ReadyFleet()
			if err != nil {
				return err
			}
		}
		claimed, err := claimCards(cards)
		if err != nil {
			return err
		}
		if claimed {
			return nil
		}
		if planned != nil {
			fallback = fmt.Sprintf("planned item %s was no longer claimable; using ordinary dispatch order", planned.Item)
			cards, err = beads.ReadyFleet()
			if err != nil {
				return err
			}
			claimed, err = claimCards(cards)
			if err != nil {
				return err
			}
			if claimed {
				return nil
			}
		}
		result = Result{}
		decorate()
		return exitcode.NotFoundError("no claimable item")
	})
	if err != nil {
		result.Error = err.Error()
	}
	return result, err
}

func followSeatID(r Request) string {
	if r.Follow == nil {
		return ""
	}
	return plan.SeatID(r.Follow.World.Host, r.Root.Session, r.Actor)
}

// withLoginBudget serializes the fresh tracker read, budget count, pending
// record, and atomic tracker claim. The lock lives in the base root so sessions
// used by seats on the same login contend on one file. The lock file never
// carries claim content; pendingPull remains the sole crash/retry record.
func withLoginBudget(r Request, fs *fsq.DeliveryRoot, beads Beads, claim func() (bool, error)) (bool, error) {
	if r.Follow == nil || !r.Follow.BudgetFresh {
		return claim()
	}
	seatID := followSeatID(r)
	if !plan.HasKnownAccountBudget(r.Follow.World, seatID) {
		return claim()
	}
	if r.BaseRoot == "" {
		return false, fmt.Errorf("follow mode has a login budget but no base root")
	}
	account := ""
	for _, seat := range r.Follow.World.Seats {
		if plan.SeatID(seat.Host, seat.Session, seat.Handle) == seatID {
			account = seat.Account
			break
		}
	}
	if account == "" {
		return false, fmt.Errorf("follow mode seat %s has no login account", seatID)
	}
	identity, err := fsq.SnapshotDeliveryRoot(r.BaseRoot)
	if err != nil {
		return false, fmt.Errorf("snapshot dispatch base root: %w", err)
	}
	baseRoot, err := fsq.OpenDeliveryRoot(r.BaseRoot, identity)
	if err != nil {
		return false, fmt.Errorf("open dispatch base root: %w", err)
	}
	defer func() { _ = baseRoot.Close() }()
	lockName := fmt.Sprintf("%x.lock", sha256.Sum256([]byte(account)))
	loginLock, err := baseRoot.OpenLockFile("extensions/dispatch/login", lockName, 0600)
	if err != nil {
		return false, fmt.Errorf("open login dispatch lock: %w", err)
	}
	defer func() { _ = loginLock.Close() }()
	claimed := false
	err = fsq.WithExclusiveFileLock(loginLock, func() error {
		fresh, err := beads.InProgressHolders()
		if err != nil {
			return fmt.Errorf("read fresh login budget occupancy: %w", err)
		}
		if reason, refused := plan.AccountBudgetRefusal(r.Follow.World, seatID, fresh); refused {
			return exitcode.ActionRequiredError("login budget: %s", reason.String())
		}
		claimed, err = claim()
		return err
	})
	if err != nil {
		return false, err
	}
	return claimed, nil
}

func checkIdleRequests(r Request, obligations []*thread.Obligation, excluded map[string]bool) error {
	owner := thread.Participant{Handle: r.Actor, Session: r.Root.Session}
	var blockers []string
	for _, ob := range obligations {
		if !ob.Open() || ob.Owner != owner || (ob.Opener.Kind != format.KindTodo && ob.Opener.Kind != format.KindReviewRequest) {
			continue
		}
		item, _, parseErr := format.ParseTaskRef(ob.Opener.Context)
		if parseErr != nil {
			item = ""
		}
		if boardcontract.ExcludedDispatchTodo(ob.Opener.Kind, item, ob.Opener.Thread, excluded) {
			continue
		}
		// The actor can close only its own requests under a pinned AM_ME.
		// Give that supported command before a requester-side alternative.
		args := []string{"amq", "reply", "--me", r.Actor, "--id", ob.Opener.ID, "--kind", format.KindStatus, "--labels", "closed", "--notify", format.NotifyWake, "--body", "<reason>"}
		remedy := "owner closes with " + boardcontract.Quote(args)
		if ob.Requester.Project == "" && ob.Requester.Session == owner.Session && ob.Opener.Thread != "" && !strings.ContainsFunc(ob.Opener.Thread, format.IsControl) {
			remedy += "; or requester can settle this thread with " + boardcontract.Quote([]string{"amq", "thread", "settle", "--me", ob.Requester.Handle, "--thread", ob.Opener.Thread, "--owed-by", r.Actor, "--older-than", "0"})
		}
		blockers = append(blockers, fmt.Sprintf("%s %q: %s", ob.Opener.Kind, ob.Opener.ID, remedy))
	}
	if len(blockers) > 0 {
		return exitcode.ActionRequiredError("%s owes work:\n%s", r.Actor, strings.Join(blockers, "\n"))
	}
	return nil
}

// recordPull runs under the ordinary item lock shared with assign/move/finish.
func (o *operation) recordPull() error {
	if o.card == nil {
		return fmt.Errorf("cannot resolve fleet item %s", o.Item)
	}
	o.Result.Assignee = o.Actor
	o.Subject = o.card.Title
	o.Body = o.card.Description
	if strings.TrimSpace(o.Body) == "" {
		o.Body = o.card.Title
	}
	if strings.TrimSpace(o.Body) == "" {
		return exitcode.ActionRequiredError("fleet item %s has no brief or title", o.Item)
	}
	if o.resumePull {
		if o.card.Assignee != o.Actor || o.card.Status != "in_progress" {
			return exitcode.ActionRequiredError("pending claim of %s changed", o.Item)
		}
		if len(o.h.requests) > 0 {
			ob := o.h.requests[len(o.h.requests)-1]
			if ob.Opener.From != o.Actor || ob.Owner.Handle != o.Actor || ob.Opener.Context[format.DispatchPullRequester] != o.PullLead {
				return exitcode.ActionRequiredError("pending pull conflicts with assignment %s", ob.Opener.ID)
			}
			o.Result.Opener = ob.Opener.ID
			o.Result.BusCommitted = true
		}
	} else {
		if o.card.Assignee != "" || o.card.Status != "open" || !slices.Contains(o.card.Labels, "fleet") || len(o.h.requests) != 0 {
			return errClaimLost
		}
		claimed, err := o.claimPull()
		if err != nil {
			return err
		}
		if !claimed {
			return errClaimLost
		}
	}
	if o.Result.Opener == "" {
		if err := o.todo(""); err != nil {
			return err
		}
	}
	o.Result.Notice = o.h.notice(o.Result.Opener, o.Actor, o.PullLead, "assigned", "")
	if o.Result.Notice != "" {
		return nil
	}
	return o.send("assignment_notice", Message{To: o.PullLead, Kind: format.KindStatus, Ref: o.Result.Opener, Label: "assigned", Notify: format.NotifyWake, Subject: o.Subject, Body: fmt.Sprintf("%s claimed %s: %s\n\nBead: %s", o.Actor, o.Item, o.Subject, o.Item), Context: map[string]any{format.TaskRefKey: o.Item}}, &o.Result.Notice)
}
