package launch

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestTmuxConsultantLayoutUsesParsedConfig(t *testing.T) {
	missingSession := tmuxTestExitError(1)
	for _, target := range []string{PlacementTargetSession, PlacementTargetNewWindow} {
		for _, coderCount := range []int{2} {
			t.Run(fmt.Sprintf("%s/%d_coders", target, coderCount), func(t *testing.T) {
				const consultantCount = 2
				var declaration strings.Builder
				declaration.WriteString(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}`)
				for i := 1; i <= coderCount; i++ {
					fmt.Fprintf(&declaration, `,{"handle":"collab-%d","command":["claude"]}`, i)
				}
				declaration.WriteString(`],"layout":{"type":"main"},"consultants":[`)
				for i := 1; i <= consultantCount; i++ {
					if i > 1 {
						declaration.WriteByte(',')
					}
					fmt.Fprintf(&declaration, `{"n":%d,"program":"codex","model":"gpt-5"}`, i)
				}
				declaration.WriteString(`]}`)
				cfg, err := ParseProjectConfig(".amq/launch.json", []byte(declaration.String()))
				if err != nil {
					t.Fatal(err)
				}
				handles := make([]string, len(cfg.Agents))
				for i, agent := range cfg.Agents {
					handles[i] = agent.Handle
				}
				root := tmuxTestRoot(t, handles...)
				nonce := "019c5a10-75d8-7eef-8db7-5ee77f70e7a5"
				agents := make([]AgentPlan, 0, len(cfg.Agents))
				for i, agent := range cfg.Agents {
					agents = append(agents, AgentPlan{
						Handle: agent.Handle, Argv: []string{"/bin/sleep", "60"}, Cwd: root.Base(),
						AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh,
						LaunchNonce: nonce, ConversationID: fmt.Sprintf("019c5a10-75d8-7eef-8db7-5ee77f70e7a%x", i+6),
					})
				}
				backend := NewTmuxBackend("")
				backend.getenv = func(string) string { return "/private/tmux" }
				backend.terminalSize = func() (int, int, error) { return 240, 60, nil }
				var calls, splits, resizes [][]string
				backend.run = func(_ context.Context, args ...string) (string, error) {
					calls = append(calls, append([]string(nil), args...))
					switch args[0] {
					case "has-session":
						return "", missingSession
					case "display-message":
						if strings.Contains(strings.Join(args, " "), "#{start_time}") {
							return "123" + tmuxFieldSeparator + "456", nil
						}
						if strings.Contains(strings.Join(args, " "), "#{window_width}") {
							return "240", nil
						}
						return "$1", nil
					case "new-session":
						return "$1" + tmuxFieldSeparator + "@1" + tmuxFieldSeparator + "%1", nil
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
				placement := Placement{Target: target, Layout: PlacementLayoutMain, ConsultantNs: cfg.ConsultantNs()}
				request := CreateRequest{ProjectRoot: root.Base(), Session: "collab", Plan: Plan{Version: PlanVersion, Agents: agents}, AMQPath: "amq", Root: root, Placement: &placement}
				detect := DetectResult{Profile: TmuxProfile(), HostIdentity: "host", InstanceIdentity: "instance"}
				preview := PlacementPreview{Effective: placement, Supported: true}
				var created CreateResult
				if target == PlacementTargetSession {
					created, err = backend.createSessionLayout(request, detect, preview)
				} else {
					created, err = backend.createNewWindowLayout(request, detect, preview)
				}
				if err != nil {
					t.Fatal(err)
				}
				if created.Outcome != OutcomeCreated || len(splits) != coderCount+consultantCount {
					t.Fatalf("create = %#v, splits = %#v", created, splits)
				}
				for i, split := range splits {
					var want string
					switch {
					case i == 0:
						want = "split-window -h -p 30 -t %1"
					case i < consultantCount:
						percentage := (consultantCount - i) * 100 / (consultantCount - i + 1)
						want = fmt.Sprintf("split-window -h -l %d%% -t %%%d", percentage, i+1)
					case i == consultantCount:
						want = "split-window -v -f -t %1"
					default:
						want = fmt.Sprintf("split-window -h -t %%%d", i+1)
					}
					if got := strings.Join(split, " "); !strings.HasPrefix(got, want) {
						t.Errorf("split %d for %s = %q, want prefix %q", i, agents[i+1].Handle, got, want)
					}
				}
				for _, call := range calls {
					if call[0] == "select-layout" || call[0] == "set-window-option" {
						t.Errorf("consultant ratio was overwritten by native layout command: %#v", call)
					}
					if call[0] == "new-session" || call[0] == "new-window" {
						title := ""
						for i := 0; i+1 < len(call); i++ {
							if call[i] == "-n" {
								title = call[i+1]
							}
						}
						if title != "collab" {
							t.Errorf("multi-seat window title = %q, want session name", title)
						}
					}
				}
				wantResizes := 0
				if coderCount > 1 {
					wantResizes = coderCount
				}
				if len(resizes) != wantResizes {
					t.Fatalf("resize calls = %#v, want %d", resizes, wantResizes)
				}
				if target == PlacementTargetSession {
					for _, call := range calls {
						if call[0] == "new-session" && !strings.Contains(strings.Join(call, " "), "-x 240 -y 60") {
							t.Errorf("consultant new-session does not use caller size: %q", call)
						}
					}
				}
				resources := created.Binding.Resources.Resources
				for i, agent := range cfg.Agents {
					if resources[i+1].Agent != agent.Handle {
						t.Errorf("resource %d agent = %q, want %q", i, resources[i+1].Agent, agent.Handle)
					}
				}
			})
		}
	}
}

func TestTmuxSessionWithoutConsultantsDoesNotForceCallerSize(t *testing.T) {
	root := tmuxTestRoot(t, "collab-lead")
	backend := NewTmuxBackend("")
	// Independent review of #2628: the caller's TMUX must not select the live-client branch.
	backend.getenv = func(string) string { return "" }
	backend.terminalSize = func() (int, int, error) { return 240, 60, nil }
	var newSession []string
	titleOptions := map[string]bool{}
	backend.run = func(_ context.Context, args ...string) (string, error) {
		for i, arg := range args {
			if (arg == "automatic-rename" || arg == "allow-rename") && i+1 < len(args) {
				titleOptions[arg] = args[i+1] == "off"
			}
		}
		switch args[0] {
		case "has-session":
			return "", tmuxTestExitError(1)
		case "new-session":
			newSession = append([]string(nil), args...)
			return "$1" + tmuxFieldSeparator + "@1" + tmuxFieldSeparator + "%1", nil
		case "display-message":
			return "123" + tmuxFieldSeparator + "456", nil
		default:
			return "", nil
		}
	}
	agents := []AgentPlan{{Handle: "collab-lead", Argv: []string{"/bin/sleep", "60"}, Cwd: root.Base(), LaunchNonce: "nonce"}}
	placement := Placement{Target: PlacementTargetSession, Layout: PlacementLayoutColumns}
	request := CreateRequest{ProjectRoot: root.Base(), Session: "collab", Plan: Plan{Version: PlanVersion, Agents: agents}, Titles: map[string]string{"collab-lead": "collab/lead-collab-lead"}, AMQPath: "amq", Root: root, Placement: &placement}
	detect := DetectResult{Profile: TmuxProfile(), HostIdentity: "host", InstanceIdentity: "instance"}
	if _, err := backend.createSessionLayout(request, detect, PlacementPreview{Effective: placement, Supported: true}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(newSession, " ")
	if strings.Contains(joined, " -x ") || strings.Contains(joined, " -y ") {
		t.Fatalf("ordinary new-session inherited caller size: %q", joined)
	}
	if !strings.Contains(joined, " -n collab/lead-collab-lead ") {
		t.Fatalf("one-seat window title missing: %q", joined)
	}
	if !titleOptions["automatic-rename"] || !titleOptions["allow-rename"] {
		t.Fatalf("title overwrite protection = %v", titleOptions)
	}
}

func TestConsultantWidthBoundaries(t *testing.T) {
	for _, test := range []struct {
		width, consultants int
		refused            bool
	}{
		{width: 80, consultants: 2},
		{width: 80, consultants: 3, refused: true},
		{width: 240, consultants: 6},
		{width: 240, consultants: 7, refused: true},
	} {
		err := validateConsultantWidth(test.width, test.consultants)
		if (err != nil) != test.refused {
			t.Errorf("validateConsultantWidth(%d, %d) = %v, refused %t", test.width, test.consultants, err, test.refused)
		}
	}
}
