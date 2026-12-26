//go:build darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/registry"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/wakelock"
)

type captureSetupFixture struct {
	rootPath  string
	stateDir  string
	home      string
	candidate registry.Candidate
	native    claude.Session
	server    *ipc.Server
}

func newCaptureSetupFixture(t *testing.T, seats ...string) *captureSetupFixture {
	t.Helper()
	rootPath := testenv.ShortSocketDir(t, "cs")
	if err := fsq.EnsureRootDirs(rootPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rootPath, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(rootPath, "meta", "config.json"), config.Config{Agents: []string{"lead", "team-lead"}}, false); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	for _, env := range []string{"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_HOST_SESSION_ID", "CLAUDECODE", "CLAUDE_CODE_CHILD_SESSION", "AI_AGENT", "CODEX_THREAD_ID", "AMQ_PI_SESSION_ID", "AMQ_MANAGED_SESSION", "AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID"} {
		t.Setenv(env, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("AM_ROOT", rootPath)
	t.Setenv("AM_ME", "user")
	t.Setenv("AMQ_GLOBAL_ROOT", filepath.Join(home, ".amq-global"))
	bin := filepath.Join(home, "bin", "amq-remote")
	if err := os.MkdirAll(filepath.Dir(bin), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("test binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldServiceExecutable := serviceExecutable
	serviceExecutable = func() (string, error) { return bin, nil }
	t.Cleanup(func() { serviceExecutable = oldServiceExecutable })
	t.Setenv("TMPDIR", filepath.Join(home, "tmp"))
	fakeClaudeSocket(t, home, rootPath)
	stateDir := filepath.Join(rootPath, stateDirName)
	raw, err := json.Marshal(map[string]any{"pid": os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	attachment, err := claude.Factory(context.Background(), registry.FactoryConfig{StateDir: stateDir, Target: "cc-owner", Config: raw})
	if err != nil {
		t.Fatal(err)
	}
	store, err := requests.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ep := core.New(core.Config{Store: store})
	ep.Register(attachment)
	server, err := ipc.Listen(stateDir, ep)
	if err != nil {
		t.Fatal(err)
	}
	server.SetRegistrar(liveRegistrar(rootPath, stateDir, "remote", ep))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done; _ = ep.Close(); _ = store.Close() })
	candidate := registry.Candidate{Kind: "claude", Target: "cc-owner", Config: raw}
	native := claude.Session{ID: "sess-abc"}
	oldCandidate := captureOwnerCandidateForSetup
	captureOwnerCandidateForSetup = func(string, string) (registry.Candidate, claude.Session, error) {
		return candidate, native, nil
	}
	t.Cleanup(func() { captureOwnerCandidateForSetup = oldCandidate })
	return &captureSetupFixture{rootPath: rootPath, stateDir: stateDir, home: home, candidate: candidate, native: native, server: server}
}

func (f *captureSetupFixture) call(t *testing.T, seat string) (map[string]any, int, error) {
	t.Helper()
	out, code, err := runInstructionCaptureSetup([]string{"--root", f.rootPath, "--seat", seat, "--json"}, &jsonProbe{})
	result, _ := out.(map[string]any)
	return result, code, err
}

func (f *captureSetupFixture) readConfig(t *testing.T, seat string) instruction.CaptureConfig {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(f.rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(f.rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	cfg, err := instruction.ReadCaptureConfig(root, seat)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func (f *captureSetupFixture) captureGeneration(t *testing.T) ([]byte, os.FileInfo) {
	t.Helper()
	path := filepath.Join(f.rootPath, "agents", "user", ".instruction-capture-generation")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return data, info
}

func requireCaptureGenerationUnchanged(t *testing.T, before []byte, beforeInfo os.FileInfo, after []byte, afterInfo os.FileInfo) {
	t.Helper()
	if !bytes.Equal(before, after) || !os.SameFile(beforeInfo, afterInfo) || !beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
		t.Fatal("owner-evidence generation changed")
	}
}

func TestInstructionCaptureSetupUsesLiveAttachmentAndIsIdempotent(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	out, code, err := fixture.call(t, "lead")
	if err != nil || code != 0 {
		t.Fatalf("setup code=%d err=%v", code, err)
	}
	cfg := fixture.readConfig(t, "lead")
	attachment := out["attachment"].(map[string]any)
	if !cfg.Enabled || cfg.TargetID != "cc-owner" || cfg.NativeSession != "sess-abc" || cfg.Instance != attachment["instance"] {
		t.Fatalf("capture config = %#v, attachment = %#v", cfg, attachment)
	}
	if _, err := os.Stat(filepath.Join(fixture.home, ".amq", "remote", "binding.json")); !os.IsNotExist(err) {
		t.Fatalf("setup created a phone binding: %v", err)
	}
	manifestFile, err := manifest.Load(manifest.DefaultPath(fixture.stateDir))
	if err != nil || len(manifestFile.Adapters) != 1 {
		t.Fatalf("manifest = %#v, err=%v", manifestFile, err)
	}
	hook := out["hook"].(map[string]any)
	if strings.Contains(fmt.Sprint(hook["install_command"]), ".test") || strings.Contains(fmt.Sprint(hook["custom_settings_group"]), ".test") {
		t.Fatalf("hook output uses a temporary test binary: %#v", hook)
	}
	before, beforeInfo := fixture.captureGeneration(t)
	out, code, err = fixture.call(t, "lead")
	if err != nil || code != 0 || out["configuration_changed"] != false {
		t.Fatalf("idempotent setup out=%#v code=%d err=%v", out, code, err)
	}
	manifestFile, err = manifest.Load(manifest.DefaultPath(fixture.stateDir))
	if err != nil || len(manifestFile.Adapters) != 1 {
		t.Fatalf("second run duplicated manifest entry: %#v, %v", manifestFile, err)
	}
	after, afterInfo := fixture.captureGeneration(t)
	requireCaptureGenerationUnchanged(t, before, beforeInfo, after, afterInfo)
}

func TestInstructionCaptureSetupReportsPreviousBinding(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	identity, err := fsq.SnapshotDeliveryRoot(fixture.rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(fixture.rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	old := instruction.CaptureConfig{Schema: instruction.CaptureSchema, Enabled: true, Seat: "lead", RootNamespace: fixture.rootPath,
		Harness: "claude", NativeSession: "old-session", TargetID: "old-target", Instance: "old-instance",
		MaxRecords: instruction.DefaultMaxRecords, MaxAgeSeconds: 100}
	if err := instruction.WriteCaptureConfig(root, old); err != nil {
		t.Fatal(err)
	}
	_ = root.Close()
	out, code, err := fixture.call(t, "lead")
	if err != nil || code != 0 || out["previous_binding"] == nil {
		t.Fatalf("previous binding out=%#v code=%d err=%v", out, code, err)
	}
	cfg := fixture.readConfig(t, "lead")
	if cfg.TargetID != "cc-owner" || cfg.MaxAgeSeconds != 100 {
		t.Fatalf("replacement did not preserve retention: %#v", cfg)
	}
}

func TestInstructionCaptureSetupValidatesRootBeforeCanonicalizing(t *testing.T) {
	for _, row := range []struct {
		name, env, want string
		args            []string
	}{
		{"empty", "", "--root or AM_ROOT is required", []string{"--root", ""}},
		{"relative AM_ROOT", "relative-root", "AM_ROOT must be absolute", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := t.TempDir()
			t.Chdir(base)
			t.Setenv("AM_ROOT", row.env)
			out, code, err := runInstructionCaptureSetup(append(row.args, "--seat", "lead", "--json"), &jsonProbe{})
			if out != nil || code != protocol.ExitUsage || err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("out=%#v code=%d err=%v, want exit 2 with %q", out, code, err, row.want)
			}
			entries, readErr := os.ReadDir(base)
			if readErr != nil || len(entries) != 0 {
				t.Fatalf("validation wrote files: entries=%v err=%v", entries, readErr)
			}
		})
	}
}

func TestInstructionCaptureSetupCanonicalizesSymlinkRoot(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	canonical := fixture.rootPath
	alias := canonical + "-link"
	t.Cleanup(func() { _ = os.Remove(alias) })
	if err := os.Symlink(canonical, alias); err != nil {
		t.Fatal(err)
	}
	fixture.rootPath = alias
	t.Setenv("AM_ROOT", alias)
	out, code, err := fixture.call(t, "lead")
	if err != nil || code != 0 {
		t.Fatalf("symlinked setup code=%d err=%v", code, err)
	}
	cfg := out["configuration"].(instruction.CaptureConfig)
	if cfg.RootNamespace != canonical {
		t.Fatalf("root namespace = %q, want canonical %q", cfg.RootNamespace, canonical)
	}
}

// #2605 review: a disabled capture must stay disabled when setup finishes.
func TestInstructionCaptureSetupRefusesConcurrentDisable(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	if _, code, err := fixture.call(t, "lead"); err != nil || code != 0 {
		t.Fatalf("initial setup code=%d err=%v", code, err)
	}
	oldFeatures := captureEndpointFeatures
	captureEndpointFeatures = func(stateDir string) (ipc.Features, bool, error) {
		identity, err := fsq.SnapshotDeliveryRoot(fixture.rootPath)
		if err != nil {
			t.Fatal(err)
		}
		root, err := fsq.OpenDeliveryRoot(fixture.rootPath, identity)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := instruction.ReadCaptureConfig(root, "lead")
		if err != nil {
			t.Fatal(err)
		}
		cfg.Enabled = false
		if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
			t.Fatal(err)
		}
		_ = root.Close()
		return oldFeatures(stateDir)
	}
	t.Cleanup(func() { captureEndpointFeatures = oldFeatures })
	_, code, err := fixture.call(t, "lead")
	if code == 0 || err == nil || !strings.Contains(err.Error(), "capture was disabled while setup ran; run setup again to enable it") {
		t.Fatalf("concurrent disable code=%d err=%v", code, err)
	}
	if cfg := fixture.readConfig(t, "lead"); cfg.Enabled {
		t.Fatal("setup re-enabled a concurrently disabled capture")
	}
}

// #2605 review: a serve that loses the owner lock must remove only its token.
func TestServeStartupFailureRemovesOnlyLosingSentinel(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	if _, code, err := fixture.call(t, "lead"); err != nil || code != 0 {
		t.Fatalf("setup code=%d err=%v", code, err)
	}
	live := fixture.readConfig(t, "lead").Instance
	mf := manifest.File{SchemaVersion: manifest.SchemaVersion, Adapters: []manifest.Adapter{{Kind: fixture.candidate.Kind, Target: fixture.candidate.Target, Config: fixture.candidate.Config}}}
	raw, err := json.Marshal(mf)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(fixture.stateDir, "losing-manifest.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"serve", "--root", fixture.rootPath, "--manifest", path}, strings.NewReader(""), &stdout, &stderr); code != protocol.ExitActionRequired {
		t.Fatalf("losing serve code=%d stderr=%s", code, stderr.String())
	}
	endpoints := claude.PromptEndpoints(fixture.home, fixture.native.ID)
	if len(endpoints) != 1 || endpoints[0].Instance != live {
		t.Fatalf("sentinels after losing serve = %#v, live %q", endpoints, live)
	}
}

// #2605 review: setup must preserve owner changes made during attachment.
func TestInstructionCaptureSetupPreservesConcurrentOwnerRetention(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	oldFeatures := captureEndpointFeatures
	captureEndpointFeatures = func(stateDir string) (ipc.Features, bool, error) {
		identity, err := fsq.SnapshotDeliveryRoot(fixture.rootPath)
		if err != nil {
			t.Fatal(err)
		}
		root, err := fsq.OpenDeliveryRoot(fixture.rootPath, identity)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := instruction.ReadCaptureConfig(root, "lead")
		if err != nil {
			t.Fatal(err)
		}
		cfg.MaxRecords, cfg.MaxAgeSeconds = 10, 3600
		if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
			t.Fatal(err)
		}
		_ = root.Close()
		return oldFeatures(stateDir)
	}
	t.Cleanup(func() { captureEndpointFeatures = oldFeatures })
	if _, code, err := fixture.call(t, "lead"); err != nil || code != 0 {
		t.Fatalf("setup code=%d err=%v", code, err)
	}
	cfg := fixture.readConfig(t, "lead")
	if cfg.MaxRecords != 10 || cfg.MaxAgeSeconds != 3600 {
		t.Fatalf("concurrent owner retention was lost: %#v", cfg)
	}
}

func TestInstructionCaptureSetupConfiguresSecondSeatWithoutRestart(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	oldCandidate := captureOwnerCandidateForSetup
	captureOwnerCandidateForSetup = func(_ string, seat string) (registry.Candidate, claude.Session, error) {
		candidate := fixture.candidate
		if seat == "team-lead" {
			candidate.Target = "cc-team"
		}
		return candidate, fixture.native, nil
	}
	t.Cleanup(func() { captureOwnerCandidateForSetup = oldCandidate })
	if _, code, err := fixture.call(t, "lead"); err != nil || code != 0 {
		t.Fatalf("first seat code=%d err=%v", code, err)
	}
	if _, code, err := fixture.call(t, "team-lead"); err != nil || code != 0 {
		t.Fatalf("second seat code=%d err=%v", code, err)
	}
	lead, team := fixture.readConfig(t, "lead"), fixture.readConfig(t, "team-lead")
	if !lead.Enabled || !team.Enabled || lead.TargetID != "cc-owner" || team.TargetID != "cc-team" {
		t.Fatalf("two-seat configs: lead=%#v team=%#v", lead, team)
	}
}

// #2605 review: post-attachment refusals must state what remains enabled.
func TestInstructionCaptureSetupRefusesDuplicateTerminal(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	if _, code, err := fixture.call(t, "lead"); err != nil || code != 0 {
		t.Fatalf("first seat code=%d err=%v", code, err)
	}
	before, beforeInfo := fixture.captureGeneration(t)
	_, code, err := fixture.call(t, "team-lead")
	if code == 0 || err == nil || !strings.Contains(err.Error(), `seat "lead"`) {
		t.Fatalf("duplicate terminal code=%d err=%v", code, err)
	}
	for _, want := range []string{"tab is attached", "endpoint runs", "capture settings were not changed", "run setup again"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("post-attachment error omits %q: %v", want, err)
		}
	}
	if cfg := fixture.readConfig(t, "team-lead"); cfg.Enabled {
		t.Fatal("duplicate terminal wrote capture config")
	}
	after, afterInfo := fixture.captureGeneration(t)
	requireCaptureGenerationUnchanged(t, before, beforeInfo, after, afterInfo)
}

func TestInstructionCaptureSetupRefusesEndpointStoppedAfterAttach(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	oldFeatures := captureEndpointFeatures
	captureEndpointFeatures = func(string) (ipc.Features, bool, error) { return ipc.Features{}, false, nil }
	t.Cleanup(func() { captureEndpointFeatures = oldFeatures })
	_, code, err := fixture.call(t, "lead")
	if code == 0 || err == nil || !strings.Contains(err.Error(), "endpoint stopped") {
		t.Fatalf("stopped endpoint code=%d err=%v", code, err)
	}
	if cfg := fixture.readConfig(t, "lead"); cfg.Enabled {
		t.Fatal("stopped endpoint wrote capture config")
	}
}

func TestInstructionCaptureSetupAcceptsEndpointWithoutCaptureMetadata(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	oldFeatures := captureEndpointFeatures
	captureEndpointFeatures = func(string) (ipc.Features, bool, error) { return ipc.Features{}, true, nil }
	t.Cleanup(func() { captureEndpointFeatures = oldFeatures })
	if _, code, err := fixture.call(t, "lead"); err != nil || code != 0 {
		t.Fatalf("older endpoint code=%d err=%v", code, err)
	}
}

func TestInstructionCaptureSetupRejectsNativeMismatch(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	oldCandidate := captureOwnerCandidateForSetup
	captureOwnerCandidateForSetup = func(string, string) (registry.Candidate, claude.Session, error) {
		return fixture.candidate, claude.Session{ID: "different-session"}, nil
	}
	t.Cleanup(func() { captureOwnerCandidateForSetup = oldCandidate })
	_, code, err := fixture.call(t, "lead")
	if code == 0 || err == nil || !strings.Contains(err.Error(), "expected \"different-session\"") {
		t.Fatalf("native mismatch code=%d err=%v", code, err)
	}
	if cfg := fixture.readConfig(t, "lead"); cfg.Enabled {
		t.Fatal("native mismatch wrote capture config")
	}
}

func TestInstructionCaptureSetupReportsPromptRemovedWithoutInstalling(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	settings := filepath.Join(fixture.home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(fixture.home, "amq-remote")
	if _, err := claude.OptInPromptHook(fixture.home, settings, bin); err != nil {
		t.Fatal(err)
	}
	if err := claude.OptOutHook(settings, claude.HookPrompt); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	out, code, err := fixture.call(t, "lead")
	if err != nil || code != 0 {
		t.Fatalf("prompt_removed setup code=%d err=%v", code, err)
	}
	hook := out["hook"].(map[string]any)
	if hook["prompt_removed"] != true || !strings.Contains(hook["note"].(string), "automatic repair will not restore") {
		t.Fatalf("hook output = %#v", hook)
	}
	after, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("setup installed or changed the prompt hook")
	}
}

func TestCaptureOwnerCandidateRequiresWakeOwner(t *testing.T) {
	root := t.TempDir()
	if _, _, err := captureOwnerCandidate(root, "lead"); err == nil || !strings.Contains(err.Error(), "no verified live AMQ wake owner") {
		t.Fatalf("missing wake owner error = %v", err)
	}
}

func writeCaptureSetupWakeLock(t *testing.T, root, seat string, owner launch.HolderIdentity) {
	t.Helper()
	canonical, err := wakelock.CanonicalizeRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	sid, err := syscall.Getsid(owner.PID)
	if err != nil {
		t.Fatal(err)
	}
	lock := wakelock.Lock{PID: os.Getpid(), Root: canonical, Agent: seat,
		Started: time.Now().UTC().Format(time.RFC3339), ResumeSchema: wakelock.ResumeSchemaV2,
		ResumeOwner: &wakelock.Owner{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID, SessionID: sid}}
	data, err := json.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}
	dir := fsq.AgentBase(root, seat)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, wakelock.FileName)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Owner-setup review: a reused PID must not inherit a dead owner's tab.
func TestCaptureOwnerCandidateRefusesReusedPID(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	me, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	writeCaptureSetupWakeLock(t, fixture.rootPath, "lead", me)
	_, session, err := captureOwnerCandidate(fixture.rootPath, "lead")
	if err != nil || session.ID != "sess-abc" {
		t.Fatalf("live owner session=%q err=%v", session.ID, err)
	}
	parent, err := launch.HolderOf(os.Getppid())
	if err != nil {
		t.Fatal(err)
	}
	reused := launch.HolderIdentity{PID: me.PID, ProcessStart: parent.ProcessStart, BootID: me.BootID}
	writeCaptureSetupWakeLock(t, fixture.rootPath, "lead", reused)
	if _, _, err := captureOwnerCandidate(fixture.rootPath, "lead"); err == nil || !strings.Contains(err.Error(), "not live") {
		t.Fatalf("reused PID error = %v", err)
	}
}

func TestCaptureAttachmentInstanceRefusesDuplicateMatches(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".claude", "sessions", "amq-bound", "sess")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"owner-one", "owner-two"} {
		data := []byte(`{"state_dir":"/root/extensions/remote","target":"cc"}`)
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := captureAttachmentInstance("/root/extensions/remote", "cc", "sess"); err == nil || !strings.Contains(err.Error(), "found 2") {
		t.Fatalf("duplicate sentinel error = %v", err)
	}
}

// Owner-setup review: an agent session cannot write capture configuration.
func TestInstructionCaptureSetupRefusesAgentSessionWithoutWrites(t *testing.T) {
	fixture := newCaptureSetupFixture(t)
	t.Setenv("CLAUDECODE", "1")
	_, code, err := fixture.call(t, "lead")
	if code == 0 || err == nil {
		t.Fatalf("agent-session setup code=%d err=%v", code, err)
	}
	if _, statErr := os.Stat(filepath.Join(fixture.rootPath, "agents", "lead", "extensions", "instructions", "capture.json")); !os.IsNotExist(statErr) {
		t.Fatalf("agent-session setup wrote capture config: %v", statErr)
	}
}
