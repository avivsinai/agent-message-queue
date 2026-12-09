//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// The terminal backend owns only in-memory leaves. Registration, trust,
// conversation planning, binding publication, and batch dispatch are real.
type rebootFixtureBackend struct {
	launch.Commands
	created int
}

func (*rebootFixtureBackend) Detect() launch.DetectResult {
	profile := launch.TmuxProfile()
	return launch.DetectResult{Available: true, Profile: profile, Effective: profile.Capabilities, HostIdentity: "host:test", InstanceIdentity: "socket:test"}
}
func (*rebootFixtureBackend) Inspect(launch.InspectRequest) (launch.InspectResult, error) {
	return launch.InspectResult{Status: launch.InspectAbsent}, nil
}
func (*rebootFixtureBackend) VerifyTerminalsAbsent(context.Context, launch.BindingRecord) error {
	return nil
}
func (b *rebootFixtureBackend) Create(r launch.CreateRequest) (launch.CreateResult, error) {
	b.created++
	d := b.Detect()
	return launch.CreateResult{Outcome: launch.OutcomeCreated, Profile: d.Profile.Identity(), Binding: launch.BindingRecord{
		Version: launch.BindingVersion, Backend: launch.LauncherTMux, LaunchNonce: r.Plan.Agents[0].LaunchNonce,
		Profile: d.Profile.Identity(), HostIdentity: d.HostIdentity, InstanceIdentity: d.InstanceIdentity,
		Resources: launch.ResourceIdentitySet{Version: launch.ResourceSetVersion, Resources: []launch.ResourceIdentity{{OpaqueID: "tmux:v1:pane:%1", Agent: "claude"}}},
	}}, nil
}

// Use the real generated Claude carriers without spawning a provider for detection.
type rebootClaudeAdapter struct{ *launch.ClaudeAdapter }

func (rebootClaudeAdapter) Capabilities(context.Context) launch.AdapterCapabilities {
	return launch.AdapterCapabilities{Provider: launch.ClaudeProvider, Mode: launch.AdapterModeMint, Available: true, Fresh: true, Resume: true, ProviderVersion: "test"}
}

func TestLaunchResumeAllReopensPreviousBootSessions(t *testing.T) {
	one, _ := launchCLIFixture(t, "first")
	two, _ := launchCLIFixture(t, "second", "closed", "legacy", "untrusted", "sibling")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &rebootFixtureBackend{}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	prepare := func(project, session, boot string) {
		t.Helper()
		t.Chdir(project)
		cfg, _, err := loadProjectLaunchConfig()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(project, defaultCoopRoot, session)
		id, err := fsq.SnapshotDeliveryRoot(path)
		if err != nil {
			t.Fatal(err)
		}
		root, err := fsq.OpenDeliveryRoot(path, id)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		req, err := sessionLaunchRequest(project, session, root, cfg)
		if err != nil {
			t.Fatal(err)
		}
		req.Launcher = launch.LauncherTMux
		req.ConfirmTrust = func(launch.Plan, string) (bool, error) { return true, nil }
		first, err := launch.Reconcile(req)
		if err != nil || first.Outcome != launch.OutcomeCreated {
			t.Fatalf("seed %s: %+v, %v", session, first, err)
		}
		binding, err := launch.LoadBinding(root)
		if err != nil {
			t.Fatal(err)
		}
		if !launch.IsBootUUID(binding.BootID) {
			t.Skip("host lacks comparable boot UUID")
		}
		lease, err := launch.AcquireLease(root, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := lease.LockHandles("claude"); err != nil {
			t.Fatal(err)
		}
		binding.BootID = boot
		if err := launch.WriteBinding(root, lease, binding); err != nil {
			t.Fatal(err)
		}
		record := launch.ConversationRecord{Version: launch.ConversationVersion, Handle: "claude", State: launch.CaptureReady, LaunchNonce: binding.LaunchNonce, Identity: launch.ConversationIdentity{Provider: "claude", ID: binding.LaunchNonce}, ExecutionEvidence: &launch.ConversationExecutionEvidence{Backend: binding.Backend, Profile: binding.Profile, Outcome: launch.OutcomeCreated, LaunchNonce: binding.LaunchNonce, ConversationID: binding.LaunchNonce}}
		if err := launch.WriteConversation(root, lease, record); err != nil {
			t.Fatal(err)
		}
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
		if session == "untrusted" {
			if err := os.Remove(req.TrustStore.Path()); err != nil {
				t.Fatal(err)
			}
		}
	}
	const priorBoot = "f1421125-ef57-4914-b4e9-4bf2d1d08950"
	prepare(one, "first", priorBoot)
	prepare(two, "legacy", "")
	prepare(two, "untrusted", priorBoot)
	// A trust confirmation in the same project used to displace the first session.
	prepare(two, "sibling", priorBoot)
	prepare(two, "second", priorBoot)
	seedCreates := backend.created
	for _, dry := range []bool{true, false} {
		args := []string{"resume", "--all", "--json"}
		if dry {
			args = append(args, "--dry-run")
		}
		out, _, err := captureEnvOutput(t, func() error { return runLaunch(args) })
		var report struct{ Sessions []resumeRow }
		if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &report) != nil {
			t.Fatalf("dry=%t: %s %v", dry, out, err)
		}
		want := "started"
		if dry {
			want = "eligible"
		}
		status := map[string]string{}
		for _, r := range report.Sessions {
			status[r.Session] = r.Status
			// The resume review found that preview ignored the saved plan's trust.
			if r.Session == "untrusted" && (r.Status != "action_required" || r.Reason != "untrusted_config_digest") {
				t.Fatalf("dry=%t: %+v", dry, r)
			}
			if r.Session == "legacy" && r.Reason != "binding_boot_id_missing" {
				t.Fatal(r)
			}
		}
		if len(status) != 6 || status["sibling"] != want || status["first"] != want || status["second"] != want || status["closed"] != "skipped" || status["legacy"] != "action_required" {
			t.Fatalf("dry=%t: %s", dry, out)
		}
		expected := seedCreates
		if !dry {
			expected += 3
		}
		if backend.created != expected {
			t.Fatalf("created %d layouts, want %d", backend.created, expected)
		}
	}
	if _, err := os.Stat(filepath.Join(two, defaultCoopRoot, "closed", "meta", "launch", "binding.json")); !os.IsNotExist(err) {
		t.Fatalf("closed binding: %v", err)
	}
}
