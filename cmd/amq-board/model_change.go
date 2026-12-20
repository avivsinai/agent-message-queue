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
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func submitOwnerModelChange(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, versionMatches func(context.Context) bool) board.AnswerResult {
	return runOwnerAction(ctx, store, env, state, q, ownerModelChangeSpec(), versionMatches)
}

// modelMessagePlan uses only checked team facts and a fixed action marker.
// The marker lets a pending retry find a committed first question without
// executing a second declaration change or guessing whether a message exists.
func modelReplacementPlan(base, session, handle, lead string, target string) ownerActionPlan {
	argv := []string{"amq", "launch", "seat", "replace", "--session", session, "--handle", handle,
		"--model", target, "--keep-conversation", "--stop", "--wait", "15s", "--json"}
	return ownerActionPlan{root: filepath.Join(base, session), session: session, recipient: lead, argv: argv}
}

func modelMessagePlan(base, session, handle, lead, current, target, actionID string) ownerActionPlan {
	if current == "" {
		current = "not set"
	}
	threadID := ownerSendRequestThread(board.AnswerRequest{Handle: lead})
	subject := fmt.Sprintf("Change model for %s to %s", handle, target)
	body := fmt.Sprintf("Change model for %s in team %s.\n\nRequested model alias: %s\nCurrent declared model alias: %s\nThe board has recorded the declaration change, not restarted a seat.\nUse your team's normal in-session model-change procedure.\nIf unavailable, use your trusted replacement path.\nCheck the declared alias and reported model ID after changing.\n\nAMQ-Model-Change-ID: %s\n", handle, board.SessionLabel(session), target, current, actionID)
	argv := []string{"amq", "send", "--me", thread.HumanHandle, "--to", lead, "--kind", "question", "--subject", subject, "--body", "-", "--json", "--thread", threadID}
	return ownerActionPlan{root: filepath.Join(base, session), session: session, thread: threadID, recipient: lead, stdin: body, argv: argv}
}

// planOwnerModelChange uses only a declared coder, a unique declared team
// lead, and alternate aliases declared by that exact team. Browser fields can
// request a choice; they cannot supply a route, a recipient or an argv value.
func planOwnerModelChange(base string, model board.Model, q board.AnswerRequest) (ownerMessage, error) {
	valid := board.ValidateModelChange(q)
	if q.Action == board.ActionChangeModelExecute {
		valid = board.ValidateModelChangeExecution(q)
	}
	if !valid || model.Coders == nil {
		return ownerMessage{}, errors.New("invalid coder model request")
	}
	var row *board.CoderRow
	for i := range model.Coders.Rows {
		candidate := &model.Coders.Rows[i]
		if candidate.Session != q.Session || candidate.Handle != q.Handle {
			continue
		}
		if row != nil {
			return ownerMessage{}, errors.New("coder is not unique")
		}
		row = candidate
	}
	if row == nil || !row.CanChangeModel() || row.ModelAlias != q.CurrentModel || q.Model == row.ModelAlias || !slices.Contains(row.ModelChoices, q.Model) {
		return ownerMessage{}, errors.New("coder, team lead or model declaration changed")
	}
	if q.Action == board.ActionChangeModelExecute {
		command := modelReplacementPlan(base, row.Session, row.Handle, row.TeamLead, q.Model)
		return ownerMessage{root: command.root, session: command.session, recipient: command.recipient, argv: command.argv}, nil
	}
	command := modelMessagePlan(base, row.Session, row.Handle, row.TeamLead, q.CurrentModel, q.Model, q.ActionID)
	return ownerMessage{root: command.root, session: command.session, thread: command.thread, recipient: command.recipient, body: command.stdin, argv: command.argv}, nil
}

