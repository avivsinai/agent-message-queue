package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func ownerSendThreadCommand(root, threadID string) string {
	action, _ := board.ShowThread(root, threadID)
	return action.Command
}

func ownerSendRequestThread(q board.AnswerRequest) string {
	participants := []string{q.Handle, thread.HumanHandle}
	slices.Sort(participants)
	return "p2p/" + participants[0] + "__" + participants[1]
}

func ownerSendActionPlan(root, session, handle, kind, body string) ownerActionPlan {
	plan := ownerActionPlan{root: filepath.Clean(root), session: session, thread: ownerSendRequestThread(board.AnswerRequest{Handle: handle}), stdin: body}
	plan.argv = []string{"amq", "send"}
	if session != "" {
		plan.argv = append(plan.argv, "--root", plan.root, "--session", session)
	}
	plan.argv = append(plan.argv, "--me", thread.HumanHandle, "--to", handle, "--kind", kind, "--body", "-", "--json")
	if session != "" {
		// Keep the direct thread used by the Team conversation evidence.
		plan.argv = append(plan.argv, "--thread", plan.thread)
	}
	return plan
}

func ownerSendReplay(q board.AnswerRequest, saved board.OwnerActionRecord) (board.AnswerResult, bool) {
	if saved.State != board.OwnerSendSent || saved.Result.ID == "" || saved.Result.Recipient != q.Handle || saved.Result.Thread == "" {
		return board.AnswerResult{}, false
	}
	res := saved.Result
	res.Replayed = true
	return res, true
}

func submitOwnerSend(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, versionMatches func(context.Context) bool) board.AnswerResult {
	return runOwnerAction(ctx, store, env, state, q, ownerSendSpec(), versionMatches)
}

func executeOwnerMessage(ctx context.Context, pinned board.Env, q board.AnswerRequest, plan ownerActionPlan, execCmd ownerCommandFunc) ownerActionOutcome {
	var outcome ownerActionOutcome
	if execCmd == nil {
		var sent board.AnswerResult
		if len(q.Context) != 0 {
			sent = deliverOwnerMessagePlan(ctx, pinned, q, plan, execPinnedOwnerAMQ)
		} else {
			sent = deliverOwnerMessage(ctx, pinned, plan.root, plan.session, q.Handle, q.Kind, q.Text)
		}
		outcome = ownerActionOutcome{result: sent, state: board.OwnerSendSent, commit: sent.ID != ""}
	} else {
		raw, sendErr := execCmd(ctx, pinned, pinned.Dir, plan.argv, strings.NewReader(plan.stdin))
		outcome = ownerSendSpec().interpret(q, plan, raw, sendErr)
	}
	outcome.result.ActionID = q.ActionID
	return outcome
}

// deliverOwnerMessage only dispatches a message through the existing pinned
// AMQ CLI. The caller resolves env to the authenticated, server-selected
// childRoot before checking its real roster. A caller-owned action journal can
// use this stage without reserving a nested send.handle action. Any nonempty
// Reason means delivery failed or is indeterminate and must not be retried.
func deliverOwnerMessage(ctx context.Context, env board.Env, childRoot, session, handle, kind, body string) board.AnswerResult {
	return deliverOwnerMessageWithExec(ctx, env, childRoot, session, handle, kind, body, execPinnedOwnerAMQ)
}

// The caller's action journal owns replay. A command failure after dispatch
// remains indeterminate; this helper never reserves or retries a delivery.
func deliverOwnerMessageWithExec(ctx context.Context, env board.Env, childRoot, session, handle, kind, body string, execCmd ownerCommandFunc) board.AnswerResult {
	q := board.AnswerRequest{Action: board.ActionSendHandle, Session: session, Handle: handle, Kind: kind, Text: body}
	plan := ownerSendActionPlan(childRoot, session, handle, kind, body)
	return deliverOwnerMessagePlan(ctx, env, q, plan, execCmd)
}

func deliverOwnerMessagePlan(ctx context.Context, env board.Env, q board.AnswerRequest, plan ownerActionPlan, execCmd ownerCommandFunc) board.AnswerResult {
	raw, sendErr := execCmd(ctx, env, env.Dir, plan.argv, strings.NewReader(plan.stdin))
	outcome := ownerSendSpec().interpret(q, plan, raw, sendErr)
	if outcome.result.Indeterminate {
		outcome.result.CheckThread = ownerSendThreadCommand(plan.root, plan.thread)
	}
	return outcome.result
}

