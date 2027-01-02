package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

type launchFixtureAdapter struct {
	name               string
	mode               launch.AdapterMode
	available          bool
	captureUnsupported bool
	reason             string
}

func (a launchFixtureAdapter) Name() string {
	if a.name != "" {
		return a.name
	}
	return launch.ClaudeProvider
}
func (a launchFixtureAdapter) Mode() launch.AdapterMode {
	if a.mode != "" {
		return a.mode
	}
	return launch.AdapterModeMint
}
func (a launchFixtureAdapter) Capabilities(context.Context) launch.AdapterCapabilities {
	return launch.AdapterCapabilities{
		Provider: a.Name(), Mode: a.Mode(), Available: a.available,
		ProviderVersion: "test", Fresh: a.available, Resume: a.available,
		Capture: a.available && a.Mode() == launch.AdapterModeCapture && !a.captureUnsupported, Reason: a.reason,
	}
}
func (a launchFixtureAdapter) PlanFresh(req launch.PlanRequest) (launch.AgentPlan, error) {
	return launch.AgentPlan{
		Handle: req.Handle, Argv: []string{"/usr/bin/true", req.LaunchNonce}, Cwd: req.Cwd,
		AdapterMode: a.Mode(), ResumePolicy: req.ResumePolicy,
		LaunchNonce: req.LaunchNonce, ConversationID: req.LaunchNonce,
		DynamicArgv: []launch.DynamicArg{{Index: 1, Kind: launch.DynamicArgLaunchNonce}},
	}, nil
}
func (launchFixtureAdapter) PlanResume(req launch.ResumeRequest) (launch.AgentPlan, error) {
	return launch.AgentPlan{
		Handle: req.Handle, Argv: []string{"/usr/bin/true", req.Conversation.ID}, Cwd: req.Cwd,
		AdapterMode: launch.AdapterModeMint, ResumePolicy: launch.ResumeEnabled,
		LaunchNonce: req.LaunchNonce, ConversationID: req.Conversation.ID,
		DynamicArgv: []launch.DynamicArg{{Index: 1, Kind: launch.DynamicArgConversationID}},
	}, nil
}
func (launchFixtureAdapter) CaptureIdentity(launch.CaptureRequest) launch.CaptureResult {
	return launch.CaptureResult{State: launch.CaptureUnsupported, Reason: launch.CaptureReasonAdapterMintsIdentity}
}

func launchCLIFixture(t *testing.T, sessions ...string) (string, string) {
	t.Helper()
	project := t.TempDir()
	t.Chdir(project)
	t.Setenv("HOME", t.TempDir())
	for _, key := range []string{envRoot, envBaseRoot, envRootID, envBaseRootID, envSession, envGlobalRoot} {
		value, present := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if present {
				_ = os.Setenv(key, value)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
	for _, key := range sessionguard.AgentSessionMarkers() {
		setOptionalEnv(t, key, "", false)
	}
	setOptionalEnv(t, envMe, "", false)
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	projectConfig := launch.ProjectConfig{
		Schema: launch.ProjectConfigSchema, DefaultSession: sessions[0], Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
		Agents: []launch.ProjectAgentConfig{{Handle: "claude", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: launch.ResumeEnabled}},
	}
	projectData, err := launch.MarshalProjectConfig(projectConfig)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), projectData, 0o600); err != nil {
		t.Fatal(err)
	}
	localData, err := launch.MarshalLocalConfig(launch.LocalConfig{Schema: launch.LocalConfigSchema, LauncherPreference: []string{launch.LauncherCommands}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupLocalConfigPath), localData, 0o600); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(project, defaultCoopRoot)
	if err := fsq.EnsureRootDirs(base); err != nil {
		t.Fatal(err)
	}
	for _, session := range sessions {
		root := filepath.Join(base, session)
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
		if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
			t.Fatal(err)
		}
	}
	state := t.TempDir()
	launchIsTerminal = func() bool { return false }
	launchStateDir = func() (string, error) { return state, nil }
	launchAMQPath = func() string { path, _ := os.Executable(); return path }
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": launchFixtureAdapter{available: true}}, nil
	}
	launchBackends = func() map[string]launch.Backend {
		return map[string]launch.Backend{launch.LauncherCommands: launch.Commands{}}
	}
	launchHostname = func() (string, error) { return "host:test", nil }
	t.Cleanup(func() {
		launchIsTerminal = func() bool { return false }
		launchInput = func() *bufio.Reader { return bufio.NewReader(os.Stdin) }
		launchStateDir = launch.DefaultLaunchStateDir
		launchAMQPath = func() string { path, _ := os.Executable(); return path }
		launchAdapters = defaultLaunchAdapters
		launchBackends = func() map[string]launch.Backend {
			return map[string]launch.Backend{launch.LauncherCommands: launch.Commands{}}
		}
		launchHostname = os.Hostname
	})
	return project, state
}

