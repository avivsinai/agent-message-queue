package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type coderRemovalEvidence = board.CoderRemovalEvidence

// coderRemovalMessagePlan fixes every owner-facing word and routes only to a
// lead selected from live team evidence. The browser supplies none of these.
func coderRemovalMessagePlan(base, session, handle, lead, actionID string) ownerMessage {
	threadID := ownerSendRequestThread(board.AnswerRequest{Handle: lead})
	teamName := board.SessionLabel(session)
	subject := fmt.Sprintf("Remove %s from %s", handle, teamName)
	body := fmt.Sprintf("Remove %s from team %s.\n\nRequested by the owner through AMQ.\nThe board has not removed the coder or changed the team record.\nStop this coder's seat and confirm here; the team record updates on the next real team event.\nReply with what you did or why you did not do it.\n\nAMQ-Coder-Remove-ID: %s\n", handle, teamName, actionID)
	context, _ := json.Marshal(struct {
		CoderRemoval coderRemovalEvidence `json:"coder_removal"`
	}{CoderRemoval: coderRemovalEvidence{ActionID: actionID, Session: session, Handle: handle, Lead: lead}})
	argv := []string{"amq", "send", "--me", thread.HumanHandle, "--to", lead, "--kind", "question",
		"--subject", subject, "--body", "-", "--json", "--thread", threadID, "--context", string(context)}
	return ownerMessage{root: filepath.Join(base, session), session: session, thread: threadID, recipient: lead, body: body, argv: argv}
}

func coderRemovalActionPlan(base, session, handle, lead, actionID string) ownerActionPlan {
	message := coderRemovalMessagePlan(base, session, handle, lead, actionID)
	return ownerActionPlan{root: message.root, session: message.session, thread: message.thread, recipient: message.recipient, stdin: message.body, argv: message.argv}
}

func submitOwnerCoderRemoval(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, versionMatches func(context.Context) bool) board.AnswerResult {
	result := runOwnerAction(ctx, store, env, state, q, ownerCoderRemovalSpec(), versionMatches)
	if result.Indeterminate && result.Thread == "" {
		if saved, found, err := store.LookupOwnerAction(q); err == nil && found {
			if scope, valid := board.CoderRemovalScope(saved.Payload); valid {
				result.Thread = ownerSendRequestThread(board.AnswerRequest{Handle: scope.Lead})
			}
		}
	}
	return result
}

func planOwnerCoderRemoval(base string, model board.Model, q board.AnswerRequest) (ownerMessage, error) {
	if !board.ValidateCoderRemoval(q) || model.TeamPage.RecordReadError {
		return ownerMessage{}, errors.New("invalid coder removal request")
	}
	for i := range model.TeamPage.Sessions {
		page := &model.TeamPage.Sessions[i]
		if page.Session != q.Session {
			continue
		}
		if page.RecordReadError {
			return ownerMessage{}, errors.New("team record is unreadable")
		}
		lead := page.OwnerSendHandle
		if lead == "" || lead == q.Handle {
			return ownerMessage{}, errors.New("team lead is unavailable")
		}
		found := false
		for _, agent := range page.Agents {
			if agent.Handle != q.Handle {
				continue
			}
			if found || !board.CanRemoveCoder(agent.Role) {
				return ownerMessage{}, errors.New("coder is not unique or eligible")
			}
			found = true
		}
		if !found {
			return ownerMessage{}, errors.New("coder is not in the current team")
		}
		plan := coderRemovalMessagePlan(base, q.Session, q.Handle, lead, q.ActionID)
		return plan, nil
	}
	return ownerMessage{}, errors.New("the team is closed or missing")
}

// inspectCoderRemoval checks the authoritative open record before reservation.
// It never changes the record or any seat.
func inspectCoderRemoval(base string, plan ownerActionPlan, q board.AnswerRequest) (team.Record, error) {
	listing, err := team.ReadAll(base)
	if err != nil {
		return team.Record{}, err
	}
	for _, skipped := range listing.Skipped {
		if skipped.Name == q.Session+".json" {
			return team.Record{}, errors.New("the team record is unreadable")
		}
	}
	var record *team.Record
	for i := range listing.Teams {
		candidate := &listing.Teams[i]
		if candidate.Session != q.Session || candidate.State != "open" {
			continue
		}
		if record != nil {
			return team.Record{}, errors.New("the team declaration is ambiguous")
		}
		record = candidate
	}
	if record == nil || record.Lead.Handle != plan.recipient {
		return team.Record{}, errors.New("the team declaration or team lead changed")
	}
	found := false
	for _, seat := range record.Coders {
		if seat.Handle != q.Handle {
			continue
		}
		if found {
			return team.Record{}, errors.New("the coder declaration is ambiguous")
		}
		found = true
	}
	if !found {
		return team.Record{}, errors.New("the coder is no longer declared by the team")
	}
	return *record, nil
}

