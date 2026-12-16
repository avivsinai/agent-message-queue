package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func ownerInstructionRefusal(q board.AnswerRequest, reason string) string {
	return fmt.Sprintf("instruction accept instruction_id=%s deviation_id=%s channel=%s refusal=%s",
		q.Item, q.Expect, instruction.ChannelOwnerTerminal, reason)
}

func ownerInstructionAcceptedResult(q board.AnswerRequest, acceptedID string) board.AnswerResult {
	return board.AnswerResult{ActionID: q.ActionID, Item: q.Item, ID: acceptedID, DeviationID: q.Expect,
		Channel: instruction.ChannelOwnerTerminal, Outcome: q.Action, OK: true}
}

func ownerInstructionAcceptArgv(q board.AnswerRequest) []string {
	return []string{"amq", "instruction", "accept", q.Item, "--expected", q.Expect, "--me", thread.HumanHandle, "--json"}
}

func ownerInstructionShowArgv(id string) []string {
	return []string{"amq", "instruction", "show", id, "--me", thread.HumanHandle, "--json"}
}

func submitOwnerInstructionAccept(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, versionMatches func(context.Context) bool) board.AnswerResult {
	if !instruction.AcceptWritesEnabled {
		return board.AnswerResult{ActionID: q.ActionID, Item: q.Item, DeviationID: q.Expect,
			Channel: instruction.ChannelOwnerTerminal, Reason: instruction.AcceptWritesDisabledMessage}
	}
	return runOwnerAction(ctx, store, env, state, q, ownerInstructionActionSpec(q.Action), versionMatches)
}

func submitOwnerInstructionAction(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, versionMatches func(context.Context) bool) board.AnswerResult {
	if q.Action == board.ActionInstructionDrop && !instruction.WithdrawnResolveWritesEnabled {
		return board.AnswerResult{ActionID: q.ActionID, Item: q.Item, Reason: instruction.WithdrawnResolveWritesDisabledMessage}
	}
	return runOwnerAction(ctx, store, env, state, q, ownerInstructionActionSpec(q.Action), versionMatches)
}

func ownerInstructionAcceptSpec() ownerActionSpec {
	return ownerInstructionActionSpec(board.ActionInstructionAccept)
}

