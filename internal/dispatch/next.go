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
		dec := r.WIPDecision
		if dec == nil {
			dec, _ = LoadWIPDecision(fs, r.WIPBaseRoot)
		}
		now := resolveWIPNow(r)
		maxAge := resolveWIPMaxAge(r)
		hasFreshWIP := isFreshWIPDecision(dec, now, maxAge)

		// Drain-first: open reviews (and non-active-item todos) always come
		// before starting new build work.
		activeIDs := make(map[string]bool, len(active))
		if hasFreshWIP {
			for _, c := range active {
				activeIDs[c.ID] = true
			}
		}
		if err := checkIdleRequests(r, activeIDs); err != nil {
			return err
		}
		if hasFreshWIP {
			ext := r.WIPExternal
			if ext == nil {
				ext = LoadExternalPressure(fs, r.WIPBaseRoot, r.WIPPressureFile, now)
			}
			if _, err := checkWIPAdmission(dec, ext, r.Actor, false, r.ForceWIP, now, maxAge, active); err != nil {
				return err
			}
		} else if len(active) > 0 {
			return exitcode.ActionRequiredError("%s already holds %s", r.Actor, active[0].ID)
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

func checkIdleRequests(r Request, countedActive map[string]bool) error {
	cutoff := time.Now().Add(-thread.DefaultObligationMaxAge)
	_, red, err := thread.ScanObligations([]thread.ScanRoot{r.Root}, cutoff, nil)
	if err != nil {
		return err
	}
	owner := thread.Participant{Handle: r.Actor, Session: r.Root.Session}
	var reviewBlockers []string
	var todoBlockers []string
	for _, ob := range red.Obligations {
		if !ob.Open() || ob.Owner != owner || (ob.Opener.Kind != format.KindTodo && ob.Opener.Kind != format.KindReviewRequest) {
			continue
		}
		if ob.Opener.Kind == format.KindTodo && len(countedActive) > 0 {
			if ref, ok, err := format.ParseTaskRef(ob.Opener.Context); err == nil && ok && countedActive[ref] {
				// Already accounted for under dynamic WIP headroom.
				continue
			}
		}
		// The actor can close only its own requests under a pinned AM_ME.
		// Give that supported command before a requester-side alternative.
		args := []string{"amq", "reply", "--me", r.Actor, "--id", ob.Opener.ID, "--kind", format.KindStatus, "--labels", "closed", "--notify", format.NotifyWake, "--body", "<reason>"}
		remedy := "owner closes with " + boardcontract.Quote(args)
		if ob.Requester.Project == "" && ob.Requester.Session == owner.Session && ob.Opener.Thread != "" && !strings.ContainsFunc(ob.Opener.Thread, format.IsControl) {
			remedy += "; or requester can settle this thread with " + boardcontract.Quote([]string{"amq", "thread", "settle", "--me", ob.Requester.Handle, "--thread", ob.Opener.Thread, "--owed-by", r.Actor, "--older-than", "0"})
		}
		line := fmt.Sprintf("%s %q: %s", ob.Opener.Kind, ob.Opener.ID, remedy)
		if ob.Opener.Kind == format.KindReviewRequest {
			reviewBlockers = append(reviewBlockers, line)
		} else {
			todoBlockers = append(todoBlockers, line)
		}
	}
	// Drain-first ordering: owed reviews always appear ahead of todos.
	blockers := append(reviewBlockers, todoBlockers...)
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
