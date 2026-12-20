package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

const amqChanged = "installed amq changed or is unavailable; restart the board"
const answerTimeout = 90 * time.Second
const boardOwnerIdentityRefusal = "owner terminal identity check refused the write"

func ownerAnswerNotice(env board.Env) string {
	actor := env.Run.(execRunner).initialActor
	if actor == "" || actor == thread.HumanHandle {
		return ""
	}
	return "board pinned to seat " + actor + "; browser answers are disabled; restart in an unpinned owner terminal"
}

func ownerAnswer(ctx context.Context, store board.Store, env board.Env) board.SubmitAnswer {
	return ownerAnswerWithTeamAuthority(ctx, store, env, &teamNewBrowserAuthority{})
}

func ownerAnswerWithTeamAuthority(ctx context.Context, store board.Store, env board.Env, browserTeams *teamNewBrowserAuthority) board.SubmitAnswer {
	installedVersion := func(ctx context.Context) string {
		out, err := env.Run.Run(ctx, env.Dir, []string{"amq", "--version"})
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	startVersion := installedVersion(ctx)
	versionMatches := func(ctx context.Context) bool { return startVersion != "" && installedVersion(ctx) == startVersion }
	return func(ctx context.Context, q board.AnswerRequest) board.AnswerResult {
		if q.Action == board.ActionTeamCreatePreview || (q.Action == board.ActionTeamCreate && board.IsTeamCreateBrowserStartPayload(q.Payload)) {
			ctx, cancel := context.WithTimeout(ctx, answerTimeout)
			defer cancel()
			if q.Action == board.ActionTeamCreatePreview {
				return browserTeams.previewWithSnapshot(ctx, store, env, q)
			}
			return browserTeams.startWithProof(ctx, store, env, q)
		}
		if result, done := ownerAnswerPreflight(store, env, q); done {
			return result
		}
		ctx, cancel := context.WithTimeout(ctx, answerTimeout)
		defer cancel()
		var result board.AnswerResult
		err := store.WithAnswerSnapshot(ctx, func(state board.Snapshot) {
			if err := q.CheckSignoffGuard(ctx); err != nil {
				result = board.AnswerResult{Reason: err.Error()}
				result.MarkOwnerIdentityRefusal()
				return
			}
			result = submitAnswer(ctx, store, env, state, q, versionMatches)
		})
		if err != nil {
			return board.AnswerResult{Reason: "the published board or action lock is unavailable"}
		}
		return result
	}
}

func guardBoardOwnerWrite(store board.Store) error {
	return guardBoardOwnerRoot(store.BaseRoot)
}

func guardBoardOwnerRoot(root string) error {
	// SHORTCUT: any local process that can read the page can post as the
	// owner; upgrade: keep the write token out of the page the read token serves.
	// The base root is the pre-routing identity for named sessions. The session
	// router owns the child root selected for delivery.
	return ownerproof.GuardWrite(root, thread.HumanHandle)
}

func boardOwnerWriteRefusal(store board.Store) (string, bool) {
	if guardBoardOwnerWrite(store) != nil {
		// The detailed CLI error can contain physical roots. Keep it out of the page.
		return boardOwnerIdentityRefusal, true
	}
	return "", false
}

func boardOwnerWriteRefusalWithEnv(store board.Store, env board.Env) (string, bool) {
	if reason, refused := boardOwnerWriteRefusal(store); refused {
		return reason, true
	}
	// The browser runner can carry markers from an explicit child environment.
	// SHORTCUT: env -i removes these markers. Use an owner-only credential if
	// owner proof must resist a hostile same-user process, not just confusion.
	if sessionguard.InAgentEnvironment(env.Run.(execRunner).amqEnv) {
		return boardOwnerIdentityRefusal, true
	}
	return "", false
}

func ownerActionReplaySpec(action string) (ownerActionSpec, bool) {
	switch action {
	case board.ActionSendHandle:
		return ownerSendSpec(), true
	case board.ActionInstructionDone, board.ActionInstructionDrop, board.ActionInstructionAgain:
		return ownerInstructionActionSpec(action), true
	case board.ActionChangeModel:
		return ownerModelChangeSpec(), true
	case board.ActionRemoveCoder:
		return ownerCoderRemovalSpec(), true
	case board.ActionInstructionAccept:
		return ownerInstructionAcceptSpec(), true
	}
	if board.IsDispatchAction(action) {
		return ownerDispatchSpec(), true
	}
	return ownerActionSpec{}, false
}

func savedResultPrecedesOwnerProof(action string) bool {
	if action == board.ActionTeamCreate || action == board.ActionTeamCreatePreview {
		return true
	}
	if action == board.ActionCloseSession || action == board.ActionResumeSession {
		return true
	}
	_, ok := ownerActionReplaySpec(action)
	return ok
}

func savedOwnerResultBeforeProof(store board.Store, q board.AnswerRequest) (board.AnswerResult, bool) {
	saved, found, lookupErr := store.LookupOwnerAction(q)
	if errors.Is(lookupErr, board.ErrOwnerActionConflict) {
		result := board.AnswerResult{ActionID: q.ActionID, Reason: "action id already names another request"}
		if q.Action == board.ActionCloseSession || q.Action == board.ActionResumeSession {
			result.Recipient = q.Session
		}
		return result, true
	}
	if lookupErr != nil || !found {
		return board.AnswerResult{}, false
	}
	if (q.Action == board.ActionTeamCreate || q.Action == board.ActionTeamCreatePreview) && board.IsTeamCreateBrowserStartPayload(q.Payload) {
		// An indeterminate saved Start is a result, not a new preview. Its
		// request fingerprint already matched above; never re-Prepare or
		// re-Apply it after the confirmation expires or the board restarts.
		if saved.Result.Indeterminate {
			result := saved.Result
			result.ActionID, result.Replayed = saved.ActionID, true
			return result, true
		}
		return board.AnswerResult{}, false
	}
	if q.Action == board.ActionCloseSession || q.Action == board.ActionResumeSession {
		return board.OwnerLaunchReplay(q, saved)
	}
	spec, ok := ownerActionReplaySpec(q.Action)
	if !ok {
		return board.AnswerResult{}, false
	}
	return spec.replay(q, saved)
}

func ownerAnswerPreflight(store board.Store, env board.Env, q board.AnswerRequest) (board.AnswerResult, bool) {
	// Terminal replays and ID conflicts are read-only. Pending recovery and
	// every new mutation still require owner proof before their action journal.
	if savedResultPrecedesOwnerProof(q.Action) {
		if notice := ownerAnswerNotice(env); notice != "" {
			return board.AnswerResult{Reason: notice}, true
		}
		if result, resolved := savedOwnerResultBeforeProof(store, q); resolved {
			return result, true
		}
	}
	if reason, refused := boardOwnerWriteRefusalWithEnv(store, env); refused {
		result := board.AnswerResult{Reason: reason}
		result.MarkOwnerIdentityRefusal()
		return result, true
	}
	return board.AnswerResult{}, false
}

func submitAnswer(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, versionMatches func(context.Context) bool) board.AnswerResult {
	if result, done := ownerAnswerPreflight(store, env, q); done {
		return result
	}
	if q.Action == board.ActionStartAway || q.Action == board.ActionReturnAway {
		return submitAway(ctx, store, q)
	}
	if board.IsInstructionAction(q.Action) {
		return submitOwnerInstructionAction(ctx, store, env, state, q, versionMatches)
	}
	if q.Action == board.ActionSendHandle {
		return submitOwnerSend(ctx, store, env, state, q, versionMatches)
	}
	if q.Action == board.ActionTeamCreate {
		return submitTeamCreate(ctx, store, env, state, q, teamCreateOperations{prepare: launchapi.Prepare, apply: launchapi.Apply}, versionMatches)
	}
	if q.Action == board.ActionChangeModel {
		return submitOwnerModelChange(ctx, store, env, state, q, versionMatches)
	}
	if q.Action == board.ActionRemoveCoder {
		return submitOwnerCoderRemoval(ctx, store, env, state, q, versionMatches)
	}
	if q.Action == board.ActionCloseSession || q.Action == board.ActionResumeSession {
		return submitOwnerLaunch(ctx, store, env, state, q, versionMatches)
	}
	if board.IsDispatchAction(q.Action) {
		return submitOwnerDispatch(ctx, store, env, state, q, versionMatches)
	}
	if q.Action == board.ActionInstructionAccept {
		return submitOwnerInstructionAccept(ctx, store, env, state, q, versionMatches)
	}
	refuse := func(reason string) board.AnswerResult { return board.AnswerResult{Reason: reason} }
	if notice := ownerAnswerNotice(env); notice != "" {
		return refuse(notice)
	}
	if err := env.Run.(execRunner).amqValidate(ctx); err != nil {
		if !versionMatches(ctx) {
			return refuse(amqChanged)
		}
		return refuse("serve-start AMQ route changed")
	}
	healthy := map[string]bool{}
	for _, r := range state.Input.Results {
		healthy[r.Name] = r.Result.Status == board.StatusOK && !r.Result.ReadFailed
	}
	if !healthy["amq"] || !healthy["amq-history"] {
		return refuse("published AMQ sources are unavailable or degraded")
	}
	cfg, warnings := loadConfig(env.Dir)
	if len(warnings) > 0 {
		return refuse("board configuration could not be read")
	}
	now := env.Now()
	fresh := store.Freshness()
	if err := board.CheckFreshnessAt(state, cfg.Board, now, fresh); err != nil {
		return refuse("update first: the published view is stale")
	}
	switch q.Action {
	case "answer", "overrule", "withdraw-order", "change-order":
		if raw, ok := state.ResolvePublicMessageKey(q.Item); ok {
			q.Item = raw
		}
	}
	model := state.ProjectFresh(cfg.Board, now, version, fresh)
	if q.Action == "answer" {
		signedDigest, signedCredential := q.SignoffProof()
		digest, oneWay, err := board.OneWayAnswerDigest(q, model.Inbox, signedCredential)
		if err != nil {
			return refuse(err.Error())
		}
		if oneWay {
			if signedDigest == "" {
				return refuse("one-way answers require a passkey; use the terminal or phone answer path")
			}
			if subtle.ConstantTimeCompare([]byte(digest), []byte(signedDigest)) != 1 {
				return refuse("the question or its options changed after the passkey challenge")
			}
		} else if signedDigest != "" || signedCredential != "" {
			return refuse("passkey proof does not match an ordinary answer")
		}
	}
	if q.Action == board.ActionPermlearnBlock || q.Action == board.ActionPermlearnWrite {
		return submitPermlearnDecision(ctx, store, env, state, q, claude.ApplyLearningAutoAllow, versionMatches)
	}
	delivery, err := planOwnerMessage(store.BaseRoot, state, model, q)
	if err != nil {
		return refuse(err.Error())
	}
	deliveries := append([]ownerMessage{delivery}, delivery.additional...)
	runners := make([]ownerMessageRunner, len(deliveries))
	for i, current := range deliveries {
		// An empty session names the authenticated base, even in a serving shell
		// pinned to a child. Select only the root derived from that base.
		if current.root != filepath.Join(store.BaseRoot, current.session) {
			return refuse("owner mailbox route changed")
		}
		selection := boardSelection{session: current.session, me: thread.HumanHandle}
		if selection.session == "" {
			selection.root = store.BaseRoot
		}
		target, pinned, err := resolveBoardSelection(ctx, env, selection)
		if err != nil || target.BaseRootID != store.BaseRootID || target.BaseRoot != store.BaseRoot {
			return refuse("owner mailbox identity changed")
		}
		route, err := readBoardContext(ctx, pinned)
		if err != nil || route.Root != current.root || route.Session != current.session || route.Me != thread.HumanHandle {
			return refuse("owner mailbox route changed")
		}
		if err := ownerproof.GuardWrite(current.root, thread.HumanHandle); err != nil {
			return refuse("Restart the board from the service or an owner terminal")
		}
		if i == 0 {
			switch q.Action {
			case "answer":
				if err := source.CheckQuestionOpen(ctx, pinned, store.BaseRoot, current.question); err != nil {
					return refuse(err.Error())
				}
			case "overrule":
				message, ok := state.MessageForPublicKey(q.Item)
				if !ok {
					return refuse("message not found: " + q.Item)
				}
				if err := source.CheckDecisionNotAnswered(ctx, env, current.question, message); err != nil {
					return refuse(err.Error())
				}
			case "withdraw-order", "change-order":
				if err := source.CheckStandingOrderActive(ctx, pinned, store.BaseRoot, current.orderID); err != nil {
					return refuse(err.Error())
				}
			}
		}
		runner := pinned.Run.(execRunner)
		if err := runner.amqValidate(ctx); err != nil {
			return refuse(ownerValidationRefusal(ctx, err))
		}
		runners[i] = runner
	}
	if !versionMatches(ctx) {
		return refuse(amqChanged)
	}
	if ctx.Err() != nil {
		return refuse("request ended before dispatch")
	}
	if err := q.CheckSignoffGuard(ctx); err != nil {
		result := refuse(err.Error())
		result.MarkOwnerIdentityRefusal()
		return result
	}
	if err := q.CheckSignoffDeadline(env.Now()); err != nil {
		result := refuse(err.Error())
		result.MarkOwnerIdentityRefusal()
		return result
	}
	if ctx.Err() != nil {
		return refuse("request ended before dispatch")
	}
	return deliverOwnerMessages(ctx, env.Dir, deliveries, runners)
}

type ownerMessageRunner interface {
	board.Runner
	WithInput(io.Reader) board.Runner
}

func deliverOwnerMessages(ctx context.Context, dir string, deliveries []ownerMessage, runners []ownerMessageRunner) board.AnswerResult {
	delivery := deliveries[0]
	// Once dispatched, every message must finish its delivery and outbox write
	// under the same lock even if the browser disconnects.
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerTimeout)
	defer cancel()
	raw, err := runners[0].WithInput(strings.NewReader(delivery.body)).Run(sendCtx, dir, delivery.argv)
	var report struct {
		ID, Thread string
		To         []string
		InReplyTo  string `json:"in_reply_to"`
		Outbox     struct{ Written bool }
	}
	if err != nil || json.Unmarshal(raw, &report) != nil || report.ID == "" || !report.Outbox.Written || report.InReplyTo != delivery.opener || report.Thread != delivery.thread || !slices.Equal(report.To, []string{delivery.recipient}) {
		read, _ := board.ShowThread(delivery.root, delivery.session, delivery.thread)
		return board.AnswerResult{CheckThread: read.Command}
	}
	var failedNotices []string
	for i, current := range deliveries[1:] {
		raw, runErr := runners[i+1].WithInput(strings.NewReader(current.body)).Run(sendCtx, dir, current.argv)
		var noticeReport struct {
			ID, Thread string
			To         []string
			Outbox     struct{ Written bool }
			Delivery   struct{ Delivered []string }
		}
		decodeErr := json.Unmarshal(raw, &noticeReport)
		recipients := strings.Split(current.recipient, ",")
		identityOK := decodeErr == nil && noticeReport.Thread == current.thread && slices.Equal(noticeReport.To, recipients)
		if !current.notice {
			if runErr != nil || !identityOK || noticeReport.ID == "" || !noticeReport.Outbox.Written {
				return board.AnswerResult{ID: report.ID, Recipient: delivery.recipient, Reason: "replacement saved; withdrawal not recorded"}
			}
			continue
		}
		if runErr == nil && identityOK && noticeReport.ID != "" && noticeReport.Outbox.Written {
			continue
		}
		delivered := map[string]bool{}
		if identityOK {
			for _, handle := range noticeReport.Delivery.Delivered {
				delivered[handle] = true
			}
		}
		for _, handle := range recipients {
			if delivered[handle] {
				continue
			}
			label := handle
			if current.session != "" {
				label = current.session + "/" + handle
			}
			failedNotices = append(failedNotices, label)
		}
	}
	result := board.AnswerResult{ID: report.ID, Recipient: delivery.recipient}
	if len(failedNotices) > 0 {
		result.Reason = "not delivered to " + strings.Join(failedNotices, ", ")
	}
	return result
}

