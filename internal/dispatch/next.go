package dispatch

import (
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
				result, err = Run(r, fs, svc)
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
		cards, err := beads.ReadyFleet()
		if err != nil {
			return err
		}
		for _, card := range cards[:min(3, len(cards))] {
			r.Item = card.ID
			svc.claimPull = func() (bool, error) {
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
			}
			result, err = Run(r, fs, svc)
			if err != nil && !errors.Is(err, errClaimLost) {
				return err
			}
			if cleanErr := clearPending(); cleanErr != nil {
				return cleanErr
			}
			if err == nil {
				return nil
			}
		}
		result = Result{}
		return exitcode.NotFoundError("no claimable item")
	})
	if err != nil {
		result.Error = err.Error()
	}
	return result, err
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
