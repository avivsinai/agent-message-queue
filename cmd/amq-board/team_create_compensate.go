package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func closeCommittedTeamLaunch(ctx context.Context, runner board.Runner, dir, session, generation string) error {
	if generation == "" {
		return errors.New("the committed launch has no close generation")
	}
	prepared, err := prepareOwnerLaunch(ctx, runner, dir, board.AnswerRequest{
		Action: board.ActionCloseSession, Session: session, Generation: generation,
	})
	if err != nil {
		return err
	}
	if prepared.outcome == "already_closed" {
		return nil
	}
	if prepared.outcome != "" || len(prepared.argv) == 0 || prepared.check == nil {
		return errors.New("close did not produce an executable plan")
	}
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerTimeout)
	defer cancel()
	raw, runErr := runner.Run(runCtx, dir, prepared.argv)
	outcome, err := prepared.check(raw, runErr)
	if err != nil {
		return err
	}
	if outcome != "closed" && outcome != "already_closed" {
		return fmt.Errorf("close returned %q", outcome)
	}
	return nil
}

func removeCommittedTeamFleet(plan teamCreatePlan) error {
	stable, err := fsq.StableTreeIdentity(plan.SessionRoot)
	if err != nil {
		return err
	}
	if stable != plan.SessionRootID {
		return errors.New("the child session identity changed before fleet cleanup")
	}
	identity, err := fsq.SnapshotDeliveryRoot(plan.SessionRoot)
	if err != nil {
		return err
	}
	root, err := fsq.OpenDeliveryRoot(plan.SessionRoot, identity)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	const name = "extensions/teams/fleet.json"
	data, err := root.ReadRegularNoFollow(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !bytes.Equal(data, plan.FleetData) {
		return errors.New("the fleet declaration changed; preserve it for manual inspection")
	}
	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func committedTeamRollbackIncomplete(plan teamCreatePlan, rollback teamRollbackResult) error {
	if rollback.Retry {
		return errors.New("declaration cleanup needs another attempt")
	}
	created := make(map[string]bool, len(plan.DeclarationFiles))
	for _, file := range plan.DeclarationFiles {
		if !file.Existing {
			created[file.Path] = true
		}
	}
	for _, kept := range rollback.Kept {
		for path := range created {
			if kept == path || strings.HasPrefix(kept, path+" (") {
				return fmt.Errorf("declaration %s was not removed", path)
			}
		}
	}
	return nil
}

func teamCompensationFailure(result board.AnswerResult, store board.Store, request board.TeamCreateRequest, cause error) board.AnswerResult {
	result.Outcome = "compensating"
	result = teamIndeterminate(result, store, request, teamCompensating,
		"launch undo did not complete; retry this action to finish closing the session and removing only this team's files", cause)
	result.CheckThread = ownerLaunchCheckThread(store.BaseRoot, request.Name)
	return result
}

func undoTeamLaunch(ctx context.Context, store board.Store, env board.Env, record board.OwnerActionRecord, q board.AnswerRequest, plan teamCreatePlan, operations teamCreateOperations, reason string) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID, Session: plan.Request.Name, Reason: reason}
	if result.Reason == "" {
		result.Reason = "the committed team launch requires undo"
	}
	if err := ownerproof.GuardWrite(plan.SessionRoot, thread.HumanHandle); err != nil {
		return teamOwnerProofFailure(result, teamCompensating, plan.SessionRoot, err)
	}
	if record.State != teamCompensating {
		if err := teamSaveProgress(store, q, record.State, teamCompensating, result, plan); err != nil {
			return teamCompensationFailure(result, store, plan.Request, err)
		}
		record.State = teamCompensating
	}
	runner := operations.closeRunner
	if runner == nil {
		runner = env.Run
	}
	if plan.LaunchGeneration != "" {
		if err := closeCommittedTeamLaunch(ctx, runner, env.Dir, plan.Request.Name, plan.LaunchGeneration); err != nil {
			return teamCompensationFailure(result, store, plan.Request, err)
		}
	}
	if err := removeCommittedTeamFleet(plan); err != nil {
		return teamCompensationFailure(result, store, plan.Request, err)
	}
	rollback := rollbackTeamDeclaration(plan)
	if err := committedTeamRollbackIncomplete(plan, rollback); err != nil {
		return teamCompensationFailure(result, store, plan.Request, err)
	}
	result.Reason = "launch undone: " + result.Reason + "; the session name " + plan.Request.Name + " stays used; choose a new name to start again"
	result.Outcome = "launch undone"
	if err := teamSaveProgress(store, q, teamCompensating, teamRefused, result, plan); err != nil {
		return teamCompensationFailure(result, store, plan.Request, err)
	}
	return result
}
