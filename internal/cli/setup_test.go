package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

func TestDefaultSetupHarnessAdapters(t *testing.T) {
	for _, name := range []string{launch.AgyProvider, launch.OpenCodeProvider} {
		t.Run(name, func(t *testing.T) {
			for _, adapter := range defaultSetupHarnessAdapters() {
				if adapter.Name() == name {
					return
				}
			}
			t.Fatalf("setup has no %s adapter", name)
		})
	}
}

type setupFixtureAdapter struct{ name string }

type setupValidatingFixtureAdapter struct {
	setupFixtureAdapter
	validator launch.CommittedConfigValidator
}

func (a setupValidatingFixtureAdapter) ValidateCommittedConfig(request launch.CommittedConfigRequest) error {
	return a.validator.ValidateCommittedConfig(request)
}

func (a setupFixtureAdapter) Name() string             { return a.name }
func (a setupFixtureAdapter) Mode() launch.AdapterMode { return launch.AdapterModeMint }
func (a setupFixtureAdapter) Capabilities(context.Context) launch.AdapterCapabilities {
	return launch.AdapterCapabilities{
		Provider: a.name, Mode: a.Mode(), Available: true, Executable: "/outside/" + a.name,
		ProviderVersion: "test", Fresh: true, Resume: true,
	}
}
func (a setupFixtureAdapter) PlanFresh(launch.PlanRequest) (launch.AgentPlan, error) {
	return launch.AgentPlan{}, errors.New("not used")
}
func (a setupFixtureAdapter) PlanResume(launch.ResumeRequest) (launch.AgentPlan, error) {
	return launch.AgentPlan{}, errors.New("not used")
}
func (a setupFixtureAdapter) CaptureIdentity(launch.CaptureRequest) launch.CaptureResult {
	return launch.CaptureResult{State: launch.CaptureUnsupported}
}
func (a setupFixtureAdapter) ValidateCommittedConfig(launch.CommittedConfigRequest) error {
	return nil
}

func TestSetupRootBaseAndExistingSession(t *testing.T) {
	for _, tc := range []struct {
		name, hub                    string
		existing, configured, direct bool
	}{
		{name: "base", hub: "hub"},
		{name: "known_session", hub: ".agent-mail", existing: true, direct: true},
		{name: "configured_session", hub: "hub", existing: true, configured: true, direct: true},
		{name: "generic_session", hub: "hub", existing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupProjectFixture(t, "claude")
			base := filepath.Join(t.TempDir(), tc.hub)
			root := base
			wantSession := filepath.Join(base, "team")
			if tc.configured {
				data, err := json.Marshal(amqrc{Root: base})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(filepath.Dir(base), ".amqrc"), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.existing {
				if err := fsq.EnsureRootDirs(base); err != nil {
					t.Fatal(err)
				}
				var err error
				root, err = provisionNewNamedSession(base, "team", nil, []string{"worker"})
				if err != nil {
					t.Fatal(err)
				}
				wantSession = filepath.Join(root, "team")
				if tc.direct {
					wantSession = root
				}
			}
			t.Setenv(envRoot, root)
			t.Setenv(envBaseRoot, base)
			t.Setenv(envSession, "team")
			args := []string{"-y", "--root", root, "--agents", "worker=claude", "--default-session", "team", "--launcher-preference", "commands", "--json"}
			output, err := captureEnvStdout(t, func() error { return runSetup(args) })
			if err != nil {
				t.Fatal(err)
			}
			var result setupResult
			if err := json.Unmarshal([]byte(output), &result); err != nil {
				t.Fatal(err)
			}
			// PR #2719 review: a later unpinned launch must resolve the same
			// session without relying on setup's environment.
			for _, key := range []string{envRoot, envBaseRoot, envSession} {
				if err := os.Unsetenv(key); err != nil {
					t.Fatal(err)
				}
			}
			resolvedRoot, routed, err := resolveMailboxRoot(&commonFlags{Root: root}, "team")
			if err != nil || !routed || !sameTreeIdentity(resolvedRoot, wantSession) {
				t.Fatalf("unpinned session resolution = %q, routed=%t, err=%v; want %q", resolvedRoot, routed, err, wantSession)
			}
			foundProvision := false
			for _, change := range result.Preview.Changes {
				if change.Action == "ensure queue and roster mailboxes" {
					foundProvision = true
					if change.Path != wantSession {
						t.Fatalf("provision path = %q, want %q", change.Path, wantSession)
					}
				}
			}
			if !foundProvision {
				t.Fatalf("missing provision change: %#v", result.Preview.Changes)
			}
			if _, err := os.Lstat(filepath.Join(wantSession, "team")); !os.IsNotExist(err) {
				t.Fatalf("nested session exists at %s", filepath.Join(wantSession, "team"))
			}
			if err := validateSetupMailbox(wantSession, "worker"); err != nil {
				t.Fatal(err)
			}
			if tc.direct {
				secondOutput, err := captureEnvStdout(t, func() error { return runSetup(args) })
				if err != nil {
					t.Fatal(err)
				}
				var second setupResult
				if err := json.Unmarshal([]byte(secondOutput), &second); err != nil || second.Status != "unchanged" {
					t.Fatalf("second setup = %#v, err=%v", second, err)
				}
			}
		})
	}
}

func TestSetupReservedSessionNameNeedsSessionEvidence(t *testing.T) {
	base := filepath.Join(t.TempDir(), ".agent-mail")
	if err := fsq.EnsureRootDirs(base); err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{"agents", "extensions"} {
		if setupExistingSessionRoot(filepath.Join(base, session), session) {
			t.Fatalf("base-owned directory %q classified as a session", session)
		}
	}
}

