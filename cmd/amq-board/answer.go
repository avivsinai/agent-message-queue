package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

const amqChanged = "installed amq changed or is unavailable; restart the board"
const answerTimeout = 90 * time.Second

func ownerAnswerNotice(env board.Env) string {
	actor := env.Run.(execRunner).initialActor
	if actor == "" || actor == thread.HumanHandle {
		return ""
	}
	return "board pinned to seat " + actor + "; browser answers are disabled; restart in an unpinned owner terminal"
}

func ownerAnswer(ctx context.Context, store board.Store, env board.Env) board.SubmitAnswer {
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
		ctx, cancel := context.WithTimeout(ctx, answerTimeout)
		defer cancel()
		var result board.AnswerResult
		err := store.WithAnswerSnapshot(ctx, func(state board.Snapshot) {
			result = submitAnswer(ctx, store, env, state, q, versionMatches)
		})
		if err != nil {
			return board.AnswerResult{Reason: "the published board or action lock is unavailable"}
		}
		return result
	}
}

func submitAnswer(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, versionMatches func(context.Context) bool) board.AnswerResult {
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
	refuse := func(reason string) board.AnswerResult { return board.AnswerResult{Reason: reason} }
	if notice := ownerAnswerNotice(env); notice != "" {
		return refuse(notice)
	}
	// Every owner message write needs this confused-agent guard. An exact
	// option label is not an exception. Separate owner actions have their flows.
	// SHORTCUT: env -i removes these markers. Use an owner-only credential if
	// owner proof must resist a hostile same-user process, not just confusion.
	if sessionguard.InAgentEnvironment(env.Run.(execRunner).amqEnv) {
		return refuse("Restart the board from the service or an owner terminal")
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
	case "answer", "overrule", "withdraw-order":
		if raw, ok := state.ResolvePublicMessageKey(q.Item); ok {
			q.Item = raw
		}
	}
	model := state.ProjectFresh(cfg.Board, now, version, fresh)
	delivery, err := planOwnerMessage(store.BaseRoot, state, model, q)
	if err != nil {
		return refuse(err.Error())
	}
	// An empty session names the authenticated base, even in a serving shell
	// pinned to a child. Select only the root derived from that base.
	if delivery.root != filepath.Join(store.BaseRoot, delivery.session) {
		return refuse("owner mailbox route changed")
	}
	selection := boardSelection{session: delivery.session, me: thread.HumanHandle}
	if selection.session == "" {
		selection.root = store.BaseRoot
	}
	target, pinned, err := resolveBoardSelection(ctx, env, selection)
	if err != nil || target.BaseRootID != store.BaseRootID || target.BaseRoot != store.BaseRoot {
		return refuse("owner mailbox identity changed")
	}
	route, err := readBoardContext(ctx, pinned)
	if err != nil || route.Root != delivery.root || route.Session != delivery.session || route.Me != thread.HumanHandle {
		return refuse("owner mailbox route changed")
	}
	if err := ownerproof.GuardWrite(delivery.root, thread.HumanHandle); err != nil {
		return refuse("Restart the board from the service or an owner terminal")
	}
	runner := pinned.Run.(execRunner)
	switch q.Action {
	case "answer":
		if err := source.CheckQuestionOpen(ctx, pinned, store.BaseRoot, delivery.question); err != nil {
			return refuse(err.Error())
		}
	case "overrule":
		message, ok := state.MessageForPublicKey(q.Item)
		if !ok {
			return refuse("message not found: " + q.Item)
		}
		if err := source.CheckDecisionNotAnswered(ctx, env, delivery.question, message); err != nil {
			return refuse(err.Error())
		}
	}
	if err := runner.amqValidate(ctx); err != nil {
		return refuse("owner mailbox identity changed")
	}
	if !versionMatches(ctx) {
		return refuse(amqChanged)
	}
	if ctx.Err() != nil {
		return refuse("request ended before dispatch")
	}
	// Once dispatched, the reply must finish its delivery and outbox write
	// under the same lock even if the browser disconnects.
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerTimeout)
	defer cancel()
	raw, err := runner.WithInput(strings.NewReader(delivery.body)).Run(sendCtx, env.Dir, delivery.argv)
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
	return board.AnswerResult{ID: report.ID, Recipient: delivery.recipient}
}

// The browser selects an action and, for withdrawal, a published item. The
// board derives the sender, recipient, route, labels and refs from that selection.
type ownerMessage struct {
	root, session, thread, recipient, opener, body string
	argv                                           []string
	question                                       board.QuestionPlan
}

func planOwnerMessage(base string, state board.Snapshot, model board.Model, q board.AnswerRequest) (ownerMessage, error) {
	switch q.Action {
	case "answer", "overrule", "withdraw-order":
		if _, ok := state.ResolvePublicMessageKey(q.Item); !ok {
			return ownerMessage{}, fmt.Errorf("message not found: %s", q.Item)
		}
	}
	if q.Action == "add-order" || q.Action == "withdraw-order" {
		m := ownerMessage{root: base, thread: board.OrdersThread, recipient: thread.HumanHandle, body: q.Text}
		label := board.StandingOrderLabel
		m.argv = []string{"amq", "send", "--me", thread.HumanHandle, "--to", thread.HumanHandle, "--allow-self", "--notify", "passive", "--kind", "decision", "--thread", m.thread}
		context := map[string]any{}
		if q.AudienceRole != "" {
			context[board.OrderAudienceRoleKey] = q.AudienceRole
		}
		if q.AudienceSession != "" {
			context[board.OrderAudienceSessionKey] = q.AudienceSession
		}
		if q.Action == "add-order" && len(context) != 0 {
			raw, err := json.Marshal(context)
			if err != nil {
				return ownerMessage{}, err
			}
			m.argv = append(m.argv, "--context", string(raw))
		}
		if q.Action == "withdraw-order" {
			i := slices.IndexFunc(model.Orders, func(order board.StandingOrder) bool {
				raw, ok := state.ResolvePublicMessageKey(order.Key)
				return ok && raw == q.Item
			})
			if i < 0 {
				return ownerMessage{}, errors.New("standing order is no longer active")
			}
			m.argv = append(m.argv, "--refs", model.Orders[i].ID)
			label, m.body = board.WithdrawOrderLabel, "Standing order withdrawn."
		}
		m.argv = append(m.argv, "--labels", label, "--json")
		return m, nil
	}
	message, ok := state.MessageForPublicKey(q.Item)
	if !ok {
		return ownerMessage{}, fmt.Errorf("message not found: %s", q.Item)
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
