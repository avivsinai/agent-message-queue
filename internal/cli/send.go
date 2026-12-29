package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/receipt"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func runSend(args []string) error {
	return runSendWithAfterBodyRead(args, nil)
}

func runSendWithAfterBodyRead(args []string, afterBodyRead func()) error {
	return runSendStep(args, afterBodyRead, nil)
}

// runSendStep runs amq send. With deliver nil it reads the body and
// delivers. With deliver set it is a step of another command: it runs every
// check a send runs, reads no body and no stdin, and ends in deliver with the
// authorized message, whose capabilities stay open while deliver runs.
func runSendStep(args []string, afterBodyRead func(), deliver func(outgoingMessage) error) error {
	return runAdmittedSendStep(args, afterBodyRead, nil, deliver)
}

func runAdmittedSendStep(args []string, afterBodyRead func(), outer *outgoingMessage, deliver func(outgoingMessage) error) error {
	return planSendStep(args, afterBodyRead, deliver == nil, true, "", func(m outgoingMessage) error {
		if outer != nil {
			if outer.admission == nil || !os.SameFile(outer.deliveryFS.FileInfo(), m.deliveryFS.FileInfo()) || !os.SameFile(outer.sourceFS.FileInfo(), m.sourceFS.FileInfo()) {
				return ContextMismatchError("dispatch queue changed")
			}
			m.admission = outer.admission
			return deliver(m)
		}
		return withOutgoingAdmission(m, deliver)
	})
}