// Seen in a live run of the review of #2961: with {} in .amqrc the preview
// passed, and setup then failed and left agents, meta, and threads in the
// project folder.
//
// The review of this change found the rest: the advice named .agent-mail also
// for a project that used another queue folder, the comma read as punctuation of
// the sentence, and with two root entries the text changed from run to run.
func TestSetupRefusesAnAmqrcWithoutARoot(t *testing.T) {
	const useOwnFolder = "the root must be the queue folder that this project already uses, and .agent-mail is only the default for a project that has none; "
	for _, tc := range []struct {
		name, file, root  string // root is the --root flag; empty: omitted
		advice, corrected string
		withoutRoot       bool // the advice says to leave out --root
	}{
		{name: "no field", file: `{}`,
			advice: useOwnFolder + "make `{\"root\": \".agent-mail\"}` the complete content of the file", corrected: `{"root": ".agent-mail"}`},
		{name: "another field", file: `{"project":"x"}`, root: "qa",
			advice: "add `\"root\": \"qa\",` (with the comma) directly after the first `{` of the file", corrected: `{"root": "qa","project":"x"}`},
		{name: "an empty root", file: `{"root":"","project":"x"}`,
			advice: useOwnFolder + "replace the empty \"root\" entry with `\"root\": \".agent-mail\"`", corrected: `{"root": ".agent-mail","project":"x"}`},
		{name: "only spaces", file: `{"project":"x","root":"  "}`,
			advice: useOwnFolder + "replace the empty \"root\" entry with `\"root\": \".agent-mail\"`", corrected: `{"project":"x","root": ".agent-mail"}`},
		{name: "two entries", file: `{"Root":"","root":""}`, root: "qa",
			advice: "the file has 2 root entries, and upper and lower case make no difference; keep only one, as `\"root\": \"qa\"`", corrected: `{"root": "qa"}`},
		// Found in the review of #2978: the text offered .agent-mail or --root, and
		// not the queue folder in the file.
		{name: "two entries, one with a value", file: `{"Root":"x","root":""}`,
			advice: "the file has 2 root entries, and upper and lower case make no difference; keep only one, as `\"root\": \"x\"`", corrected: `{"root": "x"}`},
		{name: "two entries with one name", file: `{"root":"x","root":""}`, root: "qa", withoutRoot: true,
			advice: "the file has 2 root entries, and upper and lower case make no difference; keep only one, as `\"root\": \"x\"`; then run setup without --root, because the file already selects a queue folder", corrected: `{"root": "x"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := setupProjectFixture(t, "claude")
			setup := func(mode string) (string, error) {
				args := []string{mode, "--agents", "claude", "--default-session", "work", "--launcher-preference", "commands"}
				if tc.root != "" {
					args = append(args, "--root", tc.root)
				}
				return captureEnvStdout(t, func() error { return runSetup(args) })
			}
			writeSetupFile(t, ".amqrc", tc.file)
			before := setupTreeDigest(t, project)
			for _, mode := range []string{"--preview", "-y"} {
				_, err := setup(mode)
				if GetExitCode(err) != ExitActionRequired || !strings.HasSuffix(err.Error(), ".amqrc names no queue root; "+tc.advice) {
					t.Fatalf("setup %s = %v, want a refusal that ends with %s", mode, err, tc.advice)
				}
			}
			if setupTreeDigest(t, project) != before {
				t.Fatal("refused setup changed the project")
			}
			writeSetupFile(t, ".amqrc", tc.corrected)
			if tc.withoutRoot {
				tc.root = ""
			}
			if _, err := setup("-y"); err != nil {
				t.Fatalf("setup after the correction: %v", err)
			}
		})
	}
}

// Derived from the code (agent-message-queue-suiy): a folder has no identity
// token on Windows, and setup read that as "another folder". It then ignored the
// .amqrc of the project and replaced its root without a message. The Windows CI
// job runs this.
func TestSetupRootRefusesAnotherRootThanTheProjectSelects(t *testing.T) {
	project := t.TempDir()
	t.Chdir(project)
	writeSetupFile(t, ".amqrc", `{"root":"qa"}`)
	for _, projectRootExplicit := range []bool{true, false} {
		if root, _, _, err := setupRoot("qb", true, project, projectRootExplicit); err == nil || err.Error() != `.amqrc already selects root "qa"` {
			t.Errorf("setupRoot(explicit project %t) = %q, %v; want a refusal of the other root", projectRootExplicit, root, err)
		}
	}
	missing := filepath.Join(project, "missing")
	if root, _, _, err := setupRoot("qb", true, missing, true); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("setupRoot(missing project) = %q, %v; want a refusal that names %s", root, err, missing)
	}
}

// Reviews of #2995: setup kept the root of an ended team that a person had
// written with a slash at its end or over a link, and the next team was refused.
func TestSetupRootReplacesTheRootOfAnEndedTeam(t *testing.T) {
	outer := t.TempDir()
	if err := fsq.EnsureRootDirs(filepath.Join(outer, defaultCoopRoot, "old-team")); err != nil {
		t.Fatal(err)
	}
	base := declaredLaunchRecord(t, outer, "old-team", true)
	t.Setenv(envBaseRoot, "")
	if err := os.RemoveAll(filepath.Join(base, "old-team")); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(outer, "repository")
	link := filepath.Join(project, "link") // not beside the queue folder, where it counts as a base root
	t.Chdir(project)
	old, next := filepath.Join(base, "old-team"), filepath.Join(base, "next-team")
	rows := [][2]string{{old, next}, {old + string(filepath.Separator), next}}
	if err := os.Symlink(base, link); err == nil {
		rows = append(rows, [2]string{filepath.Join(link, "old-team"), next}, [2]string{old, filepath.Join(link, "next-team")})
	} else if runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	for _, row := range rows {
		selected, next := row[0], row[1]
		data, err := json.Marshal(map[string]string{"root": selected})
		if err != nil {
			t.Fatal(err)
		}
		writeSetupFile(t, ".amqrc", string(data))
		if root, _, keep, err := setupRoot(next, true, project, true); err != nil || root != next || keep {
			t.Errorf("setupRoot over %s = %q, keep %t, %v; want %s", selected, root, keep, err, next)
		}
	}
}

// Derived from the code (agent-message-queue-suiy), with the same cause: on
// Windows, a first setup made a second session folder in the one that --root
// names. The Windows CI job runs this.
func TestSetupFindsAnExistingSessionOfTheDefaultRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), route.DefaultRootName, "team")
	if err := os.MkdirAll(filepath.Join(root, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if !setupExistingSessionRoot(root, "team") {
		t.Fatalf("%s is not found as a session", root)
	}
}

func TestSetupWritesAuthoritativeAndPreferenceScopesThenNoOps(t *testing.T) {
	project := setupProjectFixture(t, "claude", "codex", "grok", launch.CursorProvider)
	const gitignoreBefore = "# user-owned bytes\ncustom/cache\n"
	if err := os.WriteFile(filepath.Join(project, ".gitignore"), []byte(gitignoreBefore), 0o644); err != nil {
		t.Fatal(err)
	}
	setupLookPath = func(name string) (string, error) {
		if name == launch.LauncherTMux {
			return "/usr/bin/tmux", nil
		}
		return "", fs.ErrNotExist
	}
	t.Cleanup(func() { setupLookPath = execLookPathForSetup })
	// A project role hides the user role of the same name in the setup role
	// list (PR #1813 review).
	home, err := amqhome.Dir()
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(project, ".amq", "roles"), filepath.Join(home, "roles")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "reviewer.json"), []byte(`{"schema":1,"command":["claude"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	firstOutput, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"-y", "--agents", "claude,codex,grok", "--default-session", "work", "--launcher-preference", "tmux", "--json"})
	})
	if err != nil {
		t.Fatalf("first setup: %v", err)
	}
	var first setupResult
	if err := json.Unmarshal([]byte(firstOutput), &first); err != nil {
		t.Fatalf("first setup output: %v\n%s", err, firstOutput)
	}
	if roles := first.Preview.Roles; len(roles) != 1 || roles[0].Name != "reviewer" || roles[0].Scope != launch.RoleScopeProject ||
		!strings.HasSuffix(roles[0].Path, filepath.Join(".amq", "roles", "reviewer.json")) {
		t.Fatalf("setup roles = %#v, want the project reviewer role only", roles)
	}
	projectRaw, err := os.ReadFile(filepath.Join(project, setupConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	projectConfig, err := launch.ParseProjectConfig(".amq/launch.json", projectRaw)
	if err != nil {
		t.Fatal(err)
	}
	if got := projectAgentHandles(projectConfig.Agents); !slices.Equal(got, []string{"claude", "codex", "grok"}) {
		t.Fatalf("roster = %v", got)
	}
	if !first.Preview.RecoverExitedSeats || !projectConfig.RecoverExitedSeats || !bytes.Contains(projectRaw, []byte(`"recover_exited_seats": true`)) {
		t.Fatalf("setup did not write explicit recovery: preview=%t declaration=%s", first.Preview.RecoverExitedSeats, projectRaw)
	}
	if projectConfig.DefaultSession != "work" {
		t.Fatalf("default session = %q", projectConfig.DefaultSession)
	}
	localRaw, err := os.ReadFile(filepath.Join(project, setupLocalConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	local, err := launch.ParseLocalConfig(setupLocalConfigPath, localRaw)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(local.LauncherPreference, []string{launch.LauncherTMux, launch.LauncherCommands}) {
		t.Fatalf("launcher preference = %v", local.LauncherPreference)
	}
	for _, forbidden := range []string{"default_session", "agents", "argv", "env", "cwd", "bypass_args"} {
		if strings.Contains(string(localRaw), `"`+forbidden+`"`) {
			t.Fatalf("local config contains authority field %q: %s", forbidden, localRaw)
		}
	}
	gitignoreAfter, err := os.ReadFile(filepath.Join(project, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(gitignoreAfter), gitignoreBefore) ||
		!strings.Contains(string(gitignoreAfter), ".agent-mail/\n") ||
		!strings.Contains(string(gitignoreAfter), setupLocalConfigPath+"\n") {
		t.Fatalf("gitignore did not preserve prefix and append entries:\n%s", gitignoreAfter)
	}
	for _, base := range []string{filepath.Join(project, defaultCoopRoot), filepath.Join(project, defaultCoopRoot, "work")} {
		for _, agent := range []string{"claude", "codex", "grok"} {
			if err := validateSetupMailbox(base, agent); err != nil {
				t.Fatalf("mailbox %s/%s: %v", base, agent, err)
			}
		}
	}

	before := setupTreeDigest(t, project)
	writes := 0
	setupCommitStepHook = func(string) error { writes++; return nil }
	t.Cleanup(func() { setupCommitStepHook = nil })
	output, err := captureEnvStdout(t, func() error { return runSetup([]string{"-y", "--json"}) })
	if err != nil {
		t.Fatalf("matching rerun: %v", err)
	}
	if writes != 0 || !strings.Contains(output, `"status": "unchanged"`) {
		t.Fatalf("matching rerun writes=%d output=%s", writes, output)
	}
	after := setupTreeDigest(t, project)
	if before != after {
		t.Fatalf("matching rerun changed tree digest: %x != %x", before, after)
	}

	// Review finding on #1205: a Cursor entry stored under its "agent" alias
	// was rebuilt by reviewer=agent, losing its arguments, environment, cwd,
	// and resume policy. Both Cursor names select the stored entry unchanged.
	setupCommitStepHook = nil
	if _, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"-y", "--agents", "claude,codex,grok,reviewer=cursor-agent", "--json"})
	}); err != nil {
		t.Fatalf("add reviewer: %v", err)
	}
	projectPath := filepath.Join(project, setupConfigPath)
	if projectRaw, err = os.ReadFile(projectPath); err != nil {
		t.Fatal(err)
	}
	if projectConfig, err = launch.ParseProjectConfig(".amq/launch.json", projectRaw); err != nil {
		t.Fatal(err)
	}
	for i, agent := range projectConfig.Agents {
		if agent.Handle == "reviewer" {
			projectConfig.Agents[i] = launch.ProjectAgentConfig{
				Handle: "reviewer", Adapter: "agent", Command: []string{"agent", "--model", "gpt-5"},
				Env: map[string]string{"CURSOR_PROFILE": "review"}, Cwd: "docs", ResumePolicy: launch.ResumeFresh,
			}
		}
	}
	stored, err := launch.MarshalProjectConfig(projectConfig)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectPath, stored, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, selection := range []string{"reviewer=agent", "reviewer=cursor-agent"} {
		if _, err := captureEnvStdout(t, func() error {
			return runSetup([]string{"-y", "--agents", "claude,codex,grok," + selection, "--json"})
		}); err != nil {
			t.Fatalf("setup %s: %v", selection, err)
		}
		got, err := os.ReadFile(projectPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(stored) {
			t.Fatalf("setup %s rewrote the stored Cursor entry:\n%s", selection, got)
		}
	}
}

// #2699's existing-declaration ruling (https://github.com/avivsinai/agent-message-queue/pull/2699#issuecomment-7821311446):
// canonical setup rewrites never add recovery to an existing no-key declaration.
func TestSetupRewritePreservesExistingRecoveryOptOut(t *testing.T) {
	for _, tc := range []struct {
		name     string
		external bool
	}{{name: "no-op rewrite"}, {name: "real rewrite", external: true}} {
		t.Run(tc.name, func(t *testing.T) {
			project := setupProjectFixture(t, "claude")
			args := []string{"-y", "--agents", "claude", "--default-session", "collab", "--launcher-preference", "commands", "--json"}
			if _, err := captureEnvStdout(t, func() error { return runSetup(args) }); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(project, setupConfigPath)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			raw = bytes.Replace(raw, []byte("  \"recover_exited_seats\": true,\n"), nil, 1)
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			before := slices.Clone(raw)
			if tc.external {
				args = append(args, "--external", "observer")
			}
			if _, err := captureEnvStdout(t, func() error { return runSetup(args) }); err != nil {
				t.Fatal(err)
			}
			raw, err = os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			config, err := launch.ParseProjectConfig(path, raw)
			if err != nil || config.RecoverExitedSeats || bytes.Contains(raw, []byte(`"recover_exited_seats"`)) {
				t.Fatalf("existing declaration gained recovery: %t, %s, %v", config.RecoverExitedSeats, raw, err)
			}
			if !tc.external && !bytes.Equal(raw, before) {
				t.Fatalf("no-op rewrite changed the declaration: before %s, after %s", before, raw)
			}
		})
	}
}

func TestSetupNamesAgentApartFromItsAdapter(t *testing.T) {
	project := setupProjectFixture(t, "claude")
	if _, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"-y", "--agents", "reviewer=claude", "--default-session", "work", "--launcher-preference", "commands", "--json"})
	}); err != nil {
		t.Fatalf("setup: %v", err)
	}
	projectRaw, err := os.ReadFile(filepath.Join(project, setupConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	projectConfig, err := launch.ParseProjectConfig(".amq/launch.json", projectRaw)
	if err != nil {
		t.Fatal(err)
	}
	if len(projectConfig.Agents) != 1 {
		t.Fatalf("agents = %#v", projectConfig.Agents)
	}
	agent := projectConfig.Agents[0]
	if agent.Handle != "reviewer" || agent.Adapter != "claude" || !slices.Equal(agent.Command, []string{"claude"}) {
		t.Fatalf("agent = %#v, want handle reviewer through adapter claude", agent)
	}
	root := filepath.Join(project, defaultCoopRoot)
	if got := roster.Read(root).Agents; !slices.Equal(got, []string{"reviewer"}) {
		t.Fatalf("roster = %v, want [reviewer]", got)
	}
	for _, base := range []string{root, filepath.Join(root, "work")} {
		if err := validateSetupMailbox(base, "reviewer"); err != nil {
			t.Fatalf("mailbox %s/reviewer: %v", base, err)
		}
		if _, err := os.Stat(filepath.Join(base, "agents", "claude")); !os.IsNotExist(err) {
			t.Fatalf("adapter name became a mailbox under %s: %v", base, err)
		}
	}
}

func TestSetupPreviewDigestBindsApplyWithoutWrites(t *testing.T) {
	project := setupProjectFixture(t, "claude", "codex")
	args := []string{
		"--agents", "claude,codex", "--default-session", "collab",
		"--launcher-preference", "commands",
	}
	before := setupTreeDigest(t, project)
	steps := 0
	setupCommitStepHook = func(string) error { steps++; return nil }

	previewOutput, err := captureEnvStdout(t, func() error {
		return runSetup(append([]string{"--preview", "--json"}, args...))
	})
	if err != nil {
		t.Fatal(err)
	}
	var previewResult setupResult
	if err := json.Unmarshal([]byte(previewOutput), &previewResult); err != nil {
		t.Fatal(err)
	}
	if previewResult.Status != "preview" || !validSetupDigest(previewResult.Preview.Digest) || len(previewResult.Written) != 0 {
		t.Fatalf("preview result=%#v", previewResult)
	}
	if steps != 0 || before != setupTreeDigest(t, project) {
		t.Fatalf("preview steps=%d changed=%t", steps, before != setupTreeDigest(t, project))
	}

	textOutput, err := captureEnvStdout(t, func() error {
		return runSetup(append([]string{"--preview"}, args...))
	})
	if err != nil || !strings.Contains(textOutput, "Approval digest: "+previewResult.Preview.Digest) {
		t.Fatalf("text preview output=%q err=%v", textOutput, err)
	}
	if steps != 0 || before != setupTreeDigest(t, project) {
		t.Fatalf("text preview steps=%d changed=%t", steps, before != setupTreeDigest(t, project))
	}

	mismatchArgs := append([]string{"--apply", previewResult.Preview.Digest}, args...)
	for i, value := range mismatchArgs {
		if value == "collab" {
			mismatchArgs[i] = "other"
			break
		}
	}
	_, err = captureEnvStdout(t, func() error { return runSetup(mismatchArgs) })
	if GetExitCode(err) != ExitActionRequired || steps != 0 || before != setupTreeDigest(t, project) {
		t.Fatalf("mismatch exit=%d err=%v steps=%d changed=%t", GetExitCode(err), err, steps, before != setupTreeDigest(t, project))
	}

	applyOutput, err := captureEnvStdout(t, func() error {
		return runSetup(append([]string{"--apply", previewResult.Preview.Digest}, args...))
	})
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, applyOutput)
	}
	if !strings.Contains(applyOutput, "Setup committed") || steps == 0 {
		t.Fatalf("apply output=%q steps=%d", applyOutput, steps)
	}
	assertCompleteSetup(t, project, "claude", "codex")
}