func TestOutputLaunchResult(t *testing.T) {
	tests := []struct {
		name       string
		version    string
		result     launch.ReconcileResult
		phoneLinks map[string]*phoneLinkResult
		want       string
		checkJSON  bool
	}{
		{
			name:      "declared pi seat names the tagged package remedy for a release",
			version:   "0.260.1",
			checkJSON: true,
			result: launch.ReconcileResult{
				Agents: []launch.AgentReconcileResult{{Handle: "pi", ConversationDisposition: launch.DispositionResumed, PiBridgeNotice: launch.PiBridgeNotice("/missing", "pi")}},
			},
			want: "  pi: resumed\n  pi: AMQ Pi bridge not loaded (no wake or owner channel, no in-place recovery); run pi install git:github.com/avivsinai/agent-message-queue@v0.260.1, then restart the Pi seat\n",
		},
		{
			name:    "declared pi seat names the install guide for a non-release build",
			version: "dev",
			result: launch.ReconcileResult{
				Agents: []launch.AgentReconcileResult{{Handle: "pi", ConversationDisposition: launch.DispositionResumed, PiBridgeNotice: launch.PiBridgeNotice("/missing", "pi")}},
			},
			want: "  pi: resumed\n  pi: AMQ Pi bridge not loaded (no wake or owner channel, no in-place recovery); install the AMQ Pi package using integrations/pi/README.md#install, then restart the Pi seat\n",
		},
		{
			name:   "phone link states",
			result: launch.ReconcileResult{Agents: []launch.AgentReconcileResult{{Handle: "one"}, {Handle: "two"}, {Handle: "three"}}},
			phoneLinks: map[string]*phoneLinkResult{
				"one":   {State: "linked", Name: "one-project-collab"},
				"two":   {State: "off", Name: "two-project-collab"},
				"three": {State: "unavailable", Reason: "binding refused"},
			},
			want: "  one: \n  two: \n  three: \n  one: phone: one-project-collab\n  two: phone: off\n  three: phone: unavailable (binding refused)\n",
		},
		{
			name: "inspect evidence names the blocked live state",
			result: launch.ReconcileResult{Session: "session1", Backend: launch.LauncherTMux,
				Outcome: launch.OutcomeActionRequired, AggregateCode: ExitActionRequired, Reason: "inspect_unknown",
				Evidence: "tmux session $1 carries this launch under another name; rename it back to amq-test or close it",
				Agents:   []launch.AgentReconcileResult{{Handle: "claude", ConversationDisposition: launch.DispositionResumed, Reason: "inspect_unknown"}},
			},
			want: "Session session1: action_required via tmux\n  claude: resumed\nObserved: tmux session $1 carries this launch under another name; rename it back to amq-test or close it\n",
		},
		{
			name: "attached session offers no-client guidance",
			result: launch.ReconcileResult{Session: "accept", Backend: launch.LauncherTMux, Outcome: launch.OutcomeAttached, AggregateCode: ExitSuccess,
				Evidence: "no tmux client is attached; from a terminal outside tmux, run tmux -S /private/accept.sock attach-session -t =amq-project-accept",
				Agents:   []launch.AgentReconcileResult{{Handle: "claude", ConversationDisposition: launch.DispositionResumed}},
			},
			want: "Session accept: attached via tmux\n  claude: resumed\nObserved: no tmux client is attached; from a terminal outside tmux, run tmux -S /private/accept.sock attach-session -t =amq-project-accept\n",
		},
		{
			name: "inspect evidence sanitizes terminal controls",
			result: launch.ReconcileResult{Session: "session1", Reason: "inspect_unknown", AggregateCode: ExitActionRequired,
				Evidence: "tmux session $1\x1b]2;foreign title\arefused\nsecond line",
			},
			want: "Observed: tmux session $1 ]2;foreign title refused second line\n",
		},
		{
			name: "recovery evidence is printed once without aggregate seat repetition",
			result: launch.ReconcileResult{Session: "session1", Backend: launch.LauncherTMux,
				Outcome: launch.OutcomeActionRequired, AggregateCode: ExitActionRequired, Reason: "inspect_unknown",
				Agents: []launch.AgentReconcileResult{
					{Handle: "claude", ConversationDisposition: launch.DispositionResumed, Reason: "inspect_unknown"},
					{Handle: "codex", ConversationDisposition: launch.DispositionFresh, Reason: "inspect_unknown"},
				},
				Recovery: &launch.RecoveryReport{Status: launch.ReclaimIncomplete, Evidence: "partial journal entry"},
			},
			want: "Session session1: action_required via tmux\n  claude: resumed\n  codex: fresh\nRecovery: incomplete: partial journal entry\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			previousVersion := cliVersion
			cliVersion = tt.version
			defer func() { cliVersion = previousVersion }()
			// agent-message-queue-y8bh: the renderer exposed this inspection only through JSON.
			stdout, _, err := captureEnvOutput(t, func() error { return outputLaunchResult(false, tt.result, tt.phoneLinks, nil) })
			if err != nil {
				t.Fatal(err)
			}
			if stdout != tt.want {
				t.Fatalf("output =\n%s\nwant\n%s", stdout, tt.want)
			}
			if tt.checkJSON {
				tt.result.Agents[0].PiBridgeNotice = launch.PiBridgeNotice("/missing", "pi")
				stdout, _, err = captureEnvOutput(t, func() error { return outputLaunchResult(true, tt.result, tt.phoneLinks, nil) })
				if err != nil {
					t.Fatal(err)
				}
				var decoded launch.ReconcileResult
				if err := json.Unmarshal([]byte(stdout), &decoded); err != nil {
					t.Fatal(err)
				}
				if got, want := decoded.Agents[0].PiBridgeNotice, "AMQ Pi bridge not loaded (no wake or owner channel, no in-place recovery); run pi install git:github.com/avivsinai/agent-message-queue@v0.260.1, then restart the Pi seat"; got != want {
					t.Fatalf("JSON Pi bridge notice = %q, want %q", got, want)
				}
			}
			if tt.result.Recovery != nil && strings.Count(stdout, fmt.Sprintf("Recovery: %s: %s", tt.result.Recovery.Status, tt.result.Recovery.Evidence)) != 1 {
				t.Fatalf("recovery evidence should occur exactly once: %q", stdout)
			}
		})
	}
}

