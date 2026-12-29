//go:build darwin || linux

package cli

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

type declareDuringCreateBackend struct {
	*rebootFixtureBackend
	declare func()
}

func (b declareDuringCreateBackend) Create(request launch.CreateRequest) (launch.CreateResult, error) {
	b.declare()
	return b.rebootFixtureBackend.Create(request)
}

func teamRaceDeclaration(t *testing.T, project string) team.Record {
	t.Helper()
	repo := filepath.Join(project, "repository")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	record, err := team.NewRecord(team.Record{
		Schema: team.SchemaVersion, Name: "collab", Session: "collab", Repo: repo, State: "open", Origin: team.OriginDeclared,
		CreatedUTC: "2026-12-09T20:00:00Z",
		Lead:       team.Seat{Handle: "director", Program: "claude", Model: "lead-model", Worktree: repo},
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func prepareTeamLaunchRace(t *testing.T) (string, string, team.Record) {
	t.Helper()
	project, _ := launchCLIFixture(t, "collab")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	base := filepath.Join(project, defaultCoopRoot)
	t.Setenv(envBaseRoot, base)
	// The owner answers the trust question; a shell with a base pin names
	// the owner handle, as amq env --me user does.
	t.Setenv(envMe, reservedHumanHandle)
	if err := config.WriteConfig(filepath.Join(base, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"claude"}}, false); err != nil {
		t.Fatal(err)
	}
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\ny\ny\n")) }
	return project, base, teamRaceDeclaration(t, project)
}

func TestDeclareAndLaunchAreSerializedByTheSessionLease(t *testing.T) {
	t.Run("declare first refuses launch after lease acquisition", func(t *testing.T) {
		_, base, declaration := prepareTeamLaunchRace(t)
		var declareErr error
		declared := false
		launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
			if !declared {
				declared = true
				declareErr = team.EnsureRecord(base, declaration)
			}
			return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
		}
		backend := &rebootFixtureBackend{}
		launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
		_, _, err := captureEnvOutput(t, func() error {
			return runLaunch([]string{"--session", "collab", "--launcher", "tmux"})
		})
		if declareErr != nil {
			t.Fatalf("declare before launch lease: %v", declareErr)
		}
		if err == nil || !strings.Contains(err.Error(), "is reserved by a declared team") {
			t.Fatalf("launch after declaration = %v", err)
		}
		if backend.created != 0 {
			t.Fatalf("declared session created %d harnesses", backend.created)
		}
		if _, statErr := os.Stat(filepath.Join(base, "collab", "meta", "launch", "binding.json")); !os.IsNotExist(statErr) {
			t.Fatalf("refused launch wrote a binding: %v", statErr)
		}
	})

	t.Run("launch first refuses declare while leased", func(t *testing.T) {
		_, base, declaration := prepareTeamLaunchRace(t)
		launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
			return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
		}
		inner := &rebootFixtureBackend{}
		var declareErr error
		backend := declareDuringCreateBackend{rebootFixtureBackend: inner, declare: func() {
			declareErr = team.EnsureRecord(base, declaration)
		}}
		launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
		amq, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		var children sync.WaitGroup
		childCtx, cancelChild := context.WithCancel(t.Context())
		inner.afterCreate = func(created launch.CreateRequest) {
			children.Add(1)
			go func() {
				defer children.Done()
				agent := created.Plan.Agents[0]
				ticket, loadErr := launch.LoadExecutionTicket(created.Root, agent.Handle)
				if loadErr != nil {
					t.Errorf("load launch ticket: %v", loadErr)
					return
				}
				args := []string{"__launch-exec", "--root", created.Root.Base(), "--handle", agent.Handle, "--nonce", ticket.LaunchNonce, "--target", ticket.ProviderExecutable}
				if ticket.Execution != nil {
					encoded, encErr := encodeManagedExecutionOptions(*ticket.Execution)
					if encErr != nil {
						t.Errorf("encode execution: %v", encErr)
						return
					}
					args = append(args, "--"+managedExecutionOptionsFlag, encoded)
				}
				args = append(append(args, "--"), ticket.TargetArgv...)
				provider := exec.CommandContext(childCtx, amq, args...)
				provider.Dir = ticket.Cwd
				provider.Env = append(os.Environ(), cliHelperEnv+"=1", "AMQ_NO_UPDATE_CHECK=1")
				if _, runErr := provider.CombinedOutput(); runErr != nil && childCtx.Err() == nil {
					t.Errorf("run launch child: %v", runErr)
				}
			}()
		}
		_, _, err = captureEnvOutput(t, func() error {
			return runLaunch([]string{"--session", "collab", "--launcher", "tmux"})
		})
		cancelChild()
		children.Wait()
		if err != nil {
			t.Fatalf("launch before declaration: %v", err)
		}
		if declareErr == nil || !strings.Contains(declareErr.Error(), "a launch is in progress for collab") {
			t.Fatalf("declaration during launch = %v", declareErr)
		}
		if inner.created != 1 {
			t.Fatalf("launch created %d harnesses, want one", inner.created)
		}
		if _, statErr := os.Stat(filepath.Join(base, "collab", "meta", "launch", "binding.json")); statErr != nil {
			t.Fatalf("launch binding = %v", statErr)
		}
		listing, readErr := team.ReadAll(base)
		if readErr != nil || len(listing.Teams) != 0 {
			t.Fatalf("declaration raced into a live launch: records=%+v, error=%v", listing.Teams, readErr)
		}
	})
}
