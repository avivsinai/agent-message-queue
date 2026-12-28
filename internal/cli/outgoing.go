package cli

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/followup"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/picture"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/receipt"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const followUpHelp = "Notify me if the recipient has not closed this request, or for another kind of message not replied, after this duration (e.g. 30m); the recipient sees the reply time"

const newsWithinHelp = "One notice if the recipient sends you nothing about this message within this time (e.g. 20m)"

// outgoingMessage is a send or reply whose route, capabilities, and rosters
// are authorized. sendOutgoingAuthorized owns every step from there to the report.
type outgoingMessage struct {
	command string // names --wait-for errors: "send" or "reply"
	verb    string // leads the text report: "Sent" or "Replied"

	me         string
	recipients []string
	thread     string
	subject    string
	refs       []string
	notify     string
	priority   string
	kind       string
	labels     []string
	context    map[string]any
	body       string
	pictures   []picture.Picture
	// decisionOpener is the exact decision question a direct owner answer
	// must revalidate under the source-root obligation lock.
	decisionOpener *format.Header

	// sourceSession is the sender's session, empty at a base root. It decides
	// whether reply_to names handle@session or the bare handle.
	sourceSession string
	sourceProject string
	targetProject string
	targetSession string
	// targetHost is a pinned host/agent destination. Bridge transfer is the
	// delivery stage; local receipts and reminder clocks are unavailable.
	targetHost string

	sourceFS     *fsq.DeliveryRoot
	deliveryFS   *fsq.DeliveryRoot
	deliveryRoot string
	sourceRoot   string
	strict       bool

	// localAuthorization, when set, prepares local mailboxes and must still
	// verify immediately before delivery.
	localAuthorization *fsq.MailboxConfigAuthorization
	// Cross-project deliveries re-check both rosters through these
	// capabilities immediately before delivery.
	sourceConfigFS      *fsq.DeliveryRoot
	sourceConfigPresent bool
	peerConfigFS        *fsq.DeliveryRoot
	peerConfigPresent   bool
	// explainPeerDeliveryError, when set, may replace an uncommitted peer
	// delivery error with a diagnosis; nil keeps the delivery error.
	explainPeerDeliveryError func(recipient string) error

	// followUp, when positive, arms a follow-up timer in the sender's mailbox
	// for the one recipient.
	followUp time.Duration
	// newsWithin, when positive, arms a news timer in the sender's mailbox
	// for the one recipient.
	newsWithin time.Duration
	// reminderNotify is the notification intent of those clocks' notices;
	// empty is wake.
	reminderNotify string

	waitFor     string
	waitTimeout time.Duration
	// waitTimeoutHint follows the standard --wait-for timeout text.
	waitTimeoutHint string

	json bool
	// displaySession is the report's session; sourceSessionDisplay is its
	// source_session on cross-session reports.
	displaySession       string
	sourceSessionDisplay string
	jsonExtra            map[string]any
	// importID and importCreated pin replayable owner-history notices. Ordinary
	// send and reply leave both zero and keep generated IDs and the current time.
	importID      string
	importCreated time.Time
	// outID, when non-nil, receives the message id sendOutgoing minted.
	outID *string
	// silent suppresses every printer from send/reply. The embedding command
	// owns its stdout. Outbox errors still reach the caller through return.
	silent bool

	// propagateOutboxReportError returns a failed outbox warning write.
	propagateOutboxReportError bool

	// admission is the zap slot handle for this unit. sendOutgoing requires
	// it: the embedding command admitted at its root and passes the handle
	// here so nested work never re-reads the gate.
	admission *zapgate.Handle
}

// outgoingOutcome is what sendOutgoing did after delivery: the message id,
// the outbox copy's error, each requested clock, and the --wait-for result.
type outgoingOutcome struct {
	ID            string
	OutboxErr     error
	OutboxWritten bool
	FollowUp      *followUpResult
	News          *followUpResult
	// ClockErr names each requested clock that is not armed; the message is
	// delivered either way.
	ClockErr error
	Wait     *waitForResult
	WaitErr  error
}

// deliverWithOwnerReferenceLock serializes a user-bound delivery with pruning
// when its refs name owner evidence.
func deliverWithOwnerReferenceLock(m outgoingMessage, deliver func(outgoingMessage) error) error {
	if !slices.Contains(m.recipients, thread.HumanHandle) {
		return deliver(m)
	}
	return instruction.WithOwnerEvidenceReferenceLock(m.deliveryFS, m.refs, func() error {
		return deliver(m)
	})
}

