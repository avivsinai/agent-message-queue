//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type nativeStopPiAdapter struct{ *launch.PiAdapter }

func (nativeStopPiAdapter) Capabilities(context.Context) launch.AdapterCapabilities {
	return launch.AdapterCapabilities{
		Provider: launch.PiProvider, Mode: launch.AdapterModeMint,
		Available: true, Fresh: true, Resume: true, ProviderVersion: "test",
	}
}

// Review finding: native model replacement asserted StopLive only through a
// fake stop plan, leaving the production planner and real process exit unproven.
func TestLaunchSeatReplaceNativePiStopUsesProductionPlanner(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	bin := t.TempDir()
	piBin := filepath.Join(bin, "pi")
	if err := os.WriteFile(piBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	declaration := []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"coder","adapter":"pi","command":["pi","--model","old"],"resume_policy":"resume"}]}`)
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), declaration, 0o600); err != nil {
		t.Fatal(err)
	}

	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	holder, exit := startCloseStopSeat(t)
	sock := filepath.Join(t.TempDir(), "tmux.sock")
	t.Setenv("TMUX", sock+",1,0")
	fakeTmux := filepath.Join(bin, "tmux")
	const (
		nonce          = "019c5a10-75d8-7eef-8db7-5ee77f70eaa5"
		conversationID = "019c5a10-75d8-7eef-8db7-5ee77f70eabc"
	)
	line := fmt.Sprintf("$1|@1|%%1|coder|%s|%s|%d|%d|0||on|1000|1", nonce, nonce, self.PID, holder.PID)
	if err := os.WriteFile(fakeTmux, []byte("#!/bin/sh\nprintf '%s\\n' '"+line+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	previousBackends, previousAdapters := launchBackends, launchAdapters
	launchBackends = func() map[string]launch.Backend {
		return map[string]launch.Backend{launch.LauncherTMux: launch.NewTmuxBackend(fakeTmux)}
	}
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{launch.PiProvider: nativeStopPiAdapter{launch.NewPiAdapter(piBin)}}, nil
	}
	t.Cleanup(func() {
		launchBackends, launchAdapters = previousBackends, previousAdapters
	})

	root := filepath.Join(project, defaultCoopRoot, "collab")
	if err := fsq.EnsureAgentDirs(root, "coder"); err != nil {
		t.Fatal(err)
	}
	pinned, err := openLaunchCloseSession("collab", root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pinned.Close() })
	lease, err := launch.AcquireLease(pinned, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("coder"); err != nil {
		t.Fatal(err)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	binding := launch.BindingRecord{
		Version: launch.BindingVersion, Backend: launch.LauncherTMux, LaunchNonce: nonce,
		Profile: launch.TmuxProfile().Identity(), BootID: self.BootID,
		HostIdentity: host, InstanceIdentity: "tmux-socket:" + sock,
		Resources: launch.ResourceIdentitySet{Version: launch.ResourceSetVersion, Resources: []launch.ResourceIdentity{
			{OpaqueID: "tmux:v1:session:$1:collab"},
			{OpaqueID: fmt.Sprintf("tmux:v1:epoch:%d", self.PID)},
			{OpaqueID: "tmux:v1:server-start:1000"},
			{OpaqueID: "tmux:v1:pane:%1", Agent: "coder"},
		}},
	}
	if err := launch.WriteBinding(pinned, lease, binding); err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle: "coder", LaunchNonce: nonce, Mode: launch.AdapterModeMint,
		Provider: launch.PiProvider, ProviderVersion: "test", ConversationID: conversationID,
		Backend: launch.LauncherTMux, Profile: binding.Profile,
		ProjectRoot: project, SessionRoot: root, Cwd: project,
		ProviderExecutable: piBin, AMQExecutable: launchAMQPath(),
		TargetArgv:     []string{piBin, "--model", "old", "--session-id", conversationID},
		DynamicArgv:    []launch.DynamicArg{{Index: 4, Kind: launch.DynamicArgConversationID}},
		DeclaredInputs: &launch.DeclaredConversationInputs{},
		State:          launch.ExecutionAcknowledged, Reason: "acknowledged",
	})
	if err != nil {
		t.Fatal(err)
	}
	ticket.RecoverExitedSeat = true
	ticket.TmuxPane = &launch.TmuxSeatProcess{
		Session: "$1", Window: "@1", Pane: "%1", LayoutNonce: nonce,
		Server: self, PaneProcess: holder, Exec: holder,
	}
	if err := launch.WriteExecutionTicket(pinned, lease, ticket); err != nil {
		t.Fatal(err)
	}
	conversation := launch.ConversationRecord{
		Version: launch.ConversationVersion, Handle: "coder", State: launch.CaptureReady, LaunchNonce: nonce,
		Identity: launch.ConversationIdentity{Provider: launch.PiProvider, ID: conversationID},
		ExecutionEvidence: &launch.ConversationExecutionEvidence{
			Backend: launch.LauncherTMux, Profile: binding.Profile, Outcome: launch.OutcomeCreated,
			LaunchNonce: nonce, ConversationID: conversationID,
		},
	}
	if err := launch.WriteConversation(pinned, lease, conversation); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}

	bridgeDir := filepath.Join(root, "agents", "coder", "extensions", "pi-bridge")
	if err := os.MkdirAll(bridgeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	liveness, err := json.Marshal(map[string]any{
		"protocol": "amq:pi-bridge:v1", "live": true, "at": time.Now().UTC().Format(time.RFC3339Nano),
		"pid": holder.PID, "process_start": holder.ProcessStart, "surface": "tui",
		"session_generation": "4e357c5d-876b-453b-b521-cce00a49c6ad", "session_id": conversationID,
		"bridge_revision": 11,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bridgeDir, "bridge.liveness"), liveness, 0o600); err != nil {
		t.Fatal(err)
	}
	asked := 0
	previousStop := stopPiSeat
	stopPiSeat = func(_ context.Context, _, handle string, pid int, _ time.Time) (string, error) {
		if handle != "coder" || pid != holder.PID {
			t.Errorf("stop target = handle %q pid %d, want coder pid %d", handle, pid, holder.PID)
		}
		asked++
		exit()
		return "", nil
	}
	t.Cleanup(func() { stopPiSeat = previousStop })

	replace := func(dry bool) (launch.SeatReplaceResult, error) {
		return executeLaunchSeatReplaceWith("collab", "", "coder", "", true, "provider/new-model", dry, true, 150*time.Millisecond, false, true, true, launch.ReplaceSeat)
	}
	preview, err := replace(true)
	if err != nil || preview.Reason != "untrusted_config_digest" || preview.TrustDigest == "" {
		detail := ""
		if preview.Remedy != nil {
			detail = *preview.Remedy
		}
		t.Fatalf("trust preview = %+v, err=%v, detail=%s", preview, err, detail)
	}
	stateDir, err := launchStateDir()
	if err != nil {
		t.Fatal(err)
	}
	trust, err := launch.OpenSessionTrustStore(stateDir, project, "", root)
	if err != nil {
		t.Fatal(err)
	}
	if err := trust.Replace(launch.TrustRecord{SemanticDigest: preview.TrustDigest}); err != nil {
		t.Fatal(err)
	}
	result, err := replace(false)
	if err != nil {
		t.Fatal(err)
	}
	if result.ExitCode != ExitActionRequired || result.Reason != "stop_indeterminate" ||
		result.Target.StopSeam != launch.StopSeamPiBridge || result.Target.StopState != "stopped" || asked != 1 {
		t.Fatalf("native replacement = %+v, stop calls=%d", result, asked)
	}
	if state, why := launch.InspectHolder(holder); state != launch.LeaseStale {
		t.Fatalf("seat child still runs after production stop: state=%s (%s)", state, why)
	}
}
