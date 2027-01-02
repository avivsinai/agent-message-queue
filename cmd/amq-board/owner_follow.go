package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type ownerFollowEndJournal struct {
	FollowID  string `json:"follow_id"`
	Stop      bool   `json:"stop,omitempty"`
	Thread    string `json:"thread"`
	Recipient string `json:"recipient"`
	Session   string `json:"session,omitempty"`
	ResultID  string `json:"result_id,omitempty"`
}

func ownerFollowEndJournalPayload(q board.AnswerRequest, plan ownerActionPlan) json.RawMessage {
	request, _ := board.DecodeOwnerFollowEnd(q)
	raw, _ := json.Marshal(ownerFollowEndJournal{FollowID: request.FollowID, Stop: request.Stop, Thread: plan.thread, Recipient: plan.recipient, Session: plan.followSession, ResultID: plan.followResult})
	return raw
}

func decodeOwnerFollowEndJournal(q board.AnswerRequest, raw json.RawMessage) (ownerFollowEndJournal, bool) {
	request, ok := board.DecodeOwnerFollowEnd(q)
	var saved ownerFollowEndJournal
	if !ok || json.Unmarshal(raw, &saved) != nil || saved.FollowID != request.FollowID || saved.Stop != request.Stop ||
		saved.Thread == "" || saved.Recipient == "" || !saved.Stop && saved.ResultID == "" || saved.Stop && saved.ResultID != "" {
		return ownerFollowEndJournal{}, false
	}
	if saved.Recipient != thread.HumanHandle && fsq.ValidateHandle(saved.Recipient) != nil || saved.Session != "" && fsq.ValidateHandle(saved.Session) != nil {
		return ownerFollowEndJournal{}, false
	}
	return saved, true
}

func ownerFollowByID(model board.Model, id string) (board.OwnerFollow, bool) {
	for _, follow := range model.Inbox.Follows {
		if follow.ID == id {
			return follow, true
		}
	}
	return board.OwnerFollow{}, false
}

func ownerFollowEndPlan(store board.Store, q board.AnswerRequest, model board.Model) (ownerActionPlan, string) {
	request, _ := board.DecodeOwnerFollowEnd(q)
	plan := ownerActionPlan{root: store.BaseRoot}
	plan.argv = []string{"amq", "owner", "unfollow", request.FollowID}
	if request.Stop {
		plan.argv = append(plan.argv, "--stop")
	}
	plan.argv = append(plan.argv, "--me", thread.HumanHandle, "--json")
	follow, ok := ownerFollowByID(model, request.FollowID)
	if !ok || follow.State == "ended" {
		return plan, "follow is no longer active"
	}
	if follow.Session != "" {
		if fsq.ValidateHandle(follow.Session) != nil {
			return plan, "follow writer session is not valid"
		}
		plan.followSession = follow.Session
	}
	if follow.Kind != "request" && follow.Kind != "subject" {
		return plan, "follow kind is not supported"
	}
	if !request.Stop && (follow.State != "result" || follow.ResultID == "") {
		return plan, "follow has no proved result; use Stop to end it without one"
	}
	if !request.Stop {
		plan.followResult = follow.ResultID
	}
	if _, ok := board.ShowThread(store.BaseRoot, "", follow.Thread); !ok {
		return plan, "follow thread is not valid"
	}
	plan.thread = follow.Thread
	plan.recipient = thread.HumanHandle
	if follow.Kind == "subject" {
		if fsq.ValidateHandle(follow.Writer) != nil {
			return plan, "follow writer is not valid"
		}
		plan.recipient = follow.Writer
	}
	return plan, ""
}