// evidenceRootOrderKey orders locks by physical directory identity, the same
// identity the dedupe uses, so every alias sorts the same in every process.
// SHORTCUT: where identity is unavailable (Windows) it falls back to the
// resolved path, then the raw path; bounded locks make a mismatched order a
// busy retry. Use the volume serial and file index for the same guarantee.
func evidenceRootOrderKey(root *fsq.DeliveryRoot) string {
	if id, err := fsq.StableTreeIdentityInfo(root.FileInfo()); err == nil {
		return "id:" + id
	}
	if path, err := filepath.EvalSymlinks(root.Base()); err == nil {
		return "path:" + path
	}
	return "path:" + root.Base()
}

func deliverHandoffWithOwnerReferenceLock(first, second outgoingMessage, deliver func() error) error {
	type evidenceRoot struct {
		root *fsq.DeliveryRoot
		key  string
		refs []string
	}
	var roots []evidenceRoot
	for _, message := range []outgoingMessage{first, second} {
		if message.deliveryFS == nil || !slices.Contains(message.recipients, thread.HumanHandle) {
			continue
		}
		index := slices.IndexFunc(roots, func(current evidenceRoot) bool {
			return os.SameFile(current.root.FileInfo(), message.deliveryFS.FileInfo())
		})
		if index < 0 {
			roots = append(roots, evidenceRoot{root: message.deliveryFS, refs: slices.Clone(message.refs)})
			continue
		}
		roots[index].refs = append(roots[index].refs, message.refs...)
	}
	if len(roots) > 1 {
		for i := range roots {
			roots[i].key = evidenceRootOrderKey(roots[i].root)
		}
		slices.SortFunc(roots, func(a, b evidenceRoot) int { return strings.Compare(a.key, b.key) })
	}
	var deliverAt func(int) error
	deliverAt = func(index int) error {
		if index == len(roots) {
			return deliver()
		}
		return instruction.WithOwnerEvidenceReferenceLock(roots[index].root, roots[index].refs, func() error {
			return deliverAt(index + 1)
		})
	}
	return deliverAt(0)
}

func withOwnerSendEvidenceLocks(m outgoingMessage, send func() error) error {
	type evidenceRoot struct {
		root   *fsq.DeliveryRoot
		key    string
		refs   []string
		source bool
	}
	var roots []evidenceRoot
	add := func(root *fsq.DeliveryRoot, refs []string, source bool) {
		if root == nil {
			return
		}
		index := slices.IndexFunc(roots, func(current evidenceRoot) bool {
			return os.SameFile(current.root.FileInfo(), root.FileInfo())
		})
		if index < 0 {
			roots = append(roots, evidenceRoot{root: root, refs: slices.Clone(refs), source: source})
			return
		}
		roots[index].refs = append(roots[index].refs, refs...)
		roots[index].source = roots[index].source || source
	}
	add(m.sourceFS, nil, true)
	if m.deliveryFS != nil && slices.Contains(m.recipients, thread.HumanHandle) {
		add(m.deliveryFS, m.refs, false)
	}
	if len(roots) > 1 {
		for i := range roots {
			roots[i].key = evidenceRootOrderKey(roots[i].root)
		}
		slices.SortFunc(roots, func(a, b evidenceRoot) int { return strings.Compare(a.key, b.key) })
	}
	var lockAt func(int) error
	lockAt = func(index int) error {
		if index == len(roots) {
			return send()
		}
		current := roots[index]
		next := func() error { return lockAt(index + 1) }
		if current.source {
			return instruction.WithOwnerEvidenceLock(current.root, next)
		}
		return instruction.WithOwnerEvidenceReferenceLock(current.root, current.refs, next)
	}
	return lockAt(0)
}

func sendOutgoingAuthorized(m outgoingMessage) (outgoingOutcome, error) {
	var out outgoingOutcome
	if err := requireStatusNotify(m); err != nil {
		return out, err
	}
	send := func() error {
		var err error
		out, err = sendOutgoing(m)
		return err
	}
	if m.me != thread.HumanHandle {
		err := deliverWithOwnerReferenceLock(m, func(outgoingMessage) error { return send() })
		return out, err
	}
	deliver := func() error {
		err := withOwnerSendEvidenceLocks(m, send)
		if err == nil && out.OutboxWritten {
			if aliasErr := allocateOutgoingDisplayAlias(m, out.ID); aliasErr != nil && !displayid.Deferred(aliasErr) {
				_ = writeStderr("warning: display alias deferred for %s: %v\n", out.ID, aliasErr)
			}
		}
		return err
	}
	if m.decisionOpener != nil {
		err := thread.WithObligationReplyLock(m.sourceFS, m.decisionOpener.ID, func() error {
			if err := revalidateDecisionAnswer(m); err != nil {
				return err
			}
			return deliver()
		})
		return out, err
	}
	return out, deliver()
}

