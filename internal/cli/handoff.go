package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const (
	handoffSchema   = "amq/handoff/v1"
	handedOffLabel  = "handed-off"
	handoffLockName = ".handoff.lock"

	handoffSent        = "sent"
	handoffAlreadySent = "already sent"
	handoffFailed      = "failed"
	handoffNotSent     = "not sent"
	handoffTextStands  = "the earlier text stands"
	handoffUnrecorded  = "delivered, but not recorded in your outbox: do not run the command again for it, a rerun sends it again"
	// handoffUncertain is a leg that is in its recipient's inbox with a
	// durability that is not confirmed. Its outbox copy was not written.
	handoffUncertain  = "delivered, not confirmed"
	handoffCheckFirst = "check it with amq trace before you send it again; a rerun sends it again"
)

// handoffLeg is one message of a hand-off and what the run did with it.
type handoffLeg struct {
	ID       string          `json:"id"`
	To       string          `json:"to"`
	State    string          `json:"state"`
	Error    string          `json:"error,omitempty"`
	Note     string          `json:"note,omitempty"`
	FollowUp *followUpResult `json:"follow_up,omitempty"`
	News     *followUpResult `json:"news,omitempty"`
}

type handoffReport struct {
	Schema  string     `json:"schema"`
	Request string     `json:"request"`
	Bead    string     `json:"bead,omitempty"`
	Commit  string     `json:"commit"`
	Review  handoffLeg `json:"review"`
	Notice  handoffLeg `json:"notice,omitzero"`
}

// handoff is one run of amq handoff after its checks: the request the
// caller owes, the reviewer, the commit, and the body as given.
type handoff struct {
	me       string
	request  string
	bead     string
	reviewer thread.Participant
	commit   string
	body     string

	requesterLabel string

	report    handoffReport
	reviewOut outgoingOutcome
	reviewMsg outgoingMessage
	legErr    error
	// unrecorded is the error of a delivered leg that a rerun does not find:
	// its outbox copy failed, or its delivery is committed with a durability
	// that is not confirmed. A rerun delivers such a leg again.
	unrecorded error
}

