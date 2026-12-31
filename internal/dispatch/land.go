package dispatch

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// ReviewRefusal reports why review verdicts block landing and what the operator
// must do before retrying land.
type ReviewRefusal struct {
	Reason string
	Detail string
}

func (e *ReviewRefusal) Error() string { return e.Reason + ": " + e.Detail }

func (e *ReviewRefusal) Unwrap() error { return exitcode.ActionRequiredError("%s", e.Detail) }

type LandingResult struct {
	Head           string   `json:"head"`
	Reason         string   `json:"reason,omitempty"`
	Review         string   `json:"review_id,omitempty"`
	Evidence       bool     `json:"evidence_verified"`
	Merged         bool     `json:"merged"`
	Commit         string   `json:"merge_commit,omitempty"`
	Synced         bool     `json:"synced"`
	SyncError      string   `json:"sync_error,omitempty"`
	Finished       bool     `json:"finished"`
	SettledReviews []string `json:"settled_reviews,omitempty"`
}

func (o *operation) land() error {
	if o.currentRouted() != nil {
		return exitcode.UsageError("land is not supported for a remote host assignment; merge through the reviewed PR flow, then dispatch finish")
	}
	steps := &LandingResult{Head: o.Head}
	o.Result.Landing = steps
	o.Result.FailedLeg = "evidence"
	assignment, err := o.finishAssignment()
	if err != nil {
		return fmt.Errorf("landing assignment: %s", err)
	}

	o.Result.Opener = assignment.Opener.ID
	o.Result.Assignee = assignment.Owner.Handle
	var reviewed DispatchPR
	var reviews []approval
	verify := func() error {
		steps.Evidence = false
		o.Result.FailedLeg = "evidence"
		pr, err := o.assignmentPR(assignment.Requester.Handle)
		if err != nil {
			return err
		}
		if pr.Number != o.PR || !format.CommitIDsEqual(pr.Head, o.Head) || (pr.State != "OPEN" && pr.State != "MERGED") {
			return fmt.Errorf("PR #%d is not open or merged at %s", o.PR, o.Head)
		}
		if reviewed.Number != 0 && !sameLandingPR(pr, reviewed) {
			return fmt.Errorf("PR identity changed during landing")
		}
		if err := o.CheckLanding(pr); err != nil {
			return err
		}
		currentHistory, err := loadHistory(o.Root, o.Result.Thread, o.Item)
		if err != nil {
			return err
		}
		o.h = currentHistory
		current, err := o.finishAssignment()
		if err != nil {
			return fmt.Errorf("landing assignment: %s", err)
		}
		if current.Opener.ID != assignment.Opener.ID {
			return fmt.Errorf("assignment changed during landing")
		}
		if current.Closed {
			builderDone := current.ClosedBy != nil && current.ClosedBy.From == current.Owner.Handle && slices.Contains(current.ClosedBy.Labels, "done")
			if !builderDone && (pr.State != "MERGED" || !o.recordedFinish(current)) {
				return fmt.Errorf("cannot land a settled or withdrawn assignment")
			}
		}
		reviews, err = o.h.approvals(o.Result.Thread, o.Item, o.Head, assignment)
		var refusal *ReviewRefusal
		if errors.As(err, &refusal) {
			steps.Reason = refusal.Reason
		}
		if err != nil {
			return err
		}
		steps.Review = reviews[0].response.ID
		if err := o.preflightFinish(current); err != nil {
			return err
		}
		steps.Evidence = true
		reviewed = pr
		return nil
	}
	merge := func() error {
		if reviewed.State == "MERGED" {
			return nil
		}
		o.Result.FailedLeg = "merge"
		return o.Merge(reviewed)
	}
	mergeErr := mergeWithBaseRetry(verify, merge, time.Sleep)
	if mergeErr != nil && o.Result.FailedLeg != "merge" {
		return mergeErr
	}
	// A lost acknowledgement and a queued merge both require a fresh read.
	// Only a confirmed merge permits sync and completion.
	if mergeErr == nil {
		o.Result.FailedLeg = "verify_merge"
	}
	pr, err := o.assignmentPR(assignment.Requester.Handle)
	if err != nil {
		return errors.Join(mergeErr, err)
	}
	if !sameLandingPR(pr, reviewed) || pr.State != "MERGED" || !format.IsValidCommitOID(pr.Commit) || (reviewed.State == "MERGED" && !format.CommitIDsEqual(reviewed.Commit, pr.Commit)) {
		return errors.Join(mergeErr, fmt.Errorf("cannot verify exact landed merge"))
	}
	steps.Merged = true
	steps.Commit = pr.Commit
	if err := o.Sync(pr); err != nil {
		steps.SyncError = err.Error()
	} else {
		steps.Synced = true
	}
	o.Result.FailedLeg = "finish"
	if err := o.finish(&pr); err != nil {
		return err
	}
	o.emitLandingEvents(pr, reviews)
	o.settleOwnMergedReviews(pr)
	o.Result.FailedLeg = ""
	return nil
}