type ownerDecisionClosedError struct{ openerID string }

func (e *ownerDecisionClosedError) Error() string {
	return fmt.Sprintf("decision question %s was already answered", e.openerID)
}

// revalidateDecisionAnswer compares the opener and route under the same lock
// the phone answer uses. Closed is a typed refusal; every other discrepancy
// leaves the outcome unverified and refuses before delivery.
func revalidateDecisionAnswer(m outgoingMessage) error {
	scanRoot := threadOpenScanRoot(m.sourceRoot)
	scan, reduced, err := thread.ScanObligations([]thread.ScanRoot{scanRoot}, time.Time{}, func(_ string, readErr error) error { return readErr })
	if err != nil {
		return fmt.Errorf("could not revalidate decision question %s: %w", m.decisionOpener.ID, err)
	}
	if decisionReductionUncertain(scan, reduced, scanRoot.Session, m.decisionOpener, m.me) {
		return fmt.Errorf("could not revalidate decision question %s: ambiguous obligation reduction", m.decisionOpener.ID)
	}
	requesterSession := m.targetSession
	if m.targetProject == "" && requesterSession == "" {
		requesterSession = scanRoot.Session
	}
	expectedOwner := thread.Participant{Session: scanRoot.Session, Handle: m.me}
	expectedRequester := thread.Participant{Project: m.targetProject, Session: requesterSession, Handle: m.recipients[0]}
	var obligation *thread.Obligation
	for _, current := range reduced.Obligations {
		if current.Opener == nil || current.Opener.ID != m.decisionOpener.ID || current.Owner != expectedOwner || current.Requester != expectedRequester {
			continue
		}
		if obligation != nil {
			return fmt.Errorf("could not revalidate decision question %s: duplicate obligations", m.decisionOpener.ID)
		}
		obligation = current
	}
	if obligation == nil {
		return fmt.Errorf("could not revalidate decision question %s: no obligation", m.decisionOpener.ID)
	}
	got := *obligation.Opener
	got.Occurrences = nil
	want := thread.EntryFromHeader(*m.decisionOpener)
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("could not revalidate decision question %s: opener or route changed", m.decisionOpener.ID)
	}
	if !obligation.Open() {
		return UsageError("%w", &ownerDecisionClosedError{openerID: m.decisionOpener.ID})
	}
	return nil
}

// decisionReductionUncertain ignores diagnostics confined to unrelated
// threads. A diagnostic with no readable lineage, or one whose lineage can
// reach the selected opener, refuses: its effect on this answer is unknowable.
func decisionReductionUncertain(scan thread.ScanResult, reduced *thread.Reduction, session string, opener *format.Header, owner string) bool {
	openerTime := thread.EntryFromHeader(*opener).RawTime
	entriesByID := make(map[string]thread.Entry, len(scan.Entries))
	entriesByPath := make(map[string]thread.Entry, len(scan.Entries))
	for _, entry := range scan.Entries {
		entriesByID[entry.ID] = entry
		for _, occurrence := range entry.Occurrences {
			entriesByPath[occurrence.Path] = entry
		}
	}
	var couldAffect func(thread.Entry, map[string]bool) bool
	couldAffect = func(entry thread.Entry, seen map[string]bool) bool {
		if entry.Thread == opener.Thread {
			return true
		}
		if len(entry.Refs) == 0 {
			return false
		}
		parentID := entry.Refs[len(entry.Refs)-1]
		if parentID == opener.ID {
			return true
		}
		if seen[parentID] {
			return true
		}
		seen[parentID] = true
		parent, ok := entriesByID[parentID]
		if ok {
			// Always follow known ancestry: an older intermediate record may
			// still reach the selected opener when message clocks are skewed.
			return couldAffect(parent, seen)
		}
		// Ignore only a missing lineage boundary with a valid timestamp older
		// than the opener. RawTime's zero value means an invalid timestamp and
		// must remain uncertain; missing lineage never gains an inferred age.
		return entry.RawTime.IsZero() || openerTime.IsZero() || !entry.RawTime.Before(openerTime)
	}
	for _, skipped := range reduced.Skipped {
		entry, ok := entriesByPath[skipped.Path]
		if !ok || couldAffect(entry, map[string]bool{entry.ID: true}) {
			return true
		}
	}
	keySession := session
	if keySession == "" {
		keySession = "."
	}
	selectedKey := keySession + "/" + opener.ID + "/" + owner
	for _, ambiguous := range reduced.Ambiguous {
		entry, ok := entriesByID[ambiguous.ID]
		if slices.Contains(ambiguous.Candidates, selectedKey) || !ok || couldAffect(entry, map[string]bool{entry.ID: true}) {
			return true
		}
	}
	for _, unresolved := range reduced.Unresolved {
		entry, ok := entriesByID[unresolved.ID]
		if unresolved.MissingRef == opener.ID || !ok || couldAffect(entry, map[string]bool{entry.ID: true}) {
			return true
		}
	}
	return false
}

