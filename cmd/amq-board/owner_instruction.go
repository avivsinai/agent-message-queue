package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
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
		Channel: instruction.ChannelOwnerTerminal, Outcome: "accepted", OK: true}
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
	return runOwnerAction(ctx, store, env, state, q, ownerInstructionAcceptSpec(), versionMatches)
}

func ownerInstructionAcceptSpec() ownerActionSpec {
	return ownerActionSpec{
		validate: func(q board.AnswerRequest) string {
			if q.Action != board.ActionInstructionAccept || !board.ValidateInstructionAccept(q) {
				return "invalid instruction accept request"
			}
			return ""
		},
		checkThread: func(_ board.Store, _ board.AnswerRequest, _ board.OwnerActionRecord) string {
			return instruction.CaptureThread
		},
		replay: func(q board.AnswerRequest, saved board.OwnerActionRecord) (board.AnswerResult, bool) {
			done := saved.State == board.OwnerActionDone && saved.Result.OK && saved.Result.ID != ""
			refused := saved.State == board.OwnerActionRefused && !saved.Result.OK && saved.Result.Reason != ""
			if !done && !refused || !saved.Terminal || saved.Result.Item != q.Item || saved.Result.DeviationID != q.Expect {
				return board.AnswerResult{}, false
			}
			result := saved.Result
			result.Replayed = true
			return result, true
		},
		indeterminateText: "acceptance is indeterminate; inspect owner instructions before retrying",
		expiredText:       "action id is older than the retention window; inspect owner instructions before a new acceptance",
		plan: func(store board.Store, q board.AnswerRequest, projection board.Model) (ownerActionPlan, string) {
			plan := ownerActionPlan{root: filepath.Join(store.BaseRoot, q.Session), thread: instruction.CaptureThread, argv: ownerInstructionAcceptArgv(q)}
			if !projection.InstructionsRead {
				return plan, ownerInstructionRefusal(q, "owner_instructions_unavailable")
			}
			var selected *board.OwnerInstruction
			for i := range projection.Instructions {
				if projection.Instructions[i].ID != q.Item {
					continue
				}
				if selected != nil {
					return plan, ownerInstructionRefusal(q, "duplicate_instruction")
				}
				selected = &projection.Instructions[i]
			}
			if selected == nil {
				return plan, ownerInstructionRefusal(q, "not_in_current_view")
			}
			if selected.ErrorCode != "" {
				return plan, ownerInstructionRefusal(q, "conflicted_history")
			}
			if selected.AcceptedID != "" {
				return plan, ownerInstructionRefusal(q, "repeat_accept") + " accepted_id=" + selected.AcceptedID
			}
			if selected.State != instruction.StateDeviated {
				return plan, ownerInstructionRefusal(q, "not_deviated")
			}
			if selected.CurrentID != q.Expect {
				return plan, ownerInstructionRefusal(q, "stale_expected_id")
			}
			return plan, ""
		},
		recover: func(store board.Store, q board.AnswerRequest, _ board.OwnerActionRecord, _ board.Model) (ownerActionPlan, bool) {
			return ownerActionPlan{root: filepath.Join(store.BaseRoot, q.Session), thread: instruction.CaptureThread,
				argv: ownerInstructionAcceptArgv(q), resume: true}, true
		},
		reserve: func(store board.Store, q board.AnswerRequest, plan ownerActionPlan) (board.OwnerActionRecord, bool, error) {
			if !plan.resume {
				return store.ReserveOwnerAction(q, board.OwnerActionPending)
			}
			saved, found, err := store.LookupOwnerAction(q)
			if err != nil || !found || saved.State != board.OwnerActionPending {
				return saved, false, board.ErrOwnerActionConflict
			}
			return saved, false, nil
		},
		execute: func(ctx context.Context, pinned board.Env, q board.AnswerRequest, plan ownerActionPlan, execCmd ownerCommandFunc) ownerActionOutcome {
			if execCmd == nil {
				execCmd = execPinnedOwnerAMQ
			}
			if plan.resume {
				raw, err := execCmd(ctx, pinned, pinned.Dir, ownerInstructionShowArgv(q.Item), nil)
				var report struct {
					Record    instruction.Record    `json:"record"`
					Lifecycle instruction.Lifecycle `json:"lifecycle"`
				}
				if err == nil && json.Unmarshal(raw, &report) == nil && report.Record.MessageID == q.Item &&
					report.Lifecycle.State == instruction.StateDeviated && report.Lifecycle.ResolutionID == q.Expect && report.Lifecycle.AcceptedID != "" {
					return ownerActionOutcome{result: ownerInstructionAcceptedResult(q, report.Lifecycle.AcceptedID), state: board.OwnerActionDone, terminal: true, commit: true}
				}
				return ownerActionOutcome{result: board.AnswerResult{ActionID: q.ActionID, Reason: "acceptance is indeterminate; inspect owner instructions before retrying", Indeterminate: true}}
			}
			raw, err := execCmd(ctx, pinned, pinned.Dir, plan.argv, nil)
			return interpretOwnerInstructionAccept(q, raw, err)
		},
	}
}

func interpretOwnerInstructionAccept(q board.AnswerRequest, raw []byte, cmdErr error) ownerActionOutcome {
	var report struct {
		ActionID      string                `json:"action_id"`
		Operation     string                `json:"operation"`
		InstructionID string                `json:"instruction_id"`
		Channel       string                `json:"channel"`
		Record        instruction.Record    `json:"record"`
		Lifecycle     instruction.Lifecycle `json:"lifecycle"`
	}
	if cmdErr == nil && json.Unmarshal(raw, &report) == nil && report.ActionID != "" &&
		report.Operation == instruction.ActionAccept && report.InstructionID == q.Item && report.Channel == instruction.ChannelOwnerTerminal &&
		report.Record.MessageID == q.Item && report.Lifecycle.State == instruction.StateDeviated &&
		report.Lifecycle.ResolutionID == q.Expect && report.Lifecycle.AcceptedID == report.ActionID {
		return ownerActionOutcome{result: ownerInstructionAcceptedResult(q, report.ActionID), state: board.OwnerActionDone, terminal: true, commit: true}
	}
	if reason := instructionAcceptCLIRefusal(cmdErr); reason != "" {
		log.Printf("amq-board: instruction-accept action=%s reason=%s diagnostic=%q", q.ActionID, reason, cmdErr)
		return ownerActionOutcome{
			result: board.AnswerResult{ActionID: q.ActionID, Item: q.Item, DeviationID: q.Expect,
				Channel: instruction.ChannelOwnerTerminal, Reason: ownerInstructionRefusal(q, reason)},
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