func findCoderRemovalMessage(plan ownerActionPlan, actionID string) (thread.Entry, bool, error) {
	return findOwnerActionQuestion(plan, actionID, "\nAMQ-Coder-Remove-ID: "+actionID+"\n")
}

func ownerCoderRemovalSpec() ownerActionSpec {
	return ownerActionSpec{
		validate: func(q board.AnswerRequest) string {
			if !board.ValidateCoderRemoval(q) {
				return "invalid coder removal request"
			}
			return ""
		},
		checkThread: func(_ board.Store, q board.AnswerRequest, saved board.OwnerActionRecord) string {
			scope, valid := board.CoderRemovalScope(saved.Payload)
			if !valid {
				return ""
			}
			return ownerSendRequestThread(board.AnswerRequest{Handle: scope.Lead})
		},
		replay: func(q board.AnswerRequest, saved board.OwnerActionRecord) (board.AnswerResult, bool) {
			scope, valid := board.CoderRemovalScope(saved.Payload)
			if saved.State != board.OwnerSendSent || !valid || saved.Result.ID == "" ||
				saved.Result.Thread != ownerSendRequestThread(board.AnswerRequest{Handle: scope.Lead}) || saved.Result.Recipient != scope.Lead {
				return board.AnswerResult{}, false
			}
			result := saved.Result
			result.Replayed = true
			return result, true
		},
		indeterminateText: "coder removal is indeterminate; inspect the saved team thread before retrying",
		expiredText:       "action id is older than the retention window; inspect the team thread before retrying",
		recover: func(store board.Store, q board.AnswerRequest, saved board.OwnerActionRecord, _ board.Model) (ownerActionPlan, bool) {
			scope, valid := board.CoderRemovalScope(saved.Payload)
			if !valid {
				return ownerActionPlan{}, false
			}
			plan := coderRemovalActionPlan(store.BaseRoot, q.Session, q.Handle, scope.Lead, q.ActionID)
			_, found, err := findCoderRemovalMessage(plan, q.ActionID)
			if err != nil || !found {
				return ownerActionPlan{}, false
			}
			plan.resume = true
			return plan, true
		},
		plan: func(store board.Store, q board.AnswerRequest, projection board.Model) (ownerActionPlan, string) {
			delivery, err := planOwnerCoderRemoval(store.BaseRoot, projection, q)
			if err != nil {
				return ownerActionPlan{}, "coder, team lead or team record changed; refresh first"
			}
			plan := coderRemovalActionPlan(store.BaseRoot, q.Session, q.Handle, delivery.recipient, q.ActionID)
			return plan, ""
		},
		preReserve: func(_ context.Context, store board.Store, _ board.Model, env board.Env, plan ownerActionPlan, q board.AnswerRequest) string {
			if sessionguard.InAgentEnvironment(env.Run.(execRunner).amqEnv) {
				return "coder removal requires an unpinned owner terminal"
			}
			if plan.resume {
				_, found, err := findCoderRemovalMessage(plan, q.ActionID)
				if err != nil {
					return err.Error()
				}
				if !found {
					return "the earlier coder-removal question was not found"
				}
				return ""
			}
			declarations := roster.For(plan.root, store.BaseRoot)
			if err := declarations.Err(); err != nil || !declarations.AnyPresent() || !declarations.Declares(q.Handle) || !declarations.Declares(plan.recipient) {
				return "coder or team lead is not in the live roster"
			}
			identity, err := agentidentity.Read(plan.root, q.Handle)
			if err != nil || identity.Launch == nil || !board.CanRemoveCoder(identity.Launch.Role) {
				return "coder role is not eligible in the live roster"
			}
			if !liveTeamLeadMatches(plan.root, declarations, plan.recipient) {
				return "the team is closed or its lead changed"
			}
			if _, err := inspectCoderRemoval(store.BaseRoot, plan, q); err != nil {
				return err.Error()
			}
			return ""
		},
		beforeReserve: func(store board.Store, plan *ownerActionPlan, q board.AnswerRequest) (board.AnswerResult, bool) {
			if plan.resume {
				return board.AnswerResult{}, false
			}
			identity, err := agentidentity.Read(plan.root, q.Handle)
			if err != nil || identity.Launch == nil {
				return board.AnswerResult{ActionID: q.ActionID, Reason: "could not verify the coder identity generation"}, true
			}
			record, err := inspectCoderRemoval(store.BaseRoot, *plan, q)
			if err != nil {
				return board.AnswerResult{ActionID: q.ActionID, Reason: err.Error()}, true
			}
			plan.coderScope = board.OwnerModelChange{Session: q.Session, Handle: q.Handle, Lead: plan.recipient,
				IdentityObservedAt: identity.ObservedAt, RecordCreatedUTC: record.CreatedUTC}
			saved, found, err := store.FindOwnerCoderRemoval(plan.coderScope)
			if err != nil {
				return board.AnswerResult{ActionID: q.ActionID, Reason: "could not verify earlier coder removal requests"}, true
			}
			if !found {
				return board.AnswerResult{}, false
			}
			savedScope, _ := board.CoderRemovalScope(saved.Payload)
			if saved.State == board.OwnerSendSent {
				result := saved.Result
				result.Replayed = true
				return result, true
			}
			earlierRequest := q
			earlierRequest.ActionID = saved.ActionID
			earlierPlan := coderRemovalActionPlan(store.BaseRoot, savedScope.Session, savedScope.Handle, savedScope.Lead, saved.ActionID)
			existing, delivered, err := findCoderRemovalMessage(earlierPlan, saved.ActionID)
			if err != nil {
				return board.AnswerResult{ActionID: q.ActionID, Indeterminate: true, Reason: "could not verify the earlier question: " + err.Error(),
					Thread: earlierPlan.thread, CheckThread: ownerSendThreadCommand(earlierPlan.root, earlierPlan.session, earlierPlan.thread)}, true
			}
			if delivered {
				result := board.AnswerResult{ActionID: saved.ActionID, ID: existing.ID, Thread: existing.Thread, Recipient: savedScope.Lead}
				if err := store.CommitOwnerAction(earlierRequest, board.OwnerActionPending, board.OwnerSendSent, result, nil, false); err != nil {
					result.Indeterminate = true
					result.Reason = "the earlier question was delivered but its result could not be saved"
					result.CheckThread = ownerSendThreadCommand(earlierPlan.root, earlierPlan.session, earlierPlan.thread)
					return result, true
				}
				result.Replayed = true
				return result, true
			}
			superseded := board.AnswerResult{ActionID: saved.ActionID, Thread: earlierPlan.thread, Reason: "superseded by " + q.ActionID}
			if err := store.CommitOwnerAction(earlierRequest, board.OwnerActionPending, board.OwnerActionRefused, superseded, nil, true); err != nil {
				return board.AnswerResult{ActionID: q.ActionID, Reason: "could not replace the earlier pending coder removal"}, true
			}
			return board.AnswerResult{}, false
		},
		reserve: func(store board.Store, q board.AnswerRequest, plan ownerActionPlan) (board.OwnerActionRecord, bool, error) {
			if plan.resume {
				return store.ResumeOwnerCoderRemoval(q, plan.recipient)
			}
			return store.ReserveOwnerCoderRemoval(q, plan.coderScope)
		},
		execute: func(ctx context.Context, pinned board.Env, q board.AnswerRequest, plan ownerActionPlan, execCmd ownerCommandFunc) ownerActionOutcome {
			existing, found, err := findCoderRemovalMessage(plan, q.ActionID)
			if err != nil {
				return ownerActionOutcome{result: board.AnswerResult{ActionID: q.ActionID, Indeterminate: true, Reason: "could not verify the earlier question: " + err.Error()}}
			}
			if found {
				return ownerActionOutcome{state: board.OwnerSendSent, commit: true,
					result: board.AnswerResult{ActionID: q.ActionID, ID: existing.ID, Thread: existing.Thread, Recipient: plan.recipient, Replayed: true}}
			}
			request := q
			request.Handle = plan.recipient
			return executeOwnerMessage(ctx, pinned, request, plan, execCmd)
		},
		interpret: func(q board.AnswerRequest, plan ownerActionPlan, raw []byte, sendErr error) ownerActionOutcome {
			request := q
			request.Handle = plan.recipient
			return ownerSendSpec().interpret(request, plan, raw, sendErr)
		},
	}
}
