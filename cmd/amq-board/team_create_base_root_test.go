package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestTeamPrepareAcceptsSetupSessionRoot(t *testing.T) {
	fakeBin := t.TempDir()
	scripts := map[string]string{
		"claude": "#!/bin/sh\necho '2.1.233 (Claude Code)'\n",
		"tmux":   "#!/bin/sh\nif [ \"$1\" = -V ]; then echo 'tmux 3.5a'; exit 0; fi\nexit 1\n",
	}
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(fakeBin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+"/usr/bin:/bin")
	// Real Prepare refused fresh team creation with base_root_unauthorized
	// when the board asked the session-root project file for parent authority.
	// Observed case: see the PR description in #2715.
	for _, test := range []struct {
		name  string
		amqrc bool
	}{
		{name: "fresh preview without amqrc"},
		{name: "setup session root", amqrc: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTeamCreateTestEnvWithMode(t, "")
			for _, args := range [][]string{{"init", "-q", fixture.project}, {"-C", fixture.project, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "--allow-empty", "-m", "init"}} {
				if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, output)
				}
			}
			plan := fixture.plan
			plan.Launcher = "tmux"
			if test.amqrc {
				amqrc, err := json.Marshal(map[string]string{"root": plan.SessionRoot})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(fixture.project, ".amqrc"), amqrc, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			request, err := teamPrepareRequest(plan, fixture.store, fixture.env)
			if err != nil {
				t.Fatal(err)
			}
			prepared, err := launchapi.Prepare(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			if prepared.Outcome != launchapi.PrepareOutcomeReady && prepared.Outcome != launchapi.PrepareOutcomeActionRequired || prepared.Preview.Target != request.Target {
				t.Fatalf("fresh team Prepare outcome=%q reason=%q target=%+v preview=%+v", prepared.Outcome, prepared.Reason, request.Target, prepared.Preview.Target)
			}
		})
	}
}
