package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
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
	start := startAMQ(ctx, env)
	return func(ctx context.Context, q board.AnswerRequest) board.AnswerResult {
		var unread error
		versionMatches := func(ctx context.Context) bool {
			var matches bool
			matches, unread = start.matches(ctx, env)
			return matches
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
			if q.Action == board.ActionTeamCreate {
				result = submitTeamRequestAnswer(ctx, store, env, state, q, launchapi.PrepareDetailed, launchapi.Apply, nil, versionMatches)
			} else {
				result = submitAnswer(ctx, store, env, state, q, versionMatches)
			}
		})
		if err != nil {
			return board.AnswerResult{Reason: "the published board or action lock is unavailable"}
		}
		if unread != nil && result.Reason == amqChanged {
			logAMQVersionFailure(unread)
			reason := board.PublicCommandDetail("amq --version failed", unread)
			// The text of a system error number holds no path or argument.
			var number syscall.Errno
			if reason == "amq --version failed" && errors.As(unread, &number) {
				reason += ": " + number.Error()
			}
			result.Reason = reason + "; try again"
		}
		return result
	}
}

// amqAtStart is what the board knows about its amq program from its start.
// Owner actions run only while the installed program is still that one.
type amqAtStart struct {
	program os.FileInfo // nil when the program file could not be read
	mu      sync.Mutex
	version string // empty until one read succeeds
}

func startAMQ(ctx context.Context, env board.Env) *amqAtStart {
	start := &amqAtStart{program: amqProgramFile(env)}
	version, err := readAMQVersion(ctx, env)
	if err != nil {
		logAMQVersionFailure(err)
	}
	start.version = version
	return start
}