// planSendStep keeps both capabilities open so a multi-leg operation can
// admit all its routes together before acquiring any domain locks.
func planSendStep(args []string, afterBodyRead func(), readMessageBody, showContextWarnings bool, sourceBaseRoot string, deliver func(outgoingMessage) error) error {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	common := addCommonFlags(fs)
	toFlag := fs.String("to", "", "Receiver handle (comma-separated)")
	subjectFlag := fs.String("subject", "", "Message subject")
	threadFlag := fs.String("thread", "", "Thread id (required for multiple recipients; default p2p/<a>__<b> for single-recipient sends)")
	bodyFlag := fs.String("body", "", "Body string, @file, or - / empty to read stdin")
	allowEmptyFlag := fs.Bool("allow-empty", false, "Allow sending a blank body (otherwise an empty body is rejected)")
	allowSelfFlag := fs.Bool("allow-self", false, "Allow an intentional same-root send to the sender's own handle")
	refsFlag := fs.String("refs", "", "Comma-separated related message ids")
	waitForFlag := fs.String("wait-for", "", "Wait for receipt stage after send (drained, dlq)")
	waitTimeoutFlag := fs.Duration("wait-timeout", 120*time.Second, "Timeout for --wait-for (0 = wait forever)")
	followUpFlag := fs.Duration("follow-up", 0, followUpHelp)
	newsWithinFlag := fs.Duration("news-within", 0, newsWithinHelp)
	reminderNotifyFlag := fs.String("reminder-notify", "", "Notification intent of the --follow-up and --news-within notices: wake or passive (default wake)")

	// Co-op mode flags
	notifyFlag := fs.String("notify", "", "Notification intent: wake or passive (a status requires an explicit choice; omitted is refused)")
	priorityFlag := fs.String("priority", "", "Message priority: urgent, normal, low (default when --kind is set: low for status, normal otherwise)")
	kindFlag := fs.String("kind", "", "Message kind: "+format.ValidKindsList())
	labelsFlag := fs.String("labels", "", "Comma-separated labels/tags")
	contextFlag := fs.String("context", "", "JSON context object or @file.json")
	var pictureFlags multiStringFlag
	fs.Var(&pictureFlags, "picture", "Attach a local PNG or JPEG to an owner question (repeatable)")

	// Cross-session flag
	sessionFlag := fs.String("session", "", "Target session (delivers to a different session's inbox)")
	fromSessionFlag := fs.String("from-session", "", "Source session for setup-terminal cross-session sends")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION source pin")

	// Cross-project flag
	projectFlag := fs.String("project", "", "Target peer project name (delivers to a peer project's inbox)")

	usage := usageWithFlags(fs, "amq send --me <agent> --to <recipients> [--project <name>] [--session <name>] [--from-session <name>] [options]", withAgentRule(agentRuleSend,
		"",
		"After local delivery, held in JSON or a warning names a dialog holding the typed doorbell for ten minutes.",
		"With --json, a delivery that reached only some recipients prints a result with a delivery object and exits nonzero; read it before sending again.",
		"Use host/agent for one pinned cross-host recipient; delivery is queued for the next exchange.",
		"Host recipients do not support --project, --session, --wait-for, --follow-up or --news-within.",
		"",
		"Cross-session example:",
		"  amq send --to codex --session auth --thread xsession/auth-review --body \"...\"",
		"  amq send --root .agent-mail --from-session cto --me alice --to bob --session qa --body \"...\"",
		"",
		"Receipt example:",
		"  amq send --to codex --body \"please review\" --wait-for drained --wait-timeout 60s",
		"",
		"Owner questions accept repeatable --picture paths below the current directory: PNG or JPEG, 4 MiB each, 6 pictures and 24 MiB total. Decoded size is capped at 32 MiB (about 8 MP for 8-bit color, 4 MP for 16-bit color; gray and palette pictures allow more). A 12 MP color photo or a 5K screenshot is refused. Windows refuses with code=platform.",
		"Owner writes require an unpinned owner terminal outside an agent session.",
		"context.owner_proof is reserved for the owner's own answers.",
		"The markers stop confusion, not a hostile process that uses env -i or otherwise scrubs its environment.",
		"",
		"When owner_questions.require_guidance is true in meta/config.json, send and reply",
		"require owner questions to carry options, pros and cons, a recommendation and why (default off).",
		"",
		"Cross-project examples:",
		"  amq send --to codex --project infra-lib --body \"hello from here\"",
		"  amq send --to codex@infra-lib:collab --body \"inline syntax\"",
	)...)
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
	if me == reservedHumanHandle {
		if err := guardOwnerProofWrite(resolveRoot(common.Root), me); err != nil {
			return err
		}
	}
	if showContextWarnings {
		common.warnRootOverride()
	}
	root := resolveRoot(common.Root)

	// Host-qualified bridge routing precedes inline project/session parsing:
	// a slash is not a local handle character.
	targetHost := ""
	if raw := strings.TrimSpace(*toFlag); strings.Contains(raw, ",") && strings.Contains(raw, "/") {
		return UsageError("a host recipient cannot be mixed with other recipients")
	} else if raw != "" {
		hostRecipient, isHost, hostErr := parseBridgeRecipient(raw)
		if hostErr != nil {
			return UsageError("--to: %v", hostErr)
		}
		if isHost {
			targetHost = hostRecipient
		}
	}

	// Parse inline agent@project:session syntax from --to BEFORE handle validation,
	// since normalizeHandle rejects '@' and ':'.
	targetProject := strings.TrimSpace(*projectFlag)
	inlineSession := ""
	rawTo := strings.TrimSpace(*toFlag)
	if targetHost != "" && strings.Contains(rawTo, ",") {
		return UsageError("a host recipient cannot be mixed with other recipients")
	}
	if targetHost != "" {
		rawTo = "bridge-recipient"
	}
	if targetProject == "" && rawTo != "" && strings.Contains(rawTo, "@") {
		if handle, proj, sess, ok := parseInlineRecipient(rawTo); ok {
			rawTo = handle
			targetProject = proj
			inlineSession = sess
		}
	}

	recipients, err := splitRecipients(rawTo)
	if err != nil {
		if _, ok := err.(*ExitCodeError); ok {
			return err
		}
		return UsageError("--to: %v", err)
	}
	recipients = dedupeStrings(recipients)
	if targetHost != "" {
		if err := validateBridgeSendOptions(targetHost, len(recipients), targetProject, strings.TrimSpace(*sessionFlag), strings.TrimSpace(*waitForFlag), *followUpFlag > 0, *newsWithinFlag > 0); err != nil {
			return err
		}
		recipients = []string{targetHost}
	}
	if targetProject != "" && len(recipients) > 1 {
		return UsageError("--project supports exactly one recipient; got %d. Send one message per recipient.", len(recipients))
	}

	// Validate --wait-for (basic checks; cross-root check deferred until routing is resolved)
	waitFor := strings.TrimSpace(*waitForFlag)
	if waitFor != "" {
		if err := validateStage(waitFor); err != nil {
			return UsageError("--wait-for: %v", err)
		}
		if len(recipients) != 1 {
			return UsageError("--wait-for requires exactly one recipient (got %d)", len(recipients))
		}
		if *waitTimeoutFlag < 0 {
			return UsageError("--wait-timeout must be >= 0")
		}
	}
	if *followUpFlag < 0 {
		return UsageError("--follow-up must be >= 0")
	}
	if *followUpFlag > 0 && len(recipients) != 1 {
		return UsageError("--follow-up requires exactly one recipient (got %d)", len(recipients))
	}
	if *newsWithinFlag < 0 {
		return UsageError("--news-within must be >= 0")
	}
	if *newsWithinFlag > 0 && len(recipients) != 1 {
		return UsageError("--news-within requires exactly one recipient (got %d)", len(recipients))
	}

	// Determine delivery root: local, cross-session, or cross-project.
	deliveryRoot := root
	peerBaseRoot := ""
	var routePlan route.DeliveryPlan
	targetSession := strings.TrimSpace(*sessionFlag)
	// Inline session from @project:session takes effect only when not overridden.
	if targetSession == "" && inlineSession != "" {
		targetSession = inlineSession
	}
	sourceRoot := root
	sourceSession := ""
	fromSession := strings.TrimSpace(*fromSessionFlag)
	if *ignoreSessionPinFlag && !common.rootExplicit() {
		return UsageError("--ignore-session-pin requires an explicit --root")
	}
	if *ignoreSessionPinFlag && fromSession != "" {
		return UsageError("--ignore-session-pin cannot be used with --from-session")
	}

	// Cross-tree guard: a direct, unqualified --root that crosses
	// into a different AMQ tree carries no sender-origin metadata, so the
	// recipient cannot reply — and a naive reply would loop back into the
	// replier's own tree. Refuse with guidance instead of minting an
	// unreplyable message. Replyable cross-tree messaging must declare a routing
	// dimension (--project / --session), which stamps the routing headers.
	// Fires only on positive evidence of a different home root (AM_ROOT /
	// AM_BASE_ROOT); bare-root sends with no session env set are unaffected.
	routed := targetProject != "" || targetSession != "" || fromSession != ""
	// Pin advice names the options of the command that the user ran.
	commandFlags := fs
	if !readMessageBody {
		commandFlags = nil
	}
	// Validate explicit session evidence before advisory cross-tree classification;
	// malformed pins must fail closed with the context-mismatch exit status.
	var pin sessionPin
	var pinErr error
	pin, pinErr = loadSessionPin()
	if pinErr != nil {
		return pinErr
	}
	if !*ignoreSessionPinFlag {
		if err := validateLegacySessionPinRoot(pin); err != nil {
			return ContextMismatchError(
				"refusing send: %s. %s",
				err, sourcePinRemedy(commandFlags),
			)
		}
	}
	if pin.Present && pin.IdentityPin {
		if verifyTreeIdentityToken(pin.BaseRoot, pin.BaseRootID) != TreeRelationSame {
			return ContextMismatchError("pinned base root identity is not current")
		}
		if fromSession != "" && verifyTreeIdentityToken(root, pin.RootID) != TreeRelationSame {
			return ContextMismatchError("pinned root identity is not current")
		}
		if fromSession == "" {
			if err := guardPinnedSourceContext(commandFlags, "send", sourceRoot, targetProject != "", *ignoreSessionPinFlag, common.rootExplicit()); err != nil {
				return err
			}
		}
	}
	if fromSession != "" {
		decision := sessionguard.Decide(sessionguard.Input{
			Kind: sessionguard.KindSource,
			Pin:  sessionGuardPinStateFor(pin), Relation: sessionguard.TargetMismatch,
			Flags: sessionguard.Flags{FromSession: true},
		})
		if decision.Verdict != sessionguard.Allow {
			return ContextMismatchError("refusing send: source session routing was not authorized")
		}
	}
	if common.rootExplicit() && !routed {
		if src, ok := conflictingSourceRoot(root); ok {
			return UsageError("refusing send: --root %s targets a different AMQ tree than your own (%s), "+
				"but no routing dimension was given, so the recipient could not reply.\n"+
				"Use --project <peer> or --session <name> for replyable cross-tree routing, "+
				"or set the target as AM_ROOT if this send is genuinely local.", root, src)
		}
	}
	// Preserve the original lexical source guard after the advisory check. An
	// identity pin was already validated above; lexical pins still need refusal.
	if fromSession == "" && (!pin.Present || !pin.IdentityPin) {
		if err := guardPinnedSourceContext(commandFlags, "send", sourceRoot, targetProject != "", *ignoreSessionPinFlag, common.rootExplicit()); err != nil {
			return err
		}
	}
	if !routed && !*allowSelfFlag {
		for _, recipient := range recipients {
			if recipient == me {
				return UsageError(
					"refusing send: recipient %q matches the sender and no routing dimension was given. "+
						"Use --project <peer> or --session <name> to reach another instance, "+
						"or pass --allow-self to confirm an intentional same-root self-send.",
					me,
				)
			}
		}
	}
	sourceProject := ""
	fromSessionBase := sourceBaseRoot
	if fromSession != "" {
		if targetProject != "" {
			return UsageError("--from-session is not supported with --project")
		}
		if targetSession == "" {
			return UsageError("--from-session requires --session")
		}
		if err := validateSessionName(fromSession); err != nil {
			return UsageError("--from-session: %v", err)
		}
		if classifyRoot(root) != "" {
			return UsageError("--from-session requires --root to be the base root, not a session root")
		}
		sourceRoot, err = resolveSessionRoot(root, fromSession)
		if err != nil {
			return WithExitCode(GetExitCode(err), fmt.Errorf("source session %q: %w", fromSession, err))
		}
		sourceSession = fromSession
		fromSessionBase = root
	}
	if me == reservedHumanHandle {
		if err := guardOwnerProofWrite(sourceRoot, me); err != nil {
			return err
		}
	}
	if showContextWarnings {
		noteActingHandle(sourceRoot, me)
	}
	if targetProject != "" || targetSession != "" {
		routePlan, err = routeWalker().PlanDelivery(sourceRoot, targetProject, targetSession, route.DeliveryOptions{
			MirrorPeerSession:   true,
			SourceBaseRoot:      fromSessionBase,
			AllowSourceBaseRoot: sourceBaseRoot != "",
		})
		if err != nil {
			return routeRefusal(err)
		}
		deliveryRoot = routePlan.DeliveryRoot
		peerBaseRoot = routePlan.PeerBaseRoot
		targetSession = routePlan.TargetSession
		sourceProject = routePlan.SourceProject
	}

	// Snapshot the physical roots at the authorization boundary. Opening the
	// capabilities below must prove it got these exact directories.
	deliveryIdentity, err := fsq.SnapshotDeliveryRoot(deliveryRoot)
	if err != nil {
		if targetProject != "" && !dirExists(peerBaseRoot) {
			return route.PeerDeliveryRootError(routePlan, deliveryRoot, err)
		}
		return err
	}
	sourceIdentity := deliveryIdentity
	if filepath.Clean(sourceRoot) != filepath.Clean(deliveryRoot) {
		sourceIdentity, err = fsq.SnapshotDeliveryRoot(sourceRoot)
		if err != nil {
			return err
		}
	}
	if !*allowSelfFlag && os.SameFile(sourceIdentity.FileInfo(), deliveryIdentity.FileInfo()) {
		for _, recipient := range recipients {
			if recipient == me {
				return UsageError(
					"refusing send: recipient %q resolves to the sender's physical AMQ tree. "+
						"Use --project <peer> or --session <name> to reach another instance, "+
						"or pass --allow-self to confirm an intentional same-root self-send.",
					me,
				)
			}
		}
	}
	if pin.IdentityPin && !*ignoreSessionPinFlag && fromSession == "" &&
		verifyTreeIdentityInfo(sourceIdentity.FileInfo(), pin.RootID) != TreeRelationSame {
		return ContextMismatchError("authorized source root identity changed before capability open")
	}

	deliveryFS, err := fsq.OpenDeliveryRoot(deliveryRoot, deliveryIdentity)
	if err != nil {
		return err
	}
	defer func() { _ = deliveryFS.Close() }()
	sourceFS := deliveryFS
	if filepath.Clean(sourceRoot) != filepath.Clean(deliveryRoot) {
		sourceFS, err = fsq.OpenDeliveryRoot(sourceRoot, sourceIdentity)
		if err != nil {
			return err
		}
		defer func() { _ = sourceFS.Close() }()
	}
	peerConfigBaseRoot := ""
	configBase := ""
	expectedBaseRootID := ""
	switch {
	case targetProject != "":
		configBase = peerBaseRoot
	case fromSession != "":
		configBase = root
		if pin.IdentityPin && !*ignoreSessionPinFlag {
			expectedBaseRootID = pin.BaseRootID
		}
	default:
		configBase, expectedBaseRootID = localMailboxConfigAuthority(
			deliveryRoot,
			pin,
			*ignoreSessionPinFlag,
		)
	}
	configSelection, err := openMailboxConfigSelection(
		deliveryFS,
		deliveryRoot,
		configBase,
		expectedBaseRootID,
	)
	if err != nil {
		return err
	}
	defer configSelection.Close()
	configFS := configSelection.ConfigFS
	sharedConfig := configSelection.Shared
	configAuthorityBaseRoot := configSelection.AuthorityRoot
	if targetProject != "" && sharedConfig {
		peerConfigBaseRoot = peerBaseRoot
	}
	var mailboxAuthorization *fsq.MailboxConfigAuthorization
	if targetProject == "" && targetHost == "" {
		var inventory fsq.MailboxInventory
		mailboxAuthorization, inventory, err = fsq.OpenMailboxConfigAuthorization(configFS)
		if err != nil {
			return sendMailboxAuthorizationError(deliveryRoot, inventory)
		}
		defer func() { _ = mailboxAuthorization.Close() }()
	}

	if fromSession != "" && !deliveryAgentExists(sourceFS, me) {
		return fmt.Errorf("agent %q not found in source session %q", me, fromSession)
	}
	peerRecipientConfigured := false
	peerConfigPresent := false
	var recipientQueue endpointQueue
	if targetProject != "" {
		recipientQueue = endpointQueueFor(deliveryFS, configFS)
		if err := checkEndpointRegistration(recipientQueue, endpointRecipient, common.Strict, true, recipients...); err != nil {
			return err
		}
		peerConfigPresent = recipientQueue.decls[0].Present
		peerRecipientConfigured = handleConfigured(withReservedHumanHandle(recipientQueue.decls[0].Agents), recipients[0])
		for _, recipient := range recipients {
			layoutErr := fsq.ValidateExistingMailboxLayout(deliveryFS, recipient)
			if layoutErr == nil {
				continue
			}
			return peerMailboxIncompleteError(
				targetProject,
				targetSession,
				recipient,
				layoutErr,
				deliveryRoot,
				peerConfigBaseRoot,
				peerRecipientConfigured,
			)
		}
	}

	// Classify the sender in its source queue and recipients in their
	// destination queue through the same capabilities that will perform
	// delivery.
	var sourceConfigFS *fsq.DeliveryRoot
	var sourceConfigPresent bool
	senderQueue := endpointQueueFor(sourceFS, configFS)
	switch {
	case targetProject != "":
		sourceConfigBase, expectedSourceBaseRootID := localMailboxConfigAuthority(
			sourceRoot,
			pin,
			*ignoreSessionPinFlag,
		)
		sourceConfigSelection, sourceConfigErr := openMailboxConfigSelection(
			sourceFS,
			sourceRoot,
			sourceConfigBase,
			expectedSourceBaseRootID,
		)
		if sourceConfigErr != nil {
			return sourceConfigErr
		}
		defer sourceConfigSelection.Close()
		sourceConfigFS = sourceConfigSelection.ConfigFS
		senderQueue = endpointQueueFor(sourceFS, sourceConfigFS)
		sourceConfigPresent = senderQueue.decls[0].Present
	case targetSession != "" && !sharedConfig:
		senderQueue = endpointQueueFor(sourceFS, sourceFS)
	}
	if err := checkEndpointRegistration(senderQueue, endpointSender, common.Strict, true, me); err != nil {
		return err
	}
	if targetProject == "" && targetHost == "" {
		recipientQueue = endpointQueueFor(deliveryFS, configFS)
		if err := checkEndpointRegistration(recipientQueue, endpointRecipient, common.Strict, true, recipients...); err != nil {
			return err
		}
	}
	if targetHost == "" {
		if err := checkEndpointSendPeers(senderQueue, me, defaultMe(), recipientQueue, targetProject != "", recipients...); err != nil {
			return err
		}
	}

	body := ""
	if readMessageBody {
		body, err = readBody(*bodyFlag, *allowEmptyFlag)
		if err != nil {
			return err
		}
		if afterBodyRead != nil {
			afterBodyRead()
		}
	}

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
	context, err := parseContext(*contextFlag)
	if err != nil {
		return err
	}
	labels := splitList(*labelsFlag)
	if err := validateTaskEvent(context, labels); err != nil {
		return UsageError("%v", err)
	}
	if err := validateOwnerReviewDisposition(context, kind, common.Me, sourceRoot); err != nil {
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
	notify := *notifyFlag
	if format.IsDecisionRecord(context) {
		notify = format.NotifyPassive
	}
	if err := validateDecisionEnvelope(context, kind, labels, priority, notify, *followUpFlag, *newsWithinFlag); err != nil {
		return err
	}
	if err := validateOwnerQuestionGuidance(configFS, kind, recipients, context); err != nil {
		return err
	}

	// The owner answers with send when the requester sits in the base root.
	if me == thread.HumanHandle && (kind == format.KindAnswer || kind == format.KindReviewResponse) {
		context = stampTerminalProof(context)
	}

	// Detect whether sender is inside a session (needed for reply_to and thread IDs).
	senderInSession := sourceSession != "" || classifyRoot(root) != ""

	// Thread ID: auto-generated for P2P, qualified for cross-session/cross-project.
	threadID := strings.TrimSpace(*threadFlag)
	if threadID == "" {
		if len(recipients) == 1 {
			if targetProject != "" {
				// Cross-project: include project names (and session names when applicable).
				if targetSession != "" && senderInSession {
					srcSession := sourceSessionName(root, sourceSession)
					threadID = "p2p/" + sourceProject + ":" + srcSession + ":" + common.Me + "__" + targetProject + ":" + targetSession + ":" + recipients[0]
				} else if targetSession != "" {
					// Sender at base root targeting a session.
					threadID = "p2p/" + sourceProject + ":" + common.Me + "__" + targetProject + ":" + targetSession + ":" + recipients[0]
				} else {
					threadID = "p2p/" + sourceProject + ":" + common.Me + "__" + targetProject + ":" + recipients[0]
				}
			} else if targetSession != "" {
				// Cross-session: include session names to avoid collisions.
				senderSession := sourceSessionName(root, sourceSession)
				threadID = "p2p/" + senderSession + ":" + common.Me + "__" + targetSession + ":" + recipients[0]
			} else if targetHost != "" {
				localHost, hostErr := bridge.LoadHostID(sourceRoot)
				if hostErr != nil {
					return fmt.Errorf("host recipient requires bridge host-id; run scripts/amq-host-bootstrap.sh: %w", hostErr)
				}
				threadID = canonicalP2P(localHost+"/"+common.Me, targetHost)
			} else {
				threadID = canonicalP2P(common.Me, recipients[0])
			}
		} else {
			return UsageError("--thread is required when sending to multiple recipients")
		}
	}

	session := ""
	if senderInSession {
		session = sourceSessionName(root, sourceSession)
	}
	targetDisplay := session
	if targetSession != "" {
		targetDisplay = targetSession
	}
	if targetDisplay == "" && common.rootExplicit() && targetProject == "" && targetSession == "" && fromSession == "" {
		targetDisplay = sessionName(deliveryRoot)
	}

	var explainPeerDeliveryError func(string) error
	if targetProject != "" {
		explainPeerDeliveryError = func(recipient string) error {
			layoutErr := fsq.ValidateExistingMailboxLayout(deliveryFS, recipient)
			if layoutErr == nil {
				return nil
			}
			currentPeerAgents, currentPeerAgentsErr := revalidatePeerAgentsForSend(configFS, peerConfigPresent, common.Strict)
			if currentPeerAgentsErr != nil {
				return currentPeerAgentsErr
			}
			if rosterErr := checkEndpointRegistration(endpointQueueFor(deliveryFS, configFS), endpointRecipient, common.Strict, false, recipient); rosterErr != nil {
				return rosterErr
			}
			return peerMailboxIncompleteError(
				targetProject,
				targetSession,
				recipient,
				layoutErr,
				deliveryRoot,
				peerConfigBaseRoot,
				handleConfigured(currentPeerAgents, recipient),
			)
		}
	}

	m := outgoingMessage{
		command:                  "send",
		verb:                     "Sent",
		me:                       me,
		recipients:               recipients,
		thread:                   threadID,
		subject:                  strings.TrimSpace(*subjectFlag),
		refs:                     splitList(*refsFlag),
		notify:                   *notifyFlag,
		priority:                 priority,
		kind:                     kind,
		labels:                   labels,
		context:                  context,
		body:                     body,
		sourceSession:            session,
		sourceProject:            sourceProject,
		targetProject:            targetProject,
		targetSession:            targetSession,
		targetHost:               targetHost,
		sourceFS:                 sourceFS,
		deliveryFS:               deliveryFS,
		deliveryRoot:             deliveryRoot,
		sourceRoot:               sourceRoot,
		strict:                   common.Strict,
		localAuthorization:       mailboxAuthorization,
		sourceConfigFS:           sourceConfigFS,
		sourceConfigPresent:      sourceConfigPresent,
		peerConfigFS:             configFS,
		peerConfigPresent:        peerConfigPresent,
		explainPeerDeliveryError: explainPeerDeliveryError,
		waitFor:                  waitFor,
		waitTimeout:              *waitTimeoutFlag,
		followUp:                 *followUpFlag,
		newsWithin:               *newsWithinFlag,
		reminderNotify:           *reminderNotifyFlag,
		waitTimeoutHint: fmt.Sprintf(" (delivery session %s, root %s); run %s to diagnose mailbox divergence",
			targetDisplay, deliveryRoot, doctorRootCommandForOS(deliveryRoot, configAuthorityBaseRoot, runtime.GOOS, "--ops")),
		json:                       common.JSON,
		displaySession:             targetDisplay,
		sourceSessionDisplay:       session,
		jsonExtra:                  map[string]any{"source_root": sourceRoot},
		propagateOutboxReportError: true,
	}
	pictures, err := preparePictures(m, "", body, pictureFlags)
	if err != nil {
		return err
	}
	m.pictures = pictures
	if targetProject != "" && thread.OpensObligation(kind, labels) {
		warnMissingReturnRoute(sourceRoot, peerBaseRoot)
	}
	return deliver(m)
}

// withOutgoingAdmission owns the complete delivery unit, including nested
// writes. Receipt waiting and output start only after releasing both roots.
func withOutgoingAdmission(m outgoingMessage, deliver func(outgoingMessage) error) error {
	handles, err := zapgate.AdmitAll(m.sourceFS.Base(), m.deliveryFS.Base())
	if err != nil {
		return err
	}
	release := func() {
		for _, h := range handles {
			h.Release()
		}
	}
	m.admission = handles[0]
	if deliver != nil {
		defer release()
		if m.me == thread.HumanHandle {
			return deliver(m)
		}
		return deliverWithOwnerReferenceLock(m, deliver)
	}
	// Create the owner cache before the new message can make its scan unsettled.
	if m.me == thread.HumanHandle && m.thread == boardcontract.OrdersThread && m.kind == format.KindDecision {
		_, _ = readStandingOrders(m.deliveryFS.Base(), m.me, "", time.Now(), true)
	}
	out, err := sendOutgoingAuthorized(m)
	release()
	return reportOutgoing(m, out, err)
}

func allocateOutgoingDisplayAlias(m outgoingMessage, id string) error {
	kind, ok := instruction.DisplayKind(thread.EntryFromHeader(format.Header{
		From: m.me, FromProject: outgoingFromProject(m), Kind: m.kind, Labels: m.labels,
	}))
	if !ok {
		return nil
	}
	_, err := displayid.AllocateRecord(m.sourceFS, kind, id)
	return err
}

func outgoingFromProject(m outgoingMessage) string {
	if m.targetProject != "" {
		return m.sourceProject
	}
	return ""
}

func warnMissingReturnRoute(sourceRoot, peerBaseRoot string) {
	status := routeWalker().ReturnRoute(sourceRoot, peerBaseRoot)
	if status.ReplyBack == route.ReplyBackYes {
		return
	}
	if status.ReplyBack == route.ReplyBackUnknown {
		_ = writeStderr("warning: return route not checked: %s\n", status.Detail)
		return
	}
	_ = writeStderr("warning: reply to %s not confirmed: %s; add %q: %q to peers in %s.\n", status.TargetProject, status.Detail, status.SourceProject, status.SourceBaseRoot, status.TargetConfigPath)
}

func loadPeerAgentsForSend(root *fsq.DeliveryRoot, strict bool) ([]string, bool, error) {
	configPresent := true
	agents, err := loadKnownAgentsWithRead(strict, func() ([]byte, error) {
		data, readErr := root.ReadRegularNoFollow(filepath.Join("meta", "config.json"))
		if os.IsNotExist(readErr) {
			configPresent = false
		}
		return data, readErr
	})
	return agents, configPresent, err
}

func revalidatePeerAgentsForSend(root *fsq.DeliveryRoot, configInitiallyPresent, strict bool) ([]string, error) {
	return revalidateSelectedAgentsForSend(root, configInitiallyPresent, strict, "peer")
}

func revalidateSourceAgentsForSend(root *fsq.DeliveryRoot, configInitiallyPresent, strict bool) ([]string, error) {
	return revalidateSelectedAgentsForSend(root, configInitiallyPresent, strict, "source")
}

func revalidateSelectedAgentsForSend(
	root *fsq.DeliveryRoot,
	configInitiallyPresent, strict bool,
	authority string,
) ([]string, error) {
	agents, configPresent, err := loadPeerAgentsForSend(root, strict)
	if err != nil {
		return nil, err
	}
	if !configInitiallyPresent || configPresent {
		return agents, nil
	}
	transition := fmt.Sprintf("selected %s config.json disappeared after initial validation", authority)
	if strict {
		return nil, errors.New(transition)
	}
	_ = writeStderr("warning: %s\n", transition)
	return agents, nil
}

func handleConfigured(agents []string, handle string) bool {
	for _, configured := range agents {
		if configured == handle {
			return true
		}
	}
	return false
}

func peerMailboxIncompleteError(project, session, recipient string, layoutErr error, root, baseRoot string, configured bool) error {
	peerContext := fmt.Sprintf("peer %q", project)
	if session != "" {
		peerContext += fmt.Sprintf(" session %q", session)
	}
	command := peerMailboxRepairCommandForOS(root, baseRoot, runtime.GOOS)
	runInstruction := "run"
	if runtime.GOOS == "windows" {
		runInstruction = "run in PowerShell"
	}
	if !configured {
		configRoot := baseRoot
		if configRoot == "" {
			configRoot = root
		}
		return fmt.Errorf(
			"%s mailbox for %q is incomplete: %w; add %q to agents in peer config %s, then %s: %s",
			peerContext,
			recipient,
			layoutErr,
			recipient,
			filepath.Join(configRoot, "meta", "config.json"),
			runInstruction,
			command,
		)
	}
	return fmt.Errorf(
		"%s mailbox for %q is incomplete: %w; ask the peer owner to %s: %s",
		peerContext,
		recipient,
		layoutErr,
		runInstruction,
		command,
	)
}

func peerMailboxRepairCommandForOS(root, baseRoot, goos string) string {
	return doctorMailboxRepairCommandForOS(root, baseRoot, goos)
}

func doctorMailboxRepairCommandForOS(root, baseRoot, goos string) string {
	return doctorRootCommandForOS(root, baseRoot, goos, "--fix-mailboxes")
}

func doctorRootCommandForOS(root, baseRoot, goos string, trailingArgs ...string) string {
	quote := shellQuoteArg
	if goos == "windows" {
		quote = quotePowerShellCommandArg
	}
	command := "amq doctor --root " + quote(root)
	if baseRoot != "" && filepath.Clean(baseRoot) != filepath.Clean(root) {
		command += " --base-root " + quote(baseRoot)
	}
	for _, arg := range trailingArgs {
		command += " " + arg
	}
	return command
}

func quotePowerShellCommandArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

type waitForResult struct {
	Event   string           `json:"event"`
	Stage   string           `json:"stage"`
	Timeout string           `json:"timeout,omitempty"`
	Detail  string           `json:"detail,omitempty"`
	Receipt *receipt.Receipt `json:"receipt,omitempty"`
}

// parseInlineRecipient parses "agent@project:session" or "agent@project" syntax.
// Returns the parsed components and true if the inline syntax was detected.
// Returns the original string unchanged and false if no @ is present.
func parseInlineRecipient(raw string) (handle, project, session string, ok bool) {
	atIdx := strings.Index(raw, "@")
	if atIdx < 0 {
		return raw, "", "", false
	}
	handle = raw[:atIdx]
	qualifier := raw[atIdx+1:]
	if qualifier == "" {
		return raw, "", "", false
	}
	if colonIdx := strings.Index(qualifier, ":"); colonIdx >= 0 {
		project = qualifier[:colonIdx]
		session = qualifier[colonIdx+1:]
	} else {
		project = qualifier
	}
	return handle, project, session, true
}

func canonicalP2P(a, b string) string {
	a = strings.ToLower(strings.TrimSpace(a))
	b = strings.ToLower(strings.TrimSpace(b))
	if a == b {
		return "p2p/" + a + "__" + b
	}
	if a < b {
		return "p2p/" + a + "__" + b
	}
	return "p2p/" + b + "__" + a
}

func sourceSessionName(root, explicitSourceSession string) string {
	if explicitSourceSession != "" {
		return explicitSourceSession
	}
	return sessionName(root)
}
