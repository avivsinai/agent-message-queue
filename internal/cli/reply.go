package cli

import (
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"

	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func runReply(args []string) error {
	return runReplyStep(args, nil)
}

// runReplyStep runs amq reply. With deliver nil it reads the body and
// delivers. With deliver set it is a step of another command: it runs every
// check a reply runs, reads no body and no stdin, and ends in deliver with
// the planned message. The multi-leg caller owns admission for all routes.
func runReplyStep(args []string, deliver func(outgoingMessage) error) error {
	fs := flag.NewFlagSet("reply", flag.ContinueOnError)
	common := addCommonFlags(fs)
	idFlag := fs.String("id", "", "Message ID to reply to (a bridged message may be addressed by its header ID even though it is stored under a transfer filename)")
	bodyFlag := fs.String("body", "", "Body string, @file, or - / empty to read stdin")
	allowEmptyFlag := fs.Bool("allow-empty", false, "Allow sending a blank body (otherwise an empty body is rejected)")
	subjectFlag := fs.String("subject", "", "Override subject (default: Re: <original>)")

	// Co-op mode flags
	notifyFlag := fs.String("notify", "", "Notification intent: wake or passive (a non-urgent done reply becomes passive; other status replies require an explicit choice and are refused when omitted)")
	priorityFlag := fs.String("priority", "", "Message priority: urgent, normal, low")
	kindFlag := fs.String("kind", "", fmt.Sprintf("Message kind: %s (default: same as original; review_response for review_request, answer for question, status for todo)", format.ValidKindsList()))
	verdictFlag := fs.String("verdict", "", "Reviewer verdict on an exact-commit review_request: go, changes_requested, hold, or transferred")
	transferToFlag := fs.String("transfer-to", "", "New reviewer handle; required with --verdict transferred")
	labelsFlag := fs.String("labels", "", "Comma-separated labels/tags")
	contextFlag := fs.String("context", "", "JSON context object or @file.json")
	var pictureFlags multiStringFlag
	fs.Var(&pictureFlags, "picture", "Attach a local PNG or JPEG to an owner question (repeatable)")
	waitForFlag := fs.String("wait-for", "", "Wait for receipt stage after reply (e.g., drained)")
	waitTimeoutFlag := fs.Duration("wait-timeout", 120*time.Second, "Timeout for --wait-for")
	followUpFlag := fs.Duration("follow-up", 0, followUpHelp)
	newsWithinFlag := fs.Duration("news-within", 0, newsWithinHelp)
	reminderNotifyFlag := fs.String("reminder-notify", "", "Notification intent of the --follow-up and --news-within notices: wake or passive (default wake)")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION source pin")

	usage := usageWithFlags(fs, "amq reply --me <agent> --id <msg_id> [options]", withAgentRule(agentRuleSend,
		"Reply to a message with automatic thread/refs handling.",
		"After local delivery, held in JSON or a warning names a dialog holding the typed doorbell for ten minutes.",
		"An effective status without --notify is refused before delivery (exit 2), including a status inferred from the original message.",
		"With --json, a delivery that reached only some recipients prints a result with a delivery object and exits nonzero; read it before sending again.",
		"Finds the original message, sets to/thread/refs automatically.",
		"Cross-session replies are routed via reply_to header.",
		"A host/agent sender routes through the pinned bridge for the next exchange; local-only routing and --wait-for are refused, while reminder clocks stay in the sender mailbox.",
		"To follow up on a sent cross-session message, use amq send --session instead.",
		"Direct replies to owner questions accept repeatable --picture paths below the current directory: PNG or JPEG, 4 MiB each, 6 pictures and 24 MiB total. Decoded size is capped at 32 MiB (about 8 MP for 8-bit color, 4 MP for 16-bit color; gray and palette pictures allow more). A 12 MP color photo or a 5K screenshot is refused. Windows refuses with code=platform.",
		"Owner replies require an unpinned owner terminal outside an agent session, including replies that use an exact option label.",
		"An owner answer records context.owner_proof: the surface and what it checked. An agent cannot set this field.",
		"",
		"--id also resolves bridged messages by their header ID (stored under a transfer filename). If the ID",
		"matches more than one stored message, the command fails with a general error (exit 1) naming both",
		"paths; a missing message exits 3 and names the searched root and handle.",
		"Use --wait-for drained to block until the recipient ingests the reply,",
		"mirroring amq send --wait-for.")...)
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
	common.Me = me
	common.warnRootOverride()
	root := resolveRoot(common.Root)
	if err := validatePinOverride(common, *ignoreSessionPinFlag, false); err != nil {
		return err
	}
	// Pin advice names the options of the command that the user ran.
	commandFlags := fs
	if deliver != nil {
		commandFlags = nil
	}
	if err := guardPinnedSourceContext(commandFlags, "reply", root, false, *ignoreSessionPinFlag, common.rootExplicit()); err != nil {
		return err
	}
	if me == reservedHumanHandle {
		if err := guardOwnerProofWrite(root, me); err != nil {
			return err
		}
	}
	noteActingHandle(root, me)

	if *idFlag == "" {
		return UsageError("--id is required")
	}

	// Validate co-op fields
	priority := strings.TrimSpace(*priorityFlag)
	kind := strings.TrimSpace(*kindFlag)
	if err := validatePriorityKind(priority, kind); err != nil {
		return err
	}
	if err := validateNotify(*notifyFlag, priority); err != nil {
		return err
	}
	if err := validateReminderNotify(*reminderNotifyFlag, *followUpFlag, *newsWithinFlag); err != nil {
		return err
	}

	waitFor := strings.TrimSpace(*waitForFlag)
	if waitFor != "" {
		if err := validateStage(waitFor); err != nil {
			return UsageError("--wait-for: %v", err)
		}
	}

	if *followUpFlag < 0 {
		return UsageError("--follow-up must be >= 0")
	}
	if *newsWithinFlag < 0 {
		return UsageError("--news-within must be >= 0")
	}

	labels := splitList(*labelsFlag)

	context, err := parseContext(*contextFlag)
	if err != nil {
		return err
	}
	if err := validateTaskEvent(context, labels); err != nil {
		return UsageError("%v", err)
	}
	if err := validateOwnerReviewDisposition(context, kind, common.Me, root); err != nil {
		return err
	}
	if err := validateDecisionContext(context); err != nil {
		return err
	}
	if format.HasContextKeyFold(context, boardcontract.ReviewVerdictKey) {
		return UsageError("context.review_verdict can only be set with amq reply --verdict")
	}
	if err := validateOrdinaryMessageContext(context); err != nil {
		return err
	}
	if err := validateOwnerProofContext(context, me); err != nil {
		return err
	}
	if err := applyDecisionRecord(context, &kind, &priority, notifyFlag, *followUpFlag, *newsWithinFlag); err != nil {
		return err
	}
	verdictVisited := flagWasVisited(fs, "verdict")
	verdict := strings.TrimSpace(*verdictFlag)
	transferToVisited := flagWasVisited(fs, "transfer-to")
	transferTo := strings.TrimSpace(*transferToFlag)
	if verdictVisited {
		if !boardcontract.IsValidReviewVerdict(verdict) {
			return UsageError("--verdict must be one of: go, changes_requested, hold, transferred")
		}
		if kind != "" && kind != format.KindReviewResponse {
			return UsageError("--verdict requires --kind review_response")
		}
	}
	if verdict == boardcontract.ReviewVerdictTransferred {
		normalized, normalizeErr := normalizeHandle(transferTo)
		if normalizeErr != nil || normalized != transferTo || transferTo == reservedHumanHandle {
			return UsageError("--transfer-to must be a valid agent handle with --verdict transferred")
		}
		if transferTo == me {
			return UsageError("--transfer-to must name a different reviewer")
		}
	} else if transferToVisited {
		return UsageError("--transfer-to requires --verdict transferred")
	}

	// Pin the source tree before reading the original. Its contents determine
	// the reply recipient and routing destination.
	sourceIdentity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return err
	}
	pin, err := loadSessionPin()
	if err != nil {
		return err
	}
	if pin.IdentityPin && !*ignoreSessionPinFlag &&
		verifyTreeIdentityInfo(sourceIdentity.FileInfo(), pin.RootID) != TreeRelationSame {
		return ContextMismatchError("authorized source root identity changed before capability open")
	}
	sourceFS, err := fsq.OpenDeliveryRoot(root, sourceIdentity)
	if err != nil {
		return err
	}
	defer func() { _ = sourceFS.Close() }()
	originalFilename, err := ensureFilename(*idFlag)
	if err != nil {
		return UsageError("--id: %v", err)
	}
	originalPath, originalBox, err := findMessageDeliveryRoot(sourceFS, me, originalFilename, true)
	if err != nil {
		if errors.Is(err, errMessageNotFound) {
			return NotFoundError("message not found: %s (searched root %s, handle %q); check AM_ROOT and AM_ME", *idFlag, sourceFS.DisplayPath("."), me)
		}
		return err
	}
	originalMsg, err := readMessageDeliveryRoot(sourceFS, originalPath)
	if err != nil {
		return fmt.Errorf("read message %s: %w", *idFlag, err)
	}

	// Disallow reply on sent cross-session/cross-project messages.
	// If the message was found in outbox/sent and has a reply_to, the user
	// is trying to follow up on their own send. This is under-specified
	// (no target metadata in outbox copy).
	if originalBox == "sent" && originalMsg.Header.ReplyTo != "" {
		return fmt.Errorf("cannot reply to a sent cross-session/cross-project message (reply_to points back to you); use amq send --session/--project for follow-ups")
	}

	// Determine recipient and delivery root.
	if originalMsg.Header.From == me && len(originalMsg.Header.To) == 1 {
		if _, isHost, hostErr := parseBridgeRecipient(originalMsg.Header.To[0]); hostErr != nil {
			return fmt.Errorf("invalid bridged recipient: %w", hostErr)
		} else if isHost {
			return UsageError("cannot reply to your own sent host message; use amq send --to %s for a follow-up", originalMsg.Header.To[0])
		}
	}
	var recipient string
	var deliveryRoot string
	var targetSession string
	var targetProject string
	var sourceProject string
	var targetHost string

	if hostRecipient, isHost, hostErr := parseBridgeRecipient(originalMsg.Header.From); hostErr != nil {
		return fmt.Errorf("invalid bridged sender: %w", hostErr)
	} else if isHost {
		targetHost = hostRecipient
		recipient = hostRecipient
		if err := validateBridgeSendOptions(targetHost, 1, "", "", waitFor); err != nil {
			return err
		}
	} else if originalMsg.Header.ReplyProject != "" {
		// Cross-project reply: route via peer lookup.
		targetProject = strings.TrimSpace(originalMsg.Header.ReplyProject)
		if targetProject == "" {
			return fmt.Errorf("invalid empty reply_project in original message")
		}
		recipientNorm, sessionNorm, err := route.ParseReplyTo(originalMsg.Header.ReplyTo, true)
		if err != nil {
			return fmt.Errorf("malformed cross-project reply metadata for project %q: %w", targetProject, err)
		}
		recipient = recipientNorm
		targetSession = sessionNorm

	} else if originalMsg.Header.ReplyTo != "" {
		// A same-project routing hint must include a session. Bare handles are
		// meaningful only alongside reply_project, where they identify a peer's
		// base root.
		recipientNorm, sessionNorm, err := route.ParseReplyTo(originalMsg.Header.ReplyTo, false)
		if err != nil {
			return err
		}
		recipient = recipientNorm
		targetSession = sessionNorm
	} else {
		// Local replies go to the requester, including the lead of a dispatch pull.
		rawRecipient := originalMsg.Header.RequesterHandle()
		if rawRecipient == me {
			if len(originalMsg.Header.To) > 0 {
				rawRecipient = originalMsg.Header.To[0]
			} else {
				return fmt.Errorf("cannot determine recipient for reply")
			}
		}
		recipientNorm, err := normalizeHandle(rawRecipient)
		if err != nil {
			return fmt.Errorf("invalid recipient handle in original message: %q", rawRecipient)
		}
		if recipientNorm != rawRecipient {
			return fmt.Errorf("invalid recipient handle in original message: %q (normalized to %q)", rawRecipient, recipientNorm)
		}
		recipient = recipientNorm

	}

	var routePlan route.DeliveryPlan
	if targetHost != "" {
		deliveryRoot = root
	} else {
		routePlan, err = routeWalker().PlanDelivery(root, targetProject, targetSession, route.DeliveryOptions{})
		if err != nil {
			return routeRefusal(err)
		}
		deliveryRoot = routePlan.DeliveryRoot
		targetSession = routePlan.TargetSession
		sourceProject = routePlan.SourceProject
	}

	if verdictVisited {
		if targetHost != "" {
			return UsageError("--verdict is not supported for a host recipient; remote review authority is not local review authority")
		}
		if originalMsg.Header.Kind != format.KindReviewRequest {
			return UsageError("--verdict requires replying to a review_request")
		}
		commit, hasCommit, commitErr := boardcontract.ParseHandoffCommit(originalMsg.Header.Context)
		if commitErr != nil || !hasCommit {
			return UsageError("--verdict requires a review_request with an exact handoff commit")
		}
		sameSender := (originalMsg.Header.ReplyProject == "" && originalMsg.Header.ReplyTo == "" && originalMsg.Header.From == me) ||
			(targetProject == "" && filepath.Clean(root) == filepath.Clean(deliveryRoot) && (originalMsg.Header.From == me || recipient == me))
		if originalBox == "sent" || !slices.Contains(originalMsg.Header.To, me) || sameSender {
			return UsageError("--verdict requires replying as an addressee of the review_request")
		}
		kind = format.KindReviewResponse
		if context == nil {
			context = map[string]any{}
		}
		reviewVerdict := map[string]any{
			"verdict": verdict,
			"commit":  commit,
		}
		if verdict == boardcontract.ReviewVerdictTransferred {
			reviewVerdict["transfer_to"] = transferTo
		}
		context[boardcontract.ReviewVerdictKey] = reviewVerdict
	}

	deliveryFS := sourceFS
	if filepath.Clean(root) != filepath.Clean(deliveryRoot) {
		deliveryIdentity, err := fsq.SnapshotDeliveryRoot(deliveryRoot)
		if err != nil {
			return err
		}
		deliveryFS, err = fsq.OpenDeliveryRoot(deliveryRoot, deliveryIdentity)
		if err != nil {
			return err
		}
		defer func() { _ = deliveryFS.Close() }()
	}

	var localMailboxAuthorization *fsq.MailboxConfigAuthorization
	var peerConfigFS *fsq.DeliveryRoot
	var peerConfigPresent bool
	var sourceConfigFS *fsq.DeliveryRoot
	var sourceConfigPresent bool
	var senderQueue, recipientQueue endpointQueue
	if targetProject != "" {
		sourceConfigSelection, err := openSourceConfigSelection(sourceFS, root, pin, *ignoreSessionPinFlag)
		if err != nil {
			return err
		}
		defer sourceConfigSelection.Close()
		sourceConfigFS = sourceConfigSelection.ConfigFS
		senderQueue = endpointQueueFor(sourceFS, sourceConfigFS)
		if err := checkEndpointRegistration(senderQueue, endpointSender, common.Strict, true, me); err != nil {
			return err
		}
		sourceConfigPresent = senderQueue.decls[0].Present

		peerConfigSelection, err := openMailboxConfigSelection(
			deliveryFS,
			deliveryRoot,
			routePlan.PeerBaseRoot,
			"",
		)
		if err != nil {
			return err
		}
		defer peerConfigSelection.Close()
		if !deliveryAgentExists(deliveryFS, recipient) {
			if targetSession != "" {
				return fmt.Errorf("agent %q not found in peer %q session %q", recipient, targetProject, targetSession)
			}
			return fmt.Errorf("agent %q not found in peer %q", recipient, targetProject)
		}
		if layoutErr := fsq.ValidateExistingMailboxLayout(deliveryFS, recipient); layoutErr != nil {
			return layoutErr
		}
		peerConfigFS = peerConfigSelection.ConfigFS
		recipientQueue = endpointQueueFor(deliveryFS, peerConfigFS)
		if err := checkEndpointRegistration(recipientQueue, endpointRecipient, common.Strict, true, recipient); err != nil {
			return err
		}
		peerConfigPresent = recipientQueue.decls[0].Present
	} else if targetHost == "" {
		layoutErr := fsq.ValidateExistingMailboxLayout(deliveryFS, recipient)
		authorization, cleanup, err := openLocalMailboxAuthorization(
			deliveryFS,
			deliveryRoot,
			pin,
			*ignoreSessionPinFlag,
			true,
		)
		if err != nil {
			return err
		}
		defer cleanup()
		if authorization == nil {
			if layoutErr != nil {
				return layoutErr
			}
		} else {
			if err := validateAuthorizedLocalMailbox(deliveryFS, authorization, recipient); err != nil {
				return err
			}
			localMailboxAuthorization = authorization
		}
		var closeRecipientQueue func()
		recipientQueue, closeRecipientQueue, err = openLocalEndpointQueue(deliveryFS, deliveryRoot, pin, *ignoreSessionPinFlag)
		if err != nil {
			return err
		}
		defer closeRecipientQueue()
		if err := checkEndpointRegistration(recipientQueue, endpointRecipient, common.Strict, true, recipient); err != nil {
			return err
		}
	}
	if targetProject == "" {
		var closeSenderQueue func()
		senderQueue, closeSenderQueue, err = openLocalEndpointQueue(sourceFS, root, pin, *ignoreSessionPinFlag)
		if err != nil {
			return err
		}
		defer closeSenderQueue()
		if err := checkEndpointRegistration(senderQueue, endpointSender, common.Strict, true, me); err != nil {
			return err
		}
	}

	if targetHost == "" {
		if err := checkEndpointSendPeers(senderQueue, me, defaultMe(), recipientQueue, targetProject != "", recipient); err != nil {
			return err
		}
	}

	body := ""
	if deliver == nil {
		body, err = readBody(*bodyFlag, *allowEmptyFlag)
		if err != nil {
			return err
		}
	}

	// Determine subject
	subject := strings.TrimSpace(*subjectFlag)
	if subject == "" {
		origSubject := originalMsg.Header.Subject
		if origSubject == "" {
			subject = "Re: (no subject)"
		} else if !strings.HasPrefix(strings.ToLower(origSubject), "re:") {
			subject = "Re: " + origSubject
		} else {
			subject = origSubject
		}
	}

	// Determine kind for reply
	if kind == "" {
		switch originalMsg.Header.Kind {
		case format.KindReviewRequest:
			kind = format.KindReviewResponse
		case format.KindQuestion:
			kind = format.KindAnswer
		case format.KindTodo:
			kind = format.KindStatus
		default:
			kind = originalMsg.Header.Kind
		}
	}
	notify := *notifyFlag
	if format.IsDecisionRecord(context) {
		notify = format.NotifyPassive
	} else if notify == "" && priority != format.PriorityUrgent && slices.Contains(labels, "done") {
		notify = format.NotifyPassive
	}
	if err := validateDecisionEnvelope(context, kind, labels, priority, notify, *followUpFlag, *newsWithinFlag); err != nil {
		return err
	}
	policyFS := recipientQueue.config
	if policyFS == nil {
		policyFS = deliveryFS
	}
	if err := validateOwnerQuestionGuidance(policyFS, kind, []string{recipient}, context); err != nil {
		return err
	}

	if me == thread.HumanHandle && thread.OwnerCloses(originalMsg.Header.Kind, kind, labels) {
		context = stampTerminalProof(context)
	}

	sourceSession := ""
	if targetProject != "" || targetSession != "" {
		sourceSession = resolveSessionName(root)
	}
	session := sessionName(root)
	targetDisplay := session
	if targetSession != "" {
		targetDisplay = targetSession
	}
	m := outgoingMessage{
		command:              "reply",
		verb:                 "Replied",
		me:                   me,
		recipients:           []string{recipient},
		thread:               originalMsg.Header.Thread,
		subject:              subject,
		refs:                 append(originalMsg.Header.Refs, originalMsg.Header.ID),
		notify:               notify,
		priority:             priority,
		kind:                 kind,
		labels:               labels,
		context:              context,
		body:                 body,
		sourceSession:        sourceSession,
		sourceProject:        sourceProject,
		targetProject:        targetProject,
		targetSession:        targetSession,
		targetHost:           targetHost,
		sourceFS:             sourceFS,
		deliveryFS:           deliveryFS,
		deliveryRoot:         deliveryRoot,
		sourceRoot:           root,
		strict:               common.Strict,
		localAuthorization:   localMailboxAuthorization,
		sourceConfigFS:       sourceConfigFS,
		sourceConfigPresent:  sourceConfigPresent,
		peerConfigFS:         peerConfigFS,
		peerConfigPresent:    peerConfigPresent,
		waitFor:              waitFor,
		waitTimeout:          *waitTimeoutFlag,
		followUp:             *followUpFlag,
		newsWithin:           *newsWithinFlag,
		reminderNotify:       *reminderNotifyFlag,
		json:                 common.JSON,
		displaySession:       targetDisplay,
		sourceSessionDisplay: session,
		jsonExtra: map[string]any{
			"in_reply_to":  originalMsg.Header.ID,
			"original_box": originalBox,
		},
	}
	pictures, err := preparePictures(m, originalMsg.Header.Kind, body, pictureFlags)
	if err != nil {
		return err
	}
	m.pictures = pictures
	if deliver != nil {
		return deliver(m)
	}
	_, isDecision, decisionErr := format.ParseDecision(originalMsg.Header.Context)
	if me == thread.HumanHandle && targetHost == "" && isDecision && decisionErr == nil &&
		originalMsg.Header.Kind == format.KindQuestion && slices.Contains(originalMsg.Header.To, me) &&
		thread.OwnerCloses(originalMsg.Header.Kind, kind, labels) {
		m.answers = &originalMsg.Header
	}
	if err := withOutgoingAdmission(m, nil); err != nil {
		return err
	}
	warnProgressReplyDoesNotClose(&originalMsg, me, kind, labels)
	return nil
}

// warnProgressReplyDoesNotClose tells the sender when its reply leaves an
// addressed opener open. It follows successful delivery only, derives closure
// from the actual kind/label combination, and ignores diagnostic write errors.
func warnProgressReplyDoesNotClose(originalMsg *format.Message, me, kind string, labels []string) {
	if !thread.OpensObligation(originalMsg.Header.Kind, originalMsg.Header.Labels) || !slices.Contains(originalMsg.Header.To, me) || thread.OwnerCloses(originalMsg.Header.Kind, kind, labels) {
		return
	}
	if originalMsg.Header.Kind == format.KindTodo && kind == format.KindStatus && len(labels) == 0 {
		_, closeLabels := thread.ClosingReply(format.KindTodo)
		notify := thread.CompletionNotify(closeLabels)
		if notify != "" {
			notify = " --notify " + notify
		}
		_ = writeStderr("Progress reply sent. When the requested work is complete, reply to %s with --kind status --labels %s%s.\n", originalMsg.Header.ID, strings.Join(closeLabels, ","), notify)
		return
	}
	_ = writeStderr("this reply does not close %s; closing labels: %s\n", originalMsg.Header.ID, strings.Join(thread.OwnerClosingLabels(originalMsg.Header.Kind), ", "))
}