func reportOutgoing(m outgoingMessage, o outgoingOutcome, err error) error {
	if err != nil {
		if m.json && !m.silent {
			var closed *ownerDecisionClosedError
			if errors.As(err, &closed) {
				return joinOutcomeErr(err, printOwnerDecisionClosed(m))
			}
			return joinOutcomeErr(err, printIndeterminateDelivery(m, o, err))
		}
		return err
	}
	if m.silent {
		// The embedding command owns its stdout/stderr. Surface outbox errors
		// (only write failures, never success toasts) through the caller.
		return o.OutboxErr
	}
	if m.waitFor != "" {
		r, err := receipt.WaitForDeliveryRoot(m.deliveryFS, o.ID, m.recipients[0], m.waitFor, m.waitTimeout, 1*time.Second)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			o.Wait = &waitForResult{Event: "timeout", Stage: m.waitFor, Timeout: m.waitTimeout.String()}
			o.WaitErr = TimeoutError("%s --wait-for %s timed out after %s%s", m.command, m.waitFor, m.waitTimeout, m.waitTimeoutHint)
		} else if err != nil {
			o.Wait = &waitForResult{Event: "error", Stage: m.waitFor, Detail: err.Error()}
			o.WaitErr = fmt.Errorf("%s --wait-for: %w", m.command, err)
		} else {
			o.Wait = &waitForResult{Event: "matched", Stage: m.waitFor, Receipt: &r}
		}
	}
	return printOutgoing(m, o)
}

// sendOutgoing builds, delivers, and records one authorized message, then
// arms its clocks; it prints nothing. Local
// delivery verifies its mailbox authorization last; cross-project delivery
// re-checks both rosters and never creates peer directories; any routed
// delivery verifies the source base first. Its error means not delivered,
// or delivered with indeterminate durability; a silent message returns
// after the outbox copy, with no clocks.
func sendOutgoing(m outgoingMessage) (o outgoingOutcome, resultErr error) {
	if err := authorizeOutgoingBody(m, m.body); err != nil {
		return o, err
	}
	if len(m.pictures)+picture.ContextCount(m.context)+len(picture.References(m.body)) > 0 {
		err := m.sourceFS.WithPicturePublicationLock(func() error {
			o, resultErr = sendOutgoingLocked(m)
			return resultErr
		})
		return o, err
	}
	return sendOutgoingLocked(m)
}