func liveTeamLeadMatches(root string, declarations roster.Declarations, recipient string) bool {
	lead := ""
	seen := make(map[string]bool)
	for _, source := range declarations {
		for _, handle := range source.Agents {
			if seen[handle] {
				continue
			}
			seen[handle] = true
			if err := fsq.ValidateHandle(handle); err != nil {
				return false
			}
			identity, err := agentidentity.Read(root, handle)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return false
			}
			if identity.Launch == nil || identity.Launch.Role != "lead" {
				continue
			}
			if lead != "" {
				return false
			}
			lead = handle
		}
	}
	return lead != "" && lead == recipient
}

func ownerSendSpec() ownerActionSpec {
	return ownerActionSpec{
		validate: func(q board.AnswerRequest) string {
			if !board.ValidateOwnerSend(q) {
				return "invalid owner send request"
			}
			if q.Handle == thread.HumanHandle {
				return "the reserved user handle cannot be a message recipient"
			}
			return ""
		},
		checkThread: func(_ string, q board.AnswerRequest) string {
			return ownerSendRequestThread(q)
		},
		replay:            ownerSendReplay,
		indeterminateText: "delivery is indeterminate; inspect the thread before retrying",
		expiredText:       "action id is older than the retention window; inspect the thread before a new send",
		plan: func(store board.Store, q board.AnswerRequest) (ownerActionPlan, string) {
			root := store.BaseRoot
			if q.Session != "" {
				root = filepath.Join(store.BaseRoot, q.Session)
			}
			plan := ownerSendActionPlan(root, q.Session, q.Handle, q.Kind, q.Text)
			if len(q.Context) != 0 {
				plan.argv = append(plan.argv, "--context", string(q.Context), "--labels", strings.Join(q.Labels, ","))
			}
			return plan, ""
		},
		preReserve: func(_ context.Context, store board.Store, model board.Model, _ board.Env, plan ownerActionPlan, q board.AnswerRequest) string {
			if q.Session != "" && board.PublishedLeadHandle(model, q.Session) != q.Handle {
				return "recipient is not the unique published lead of this session"
			}
			declarations := roster.For(plan.root, store.BaseRoot)
			if err := declarations.Err(); err != nil || !declarations.AnyPresent() || !declarations.Declares(q.Handle) {
				return "recipient is not in the current session roster"
			}
			if plan.session != "" && !liveTeamLeadMatches(plan.root, declarations, q.Handle) {
				return "the team is closed or its lead changed"
			}
			return ""
		},
		execute: executeOwnerMessage,
		interpret: func(q board.AnswerRequest, plan ownerActionPlan, raw []byte, sendErr error) ownerActionOutcome {
			var report struct {
				ID, Thread string
				To         []string
				Outbox     struct{ Written bool }
			}
			decodeErr := json.Unmarshal(raw, &report)
			if sendErr == nil && decodeErr == nil && report.ID != "" && report.Thread == plan.thread && report.Outbox.Written && slices.Equal(report.To, []string{q.Handle}) {
				// send.handle's legacy terminal marker is its "sent" state. Keep
				// terminal=false so its record stays readable by the previous release.
				return ownerActionOutcome{
					result: board.AnswerResult{
						ActionID:  q.ActionID,
						ID:        report.ID,
						Thread:    report.Thread,
						Recipient: q.Handle,
					},
					state:    board.OwnerSendSent,
					terminal: false,
					commit:   true,
				}
			}
			reason := "delivery is indeterminate; inspect the thread before retrying"
			if decodeErr == nil && report.Thread != plan.thread && sendErr == nil {
				reason = "the returned message has an unexpected thread; inspect the expected thread before retrying"
			}
			if sendErr != nil {
				reason += ": " + sendErr.Error() // No command error is proof that no inbox committed.
			}
			return ownerActionOutcome{
				result: board.AnswerResult{
					ActionID:      q.ActionID,
					Reason:        reason,
					Indeterminate: true,
				},
			}
		},
	}
}
