//go:build darwin || linux

package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// onLiveBackend opens one pane per planned seat beside the joined ones.
type onLiveBackend struct {
	*rebootFixtureBackend
	opened   []string
	mu       sync.Mutex
	err      error
	children sync.WaitGroup
	ctx      context.Context
}

func (b *onLiveBackend) Create(r launch.CreateRequest) (launch.CreateResult, error) {
	if r.JoinBinding == nil {
		return b.rebootFixtureBackend.Create(r)
	}
	joined := *r.JoinBinding
	joined.Resources.Resources = slices.Clone(joined.Resources.Resources)
	for _, agent := range r.Plan.Agents {
		b.opened = append(b.opened, agent.Handle)
		joined.Resources.Resources = append(joined.Resources.Resources, launch.ResourceIdentity{OpaqueID: "tmux:v1:pane:%2", Agent: agent.Handle})
		b.children.Add(1)
		go func() {
			defer b.children.Done()
			setErr := func(err error) {
				b.mu.Lock()
				defer b.mu.Unlock()
				if b.err == nil {
					b.err = err
				}
			}
			ticket, err := launch.LoadExecutionTicket(r.Root, agent.Handle)
			if err != nil {
				setErr(err)
				return
			}
			amq, err := os.Executable()
			if err != nil {
				setErr(err)
				return
			}
			args := []string{"__launch-exec", "--root", r.Root.Base(), "--handle", agent.Handle, "--nonce", ticket.LaunchNonce, "--target", ticket.ProviderExecutable}
			if ticket.Execution != nil {
				encoded, encErr := encodeManagedExecutionOptions(*ticket.Execution)
				if encErr != nil {
					setErr(encErr)
					return
				}
				args = append(args, "--"+managedExecutionOptionsFlag, encoded)
			}
			args = append(args, "--")
			args = append(args, ticket.TargetArgv...)
			provider := exec.CommandContext(b.ctx, amq, args...)
			provider.Dir = ticket.Cwd
			provider.Env = append(os.Environ(), cliHelperEnv+"=1", "AMQ_NO_UPDATE_CHECK=1")
			if err := provider.Start(); err != nil {
				setErr(err)
				return
			}
			setErr(provider.Wait())
		}()
	}
	return launch.CreateResult{Outcome: launch.OutcomeCreated, Profile: joined.Profile, Binding: joined}, nil
}

func (b *onLiveBackend) childErr() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}

func TestLaunchOnLiveKeepOpensNewlyDeclaredSeatInRunningLayout(t *testing.T) {
	project, _, _ := prepareTeamLaunchRace(t)
	bin := strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]
	if err := os.Remove(filepath.Join(bin, "claude")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &onLiveBackend{rebootFixtureBackend: &rebootFixtureBackend{}}
	var cancel context.CancelFunc
	backend.ctx, cancel = context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		backend.children.Wait()
	})
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	prepareRebootSession(t, project, "collab", "current")
	backend.inspect = launch.InspectPresent

	cfg, _, err := loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	tester := cfg.Agents[0]
	tester.Handle = "tester"
	cfg.Agents = append(cfg.Agents, tester)
	data, err := launch.MarshalProjectConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(filepath.Join(project, defaultCoopRoot, "collab"), "tester"); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
		out, _, err := captureEnvOutput(t, func() error { return runLaunch(append([]string{"--session", "collab"}, args...)) })
		return out, err
	}

	if _, err := run(); err == nil || !strings.Contains(err.Error(), "amq launch --session collab --on-live keep") {
		t.Fatalf("plain launch = %v", err)
	}
	if out, err := run("--on-live", "keep"); err != nil || backend.childErr() != nil || !slices.Equal(backend.opened, []string{"tester"}) ||
		!strings.Contains(out, "claude: resumed, kept\n") || !strings.Contains(out, "tester: fresh, created\n") {
		t.Fatalf("launch = %v, fake child = %v, opened %v\n%s", err, backend.childErr(), backend.opened, out)
	}
}

// The tab opt-in reaches Focus only from --iterm-tab: an agent's plain launch
// of a running team never opens a terminal tab.
func TestLaunchPassesITermTabOnlyWithTheFlag(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint("flag ", on), func(t *testing.T) {
			_, _, backend := prepareAttachedPhoneLaunch(t)
			t.Setenv("TMUX", "")
			args := []string{"--session", "collab", "--launcher", "tmux", "--json"}
			if on {
				args = append(args, "--iterm-tab")
			}
			if _, _, err := captureEnvOutput(t, func() error { return runLaunch(args) }); err != nil || backend.focused != 1 || backend.focusITermTab != on {
				t.Fatalf("launch = %v, focuses = %d, tab opt-in = %t", err, backend.focused, backend.focusITermTab)
			}
		})
	}
}
