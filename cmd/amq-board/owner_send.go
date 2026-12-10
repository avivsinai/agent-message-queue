package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board"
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
			argv := []string{"amq", "send", "--me", thread.HumanHandle, "--to", q.Handle, "--kind", q.Kind, "--body", "-", "--json"}
			if len(q.Context) != 0 {
				argv = append(argv, "--context", string(q.Context), "--labels", strings.Join(q.Labels, ","))
			}
			return ownerActionPlan{
				session: q.Session,
				root:    filepath.Join(store.BaseRoot, q.Session),
				thread:  ownerSendRequestThread(q),
				argv:    argv,
				stdin:   q.Text,
			}, ""
		},
		preReserve: func(_ context.Context, store board.Store, model board.Model, _ board.Env, _ ownerActionPlan, q board.AnswerRequest) string {
			if q.Session != "" && board.PublishedLeadHandle(model, q.Session) != q.Handle {
				return "recipient is not the unique published lead of this session"
			}
			rosterRoot := store.BaseRoot
			if q.Session != "" {
				rosterRoot = filepath.Join(store.BaseRoot, q.Session)
			}
			declarations := roster.For(rosterRoot, store.BaseRoot)
			if err := declarations.Err(); err != nil || !declarations.AnyPresent() || !declarations.Declares(q.Handle) {
				return "recipient is not in the current session roster"
			}
			return ""
		},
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
