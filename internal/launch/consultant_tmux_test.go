package launch

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestTmuxConsultantLayoutUsesTypedSplitPlan(t *testing.T) {
	root := tmuxTestRoot(t, "collab-lead", "collab-consultant", "collab-1", "collab-2")
	nonce := "019c5a10-75d8-7eef-8db7-5ee77f70e7a5"
	agents := make([]AgentPlan, 0, 4)
	for i, handle := range []string{"collab-lead", "collab-consultant", "collab-1", "collab-2"} {
		agents = append(agents, AgentPlan{
			Handle: handle, Argv: []string{"/bin/sleep", "60"}, Cwd: root.Base(),
			AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh,
			LaunchNonce: nonce, ConversationID: fmt.Sprintf("019c5a10-75d8-7eef-8db7-5ee77f70e7a%d", i+6),
		})
	}
	backend := NewTmuxBackend("")
	backend.getenv = func(string) string { return "/private/tmux" }
	var calls, splits, resizes [][]string
	backend.run = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		switch args[0] {
		case "display-message":
			if strings.Contains(strings.Join(args, " "), "#{session_id}") {
				return "$1", nil
			}
			return "1" + tmuxFieldSeparator + "1", nil
		case "new-window":
			return "@1" + tmuxFieldSeparator + "%1", nil
		case "split-window":
			splits = append(splits, append([]string(nil), args...))
			return fmt.Sprintf("%%%d", len(splits)+1), nil
		case "resize-pane":
			resizes = append(resizes, append([]string(nil), args...))
			return "", nil
		default:
			return "", nil
		}
	}
	placement := Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutMain, Consultant: true}
	created, err := backend.createNewWindowLayout(
		CreateRequest{ProjectRoot: root.Base(), Session: "collab", Plan: Plan{Version: PlanVersion, Agents: agents}, AMQPath: "amq", Root: root, Placement: &placement},
		DetectResult{Profile: TmuxProfile(), HostIdentity: "host", InstanceIdentity: "instance"},
		PlacementPreview{Effective: placement, Supported: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	if created.Outcome != OutcomeCreated || len(splits) != 3 {
		t.Fatalf("create = %#v, splits = %#v", created, splits)
	}
	for i, want := range []string{
		"split-window -h -p 30 -t %1",
		"split-window -v -f -t %1",
		"split-window -h -t %3",
	} {
		if got := strings.Join(splits[i], " "); !strings.HasPrefix(got, want) {
			t.Errorf("split %d = %q, want prefix %q", i, got, want)
		}
	}
	for _, call := range calls {
		if call[0] == "select-layout" || call[0] == "set-window-option" {
			t.Errorf("consultant ratio was overwritten by native layout command: %#v", call)
		}
	}
	if len(resizes) != 2 {
		t.Fatalf("coder-row resize calls = %#v", resizes)
	}
	for i, pane := range []string{"%3", "%4"} {
		if got := strings.Join(resizes[i], " "); got != "resize-pane -x 50% -t "+pane {
			t.Errorf("coder resize %d = %q", i, got)
		}
	}
}