// Review finding: maintainer request. A single-seat human refusal names the seat.
func TestLaunchHumanRefusalNamesSeat(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	provider := filepath.Join(project, "claude")
	if err := os.WriteFile(provider, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", project+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": launch.NewClaudeAdapter("claude")}, nil
	}
	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab"})
	})
	want := "claude: provider_project_contained: provider executable resolves inside the project"
	if GetExitCode(err) != ExitActionRequired || err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("refusal = %v, want prefix %q", err, want)
	}
	if !strings.Contains(stdout, "  claude: degraded\n") {
		t.Fatalf("human output = %q, want seat row", stdout)
	}
}

// A launcher typo is a usage error, not a session lookup failure.
func TestLaunchRejectsUnknownLauncher(t *testing.T) {
	err := runLaunchEngine([]string{"--launcher", "ghosty"})
	if GetExitCode(err) != ExitUsage {
		t.Fatalf("error = %v, exit = %d; want usage exit %d", err, GetExitCode(err), ExitUsage)
	}
	for _, want := range []string{"--launcher must be one of", "auto", "tmux", "ghostty", "cmux", "rex", "commands"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want accepted value %q", err, want)
		}
	}
}

// amq launch opened a new window, tab or tmux session without saying so
// (issue #3093). The result line now names where a new layout opens. The
// placement of each row is the one the backend resolves.
func TestOutputLaunchResultSaysWhereANewLayoutOpens(t *testing.T) {
	resolved := func(backend string, requested *launch.Placement) launch.PlacementPreview {
		t.Helper()
		preview, err := launch.ResolvePlacement(backend, requested)
		if err != nil || !preview.Supported {
			t.Fatalf("placement of %s = %+v, %v", backend, preview, err)
		}
		return preview
	}
	for _, tt := range []struct {
		name      string
		backend   string
		outcome   launch.Outcome
		placement launch.PlacementPreview
		joined    bool
		want      string
	}{
		{"ghostty tab", launch.LauncherGhostty, launch.OutcomeCreated, resolved(launch.LauncherGhostty, nil), false, "Session office: created via ghostty in a new tab\n"},
		{"ghostty window", launch.LauncherGhostty, launch.OutcomeCreated, resolved(launch.LauncherGhostty, nil), false, "Session office: created via ghostty in a new window\n"},
		{"rex", launch.LauncherRex, launch.OutcomeCreated, resolved(launch.LauncherRex, nil), false, "Session office: created via rex in a new tab\n"},
		{"rex beside the launching pane", launch.LauncherRex, launch.OutcomeCreated, resolved(launch.LauncherRex, &launch.Placement{Target: launch.PlacementTargetCurrentWindow, Layout: launch.PlacementLayoutColumns, LauncherPane: "block:01234567-89ab-cdef-0123-456789abcdef"}), false, "Session office: created via rex in the current window\n"},
		{"cmux", launch.LauncherCMux, launch.OutcomeCreated, resolved(launch.LauncherCMux, nil), false, "Session office: created via cmux in a new cmux workspace\n"},
		{"tmux", launch.LauncherTMux, launch.OutcomeCreated, resolved(launch.LauncherTMux, nil), false, "Session office: created via tmux in a new tmux session\n"},
		{"tmux new window", launch.LauncherTMux, launch.OutcomeCreated, resolved(launch.LauncherTMux, &launch.Placement{Target: launch.PlacementTargetNewWindow, Layout: launch.PlacementLayoutColumns}), false, "Session office: created via tmux in a new tmux window\n"},
		{"tmux current window", launch.LauncherTMux, launch.OutcomeCreated, resolved(launch.LauncherTMux, &launch.Placement{Target: launch.PlacementTargetCurrentWindow, Layout: launch.PlacementLayoutColumns, LauncherPane: "%1"}), false, "Session office: created via tmux in the current window\n"},
		// The commands launcher prints commands and opens nothing itself.
		{"commands", launch.LauncherCommands, launch.OutcomeCommandsEmitted, resolved(launch.LauncherCommands, nil), false, "Session office: commands_emitted via commands\n"},
		// A seat that joined an open layout opens in that layout.
		{"seat joined an open layout", launch.LauncherGhostty, launch.OutcomeCreated, resolved(launch.LauncherGhostty, nil), true, "Session office: created via ghostty\n"},
		{"layout already open", launch.LauncherGhostty, launch.OutcomeAttached, resolved(launch.LauncherGhostty, nil), false, "Session office: attached via ghostty\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result := launch.ReconcileResult{Session: "office", Backend: tt.backend, Outcome: tt.outcome, Placement: tt.placement, Joined: tt.joined, NewWindow: tt.name == "ghostty window"}
			stdout, _, err := captureEnvOutput(t, func() error { return outputLaunchResult(false, result, nil, nil) })
			if err != nil {
				t.Fatal(err)
			}
			if stdout != tt.want {
				t.Fatalf("output = %q, want %q", stdout, tt.want)
			}
		})
	}
}

