package launch

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestTmuxConsultantLayoutUsesParsedConfig(t *testing.T) {
	missingSession := exec.Command("/bin/sh", "-c", "exit 1").Run()
	for _, consultantCount := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("%d_consultants", consultantCount), func(t *testing.T) {
			for _, target := range []string{PlacementTargetSession, PlacementTargetNewWindow} {
				for _, coderCount := range []int{0, 1, 2, 3, 5} {
					t.Run(fmt.Sprintf("%s/%d_coders", target, coderCount), func(t *testing.T) {
						t.Parallel()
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
							fmt.Fprintf(&declaration, `{"n":%d,"program":"codex","model":"gpt-astra"}`, i)
						}
						declaration.WriteString(`]}`)
						cfg, err := ParseProjectConfig(".amq/launch.json", []byte(declaration.String()))
						if err != nil {
							t.Fatal(err)
						}
						if len(cfg.Agents) != coderCount+consultantCount+1 || cfg.Agents[0].Handle != "collab-lead" {
							t.Fatalf("parsed launch agents = %#v", cfg.Agents)
						}
						for i := 1; i <= consultantCount; i++ {
							if want := fmt.Sprintf("collab-consultant-%d", i); cfg.Agents[i].Handle != want {
								t.Fatalf("consultant %d handle = %q, want %q", i, cfg.Agents[i].Handle, want)
							}
						}
						for i := 1; i <= coderCount; i++ {
							if want := fmt.Sprintf("collab-%d", i); cfg.Agents[i+consultantCount].Handle != want {
								t.Fatalf("coder %d handle = %q, want %q", i, cfg.Agents[i+consultantCount].Handle, want)
							}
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
						placement := Placement{Target: target, Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: cfg.ConsultantNs()}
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
						}
						wantResizes := 0
						if coderCount > 1 {
							wantResizes += coderCount
						}
						if len(resizes) != wantResizes {
							t.Fatalf("resize calls = %#v, want %d", resizes, wantResizes)
						}
						for i, resize := range resizes {
							var want string
							want = fmt.Sprintf("resize-pane -x %d%% -t %%%d", 100/coderCount, consultantCount+i+2)
							if got := strings.Join(resize, " "); got != want {
								t.Errorf("resize %d = %q, want %q", i, got, want)
							}
						}
						if target == PlacementTargetSession {
							var newSession []string
							for _, call := range calls {
								if call[0] == "new-session" {
									newSession = call
								}
							}
							if got := strings.Join(newSession, " "); !strings.Contains(got, "-x 240 -y 60") {
								t.Errorf("detached new-session does not use caller size: %q", got)
							}
						}
						resources := created.Binding.Resources.Resources
						if len(resources) < len(cfg.Agents)+1 {
							t.Fatalf("binding resources = %#v", resources)
						}
						for i, agent := range cfg.Agents {
							if resources[i+1].Agent != agent.Handle {
								t.Errorf("resource %d agent = %q, want %q", i, resources[i+1].Agent, agent.Handle)
							}
						}
					})
				}
			}
		})
	}
}

func TestTmuxConsultantLargeNUsesPhysicalWidthOnly(t *testing.T) {
	missingSession := exec.Command("/bin/sh", "-c", "exit 1").Run()
	for _, width := range []int{80, 240} {
		for consultants := 1; consultants <= 8; consultants++ {
			t.Run(fmt.Sprintf("width%d/n%d", width, consultants), func(t *testing.T) {
				err := validateTmuxConsultantWidth(width, consultants)
				refused := float64(width)*0.3/float64(consultants) < tmuxConsultantMinimumWidth
				if (err != nil) != refused {
					t.Fatalf("width validation = %v, refused %v", err, refused)
				}
				if refused {
					backend := NewTmuxBackend("")
					backend.terminalSize = func() (int, int, error) { return width, 60, nil }
					backend.run = func(_ context.Context, args ...string) (string, error) {
						switch args[0] {
						case "has-session":
							return "", missingSession
						case "new-session", "new-window", "split-window":
							t.Fatalf("refusal created a terminal resource: %v", args)
						}
						return "", nil
					}
					placement := Placement{Target: PlacementTargetSession, Layout: PlacementLayoutMain, Consultant: true}
					for n := 1; n <= consultants; n++ {
						placement.ConsultantNs = append(placement.ConsultantNs, n)
					}
					_, err := backend.createSessionLayout(CreateRequest{ProjectRoot: t.TempDir(), Session: "collab", Placement: &placement}, DetectResult{}, PlacementPreview{})
					if err == nil || !strings.Contains(err.Error(), "at least 10 columns") {
						t.Fatalf("physical refusal = %v", err)
					}
					return
				}
				plan := mainSplitPlan(consultants+1, consultants)
				widths := []float64{float64(width)}
				for i := 0; i < consultants; i++ {
					split := plan[i]
					percentage := split.Percentage
					if split.Length != "" {
						percentage, err = strconv.Atoi(strings.TrimSuffix(split.Length, "%"))
						if err != nil {
							t.Fatal(err)
						}
					}
					newWidth := widths[split.Parent] * float64(percentage) / 100
					widths[split.Parent] -= newWidth
					widths = append(widths, newWidth)
				}
				minimum, maximum := int(widths[1]), int(widths[1])
				for _, consultantWidth := range widths[1:] {
					columns := int(consultantWidth)
					minimum = min(minimum, columns)
					maximum = max(maximum, columns)
				}
				if maximum-minimum > 1 {
					t.Fatalf("consultant widths differ by %d: %v", maximum-minimum, widths)
				}
			})
		}
	}
}