// runHandoff implements amq handoff: a review request for an exact commit to
// a reviewer, then a status to the requester of the request the caller owes.
// Each leg runs as the send or reply step that routes and authorizes it, and
// both steps authorize before either leg writes. A leg already in the
// caller's outbox is not sent again, so a rerun completes a partial run.
func runHandoff(args []string) error {
	fs := flag.NewFlagSet("handoff", flag.ContinueOnError)
	common := addCommonFlags(fs)
	idFlag := fs.String("id", "", "Id of the open request you owe (or use --bead)")
	beadFlag := fs.String("bead", "", "Self-claimed bead id, without a root AMQ request")
	toFlag := fs.String("to", "", "Reviewer handle (at most one; dispatch.reviewers may select it)")
	commitFlag := fs.String("commit", "", "Full commit id of the candidate (40 or 64 lowercase hex characters)")
	bodyFlag := fs.String("body", "", "Body string, @file, or - / empty to read stdin")
	subjectFlag := fs.String("subject", "", "Review request subject (default: Review: <original subject>)")
	sessionFlag := fs.String("session", "", "Reviewer's session, as on send")
	projectFlag := fs.String("project", "", "Reviewer's peer project, as on send")
	followUpFlag := fs.Duration("follow-up", 0, "Notify me if the reviewer has not closed the review request after this duration (e.g. 30m)")
	newsWithinFlag := fs.Duration("news-within", 0, "One notice if the reviewer sends no reply about the review request within this time (e.g. 20m)")
	reminderNotifyFlag := fs.String("reminder-notify", "", "Notification intent of the --follow-up and --news-within notices: wake or passive (default wake)")

	usage := usageWithFlags(fs, "amq handoff --me <agent> (--id <request> | --bead <id>) [--to <reviewer>] --commit <sha> --body <text|@file> [options]",
		"Hand a candidate to a reviewer and tell the requester, in one command.",
		"The reviewer gets a review_request for the commit. The requester of --id gets a",
		"status labelled handed-off that names the reviewer, the commit and the review request.",
		"The request stays open: close it yourself when the reviewed candidate is ready.",
		"",
		"--id must be an open request that you owe. --bead records the task in",
		"context.task_ref without requiring a root requester. A handoff linked to a",
		"work item refuses with exit 6 after the item moves to another seat.",
		"When dispatch.reviewers is configured, an omitted --to selects an eligible",
		"seat by open review count using the amq-board companion (missing or incompatible",
		"amq-board refuses with exit 6). An explicit target outside that pool is a usage error.",
		"Every leg is routed",
		"and authorized before any writes; without a root todo there is no notice.",
		"If the reviewer has no live notifier, wait hook or recent activity, handoff warns",
		"and still delivers. Use --strict to refuse that delivery.",
		"A message already in your",
		"outbox is not sent again: rerunning completes a partial hand-off.",
		"",
		"Examples:",
		"  amq handoff --id <request> --to reviewer --commit <sha> --body \"ready for review\" --follow-up 1h",
		"  amq handoff --bead <bead> --to reviewer --commit <sha> --body @review.txt")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if err := requireMe(common.Me); err != nil {
		return err
	}
	me, err := normalizeHandle(common.Me)
	if err != nil {
		return UsageError("--me: %v", err)
	}
	request := strings.TrimSpace(*idFlag)
	bead := strings.TrimSpace(*beadFlag)
	if request != "" && bead != "" {
		return UsageError("--id and --bead are mutually exclusive")
	}
	if request != "" {
		if _, err := ensureFilename(request); err != nil {
			return UsageError("--id: %v", err)
		}
	} else if bead != "" {
		if _, _, err := format.ParseTaskRef(map[string]any{format.TaskRefKey: bead}); err != nil {
			return UsageError("--bead: %v", err)
		}
	} else {
		return UsageError("one of --id or --bead is required")
	}
	var reviewers []string
	if strings.TrimSpace(*toFlag) != "" {
		reviewers, err = splitRecipients(strings.TrimSpace(*toFlag))
	}
	if err != nil {
		if _, ok := err.(*ExitCodeError); ok {
			return err
		}
		return UsageError("--to: %v", err)
	}
	reviewers = dedupeStrings(reviewers)
	if len(reviewers) > 1 {
		return UsageError("--to takes at most one reviewer (got %d)", len(reviewers))
	}
	commit := strings.TrimSpace(*commitFlag)
	if !format.IsValidCommitOID(commit) {
		return UsageError("--commit must be a full commit id: 40 or 64 lowercase hex characters")
	}
	if *followUpFlag < 0 {
		return UsageError("--follow-up must be >= 0")
	}
	if *newsWithinFlag < 0 {
		return UsageError("--news-within must be >= 0")
	}
	if err := validateReminderNotify(*reminderNotifyFlag, *followUpFlag, *newsWithinFlag); err != nil {
		return err
	}

	body, err := readBody(*bodyFlag, false)
	if err != nil {
		return err
	}

	root := absPath(resolveRoot(common.Root))
	if !dirExists(root) {
		return NotFoundError("root not found at %s", root)
	}
	scanRoot := threadOpenScanRoot(root)
	scan, red, err := thread.ScanObligations([]thread.ScanRoot{scanRoot}, time.Now().UTC().Add(-thread.DefaultObligationMaxAge), func(string, error) error { return nil })
	if err != nil {
		return err
	}
	mine := thread.Participant{Session: scanRoot.Session, Handle: me}
	ob, err := findOwedRequest(scan.Entries, red.Obligations, request, mine)
	if err != nil && request != "" {
		for _, candidate := range red.Obligations {
			if candidate.Opener.ID != request || candidate.Owner != mine || !candidate.Closed {
				continue
			}
			item, ok, parseErr := format.ParseTaskRef(candidate.Opener.Context)
			if parseErr != nil || !ok {
				continue
			}
			history, collectErr := thread.CollectAll([]thread.ScanRoot{scanRoot}, time.Time{}, nil, nil)
			if collectErr != nil {
				return collectErr
			}
			if assignmentErr := checkHandoffAssignment(scanRoot, history.Entries, me, item); assignmentErr != nil {
				return assignmentErr
			}
		}
	}
	if err != nil {
		return err
	}
	if bead != "" {
		// A self-claimed bead may also have a root request; notify its sender
		// when that request is still owed, without making one mandatory.
		for _, candidate := range red.Obligations {
			if !candidate.Open() || candidate.Owner != mine || candidate.Opener.Kind != format.KindTodo {
				continue
			}
			if ref, ok, parseErr := format.ParseTaskRef(candidate.Opener.Context); ok && parseErr == nil && ref == bead && (ob == nil || ob.Opener.RawTime.Before(candidate.Opener.RawTime)) {
				ob = candidate
			}
		}
	}
	session := strings.TrimSpace(*sessionFlag)
	project := strings.TrimSpace(*projectFlag)
	reviewer := thread.Participant{Project: project, Session: session}
	if len(reviewers) == 1 {
		reviewer.Handle = reviewers[0]
	}
	if reviewer.Session == "" && reviewer.Handle != "" {
		reviewer.Session = mine.Session
	}
	if reviewer == mine {
		return UsageError("the reviewer is you; hand off to another agent")
	}
	if ob != nil && reviewer == ob.Requester {
		return errors.New("the reviewer is the requester of this request; answer the request with amq reply")
	}

	if ob != nil {
		request = ob.Opener.ID
	}
	assignmentItem := bead
	if assignmentItem == "" && ob != nil {
		assignmentItem, _, _ = format.ParseTaskRef(ob.Opener.Context)
	}
	if assignmentItem != "" {
		history, err := thread.CollectAll([]thread.ScanRoot{scanRoot}, time.Time{}, nil, nil)
		if err != nil {
			return err
		}
		if err := checkHandoffAssignment(scanRoot, history.Entries, me, assignmentItem); err != nil {
			return err
		}
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return err
	}
	sourceFS, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return err
	}
	defer func() { _ = sourceFS.Close() }()
	authority := sourceFS
	pin, err := loadSessionPin()
	if err != nil {
		return err
	}
	base, id := localMailboxConfigAuthority(root, pin, false)
	if base != "" && base != authority.Base() {
		authority, err = openConfigAuthority(base, id)
		if err != nil {
			return err
		}
		defer func() { _ = authority.Close() }()
	}
	reviewerSelector := &handoff{me: me, request: request, bead: bead, commit: commit, reviewer: reviewer}
	if ob != nil {
		reviewerSelector.requesterLabel = participantLabel(ob.Requester)
	}
	initialSelector := *reviewerSelector
	if err := reviewerSelector.resolveReviewer(sourceFS, authority, mine.Session); err != nil {
		return err
	}
	reviewer = reviewerSelector.reviewer
	h := &handoff{
		me:       me,
		request:  request,
		bead:     bead,
		reviewer: reviewer,
		commit:   commit,
		body:     body,
	}
	if ob != nil {
		h.requesterLabel = participantLabel(ob.Requester)
	}
	h.report = handoffReport{
		Schema:  handoffSchema,
		Request: request,
		Bead:    bead,
		Commit:  commit,
		Review:  handoffLeg{To: participantLabel(h.reviewer), State: handoffNotSent},
		Notice:  handoffLeg{To: h.requesterLabel, State: handoffNotSent},
	}

	subject := strings.TrimSpace(*subjectFlag)
	if subject == "" {
		original := "bead " + bead
		if ob != nil {
			original = ob.Opener.Subject
		}
		if original == "" {
			original = "(no subject)"
		}
		subject = "Review: " + original
	}
	handoffData := map[string]any{
		"reviewer": participantLabel(h.reviewer),
		"commit":   commit,
	}
	if request != "" {
		handoffData["request"] = request
		handoffData["requester"] = h.requesterLabel
	}
	reviewContextData := map[string]any{boardcontract.HandoffKey: handoffData}
	if bead != "" {
		handoffData["bead"] = bead
		reviewContextData[format.TaskRefKey] = bead
	} else if ref, ok, _ := format.ParseTaskRef(ob.Opener.Context); ok {
		reviewContextData[format.TaskRefKey] = ref
	}
	reviewContext, err := json.Marshal(reviewContextData)
	if err != nil {
		return err
	}
	stepArgs := []string{"--me", me}
	if common.rootExplicit() {
		stepArgs = append(stepArgs, "--root", common.Root)
	}
	if common.Strict {
		stepArgs = append(stepArgs, "--strict")
	}
	leg1Args := append(slices.Clone(stepArgs), "--to", reviewer.Handle)
	if session != "" {
		leg1Args = append(leg1Args, "--session", session)
	}
	if project != "" {
		leg1Args = append(leg1Args, "--project", project)
	}
	leg1Args = append(leg1Args,
		"--kind", format.KindReviewRequest, "--notify", format.NotifyWake,
		"--subject", subject,
		"--context", string(reviewContext))
	if *followUpFlag > 0 {
		leg1Args = append(leg1Args, "--follow-up", followUpFlag.String())
	}
	if *newsWithinFlag > 0 {
		leg1Args = append(leg1Args, "--news-within", newsWithinFlag.String())
	}
	if *reminderNotifyFlag != "" {
		leg1Args = append(leg1Args, "--reminder-notify", *reminderNotifyFlag)
	}
	leg2Args := []string(nil)
	if ob != nil {
		leg2Args = append(slices.Clone(stepArgs), "--id", ob.Opener.ID, "--kind", format.KindStatus, "--notify", format.NotifyPassive, "--labels", handedOffLabel)
	}

	ran := false
	deliver := func(m1, m2 outgoingMessage) error {
		m1.body = h.body
		if m2.deliveryFS != nil {
			m2.body = fmt.Sprintf("%s\n\n%s", h.noticeLine(), h.body)
		}
		if err := authorizeOutgoingBody(m1, m1.body); err != nil {
			return err
		}
		if m2.deliveryFS != nil {
			if err := authorizeOutgoingBody(m2, m2.body); err != nil {
				return err
			}
		}
		roots := []string{sourceFS.Base(), m1.deliveryFS.Base()}
		if m2.deliveryFS != nil {
			roots = append(roots, m2.deliveryFS.Base())
		}
		handles, err := zapgate.AdmitAll(roots...)
		if err != nil {
			return err
		}
		defer func() {
			for _, h := range handles {
				h.Release()
			}
		}()
		deliverAuthorized := func() error {
			if !os.SameFile(sourceFS.FileInfo(), m1.sourceFS.FileInfo()) || (m2.sourceFS != nil && !os.SameFile(sourceFS.FileInfo(), m2.sourceFS.FileInfo())) {
				return ContextMismatchError("handoff source changed")
			}
			release, err := lockHandoffs(sourceFS, me)
			if err != nil {
				return err
			}
			defer release()
			// A concurrent retry may have recorded a different automatic selection
			// while the routes were being planned. Never deliver to a stale choice.
			if initialSelector.reviewer.Handle == "" {
				if err := initialSelector.resolveReviewer(sourceFS, authority, mine.Session); err != nil {
					return err
				}
				if initialSelector.reviewer != reviewer {
					return ActionRequiredError("handoff reviewer changed; retry the handoff")
				}
			}
			m1.admission, m2.admission = handles[0], handles[0]
			ran = true
			h.handOff(m1, m2)
			return nil
		}
		if m1.me == thread.HumanHandle {
			return instruction.WithOwnerEvidenceLock(m1.sourceFS, deliverAuthorized)
		}
		return deliverHandoffWithOwnerReferenceLock(m1, m2, deliverAuthorized)
	}
	err = planSendStep(leg1Args, nil, false, true, "", func(m1 outgoingMessage) error {
		if len(leg2Args) == 0 {
			return deliver(m1, outgoingMessage{})
		}
		return runReplyStep(leg2Args, func(m2 outgoingMessage) error { return deliver(m1, m2) })
	})
	if !ran {
		return err
	}
	return h.print(common.JSON)
}