// Review finding: a plain first launch must keep the general trust remedy.
func TestLaunchNonInteractiveUntrustedIsExit6AndNoRuntimeWrites(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	root := filepath.Join(project, defaultCoopRoot, "collab")
	stdout, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"--json"}) })
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("exit=%d err=%v output=%s", GetExitCode(err), err, stdout)
	}
	var result launch.ReconcileResult
	if json.Unmarshal([]byte(stdout), &result) != nil || result.AggregateCode != ExitActionRequired || result.Reason != "untrusted_config_digest" || result.Remedy != "the launch plan requires the owner's trust confirmation: run amq launch from an owner terminal outside an agent session and confirm it, or pass a trust_exact_subject decision with --apply from that terminal" {
		t.Fatalf("result=%s", stdout)
	}
	if _, err := os.Stat(filepath.Join(root, "meta", "launch", "conversations", "claude.json")); !os.IsNotExist(err) {
		t.Fatalf("untrusted launch wrote conversation state: %v", err)
	}
}

// Only the owner answers the trust question of amq launch: an agent session
// in a terminal gets exit 5 before the question and saves no trust.
func TestLaunchTrustPromptRefusesAgentSession(t *testing.T) {
	launchCLIFixture(t, "collab")
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
	stateDir, err := launchStateDir()
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotTreeDigest(t, stateDir)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "agent-session")
	stdout, _, err := captureEnvOutput(t, func() error { return runLaunch(nil) })
	if GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "owner-proof writes require an unpinned owner terminal outside an agent session") {
		t.Fatalf("agent answer = exit %d, %v\n%s", GetExitCode(err), err, stdout)
	}
	if strings.Contains(stdout, "Trust this declaration") {
		t.Fatalf("the trust question was asked:\n%s", stdout)
	}
	if snapshotTreeDigest(t, stateDir) != before {
		t.Fatal("refused answer saved trust")
	}
}

