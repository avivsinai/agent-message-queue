//go:build darwin || linux

package launch

import (
	"context"
	"testing"
)

func TestInspectOwnedTmuxPaneProvesRecordedAnchor(t *testing.T) {
	f := newRemoveSeatFixture(t, []string{"target"}, "target", false)
	joinNonce := "8c52d14c-6d67-4bd2-bb04-45cb3a2b0ae4"
	view := f.panes["%10"]
	view.generation = joinNonce
	view.panePID = f.holder.PID
	view.dead = false
	anchor := TmuxSeatProcess{
		Session: view.session, Window: view.window, Pane: view.pane, LayoutNonce: f.binding.LaunchNonce,
		Server: f.holder, PaneProcess: f.holder, Exec: f.holder,
	}
	ticket := ExecutionTicket{Handle: "target", LaunchNonce: joinNonce, Provider: ClaudeProvider, ConversationID: testConversationID, Backend: LauncherTMux, TmuxPane: &anchor}
	proved, err := f.backend.inspectOwnedTmuxPane(context.Background(), f.req.Root, ticket)
	if err != nil || proved == nil || *proved != anchor {
		t.Fatalf("matching marked pane: proved=%+v err=%v", proved, err)
	}
}

func TestInspectOwnedTmuxPaneRefusesUnrelatedProcessAndNonce(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*TmuxSeatProcess, *ExecutionTicket, *tmuxSeatView)
	}{
		{name: "unrelated pane PID", mutate: func(_ *TmuxSeatProcess, _ *ExecutionTicket, view *tmuxSeatView) {
			view.panePID++
		}},
		{name: "pane start identity changed", mutate: func(anchor *TmuxSeatProcess, _ *ExecutionTicket, _ *tmuxSeatView) {
			anchor.PaneProcess.ProcessStart = "other-start"
		}},
		{name: "other layout nonce", mutate: func(_ *TmuxSeatProcess, _ *ExecutionTicket, view *tmuxSeatView) {
			view.layout = "756e3c1d-8652-4be1-a316-83328fb29d02"
		}},
		{name: "other execution nonce", mutate: func(_ *TmuxSeatProcess, ticket *ExecutionTicket, _ *tmuxSeatView) {
			ticket.LaunchNonce = "756e3c1d-8652-4be1-a316-83328fb29d02"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newRemoveSeatFixture(t, []string{"target"}, "target", false)
			joinNonce := "8c52d14c-6d67-4bd2-bb04-45cb3a2b0ae4"
			view := f.panes["%10"]
			view.generation = joinNonce
			view.panePID = f.holder.PID
			view.dead = false
			anchor := TmuxSeatProcess{
				Session: view.session, Window: view.window, Pane: view.pane, LayoutNonce: f.binding.LaunchNonce,
				Server: f.holder, PaneProcess: f.holder, Exec: f.holder,
			}
			ticket := ExecutionTicket{Handle: "target", LaunchNonce: joinNonce, Provider: ClaudeProvider, ConversationID: testConversationID, Backend: LauncherTMux, TmuxPane: &anchor}
			test.mutate(&anchor, &ticket, view)
			if proved, err := f.backend.inspectOwnedTmuxPane(context.Background(), f.req.Root, ticket); err == nil || proved != nil {
				t.Fatalf("invalid marked pane was accepted: proved=%+v err=%v", proved, err)
			}
		})
	}
}