// lockHandoffs takes the caller's hand-off lock, which serializes every
// hand-off of one agent, waiting while another run holds it.
func lockHandoffs(root *fsq.DeliveryRoot, me string) (func(), error) {
	if !lock.AdvisoryLockAvailable() {
		return nil, errors.New("a hand-off needs advisory file locks, which this platform lacks")
	}
	file, err := root.OpenLockFile(fsq.AgentBase("", me), handoffLockName, 0o600)
	if err != nil {
		return nil, fmt.Errorf("hand-off lock: %w", err)
	}
	if err := lock.Lock(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("hand-off lock: %w", err)
	}
	return func() {
		_ = lock.Unlock(file)
		_ = file.Close()
	}, nil
}

// checkHandoffAssignment follows authoritative replacements from the caller's
// settled assignment. A stop notice is optional evidence, never the authority.
func checkHandoffAssignment(root thread.ScanRoot, entries []thread.Entry, me, bead string) error {
	threadID := format.DispatchThreadID(bead)
	var messages []thread.Entry
	for _, e := range entries {
		if e.Thread == threadID {
			messages = append(messages, e)
		}
	}
	red := thread.ReduceObligations([]thread.ScanRoot{root}, messages, time.Time{}, nil)
	byID := make(map[string]*thread.Obligation, len(red.Obligations))
	for _, ob := range red.Obligations {
		byID[ob.Opener.ID] = ob
	}
	var current *thread.Obligation
	for _, ob := range red.Obligations {
		if ob.Owner.Handle != me || ob.Owner.Project != "" || ob.Opener.Kind != format.KindTodo || ob.Opener.ContextError != "" || len(ob.Opener.To) != 1 {
			continue
		}
		ref, ok, err := format.ParseTaskRef(ob.Opener.Context)
		if err == nil && ok && ref == bead && (current == nil || ob.Opener.RawTime.After(current.Opener.RawTime)) {
			current = ob
		}
	}
	if current == nil || !current.Closed {
		return nil
	}
	movedAt := current.ClosedBy.Created
	seen := map[string]bool{}
	for {
		successor, _ := thread.ReplacementID(current.Opener, current.ClosedBy)
		if successor == "" || seen[successor] {
			break
		}
		seen[successor] = true
		next := byID[successor]
		if next == nil || !thread.ValidSuccessor(current.Opener, next.Opener) {
			break
		}
		current, movedAt = next, current.ClosedBy.Created
	}
	if current.Owner.Handle == me {
		return nil
	}
	return ActionRequiredError("work item %s moved from %s to %s at %s; stop this handoff and send %s your branch and worktree", bead, me, current.Owner.Handle, movedAt, current.Owner.Handle)
}

