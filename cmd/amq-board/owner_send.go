package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func ownerSendThreadCommand(root, threadID string) string {
	action, _ := board.ShowThread(root, threadID)
	return action.Command
}

func ownerSendRequestThread(q board.AnswerRequest) string {
	participants := []string{q.Handle, thread.HumanHandle}
	slices.Sort(participants)
	return "p2p/" + participants[0] + "__" + participants[1]
}

func submitOwnerSend(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, versionMatches func(context.Context) bool) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID}
	refuse := func(reason string) board.AnswerResult { result.Reason = reason; return result }
	// The browser-start owner is a separate authority from the resolved source
	// mailbox. A valid saved id must not let a seat-pinned board bypass that check.
	if notice := ownerAnswerNotice(env); notice != "" {
		return refuse(notice)
	}
	if !board.ValidateOwnerSend(q) {
		return refuse("invalid owner send request")
	}
	if q.Handle == thread.HumanHandle {
		return refuse("the reserved user handle cannot be a message recipient")
	}
	threadID := ownerSendRequestThread(q)
	uncertain := func(root string) board.AnswerResult {
		result.Indeterminate = true
		result.CheckThread = ownerSendThreadCommand(root, threadID)
		return result
	}
	// Resolve every saved action before transient guards. A stale view must
	// still replay a committed result, and it must never mint a replacement id.
	saved, found, lookupErr := store.LookupOwnerSend(q)
	if lookupErr != nil || found {
		switch {
		case errors.Is(lookupErr, board.ErrOwnerSendConflict):
			return refuse("action id already names another request")
		case lookupErr == nil && saved.State == board.OwnerSendSent:
			saved.Result.Replayed = true
			return saved.Result
		default:
			result.Reason = "delivery is indeterminate; inspect the thread before retrying"
			return uncertain(store.BaseRoot)
		}
	}
	if board.OwnerSendActionInFuture(q.ActionID, env.Now()) {
		return refuse("action id is newer than the board clock; check the clock before retrying")
	}
	if board.OwnerSendActionExpired(q.ActionID, env.Now()) {
		result.Reason = "action id is older than the retention window; inspect the thread before a new send"
		return uncertain(store.BaseRoot)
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
	fresh := store.Freshness()
	if err := board.CheckFreshnessAt(state, cfg.Board, env.Now(), fresh); err != nil {
		return refuse("update first: the published view is stale")
	}
	// Use the common owner-action plan. The browser only selects the handle,
	// kind and text; the planner derives source, recipient, thread and argv.
	delivery, err := planOwnerMessage(store.BaseRoot, state, state.ProjectFresh(cfg.Board, env.Now(), version, fresh), q)
	if err != nil || delivery.root != filepath.Join(store.BaseRoot, delivery.session) {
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
	runner := pinned.Run.(execRunner)
	if err := runner.amqValidate(ctx); err != nil || !versionMatches(ctx) || ctx.Err() != nil {
		return refuse("owner mailbox identity changed or request ended before dispatch")
	}
	declarations := roster.For(delivery.root, store.BaseRoot)
	if err := declarations.Err(); err != nil || !declarations.AnyPresent() || !declarations.Declares(q.Handle) {
		return refuse("recipient is not in the current session roster")
	}
	reserved, replay, err := store.ReserveOwnerSend(q)
	if errors.Is(err, board.ErrOwnerSendConflict) {
		return refuse("action id already names another request")
	}
	if errors.Is(err, board.ErrOwnerSendIndeterminate) {
		result.Reason = "delivery is indeterminate; inspect the saved action before retrying"
		return uncertain(delivery.root)
	}
	if err != nil {
		return refuse("could not reserve the owner action")
	}
	if replay {
		return reserved.Result
	}

	// The reservation and every dispatch outcome stay under the action lock
	// even if the browser disconnects. An ambiguous command result never retries.
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerTimeout)
	defer cancel()
	sent := deliverOwnerMessage(sendCtx, pinned, delivery.root, delivery.session, q.Handle, q.Kind, q.Text)
	if sent.ID != "" {
		result.ID, result.Thread, result.Recipient = sent.ID, sent.Thread, sent.Recipient
		if err := store.CompleteOwnerSend(q, result); err != nil {
			result.ID = ""
			result.Reason = "message committed but its action result could not be saved"
			return uncertain(delivery.root)
		}
		return result
	}
	sent.ActionID = q.ActionID
	return sent
}

// deliverOwnerMessage only dispatches a message through the existing pinned
// AMQ CLI. The caller resolves env to the authenticated, server-selected
// childRoot before checking its real roster. A caller-owned action journal can
// use this stage without reserving a nested send.handle action. Any nonempty
// Reason means delivery failed or is indeterminate and must not be retried.
func deliverOwnerMessage(ctx context.Context, env board.Env, childRoot, session, handle, kind, body string) board.AnswerResult {
	result := board.AnswerResult{}
	threadID := ownerSendRequestThread(board.AnswerRequest{Handle: handle})
	argv := []string{"amq", "send", "--root", filepath.Clean(childRoot), "--me", thread.HumanHandle}
	if session != "" {
		argv = append(argv, "--session", session)
	}
	argv = append(argv, "--to", handle, "--kind", kind, "--body", "-", "--json", "--thread", threadID)
	runner := env.Run.(execRunner)
	raw, sendErr := runner.WithInput(strings.NewReader(body)).Run(ctx, env.Dir, argv)
	var report struct {
		ID, Thread string
		To         []string
		Outbox     struct{ Written bool }
	}
	decodeErr := json.Unmarshal(raw, &report)
	if decodeErr == nil && report.ID != "" && report.Thread == threadID && report.Outbox.Written && slices.Equal(report.To, []string{handle}) {
		return board.AnswerResult{ID: report.ID, Thread: report.Thread, Recipient: handle}
	}
	result.Reason = "delivery is indeterminate; inspect the thread before retrying"
	if decodeErr == nil && report.Thread != threadID && sendErr == nil {
		result.Reason = "the returned message has an unexpected thread; inspect the expected thread before retrying"
	}
	if sendErr != nil {
		result.Reason += ": " + sendErr.Error() // No command error is proof that no inbox committed.
	}
	result.Indeterminate = true
	result.CheckThread = ownerSendThreadCommand(childRoot, threadID)
	return result
}
