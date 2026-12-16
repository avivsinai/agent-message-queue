package main

import (
	"context"
	"encoding/json"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func ownerInstructionShowArgv(id string) []string {
	return []string{"amq", "instruction", "show", id, "--me", thread.HumanHandle, "--json"}
}

func submitOwnerInstructionAction(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, versionMatches func(context.Context) bool) board.AnswerResult {
	if q.Action == board.ActionInstructionDrop && !instruction.WithdrawnResolveWritesEnabled {
		return board.AnswerResult{ActionID: q.ActionID, Item: q.Item, Reason: instruction.WithdrawnResolveWritesDisabledMessage}
	}
	return runOwnerAction(ctx, store, env, state, q, ownerInstructionActionSpec(q.Action), versionMatches)
}

func ownerInstructionActionSpec(action string) ownerActionSpec {
	return ownerActionSpec{
		validate: func(q board.AnswerRequest) string {
			if q.Action != action || !board.ValidateInstructionAction(q) {
				return "invalid instruction action request"
			}
			return ""
		},
		checkThread: func(_ board.Store, _ board.AnswerRequest, saved board.OwnerActionRecord) string {
			if action == board.ActionInstructionAgain {
				return saved.Result.Thread
			}
			return ""
		},
		replay: func(q board.AnswerRequest, saved board.OwnerActionRecord) (board.AnswerResult, bool) {
			validState := saved.State == board.OwnerActionDone
			if !validState || !saved.Terminal || !saved.Result.OK || saved.Result.ID == "" ||
				saved.Result.Item != q.Item || saved.Result.Outcome != q.Action {
				return board.AnswerResult{}, false
			}
			result := saved.Result
			result.Replayed = true
			return result, true
		},
		indeterminateText: "instruction action is indeterminate; inspect the instruction or thread before retrying",
		expiredText:       "action id is older than the retention window; inspect the instruction or thread before a new action",
		plan: func(store board.Store, q board.AnswerRequest, projection board.Model) (ownerActionPlan, string) {
			plan := ownerActionPlan{root: store.BaseRoot}
			if !projection.InstructionsRead {
				return plan, "owner instructions are unavailable"
			}
			var selected *board.OwnerInstruction
			for i := range projection.Instructions {
				if projection.Instructions[i].ID != q.Item {
					continue
				}
				if selected != nil {
					return plan, "instruction is not unique in the current view"
				}
				selected = &projection.Instructions[i]
			}
			if selected == nil || selected.ErrorCode != "" || selected.State != instruction.StateOpen || selected.CurrentID != q.Expect {
				return plan, "update first: the instruction is not the selected current open row"
			}
			if action == board.ActionInstructionAgain {
				if selected.Assignee == "" || selected.Assignee == thread.HumanHandle || selected.Words == "" {
					return plan, "instruction has no agent assignee and exact words to send"
				}
				plan = ownerSendActionPlan(store.BaseRoot, "", selected.Assignee, "todo", selected.Words)
				plan.argv = append(plan.argv, "--refs", selected.ID)
				return plan, ""
			}
			state := instruction.StateDone
			if action == board.ActionInstructionDrop {
				state = instruction.StateWithdrawn
			}
			plan.argv = []string{"amq", "instruction", "resolve", q.Item, "--expected", q.Expect,
				"--state", state, "--me", thread.HumanHandle, "--json"}
			return plan, ""
		},
		preReserve: func(ctx context.Context, store board.Store, model board.Model, pinned board.Env, plan ownerActionPlan, q board.AnswerRequest) string {
			if action == board.ActionInstructionAgain {
				send := board.AnswerRequest{Action: board.ActionSendHandle, Handle: plan.recipient, Kind: "todo", Text: plan.stdin}
				if reason := ownerSendSpec().preReserve(ctx, store, model, pinned, plan, send); reason != "" {
					return reason
				}
			}
			raw, err := execPinnedOwnerAMQ(ctx, pinned, pinned.Dir, ownerInstructionShowArgv(q.Item), nil)
			var report map[string]json.RawMessage
			var record instruction.Record
			var lifecycle instruction.Lifecycle
			valid := err == nil && json.Unmarshal(raw, &report) == nil &&
				json.Unmarshal(report["record"], &record) == nil && json.Unmarshal(report["lifecycle"], &lifecycle) == nil
			if !valid || record.MessageID != q.Item || lifecycle.State != instruction.StateOpen || lifecycle.CurrentID != q.Expect ||
				action == board.ActionInstructionAgain && (lifecycle.Assignee != plan.recipient || record.Words != plan.stdin) {
				return "instruction changed or is unavailable; refresh before acting"
			}
			return ""
		},
		execute: func(ctx context.Context, pinned board.Env, q board.AnswerRequest, plan ownerActionPlan, execCmd ownerCommandFunc) ownerActionOutcome {
			if action != board.ActionInstructionAgain {
				if execCmd == nil {
					execCmd = execPinnedOwnerAMQ
				}
				raw, err := execCmd(ctx, pinned, pinned.Dir, plan.argv, nil)
				return ownerInstructionActionOutcome(q, action, raw, err)
			}
			outcome := executeOwnerMessage(ctx, pinned, q, plan, execCmd)
			outcome.result.Item = q.Item
			outcome.result.Outcome = q.Action
			outcome.result.OK = outcome.commit && outcome.result.ID != ""
			outcome.state = board.OwnerActionDone
			outcome.terminal = true
			return outcome
		},
		interpret: func(q board.AnswerRequest, _ ownerActionPlan, raw []byte, cmdErr error) ownerActionOutcome {
			return ownerInstructionActionOutcome(q, action, raw, cmdErr)
		},
	}
}

func ownerInstructionActionOutcome(q board.AnswerRequest, action string, raw []byte, cmdErr error) ownerActionOutcome {
	var report map[string]json.RawMessage
	var actionID string
	var record instruction.Record
	var lifecycle instruction.Lifecycle
	wantState := instruction.StateDone
	if action == board.ActionInstructionDrop {
		wantState = instruction.StateWithdrawn
	}
	valid := json.Unmarshal(raw, &report) == nil && json.Unmarshal(report["action_id"], &actionID) == nil &&
		json.Unmarshal(report["record"], &record) == nil && json.Unmarshal(report["lifecycle"], &lifecycle) == nil
	if cmdErr == nil && valid && actionID != "" && record.MessageID == q.Item &&
		lifecycle.State == wantState && lifecycle.CurrentID == actionID && lifecycle.ResolutionID == actionID {
		return ownerActionOutcome{result: board.AnswerResult{ActionID: q.ActionID, ID: actionID, Item: q.Item, Outcome: action, OK: true},
			state: board.OwnerActionDone, terminal: true, commit: true}
	}
	reason := "instruction action is indeterminate; inspect the instruction before retrying"
	if cmdErr != nil {
		reason += ": " + cmdErr.Error()
	}
	return ownerActionOutcome{result: board.AnswerResult{ActionID: q.ActionID, Item: q.Item, Reason: reason, Indeterminate: true}}
}