// findOwedRequest returns the open obligation of the opener id that mine
// owes, or the refusal that says why there is none. A bead hand-off has no
// required root obligation.
func findOwedRequest(entries []thread.Entry, obligations []*thread.Obligation, id string, mine thread.Participant) (*thread.Obligation, error) {
	if id == "" {
		return nil, nil
	}
	closed, requested := false, false
	for _, ob := range obligations {
		if ob.Opener.ID != id {
			continue
		}
		switch {
		case ob.Owner == mine && ob.Open():
			return ob, nil
		case ob.Owner == mine && ob.Closed:
			closed = true
		case ob.Requester == mine:
			requested = true
		}
	}
	switch {
	case closed:
		return nil, fmt.Errorf("request %s is closed; a hand-off is for an open request you owe", id)
	case requested:
		return nil, errors.New("you sent this request; a hand-off is for a request you owe")
	}
	for _, entry := range entries {
		if entry.ID == id && !thread.OpensObligation(entry.Kind, entry.Labels) {
			return nil, fmt.Errorf("message %s is not a request (kind %q); a hand-off is for a request you owe", id, entry.Kind)
		}
	}
	return nil, fmt.Errorf("request %s not found among your open requests", id)
}

// handOff writes the legs the caller's outbox does not hold yet: the review
// request, then, once it is delivered or already sent, the notice. The
// request's state and the strict registration of a same-project leg were
// read once, before the legs: a request that closes meanwhile still gets its
// hand-off, as it would from the two commands typed one after the other.
func (h *handoff) handOff(m1, m2 outgoingMessage) {
	m1.body = h.body
	h.reviewMsg = m1
	review := &h.report.Review
	found, ok, err := h.findSent(m1.sourceFS, h.isReview)
	switch {
	case err != nil:
		h.fail(review, err)
		return
	case ok:
		review.ID, review.State = found.ID, handoffAlreadySent
		review.Note = h.earlierText(m1.sourceFS, found, m1.body)
		if found.Subject != m1.subject {
			review.Note = handoffTextStands
		}
	default:
		if warning := h.reviewerPresenceWarning(m1); warning != "" {
			if m1.strict {
				h.fail(review, errors.New(warning))
				return
			}
			fmt.Fprintln(os.Stderr, "warning:", warning)
		}
		o, delivered := h.send(review, m1)
		if !delivered {
			return
		}
		h.reviewOut = o
		review.FollowUp, review.News = o.FollowUp, o.News
	}

	if h.requesterLabel == "" {
		return
	}
	m2.body = fmt.Sprintf("%s\n\n%s", h.noticeLine(), h.body)
	m2.context = map[string]any{"handoff": map[string]any{
		"review":   review.ID,
		"reviewer": participantLabel(h.reviewer),
		"commit":   h.commit,
	}}
	notice := &h.report.Notice
	found, ok, err = h.findSent(m2.sourceFS, h.isNotice)
	switch {
	case err != nil:
		h.fail(notice, err)
	case ok:
		notice.ID, notice.State = found.ID, handoffAlreadySent
		notice.Note = h.earlierText(m2.sourceFS, found, m2.body)
	default:
		h.send(notice, m2)
	}
}