// settleOwnMergedReviews closes only the landing actor's own open local review
// requests bound to the exact landed head using existing owner authority.
// Requests owed by other seats are never closed by a third party. Best-effort
// and replay-safe: fresh history reduction skips already-closed requests.
func (o *operation) settleOwnMergedReviews(pr DispatchPR) {
	if o.Send == nil || pr.Number <= 0 || pr.Base == "" || !format.IsValidCommitOID(pr.Head) || !format.IsValidCommitOID(pr.Commit) || pr.MergedAt.IsZero() {
		return
	}
	repo := strings.ToLower(strings.TrimSpace(pr.Repo))
	if r, ok := boardcontract.GitHubRemoteRepo(pr.Origin); ok {
		repo = strings.ToLower(r)
	}
	landed := boardcontract.MergedReviewPR{
		Repo:        repo,
		Number:      pr.Number,
		Head:        pr.Head,
		MergeCommit: pr.Commit,
		Base:        pr.Base,
		MergedAt:    pr.MergedAt,
		LinkedBeads: []string{o.Item},
	}
	scan, err := thread.CollectAll([]thread.ScanRoot{o.Root}, time.Time{}, nil, nil)
	if err != nil {
		return
	}
	threads := map[string]bool{}
	for _, e := range scan.Entries {
		if e.Kind != format.KindReviewRequest || e.FromProject != "" || e.ReplyProject != "" || e.ReplyTo != "" || !slices.Contains(e.To, o.Actor) {
			continue
		}
		if _, _, matched := boardcontract.MatchMergedReviewRequest(e.Context, e.ContextError, []boardcontract.MergedReviewPR{landed}); matched {
			threads[e.Thread] = true
		}
	}
	if len(threads) == 0 {
		return
	}
	var subset []thread.Entry
	for _, e := range scan.Entries {
		if threads[e.Thread] {
			subset = append(subset, e)
		}
	}
	mine := thread.Participant{Session: o.Root.Session, Handle: o.Actor}
	for _, ob := range thread.ReduceObligationsOnly(subset, time.Time{}, nil) {
		if !ob.Open() || ob.Opener.Kind != format.KindReviewRequest || ob.Owner != mine ||
			ob.Requester.Project != "" || ob.Requester.Session != o.Root.Session ||
			ob.Opener.FromProject != "" || ob.Opener.ReplyProject != "" || ob.Opener.ReplyTo != "" {
			continue
		}
		if _, _, matched := boardcontract.MatchMergedReviewRequest(ob.Opener.Context, ob.Opener.ContextError, []boardcontract.MergedReviewPR{landed}); !matched {
			continue
		}
		shortCommit := landed.MergeCommit
		if len(shortCommit) > 12 {
			shortCommit = shortCommit[:12]
		}
		id, sendErr := o.Send(ob.Opener.Thread, Message{
			To:      ob.Requester.Handle,
			Kind:    format.KindStatus,
			Ref:     ob.Opener.ID,
			Label:   "merged",
			Notify:  format.NotifyPassive,
			Subject: fmt.Sprintf("Merged %s#%d at %s", landed.Repo, landed.Number, shortCommit),
			Body:    fmt.Sprintf("Merged %s#%d (%s -> %s at %s); this review request is settled.", landed.Repo, landed.Number, landed.Head, landed.Base, landed.MergeCommit),
		})
		if sendErr == nil && id != "" && o.Result.Landing != nil {
			o.Result.Landing.SettledReviews = append(o.Result.Landing.SettledReviews, ob.Opener.ID)
		}
	}
}

func sameLandingPR(a, b DispatchPR) bool {
	return a.Origin == b.Origin && a.Repo == b.Repo && a.Number == b.Number && a.Base == b.Base && format.CommitIDsEqual(a.Head, b.Head)
}

func mergeWithBaseRetry(verify, merge func() error, wait func(time.Duration)) error {
	for attempt := 0; ; attempt++ {
		if err := verify(); err != nil {
			return err
		}
		err := merge()
		if attempt != 0 || err == nil || !strings.Contains(err.Error(), "Base branch was modified") {
			return err
		}
		wait(10 * time.Second)
	}
}