// Review finding on #3079: the refusal says that saving launch trust is what
// it refused. It names the first agent-session marker that this shell sets,
// never the marker's value, and says to open a new terminal.
func TestLaunchTrustRefusalNamesTheAgentSessionMarker(t *testing.T) {
	launchCLIFixture(t, "collab")
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
	for _, marker := range sessionguard.AgentSessionMarkers() {
		setOptionalEnv(t, marker, "", false)
	}
	// CODEX_THREAD_ID comes before AMQ_PI_SESSION_ID in the marker list.
	t.Setenv(sessionguard.CodexThreadEnv, "thread-value")
	t.Setenv(sessionguard.PiSessionEnv, "pi-value")
	stdout, _, err := captureEnvOutput(t, func() error { return runLaunch(nil) })
	want := "saving launch trust: owner-proof writes require an unpinned owner terminal outside an agent session: this shell sets CODEX_THREAD_ID, which marks an agent session; open a new terminal"
	if GetExitCode(err) != ExitContextMismatch || err.Error() != want {
		t.Fatalf("refusal = exit %d, %v; want %q\n%s", GetExitCode(err), err, want, stdout)
	}
}

// A plain owner terminal that exports only AM_ROOT, at the session root or
// at its base, still answers the trust question and saves trust.
func TestLaunchTrustPromptAcceptsOwnerWithOnlyAMRoot(t *testing.T) {
	for _, row := range []struct{ name, root string }{{name: "session root", root: "collab"}, {name: "base root"}} {
		t.Run(row.name, func(t *testing.T) {
			project, _ := launchCLIFixture(t, "collab")
			t.Setenv(envRoot, filepath.Join(project, defaultCoopRoot, row.root))
			launchIsTerminal = func() bool { return true }
			launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
			stateDir, err := launchStateDir()
			if err != nil {
				t.Fatal(err)
			}
			before := snapshotTreeDigest(t, stateDir)
			stdout, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"--session", "collab"}) })
			if GetExitCode(err) == ExitContextMismatch || !strings.Contains(stdout, "Trust this declaration") {
				t.Fatalf("owner answer = exit %d, %v\n%s", GetExitCode(err), err, stdout)
			}
			if snapshotTreeDigest(t, stateDir) == before {
				t.Fatalf("owner answer saved no trust: %v\n%s", err, stdout)
			}
		})
	}
}