func sendOutgoingLocked(m outgoingMessage) (o outgoingOutcome, resultErr error) {
	if err := authorizeOutgoingBody(m, m.body); err != nil {
		return o, err
	}
	if m.admission == nil {
		return o, errors.New("sendOutgoing: admission handle is required")
	}
	priority := m.priority
	if m.kind != "" && priority == "" {
		priority = format.DefaultPriority(m.kind)
	}
	routedProject := outgoingFromProject(m)

	now := time.Now()
	if !m.importCreated.IsZero() {
		now = m.importCreated
	}
	id := m.importID
	if id == "" {
		var err error
		id, err = format.NewMessageID(now)
		if err != nil {
			return o, err
		}
	} else if err := fsq.ValidateMessageFilename(id + ".md"); err != nil {
		return o, err
	}
	o.ID = id
	if m.outID != nil {
		*m.outID = id
	}
	body := m.body
	context := m.context
	var storedPictures []picture.Ref
	keepPictures := false
	defer func() {
		var committed *fsq.CommittedDurabilityError
		if len(storedPictures) > 0 && !keepPictures && !errors.As(resultErr, &committed) {
			if err := picture.Rollback(m.sourceFS, storedPictures); err != nil {
				resultErr = joinOutcomeErr(resultErr, err)
			}
		}
	}()
	if len(m.pictures) > 0 {
		if err := picture.ValidatePhoneBody(id, m.subject, m.context, m.body, m.pictures); err != nil {
			return o, UsageError("%v; released phone readers limit question text to 3500 bytes", err)
		}
		refs, err := picture.Store(m.sourceFS, m.me, id, m.pictures)
		if err != nil {
			return o, UsageError("%v", err)
		}
		storedPictures = refs
		context = maps.Clone(context)
		if context == nil {
			context = map[string]any{}
		}
		context[picture.ContextKey] = refs
		body = picture.AppendBody(body, refs)
		// A crash before publication leaves a dot-prefixed staging file for
		// tmp cleanup. A crash after inbox commit leaves the question naming
		// a missing picture.
	}
	msg := format.Message{
		Header: format.Header{
			Schema:       format.CurrentSchema,
			ID:           id,
			From:         m.me,
			To:           m.recipients,
			Thread:       m.thread,
			Subject:      m.subject,
			Created:      now.UTC().Format(time.RFC3339Nano),
			Refs:         m.refs,
			Notify:       m.notify,
			Priority:     priority,
			Kind:         m.kind,
			Labels:       m.labels,
			Context:      context,
			ReplyTo:      replyRouteFor(m.me, m.sourceSession, m.targetProject, m.targetSession),
			ReplyProject: routedProject,
			FromProject:  routedProject,
		},
		Body: body,
	}
	if m.followUp > 0 && !m.silent {
		msg.Header.ReplyBy = now.Add(m.followUp).UTC().Format(time.RFC3339)
	}
	if m.newsWithin > 0 && !m.silent {
		msg.Header.NewsBy = now.Add(m.newsWithin).UTC().Format(time.RFC3339)
	}
	data, err := msg.Marshal()
	if err != nil {
		return o, err
	}
	if len(data) > format.MaxMessageSize {
		return o, UsageError("message size %d bytes exceeds maximum %d; reduce the body: %w", len(data), format.MaxMessageSize, format.ErrMessageTooLarge)
	}
	if !m.silent {
		warnAboutSecretText(m.body, "message body")
	}

	if m.localAuthorization != nil {
		if err := prepareLocalSendMailboxes(m.deliveryFS, m.localAuthorization, m.deliveryRoot, m.recipients); err != nil {
			return o, err
		}
		if err := m.localAuthorization.Verify(); err != nil {
			return o, fmt.Errorf("destination mailbox authorization changed before delivery: %w", err)
		}
	}

	filename := id + ".md"
	if m.targetProject != "" {
		_, currentSourceAgentsErr := revalidateSourceAgentsForSend(
			m.sourceConfigFS,
			m.sourceConfigPresent,
			m.strict,
		)
		if currentSourceAgentsErr != nil {
			return o, currentSourceAgentsErr
		}
		if err := checkEndpointRegistration(endpointQueueFor(m.sourceFS, m.sourceConfigFS), endpointSender, m.strict, false, m.me); err != nil {
			return o, err
		}
		_, currentPeerAgentsErr := revalidatePeerAgentsForSend(m.peerConfigFS, m.peerConfigPresent, m.strict)
		if currentPeerAgentsErr != nil {
			return o, currentPeerAgentsErr
		}
		if err := checkEndpointRegistration(endpointQueueFor(m.deliveryFS, m.peerConfigFS), endpointRecipient, m.strict, false, m.recipients...); err != nil {
			return o, err
		}
		if err := m.sourceFS.VerifyBase(); err != nil {
			return o, err
		}
		for _, r := range m.recipients {
			if _, err := fsq.DeliverToExistingInbox(m.deliveryFS, r, filename, data); err != nil {
				var committed *fsq.CommittedDurabilityError
				if !errors.As(err, &committed) && m.explainPeerDeliveryError != nil {
					if explained := m.explainPeerDeliveryError(r); explained != nil {
						return o, explained
					}
				}
				return o, reportDeliveryError(id, err)
			}
			keepPictures = true
		}
	} else if m.targetHost != "" {
		if err := m.sourceFS.VerifyBase(); err != nil {
			return o, err
		}
		if err := queueBridgeMessage(m.sourceRoot, m.targetHost, m.me, data); err != nil {
			return o, err
		}
	} else {
		if m.targetSession != "" {
			if err := m.sourceFS.VerifyBase(); err != nil {
				return o, err
			}
		}
		if _, err := fsq.DeliverToInboxes(m.deliveryFS, m.recipients, filename, data); err != nil {
			var committed *fsq.CommittedDurabilityError
			if errors.As(err, &committed) && len(storedPictures) > 0 {
				keepPictures = true
				if publishErr := picture.Publish(m.sourceFS, storedPictures); publishErr != nil {
					err = joinOutcomeErr(err, fmt.Errorf("%v; message durability is indeterminate", publishErr))
				}
			}
			return o, reportDeliveryError(id, err)
		}
		keepPictures = true
	}
	if err := instruction.CheckDelivery(m.deliveryFS, id); err != nil {
		return o, err
	}
	if len(storedPictures) > 0 {
		keepPictures = true
		if err := picture.Publish(m.sourceFS, storedPictures); err != nil {
			resultErr = reportDeliveryError(id, &fsq.CommittedDurabilityError{
				FinalPath: filename, Recipient: m.recipients[0], Err: err,
			})
		}
	}

	// Best-effort presence touch.
	_ = presence.TouchDeliveryRoot(m.sourceFS, m.me)

	// The sender's outbox copy is written after delivery: the opposite order
	// would record a send that never happened.
	// It is an audit record in the source root.
	outboxDir := fsq.MailboxRootRelativePath(m.me, fsq.MailboxOutboxSent)
	if _, err := m.sourceFS.WriteFileAtomic(outboxDir, filename, data, 0o600); err != nil {
		o.OutboxErr = err
	} else {
		o.OutboxWritten = true
	}
	if m.silent {
		return o, resultErr
	}

	var followUpErr error
	if m.followUp > 0 {
		o.FollowUp, followUpErr = armFollowUp(m, id, now)
	}
	var newsErr error
	if m.newsWithin > 0 {
		o.News, newsErr = armNews(m, id, now)
	}
	o.ClockErr = joinOutcomeErr(followUpErr, newsErr)
	return o, resultErr
}

