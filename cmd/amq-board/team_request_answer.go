package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

const teamRequestResultThread = "team-requests"

func submitTeamRequestAnswer(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest,
	prepare teamNewDetailedPrepareFunc, apply func(context.Context, launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error),
	startup teamStartupProbe, versionMatches func(context.Context) bool) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID}
	record, found, err := store.ReadOwnerAction(q.ActionID)
	if err != nil || !found || record.TeamRequest == nil {
		result.Reason = "team request is unavailable"
		return result
	}
	request := record.TeamRequest.Request
	result.Session = request.Name
	payload, err := json.Marshal(request)
	if err != nil {
		result.Reason = "team request could not be read"
		return result
	}
	if record.Terminal {
		return replayTeamRequestResult(ctx, store, env, record, q, request)
	}
	if record.State != board.OwnerActionPending && record.State != board.TeamRequestLaunchPrepared && record.State != teamStarting {
		result.Reason = "team creation has started; refresh the request"
		result.Indeterminate = true
		return result
	}
	signedDigest, credential := q.SignoffProof()
	if credential == "" || signedDigest == "" {
		result.MarkForbidden()
		result.Reason = "team creation requires a passkey decision on the saved request"
		return result
	}
	freshDigest, err := store.TeamRequestSignoffDigest(q, store.BaseRootID, env.Now())
	if err != nil || subtle.ConstantTimeCompare([]byte(signedDigest), []byte(freshDigest)) != 1 {
		result.MarkForbidden()
		result.Reason = "team request changed after the passkey challenge; reload it"
		return result
	}
	if err := q.CheckSignoffDeadline(env.Now()); err != nil {
		result.MarkForbidden()
		result.Reason = err.Error()
		return result
	}
	q.Payload = string(payload)
	if record.State == board.OwnerActionPending && !record.TeamRequest.ExpiresAt.After(env.Now()) {
		return finishTeamRequest(ctx, store, env, q, record, "expired", "the request expired before the owner answered")
	}
	if q.Option == board.TeamRequestDecline && record.State == board.OwnerActionPending {
		return finishTeamRequest(ctx, store, env, q, record, "declined", "the owner declined this team request")
	}
	if q.Option != board.TeamRequestApprove && ((record.State != board.TeamRequestLaunchPrepared && record.State != teamStarting) || q.Option != board.TeamRequestCheckAgain) {
		result.Reason = "invalid team request decision"
		return result
	}
	plan, err := decodeTeamCreatePlan(record.Payload, request, store)
	if err != nil {
		result.Reason = "the saved team plan could not be checked; no team was created"
		return result
	}
	if record.State == teamStarting {
		if reason := teamRequestApprovalRefusal(ctx, q, versionMatches); reason != "" {
			result.MarkForbidden()
			result.Reason = reason
			return result
		}
		operations := teamCreateOperations{startup: startup}
		if grant, ok := q.ResumeGrant(request.Name); ok {
			operations.resumeGrant = &grant
		}
		result = runTeamMission(ctx, store, env, record, q, plan, operations)
		return finishTeamRequestResult(ctx, store, env, q, result)
	}
	cfg, warnings := loadConfig(env.Dir)
	if len(warnings) != 0 {
		result.Reason = "board configuration could not be read; no team was created"
		return result
	}
	fresh, err := previewTeamCreate(ctx, store, env, state, cfg, request, plan.Repository, q.ActionID, prepare)
	if err != nil {
		result.Reason = "the plan could not be checked again; no team was created; retry the approval"
		return result
	}
	if fresh.PlanDigest != record.TeamRequest.PlanDigest {
		return changeTeamRequest(ctx, store, env, q, record, "the plan changed after it was requested; ask again")
	}
	savedTrustToken := record.TeamRequest.TrustToken
	if savedTrustToken == "" {
		savedTrustToken = plan.TrustToken
	}
	trustChanged := fresh.TrustToken != savedTrustToken || fresh.trustConfirmation && !record.TeamRequest.TrustRequired
	nonTrustReason := ""
	for _, action := range fresh.Prepared.RequiredActions {
		if action.Kind != launchapi.RequiredActionTrustConfirmation {
			reason := action.ReasonCode
			if reason == "" {
				reason = fresh.Reason
			}
			nonTrustReason = fmt.Sprintf("launch requires %s (%s); the saved request cannot continue", action.Kind, reason)
			break
		}
	}
	if nonTrustReason != "" {
		return changeTeamRequest(ctx, store, env, q, record, nonTrustReason)
	}
	if trustChanged {
		return changeTeamRequest(ctx, store, env, q, record, "the launch trust subject changed after it was requested; ask again")
	}
	if reason := teamRequestApprovalRefusal(ctx, q, versionMatches); reason != "" {
		result.MarkForbidden()
		result.Reason = reason
		return result
	}
	prepareOne := func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		prepared, _, err := prepare(ctx, request)
		return prepared, err
	}
	operations := teamCreateOperations{prepare: prepareOne, prepareDetailed: prepare, apply: apply, startup: startup,
		expectedTrust: &fresh.Expected, repository: fresh.repository, confirmedTrust: fresh.trustConfirmation && record.TeamRequest.TrustRequired,
		afterLaunchCommit: fresh.afterCommit, afterUndo: fresh.afterUndo}
	if grant, ok := q.ResumeGrant(request.Name); ok {
		operations.resumeGrant = &grant
	}
	creationAnswer := q
	creationAnswer.Item, creationAnswer.Option, creationAnswer.Expect = "", "", ""
	result = submitTeamCreate(ctx, store, env, state, creationAnswer, operations, versionMatches)
	if len(result.Choices) != 0 {
		// A request card approves the exact plan and trust only. It cannot
		// answer stale-conversation, rebind, or capability choices. Keep the
		// saved launch state recoverable in the owner terminal instead of
		// leaving an invisible choice on the request card.
		result.Choices = nil
		result.OK = false
		result.Outcome = "indeterminate"
		result.Indeterminate = true
		result.Reason = "launch requires an additional non-trust decision; the start is not confirmed. Check again or resume with amq team new --action-id " + q.ActionID + " in the owner terminal"
	}
	return finishTeamRequestResult(ctx, store, env, q, result)
}