// Field defect on 0.302.0 (agent-message-queue-fpjm): the refusal of another
// queue advised an option that amq launch refuses.
func TestLaunchPinRefusalAdvisesOnlyOptionsThatLaunchTakes(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab", "other")
	base := filepath.Join(project, defaultCoopRoot)
	t.Setenv(envRoot, filepath.Join(base, "collab"))
	t.Setenv(envBaseRoot, base)
	t.Setenv(envSession, "collab")

	refusal := runLaunch([]string{"--root", filepath.Join(base, "other"), "--dry-run"})
	if GetExitCode(refusal) != ExitContextMismatch {
		t.Fatalf("launch with another root = %v, want exit %d", refusal, ExitContextMismatch)
	}
	_, advice, found := strings.Cut(refusal.Error(), ". Use ")
	if !found {
		t.Fatalf("refusal gives no advice: %v", refusal)
	}
	help, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"--help"}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, word := range strings.Fields(advice) {
		if name, ok := strings.CutPrefix(word, "--"); ok && !strings.Contains(help, "\n  -"+name+" ") && !strings.Contains(help, "\n  -"+name+"\n") {
			t.Errorf("advice names --%s, which amq launch does not take: %s", name, advice)
		}
	}
}

func TestLaunchCloseAcceptsSymlinkedNamedSessionRoot(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	alias := filepath.Join(t.TempDir(), "project-alias")
	if err := os.Symlink(project, alias); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(alias, defaultCoopRoot, "collab")
	pinned, err := openLaunchCloseSession("collab", root)
	if err != nil {
		t.Fatalf("symlinked named session root: %v", err)
	}
	_ = pinned.Close()
}

// Review of agent-message-queue-lo9s: the .amqrc of a launched team selects its
// session folder, and launch close then looked for the session below itself.
func TestLaunchCloseFromProjectThatSelectsItsSession(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab", "work/collab")
	base := filepath.Join(project, defaultCoopRoot)
	for selected, root := range map[string]string{
		"collab": filepath.Join(base, "collab"),
		"work":   filepath.Join(base, "work", "collab"), // an own base below .agent-mail
	} {
		data, err := json.Marshal(map[string]string{"root": filepath.Join(base, selected)})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(project, ".amqrc"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, explicit := range []string{"", root} {
			pinned, err := openLaunchCloseSession("collab", explicit)
			if err != nil {
				t.Fatalf("session of the project that selects %s with --root %q: %v", selected, explicit, err)
			}
			if !sameTreeIdentity(pinned.Base(), root) {
				t.Errorf("project that selects %s closes %s", selected, pinned.Base())
			}
			_ = pinned.Close()
		}
	}
}

func TestLaunchCloseFromSymlinkPreservesEnvSessionPin(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	alias := filepath.Join(t.TempDir(), "project-alias")
	if err := os.Symlink(project, alias); err != nil {
		t.Fatal(err)
	}
	t.Chdir(alias)
	t.Setenv("PWD", alias)
	stdout, _, err := captureEnvOutput(t, func() error { return runEnv([]string{"--session", "collab", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var env envOutput
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatal(err)
	}
	if env.Root != filepath.Join(alias, defaultCoopRoot, "collab") || env.BaseRoot != filepath.Join(alias, defaultCoopRoot) {
		t.Fatalf("env did not retain project alias: root=%s base=%s", env.Root, env.BaseRoot)
	}
	for key, value := range map[string]string{envRoot: env.Root, envRootID: env.RootID,
		envBaseRoot: env.BaseRoot, envBaseRootID: env.BaseRootID, envSession: env.SessionName} {
		t.Setenv(key, value)
	}
	pinned, err := openLaunchCloseSession("collab", "")
	if err != nil {
		t.Fatalf("env-rooted session selection: %v", err)
	}
	_ = pinned.Close()
}

// agent-message-queue-cxgm.7: a queue outside every project folder, as in a
// container, is named only by the managed session pin.
func TestLaunchCloseOpensPinnedQueueOutsideProject(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Windows pins no session tree identity")
	}
	base := filepath.Join(t.TempDir(), "queue")
	root := filepath.Join(base, "collab")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatal(err)
	}
	// The filesystem root has no project configuration above it.
	t.Chdir(string(filepath.Separator))
	t.Setenv("HOME", t.TempDir())
	t.Setenv(envGlobalRoot, "")
	rootID, baseID := treeIdentityTokens(root, base)
	pin := map[string]string{envRoot: root, envRootID: rootID, envBaseRoot: base,
		envBaseRootID: baseID, envSession: "collab", envMe: "claude"}
	for key, value := range pin {
		t.Setenv(key, value)
	}

	pinned, err := openLaunchCloseSession("collab", "")
	if err != nil {
		t.Fatalf("pinned queue: %v", err)
	}
	if !sameTreeIdentity(pinned.Base(), root) {
		t.Errorf("opened %s, want %s", pinned.Base(), root)
	}
	_ = pinned.Close()

	t.Setenv(envBaseRootID, rootID)
	if _, err := openLaunchCloseSession("collab", ""); GetExitCode(err) != ExitContextMismatch {
		t.Errorf("wrong base identity: %v", err)
	}
	for key := range pin {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := openLaunchCloseSession("collab", ""); GetExitCode(err) != ExitNotFound {
		t.Errorf("no pin: %v", err)
	}
}

func TestLaunchCloseAlreadyClosed(t *testing.T) {
	launchCLIFixture(t, "collab")
	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--if-generation", "previous", "--json"})
	})
	var got struct{ Schema, Outcome, Binding string }
	if err != nil || json.Unmarshal([]byte(stdout), &got) != nil || got.Schema != "amq/launch-close/v1" || got.Outcome != "already_closed" || got.Binding != "absent" {
		t.Fatalf("close: %v, output %q", err, stdout)
	}
}

func TestLaunchCloseRefusesJournalWithoutBinding(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	root := filepath.Join(project, defaultCoopRoot, "collab")
	journal := launch.JournalPath(root)
	if err := os.MkdirAll(filepath.Dir(journal), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"close", "--root", root, "--json"}) })
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("unresolved journal: %s, %v", output, err)
	}
	data, err := os.ReadFile(journal)
	if err != nil || string(data) != "{" {
		t.Fatalf("journal changed: %q, %v", data, err)
	}
}

