package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type coderRemovalEvidence struct {
	ActionID string `json:"action_id"`
	Session  string `json:"session"`
	Handle   string `json:"handle"`
	Lead     string `json:"lead"`
}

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