func teamRequestApprovalRefusal(ctx context.Context, q board.AnswerRequest, versionMatches func(context.Context) bool) string {
	if err := q.CheckSignoffGuard(ctx); err != nil {
		return "owner approval changed; answer again"
	}
	if !versionMatches(ctx) {
		return amqChanged
	}
	return ""
}

func finishTeamRequestResult(ctx context.Context, store board.Store, env board.Env, q board.AnswerRequest, result board.AnswerResult) board.AnswerResult {
	latest, found, readErr := store.ReadOwnerAction(q.ActionID)
	if readErr != nil || !found || !latest.Terminal {
		return result
	}
	switch {
	case latest.State == teamComplete:
		result.Outcome, result.OK = "created", true
	case latest.State == teamRefused && latest.Result.Outcome == "start_failed":
		result.Outcome, result.OK = "start_failed", false
	default:
		return result
	}
	if err := deliverTeamRequestResult(ctx, store, env, latest, result.Outcome); err != nil {
		log.Printf("amq-board: team request %q %s notice unconfirmed: %v", q.ActionID, result.Outcome, err)
		result.Reason = strings.TrimSpace(result.Reason + " Requester notice was not confirmed.")
	}
	return result
}

func replayTeamRequestResult(ctx context.Context, store board.Store, env board.Env, record board.OwnerActionRecord,
	q board.AnswerRequest, request board.TeamCreateRequest) board.AnswerResult {
	result := record.Result
	result.ActionID, result.Session, result.Replayed = record.ActionID, request.Name, true
	switch record.State {
	case teamComplete:
		result.Outcome, result.OK = "created", true
	case teamRefused, board.TeamRequestWithdrawn:
		if result.Outcome == "" && record.State == board.TeamRequestWithdrawn {
			result.Outcome = board.TeamRequestWithdrawn
		}
	default:
		if replay, ok := teamReplay(record, request); ok {
			return replay
		}
		result.Reason = "team action has no confirmed result; refresh the request"
		result.Indeterminate = true
		return result
	}
	if result.Outcome != board.TeamRequestWithdrawn {
		if err := deliverTeamRequestResult(ctx, store, env, record, result.Outcome); err != nil {
			log.Printf("amq-board: team request %q replay notice unconfirmed: %v", q.ActionID, err)
			result.Reason = strings.TrimSpace(result.Reason + " Requester notice was not confirmed.")
		}
	}
	if result.ID == "" {
		confirmed, found, readErr := store.ReadOwnerAction(q.ActionID)
		if readErr == nil && found && confirmed.TeamRequest != nil {
			result.ID, result.Thread, result.Recipient = confirmed.TeamRequest.NoticeID, confirmed.TeamRequest.NoticeThread, confirmed.TeamRequest.Requester.Handle
		}
	}
	return result
}

// changeTeamRequest terminalizes only an unstarted pending request. A
// launch-prepared request may already have session/setup side effects; keep
// its recovery state intact and report an indeterminate change instead.
func changeTeamRequest(ctx context.Context, store board.Store, env board.Env, q board.AnswerRequest,
	record board.OwnerActionRecord, reason string) board.AnswerResult {
	if record.State == board.OwnerActionPending {
		return finishTeamRequest(ctx, store, env, q, record, "changed", reason)
	}
	return board.AnswerResult{ActionID: q.ActionID, Session: record.TeamRequest.Request.Name, Outcome: "changed",
		Reason: reason + "; the prepared launch remains recoverable; Check again or resume in the owner terminal", Indeterminate: true}
}