func printOwnerDecisionClosed(m outgoingMessage) error {
	out := outgoingJSONResult(m, "")
	out["source_root"] = m.sourceRoot
	out["refusal"] = map[string]any{
		"code":  boardcontract.OwnerDecisionClosedCode,
		"stage": boardcontract.OwnerDecisionPrewriteStage,
	}
	out["outbox"] = map[string]any{"written": false}
	out["delivery"] = map[string]any{"delivered": []string{}, "pending": []string{}}
	return writeJSON(os.Stdout, out)
}

// printIndeterminateDelivery reports inbox state after a delivery error.
// Early errors have no later steps; publish errors include the outbox result.
func printIndeterminateDelivery(m outgoingMessage, o outgoingOutcome, err error) error {
	var partial *fsq.PartialDeliveryError
	var committed *fsq.CommittedDurabilityError
	isPartial := errors.As(err, &partial)
	isCommitted := errors.As(err, &committed)
	if isPartial && !isCommitted && len(partial.Delivered) == 0 {
		// A failed first publish has no committed message to report.
		return nil
	}
	if !isPartial && !isCommitted {
		return nil
	}
	out := outgoingJSONResult(m, o.ID)
	outbox := map[string]any{"written": o.OutboxWritten}
	if o.OutboxErr != nil {
		outbox = outboxResult(o.OutboxErr)
	}
	out["outbox"] = outbox
	delivery := map[string]any{
		"delivered": []string{},
		"pending":   []string{},
	}
	if isPartial {
		delivery["delivered"] = slices.Sorted(maps.Keys(partial.Delivered))
		delivery["pending"] = append([]string{}, partial.Pending...)
		delivery["error"] = errString(partial.Err)
		if partial.Failed != "" {
			delivery["failed"] = partial.Failed
		}
	} else {
		delivery["delivered"] = []string{committed.Recipient}
		delivery["error"] = err.Error()
	}
	if isCommitted {
		delivery["indeterminate"] = committed.Recipient
	}
	out["delivery"] = delivery
	return writeJSON(os.Stdout, out)
}

// outgoingJSONResult holds identity shared by delivered and partial results.
func outgoingJSONResult(m outgoingMessage, id string) map[string]any {
	out := map[string]any{
		"id":      id,
		"thread":  m.thread,
		"to":      m.recipients,
		"subject": m.subject,
		"session": m.displaySession,
		"root":    m.deliveryRoot,
	}
	for key, value := range m.jsonExtra {
		out[key] = value
	}
	if m.targetProject != "" {
		out["cross_project"] = true
		out["source_project"] = m.sourceProject
		out["target_project"] = m.targetProject
	}
	if m.targetHost != "" {
		out["bridge"] = map[string]any{"destination": m.targetHost, "state": "queued_for_exchange"}
	}
	if m.targetSession != "" {
		out["cross_session"] = true
		out["source_session"] = m.sourceSessionDisplay
		out["target_session"] = m.targetSession
	}
	return out
}

const statusNotifyRefusal = "status needs --notify. Will the receiver do something now because of this? yes: --notify wake; no: --notify passive, or do not send."

// requireStatusNotify refuses to deliver a status whose sender has not chosen
// an explicit delivery intent. It runs before any delivery: a status without
// --notify is a usage error (exit 2), not a warning.
func requireStatusNotify(m outgoingMessage) error {
	if m.kind != format.KindStatus || m.notify != "" {
		return nil
	}
	return UsageError("%s", statusNotifyRefusal)
}

