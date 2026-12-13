package launch

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"strings"
	"testing"
)

type tmuxTestExitError int

func (e tmuxTestExitError) Error() string { return fmt.Sprintf("exit status %d", e) }
func (e tmuxTestExitError) ExitCode() int { return int(e) }

func consultantCleanupTestAgents(root string) []AgentPlan {
	agents := make([]AgentPlan, 2)
	for i, handle := range []string{"collab-lead", "collab-consultant-1"} {
		agents[i] = AgentPlan{Handle: handle, Argv: []string{"/bin/sleep", "60"}, Cwd: root,
			AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh,
			LaunchNonce: "019c5a10-75d8-7eef-8db7-5ee77f70e7a5", ConversationID: fmt.Sprintf("019c5a10-75d8-7eef-8db7-5ee77f70e7a%x", i+6)}
	}
	return agents
}

func TestTmuxConsultantCreateCleansOnlyIdentifiedContainer(t *testing.T) {
	for _, target := range []string{PlacementTargetSession, PlacementTargetNewWindow} {
		t.Run(target, func(t *testing.T) {
			var privateLogs bytes.Buffer
			previous, flags := log.Writer(), log.Flags()
			log.SetOutput(&privateLogs)
			log.SetFlags(0)
			t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
			root := tmuxTestRoot(t, "collab-lead", "collab-consultant-1")
			backend := NewTmuxBackend("")
			backend.getenv = func(string) string { return "/private/tmux" }
			backend.terminalSize = func() (int, int, error) { return 240, 60, nil }
			killTarget := ""
			backend.run = func(_ context.Context, args ...string) (string, error) {
				joined := strings.Join(args, " ")
				switch args[0] {
				case "has-session":
					return "", tmuxTestExitError(1)
				case "new-session":
					return "$1" + tmuxFieldSeparator + "@1" + tmuxFieldSeparator + "%1", nil
				case "new-window":
					return "@1" + tmuxFieldSeparator + "%1", nil
				case "display-message":
					if strings.Contains(joined, "#{window_width}") {
						return "240", nil
					}
					if strings.Contains(joined, "#{start_time}") {
						return "123" + tmuxFieldSeparator + "456", nil
					}
					return "$1", nil
				case "split-window":
					return "", fmt.Errorf("injected split failure")
				case "kill-session", "kill-window":
					killTarget = args[len(args)-1]
					return "", fmt.Errorf("injected cleanup failure")
				default:
					return "", nil
				}
			}
			placement := Placement{Target: target, Layout: PlacementLayoutMain, ConsultantNs: []int{1}}
			request := CreateRequest{ProjectRoot: root.Base(), Session: "collab", Plan: Plan{Version: PlanVersion, Agents: consultantCleanupTestAgents(root.Base())}, AMQPath: "amq", Root: root, Placement: &placement}
			detect := DetectResult{Profile: TmuxProfile(), HostIdentity: "host", InstanceIdentity: "instance"}
			preview := PlacementPreview{Effective: placement, Supported: true}
			var err error
			if target == PlacementTargetSession {
				_, err = backend.createSessionLayout(request, detect, preview)
			} else {
				_, err = backend.createNewWindowLayout(request, detect, preview)
			}
			wantTarget := "$1"
			if target == PlacementTargetNewWindow {
				wantTarget = "@1"
			}
			if err == nil || killTarget != wantTarget {
				t.Fatalf("create err=%v, kill target=%q, want %q", err, killTarget, wantTarget)
			}
			if !strings.Contains(privateLogs.String(), wantTarget) || !strings.Contains(privateLogs.String(), "injected cleanup failure") {
				t.Fatalf("failed cleanup log = %q", privateLogs.String())
			}
		})
	}
}

func TestTmuxConsultantInvalidCreateOutputHasNoCleanupTarget(t *testing.T) {
	for _, target := range []string{PlacementTargetSession, PlacementTargetNewWindow} {
		root := tmuxTestRoot(t, "collab-lead", "collab-consultant-1")
		backend := NewTmuxBackend("")
		backend.getenv = func(string) string { return "/private/tmux" }
		backend.terminalSize = func() (int, int, error) { return 240, 60, nil }
		kills := 0
		backend.run = func(_ context.Context, args ...string) (string, error) {
			joined := strings.Join(args, " ")
			switch args[0] {
			case "has-session":
				return "", tmuxTestExitError(1)
			case "new-session", "new-window":
				return "bad", nil
			case "display-message":
				if strings.Contains(joined, "#{window_width}") {
					return "240", nil
				}
				return "$1", nil
			case "kill-session", "kill-window":
				kills++
				return "", nil
			default:
				return "", nil
			}
		}
		placement := Placement{Target: target, Layout: PlacementLayoutMain, ConsultantNs: []int{1}}
		request := CreateRequest{ProjectRoot: root.Base(), Session: "collab", Plan: Plan{Version: PlanVersion, Agents: consultantCleanupTestAgents(root.Base())}, AMQPath: "amq", Root: root, Placement: &placement}
		detect := DetectResult{Profile: TmuxProfile(), HostIdentity: "host", InstanceIdentity: "instance"}
		preview := PlacementPreview{Effective: placement, Supported: true}
		var err error
		if target == PlacementTargetSession {
			_, err = backend.createSessionLayout(request, detect, preview)
		} else {
			_, err = backend.createNewWindowLayout(request, detect, preview)
		}
		if err == nil || kills != 0 {
			t.Fatalf("%s invalid output err=%v, cleanup kills=%d", target, err, kills)
		}
	}
}