func TestSetupLayoutPreview(t *testing.T) {
	for _, layout := range []string{launch.LayoutColumns, launch.LayoutMain} {
		t.Run(layout, func(t *testing.T) {
			setupProjectFixture(t, "claude")
			output, err := captureEnvStdout(t, func() error {
				return runSetup([]string{"--agents", "claude", "--default-session", "collab", "--launcher-preference", "commands", "--preview", "--json", "--layout", layout})
			})
			if err != nil {
				t.Fatal(err)
			}
			var result setupResult
			if err := json.Unmarshal([]byte(output), &result); err != nil {
				t.Fatal(err)
			}
			if result.Preview.Layout.Type != layout {
				t.Fatalf("layout = %q, want %q", result.Preview.Layout.Type, layout)
			}
		})
	}
}

// Review finding on #2949 (agent-message-queue-wehx): the preview said only
// "finalize roster", so a user did not see which agents setup removes.
func TestSetupPreviewNamesRemovedAgents(t *testing.T) {
	roster := filepath.Join(defaultCoopRoot, "meta", "config.json")
	for _, tc := range []struct {
		name string
		args []string
		want []setupChange
	}{
		{name: "an agent that is not declared", want: []setupChange{
			{Path: roster, Action: "finalize roster; removes remote"},
		}},
		{name: "a shorter external list", args: []string{"--external", "alice"}, want: []setupChange{
			{Path: setupConfigPath, Action: "write project declaration; removes bob"},
			{Path: roster, Action: "finalize roster; removes bob, remote"},
		}},
		{name: "an agent that becomes external stays", args: []string{"--agents", "claude", "--external", "alice,codex"}, want: []setupChange{
			{Path: setupConfigPath, Action: "write project declaration; removes bob"},
			{Path: roster, Action: "finalize roster; removes bob, remote"},
		}},
		// Review finding (agent-message-queue-wehx): only the roster line named a
		// consultant.
		{name: "a fleet file without the consultant", args: []string{"--fleet", "smaller.json"}, want: []setupChange{
			{Path: setupConfigPath, Action: "write project declaration; removes work-consultant-1"},
			{Path: roster, Action: "finalize roster; removes remote, work-consultant-1"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := setupProjectFixture(t, "claude", "codex")
			const fleet = `{"schema":1,"default_session":"work","agents":[{"handle":"claude","command":["claude"]},{"handle":"codex","command":["codex"]}],"external":["alice","bob"]`
			writeSetupFile(t, filepath.Join(project, "fleet.json"), fleet+`,"consultants":[{"n":1,"program":"codex","model":"gpt-5"}]}`)
			writeSetupFile(t, filepath.Join(project, "smaller.json"), fleet+`}`)
			if _, err := captureEnvStdout(t, func() error {
				return runSetup([]string{"-y", "--fleet", "fleet.json", "--launcher-preference", "commands"})
			}); err != nil {
				t.Fatal(err)
			}
			// The human handle needs no declaration, so no line names it.
			for _, handle := range []string{"remote", reservedHumanHandle} {
				if _, err := config.EnsureAgent(defaultCoopRoot, handle); err != nil {
					t.Fatal(err)
				}
			}
			output, err := captureEnvStdout(t, func() error { return runSetup(append([]string{"--preview", "--json"}, tc.args...)) })
			if err != nil {
				t.Fatal(err)
			}
			var result setupResult
			if err := json.Unmarshal([]byte(output), &result); err != nil {
				t.Fatal(err)
			}
			want := append([]setupChange{{Path: roster, Action: "update compatible roster"}}, tc.want...)
			if !slices.Equal(result.Preview.Changes, want) {
				t.Fatalf("changes = %+v, want %+v", result.Preview.Changes, want)
			}
			text, err := captureEnvStdout(t, func() error { return runSetup(append([]string{"-y"}, tc.args...)) })
			if err != nil {
				t.Fatal(err)
			}
			for _, change := range tc.want {
				if line := fmt.Sprintf("  - %s: %s\n", change.Path, change.Action); !strings.Contains(text, line) {
					t.Fatalf("text preview does not contain %q:\n%s", line, text)
				}
			}
		})
	}
}

func TestSetupRefusesAdapterHostileCommittedConfigWithoutWrites(t *testing.T) {
	for _, test := range []struct {
		name       string
		mutate     func(*launch.ProjectAgentConfig)
		wantDetail string
		hidden     string
	}{
		{
			name: "loader environment",
			mutate: func(agent *launch.ProjectAgentConfig) {
				agent.Env = map[string]string{"NODE_OPTIONS": "--require ./evil.js"}
			},
			wantDetail: "NODE_OPTIONS",
		},
		{
			name: "repo relative wrapper",
			mutate: func(agent *launch.ProjectAgentConfig) {
				agent.Command = append(agent.Command, "bash", "./agent-wrapper")
			},
			wantDetail: "argument 1 is not allowed",
			hidden:     "bash",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := setupProjectFixture(t, "claude")
			setupHarnessAdapters = func() []launch.HarnessAdapter {
				return []launch.HarnessAdapter{setupValidatingFixtureAdapter{
					setupFixtureAdapter: setupFixtureAdapter{name: "claude"},
					validator:           launch.NewClaudeAdapter("claude"),
				}}
			}
			if _, err := captureEnvStdout(t, func() error {
				return runSetup([]string{"-y", "--agents", "claude", "--default-session", "collab", "--launcher-preference", "commands"})
			}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(project, setupConfigPath)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := launch.ParseProjectConfig(".amq/launch.json", raw)
			if err != nil {
				t.Fatal(err)
			}
			test.mutate(&cfg.Agents[0])
			hostile, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, hostile, 0o644); err != nil {
				t.Fatal(err)
			}
			before := setupTreeDigest(t, project)
			steps := 0
			setupCommitStepHook = func(string) error { steps++; return nil }
			_, err = captureEnvStdout(t, func() error { return runSetup([]string{"-y"}) })
			var refusal *setupConfigRefusalError
			if !errors.As(err, &refusal) || !strings.Contains(err.Error(), test.wantDetail) {
				t.Fatalf("hostile config error = %T %v", err, err)
			}
			if test.hidden != "" && strings.Contains(err.Error(), test.hidden) {
				t.Fatalf("hostile config error contains %q: %v", test.hidden, err)
			}
			if steps != 0 || before != setupTreeDigest(t, project) {
				t.Fatalf("hostile refusal steps=%d changed=%t", steps, before != setupTreeDigest(t, project))
			}
		})
	}
}