// reviewerPresenceWarning uses the destination queue, including for routed handoffs.
func (h *handoff) reviewerPresenceWarning(m outgoingMessage) string {
	active := func(handle string) bool {
		var p presence.Presence
		data, err := m.deliveryFS.ReadRegularNoFollow(filepath.Join(fsq.AgentBase("", handle), "presence.json"))
		recent := err == nil && presence.Decode(data, &p) == nil && recentPresence(p.LastSeen)
		return resolvePresenceSource(m.deliveryRoot, handle, recent) != ""
	}
	if h.reviewer.Handle == reservedHumanHandle || active(h.reviewer.Handle) {
		return ""
	}
	fact := fmt.Sprintf("reviewer %s has no live notifier, wait hook or recent activity", participantLabel(h.reviewer))
	entries, err := m.deliveryFS.ReadDir("agents")
	if err != nil {
		return fact + ". Active reviewers could not be listed"
	}
	var alternatives []string
	for _, entry := range entries {
		candidate := h.reviewer
		candidate.Handle = entry.Name()
		if !entry.IsDir() || fsq.ValidateHandle(candidate.Handle) != nil || candidate.Handle == reservedHumanHandle || candidate == h.reviewer {
			continue
		}
		if candidate == (thread.Participant{Handle: h.me, Session: m.sourceSession}) || participantLabel(candidate) == h.requesterLabel {
			continue
		}
		if active(candidate.Handle) {
			alternatives = append(alternatives, candidate.Handle)
		}
	}
	if len(alternatives) == 0 {
		return fact + ". No other eligible reviewer shows activity"
	}
	slices.Sort(alternatives)
	return fact + ". Active reviewers: " + strings.Join(alternatives, ", ")
}

