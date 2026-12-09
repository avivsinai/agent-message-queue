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

func ownerSendReplay(q board.AnswerRequest, record board.OwnerActionRecord) (board.AnswerResult, bool) {
	if record.State != board.OwnerSendSent || record.Result.ID == "" || record.Result.Recipient != q.Handle || record.Result.Thread == "" {
		return board.AnswerResult{}, false
	}
	result := record.Result
	result.Replayed = true
	return result, true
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
	uncertain := func() board.AnswerResult {
		result.Indeterminate = true
		result.CheckThread = ownerSendThreadCommand(filepath.Join(store.BaseRoot, q.Session), threadID)
		return result
	}
	// Resolve every saved action before transient guards. A stale view must
	// still replay a committed result, and it must never mint a replacement id.
	saved, found, lookupErr := store.LookupOwnerAction(q)
	if lookupErr != nil || found {
		if errors.Is(lookupErr, board.ErrOwnerActionConflict) {
			return refuse("action id already names another request")
		}
		if replay, ok := ownerSendReplay(q, saved); lookupErr == nil && ok {
			return replay
		}
		result.Reason = "delivery is indeterminate; inspect the thread before retrying"
		return uncertain()
	}
	if board.OwnerActionInFuture(q.ActionID, env.Now()) {
		return refuse("action id is newer than the board clock; check the clock before retrying")
	}
	if board.OwnerActionExpired(q.ActionID, env.Now()) {
		result.Reason = "action id is older than the retention window; inspect the thread before a new send"
		return uncertain()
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
	model := state.ProjectFresh(cfg.Board, env.Now(), version, fresh)
	delivery, err := planOwnerMessage(store.BaseRoot, state, model, q)
	if err != nil || delivery.root != filepath.Join(store.BaseRoot, delivery.session) {
		return refuse("owner mailbox route changed")
	}
	if q.Session != "" {
		leads, leadMatch := 0, false
		for _, station := range model.Stations {
			if station.Session == q.Session && station.Role == "lead" {
				leads++
				leadMatch = leadMatch || station.Handle == q.Handle
			}
		}
		if leads != 1 || !leadMatch {
			return refuse("recipient is not the unique published lead of this session")
		}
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
	rosterRoot := store.BaseRoot
	if q.Session != "" {
		rosterRoot = filepath.Join(store.BaseRoot, q.Session)
	}
	declarations := roster.For(rosterRoot, store.BaseRoot)
	if err := declarations.Err(); err != nil || !declarations.AnyPresent() || !declarations.Declares(q.Handle) {
		return refuse("recipient is not in the current session roster")
	}
	reserved, found, err := store.ReserveOwnerAction(q, board.OwnerActionPending)
	if errors.Is(err, board.ErrOwnerActionConflict) {
		return refuse("action id already names another request")
	}
	if err != nil {
		return refuse("could not reserve the owner action")
	}
	if found {
		if replay, ok := ownerSendReplay(q, reserved); ok {
			return replay
		}
		result.Reason = "delivery is indeterminate; inspect the saved action before retrying"
		return uncertain()
	}

	// The reservation and every dispatch outcome stay under the action lock
	// even if the browser disconnects. An ambiguous command result never retries.
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerTimeout)
	defer cancel()
	raw, sendErr := runner.WithInput(strings.NewReader(delivery.body)).Run(sendCtx, env.Dir, delivery.argv)
	var report struct {
		ID, Thread string
		To         []string
		Outbox     struct{ Written bool }
	}
	decodeErr := json.Unmarshal(raw, &report)
	if sendErr == nil && decodeErr == nil && report.ID != "" && report.Thread == delivery.thread && report.Outbox.Written && slices.Equal(report.To, []string{delivery.recipient}) {
		result.ID, result.Thread, result.Recipient = report.ID, report.Thread, delivery.recipient
		// send.handle's legacy terminal marker is its "sent" state. Keep
		// terminal=false so its record stays readable by the previous release.
		if err := store.CommitOwnerAction(q, board.OwnerActionPending, board.OwnerSendSent, result, nil, false); err != nil {
			result.ID = ""
			result.Reason = "message committed but its action result could not be saved"
			return uncertain()
		}
		return result
	}
	result.Reason = "delivery is indeterminate; inspect the thread before retrying"
	if decodeErr == nil && report.Thread != delivery.thread && sendErr == nil {
		result.Reason = "the returned message has an unexpected thread; inspect the expected thread before retrying"
	}
	if sendErr != nil {
		result.Reason += ": " + sendErr.Error() // No command error is proof that no inbox committed.
	}
	return uncertain()
}