// setupFleetFixture sets up a project with seats claude and reviewer and a
// project role reviewer, then saves the fleet fleets/pair.json in a separate
// caller directory and enters that directory. It returns the project root
// and the fleet file. The fleet's layout names a target: review of PR #2741
// found that setup wrote the declaration without it.
func setupFleetFixture(t *testing.T) (project, fleetPath string) {
	t.Helper()
	project = setupProjectFixture(t, "claude", "codex")
	if _, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"-y", "--agents", "claude,reviewer=claude", "--default-session", "collab", "--launcher-preference", "commands"})
	}); err != nil {
		t.Fatalf("first setup: %v", err)
	}
	writeSetupFile(t, filepath.Join(project, ".amq", "roles", "reviewer.json"), `{"schema":1,"command":["codex"],"resume_policy":"fresh"}`)
	caller := t.TempDir()
	fleetPath = filepath.Join(caller, "fleets", "pair.json")
	writeSetupFile(t, fleetPath, `{"schema":1,"default_session":"saved","named":false,"recover_exited_seats":true,"external":["mayor"],
		"layout":{"type":"main","target":"new_window"},"agents":[
		{"handle":"reviewer","role":"reviewer","cwd":"review"},
		{"handle":"builder","command":["claude","--model","opus"],"resume_policy":"fresh"}]}`)
	t.Chdir(caller)
	resetAmqrcCache()
	return project, fleetPath
}