func ownerFollowEndSpec() ownerActionSpec {
	return ownerActionSpec{
		validate: func(q board.AnswerRequest) string {
			if _, ok := board.DecodeOwnerFollowEnd(q); !ok {
				return "invalid follow end request"
			}
			return ""
		},
		checkThread: func(_ board.Store, q board.AnswerRequest, saved board.OwnerActionRecord) string {
			if journal, ok := decodeOwnerFollowEndJournal(q, saved.Payload); ok {
				return journal.Thread
			}
			return saved.Result.Thread
		},
		replay: func(q board.AnswerRequest, saved board.OwnerActionRecord) (board.AnswerResult, bool) {
			journal, ok := decodeOwnerFollowEndJournal(q, saved.Payload)
			if !ok || saved.State != board.OwnerSendSent || saved.Result.ID == "" ||
				saved.Result.Thread != journal.Thread || saved.Result.Recipient != journal.Recipient || saved.Result.Session != journal.Session {
				return board.AnswerResult{}, false
			}
			result := saved.Result
			result.Replayed = true
			return result, true
		},
		indeterminateText: "follow end is indeterminate; inspect the follow thread before retrying",
		expiredText:       "action id is older than the retention window; inspect the follow thread before a new end",
		plan:              ownerFollowEndPlan,
		preReserve: func(_ context.Context, _ board.Store, model board.Model, _ board.Env, plan ownerActionPlan, q board.AnswerRequest) string {
			request, _ := board.DecodeOwnerFollowEnd(q)
			follow, ok := ownerFollowByID(model, request.FollowID)
			if !ok {
				// Recovery of a reserved command stays idempotent when the first
				// command already ended the follow. A new request never reaches
				// this check without an active follow in ownerFollowEndPlan.
				return ""
			}
			if follow.Thread != plan.thread {
				return "follow thread changed; reload before ending it"
			}
			recipient := thread.HumanHandle
			if follow.Kind == "subject" {
				recipient = follow.Writer
			}
			if recipient != plan.recipient {
				return "follow recipient changed; reload before ending it"
			}
			if !request.Stop && (follow.State != "result" || follow.ResultID == "") {
				return "follow no longer has a proved result; reload before ending it"
			}
			if !request.Stop && follow.ResultID != plan.followResult {
				return "follow result changed; reload before ending it"
			}
			return ""
		},
		reserve: func(store board.Store, q board.AnswerRequest, plan ownerActionPlan) (board.OwnerActionRecord, bool, error) {
			record, found, err := store.ReserveOwnerAction(q, board.OwnerActionPending)
			if err != nil {
				return record, found, err
			}
			payload := ownerFollowEndJournalPayload(q, plan)
			if found {
				saved, savedOK := decodeOwnerFollowEndJournal(q, record.Payload)
				planned, plannedOK := decodeOwnerFollowEndJournal(q, payload)
				if record.State == board.OwnerActionPending && savedOK && plannedOK && saved == planned {
					return record, false, nil
				}
				return record, true, nil
			}
			if err := store.CommitOwnerAction(q, board.OwnerActionPending, board.OwnerActionPending, board.AnswerResult{ActionID: q.ActionID}, payload, false); err != nil {
				return record, false, err
			}
			record.Payload = payload
			return record, false, nil
		},
		recover: func(store board.Store, q board.AnswerRequest, saved board.OwnerActionRecord, _ board.Model) (ownerActionPlan, bool) {
			journal, ok := decodeOwnerFollowEndJournal(q, saved.Payload)
			if !ok {
				return ownerActionPlan{}, false
			}
			if _, ok := board.ShowThread(store.BaseRoot, "", journal.Thread); !ok {
				return ownerActionPlan{}, false
			}
			plan := ownerActionPlan{root: store.BaseRoot, followSession: journal.Session, followResult: journal.ResultID, thread: journal.Thread, recipient: journal.Recipient}
			plan.argv = []string{"amq", "owner", "unfollow", journal.FollowID}
			if journal.Stop {
				plan.argv = append(plan.argv, "--stop")
			}
			plan.argv = append(plan.argv, "--me", thread.HumanHandle, "--json")
			return plan, true
		},
		interpret: func(q board.AnswerRequest, plan ownerActionPlan, raw []byte, commandErr error) ownerActionOutcome {
			outcome := ownerActionOutcome{payload: ownerFollowEndJournalPayload(q, plan)}
			var report struct {
				ID     string
				Thread string
				To     []string
				Outbox struct{ Written bool }
			}
			if commandErr == nil && json.Unmarshal(raw, &report) == nil && report.ID != "" &&
				report.Thread == plan.thread && report.Outbox.Written && slices.Equal(report.To, []string{plan.recipient}) {
				outcome.result = board.AnswerResult{ActionID: q.ActionID, ID: report.ID, Thread: report.Thread, Recipient: report.To[0], Session: plan.followSession}
				outcome.state, outcome.commit = board.OwnerSendSent, true
				return outcome
			}
			var ended thread.Follow
			if commandErr == nil && json.Unmarshal(raw, &ended) == nil && ended.Record.ID != "" &&
				ended.State == thread.FollowEnded && ended.Record.Thread == plan.thread && ended.End != nil &&
				ended.End.ID != "" && ended.End.From == thread.HumanHandle && slices.Equal(ended.End.To, []string{plan.recipient}) {
				object, _ := ended.End.Context["follow"].(map[string]any)
				endID, _ := object["end"].(string)
				resultID, _ := object["result"].(string)
				request, _ := board.DecodeOwnerFollowEnd(q)
				resultMatches := request.Stop && resultID == "" || !request.Stop && resultID != "" && resultID == plan.followResult
				if ended.Record.ID == request.FollowID && endID == request.FollowID && resultMatches {
					outcome.result = board.AnswerResult{ActionID: q.ActionID, ID: ended.End.ID, Thread: plan.thread, Recipient: plan.recipient, Session: plan.followSession}
					outcome.state, outcome.commit = board.OwnerSendSent, true
					return outcome
				}
			}
			reason := "follow end is indeterminate; inspect the follow thread before retrying"
			if commandErr != nil {
				reason += fmt.Sprintf(": %v", commandErr)
			}
			outcome.result = board.AnswerResult{ActionID: q.ActionID, Reason: reason, Indeterminate: true}
			return outcome
		},
	}
}