// printOutgoing reports a message sendOutgoing delivered, as JSON or text,
// and returns the --wait-for and clock errors of its outcome.
func printOutgoing(m outgoingMessage, o outgoingOutcome) error {
	warnOwnerQuestionWithoutOptions(m)
	id := o.ID
	var held []string
	if m.targetProject == "" && m.targetHost == "" && m.sourceFS.Base() == m.deliveryFS.Base() {
		now := time.Now()
		for _, handle := range m.recipients {
			if _, warning := inspectWakeHolds(m.deliveryFS.Base(), handle, now, senderHoldView).senderText(handle); warning != "" {
				held = append(held, warning)
			}
		}
	}
	if m.json {
		out := outgoingJSONResult(m, id)
		out["outbox"] = outboxResult(o.OutboxErr)
		if len(held) > 0 {
			out["held"] = held
		}
		if o.Wait != nil {
			out["wait"] = o.Wait
		}
		if o.FollowUp != nil {
			out["follow_up"] = o.FollowUp
		}
		if o.News != nil {
			out["news"] = o.News
		}
		if err := writeJSON(os.Stdout, out); err != nil {
			return err
		}
		return joinOutcomeErr(o.WaitErr, o.ClockErr)
	}

	if o.OutboxErr != nil {
		if err := reportOutboxError(o.OutboxErr); err != nil && m.propagateOutboxReportError {
			return err
		}
	}
	if waitResult := o.Wait; waitResult != nil {
		recipient := m.recipients[0]
		switch waitResult.Event {
		case "matched":
			if err := writeStdout("%s %s to %s; %s by %s at %s\n", m.verb, id, recipient, m.waitFor, recipient, waitResult.Receipt.EmittedAt); err != nil {
				return err
			}
		case "timeout":
			if err := writeStdout("%s %s to %s; timed out waiting %s for %s receipt\n", m.verb, id, recipient, m.waitTimeout, m.waitFor); err != nil {
				return err
			}
		default:
			if err := writeStdout("%s %s to %s; wait error: %s\n", m.verb, id, recipient, waitResult.Detail); err != nil {
				return err
			}
		}
	} else if m.targetHost != "" {
		if err := writeStdout("%s %s; queued for %s on next exchange\n", m.verb, id, m.targetHost); err != nil {
			return err
		}
	} else if err := writeStdout("%s %s to %s (session: %s, root: %s)\n", m.verb, id, strings.Join(m.recipients, ","), m.displaySession, m.deliveryRoot); err != nil {
		return err
	}
	for _, reason := range held {
		if err := writeStderr("held: %s\n", reason); err != nil {
			return err
		}
	}
	if err := printClockLines(m, o); err != nil {
		return err
	}
	return joinOutcomeErr(o.WaitErr, o.ClockErr)
}

// warnOwnerQuestionWithoutOptions advises the sender after a successful
// delivery. Its write error stays advisory so it cannot change the outcome.
func warnOwnerQuestionWithoutOptions(m outgoingMessage) {
	if m.me == thread.HumanHandle || m.kind != format.KindQuestion || !slices.Contains(m.recipients, thread.HumanHandle) {
		return
	}
	if _, hasOptions := m.context[format.DecisionKey]; hasOptions {
		return
	}
	if _, audit := m.context["owner_audit"]; audit && slices.Contains(m.labels, "owner-audit") {
		return
	}
	_ = writeStderr("warning: owner question has no options; add --context @decision.json: {\"decision\":{\"options\":[{\"label\":\"A\"},{\"label\":\"B\"}]}}; 2 to 6 options for board buttons\n")
}

// printClockLines prints the due time of each clock sendOutgoing armed.
func printClockLines(m outgoingMessage, o outgoingOutcome) error {
	if o.FollowUp != nil && o.FollowUp.Due != "" {
		line := "Follow-up due %s%s if %s has not replied.\n"
		if slices.Contains(thread.OpenerKinds, m.kind) {
			line = "Follow-up due %s%s unless %s closes it.\n"
		}
		if err := writeStdout(line, o.FollowUp.Due, passiveSuffix(o.FollowUp), m.recipients[0]); err != nil {
			return err
		}
	}
	if o.News != nil && o.News.Due != "" {
		if err := writeStdout("News notice due %s%s if %s has sent no reply.\n", o.News.Due, passiveSuffix(o.News), m.recipients[0]); err != nil {
			return err
		}
	}
	return nil
}