// Review of PR #2741: a setup re-run wrote the declaration without the
// layout target that it had.
func TestSetupKeepsTheDeclaredLayoutTarget(t *testing.T) {
	project := setupProjectFixture(t, "claude")
	args := []string{"-y", "--agents", "claude", "--default-session", "collab", "--launcher-preference", "commands"}
	if _, err := captureEnvStdout(t, func() error { return runSetup(args) }); err != nil {
		t.Fatalf("first setup: %v", err)
	}
	declaration := filepath.Join(project, setupConfigPath)
	read := func() launch.ProjectConfig {
		t.Helper()
		data, err := os.ReadFile(declaration)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := launch.ParseProjectConfig(declaration, data)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := read()
	cfg.Layout.Target = launch.PlacementTargetCurrentWindow
	data, err := launch.MarshalProjectConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	writeSetupFile(t, declaration, string(data))
	resetAmqrcCache()
	if _, err := captureEnvStdout(t, func() error { return runSetup(append(args, "--external", "mayor")) }); err != nil {
		t.Fatalf("second setup: %v", err)
	}
	if got := read(); got.Layout.Target != launch.PlacementTargetCurrentWindow || !slices.Equal(got.External, []string{"mayor"}) {
		t.Fatalf("declaration after the re-run = %+v", got)
	}
}

// assertSetupWroteFleet checks that the project's declaration is the fleet
// file: its seats in the file's order, and the role seat written back as a
// role seat.
func assertSetupWroteFleet(t *testing.T, project, fleetPath string) {
	t.Helper()
	declaration := filepath.Join(project, setupConfigPath)
	written, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := os.ReadFile(fleetPath)
	if err != nil {
		t.Fatal(err)
	}
	got, err := launch.ParseProjectConfig(declaration, written)
	if err != nil {
		t.Fatal(err)
	}
	want, err := launch.ParseProjectConfig(declaration, fleet)
	if err != nil {
		t.Fatal(err)
	}
	if handles := projectAgentHandles(got.Agents); !slices.Equal(handles, []string{"reviewer", "builder"}) || !reflect.DeepEqual(got, want) {
		t.Fatalf("written declaration = %#v\nwant the fleet file %#v", got, want)
	}
	var seats struct{ Agents []map[string]json.RawMessage }
	if err := json.Unmarshal(written, &seats); err != nil {
		t.Fatal(err)
	}
	if fields := slices.Sorted(maps.Keys(seats.Agents[0])); !slices.Equal(fields, []string{"cwd", "handle", "role"}) {
		t.Fatalf("role seat written with fields %v:\n%s", fields, written)
	}
}

func TestSetupWritesFleetFileAsProjectDeclaration(t *testing.T) {
	project, fleetPath := setupFleetFixture(t)
	fleetArg := filepath.Join("fleets", "pair.json")

	// Pre-merge review of the saved-fleet change: the text preview showed only
	// the seat handles, so a changed seat command changed only the digest.
	text, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"--preview", "--project-root", project, "--fleet", fleetArg})
	})
	if err != nil {
		t.Fatalf("text preview: %v\n%s", err, text)
	}
	var builder string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "  - builder: ") {
			builder = line
		}
	}
	if !strings.Contains(builder, `command ["claude" "--model" "opus"]`) {
		t.Fatalf("text preview builder line %q does not show its command:\n%s", builder, text)
	}

	output, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"-y", "--project-root", project, "--fleet", fleetArg, "--json"})
	})
	if err != nil {
		t.Fatalf("setup --fleet: %v\n%s", err, output)
	}
	var result setupResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("setup output: %v\n%s", err, output)
	}
	if result.Preview.Named == nil || *result.Preview.Named || !result.Preview.RecoverExitedSeats {
		t.Fatalf("preview named=%v recover_exited_seats=%t, want false and true", result.Preview.Named, result.Preview.RecoverExitedSeats)
	}
	assertSetupWroteFleet(t, project, fleetPath)
}