// The browser selects an action and, for withdrawal or change, a published item. The
// board derives the sender, recipient, route, labels and refs from that selection.
type ownerMessage struct {
	root, session, thread, recipient, opener, body string
	argv                                           []string
	additional                                     []ownerMessage
	orderID                                        string
	notice                                         bool
	question                                       board.QuestionPlan
}

func standingOrderRecord(base, body, label string, context map[string]any, refs []string) (ownerMessage, error) {
	m := ownerMessage{root: base, thread: board.OrdersThread, recipient: thread.HumanHandle, body: body}
	m.argv = []string{"amq", "send", "--me", thread.HumanHandle, "--to", thread.HumanHandle, "--allow-self", "--notify", "passive", "--kind", "decision", "--thread", m.thread}
	if len(context) != 0 {
		raw, err := json.Marshal(context)
		if err != nil {
			return ownerMessage{}, err
		}
		m.argv = append(m.argv, "--context", string(raw))
	}
	if len(refs) != 0 {
		m.argv = append(m.argv, "--refs", strings.Join(refs, ","))
	}
	m.argv = append(m.argv, "--labels", label, "--json")
	return m, nil
}

func standingOrderNotices(base string, model board.Model, role, session, subject, body string, refs []string) []ownerMessage {
	seats := map[string]map[string]bool{}
	for _, rosterSession := range model.Roster {
		agents := append(slices.Clone(rosterSession.Agents), rosterSession.Quiet...)
		for _, agent := range agents {
			entry := agent.RosterEntry
			if entry.Session == "" {
				entry.Session = rosterSession.Session
			}
			if entry.Human || entry.Handle == thread.HumanHandle || !entry.ValidHandle ||
				role != "" && entry.Role != role || session != "" && entry.Session != session {
				continue
			}
			if seats[entry.Session] == nil {
				seats[entry.Session] = map[string]bool{}
			}
			seats[entry.Session][entry.Handle] = true
		}
	}
	sessions := make([]string, 0, len(seats))
	for name := range seats {
		sessions = append(sessions, name)
	}
	slices.Sort(sessions)
	notices := make([]ownerMessage, 0, len(sessions))
	for _, name := range sessions {
		handles := make([]string, 0, len(seats[name]))
		for handle := range seats[name] {
			handles = append(handles, handle)
		}
		slices.Sort(handles)
		recipients := strings.Join(handles, ",")
		m := ownerMessage{root: filepath.Join(base, name), session: name, thread: board.OrdersThread, recipient: recipients, body: body, notice: true}
		m.argv = []string{"amq", "send", "--me", thread.HumanHandle, "--to", recipients,
			"--notify", "passive", "--kind", "status", "--priority", "low", "--thread", m.thread,
			"--subject", subject, "--json"}
		if name != "" {
			m.argv = append(m.argv, "--session", name)
		}
		if len(refs) != 0 {
			m.argv = append(m.argv, "--refs", strings.Join(refs, ","))
		}
		notices = append(notices, m)
	}
	return notices
}

