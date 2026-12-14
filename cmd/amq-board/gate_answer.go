package main

import (
	"context"
	"errors"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

// ownerGate is separate from message replies: it never plans or sends an AMQ
// message. Every identity is re-derived from the published server-side model
// and the current validated action-gate record, never from browser fields.
// toolApprovalsForOwner supplies fleet-filtered Store.List records, not raw
// browser choices. Every production read face and decision uses this source.
type toolApprovalsForOwner func(context.Context, *board.Model, time.Time) error

func ownerGate(ctx context.Context, store board.Store, env board.Env, approvals toolApprovalsForOwner) board.SubmitGateDecision {
	return func(ctx context.Context, q board.AnswerRequest) board.AnswerResult {
		if reason, refused := boardOwnerWriteRefusal(store); refused {
			result := board.AnswerResult{Reason: reason}
			result.MarkOwnerIdentityRefusal()
			return result
		}
		if sessionguard.InAgentEnvironment(env.Run.(execRunner).amqEnv) {
			result := board.AnswerResult{Reason: boardOwnerIdentityRefusal}
			result.MarkOwnerIdentityRefusal()
			return result
		}
		ctx, cancel := context.WithTimeout(ctx, answerTimeout)
		defer cancel()
		var result board.AnswerResult
		err := store.WithAnswerSnapshot(ctx, func(state board.Snapshot) {
			result = submitGate(ctx, store, env, state, q, approvals)
		})
		if err != nil {
			return board.AnswerResult{Reason: "the published board or action lock is unavailable", Indeterminate: true}
		}
		return result
	}
}

func submitGate(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, approvals toolApprovalsForOwner) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID}
	refuse := func(reason string) board.AnswerResult { result.Reason = reason; return result }
	if q.Action != board.ActionGateDeny || !validBoardActionID(q.ActionID) {
		return refuse("invalid one-way-action decision")
	}
	if sessionguard.InAgentSession() {
		return refuse("board owner decisions require an unpinned owner terminal outside an agent session; restart the board")
	}
	if notice := ownerAnswerNotice(env); notice != "" {
		return refuse(notice)
	}
	cfg, warnings := loadConfig(env.Dir)
	if len(warnings) != 0 {
		return refuse("board configuration could not be read")
	}
	now := env.Now()
	if err := board.CheckFreshnessAt(state, cfg.Board, now, store.Freshness()); err != nil {
		return refuse("update first: the published view is stale")
	}
	model := state.ProjectFresh(cfg.Board, now, version, store.Freshness())
	if approvals == nil {
		return refuse("approval membership state is unavailable; update the board")
	}
	if err := approvals(ctx, &model, now); err != nil {
		return refuse("approval state could not be verified; update the board")
	}
	var selected *board.InboxToolApproval
	for i := range model.Inbox.Items {
		item := model.Inbox.Items[i].ToolApproval
		if item == nil || item.ID != q.Item {
			continue
		}
		if selected != nil {
			return refuse("more than one request matches the selected approval")
		}
		value := *item
		selected = &value
	}
	if selected == nil && model.ToolApprovals != nil {
		for _, record := range model.ToolApprovals.Records {
			if record.ID != q.Item || record.Route == nil || record.Status != "approved" && record.Status != "denied" || record.EvidenceChannel != "board" {
				continue
			}
			if selected != nil {
				return refuse("more than one stored approval matches the selected retry")
			}
			source := "queue"
			if record.Actor == actiongate.NativeActor {
				source = "native"
			}
			selected = &board.InboxToolApproval{ID: record.ID, Source: source, Route: record.Route}
		}
	}
	if selected == nil {
		return refuse("the request is not in the filtered approval list; refresh the board")
	}
	if selected.Source != "queue" && selected.Source != "native" {
		return refuse("the request has no verified owner channel; refresh the board")
	}
	if selected.Route != nil && selected.Route.RootID == "" {
		return refuse("approval root identity is unavailable; refresh the board")
	}
	if selected.Route == nil {
		return refuse("approval source could not be verified; refresh the board")
	}
	actual, err := fsq.StableTreeIdentity(store.BaseRoot)
	if err != nil || actual != store.BaseRootID {
		return refuse("approval root identity changed; restart the board")
	}
	handle, err := openGateApproval(*selected.Route)
	if err != nil {
		return refuse("approval root could not be opened; no decision was recorded")
	}
	defer func() { _ = handle.close() }()
	if ctx.Err() != nil {
		return refuse("request ended before recording the decision")
	}
	gateStore := handle.store
	record, err := gateStore.View(q.Item, now)
	if err != nil || record.ID != q.Item || record.ToolDigest == "" || selected.ToolCallID != "" && record.ToolCallID != selected.ToolCallID {

		return refuse("approval identity changed; refresh the board")
	}
	if record.Status != actiongate.Pending && record.Status != actiongate.Approved && record.Status != actiongate.Denied {
		return refuse("approval is expired or spent and cannot be reopened")
	}
	replayed := record.DecidedAt != nil && record.EvidenceChannel == "board"
	auth, err := gateStore.RecordBoardDenial(q.Item, record.ToolCallID, q.ActionID, record.ToolDigest, now)
	if record.RequestedChannel == "external" && errors.Is(err, actiongate.ErrBoardDenialConflict) {
		return refuse("Already denied. The agent's next retry records the denial.")
	}
	if errors.Is(err, actiongate.ErrBoardDecisionConflict) {
		return refuse("the request already has a different owner decision; refresh the board")
	}
	want := gate.Deny
	if err != nil || auth.RequestID != q.Item || auth.Decision != want {
		result.Indeterminate = true
		return refuse("decision not recorded or already decided; refresh the request before retrying")
	}
	result.ID, result.Replayed = auth.RequestID, replayed
	return result
}

func validBoardActionID(id string) bool {
	// Keep the same encoded minute-and-random-receipt format as the existing
	// owner action journal. The gate store verifies it again atomically.
	if len(id) != 23 || id[:2] != "A-" || id[10] != '-' {
		return false
	}
	for i := 2; i < len(id); i++ {
		if i != 10 && (id[i] < '0' || id[i] > '9') && (id[i] < 'a' || id[i] > 'f') {
			return false
		}
	}
	return true
}