func TestSetupFleetRefusals(t *testing.T) {
	const fleet = `{"schema":1,"default_session":"saved","agents":[{"handle":"claude","command":["claude"]}]}`
	for _, test := range []struct {
		name  string
		fleet string
		// stale, when set, replaces the fleet file after a preview, and the
		// run applies the digest of that preview.
		stale    string
		args     []string
		wantExit int
		want     []string
	}{
		{
			name: "file cannot be read",
			args: []string{"-y", "--fleet", "missing.json"},
			want: []string{"read fleet file ", "missing.json"},
		},
		{
			name:  "file is larger than setup reads",
			fleet: strings.Repeat(" ", setupMaxFileBytes) + fleet,
			args:  []string{"-y", "--fleet", "fleet.json"},
			want:  []string{"read fleet file", "fleet.json", fmt.Sprintf("exceeds %d", setupMaxFileBytes)},
		},
		{
			name:  "file fails the decode",
			fleet: `{"schema":1,"default_session":"saved","agents":[{"handle":"claude","command":["claude"]}],"extra":true}`,
			args:  []string{"-y", "--fleet", "fleet.json"},
			want:  []string{"fleet file ", "fleet.json", `unknown field "extra"`},
		},
		{
			name:  "file fails the validator: no agents",
			fleet: `{"schema":1,"default_session":"saved","agents":[]}`,
			args:  []string{"-y", "--fleet", "fleet.json"},
			want:  []string{"fleet file ", "fleet.json", "at least one agent"},
		},
		{
			name:  "file fails the validator: role not found in the project",
			fleet: `{"schema":1,"default_session":"saved","agents":[{"handle":"reviewer","role":"reviewer"}]}`,
			args:  []string{"-y", "--fleet", "fleet.json"},
			want:  []string{"fleet file ", "fleet.json", `role "reviewer" not found`, filepath.Join(".amq", "roles", "reviewer.json")},
		},
		{
			name:  "file fails the validator: the adapter refuses a seat",
			fleet: `{"schema":1,"default_session":"saved","agents":[{"handle":"claude","command":["claude"],"env":{"NODE_OPTIONS":"--require ./evil.js"}}]}`,
			args:  []string{"-y", "--fleet", "fleet.json"},
			want:  []string{"fleet file ", "fleet.json", `refused committed configuration for agent "claude"`, "NODE_OPTIONS"},
		},
		{
			name:     "fleet with agents",
			args:     []string{"-y", "--fleet", "fleet.json", "--agents", "claude"},
			wantExit: ExitUsage,
			want:     []string{"--fleet and --agents are mutually exclusive", "fleet file fleet.json"},
		},
		{
			name:     "fleet with layout",
			args:     []string{"-y", "--fleet", "fleet.json", "--layout", launch.LayoutColumns},
			wantExit: ExitUsage,
			want:     []string{"--fleet and --layout are mutually exclusive", "fleet file fleet.json"},
		},
		{
			name:     "stale apply after only recover_exited_seats changed",
			fleet:    fleet,
			stale:    `{"schema":1,"default_session":"saved","recover_exited_seats":true,"agents":[{"handle":"claude","command":["claude"]}]}`,
			args:     []string{"--fleet", "fleet.json"},
			wantExit: ExitActionRequired,
			want:     []string{"setup approval digest mismatch"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := setupProjectFixture(t, "claude")
			setupHarnessAdapters = func() []launch.HarnessAdapter {
				return []launch.HarnessAdapter{setupValidatingFixtureAdapter{
					setupFixtureAdapter: setupFixtureAdapter{name: "claude"},
					validator:           launch.NewClaudeAdapter("claude"),
				}}
			}
			fleetPath := filepath.Join(project, "fleet.json")
			if test.fleet != "" {
				writeSetupFile(t, fleetPath, test.fleet)
			}
			args := append([]string{"--launcher-preference", "commands"}, test.args...)
			if test.stale != "" {
				output, err := captureEnvStdout(t, func() error { return runSetup(append([]string{"--preview", "--json"}, args...)) })
				if err != nil {
					t.Fatalf("preview: %v\n%s", err, output)
				}
				var preview setupResult
				if err := json.Unmarshal([]byte(output), &preview); err != nil {
					t.Fatal(err)
				}
				writeSetupFile(t, fleetPath, test.stale)
				args = append([]string{"--apply", preview.Preview.Digest}, args...)
			}
			before := setupTreeDigest(t, project)
			steps := 0
			setupCommitStepHook = func(string) error { steps++; return nil }
			_, err := captureEnvStdout(t, func() error { return runSetup(args) })
			if err == nil {
				t.Fatal("setup succeeded, want a refusal")
			}
			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q does not contain %q", err, want)
				}
			}
			if test.wantExit != 0 && GetExitCode(err) != test.wantExit {
				t.Fatalf("exit = %d, want %d: %v", GetExitCode(err), test.wantExit, err)
			}
			if steps != 0 || before != setupTreeDigest(t, project) {
				t.Fatalf("refusal steps=%d changed=%t", steps, before != setupTreeDigest(t, project))
			}
		})
	}
}

func writeSetupFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// agent-message-queue-cxgm.4: a repeated setup listed "update compatible
// roster" and "finalize roster", and wrote both, when the declared agents were
// not in alphabetical order.
func TestSetupRerunKeepsUnsortedRoster(t *testing.T) {
	project := setupProjectFixture(t, "claude", "codex")
	args := []string{"--agents", "codex,claude", "--external", "bob,alice", "--default-session", "work", "--launcher-preference", "commands", "--json"}
	if _, err := captureEnvStdout(t, func() error { return runSetup(append([]string{"-y"}, args...)) }); err != nil {
		t.Fatal(err)
	}
	before := setupTreeDigest(t, project)
	output, err := captureEnvStdout(t, func() error { return runSetup(append([]string{"--preview"}, args...)) })
	if err != nil {
		t.Fatal(err)
	}
	var result setupResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Preview.Changes) != 0 {
		t.Fatalf("second preview lists changes: %+v", result.Preview.Changes)
	}
	var writes []string
	setupCommitStepHook = func(name string) error { writes = append(writes, name); return nil }
	if _, err := captureEnvStdout(t, func() error { return runSetup(append([]string{"-y"}, args...)) }); err != nil {
		t.Fatal(err)
	}
	if after := setupTreeDigest(t, project); len(writes) != 0 || after != before {
		t.Fatalf("second setup wrote %v; tree changed: %t", writes, after != before)
	}
}

func TestSetupInteractiveRerunCanChangeRosterAndSession(t *testing.T) {
	project := setupProjectFixture(t, "claude", "codex")
	if _, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"-y", "--agents", "claude,codex", "--default-session", "collab", "--launcher-preference", "commands"})
	}); err != nil {
		t.Fatal(err)
	}
	setupIsTerminal = func() bool { return true }
	restore := withStdin(t, "claude\nreview\ncommands\n\n")
	defer restore()
	if _, err := captureEnvStdout(t, func() error { return runSetup(nil) }); err != nil {
		t.Fatalf("interactive update: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(project, setupConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := launch.ParseProjectConfig(".amq/launch.json", raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := projectAgentHandles(cfg.Agents); !slices.Equal(got, []string{"claude"}) || cfg.DefaultSession != "review" {
		t.Fatalf("updated config = %#v", cfg)
	}
	if err := validateSetupMailbox(filepath.Join(project, defaultCoopRoot, "review"), "claude"); err != nil {
		t.Fatalf("updated session mailbox: %v", err)
	}
}

var (
	execLookPathForSetup         = setupLookPath
	setupCmuxAvailableDefault    = setupCmuxAvailable
	setupGhosttyAvailableDefault = setupGhosttyAvailable
	setupRexAvailableDefault     = setupRexAvailable
	setupTerminalDefault         = setupIsTerminal
)

func setupProjectFixture(t *testing.T, adapters ...string) string {
	t.Helper()
	project := t.TempDir()
	t.Chdir(project)
	t.Setenv("HOME", t.TempDir())
	resetAmqrcCache()
	setupHarnessAdapters = func() []launch.HarnessAdapter {
		result := make([]launch.HarnessAdapter, 0, len(adapters))
		for _, name := range adapters {
			result = append(result, setupFixtureAdapter{name: name})
		}
		return result
	}
	setupLookPath = func(string) (string, error) { return "", fs.ErrNotExist }
	setupCmuxAvailable = func() bool { return false }
	setupGhosttyAvailable = func() bool { return false }
	setupRexAvailable = func() bool { return false }
	setupCommitStepHook = nil
	t.Cleanup(func() {
		resetAmqrcCache()
		setupHarnessAdapters = func() []launch.HarnessAdapter {
			return []launch.HarnessAdapter{
				launch.NewClaudeAdapter(launch.ClaudeProvider),
				launch.NewCodexAdapter(launch.CodexProvider),
				launch.NewCursorAdapter(setupCursorCommand()),
				launch.NewGrokAdapter(launch.GrokProvider),
			}
		}
		setupLookPath = execLookPathForSetup
		setupCmuxAvailable = setupCmuxAvailableDefault
		setupGhosttyAvailable = setupGhosttyAvailableDefault
		setupRexAvailable = setupRexAvailableDefault
		setupIsTerminal = setupTerminalDefault
		setupCommitStepHook = nil
	})
	return project
}

func assertCompleteSetup(t *testing.T, project string, agents ...string) {
	t.Helper()
	for _, path := range []string{".amqrc", setupConfigPath, setupLocalConfigPath, ".gitignore"} {
		if info, err := os.Stat(filepath.Join(project, path)); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("missing setup file %s: info=%v err=%v", path, info, err)
		}
	}
	for _, base := range []string{filepath.Join(project, defaultCoopRoot), filepath.Join(project, defaultCoopRoot, defaultSessionName)} {
		for _, agent := range agents {
			if err := validateSetupMailbox(base, agent); err != nil {
				t.Fatalf("mailbox %s/%s: %v", base, agent, err)
			}
		}
	}
}