func planStandingOrderMessage(base string, state board.Snapshot, model board.Model, q board.AnswerRequest) (ownerMessage, error) {
	var previous *board.StandingOrder
	if q.Action != "add-order" {
		i := slices.IndexFunc(model.Orders, func(order board.StandingOrder) bool {
			raw, ok := state.ResolvePublicMessageKey(order.Key)
			return ok && raw == q.Item
		})
		if i < 0 {
			return ownerMessage{}, errors.New("standing order is no longer active")
		}
		previous = &model.Orders[i]
	}
	role, session := q.AudienceRole, q.AudienceSession
	if previous != nil {
		role, session = previous.AudienceRole, previous.AudienceSession
	}
	context := map[string]any{}
	if role != "" {
		context[board.OrderAudienceRoleKey] = role
	}
	if session != "" {
		context[board.OrderAudienceSessionKey] = session
	}
	if q.Action == "add-order" {
		m, err := standingOrderRecord(base, q.Text, board.StandingOrderLabel, context, nil)
		if err != nil {
			return ownerMessage{}, err
		}
		m.additional = standingOrderNotices(base, model, role, session, "Standing order", q.Text, nil)
		return m, nil
	}

	withdrawal, err := standingOrderRecord(base, "Standing order withdrawn.", board.WithdrawOrderLabel, nil, []string{previous.ID})
	if err != nil {
		return ownerMessage{}, err
	}
	m := withdrawal
	m.orderID = previous.ID
	if q.Action == "change-order" {
		m, err = standingOrderRecord(base, q.Text, board.StandingOrderLabel, context, []string{previous.ID})
		if err != nil {
			return ownerMessage{}, err
		}
		m.orderID = previous.ID
		m.additional = append(m.additional, withdrawal)
	}
	withdrawnBody := "Standing order withdrawn.\n\n" + previous.Body
	m.additional = append(m.additional, standingOrderNotices(base, model, role, session, "Standing order withdrawn", withdrawnBody, []string{previous.ID})...)
	if q.Action == "change-order" {
		m.additional = append(m.additional, standingOrderNotices(base, model, role, session, "Standing order", q.Text, []string{previous.ID})...)
	}
	return m, nil
}