// matches reports whether the installed amq is the program of the board's
// start. When the read at the start failed, the first later read supplies the
// version, but only from an unchanged program file: a program that was
// replaced since the start must not become the start version. The error says
// that the version could not be read now.
func (a *amqAtStart) matches(ctx context.Context, env board.Env) (bool, error) {
	current, err := readAMQVersion(ctx, env)
	if err != nil {
		return false, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.version == "" {
		now := amqProgramFile(env)
		if a.program == nil || now == nil || !os.SameFile(a.program, now) || a.program.Size() != now.Size() || !a.program.ModTime().Equal(now.ModTime()) {
			return false, nil
		}
		a.version = current
	}
	return current == a.version, nil
}

func readAMQVersion(ctx context.Context, env board.Env) (string, error) {
	out, err := env.Run.Run(ctx, env.Dir, []string{"amq", "--version"})
	version := strings.TrimSpace(string(out))
	if err != nil {
		return "", err
	}
	if version == "" {
		return "", errors.New("no version in the output")
	}
	return version, nil
}

func logAMQVersionFailure(err error) {
	log.Printf("amq-board: amq --version failed: %q", err)
}

func amqProgramFile(env board.Env) os.FileInfo {
	path := env.Run.(execRunner).amqExe
	if path == "" {
		path, _ = env.LookPath("amq")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	return info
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
	case board.ActionOwnerFollowEnd:
		return ownerFollowEndSpec(), true
	case board.ActionInstructionDone, board.ActionInstructionDrop, board.ActionInstructionAgain:
		return ownerInstructionActionSpec(action), true
	case board.ActionChangeModel:
		return ownerModelChangeSpec(), true
	case board.ActionChangeModelExecute:
		return ownerModelReplacementSpec(), true
	case board.ActionRemoveCoder:
		return ownerCoderRemovalSpec(), true
	case board.ActionInstructionAccept:
		return ownerInstructionAcceptSpec(), true
	}
	return ownerActionSpec{}, false
}

func savedResultPrecedesOwnerProof(action string) bool {
	if action == board.ActionTeamCreate || action == board.ActionCloseSession || action == board.ActionResumeSession {
		return true
	}
	_, ok := ownerActionReplaySpec(action)
	return ok
}

func savedOwnerResultBeforeProof(store board.Store, q board.AnswerRequest) (board.AnswerResult, bool) {
	if q.Action == board.ActionTeamCreate {
		saved, found, lookupErr := store.ReadOwnerAction(q.ActionID)
		if lookupErr == nil && found && saved.TeamRequest != nil {
			if replay, ok := board.TeamRequestReplay(q, saved); ok {
				return replay, true
			}
			// Pending team requests are looked up by action ID below. Their
			// signed wire request intentionally has no private payload.
			return board.AnswerResult{}, false
		}
	}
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
	if q.Action == board.ActionDismissMessages || q.Action == board.ActionRestoreMessages {
		return submitDismissal(ctx, store, env, q)
	}
	if board.IsInstructionAction(q.Action) {
		return submitOwnerInstructionAction(ctx, store, env, state, q, versionMatches)
	}
	if q.Action == board.ActionSendHandle {
		return submitOwnerSend(ctx, store, env, state, q, versionMatches)
	}
	if q.Action == board.ActionOwnerFollowEnd {
		return runOwnerAction(ctx, store, env, state, q, ownerFollowEndSpec(), versionMatches)
	}
	if q.Action == board.ActionChangeModel {
		return submitOwnerModelChange(ctx, store, env, state, q, versionMatches)
	}
	if q.Action == board.ActionChangeModelExecute {
		spec := ownerModelReplacementSpec()
		return runOwnerAction(ctx, store, env, state, q, spec, versionMatches)
	}
	if q.Action == board.ActionRemoveCoder {
		return submitOwnerCoderRemoval(ctx, store, env, state, q, versionMatches)
	}
	if q.Action == board.ActionCloseSession || q.Action == board.ActionResumeSession {
		return submitOwnerLaunch(ctx, store, env, state, q, versionMatches)
	}
	if q.Action == board.ActionInstructionAccept {
		return submitOwnerInstructionAccept(ctx, store, env, state, q, versionMatches)
	}
	refuse := func(reason string) board.AnswerResult { return board.AnswerResult{Reason: reason} }
	refuseErr := board.RefusedAnswer
	if notice := ownerAnswerNotice(env); notice != "" {
		return refuse(notice)
	}
	// The journal keys on the request as the page sent it, before the public
	// item key resolves, so a retry finds the same record.
	journal := q
	journalled := q.Action == "overrule" && q.ActionID != ""
	if journalled {
		if result, done := savedOverrule(store, env, journal); done {
			return result
		}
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
		digest, oneWay, err := board.OneWayAnswerDigest(q, model.Inbox, store.BaseRootID)
		if err != nil {
			return refuseErr(err)
		}
		if oneWay {
			if signedDigest == "" {
				return refuse("one-way answers require a passkey; use the terminal or phone answer path")
			}
			if subtle.ConstantTimeCompare([]byte(digest), []byte(signedDigest)) != 1 {
				return refuseErr(board.QuestionChanged("the question or its options changed after the passkey challenge; read the card again, then answer"))
			}
		} else if signedDigest != "" || signedCredential != "" {
			if _, _, err := q.Select(model.Inbox); errors.Is(err, board.ErrQuestionClosed) {
				return refuseErr(err)
			}
			return refuse("passkey proof does not match an ordinary answer")
		}
	}
	if q.Action == board.ActionPermlearnBlock || q.Action == board.ActionPermlearnWrite {
		return submitPermlearnDecision(ctx, store, env, state, q, claude.ApplyLearningAutoAllow, versionMatches)
	}
	delivery, err := planOwnerMessage(store.BaseRoot, state, model, q)
	if err != nil {
		return refuseErr(err)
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
					return refuseErr(err)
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
	if !journalled {
		return deliverOwnerMessages(ctx, env.Dir, deliveries, runners)
	}
	_, found, err := store.ReserveOwnerAction(journal, board.OwnerActionPending)
	if err != nil {
		// Nothing is sent before the reservation. When the journal still
		// holds no record for this id, the reservation write failed and a
		// retry is safe.
		if _, held, lookupErr := store.LookupOwnerAction(journal); lookupErr == nil && !held {
			log.Printf("amq-board: owner-overrule action=%s reason=journal-reserve-failed", q.ActionID)
			return board.AnswerResult{ActionID: q.ActionID, Reason: "the board could not save the overrule; try again"}
		}
	}
	if err != nil || found {
		return overruleUnconfirmed(q.ActionID)
	}
	result := deliverOwnerMessages(ctx, env.Dir, deliveries, runners)
	result.ActionID = q.ActionID
	finishOverrule(store, journal, result)
	return result
}

// finishOverrule closes the journal record once the overrule itself is
// confirmed sent, even when a notice after it failed: a retry replays that
// result. An unconfirmed send stays pending, so a retry of the same id never
// sends a second todo.
func finishOverrule(store board.Store, journal board.AnswerRequest, result board.AnswerResult) {
	if result.ID == "" || result.CheckThread != "" {
		return
	}
	if err := store.CommitOwnerAction(journal, board.OwnerActionPending, board.OwnerActionDone, result, nil, true); err != nil {
		log.Printf("amq-board: owner-overrule action=%s reason=journal-commit-failed", journal.ActionID)
	}
}

// savedOverrule answers an overrule whose action id the journal already
// holds: a sent overrule replays its result, and one whose send started
// without a known result is unconfirmed. Neither sends again.
func savedOverrule(store board.Store, env board.Env, q board.AnswerRequest) (board.AnswerResult, bool) {
	saved, found, err := store.LookupOwnerAction(q)
	switch {
	case errors.Is(err, board.ErrOwnerActionConflict):
		return board.AnswerResult{ActionID: q.ActionID, Reason: "action id already names another request"}, true
	case err == nil && found && saved.Terminal && saved.State == board.OwnerActionDone:
		replay := saved.Result
		replay.ActionID, replay.Replayed = q.ActionID, true
		return replay, true
	case err != nil || found:
		return overruleUnconfirmed(q.ActionID), true
	case board.OwnerActionInFuture(q.ActionID, env.Now()):
		return board.AnswerResult{ActionID: q.ActionID, Reason: "action id is newer than the board clock; check the clock before retrying"}, true
	case board.OwnerActionExpired(q.ActionID, env.Now()):
		// A record this old may already be pruned.
		return overruleUnconfirmed(q.ActionID), true
	}
	return board.AnswerResult{}, false
}

func overruleUnconfirmed(actionID string) board.AnswerResult {
	return board.AnswerResult{ActionID: actionID, Indeterminate: true, Reason: "the overrule may already be sent; check the thread"}
}

// reviewRecordRefsOpener checks a review answer's lineage. `amq send --json`
// reports no in_reply_to, so the board reads the refs of the outbox record
// the send wrote. The send always passes --refs with the opener, so a record
// without the opener in its refs, none at all included, did not carry the
// lineage and the answer is not confirmed.
func reviewRecordRefsOpener(root, id, opener string) bool {
	if _, ok := format.IDTime(id); !ok || filepath.Base(id) != id {
		return false
	}
	header, err := format.ReadHeaderFile(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), id+".md"))
	if err != nil {
		return false
	}
	return slices.Contains(header.Refs, opener)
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
		Refusal    struct{ Code string }
	}
	if err != nil && json.Unmarshal(raw, &report) == nil &&
		report.Refusal.Code == boardcontract.DecisionAnsweredCode && report.InReplyTo == delivery.opener {
		return board.AnswerResult{Reason: "the question is already answered", Outcome: "closed"}
	}
	decoded := err == nil && json.Unmarshal(raw, &report) == nil
	lineage := report.InReplyTo == delivery.opener
	if delivery.question.IsReview() {
		lineage = decoded && reviewRecordRefsOpener(delivery.root, report.ID, delivery.opener)
	}
	if !decoded || report.ID == "" || !report.Outbox.Written || !lineage || report.Thread != delivery.thread || !slices.Equal(report.To, []string{delivery.recipient}) {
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
	proof := format.OwnerProof{Surface: format.OwnerSurfaceBoard, Proof: format.OwnerProofClick}
	if _, credential := q.SignoffProof(); credential != "" {
		proof.Proof = format.OwnerProofPasskey
		proof.Key, _ = q.SignoffKey()
	}
	context := map[string]any{}
	m := ownerMessage{question: plan, root: plan.Root, session: o.OwnerSession, thread: o.Thread, recipient: o.Destination.Handle, opener: o.OpenerID, body: body, argv: plan.AnswerArgv()}
	if q.Action == "overrule" {
		m.argv = plan.OverruleArgv()
	}
	if q.Action == "answer" && plan.IsReview() {
		// Select accepts no disposition or context for a review, so the
		// review's own answer command is the only send.
		m.argv = plan.ReviewArgv()
	}
	if q.Action == "answer" && q.Disposition == "acknowledge" {
		m.argv = plan.AcknowledgeArgv()
	} else if q.Action == "answer" && q.Disposition == "declined" {
		m.argv = plan.DecisionArgv()
		m.argv = append(m.argv, "--labels", board.OwnerAuditDeclinedLabel+",done")
	} else if q.Action == "answer" && len(q.Context) > 0 {
		m.argv = plan.DecisionArgv()
		if err := json.Unmarshal(m.question.DecisionContext, &context); err != nil {
			return ownerMessage{}, err
		}
		m.argv = append(m.argv, "--labels", "done")
	}
	if q.Action == "answer" && q.Disposition != "acknowledge" {
		raw, err := json.Marshal(format.WithOwnerProof(context, proof))
		if err != nil {
			return ownerMessage{}, err
		}
		m.argv = append(m.argv, "--context", string(raw))
	}
	return m, nil
}