// noticeLine is the generated first line of the notice to the requester.
func (h *handoff) noticeLine() string {
	return fmt.Sprintf("Handed to %s for review: %s. Review request %s.", participantLabel(h.reviewer), h.commit, h.report.Review.ID)
}

// send writes one leg and records what happened to it. delivered reports
// that the message is in its recipient's inbox.
func (h *handoff) send(leg *handoffLeg, m outgoingMessage) (o outgoingOutcome, delivered bool) {
	o, err := sendOutgoing(m)
	leg.ID = o.ID
	leg.State, leg.Error, leg.Note = legOutcome(o, err)
	switch leg.State {
	case handoffFailed:
		h.legErr = err
		return o, false
	case handoffUncertain:
		h.unrecorded = errors.Join(h.unrecorded, err)
	default:
		if leg.Note == handoffUnrecorded {
			h.unrecorded = errors.Join(h.unrecorded, fmt.Errorf("hand-off message %s to %s was delivered, but not recorded in your outbox: %w", leg.ID, leg.To, o.OutboxErr))
		}
	}
	return o, true
}

// legOutcome classifies one send. A delivery error that is committed with
// an indeterminate durability left the message in the inbox and no outbox
// copy; any other delivery error left nothing. An outbox error that is
// committed left a copy that a rerun finds; any other outbox error left
// none.
func legOutcome(o outgoingOutcome, err error) (state, errText, note string) {
	var committed *fsq.CommittedDurabilityError
	switch {
	case err != nil && errors.As(err, &committed):
		return handoffUncertain, err.Error(), handoffCheckFirst
	case err != nil:
		return handoffFailed, err.Error(), ""
	case o.OutboxErr != nil && errors.As(o.OutboxErr, &committed):
		return handoffSent, "outbox: " + o.OutboxErr.Error(), ""
	case o.OutboxErr != nil:
		return handoffSent, "outbox: " + o.OutboxErr.Error(), handoffUnrecorded
	}
	return handoffSent, "", ""
}

