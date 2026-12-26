//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
	"github.com/avivsinai/agent-message-queue/internal/remote/machinecred"
	"github.com/avivsinai/agent-message-queue/internal/remote/mailboxsetup"
)

type launchPhoneOutput struct {
	AggregateCode int `json:"aggregate_code"`
	Agents        []struct {
		Handle    string `json:"handle"`
		PhoneLink *struct {
			State  string `json:"state"`
			Name   string `json:"name,omitempty"`
			Reason string `json:"reason,omitempty"`
		} `json:"phone_link"`
	} `json:"agents"`
}

func prepareAttachedPhoneLaunch(t *testing.T) (project, root string, backend *rebootFixtureBackend) {
	t.Helper()
	project, _ = launchCLIFixture(t, "collab")
	canonicalPhoneHome(t)
	root = filepath.Join(project, defaultCoopRoot, "collab")
	t.Setenv(binding.EnvPath, filepath.Join(os.Getenv("HOME"), ".amq", "remote", "binding.json"))
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	backend = &rebootFixtureBackend{}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"claude"}}, false); err != nil {
		t.Fatal(err)
	}
	prepareRebootSession(t, project, "collab", "current")
	seedPhoneSeatHolder(t, root, "claude")
	backend.inspect = launch.InspectPresent
	return project, root, backend
}

func seedPhoneSeatHolder(t *testing.T, root, handle string) launch.HolderIdentity {
	t.Helper()
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Skip("no process identity on this platform")
	}
	id, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	ticket, err := launch.LoadExecutionTicket(deliveryRoot, handle)
	if err != nil {
		t.Fatalf("load execution ticket for %s: %v", handle, err)
	}
	ticket.ProviderProcess = &holder
	if ticket.TmuxPane != nil {
		ticket.TmuxPane.Exec = holder
	}
	lease, err := launch.AcquireLease(deliveryRoot, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(deliveryRoot, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	baseRoot := filepath.Dir(root)
	baseRootID, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness:    "claude",
		Holder:     holder,
		StartUnix:  1,
		Root:       root,
		BaseRoot:   baseRoot,
		Session:    filepath.Base(root),
		Me:         handle,
		RootID:     rootID,
		BaseRootID: baseRootID,
	}); err != nil {
		t.Fatal(err)
	}
	return holder
}

func runAttachedPhoneLaunch(t *testing.T) (string, launchPhoneOutput, error) {
	t.Helper()
	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--launcher", "tmux", "--json"})
	})
	var out launchPhoneOutput
	if unmarshalErr := json.Unmarshal([]byte(stdout), &out); unmarshalErr != nil {
		t.Fatalf("launch output is not JSON: %v\n%s", unmarshalErr, stdout)
	}
	return stdout, out, err
}

func canonicalPhoneHome(t *testing.T) {
	t.Helper()
	home, err := filepath.EvalSymlinks(os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
}

func enrollFakeMachineAgent(t *testing.T) {
	t.Helper()
	home, err := amqhome.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	pub, err := machinecred.Mint(home)
	if err != nil {
		t.Fatal(err)
	}
	var owner [32]byte
	owner[31] = 7
	tag, err := bodykey.SignAuthTag(owner, pub, bodykey.MachineConditions(time.Now().Add(time.Hour).Unix()))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := machinecred.EncodeGrant(pub, "wss://relay.example", *tag)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := machinecred.Enroll(home, grant); err != nil {
		t.Fatal(err)
	}
}

func TestLaunchLinksSeatToConfiguredPhone(t *testing.T) {
	_, root, _ := prepareAttachedPhoneLaunch(t)
	enrollFakeMachineAgent(t)

	_, first, err := runAttachedPhoneLaunch(t)
	if err != nil || first.AggregateCode != ExitSuccess || len(first.Agents) != 1 {
		t.Fatalf("first launch = %+v, %v", first, err)
	}
	link := first.Agents[0].PhoneLink
	if link == nil || link.State != "linked" || link.Name == "" {
		t.Fatalf("first phone link = %+v", link)
	}
	all, err := binding.List()
	if err != nil || len(all) != 1 {
		t.Fatalf("bindings = %+v, %v", all, err)
	}
	got := all[0]
	wantRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Mailbox() || got.Root != wantRoot || got.Handle != "claude" || got.Name != link.Name || got.Harness != "claude" || got.HarnessSession == "" {
		t.Fatalf("mailbox binding = %+v", got)
	}
	roster, err := config.LoadConfig(filepath.Join(root, "meta", "config.json"))
	if err != nil || strings.Join(roster.Agents, ",") != "claude,buzz" {
		t.Fatalf("roster = %+v, %v", roster, err)
	}

	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only", "--launcher", "tmux", "--json"})
	})
	var second launchPhoneOutput
	if jsonErr := json.Unmarshal([]byte(stdout), &second); jsonErr != nil {
		t.Fatalf("resume output is not JSON: %v\n%s", jsonErr, stdout)
	}
	if err != nil || second.Agents[0].PhoneLink == nil || second.Agents[0].PhoneLink.Name != link.Name {
		t.Fatalf("resume phone link = %+v, %v", second, err)
	}
	all, err = binding.List()
	if err != nil || len(all) != 1 || all[0].Name != link.Name {
		t.Fatalf("bindings after resume = %+v, %v", all, err)
	}
}

