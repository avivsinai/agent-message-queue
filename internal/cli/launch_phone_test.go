//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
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
	dir := filepath.Join(home, "remote", "machine", "pending")
	key, err := bodykey.Mint(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, filepath.Join(filepath.Dir(dir), key.PublicKeyHex())); err != nil {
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

// Review finding: pre-merge review of this change found that add-only preservation kept an ended conversation after a fresh launch; replace its evidence with the new conversation's.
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
	attached.Holder = launch.HolderIdentity{PID: liveHolder.PID, ProcessStart: liveHolder.ProcessStart + "-old", BootID: liveHolder.BootID}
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
}

func TestLaunchResumeAllLinksConfiguredPhone(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	canonicalPhoneHome(t)
	root := filepath.Join(project, defaultCoopRoot, "collab")
	t.Setenv(binding.EnvPath, filepath.Join(os.Getenv("HOME"), ".amq", "remote", "binding.json"))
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
	prepareRebootSession(t, project, "collab", "f1421125-ef57-4914-b4e9-4bf2d1d08950")
	seedPhoneSeatHolder(t, root, "claude")
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "12345", BootID: "11111111-1111-1111-1111-111111111111", Executable: "amq"}
	})
	seedResumeTestWake(t, root)
	enrollFakeMachineAgent(t)

	stdout, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"resume", "--all", "--json"}) })
	var report struct{ Sessions []resumeRow }
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || len(report.Sessions) != 1 || len(report.Sessions[0].Seats) != 1 {
		t.Fatalf("resume = %s, %v", stdout, err)
	}
	link := report.Sessions[0].Seats[0].PhoneLink
	if link == nil || link.State != "linked" {
		t.Fatalf("resume phone link = %+v", link)
	}
	wantRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	all, err := binding.List()
	if err != nil || len(all) != 1 || all[0].Root != wantRoot || all[0].Handle != "claude" {
		t.Fatalf("bindings = %+v, %v", all, err)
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