// fail marks a leg that was not written.
func (h *handoff) fail(leg *handoffLeg, err error) {
	leg.State, leg.Error = handoffFailed, err.Error()
	h.legErr = err
}

// isReview matches the review request of this hand-off.
func (h *handoff) isReview(hdr format.Header) bool {
	ctx := handoffContext(hdr)
	if hdr.Kind != format.KindReviewRequest || !slices.Equal(hdr.To, []string{h.reviewer.Handle}) || ctx["reviewer"] != participantLabel(h.reviewer) || ctx["commit"] != h.commit {
		return false
	}
	requester, _ := ctx["requester"].(string)
	if requester != h.requesterLabel {
		return false
	}
	if h.bead != "" {
		return ctx["bead"] == h.bead
	}
	return ctx["request"] == h.request
}

// isNotice matches the notice of this hand-off to the requester.
func (h *handoff) isNotice(hdr format.Header) bool {
	return hdr.Kind == format.KindStatus &&
		slices.Contains(hdr.Labels, handedOffLabel) &&
		slices.Contains(hdr.Refs, h.request) &&
		handoffContext(hdr)["review"] == h.report.Review.ID
}

func handoffContext(hdr format.Header) map[string]any {
	ctx, _ := hdr.Context["handoff"].(map[string]any)
	return ctx
}

// sentMessage is a message found in the caller's outbox/sent.
type sentMessage struct {
	ID      string
	Name    string
	Subject string
}

