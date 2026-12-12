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

func TestTmuxConsultantCreateCleansContainerOnEveryLaterFailure(t *testing.T) {
	missingSession := tmuxTestExitError(1)
	failures := []string{"", "invalid_create_output", "split", "rename", "cleanup"}
	for _, target := range []string{PlacementTargetSession, PlacementTargetNewWindow} {
		for _, failure := range failures {
			if target == PlacementTargetSession && failure == "rename" {
				continue
			}
			t.Run(target+"/"+failure, func(t *testing.T) {
				var privateLogs bytes.Buffer
				if failure == "cleanup" {
					previous, flags := log.Writer(), log.Flags()
					log.SetOutput(&privateLogs)
					log.SetFlags(0)
					t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
				}
				root := tmuxTestRoot(t, "collab-lead", "collab-consultant-1", "collab-1", "collab-2")
				agents := make([]AgentPlan, 4)
				for i, handle := range []string{"collab-lead", "collab-consultant-1", "collab-1", "collab-2"} {
					agents[i] = AgentPlan{Handle: handle, Argv: []string{"/bin/sleep", "60"}, Cwd: root.Base(),
						AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh,
						LaunchNonce: "019c5a10-75d8-7eef-8db7-5ee77f70e7a5", ConversationID: fmt.Sprintf("019c5a10-75d8-7eef-8db7-5ee77f70e7a%x", i+6)}
				}
				backend := NewTmuxBackend("")
				backend.attemptSuffix = func() (string, error) { return "attempt", nil }
				backend.getenv = func(string) string { return "/private/tmux" }
				backend.terminalSize = func() (int, int, error) { return 240, 60, nil }
				var calls [][]string
				splits := 0
				backend.run = func(_ context.Context, args ...string) (string, error) {
					calls = append(calls, append([]string(nil), args...))
					joined := strings.Join(args, " ")
					if failure == "cleanup" && (args[0] == "kill-session" || args[0] == "kill-window") {
						return "", fmt.Errorf("injected cleanup failure")
					}
					if failure == "rename" && args[0] == "rename-window" {
						return "", fmt.Errorf("injected rename failure")
					}
					switch args[0] {
					case "has-session":
						return "", missingSession
					case "new-session":
						if failure == "invalid_create_output" {
							return "bad", nil
						}
						return "$1" + tmuxFieldSeparator + "@1" + tmuxFieldSeparator + "%1", nil
					case "new-window":
						if failure == "invalid_create_output" {
							return "", nil
						}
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
						splits++
						if (failure == "split" || failure == "cleanup") && splits == 2 {
							return "", fmt.Errorf("injected split failure")
						}
						return fmt.Sprintf("%%%d", splits+1), nil
					default:
						return "", nil
					}
				}
				placement := Placement{Target: target, Layout: PlacementLayoutMain, ConsultantNs: []int{1}}
				request := CreateRequest{ProjectRoot: root.Base(), Session: "collab", Plan: Plan{Version: PlanVersion, Agents: agents}, AMQPath: "amq", Root: root, Placement: &placement}
				detect := DetectResult{Profile: TmuxProfile(), HostIdentity: "host", InstanceIdentity: "instance"}
				preview := PlacementPreview{Effective: placement, Supported: true}
				var created CreateResult
				var err error
				if target == PlacementTargetSession {
					created, err = backend.createSessionLayout(request, detect, preview)
				} else {
					created, err = backend.createNewWindowLayout(request, detect, preview)
				}
				cleanup, cleanupTarget := "kill-session", "$1"
				if failure == "invalid_create_output" {
					cleanupTarget = "=amq-"
				}
				if target == PlacementTargetNewWindow {
					cleanup, cleanupTarget = "kill-window", "@1"
					if failure == "invalid_create_output" {
						cleanupTarget = ":=collab-lead-019c5a10-75d8-7eef-8db7-5ee77f70e7a5-attempt"
					}
				}
				cleanupCalls := 0
				for _, call := range calls {
					if call[0] == cleanup {
						cleanupCalls++
						if !strings.Contains(strings.Join(call, " "), cleanupTarget) {
							t.Errorf("cleanup target = %v, want %s", call, cleanupTarget)
						}
					}
				}
				if failure == "" {
					if err != nil || created.Outcome != OutcomeCreated || cleanupCalls != 0 {
						t.Fatalf("success = %#v, %v; cleanup calls %d", created, err, cleanupCalls)
					}
					if target == PlacementTargetNewWindow {
						renamed := false
						for _, call := range calls {
							if call[0] == "rename-window" && strings.HasSuffix(strings.Join(call, " "), " collab-lead") {
								renamed = true
							}
						}
						if !renamed {
							t.Fatalf("successful create did not restore the declared window name: %v", calls)
						}
					}
					return
				}
				if err == nil {
					t.Fatal("injected failure did not surface")
				}
				if cleanupCalls != 1 {
					t.Fatalf("cleanup calls = %d, want 1; calls=%v", cleanupCalls, calls)
				}
				if failure == "cleanup" && (!strings.Contains(privateLogs.String(), "tmux consultant cleanup") || !strings.Contains(privateLogs.String(), "injected cleanup failure")) {
					t.Fatalf("failed cleanup was not logged with its target and cause: %q", privateLogs.String())
				}
			})
		}
	}
}
