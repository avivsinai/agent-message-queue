package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const teamLaunchStarting = "team_launch_starting"

var teamLaunchAMQExecutable = func(env board.Env) (string, error) {
	runner, ok := env.Run.(execRunner)
	if !ok || runner.amqExe == "" {
		return "", errors.New("the board AMQ executable is unavailable")
	}
	path, err := filepath.EvalSymlinks(runner.amqExe)
	if err != nil {
		return "", err
	}
	return path, nil
}

var runTeamLaunchCommand = func(ctx context.Context, env board.Env, dir string, args []string) ([]byte, error) {
	argv := append([]string{"amq"}, args...)
	return env.Run.Run(ctx, dir, argv)
}

func submitTeamLaunchAnswer(ctx context.Context, store board.Store, env board.Env, q board.AnswerRequest) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID}
	record, found, err := store.ReadOwnerAction(q.ActionID)
	if err != nil || !found || record.TeamRequest == nil || record.TeamRequest.Launch == nil {
		result.Reason = "team launch request is unavailable"
		return result
	}
	request := *record.TeamRequest.Launch
	result.Session = request.Session
	if record.Terminal {
		return store.TeamLaunchReplay(q, record)
	}
	if record.State == teamLaunchStarting {
		result.Outcome = "indeterminate"
		result.Indeterminate = true
		result.Reason = "the launch command may already have run; inspect the team before making another request"
		return result
	}
	if record.State != board.OwnerActionPending {
		result.Outcome = "indeterminate"
		result.Indeterminate = true
		result.Reason = "the launch request has no confirmed result; refresh it"
		return result
	}
	if q.Item != q.ActionID || q.Expect != request.TrustDigest || (q.Option != board.TeamRequestApprove && q.Option != board.TeamRequestDecline) {
		result.Reason = "launch approval requires Approve or Decline for the exact saved digest"
		return result
	}
	signedDigest, credential := q.SignoffProof()
	if credential == "" || signedDigest == "" {
		result.MarkForbidden()
		result.Reason = "team launch requires a passkey decision on the saved request"
		return result
	}
	// A zero clock verifies an existing signature without issuing a new
	// challenge. The signed answer still goes through the explicit expiry path.
	freshDigest, err := store.TeamLaunchSignoffDigest(q, store.BaseRootID, time.Time{})
	if err != nil || subtle.ConstantTimeCompare([]byte(signedDigest), []byte(freshDigest)) != 1 {
		result.MarkForbidden()
		result.Reason = "team launch request changed after the passkey challenge; reload it"
		return result
	}
	q.Payload = string(record.Payload)
	if err := q.CheckSignoffDeadline(env.Now()); err != nil {
		result.MarkForbidden()
		result.Reason = err.Error()
		return result
	}
	if !record.TeamRequest.ExpiresAt.After(env.Now()) {
		return finishTeamLaunchRequest(ctx, store, env, q, record, "expired", "the request expired before the owner answered", false)
	}
	if q.Option == board.TeamRequestDecline {
		return finishTeamLaunchRequest(ctx, store, env, q, record, "declined", "the owner declined this launch request", false)
	}

	amqPath, err := teamLaunchAMQExecutable(env)
	if err != nil || amqPath != request.AMQPath {
		result.MarkForbidden()
		result.Reason = fmt.Sprintf("AMQ executable mismatch: request approved %q; board would run %q; ask again from the board AMQ", request.AMQPath, amqPath)
		return result
	}
	args := []string{"launch", "--session", request.Session}
	if request.OnLive == launch.OnLiveKeep {
		args = append(args, "--on-live", launch.OnLiveKeep)
	}
	args = append(args, "--trust-digest", request.TrustDigest, "--json")
	starting := board.AnswerResult{ActionID: q.ActionID, Session: request.Session, Outcome: "starting"}
	if err := store.CommitOwnerAction(q, board.OwnerActionPending, teamLaunchStarting, starting, record.Payload, false); err != nil {
		result.Indeterminate = true
		result.Reason = "the launch reservation could not be saved; no launch command was run"
		return result
	}
	raw, runErr := runTeamLaunchCommand(ctx, env, request.ProjectRoot, args)
	var launchResult launch.ReconcileResult
	parseErr := json.Unmarshal(raw, &launchResult)
	if runErr == nil && parseErr == nil && launchResult.AggregateCode == 0 && launchResult.Outcome == launch.OutcomeCreated {
		return finishTeamLaunchRequest(ctx, store, env, q, record, "Started", "the approved team launch started", false)
	}
	if parseErr != nil {
		result = board.AnswerResult{ActionID: q.ActionID, Session: request.Session, Outcome: "indeterminate", Indeterminate: true,
			Reason: "the launch command returned no readable result; inspect the team before making another request"}
		return finishTeamLaunchResult(ctx, store, env, q, record, result)
	}
	reason := launchRequestResultReason(launchResult)
	if runErr != nil && reason == "launch did not complete" {
		reason = runErr.Error()
	}
	outcome := "refused"
	indeterminate := false
	if launchResult.Reason == "untrusted_config_digest" {
		outcome = "changed"
		reason = "the declaration or live plan changed after approval; ask again"
	} else if ctx.Err() != nil {
		outcome = "indeterminate"
		indeterminate = true
		reason = "the launch command timed out; inspect the team before making another request"
	}
	return finishTeamLaunchRequest(ctx, store, env, q, record, outcome, reason, indeterminate)
}

func launchRequestResultReason(result launch.ReconcileResult) string {
	reason := result.Reason
	if reason == "" {
		reason = "launch did not complete"
	}
	if result.Detail != "" {
		reason += ": " + result.Detail
	}
	if result.Remedy != "" {
		reason += "; " + result.Remedy
	}
	return strings.TrimSpace(reason)
}

func finishTeamLaunchRequest(ctx context.Context, store board.Store, env board.Env, q board.AnswerRequest, record board.OwnerActionRecord, outcome, reason string, indeterminate bool) board.AnswerResult {
	return finishTeamLaunchResult(ctx, store, env, q, record, board.AnswerResult{
		ActionID: q.ActionID, Session: record.TeamRequest.Launch.Session, Outcome: outcome, Reason: reason, OK: true, Indeterminate: indeterminate,
	})
}

func finishTeamLaunchResult(ctx context.Context, store board.Store, env board.Env, q board.AnswerRequest, record board.OwnerActionRecord, result board.AnswerResult) board.AnswerResult {
	expected := board.OwnerActionPending
	if result.Outcome != "declined" && result.Outcome != "expired" {
		expected = teamLaunchStarting
	}
	if err := store.CommitOwnerAction(q, expected, board.OwnerActionDone, result, record.Payload, true); err != nil {
		result.Indeterminate = true
		result.Reason = strings.TrimSpace(result.Reason + " The launch result could not be saved; refresh before any other request.")
		return result
	}
	if err := deliverTeamRequestResult(ctx, store, env, record, result.Outcome); err != nil {
		result.Reason = strings.TrimSpace(result.Reason + " Requester notice was not confirmed.")
	} else if confirmed, found, readErr := store.ReadOwnerAction(q.ActionID); readErr == nil && found && confirmed.TeamRequest != nil {
		result.ID, result.Thread, result.Recipient = confirmed.TeamRequest.NoticeID, confirmed.TeamRequest.NoticeThread, confirmed.TeamRequest.Requester.Handle
	}
	return result
}