// An adapter alias must resolve to its harness before a launch binding is written.
func TestLaunchPhoneLinkResolvesHarnessAlias(t *testing.T) {
	_, root, _ := prepareAttachedPhoneLaunch(t)
	enrollFakeMachineAgent(t)
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".amq", "harnesses.json"), []byte(`{"aliases":{"my-helper":"pi"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agents[0].Adapter = "my-helper"
	cfg.Agents[0].Command[0] = "my-helper"
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	result := launch.ReconcileResult{Outcome: launch.OutcomeAttached,
		Plan:   &launch.Plan{Agents: []launch.AgentPlan{{Handle: "claude", Cwd: root}}},
		Agents: []launch.AgentReconcileResult{{Handle: "claude", ConversationDisposition: launch.DispositionResumed}}}
	linkLaunchPhone(&result, deliveryRoot, cfg)
	all, err := binding.List()
	if err != nil || len(all) != 1 || all[0].Harness != "pi" {
		t.Fatalf("alias binding = %+v, %v", all, err)
	}
}

// Automatic launch must preserve explicit attach evidence for a live binding.
func TestLaunchPreservesAttachBinding(t *testing.T) {
	_, root, _ := prepareAttachedPhoneLaunch(t)
	enrollFakeMachineAgent(t)
	conversationID := phoneConversationID(t, root)
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Skip("no process identity on this platform")
	}
	attached := mailboxsetup.NewBinding(root, "claude")
	attached.Name = "claude-attached"
	attached.Harness = "claude"
	attached.Holder = holder
	attached.HarnessSession = conversationID
	attached.Transcript = "/tmp/" + conversationID + ".jsonl"
	attached.AppServer = binding.AppServerThread{Socket: "/tmp/codex.sock", Thread: "thread"}
	attached.BoundAt = "2026-01-02T03:04:05Z"
	detached := attached
	detached.Name = "claude-detached"
	if err := binding.WriteNamed(detached); err != nil {
		t.Fatal(err)
	}
	if removed, err := binding.Retire(binding.RemovedDetached, detached.Same); err != nil || len(removed) != 1 {
		t.Fatalf("detach = %v, %v", removed, err)
	}
	if err := binding.WriteNamed(attached); err != nil {
		t.Fatal(err)
	}

	_, out, err := runAttachedPhoneLaunch(t)
	if err != nil || out.Agents[0].PhoneLink == nil || out.Agents[0].PhoneLink.Name != attached.Name {
		t.Fatalf("launch = %+v, %v", out, err)
	}
	got, err := binding.ReadNamed(attached.Name)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, attached) {
		t.Fatalf("launch replaced attach evidence\nbefore %+v\nafter  %+v", attached, got)
	}
}

// A fresh conversation replaces an ended attach binding with the new conversation's evidence.
func TestLaunchReplacesBindingForFreshConversation(t *testing.T) {
	_, root, _ := prepareAttachedPhoneLaunch(t)
	enrollFakeMachineAgent(t)
	attached := mailboxsetup.NewBinding(root, "claude")
	attached.Name = "claude-attached"
	attached.Harness = "claude"
	attached.Holder = launch.HolderIdentity{PID: 4242, ProcessStart: "start", BootID: "boot"}
	attached.HarnessSession = "conversation-a"
	attached.Transcript = "/tmp/conversation-a.jsonl"
	attached.AppServer = binding.AppServerThread{Socket: "/tmp/codex.sock", Thread: "thread"}
	if err := binding.WriteNamed(attached); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	const conversationB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	lease, err := launch.AcquireLease(deliveryRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	record := launch.ConversationRecord{Version: launch.ConversationVersion, Handle: "claude", State: launch.CaptureReady,
		LaunchNonce: conversationB, Identity: launch.ConversationIdentity{Provider: launch.ClaudeProvider, ID: conversationB},
		ExecutionEvidence: &launch.ConversationExecutionEvidence{Backend: launch.LauncherTMux, Profile: launch.TmuxProfile().Identity(), Outcome: launch.OutcomeCreated, LaunchNonce: conversationB, ConversationID: conversationB}}
	if err := launch.WriteConversation(deliveryRoot, lease, record); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	result := launch.ReconcileResult{Outcome: launch.OutcomeCreated,
		Plan:   &launch.Plan{Agents: []launch.AgentPlan{{Handle: "claude", ConversationID: conversationB, Cwd: root}}},
		Agents: []launch.AgentReconcileResult{{Handle: "claude", ConversationDisposition: launch.DispositionFresh}}}
	links := linkLaunchPhone(&result, deliveryRoot, cfg)
	got, err := binding.ReadNamed(attached.Name)
	if err != nil || got.HarnessSession != conversationB || links["claude"] == nil {
		t.Fatalf("fresh binding = %+v, links = %+v, %v", got, links, err)
	}
}

// A fresh capture with no ID yet replaces an ended binding with the new live holder.
func TestLaunchFreshCaptureReplacesBinding(t *testing.T) {
	_, root, _ := prepareAttachedPhoneLaunch(t)
	enrollFakeMachineAgent(t)
	liveHolder := seedPhoneSeatHolder(t, root, "claude")
	attached := mailboxsetup.NewBinding(root, "claude")
	attached.Name = "claude-attached"
	attached.Harness = "codex"
	staleHolder := liveHolder
	staleHolder.BootID = "00000000-0000-4000-8000-000000000000"
	if liveHolder.BootID == staleHolder.BootID {
		staleHolder.BootID = "11111111-1111-4111-8111-111111111111"
	}
	attached.Holder = staleHolder
	attached.HarnessSession = "conversation-a"
	attached.Transcript = "/tmp/conversation-a.jsonl"
	attached.AppServer = binding.AppServerThread{Socket: "/tmp/codex.sock", Thread: "thread"}
	if err := binding.WriteNamed(attached); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agents[0].Adapter = launch.CodexProvider
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	lease, err := launch.AcquireLease(deliveryRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	const conversationB = "b0000000-0000-4000-8000-000000000000"
	if err := launch.WriteConversation(deliveryRoot, lease, launch.ConversationRecord{
		Version: launch.ConversationVersion, Handle: "claude", State: launch.CapturePending, LaunchNonce: conversationB,
	}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	result := launch.ReconcileResult{Outcome: launch.OutcomeCreated,
		Plan:   &launch.Plan{Agents: []launch.AgentPlan{{Handle: "claude", Cwd: root}}},
		Agents: []launch.AgentReconcileResult{{Handle: "claude", ConversationDisposition: launch.DispositionFresh}}}
	linkLaunchPhone(&result, deliveryRoot, cfg)
	all, err := binding.List()
	if err != nil || len(all) != 1 {
		t.Fatalf("bindings = %+v, %v", all, err)
	}
	if all[0].Harness != "codex" || all[0].HarnessSession != "" || all[0].Holder != liveHolder {
		t.Fatalf("fresh capture kept old evidence: %+v, want holder %+v", all[0], liveHolder)
	}
}

func phoneConversationID(t *testing.T, root string) string {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	record, err := launch.LoadConversation(deliveryRoot, "claude")
	if err != nil {
		t.Fatal(err)
	}
	return record.Identity.ID
}

func TestLaunchWithoutPhoneSetupWritesNothing(t *testing.T) {
	_, root, _ := prepareAttachedPhoneLaunch(t)

	home, err := amqhome.Dir()
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotTreeDigest(t, home)
	stdout, out, err := runAttachedPhoneLaunch(t)
	if err != nil || out.AggregateCode != ExitSuccess || len(out.Agents) != 1 || out.Agents[0].PhoneLink != nil {
		t.Fatalf("launch = %s, %+v, %v", stdout, out, err)
	}
	if after := snapshotTreeDigest(t, home); after != before {
		t.Fatalf("launch without phone setup changed AMQ home\nbefore %s\nafter  %s", before, after)
	}
	roster, err := config.LoadConfig(filepath.Join(root, "meta", "config.json"))
	if err != nil || strings.Join(roster.Agents, ",") != "claude" {
		t.Fatalf("roster = %+v, %v", roster, err)
	}
}

// A symlinked root must never revive a detached seat; compare canonical root identities.
func TestLaunchPhoneDetachWins(t *testing.T) {
	_, root, _ := prepareAttachedPhoneLaunch(t)
	enrollFakeMachineAgent(t)
	alias := filepath.Join(t.TempDir(), "session-root")
	if err := os.Symlink(root, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	original := mailboxsetup.NewBinding(alias, "claude")
	original.Root = alias
	original.Name = "claude-project-collab"
	original.HarnessSession = "conversation"
	if err := binding.WriteNamed(original); err != nil {
		t.Fatal(err)
	}
	if removed, err := binding.Retire(binding.RemovedDetached, original.Same); err != nil || len(removed) != 1 {
		t.Fatalf("detach = %v, %v", removed, err)
	}

	_, out, err := runAttachedPhoneLaunch(t)
	if err != nil || out.Agents[0].PhoneLink == nil || out.Agents[0].PhoneLink.State != "off" {
		t.Fatalf("launch = %+v, %v", out, err)
	}
	all, err := binding.List()
	if err != nil || len(all) != 0 {
		t.Fatalf("off revived bindings = %+v, %v", all, err)
	}
	roster, err := config.LoadConfig(filepath.Join(root, "meta", "config.json"))
	if err != nil || strings.Join(roster.Agents, ",") != "claude" {
		t.Fatalf("off launch modified roster = %+v, %v", roster, err)
	}
}

// editTicketAfterLeaseRelease writes what a pane child reports, once the parent
// launch released its lease.
func editTicketAfterLeaseRelease(dr *fsq.DeliveryRoot, handle, nonce string, edit func(*launch.ExecutionTicket)) error {
	deadline := time.Now().Add(5 * time.Second)
	lease, err := launch.AcquireLease(dr, nonce)
	for err != nil && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
		lease, err = launch.AcquireLease(dr, nonce)
	}
	if err != nil {
		return err
	}
	if err := lease.LockHandles(handle); err != nil {
		return errors.Join(err, lease.Release())
	}
	ticket, err := launch.LoadExecutionTicket(dr, handle)
	if err != nil {
		return errors.Join(err, lease.Release())
	}
	edit(&ticket)
	return errors.Join(launch.WriteExecutionTicket(dr, lease, ticket), lease.Release())
}

func confirmExecTicket(ticket *launch.ExecutionTicket, holder launch.HolderIdentity) {
	ticket.State, ticket.Reason, ticket.ExecutionProcess = launch.ExecutionAcknowledged, "child_spawn_acknowledged", &holder
	if ticket.LauncherExecutableIdentity == "" {
		ticket.LauncherExecutableIdentity = "launcher-identity"
	}
	if ticket.ProviderExecutableIdentity == "" {
		ticket.ProviderExecutableIdentity = "provider-identity"
	}
}

func publishExecHolderAfterLeaseRelease(t *testing.T, root, handle, nonce string, holder launch.HolderIdentity) {
	t.Helper()
	done := make(chan error, 1)
	t.Cleanup(func() {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("post-lease exec publish: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("timed out waiting for post-lease exec publish")
		}
	})
	go func() {
		id, err := fsq.SnapshotDeliveryRoot(root)
		if err != nil {
			done <- err
			return
		}
		dr, err := fsq.OpenDeliveryRoot(root, id)
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = dr.Close() }()
		if err := editTicketAfterLeaseRelease(dr, handle, nonce, func(ticket *launch.ExecutionTicket) { confirmExecTicket(ticket, holder) }); err != nil {
			done <- err
			return
		}
		rootID, err := fsq.StableTreeIdentity(root)
		if err != nil {
			done <- err
			return
		}
		baseRoot := filepath.Dir(root)
		baseRootID, err := fsq.StableTreeIdentity(baseRoot)
		if err != nil {
			done <- err
			return
		}
		done <- harnessidentity.ExecPublish(harnessidentity.ExecRecord{
			Harness:    "claude",
			Holder:     holder,
			StartUnix:  1,
			Root:       root,
			BaseRoot:   baseRoot,
			Session:    filepath.Base(root),
			Me:         handle,
			RootID:     rootID,
			BaseRootID: baseRootID,
		})
	}()
}

func TestLaunchResumeAllLinksConfiguredPhone(t *testing.T) {
	for _, tc := range []struct {
		name               string
		targeted           bool
		asJSON             bool
		partial            bool
		stillRunningAMQImg bool
	}{
		{name: "all_json", asJSON: true},
		{name: "session_json", targeted: true, asJSON: true},
		{name: "session_text", targeted: true, asJSON: false},
		{name: "partial_all_json", asJSON: true, partial: true},
		{name: "still_running_wrapper", asJSON: true, stillRunningAMQImg: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project, _ := launchCLIFixture(t, "collab")
			canonicalPhoneHome(t)
			root := filepath.Join(project, defaultCoopRoot, "collab")
			t.Setenv(binding.EnvPath, filepath.Join(os.Getenv("HOME"), ".amq", "remote", "binding.json"))
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			if !tc.stillRunningAMQImg {
				fakeAMQ := filepath.Join(bin, "amq")
				if err := os.WriteFile(fakeAMQ, []byte("#!/bin/sh\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				launchAMQPath = func() string { return fakeAMQ }
			} else {
				oldTimeout := resumePhoneOutcomeTimeout
				resumePhoneOutcomeTimeout = 200 * time.Millisecond
				t.Cleanup(func() { resumePhoneOutcomeTimeout = oldTimeout })
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
				return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
			}
			holder, err := launch.HolderOf(os.Getpid())
			if err != nil {
				t.Skip("no process identity on this platform")
			}
			backend := &rebootFixtureBackend{}
			launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
			generation, _ := prepareRebootSession(t, project, "collab", "f1421125-ef57-4914-b4e9-4bf2d1d08950")
			if tc.partial {
				cfg, _, err := loadProjectLaunchConfig()
				if err != nil {
					t.Fatal(err)
				}
				cfg.Agents = append(cfg.Agents, launch.ProjectAgentConfig{
					Handle: "claude2", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: launch.ResumeEnabled,
				})
				raw, err := launch.MarshalProjectConfig(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(project, setupConfigPath), raw, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := fsq.EnsureAgentDirs(root, "claude2"); err != nil {
					t.Fatal(err)
				}
				id, err := fsq.SnapshotDeliveryRoot(root)
				if err != nil {
					t.Fatal(err)
				}
				dr, err := fsq.OpenDeliveryRoot(root, id)
				if err != nil {
					t.Fatal(err)
				}
				req, err := sessionLaunchRequest(project, "collab", dr, cfg)
				if err != nil {
					_ = dr.Close()
					t.Fatal(err)
				}
				req.ResumeOnly = true
				req.Launcher = launch.LauncherAuto
				req.RebootGeneration = generation
				preview, err := launch.PreviewReboot(req)
				_ = dr.Close()
				if err != nil || preview.SemanticDigest == "" {
					t.Fatalf("preview partial resume = %+v, %v", preview, err)
				}
				if err := req.TrustStore.Replace(launch.TrustRecord{SemanticDigest: preview.SemanticDigest}); err != nil {
					t.Fatal(err)
				}
			}
			// Seat publishes its holder only after the parent's launch lease is released.
			backend.afterCreate = func(r launch.CreateRequest) {
				publishExecHolderAfterLeaseRelease(t, root, "claude", r.Plan.Agents[0].LaunchNonce, holder)
			}
			stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
				return wakeProcessInfo{PID: pid, Running: true, StartToken: "12345", BootID: "11111111-1111-1111-1111-111111111111", Executable: "amq"}
			})
			seedResumeTestWake(t, root)
			enrollFakeMachineAgent(t)

			args := []string{"resume", "--all"}
			if tc.targeted {
				args = []string{"resume", "--session", "collab", "--if-generation", generation}
			}
			if tc.asJSON {
				args = append(args, "--json")
			}
			stdout, _, err := captureEnvOutput(t, func() error { return runLaunch(args) })
			if tc.partial {
				if GetExitCode(err) != ExitActionRequired {
					t.Fatalf("partial resume exit = %d (%v), want %d\n%s", GetExitCode(err), err, ExitActionRequired, stdout)
				}
			} else if err != nil {
				t.Fatalf("resume = %s, %v", stdout, err)
			}
			if tc.asJSON {
				var report struct{ Sessions []resumeRow }
				if err := json.Unmarshal([]byte(stdout), &report); err != nil || len(report.Sessions) != 1 {
					t.Fatalf("resume json = %s, %v", stdout, err)
				}
				if tc.partial {
					if report.Sessions[0].Status != "action_required" {
						t.Fatalf("partial resume status = %q, want action_required", report.Sessions[0].Status)
					}
					links := map[string]*phoneLinkResult{}
					for _, seat := range report.Sessions[0].Seats {
						links[seat.Handle] = seat.PhoneLink
					}
					if links["claude"] == nil || links["claude"].State != "linked" {
						t.Fatalf("partial resume claude phone link = %+v, want linked\n%s", links["claude"], stdout)
					}
					if links["claude2"] != nil {
						t.Fatalf("partial resume unstarted seat got phone link = %+v, want nil", links["claude2"])
					}
				} else if tc.stillRunningAMQImg {
					if len(report.Sessions[0].Seats) != 1 {
						t.Fatalf("resume seats = %+v", report.Sessions[0].Seats)
					}
					link := report.Sessions[0].Seats[0].PhoneLink
					if link == nil || link.State != mailboxsetup.StateUnavailable || link.Reason != "execution_unconfirmed" {
						t.Fatalf("still-running-wrapper phone link = %+v, want unavailable/execution_unconfirmed\n%s", link, stdout)
					}
				} else {
					var link *phoneLinkResult
					if tc.targeted {
						link = report.Sessions[0].PhoneLinks["claude"]
					} else {
						if len(report.Sessions[0].Seats) != 1 {
							t.Fatalf("resume seats = %+v", report.Sessions[0].Seats)
						}
						link = report.Sessions[0].Seats[0].PhoneLink
					}
					if link == nil || link.State != "linked" {
						t.Fatalf("resume phone link = %+v", link)
					}
				}
			} else if !strings.Contains(stdout, "  seat claude  phone  ") {
				t.Fatalf("resume text lacks phone line:\n%s", stdout)
			}
			wantRoot, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			all, err := binding.List()
			if tc.stillRunningAMQImg {
				if err != nil || len(all) != 0 {
					t.Fatalf("still-running-wrapper wrote bindings = %+v, %v; want none", all, err)
				}
				return
			}
			if err != nil || len(all) != 1 || all[0].Root != wantRoot || all[0].Handle != "claude" || all[0].Holder != holder {
				t.Fatalf("bindings = %+v, %v", all, err)
			}
		})
	}
}

func TestLinkLaunchPhoneAcceptsDisabledResumePolicy(t *testing.T) {
	_, root, _ := prepareAttachedPhoneLaunch(t)
	enrollFakeMachineAgent(t)
	id, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	cfg := launch.ProjectConfig{Agents: []launch.ProjectAgentConfig{{Handle: "claude", Adapter: launch.ClaudeProvider}}}
	result := launch.ReconcileResult{
		Outcome: launch.OutcomeCreated,
		Plan:    &launch.Plan{Agents: []launch.AgentPlan{{Handle: "claude", Cwd: root}}},
		Agents:  []launch.AgentReconcileResult{{Handle: "claude", ConversationDisposition: launch.DispositionDisabled}},
	}
	links := linkLaunchPhone(&result, deliveryRoot, cfg)
	if links["claude"] == nil || links["claude"].State != "linked" {
		t.Fatalf("disabled resume_policy link = %+v, want linked", links["claude"])
	}
}

func TestLaunchPhoneLinkFailureKeepsLaunchSuccess(t *testing.T) {
	_, _, _ = prepareAttachedPhoneLaunch(t)
	enrollFakeMachineAgent(t)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(binding.EnvPath, filepath.Join(blocker, "binding.json"))

	_, out, err := runAttachedPhoneLaunch(t)
	if err != nil || out.AggregateCode != ExitSuccess || out.Agents[0].PhoneLink == nil || out.Agents[0].PhoneLink.State != "unavailable" {
		t.Fatalf("launch = %+v, %v", out, err)
	}
}