func finishTeamRequest(ctx context.Context, store board.Store, env board.Env, q board.AnswerRequest,
	record board.OwnerActionRecord, outcome, reason string) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID, Session: record.TeamRequest.Request.Name, Outcome: outcome, Reason: reason, OK: true}
	if err := store.CommitOwnerAction(q, board.OwnerActionPending, teamRefused, result, record.Payload, true); err != nil {
		result.Indeterminate = true
		result.Reason = "the team decision could not be saved; refresh before retrying"
		return result
	}
	latest, found, err := store.ReadOwnerAction(q.ActionID)
	if err != nil || !found {
		result.Indeterminate = true
		result.Reason = "the team decision was saved but could not be read; refresh before retrying"
		return result
	}
	if err := deliverTeamRequestResult(ctx, store, env, latest, outcome); err != nil {
		log.Printf("amq-board: team request %q %s notice unconfirmed: %v", q.ActionID, outcome, err)
		result.Reason += " Requester notice was not confirmed."
	} else if result.ID == "" {
		confirmed, found, readErr := store.ReadOwnerAction(q.ActionID)
		if readErr == nil && found && confirmed.TeamRequest != nil {
			result.ID, result.Thread, result.Recipient = confirmed.TeamRequest.NoticeID, confirmed.TeamRequest.NoticeThread, confirmed.TeamRequest.Requester.Handle
		}
	}
	return result
}

func deliverTeamRequestResult(ctx context.Context, store board.Store, env board.Env, record board.OwnerActionRecord, outcome string) error {
	return lock.WithExclusiveFileLock(filepath.Join(store.Dir, "owner-actions.lock"), func() error {
		current, found, err := store.ReadOwnerAction(record.ActionID)
		if err != nil || !found || current.TeamRequest == nil || !current.Terminal {
			return errors.New("team request result is unavailable")
		}
		if current.TeamRequest.NoticeID != "" {
			return nil
		}
		return deliverTeamRequestResultLocked(ctx, store, env, current, outcome, "", false)
	})
}

func deliverTeamRequestStartupNotice(ctx context.Context, store board.Store, env board.Env, record board.OwnerActionRecord, reason string) error {
	return lock.WithExclusiveFileLock(filepath.Join(store.Dir, "owner-actions.lock"), func() error {
		current, found, err := store.ReadOwnerAction(record.ActionID)
		if err != nil || !found || current.TeamRequest == nil || current.State != teamStarting {
			return errors.New("team request startup state is unavailable")
		}
		if current.TeamRequest.StartupNoticeID != "" {
			return nil
		}
		return deliverTeamRequestResultLocked(ctx, store, env, current, "starting", reason, true)
	})
}

func deliverTeamRequestResultLocked(ctx context.Context, store board.Store, env board.Env, record board.OwnerActionRecord, outcome, body string, startup bool) error {
	requester := record.TeamRequest.Requester
	_, pinned, err := resolveBoardSelection(ctx, env, boardSelection{root: requester.Root, me: thread.HumanHandle})
	if err != nil {
		return errors.New("requester route unavailable")
	}
	route, err := readBoardContext(ctx, pinned)
	if err != nil || route.Root != requester.Root || route.RootID != requester.RootID || route.BaseRoot != store.BaseRoot ||
		route.Session != requester.Session || route.Me != thread.HumanHandle {
		return errors.New("requester route changed")
	}
	if err := ownerproof.GuardWrite(requester.Root, thread.HumanHandle); err != nil {
		return err
	}
	name := record.TeamRequest.Request.Name
	subject := fmt.Sprintf("Team request %s: %s", name, outcome)
	if body == "" {
		body = fmt.Sprintf("Team request %s for %s: %s.\n", record.ActionID, name, outcome)
	} else {
		body += "\n"
	}
	if outcome == "start_failed" && record.Result.Reason != "" {
		body = record.Result.Reason + "\n"
	}
	runner := pinned.Run.(execRunner)
	argv := []string{"amq", "send", "--me", thread.HumanHandle, "--to", requester.Handle, "--root", requester.Root,
		"--notify", "wake", "--kind", "status", "--thread", teamRequestResultThread, "--subject", subject, "--json"}
	raw, runErr := runner.WithInput(strings.NewReader(body)).Run(ctx, requester.Root, argv)
	var report struct {
		ID, Thread string
		To         []string
		Outbox     struct{ Written bool }
	}
	if runErr != nil || json.Unmarshal(raw, &report) != nil || report.ID == "" || report.Thread != teamRequestResultThread ||
		!slices.Equal(report.To, []string{requester.Handle}) || !report.Outbox.Written {
		return errors.New("requester notice did not confirm its outbox record")
	}
	if startup {
		return store.RecordTeamRequestStartupNotice(record.ActionID, report.ID, report.Thread)
	}
	return store.RecordTeamRequestNotice(record.ActionID, report.ID, report.Thread)
}