func ownerModelChangeSpec() ownerActionSpec {
	return ownerActionSpec{
		validate: func(q board.AnswerRequest) string {
			if !board.ValidateModelChange(q) {
				return "invalid model change request"
			}
			return ""
		},
		checkThread: func(_ board.Store, q board.AnswerRequest, saved board.OwnerActionRecord) string {
			if saved.ModelChange == nil {
				return ""
			}
			return ownerSendRequestThread(board.AnswerRequest{Handle: saved.ModelChange.Lead})
		},
		replay: func(q board.AnswerRequest, saved board.OwnerActionRecord) (board.AnswerResult, bool) {
			if saved.State == board.OwnerActionRefused && saved.Terminal && saved.Result.Reason != "" {
				result := saved.Result
				result.Replayed = true
				return result, true
			}
			if saved.State != board.OwnerSendSent || saved.ModelChange == nil {
				return board.AnswerResult{}, false
			}
			scope := saved.ModelChange
			if saved.Result.ID == "" || saved.Result.Thread != ownerSendRequestThread(board.AnswerRequest{Handle: scope.Lead}) || saved.Result.Recipient != scope.Lead {
				return board.AnswerResult{}, false
			}
			res := saved.Result
			res.Replayed = true
			return res, true
		},
		indeterminateText: "model change is indeterminate; inspect the team declaration and thread before retrying",
		expiredText:       "action id is older than the retention window; inspect the team declaration and thread before retrying",
		recover: func(store board.Store, q board.AnswerRequest, saved board.OwnerActionRecord, projection board.Model) (ownerActionPlan, bool) {
			if saved.ModelChange == nil {
				return ownerActionPlan{}, false
			}
			plan := modelMessagePlan(store.BaseRoot, q.Session, q.Handle, saved.ModelChange.Lead, q.CurrentModel, q.Model, q.ActionID)
			_, applied, err := inspectModelChange(store.BaseRoot, plan, q)
			if err != nil || !applied {
				return ownerActionPlan{}, false
			}
			records, recordErr := team.ReadAll(store.BaseRoot)
			plan.resume = true
			plan.teamUsable = recordErr == nil && teamSendRecordOpen(records, q.Session) && teamSendBinding(&projection, q.Session, plan.recipient)
			return plan, true
		},
		plan: func(store board.Store, q board.AnswerRequest, projection board.Model) (ownerActionPlan, string) {
			delivery, err := planOwnerModelChange(store.BaseRoot, projection, q)
			if err != nil {
				return ownerActionPlan{}, "coder, team lead, current model or declared model choices changed; refresh first"
			}
			plan := ownerActionPlan{root: delivery.root, session: delivery.session, recipient: delivery.recipient, thread: delivery.thread, argv: delivery.argv, stdin: delivery.body}
			records, recordErr := team.ReadAll(store.BaseRoot)
			plan.teamUsable = recordErr == nil && teamSendRecordOpen(records, q.Session) && teamSendBinding(&projection, q.Session, plan.recipient)
			return plan, ""
		},
		preReserve: func(_ context.Context, store board.Store, _ board.Model, _ board.Env, plan ownerActionPlan, q board.AnswerRequest) string {
			declarations := roster.For(plan.root, store.BaseRoot)
			if err := declarations.Err(); err != nil || !declarations.AnyPresent() || !declarations.Declares(q.Handle) {
				return "coder is not in the live roster"
			}
			if !declarations.Declares(plan.recipient) {
				return "team lead is not in the live roster"
			}
			if !liveTeamLeadMatches(plan.root, declarations, plan.recipient) || !plan.teamUsable {
				return "the team is closed or its lead changed"
			}
			_, applied, err := inspectModelChange(store.BaseRoot, plan, q)
			if err != nil {
				return err.Error()
			}
			if applied && !plan.resume {
				return "the seat's current model changed; refresh first"
			}
			return ""
		},
		reserve: func(store board.Store, q board.AnswerRequest, plan ownerActionPlan) (board.OwnerActionRecord, bool, error) {
			if plan.resume {
				return store.ResumeOwnerModelChange(q, plan.recipient)
			}
			return store.ReserveOwnerSend(q, plan.recipient)
		},
		execute: func(ctx context.Context, pinned board.Env, q board.AnswerRequest, plan ownerActionPlan, execCmd ownerCommandFunc) ownerActionOutcome {
			if err := recordModelChange(storeBaseRoot(plan), plan, q); err != nil {
				return ownerActionOutcome{state: board.OwnerActionRefused, terminal: true, commit: true,
					result: board.AnswerResult{ActionID: q.ActionID, Reason: "could not update the team model declaration: " + err.Error()}}
			}
			existing, found, err := findModelChangeMessage(plan, q.ActionID)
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

func ownerModelReplacementSpec() ownerActionSpec {
	spec := ownerModelChangeSpec()
	spec.validate = func(q board.AnswerRequest) string {
		if !board.ValidateModelChangeExecution(q) {
			return "invalid model replacement request"
		}
		return ""
	}
	spec.checkThread = nil
	spec.recover = nil // A pending replacement never signals or replaces blindly.
	spec.indeterminateText = "model replacement is indeterminate; inspect the seat and replacement journal before retrying"
	spec.expiredText = "action id is older than the retention window; inspect the seat and replacement journal before retrying"
	spec.replay = func(q board.AnswerRequest, saved board.OwnerActionRecord) (board.AnswerResult, bool) {
		if saved.State == board.OwnerActionRefused && saved.Terminal && saved.Result.Reason != "" {
			result := saved.Result
			result.Replayed = true
			return result, true
		}
		if saved.State != board.OwnerActionDone || !saved.Terminal || saved.Result.ID == "" || saved.Result.Recipient != q.Handle {
			return board.AnswerResult{}, false
		}
		result := saved.Result
		result.Replayed = true
		return result, true
	}
	spec.reserve = func(store board.Store, q board.AnswerRequest, plan ownerActionPlan) (board.OwnerActionRecord, bool, error) {
		request := q
		request.Payload = string(modelReplacementPayload(q))
		return store.ReserveOwnerAction(request, board.OwnerActionPending)
	}
	spec.execute = func(ctx context.Context, pinned board.Env, q board.AnswerRequest, plan ownerActionPlan, execCmd ownerCommandFunc) ownerActionOutcome {
		if execCmd == nil {
			execCmd = execPinnedOwnerAMQ
		}
		runner := pinned.Run.(execRunner)
		runner.amqEnv = slices.DeleteFunc(slices.Clone(runner.amqEnv), func(entry string) bool {
			key, _, _ := strings.Cut(entry, "=")
			if slices.Contains(sessionguard.AgentSessionMarkers(), key) {
				return true
			}
			switch key {
			case sessionpin.EnvRoot, sessionpin.EnvRootID, sessionpin.EnvBaseRoot, sessionpin.EnvBaseRootID, sessionpin.EnvSession, sessionpin.EnvMe:
				return true
			default:
				return false
			}
		})
		pinned.Run = runner
		raw, cmdErr := execCmd(ctx, pinned, pinned.Dir, plan.argv, nil)
		outcome := modelReplacementOutcome(q, raw, cmdErr)
		if outcome.state == board.OwnerActionDone && outcome.commit {
			recordPlan := plan
			recordPlan.resume = true // An identical target is already the desired team state.
			if err := recordModelChange(storeBaseRoot(plan), recordPlan, q); err != nil {
				return ownerActionOutcome{payload: modelReplacementPayload(q), result: board.AnswerResult{ActionID: q.ActionID,
					Indeterminate: true, Reason: "seat replacement succeeded but the team model declaration could not be updated: " + err.Error()}}
			}
		}
		return outcome
	}
	spec.interpret = func(q board.AnswerRequest, plan ownerActionPlan, raw []byte, cmdErr error) ownerActionOutcome {
		return modelReplacementOutcome(q, raw, cmdErr)
	}
	return spec
}

func modelReplacementPayload(q board.AnswerRequest) json.RawMessage {
	payload, _ := json.Marshal(board.OwnerModelReplacement{Operation: board.OwnerModelReplacementOperation,
		Session: q.Session, Handle: q.Handle, Model: q.Model, CurrentModel: q.CurrentModel})
	return payload
}

func modelReplacementOutcome(q board.AnswerRequest, raw []byte, cmdErr error) ownerActionOutcome {
	uncertain := func(reason string) ownerActionOutcome {
		return ownerActionOutcome{payload: modelReplacementPayload(q), result: board.AnswerResult{ActionID: q.ActionID, Indeterminate: true, Reason: reason}}
	}
	var replaced launch.SeatReplaceResult
	if err := json.Unmarshal(raw, &replaced); err != nil {
		if cmdErr != nil {
			return uncertain(cmdErr.Error())
		}
		return uncertain(err.Error())
	}
	if replaced.Schema != launch.SeatSchema || replaced.Operation != launch.SeatOpReplace || replaced.Session != q.Session || replaced.Handle != q.Handle || replaced.Model != q.Model {
		return uncertain("model replacement returned a different seat or model")
	}
	if replaced.ExitCode == 0 && cmdErr == nil {
		if replaced.Outcome != "replaced" || !replaced.DeclarationReplaced || replaced.SeatGeneration == "" || replaced.Target.ConversationDisposition != string(launch.DispositionResumed) {
			return uncertain("model replacement did not confirm the resumed model declaration")
		}
		return ownerActionOutcome{state: board.OwnerActionDone, terminal: true, commit: true, payload: modelReplacementPayload(q),
			result: board.AnswerResult{ActionID: q.ActionID, ID: replaced.SeatGeneration, Recipient: replaced.Handle}}
	}
	switch replaced.Reason {
	case launch.SeatStoppedNotReplacedReason:
		return uncertain("The seat stopped but the new model did not start. Run Change model again.")
	case "stop_timed_out":
		return uncertain("The seat stop timed out. Inspect the seat, then retry.")
	case "declaration_rollback_required":
		if replaced.Target.StopState == "stopped" {
			return uncertain("The seat stopped, but the model declaration needs manual repair. Inspect the launch declaration and seat before retrying.")
		}
	}
	for _, suffix := range []string{"_indeterminate", "_unconfirmed", "_partial"} {
		if strings.HasSuffix(replaced.Reason, suffix) {
			return uncertain(replaced.Reason)
		}
	}
	reason := replaced.Reason
	switch reason {
	case "stop_preconditions_unproven":
		reason = "This live seat cannot change model yet. Exit the seat, then retry."
	case "wake_retire_unsupported":
		reason = "This seat's wake is run by another program. Stop that wake, then retry."
	case "stop_unsupported_provider":
		reason = "This seat's program cannot be stopped from the board. Exit the seat, then retry."
	case "seat_live_or_unverified":
		reason = "This seat is still running. Exit the seat, then retry."
	default:
		if replaced.Remedy != nil && strings.TrimSpace(*replaced.Remedy) != "" {
			reason = strings.TrimSpace(*replaced.Remedy)
		}
	}
	if reason == "" && cmdErr != nil {
		reason = cmdErr.Error()
	}
	if reason == "" {
		return uncertain("model replacement returned no outcome")
	}
	return ownerActionOutcome{state: board.OwnerActionRefused, terminal: true, commit: true, payload: modelReplacementPayload(q),
		result: board.AnswerResult{ActionID: q.ActionID, Reason: reason}}
}

func storeBaseRoot(plan ownerActionPlan) string {
	if plan.session == "" {
		return plan.root
	}
	return filepath.Dir(plan.root)
}

// inspectModelChange checks the live team before the journal reservation.
// "applied" means the latest history entry already supplies this change, after
// which only an explicitly reserved pending retry may recover the notify step.
func inspectModelChange(base string, plan ownerActionPlan, q board.AnswerRequest) (team.Record, bool, error) {
	listing, err := team.ReadAll(base)
	if err != nil {
		return team.Record{}, false, err
	}
	for _, skipped := range listing.Skipped {
		if skipped.Name == q.Session+".json" {
			return team.Record{}, false, errors.New("the team record is unreadable")
		}
	}
	var record *team.Record
	for i := range listing.Teams {
		candidate := &listing.Teams[i]
		if candidate.Session != q.Session || candidate.State != "open" {
			continue
		}
		if record != nil {
			return team.Record{}, false, errors.New("the team declaration is ambiguous")
		}
		record = candidate
	}
	if record == nil || record.Lead.Handle != plan.recipient {
		return team.Record{}, false, errors.New("the team declaration or team lead changed")
	}
	for i := range record.Coders {
		seat := &record.Coders[i]
		if seat.Handle != q.Handle {
			continue
		}
		if len(seat.Models) > 0 && seat.Models[len(seat.Models)-1].Model == q.Model {
			return *record, true, nil
		}
		if seat.Model != q.CurrentModel || seat.Model == q.Model {
			return team.Record{}, false, errors.New("the seat's current model changed")
		}
		return *record, false, nil
	}
	return team.Record{}, false, errors.New("the coder is no longer declared by the team")
}

// recordModelChange is the only board writer of a seat's current model. The
// team package appends the event atomically and rejects unrelated changes.
func recordModelChange(base string, plan ownerActionPlan, q board.AnswerRequest) error {
	record, applied, err := inspectModelChange(base, plan, q)
	if err != nil {
		return err
	}
	if applied {
		if !plan.resume {
			return errors.New("the seat's model changed before its action was reserved")
		}
		return nil
	}
	for i := range record.Coders {
		if record.Coders[i].Handle == q.Handle {
			record.Coders[i].Model = q.Model
			// Zap gate: team.EnsureRecord mutates portable state.
			admission, err := zapgate.Admit(base)
			if err != nil {
				return err
			}
			defer admission.Release()
			return team.EnsureRecord(base, record)
		}
	}
	return errors.New("the coder is no longer declared by the team")
}

func findModelChangeMessage(plan ownerActionPlan, actionID string) (thread.Entry, bool, error) {
	return findOwnerActionQuestion(plan, actionID, "\nAMQ-Model-Change-ID: "+actionID+"\n")
}

func findOwnerActionQuestion(plan ownerActionPlan, actionID, marker string) (thread.Entry, bool, error) {
	scan, err := thread.CollectAll([]thread.ScanRoot{{Session: plan.session, Root: plan.root}}, time.Time{}, nil,
		func(_ string, err error) error { return err })
	if err != nil {
		return thread.Entry{}, false, err
	}
	var found thread.Entry
	for _, entry := range scan.Entries {
		if entry.Thread != plan.thread || entry.Kind != format.KindQuestion || entry.From != thread.HumanHandle || !slices.Equal(entry.To, []string{plan.recipient}) {
			continue
		}
		for _, occurrence := range entry.Occurrences {
			raw, err := fsq.ReadRegularNoFollowBounded(occurrence.Path, 1<<20)
			if err != nil {
				return thread.Entry{}, false, err
			}
			if !strings.Contains(string(raw), marker) {
				continue
			}
			if found.ID != "" && found.ID != entry.ID {
				return thread.Entry{}, false, errors.New("the action matches more than one question")
			}
			found = entry
		}
	}
	return found, found.ID != "", nil
}