// findSent returns the oldest message in the caller's outbox/sent whose
// header matches, reading headers only. An outbox that cannot be listed, or
// a message in it whose header cannot be read, is an error: that message can
// be the leg, so the leg is not written.
func (h *handoff) findSent(root *fsq.DeliveryRoot, match func(format.Header) bool) (sentMessage, bool, error) {
	dir := fsq.MailboxRootRelativePath(h.me, fsq.MailboxOutboxSent)
	entries, err := root.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return sentMessage{}, false, nil
	}
	if err != nil {
		return sentMessage{}, false, fmt.Errorf("cannot check your outbox for an earlier hand-off: %w", err)
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		name := filepath.Join(dir, entry.Name())
		hdr, err := format.ReadHeaderFileRoot(root, name)
		if err != nil {
			return sentMessage{}, false, fmt.Errorf("cannot check your outbox for an earlier hand-off: %s: %w", name, err)
		}
		if match(hdr) {
			return sentMessage{ID: hdr.ID, Name: name, Subject: hdr.Subject}, true, nil
		}
	}
	return sentMessage{}, false, nil
}

// earlierText returns the note for a leg found already sent whose stored
// body is not the body this run would send.
func (h *handoff) earlierText(root *fsq.DeliveryRoot, found sentMessage, body string) string {
	msg, err := format.ReadMessageFileRoot(root, found.Name)
	if err == nil {
		if body != "" && !strings.HasSuffix(body, "\n") {
			body += "\n"
		}
		if msg.Body == body {
			return ""
		}
	}
	return handoffTextStands
}

// print reports both legs and returns the error of a failed leg or of a
// clock that is not armed.
func (h *handoff) print(asJSON bool) error {
	review, notice := h.report.Review, h.report.Notice
	var errs []error
	if h.legErr != nil {
		errs = append(errs, h.legErr)
	}
	if h.reviewOut.ClockErr != nil {
		errs = append(errs, h.reviewOut.ClockErr)
	}
	if h.unrecorded != nil {
		errs = append(errs, h.unrecorded)
	}
	var outErr error
	if len(errs) > 0 {
		outErr = WithExitCode(1, errors.Join(errs...))
	}
	if asJSON {
		report := h.report
		if h.requesterLabel == "" {
			report.Notice = handoffLeg{}
		}
		if err := writeJSON(os.Stdout, report); err != nil {
			return err
		}
		return outErr
	}
	if err := writeStdout("%s\n", legLine("Review request", review)); err != nil {
		return err
	}
	if review.State == handoffSent {
		if err := printClockLines(h.reviewMsg, h.reviewOut); err != nil {
			return err
		}
	}
	if h.requesterLabel != "" {
		if err := writeStdout("%s\n", legLine("Notice", notice)); err != nil {
			return err
		}
	}
	if h.requesterLabel != "" && notice.State == handoffFailed {
		// A rerun finds a recorded review and sends the notice only. For a
		// review it does not find, the notice goes out by hand.
		next := "run the same command again to complete the hand-off\n"
		if !recorded(review) {
			next = fmt.Sprintf("do not run the command again; tell the requester yourself with a reply to the request, kind status, label %s, and this text:\n  %s\n", handedOffLabel, h.noticeLine())
		}
		if err := writeStdout("%s", next); err != nil {
			return err
		}
	}
	return outErr
}

// recorded reports whether a rerun finds leg in the caller's outbox.
func recorded(leg handoffLeg) bool {
	return leg.State == handoffAlreadySent || leg.State == handoffSent && leg.Note != handoffUnrecorded
}

// legLine is one line of the text report: "<what> <id> to <who>: <state>".
func legLine(what string, leg handoffLeg) string {
	line := what
	if leg.ID != "" {
		line += " " + leg.ID
	}
	line += " to " + leg.To + ": " + leg.State
	if leg.Error != "" {
		line += ": " + leg.Error
	}
	if leg.Note != "" {
		line += "; " + leg.Note
	}
	return line
}