// passiveSuffix marks a clock whose notice does not wake the sender.
func passiveSuffix(r *followUpResult) string {
	if r.Notify == format.NotifyPassive {
		return " (passive)"
	}
	return ""
}

// followUpResult reports an armed follow-up, or why a delivered message has
// none.
type followUpResult struct {
	Due      string `json:"due,omitempty"`
	After    string `json:"after,omitempty"`
	NoticeID string `json:"notice_id,omitempty"`
	Notify   string `json:"notify,omitempty"`
	Error    string `json:"error,omitempty"`
}

// armFollowUp writes the follow-up timer of the delivered message id, sent
// at now, in the sender's mailbox: the reply it waits for lands there.
func armFollowUp(m outgoingMessage, id string, now time.Time) (*followUpResult, error) {
	timer, err := followup.New(id, m.recipients[0], m.thread, m.subject, m.kind, now, m.followUp)
	return armTimer(m, id, timer, err, m.followUp, "follow-up")
}

// armNews writes the news timer of the delivered message id, sent at now,
// in the sender's mailbox.
func armNews(m outgoingMessage, id string, now time.Time) (*followUpResult, error) {
	timer, err := followup.NewNews(id, m.recipients[0], m.thread, m.subject, m.kind, now, m.newsWithin)
	return armTimer(m, id, timer, err, m.newsWithin, "news clock")
}

// armTimer writes timer, which was built with err, and reports it; clock
// names the timer in errors.
func armTimer(m outgoingMessage, id string, timer followup.Timer, err error, after time.Duration, clock string) (*followUpResult, error) {
	if err == nil {
		timer.TargetSession, timer.TargetProject = m.targetSession, m.targetProject
		timer.Notify = m.reminderNotify
		err = followup.Write(m.sourceFS, m.me, timer)
	}
	var committed *fsq.CommittedDurabilityError
	if err != nil && !errors.As(err, &committed) {
		return &followUpResult{Error: err.Error()}, fmt.Errorf("%s %s was delivered, but its %s was not armed: %w", m.command, id, clock, err)
	}
	result := &followUpResult{
		Due:      timer.Due.Format(time.RFC3339),
		After:    after.String(),
		NoticeID: timer.NoticeID,
		Notify:   m.reminderNotify,
	}
	if err != nil {
		// The timer file is in place and fires; only its durability is
		// uncertain.
		result.Error = err.Error()
		return result, fmt.Errorf("%s %s %s is armed, but not yet durable: %w", m.command, id, clock, err)
	}
	return result, nil
}

// replyRouteFor stamps reply_to only on messages that cross a session or
// project boundary; a local message replies locally and needs no hint. A
// sender in a session is reachable as handle@session; a cross-project sender
// at a base root is reachable by the bare handle alongside reply_project.
func replyRouteFor(me, sourceSession, targetProject, targetSession string) string {
	if targetProject == "" && targetSession == "" {
		return ""
	}
	if sourceSession != "" {
		return me + "@" + sourceSession
	}
	if targetProject != "" {
		return me
	}
	return ""
}

func validateNotify(notify, priority string) error {
	if !format.IsValidNotify(notify) {
		return UsageError("--notify must be one of: wake, passive")
	}
	if priority == format.PriorityUrgent && notify == format.NotifyPassive {
		return UsageError("--priority urgent cannot be combined with --notify passive")
	}
	return nil
}

func validateReminderNotify(reminderNotify string, followUp, newsWithin time.Duration) error {
	if !format.IsValidNotify(reminderNotify) {
		return UsageError("--reminder-notify must be one of: wake, passive")
	}
	if reminderNotify != "" && followUp <= 0 && newsWithin <= 0 {
		return UsageError("--reminder-notify needs --follow-up or --news-within")
	}
	return nil
}

func validatePriorityKind(priority, kind string) error {
	if !format.IsValidPriority(priority) {
		return UsageError("--priority must be one of: urgent, normal, low")
	}
	if !format.IsValidKind(kind) {
		return UsageError("--kind must be one of: %s", format.ValidKindsList())
	}
	return nil
}

// openSourceConfigSelection selects the sender's roster authority for a
// cross-project delivery: the local config authority of the source root.
func openSourceConfigSelection(
	sourceFS *fsq.DeliveryRoot,
	sourceRoot string,
	pin sessionPin,
	ignoreSessionPin bool,
) (mailboxConfigSelection, error) {
	configBase, expectedBaseRootID := localMailboxConfigAuthority(sourceRoot, pin, ignoreSessionPin)
	return openMailboxConfigSelection(sourceFS, sourceRoot, configBase, expectedBaseRootID)
}