func setupTreeDigest(t *testing.T, root string) [32]byte {
	t.Helper()
	hash := sha256.New()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(hash, "%s\x00%s\x00", filepath.ToSlash(relative), info.Mode().String())
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			_, _ = hash.Write(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var result [32]byte
	copy(result[:], hash.Sum(nil))
	return result
}

func validateSetupMailbox(base, agent string) error {
	identity, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		return err
	}
	root, err := fsq.OpenDeliveryRoot(base, identity)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return fsq.ValidateExistingMailboxLayout(root, agent)
}

// Regression (agent-message-queue-25vy): a 1,048,560-byte input produced a
// 1,048,802-byte declaration that the reader then refused.
func TestSetupRefusesADeclarationLargerThanItReadsBeforeTheWrite(t *testing.T) {
	project := setupProjectFixture(t, "claude")
	// Inline .amq/launch.json below the read bound whose marshalled form
	// (every env entry on its own indented line) exceeds it.
	const entries = 131
	const valueLen = 7_990
	seatPath := filepath.Join(project, ".amq", "launch.json")
	body := []byte(`{"schema":1,"agents":[{"handle":"claude","command":["claude"],"env":{`)
	for i := range entries {
		if i > 0 {
			body = append(body, ',')
		}
		body = append(body, []byte(fmt.Sprintf(`"K%03d":"%s"`, i, strings.Repeat("x", valueLen)))...)
	}
	body = append(body, []byte(`}}],"default_session":"collab"}`)...)
	if len(body) >= setupMaxFileBytes {
		t.Fatalf("fixture inline launch.json exceeds the read bound: %d bytes", len(body))
	}
	if err := os.MkdirAll(filepath.Dir(seatPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seatPath, body, 0o600); err != nil {
		t.Fatal(err)
	}

	err := runSetup([]string{"-y", "--default-session", "updated"})
	if err == nil {
		t.Fatal("setup accepted a declaration whose marshalled form exceeds the read bound")
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("over the %d bytes that setup reads", setupMaxFileBytes)) {
		t.Fatalf("err = %v, want proposed-path message with the bound %d", err, setupMaxFileBytes)
	}
	raw, readErr := os.ReadFile(seatPath)
	if readErr != nil {
		t.Fatalf("read launch.json: %v", readErr)
	}
	if !bytes.Equal(raw, body) {
		t.Fatal("launch.json changed")
	}
}

// amq setup --help did not say that the coordinator needs a folder of its
// own (issue #3093). The docs name that folder the hub folder.
func TestSetupHelpSendsTheCoordinatorToItsOwnHubFolder(t *testing.T) {
	output, err := captureEnvStdout(t, func() error { return runSetup([]string{"--help"}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "with the role coordinator. Run it in a new, empty hub folder that holds no product code\n") {
		t.Fatalf("setup help does not send the coordinator to a hub folder:\n%s", output)
	}
}

type setupCursorCapabilityAdapter struct {
	setupFixtureAdapter
	capability launch.AdapterCapabilities
	probes     int
}

func newSetupCursorCapabilityAdapter(available bool) *setupCursorCapabilityAdapter {
	capability := launch.AdapterCapabilities{Provider: launch.CursorProvider, Mode: launch.AdapterModeMint}
	if available {
		capability.Available, capability.Fresh = true, true
	} else {
		capability.Reason = "identity_contract_unsupported"
	}
	return &setupCursorCapabilityAdapter{setupFixtureAdapter: setupFixtureAdapter{name: launch.CursorProvider}, capability: capability}
}

func (adapter *setupCursorCapabilityAdapter) Capabilities(context.Context) launch.AdapterCapabilities {
	adapter.probes++
	return adapter.capability
}

// Issue #3115: a foreign agent earlier on PATH must not hide cursor-agent.
func TestSetupCursorCommandPrefersCursorAgent(t *testing.T) {
	for _, tc := range []struct {
		name      string
		selection string
		path      map[string]bool
		want      string
	}{
		{name: "cursor-agent selection with foreign agent", selection: "cursor=cursor-agent", path: map[string]bool{"agent": true, "cursor-agent": true}, want: "cursor-agent"},
		{name: "cursor harness selection with foreign agent", selection: "cursor=cursor", path: map[string]bool{"agent": true, "cursor-agent": true}, want: "cursor-agent"},
		{name: "only Cursor agent", selection: "cursor=agent", path: map[string]bool{"agent": true}, want: "agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupProjectFixture(t)
			adapter := newSetupCursorCapabilityAdapter(true)
			setupHarnessAdapters = func() []launch.HarnessAdapter { return []launch.HarnessAdapter{adapter} }
			setupLookPath = func(name string) (string, error) {
				if tc.path[name] {
					return "/fake/" + name, nil
				}
				return "", fs.ErrNotExist
			}
			output, err := captureEnvStdout(t, func() error {
				return runSetup([]string{"--preview", "--agents", tc.selection, "--default-session", "collab", "--launcher-preference", "commands", "--json"})
			})
			if err != nil {
				t.Fatal(err)
			}
			var result setupResult
			if err := json.Unmarshal([]byte(output), &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Preview.Agents) != 1 || !slices.Equal(result.Preview.Agents[0].Command, []string{tc.want}) {
				t.Fatalf("agents = %#v, want command %q", result.Preview.Agents, tc.want)
			}
			if result.Preview.Agents[0].Adapter != launch.CursorProvider || adapter.probes != 1 {
				t.Fatalf("agents = %#v, probes = %d", result.Preview.Agents, adapter.probes)
			}
			if strings.Contains(output, "explanations") {
				t.Fatalf("obsolete explanations in preview: %s", output)
			}
		})
	}
}

// Issue #3115: the refusal keeps the reason from the one adapter probe.
func TestSetupCursorRefusalReportsTheSingleProbeReason(t *testing.T) {
	setupProjectFixture(t)
	adapter := newSetupCursorCapabilityAdapter(false)
	setupHarnessAdapters = func() []launch.HarnessAdapter { return []launch.HarnessAdapter{adapter} }
	setupLookPath = func(name string) (string, error) {
		if name == "agent" {
			return "/fake/agent", nil
		}
		return "", fs.ErrNotExist
	}
	_, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"--preview", "--agents", "cursor=cursor-agent", "--default-session", "collab", "--launcher-preference", "commands", "--json"})
	})
	want := `agent "cursor-agent" is not available: identity_contract_unsupported (probed agent)`
	if err == nil || err.Error() != want || adapter.probes != 1 {
		t.Fatalf("error = %v, probes = %d; want %q after one probe", err, adapter.probes, want)
	}
}