func (o *operation) emitFinishEvents(current *thread.Obligation, pr DispatchPR) {
	// Review evidence is optional for delivery. Disagreement, an unbound or
	// untyped response, and a missing GO suppress only the reviewed event.
	reviews, _ := o.h.approvals(o.Result.Thread, o.Item, pr.Head, current)
	o.emitLandingEvents(pr, reviews)
}

// A handoff may use the builder/reviewer thread instead of the item thread.
// Bind its response to its addressed reviewer, current assignment and exact head.
type approval struct {
	response thread.Entry
	reason   string
}

func (h history) approvals(itemThread, item, head string, assignment *thread.Obligation) ([]approval, error) {
	requests := map[string]thread.Entry{}
	verdicts := map[string]approval{}
	for _, e := range h.reviews {
		if e.RawTime.Before(assignment.Opener.RawTime) || e.ContextError != "" || e.FromProject != "" || e.ReplyProject != "" || e.ReplyTo != "" {
			continue
		}
		if e.Kind == format.KindReviewRequest {
			task, _, err := format.ParseTaskRef(e.Context)
			if err == nil && (e.Thread == itemThread || task == item) && e.From == assignment.Owner.Handle {
				requests[e.ID] = e
			}
			continue
		}
		if e.From == assignment.Owner.Handle {
			continue
		}
		bound := false
		if len(e.Refs) > 0 {
			req, ok := requests[e.Refs[len(e.Refs)-1]]
			if ok && e.Thread == req.Thread && slices.Contains(req.To, e.From) && slices.Contains(e.To, req.From) {
				commit, present, err := boardcontract.ParseHandoffCommit(req.Context)
				if err != nil || present && !format.CommitIDsEqual(commit, head) {
					continue
				}
				bound = present
			} else if e.Thread != itemThread {
				continue
			}
		} else if e.Thread != itemThread {
			continue
		}
		verdict, present, err := boardcontract.ParseReviewVerdict(e.Context)
		if err != nil {
			return nil, err
		}
		if present {
			if !format.CommitIDsEqual(verdict.Commit, head) {
				continue
			}
			switch verdict.Verdict {
			case boardcontract.ReviewVerdictGo:
				verdicts[e.From] = approval{response: e}
			case boardcontract.ReviewVerdictTransferred:
				delete(verdicts, e.From)
				continue
			default:
				verdicts[e.From] = approval{reason: "review_disagreement"}
			}
			continue
		}
		body, err := originalBody(&e)
		if err != nil {
			return nil, err
		}
		first, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
		first = strings.TrimSpace(first)
		labelled := slices.ContainsFunc(e.Labels, func(s string) bool { return strings.EqualFold(s, "go") })
		goHead := first == "GO "+head || first == "GO on "+head || first == "GO: "+head
		if goHead || (labelled && (first == head || bound)) || (bound && first == "GO") {
			verdicts[e.From] = approval{response: e}
		} else if bound || strings.Contains(first, head) {
			reason := "review_unbound"
			if bound {
				reason = "review_untyped"
			}
			verdicts[e.From] = approval{response: e, reason: reason}
		}
	}
	for _, candidate := range verdicts {
		if candidate.reason == "review_disagreement" {
			return nil, &ReviewRefusal{candidate.reason, fmt.Sprintf("outstanding reviewer disagreement on %s", head)}
		}
	}
	reviewers := make([]string, 0, len(verdicts))
	for reviewer := range verdicts {
		reviewers = append(reviewers, reviewer)
	}
	slices.Sort(reviewers)
	var reviews []approval
	for _, reviewer := range reviewers {
		candidate := verdicts[reviewer]
		switch candidate.reason {
		case "review_untyped":
			return nil, &ReviewRefusal{candidate.reason, fmt.Sprintf("review response from %s on %s has no typed verdict: reply to the review request with amq reply --kind review_response --verdict go", candidate.response.From, head)}
		case "review_unbound":
			return nil, &ReviewRefusal{candidate.reason, fmt.Sprintf("review response from %s on %s has no typed verdict and no commit-bound handoff: obtain a commit-bound handoff first", candidate.response.From, head)}
		}
		reviews = append(reviews, candidate)
	}
	if len(reviews) == 0 {
		return nil, fmt.Errorf("missing independent GO review for %s on %s", item, head)
	}
	slices.SortFunc(reviews, func(a, b approval) int { return cmp.Compare(b.response.ID, a.response.ID) })
	return reviews, nil
}