func TestLaunchCloseRefusesActiveWake(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	root := filepath.Join(project, defaultCoopRoot, "collab")
	pinned, err := openLaunchCloseSession("collab", root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pinned.Close() }()
	lease, err := launch.AcquireLease(pinned, "")
	if err != nil {
		t.Fatal(err)
	}
	binding := launch.BindingRecord{Version: 1, Backend: launch.LauncherTMux, HostIdentity: "host", InstanceIdentity: "instance", Profile: "tmux", LaunchNonce: "generation", Resources: launch.ResourceIdentitySet{Version: 1, Resources: []launch.ResourceIdentity{{Agent: "claude", OpaqueID: "tmux:v1:pane:%1"}}}}
	if err := launch.WriteBinding(pinned, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	launchBackends = launch.DefaultBackends
	const pid = 4242
	const path = "/example/amq"
	writeWakeLockForTest(t, root, "claude", wakeLock{PID: pid, ProcessStart: "start", Executable: path})
	stubInspectWakeProcess(t, func(int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "start", Executable: path, Args: []string{path, "wake", "--root", root, "--me", "claude"}}
	})
	out, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"close", "--session", "collab", "--json"}) })
	var got launch.LayoutCloseResult
	if GetExitCode(err) != 6 || json.Unmarshal([]byte(out), &got) != nil || got.Reason != "wake_active_or_unverified" || got.Binding != "retained" || len(got.Targets) != 1 || got.Targets[0].Outcome != "refused" {
		t.Fatalf("active wake: %s, %v", out, err)
	}
}

// A malformed close flag previously prepended help text to the JSON error.
func TestLaunchCloseUnknownFlagEmitsOneJSONDocument(t *testing.T) {
	out, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"close", "--unknown", "--json"}) })
	var result launch.LayoutCloseResult
	if GetExitCode(err) != ExitUsage || json.Unmarshal([]byte(out), &result) != nil || result.ExitCode != ExitUsage {
		t.Fatalf("usage error: %v, output %q", err, out)
	}
}

// Issue #2496: help omitted the interactive backends.
func TestLaunchHelpListsBackends(t *testing.T) {
	out, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"--help"}) })
	if err != nil || !strings.Contains(out, "auto, cmux, ghostty, rex, tmux, commands") {
		t.Fatalf("launcher help: %v\n%s", err, out)
	}
}