func planOwnerMessage(base string, state board.Snapshot, model board.Model, q board.AnswerRequest) (ownerMessage, error) {
	switch q.Action {
	case "answer", "overrule", "withdraw-order", "change-order":
		if _, ok := state.ResolvePublicMessageKey(q.Item); !ok {
			return ownerMessage{}, state.PublicMessageKeyError(q.Item)
		}
	}
	if q.Action == "add-order" || q.Action == "withdraw-order" || q.Action == "change-order" {
		return planStandingOrderMessage(base, state, model, q)
	}
	message, ok := state.MessageForPublicKey(q.Item)
	if !ok {
		return ownerMessage{}, state.PublicMessageKeyError(q.Item)
	}
	if refusal := board.PermissionLearningAnswerRefusal(message); refusal != "" {
		return ownerMessage{}, errors.New(refusal)
	}
	if why := board.CheckDecisionUsable(message); why != "" {
		return ownerMessage{}, fmt.Errorf("its decision block is not valid: %s", why)
	}
	plan, body, err := q.Select(model.Inbox)
	if err != nil {
		return ownerMessage{}, err
	}
	o := plan.Obligation
	m := ownerMessage{question: plan, root: plan.Root, session: o.OwnerSession, thread: o.Thread, recipient: o.Destination.Handle, opener: o.OpenerID, body: body, argv: plan.AnswerArgv()}
	if q.Action == "overrule" {
		m.argv = plan.OverruleArgv()
	}
	if q.Action == "answer" && q.Disposition == "declined" {
		m.argv = plan.DecisionArgv()
		m.argv = append(m.argv, "--labels", board.OwnerAuditDeclinedLabel+",done")
	} else if q.Action == "answer" && len(q.Context) > 0 {
		m.argv = plan.DecisionArgv()
		m.argv = append(m.argv, "--labels", "done", "--context", string(m.question.DecisionContext))
	}
	return m, nil
}
