//go:build darwin || linux

package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// Regression (codex-lead review of 1ea75e8f): `amq launch seat replace --json` on a
// terminal must not emit an interactive trust prompt to stdout; it must fail closed
// with a single valid JSON document reporting untrusted_config_digest.
func TestLaunchSeatReplaceJSONDoesNotPromptOnTerminal(t *testing.T) {
	project, _ := launchCLIFixture(t, "demo")
	bin := t.TempDir()
	claudeBin := filepath.Join(bin, "claude")
	if err := os.WriteFile(claudeBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	deadHolder := deadSeatHolderForTest(t)
	nonce := "019c5a10-75d8-7eef-8db7-5ee77f70eabb"
	sock := filepath.Join(t.TempDir(), "tmux.sock")
	t.Setenv("TMUX", sock+",1,0")

	fakeTmux := filepath.Join(bin, "tmux")
	line := fmt.Sprintf("$1|@1|%%1|claude|%s|%s|%d|%d|1|12345|on|1000|1", nonce, nonce, self.PID, deadHolder.PID)
	if err := os.WriteFile(fakeTmux, []byte("#!/bin/sh\nprintf '%s\\n' '"+line+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	prevBackends := launchBackends
	prevAdapters := launchAdapters
	prevTerm := launchIsTerminal
	prevInput := launchInput
	t.Cleanup(func() {
		launchBackends = prevBackends
		launchAdapters = prevAdapters
		launchIsTerminal = prevTerm
		launchInput = prevInput
	})
	launchBackends = func() map[string]launch.Backend {
		return map[string]launch.Backend{launch.LauncherTMux: launch.NewTmuxBackend(fakeTmux)}
	}
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }

	sessionRoot := filepath.Join(project, defaultCoopRoot, "demo")
	id, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := fsq.OpenDeliveryRoot(sessionRoot, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pinned.Close() }()

	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	lease, err := launch.AcquireLease(pinned, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	binding := launch.BindingRecord{
		Version:          launch.BindingVersion,
		Backend:          launch.LauncherTMux,
		LaunchNonce:      nonce,
		Profile:          launch.TmuxProfile().Identity(),
		BootID:           self.BootID,
		HostIdentity:     host,
		InstanceIdentity: "tmux-socket:" + sock,
		Resources: launch.ResourceIdentitySet{
			Version: launch.ResourceSetVersion,
			Resources: []launch.ResourceIdentity{
				{OpaqueID: "tmux:v1:session:$1:demo"},
				{OpaqueID: fmt.Sprintf("tmux:v1:epoch:%d", self.PID)},
				{OpaqueID: "tmux:v1:start:1000"},
				{OpaqueID: "tmux:v1:pane:%1", Agent: "claude"},
			},
		},
	}
	if err := launch.WriteBinding(pinned, lease, binding); err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle:             "claude",
		LaunchNonce:        nonce,
		Mode:               launch.AdapterModeMint,
		Provider:           launch.ClaudeProvider,
		ConversationID:     "019c5a10-75d8-7eef-8db7-5ee77f70eabc",
		Backend:            launch.LauncherTMux,
		Profile:            binding.Profile,
		ProjectRoot:        project,
		SessionRoot:        pinned.Base(),
		Cwd:                project,
		ProviderExecutable: claudeBin,
		AMQExecutable:      launchAMQPath(),
		TargetArgv:         []string{claudeBin, "--session-id", "019c5a10-75d8-7eef-8db7-5ee77f70eabc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ticket.RecoverExitedSeat = true
	ticket.State = launch.ExecutionAcknowledged
	ticket.Reason = "acknowledged"
	ticket.TmuxPane = &launch.TmuxSeatProcess{
		Session:     "$1",
		Window:      "@1",
		Pane:        "%1",
		LayoutNonce: nonce,
		Server:      self,
		PaneProcess: deadHolder,
		Exec:        deadHolder,
	}
	if err := launch.WriteExecutionTicket(pinned, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}

	jsonOut, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "replace", "--session", "demo", "--handle", "claude", "--json"})
	})
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("exit=%d err=%v out=%q, want ExitActionRequired", GetExitCode(err), err, jsonOut)
	}
	if strings.Contains(jsonOut, "Launch plan") {
		t.Fatalf("--json wrote interactive trust prompt to stdout: %q", jsonOut)
	}
	var payload launch.SeatReplaceResult
	if decErr := json.Unmarshal([]byte(jsonOut), &payload); decErr != nil {
		t.Fatalf("stdout is not a single valid JSON object (%v): %q", decErr, jsonOut)
	}
	if payload.Reason != "untrusted_config_digest" || payload.ExitCode != ExitActionRequired || !payload.ActionRequired {
		t.Fatalf("unexpected JSON payload = %+v", payload)
	}
}