func ownerInstructionActionSpec(action string) ownerActionSpec {
	indeterminate := "instruction action is indeterminate; inspect the instruction or thread before retrying"
	expired := "action id is older than the retention window; inspect the instruction or thread before a new action"
	if action == board.ActionInstructionAccept {
		indeterminate = "acceptance is indeterminate; inspect owner instructions before retrying"
		expired = "action id is older than the retention window; inspect owner instructions before a new acceptance"
	}
	return ownerActionSpec{
		validate: func(q board.AnswerRequest) string {
			if action == board.ActionInstructionAccept {
				if q.Action != action || !board.ValidateInstructionAccept(q) {
					return "invalid instruction accept request"
				}
				return ""
			}
			if q.Action != action || !board.ValidateInstructionAction(q) {
				return "invalid instruction action request"
			}
			return ""
		},
		checkThread: func(_ board.Store, _ board.AnswerRequest, saved board.OwnerActionRecord) string {
			if action == board.ActionInstructionAccept {
				return instruction.CaptureThread
			}
			if action == board.ActionInstructionAgain {
				return saved.Result.Thread
			}
			return ""
		},
		replay: func(q board.AnswerRequest, saved board.OwnerActionRecord) (board.AnswerResult, bool) {
			if action == board.ActionInstructionAccept {
				done := saved.State == board.OwnerActionDone && saved.Result.OK && saved.Result.ID != ""
				refused := saved.State == board.OwnerActionRefused && !saved.Result.OK && saved.Result.Reason != ""
				if !done && !refused || !saved.Terminal || saved.Result.Item != q.Item || saved.Result.DeviationID != q.Expect {
					return board.AnswerResult{}, false
				}
			} else if saved.State != board.OwnerActionDone || !saved.Terminal || !saved.Result.OK || saved.Result.ID == "" ||
				saved.Result.Item != q.Item || saved.Result.Outcome != q.Action {
				return board.AnswerResult{}, false
			}
			result := saved.Result
			result.Replayed = true
			return result, true
		},
		indeterminateText: indeterminate,
		expiredText:       expired,
		plan: func(store board.Store, q board.AnswerRequest, projection board.Model) (ownerActionPlan, string) {
			plan := ownerActionPlan{root: store.BaseRoot}
			if action == board.ActionInstructionAccept {
				plan.thread = instruction.CaptureThread
				plan.argv = ownerInstructionAcceptArgv(q)
			}
			if !projection.InstructionsRead {
				if action == board.ActionInstructionAccept {
					return plan, ownerInstructionRefusal(q, "owner_instructions_unavailable")
				}
				return plan, "owner instructions are unavailable"
			}
			var selected *board.OwnerInstruction
			for i := range projection.Instructions {
				if projection.Instructions[i].ID != q.Item {
					continue
				}
				if selected != nil {
					if action == board.ActionInstructionAccept {
						return plan, ownerInstructionRefusal(q, "duplicate_instruction")
					}
					return plan, "instruction is not unique in the current view"
				}
				selected = &projection.Instructions[i]
			}
			if action == board.ActionInstructionAccept {
				switch {
				case selected == nil:
					return plan, ownerInstructionRefusal(q, "not_in_current_view")
				case selected.ErrorCode != "":
					return plan, ownerInstructionRefusal(q, "conflicted_history")
				case selected.AcceptedID != "":
					return plan, ownerInstructionRefusal(q, "repeat_accept") + " accepted_id=" + selected.AcceptedID
				case selected.State != instruction.StateDeviated:
					return plan, ownerInstructionRefusal(q, "not_deviated")
				case selected.CurrentID != q.Expect:
					return plan, ownerInstructionRefusal(q, "stale_expected_id")
				}
				return plan, ""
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
		recover: func(store board.Store, q board.AnswerRequest, _ board.OwnerActionRecord, _ board.Model) (ownerActionPlan, bool) {
			if action != board.ActionInstructionAccept {
				return ownerActionPlan{}, false
			}
			return ownerActionPlan{root: store.BaseRoot, thread: instruction.CaptureThread,
				argv: ownerInstructionAcceptArgv(q), resume: true}, true
		},
		reserve: func(store board.Store, q board.AnswerRequest, plan ownerActionPlan) (board.OwnerActionRecord, bool, error) {
			if action == board.ActionInstructionAccept && plan.resume {
				saved, found, err := store.LookupOwnerAction(q)
				if err != nil || !found || saved.State != board.OwnerActionPending {
					return saved, false, board.ErrOwnerActionConflict
				}
				return saved, false, nil
			}
			return store.ReserveOwnerAction(q, board.OwnerActionPending)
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
			if action == board.ActionInstructionAccept {
				switch {
				case !valid || record.MessageID != q.Item:
					return ownerInstructionRefusal(q, "owner_instructions_unavailable")
				case lifecycle.AcceptedID != "":
					return ownerInstructionRefusal(q, "repeat_accept") + " accepted_id=" + lifecycle.AcceptedID
				case lifecycle.State != instruction.StateDeviated:
					return ownerInstructionRefusal(q, "not_deviated")
				case lifecycle.CurrentID != q.Expect || lifecycle.ResolutionID != q.Expect:
					return ownerInstructionRefusal(q, "stale_expected_id")
				}
				return ""
			}
			if !valid || record.MessageID != q.Item || lifecycle.State != instruction.StateOpen || lifecycle.CurrentID != q.Expect ||
				action == board.ActionInstructionAgain && (lifecycle.Assignee != plan.recipient || record.Words != plan.stdin) {
				return "instruction changed or is unavailable; refresh before acting"
			}
			return ""
		},
		execute: func(ctx context.Context, pinned board.Env, q board.AnswerRequest, plan ownerActionPlan, execCmd ownerCommandFunc) ownerActionOutcome {
			if action == board.ActionInstructionAgain {
				outcome := executeOwnerMessage(ctx, pinned, q, plan, execCmd)
				outcome.result.Item = q.Item
				outcome.result.Outcome = q.Action
				outcome.result.OK = outcome.commit && outcome.result.ID != ""
				outcome.state = board.OwnerActionDone
				outcome.terminal = true
				return outcome
			}
			if execCmd == nil {
				execCmd = execPinnedOwnerAMQ
			}
			if action == board.ActionInstructionAccept {
				if plan.resume {
					raw, err := execCmd(ctx, pinned, pinned.Dir, ownerInstructionShowArgv(q.Item), nil)
					var report map[string]json.RawMessage
					var record instruction.Record
					var lifecycle instruction.Lifecycle
					valid := err == nil && json.Unmarshal(raw, &report) == nil &&
						json.Unmarshal(report["record"], &record) == nil && json.Unmarshal(report["lifecycle"], &lifecycle) == nil
					if valid && record.MessageID == q.Item && lifecycle.State == instruction.StateDeviated &&
						lifecycle.ResolutionID == q.Expect && lifecycle.AcceptedID != "" {
						return ownerActionOutcome{result: ownerInstructionAcceptedResult(q, lifecycle.AcceptedID), state: board.OwnerActionDone, terminal: true, commit: true}
					}
					return ownerActionOutcome{result: board.AnswerResult{ActionID: q.ActionID, Reason: "acceptance is indeterminate; inspect owner instructions before retrying", Indeterminate: true}}
				}
				raw, err := execCmd(ctx, pinned, pinned.Dir, plan.argv, nil)
				return interpretOwnerInstructionAccept(q, raw, err)
			}
			raw, err := execCmd(ctx, pinned, pinned.Dir, plan.argv, nil)
			return ownerInstructionActionOutcome(q, action, raw, err)
		},
		interpret: func(q board.AnswerRequest, _ ownerActionPlan, raw []byte, cmdErr error) ownerActionOutcome {
			if action == board.ActionInstructionAccept {
				return interpretOwnerInstructionAccept(q, raw, cmdErr)
			}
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

func interpretOwnerInstructionAccept(q board.AnswerRequest, raw []byte, cmdErr error) ownerActionOutcome {
	var report map[string]json.RawMessage
	var actionID, operation, instructionID, channel string
	var record instruction.Record
	var lifecycle instruction.Lifecycle
	valid := json.Unmarshal(raw, &report) == nil && json.Unmarshal(report["action_id"], &actionID) == nil &&
		json.Unmarshal(report["operation"], &operation) == nil && json.Unmarshal(report["instruction_id"], &instructionID) == nil &&
		json.Unmarshal(report["channel"], &channel) == nil && json.Unmarshal(report["record"], &record) == nil &&
		json.Unmarshal(report["lifecycle"], &lifecycle) == nil
	if cmdErr == nil && valid && actionID != "" && operation == instruction.ActionAccept && instructionID == q.Item &&
		channel == instruction.ChannelOwnerTerminal && record.MessageID == q.Item && lifecycle.State == instruction.StateDeviated &&
		lifecycle.ResolutionID == q.Expect && lifecycle.AcceptedID == actionID {
		return ownerActionOutcome{result: ownerInstructionAcceptedResult(q, actionID), state: board.OwnerActionDone, terminal: true, commit: true}
	}
	if reason := instructionAcceptCLIRefusal(cmdErr); reason != "" {
		log.Printf("amq-board: instruction-accept action=%s reason=%s diagnostic=%q", q.ActionID, reason, cmdErr)
		return ownerActionOutcome{
			result: board.AnswerResult{ActionID: q.ActionID, Item: q.Item, DeviationID: q.Expect, Channel: instruction.ChannelOwnerTerminal,
				Outcome: q.Action, Reason: ownerInstructionRefusal(q, reason)},
			state: board.OwnerActionRefused, terminal: true, commit: true,
		}
	}
	return ownerActionOutcome{result: board.AnswerResult{ActionID: q.ActionID, Reason: "acceptance is indeterminate; inspect owner instructions before retrying", Indeterminate: true}}
}

func instructionAcceptCLIRefusal(cmdErr error) string {
	if cmdErr == nil {
		return ""
	}
	for _, reason := range []string{"stale_expected_id", "repeat_accept", "not_deviated", "agent_channel"} {
		if strings.Contains(cmdErr.Error(), "refusal="+reason) {
			return reason
		}
	}
	switch exitcode.GetExitCode(cmdErr) {
	case exitcode.ExitUsage, exitcode.ExitNotFound, exitcode.ExitContextMismatch, exitcode.ExitActionRequired:
		return "cli_refusal"
	default:
		return ""
	}
}
