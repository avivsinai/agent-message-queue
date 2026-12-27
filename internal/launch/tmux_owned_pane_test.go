//go:build darwin || linux

package launch

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Field finding agent-message-queue-i1s8: after a restart of the tmux server
// the close refused forever, although the recorded server had ended. The new
// server reuses the pane ids and has a session with the bound name. The review
// found the same for a team beside a pane of the user, and refusals that named
// no command or a wrong cause.
func TestTmuxCloseAfterServerRestart(t *testing.T) {
	now := strconv.FormatInt(time.Now().Unix(), 10)
	const rename, canRun, closeTeam = " rename-session -t ", "ps -p ", "run: amq launch close --session SESSION; then run amq launch again"
	for _, test := range []struct {
		name, started string
		gone, closes  bool
		beside        bool   // the team runs beside a pane of the user
		answer        string // tmux prints this error; empty: a new server answers
		launchHint    string
	}{
		{name: "server process is gone", started: now, gone: true, closes: true, launchHint: rename},
		{name: "a later process has its id", started: "1", closes: true, launchHint: rename},
		{name: "server can still run", started: now, launchHint: canRun},
		{name: "beside a pane, new server", started: now, gone: true, closes: true, beside: true, launchHint: closeTeam},
		{name: "beside a pane, no server", started: now, gone: true, closes: true, beside: true, answer: "no server running", launchHint: closeTeam},
		{name: "beside a pane, no server answers but it can still run", started: now, beside: true, answer: "no server running", launchHint: canRun},
		{name: "tmux gives another error", started: now, gone: true, beside: true, answer: "timed out"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newRemoveSeatFixture(t, []string{"lead", "target"}, "target", false)
			binding := f.binding
			binding.Resources.Resources = append(withoutTmuxEpoch(binding.Resources.Resources),
				ResourceIdentity{OpaqueID: tmuxEpochPrefix + strconv.Itoa(f.holder.PID)}, ResourceIdentity{OpaqueID: tmuxStartPrefix + test.started})
			if test.beside {
				binding.Placement.Effective = Placement{Target: PlacementTargetCurrentWindow, Layout: PlacementLayoutColumns, LauncherPane: "%99"}
				binding.Resources.Resources = slices.DeleteFunc(binding.Resources.Resources, func(r ResourceIdentity) bool {
					return strings.HasPrefix(r.OpaqueID, "tmux:v1:session:")
				})
			}
			if test.gone {
				original := inspectProcess
				inspectProcess = func(pid int) processInfo { return processInfo{PID: pid} }
				t.Cleanup(func() { inspectProcess = original })
			}
			owned := tmuxOwnedPaneIDs(binding)
			const newServer = 4242
			var commands []string
			f.backend.run = func(_ context.Context, args ...string) (string, error) {
				args = args[2:] // -L and the socket name
				commands = append(commands, args[0])
				if test.answer != "" {
					return test.answer + "\n", fmt.Errorf("tmux %s: %w: %s", args[0], tmuxTestExitError(1), test.answer)
				}
				switch format := args[len(args)-1]; {
				case args[0] == "list-panes":
					var lines []string
					for _, pane := range owned {
						line := []string{strconv.Itoa(newServer), now, pane}
						if strings.Contains(format, "window_id") {
							line = append(line, "@1", "$1")
						}
						lines = append(lines, strings.Join(line, tmuxFieldSeparator))
					}
					return strings.Join(lines, "\n") + "\n", nil
				case args[0] == "display-message" && format == "#{pid}":
					return strconv.Itoa(newServer) + "\n", nil
				case args[0] == "has-session":
					return "", nil
				}
				return "", fmt.Errorf("tmux %s: refused", args[0])
			}
			refusal := tmuxServerEpochMismatch + ": "
			if test.launchHint == "" {
				refusal = "tmux "
			}
			closed, err := f.backend.Close(CloseRequest{Root: f.req.Root, Binding: binding, vacant: &vacantClose{recheck: func() error { return nil }}})
			if err != nil || (closed.Outcome == OutcomeClosed) != test.closes {
				t.Fatalf("close = %+v, %v", closed, err)
			}
			if test.closes && !slices.Equal(closed.Absent, owned) {
				t.Fatalf("absent = %v, want %v", closed.Absent, owned)
			}
			if !test.closes && (!strings.HasPrefix(closed.Reason, refusal) || test.launchHint != "" && !strings.Contains(closed.Reason, canRun+strconv.Itoa(f.holder.PID))) {
				t.Fatalf("refusal = %q", closed.Reason)
			}
			if slices.ContainsFunc(commands, func(command string) bool { return command != "list-panes" }) {
				t.Fatalf("close sent %v to the new server", commands)
			}
			state, err := f.backend.Inspect(InspectRequest{Root: f.req.Root, Binding: binding})
			hint := strings.Replace(test.launchHint, "SESSION", filepath.Base(f.req.Root.Base()), 1)
			if err != nil || state.Status != InspectUnknown || !strings.HasPrefix(state.Evidence, refusal) || !strings.Contains(state.Evidence, hint) {
				t.Fatalf("launch inspection = %+v, %v", state, err)
			}
			if test.launchHint != rename {
				return
			}
			// After the close the same session stops the next create.
			_, command, _ := strings.Cut(state.Evidence, "; rename ")
			_, err = f.backend.createSessionLayout(CreateRequest{ProjectRoot: f.req.ProjectRoot, Session: f.req.Session}, DetectResult{}, PlacementPreview{})
			if err == nil || !strings.HasPrefix(command, "that session (any free name works) with: tmux ") || !strings.Contains(err.Error(), "already exists; rename that session (any free name works) with: tmux ") {
				t.Fatalf("create = %v, launch inspection = %q", err, state.Evidence)
			}
		})
	}
}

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
