package launch

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

func consultantIdentityTestAgents(root string) []AgentPlan {
	agents := make([]AgentPlan, 2)
	for i, handle := range []string{"collab-lead", "collab-consultant-1"} {
		agents[i] = AgentPlan{Handle: handle, Argv: []string{"/bin/sleep", "60"}, Cwd: root,
			AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh,
			LaunchNonce: "019c5a10-75d8-7eef-8db7-5ee77f70e7a5", ConversationID: fmt.Sprintf("019c5a10-75d8-7eef-8db7-5ee77f70e7a%x", i+6)}
	}
	return agents
}

func TestTmuxConsultantSessionCleanupDoesNotKillPrefixSibling(t *testing.T) {
	missingSession := exec.Command("/bin/sh", "-c", "exit 1").Run()
	root := tmuxTestRoot(t, "collab-lead", "collab-consultant-1")
	backend := NewTmuxBackend("")
	backend.terminalSize = func() (int, int, error) { return 240, 60, nil }
	name := ""
	ownKilled, prefixSiblingAlive := false, true
	backend.run = func(_ context.Context, args ...string) (string, error) {
		switch args[0] {
		case "has-session":
			return "", missingSession
		case "new-session":
			for i, arg := range args {
				if arg == "-s" {
					name = args[i+1]
				}
			}
			return "$1" + tmuxFieldSeparator + "@1" + tmuxFieldSeparator + "%1", nil
		case "split-window":
			return "", fmt.Errorf("injected split failure")
		case "kill-session":
			target := args[len(args)-1]
			if target == name {
				// tmux name matching without '=' also selects a longer prefix sibling.
				prefixSiblingAlive = false
			}
			if target == "="+name {
				ownKilled = true
			}
			return "", nil
		default:
			return "", nil
		}
	}
	placement := Placement{Target: PlacementTargetSession, Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: []int{1}}
	request := CreateRequest{ProjectRoot: root.Base(), Session: "collab", Plan: Plan{Version: PlanVersion, Agents: consultantIdentityTestAgents(root.Base())}, AMQPath: "amq", Root: root, Placement: &placement}
	detect := DetectResult{Profile: TmuxProfile(), HostIdentity: "host", InstanceIdentity: "instance"}
	_, err := backend.createSessionLayout(request, detect, PlacementPreview{Effective: placement, Supported: true})
	if err == nil || !ownKilled || !prefixSiblingAlive {
		t.Fatalf("cleanup err=%v ownKilled=%t prefixSiblingAlive=%t target name=%q", err, ownKilled, prefixSiblingAlive, name)
	}
}

func TestTmuxConsultantAttemptIdentityFailureCreatesNoWindow(t *testing.T) {
	root := tmuxTestRoot(t, "collab-lead", "collab-consultant-1")
	backend := NewTmuxBackend("")
	backend.getenv = func(string) string { return "/private/tmux" }
	backend.attemptSuffix = func() (string, error) { return "", fmt.Errorf("injected attempt identity failure") }
	backend.run = func(_ context.Context, args ...string) (string, error) {
		if args[0] == "new-window" || args[0] == "split-window" {
			t.Fatalf("attempt identity failure created a terminal resource: %v", args)
		}
		if strings.Contains(strings.Join(args, " "), "#{window_width}") {
			return "240", nil
		}
		return "$1", nil
	}
	placement := Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: []int{1}}
	request := CreateRequest{ProjectRoot: root.Base(), Session: "collab", Plan: Plan{Version: PlanVersion, Agents: consultantIdentityTestAgents(root.Base())}, AMQPath: "amq", Root: root, Placement: &placement}
	detect := DetectResult{Profile: TmuxProfile(), HostIdentity: "host", InstanceIdentity: "instance"}
	_, err := backend.createNewWindowLayout(request, detect, PlacementPreview{Effective: placement, Supported: true})
	if err == nil || !strings.Contains(err.Error(), "injected attempt identity failure") {
		t.Fatalf("attempt identity error = %v", err)
	}
}

func TestTmuxConsultantRetryDoesNotCollideWithCrashedAttemptWindow(t *testing.T) {
	root := tmuxTestRoot(t, "collab-lead", "collab-consultant-1")
	const nonce = "019c5a10-75d8-7eef-8db7-5ee77f70e7a5"
	oldName := "collab-lead-" + nonce + "-old-attempt"
	windows := map[string]string{oldName: "@old"}
	backend := NewTmuxBackend("")
	backend.getenv = func(string) string { return "/private/tmux" }
	backend.attemptSuffix = func() (string, error) { return "new-attempt", nil }
	backend.run = func(_ context.Context, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		switch args[0] {
		case "display-message":
			if strings.Contains(joined, "#{window_width}") {
				return "240", nil
			}
			if strings.Contains(joined, "#{start_time}") {
				return "123" + tmuxFieldSeparator + "456", nil
			}
			return "$1", nil
		case "new-window":
			name := args[0]
			for i, arg := range args {
				if arg == "-n" {
					name = args[i+1]
				}
			}
			if name == oldName || !strings.HasSuffix(name, "-new-attempt") {
				t.Fatalf("retry reused the crashed attempt window name %q", name)
			}
			windows[name] = "@1"
			return "@1" + tmuxFieldSeparator + "%1", nil
		case "split-window":
			return "%2", nil
		case "rename-window":
			if args[len(args)-2] != "@1" {
				t.Fatalf("rename did not use the exact new window ID: %v", args)
			}
			return "", nil
		case "kill-window":
			if strings.Contains(joined, oldName) {
				t.Fatalf("retry killed the crashed attempt window: %v", args)
			}
			return "", nil
		default:
			return "", nil
		}
	}
	placement := Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: []int{1}}
	request := CreateRequest{ProjectRoot: root.Base(), Session: "collab", Plan: Plan{Version: PlanVersion, Agents: consultantIdentityTestAgents(root.Base())}, AMQPath: "amq", Root: root, Placement: &placement}
	detect := DetectResult{Profile: TmuxProfile(), HostIdentity: "host", InstanceIdentity: "instance"}
	created, err := backend.createNewWindowLayout(request, detect, PlacementPreview{Effective: placement, Supported: true})
	if err != nil || created.Outcome != OutcomeCreated {
		t.Fatalf("retry create = %#v, %v", created, err)
	}
	if windows[oldName] != "@old" {
		t.Fatalf("crashed attempt window was changed: %#v", windows)
	}
}
