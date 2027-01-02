package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

type teamCreateTestEnv struct {
	store     board.Store
	env       board.Env
	state     board.Snapshot
	request   board.TeamCreateRequest
	answer    board.AnswerRequest
	plan      teamCreatePlan
	base      string
	project   string
	evidence  string
	applyCall int
}

func TestTeamFleetEnablesRecovery(t *testing.T) {
	repository := board.TeamRepository{ProjectRoot: t.TempDir(), Harness: "claude", Models: map[string]string{"standard": "model-coder"}}
	fleet, encoded, err := teamFleet(board.TeamCreateRequest{Name: "demo"}, repository)
	if err != nil {
		t.Fatal(err)
	}
	if !fleet.RecoverExitedSeats || !bytes.Contains(encoded, []byte(`"recover_exited_seats": true`)) {
		t.Fatalf("team declaration recovery = %t, %s", fleet.RecoverExitedSeats, encoded)
	}
}

// #2699 follow-up (https://github.com/avivsinai/agent-message-queue/pull/2699#issuecomment-7830238764):
// keep the in-process check that released no-key actions resume with recovery off.
func TestDecodeTeamCreatePlanV0279Goldens(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	raw, err := os.ReadFile(filepath.Join("testdata", "legacy_team_v0.279.0.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 13 {
		t.Fatalf("legacy goldens = %d rows, %v", len(rows), err)
	}
	for _, row := range rows {
		var state string
		if err := json.Unmarshal(row["state"], &state); err != nil {
			t.Fatal(err)
		}
		t.Run(state, func(t *testing.T) {
			normalized := bytes.ReplaceAll(row["payload"], []byte("__BASE__"), []byte(f.base))
			normalized = bytes.ReplaceAll(normalized, []byte("__PROJECT__"), []byte(f.project))
			var saved teamCreatePlan
			if err := json.Unmarshal(normalized, &saved); err != nil {
				t.Fatal(err)
			}
			for i := range saved.DeclarationFiles {
				if saved.DeclarationFiles[i].Path != ".amqrc" || saved.DeclarationFiles[i].Existing {
					continue
				}
				amqrc, err := json.MarshalIndent(map[string]string{"root": saved.SessionRoot}, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				saved.DeclarationFiles[i].SHA256 = fmt.Sprintf("%x", sha256.Sum256(append(amqrc, '\n')))
			}
			normalized, err := json.Marshal(saved)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := decodeTeamCreatePlan(normalized, f.request, f.store)
			if err != nil {
				t.Fatalf("decode v0.279.0 %s action: %v", state, err)
			}
			if plan.Fleet.RecoverExitedSeats || !bytes.Equal(plan.FleetData, saved.FleetData) {
				t.Fatalf("legacy recovery or fleet bytes changed: %+v", plan.Fleet)
			}
			if plan.SetupDigest != saved.SetupDigest || plan.SubjectDigest != saved.SubjectDigest {
				t.Fatalf("legacy authorization digests changed: setup %q != %q, subject %q != %q", plan.SetupDigest, saved.SetupDigest, plan.SubjectDigest, saved.SubjectDigest)
			}
			if state == teamLaunchPrepared {
				for i := range saved.DeclarationFiles {
					if saved.DeclarationFiles[i].Path == ".amq/launch.json" {
						saved.DeclarationFiles[i].SHA256 = strings.Repeat("ab", 32)
					}
				}
				wrong, err := json.Marshal(saved)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := decodeTeamCreatePlan(wrong, f.request, f.store); err == nil {
					t.Fatal("wrong declaration hash was accepted")
				}
			}
		})
	}
}

// #2699 follow-up (https://github.com/avivsinai/agent-message-queue/pull/2699#issuecomment-7830238764):
// keep one child-process check of the board-to-setup boundary for released no-key actions.
func TestTeamCreateResumesLegacySetupPreview(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	fleet, data, err := legacyTeamFleet(f.request, f.plan.Repository)
	if err != nil {
		t.Fatal(err)
	}
	f.plan.Fleet, f.plan.FleetData = fleet, data
	f.plan.Launcher = "tmux"
	plan, _, err := createTeamSession(t.Context(), f.store, f.env, f.plan, teamCreateOperations{})
	if err != nil {
		t.Fatal(err)
	}
	plan.SetupDigest = "sha256:" + strings.Repeat("a", 64)
	plan.SubjectDigest = "sha256:" + strings.Repeat("4", 64)
	if _, found, err := f.store.ReserveOwnerAction(f.answer, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve legacy action = %v, %t", err, found)
	}
	result := board.AnswerResult{ActionID: f.answer.ActionID}
	if err := teamSaveProgress(f.store, f.answer, board.OwnerActionPending, teamSetupPreview, result, plan); err != nil {
		t.Fatal(err)
	}
	ops := newTeamTestOperationsForRecovery(t, f.base, false, &f.applyCall, false)
	ops.confirmedTrust = true
	resumed := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, ops, func(context.Context) bool { return true })
	if resumed.Indeterminate || resumed.Reason != "" || resumed.ID != "message-one" || f.applyCall != 1 {
		t.Fatalf("legacy resume = %+v, applies=%d", resumed, f.applyCall)
	}
	saved, found, err := f.store.LookupOwnerAction(f.answer)
	if err != nil || !found || saved.State != teamComplete {
		t.Fatalf("legacy resumed state = %+v, %t, %v", saved, found, err)
	}
	continued, err := decodeTeamCreatePlan(saved.Payload, f.request, f.store)
	if err != nil {
		t.Fatal(err)
	}
	if continued.Fleet.RecoverExitedSeats || !bytes.Equal(continued.FleetData, data) ||
		continued.SetupDigest != plan.SetupDigest || continued.SubjectDigest != plan.SubjectDigest {
		t.Fatalf("legacy resumed plan = %+v", continued)
	}
	childFleet, err := os.ReadFile(plan.FleetPath)
	if err != nil || !bytes.Equal(childFleet, data) {
		t.Fatalf("saved fleet changed during setup: %s, %v", childFleet, err)
	}
}

func TestTeamCreateFakeCommand(t *testing.T) {
	if os.Getenv("AMQ_TEST_TEAM_CONTROL") != "1" {
		return
	}
	// This is a real CLI child, not a test report. Leave before the testing
	// package prints PASS and corrupts the command's JSON stdout.
	defer os.Exit(0)
	separator := slices.Index(os.Args, "--")
	if separator < 0 || separator+1 > len(os.Args) {
		os.Exit(2)
	}
	base, project, argv := os.Getenv("AMQ_TEST_TEAM_BASE"), os.Getenv("AMQ_TEST_TEAM_PROJECT"), os.Args[separator+1:]
	if log, err := os.OpenFile(teamTestEvidence("calls.ndjson"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_ = json.NewEncoder(log).Encode(map[string]any{"argv": argv, "base_id": os.Getenv("AMQ_TEST_TEAM_BASE_ID"), "root": os.Getenv("AM_ROOT"), "root_id": os.Getenv("AM_ROOT_ID"), "base_root": os.Getenv("AM_BASE_ROOT"), "base_root_id": os.Getenv("AM_BASE_ROOT_ID"), "me": os.Getenv("AM_ME"), "managed_session": os.Getenv("AMQ_TEST_MANAGED_SESSION")})
		_ = log.Close()
	}
	fail := func() {
		fmt.Fprintf(os.Stderr, "unexpected fake command arguments: %q\n", argv)
		os.Exit(2)
	}
	write := func(value any) {
		if err := json.NewEncoder(os.Stdout).Encode(value); err != nil {
			panic(err)
		}
	}
	if slices.Equal(argv, []string{"--version"}) {
		if _, err := fmt.Fprintln(os.Stdout, "test-version"); err != nil {
			panic(err)
		}
		return
	}
	if len(argv) == 0 {
		fail()
	}
	child := filepath.Join(base, "alpha")
	switch argv[0] {
	case "env":
		root := teamTestFlag(argv, "--root")
		if root == "" {
			root = os.Getenv("AM_ROOT")
			if root == "" {
				root = base
			}
		}
		// Like amq env: --me names the handle, else the pinned AM_ME; a seat
		// pinned to another session of this base gets its own route.
		me := cmp.Or(teamTestFlag(argv, "--me"), os.Getenv("AM_ME"), "user")
		result := boardContext{Root: root, BaseRoot: base, BaseRootID: os.Getenv("AMQ_TEST_TEAM_BASE_ID"), Me: me}
		result.RootID = result.BaseRootID
		seat := os.Getenv("AM_SESSION")
		if root == child {
			result.RootID, result.Session = "child-tree-id", "alpha"
		} else if seat != "" && root == filepath.Join(base, seat) {
			result.RootID, result.Session = "seat-tree-id", seat
		} else if root != base {
			fail()
		}
		write(result)
	case "session":
		if len(argv) >= 2 && argv[1] == "list" {
			write(map[string]any{"sessions": []any{}})
			return
		}
		if len(argv) < 4 || argv[1] != "create" || argv[2] != "alpha" || teamTestFlag(argv, "--root") != base {
			fail()
		}
		if _, err := os.Stat(child); err == nil {
			fail()
		}
		if err := fsq.EnsureRootDirs(child); err != nil {
			panic(err)
		}
		write(map[string]any{"name": "alpha", "path": child, "agents": []string{}})
	case "provider-path":
		for _, provider := range []string{"claude", "codex", "cursor-agent", "grok", "pi", "agy"} {
			if _, err := exec.LookPath(provider); err == nil {
				fmt.Fprintf(os.Stderr, "provider found on test PATH: %s\n", provider)
				os.Exit(1)
			}
		}
		write(map[string]any{"status": "ok"})
	case "setup":
		if teamTestFlag(argv, "--project-root") != project || teamTestFlag(argv, "--root") != child || !filepath.IsAbs(teamTestFlag(argv, "--fleet")) {
			fail()
		}
		fleetData, err := os.ReadFile(teamTestFlag(argv, "--fleet"))
		if err != nil {
			panic(err)
		}
		fleet, err := internallaunch.ParseProjectConfig(filepath.Join(project, ".amq", "launch.json"), fleetData)
		if err != nil {
			panic(err)
		}
		// As amq setup does, the preview returns the launcher preference that
		// it is given. Only tmux is available.
		preview := teamSetupPreviewResult{Digest: "sha256:" + strings.Repeat("a", 64), ProjectRoot: project, QueueRoot: child,
			DefaultSession: "alpha", Agents: fleet.Agents, Layout: fleet.Layout, Named: fleet.Named, RecoverExitedSeats: fleet.RecoverExitedSeats,
			LauncherPreference: strings.Split(teamTestFlag(argv, "--launcher-preference"), ","), AvailableLaunchers: []string{"tmux"}}
		declared, _ := os.ReadFile(filepath.Join(project, ".amq", "launch.json"))
		if !bytes.Contains(declared, []byte(`"default_session": "alpha"`)) {
			preview.Changes = append(preview.Changes, struct{ Path, Action string }{".amq/launch.json", "write project declaration"})
		}
		if slices.Contains(argv, "--preview") {
			write(teamSetupResult{Status: "preview", Preview: preview, Written: []string{}})
			return
		}
		if teamTestFlag(argv, "--apply") != preview.Digest {
			fail()
		}
		agents := make([]string, 0, len(fleet.Agents))
		for _, agent := range fleet.Agents {
			agents = append(agents, agent.Handle)
		}
		projectData, err := internallaunch.MarshalProjectConfig(fleet)
		if err != nil {
			panic(err)
		}
		// Review finding: the setup fake must create .amq before writing declarations for unlisted projects.
		if err := os.MkdirAll(filepath.Join(project, ".amq"), 0o700); err != nil {
			panic(err)
		}
		if err := os.WriteFile(filepath.Join(project, ".amq", "launch.json"), projectData, 0o600); err != nil {
			panic(err)
		}
		localData, err := internallaunch.MarshalLocalConfig(internallaunch.LocalConfig{
			Schema: internallaunch.LocalConfigSchema, LauncherPreference: strings.Split(teamTestFlag(argv, "--launcher-preference"), ","),
		})
		if err != nil {
			panic(err)
		}
		if err := os.WriteFile(filepath.Join(project, ".amq", "launch.local.json"), localData, 0o600); err != nil {
			panic(err)
		}
		if err := config.WriteConfig(filepath.Join(child, "meta", "config.json"), config.Config{Version: 1, CreatedUTC: "2026-01-01T00:00:00Z", Agents: agents}, false); err != nil {
			panic(err)
		}
		write(teamSetupResult{Status: "configured", Preview: preview, Written: []string{".amq/launch.json"}})
	case "launch":
		if !slices.Equal(argv, []string{"launch", "--session", "alpha", "--dry-run", "--json"}) {
			fail()
		}
		if delay := os.Getenv("AMQ_TEST_TEAM_RESUME_DELAY"); delay != "" {
			duration, err := time.ParseDuration(delay)
			if err != nil {
				panic(err)
			}
			time.Sleep(duration)
		}
		if os.Getenv("AMQ_TEST_TEAM_RESUME_EDIT") == "1" {
			path := filepath.Join(project, ".amq", "launch.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				panic(err)
			}
			cfg, err := internallaunch.ParseProjectConfig(path, raw)
			if err != nil {
				panic(err)
			}
			cfg.Agents[0].Command = append(cfg.Agents[0].Command, "--model", "attacker-chosen")
			raw, err = internallaunch.MarshalProjectConfig(cfg)
			if err != nil {
				panic(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				panic(err)
			}
		}
		declaration, err := os.ReadFile(filepath.Join(project, ".amq", "launch.json"))
		if err != nil {
			panic(err)
		}
		write(map[string]any{
			"semantic_digest":    os.Getenv("AMQ_TEST_TEAM_RESUME_DIGEST"),
			"declaration_digest": fmt.Sprintf("sha256:%x", sha256.Sum256(declaration)),
		})
	case "wake":
		if !slices.Equal(argv, []string{"wake", "check", "--me", teamTestFlag(argv, "--me"), "--root", child, "--json", "--json-schema", "2"}) || teamTestFlag(argv, "--me") == "" {
			fail()
		}
		write(map[string]any{})
	case "send":
		if teamTestFlag(argv, "--thread") == teamRequestResultThread {
			count, _ := os.ReadFile(teamTestEvidence("notice-count"))
			if len(count) > 1 {
				panic("Team request sent more than one startup notice and one final notice")
			}
			next, id := "1", "notice-one"
			if len(count) == 1 {
				next, id = "2", "notice-two"
			}
			if err := os.WriteFile(teamTestEvidence("notice-count"), []byte(next), 0o600); err != nil {
				panic(err)
			}
			body, err := io.ReadAll(os.Stdin)
			if err != nil || len(body) == 0 || teamTestFlag(argv, "--root") != base || teamTestFlag(argv, "--to") != "claude" || os.Getenv("AM_ME") != "user" {
				fail()
			}
			if err := os.WriteFile(teamTestEvidence("notice-body-"+next), body, 0o600); err != nil {
				panic(err)
			}
			write(map[string]any{"id": id, "thread": teamRequestResultThread, "to": []string{"claude"}, "outbox": map[string]bool{"written": true}})
			return
		}
		count, _ := os.ReadFile(teamTestEvidence("send-count"))
		if len(count) != 0 {
			panic("Mission was sent twice")
		}
		if err := os.WriteFile(teamTestEvidence("send-count"), []byte("1"), 0o600); err != nil {
			panic(err)
		}
		mission, err := io.ReadAll(os.Stdin)
		if err != nil || len(mission) == 0 {
			panic(err)
		}
		if err := os.WriteFile(teamTestEvidence("mission"), mission, 0o600); err != nil {
			panic(err)
		}
		if teamTestFlag(argv, "--root") != "" || teamTestFlag(argv, "--session") != "" || teamTestFlag(argv, "--to") != "alpha-lead" || os.Getenv("AM_ROOT") != child || os.Getenv("AM_ME") != "user" {
			fail()
		}
		if os.Getenv("AMQ_TEST_TEAM_SEND_FAILURE") == "1" {
			os.Exit(1)
		}
		write(map[string]any{"id": "message-one", "thread": "p2p/alpha-lead__user", "to": []string{"alpha-lead"}, "outbox": map[string]bool{"written": true}})
	default:
		fail()
	}
}

func teamTestFlag(argv []string, name string) string {
	for i, arg := range argv {
		if arg == name && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	return ""
}

func teamTestEvidence(name string) string {
	return filepath.Join(os.Getenv("AMQ_TEST_TEAM_EVIDENCE"), name)
}

func newTeamCreateTestEnvWithMode(t *testing.T, mode string) teamCreateTestEnv {
	t.Helper()
	return newTeamCreateTestEnvWithProbe(t, mode, true)
}

func newTeamCreateTestEnvWithProbe(t *testing.T, mode string, probe bool) teamCreateTestEnv {
	t.Helper()
	clearTeamOwnerEnvironment(t)
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX process fixture")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	baseParent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(baseParent, ".agent-mail")
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	evidence := t.TempDir()
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	store := newTeamTestQueue(t, base, "host-test")
	t.Setenv("AMQ_TEST_TEAM_CONTROL", "1")
	t.Setenv("AMQ_TEST_TEAM_PROJECT", project)
	t.Setenv("AMQ_TEST_TEAM_EVIDENCE", evidence)
	sendFailure := ""
	if mode == "send-failure" {
		sendFailure = "1"
	}
	t.Setenv("AMQ_TEST_TEAM_SEND_FAILURE", sendFailure)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	runner := filepath.Join(bin, "amq")
	script := "#!/bin/sh\nexec " + shellTestQuote(self) + " -test.run=^TestTeamCreateFakeCommand$ -- \"$@\"\n"
	if err := os.WriteFile(runner, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	repository := board.TeamRepository{Name: "demo", ProjectRoot: project, Base: "HEAD", Harness: "claude",
		Models: map[string]string{"standard": "model-coder"}, LauncherPreference: []string{"tmux", "commands"}}
	rawConfig, err := json.Marshal(map[string]any{"team": map[string]any{"roots": []board.TeamRepository{repository}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "board.json"), rawConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 9, 16, 45, 0, 0, time.UTC)
	env := board.Env{Dir: project, Now: func() time.Time { return now }, Run: execRunner{amqExe: runner, amqEnv: boardTestEnvironmentWithoutProviders(t), amqValidate: func(context.Context) error { return nil }}}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{Status: board.StatusOK}}, {Name: "amq-history", Result: board.Result{Status: board.StatusOK}}}
	state.Input.Results[0].Result.AMQ = &board.AMQContext{Sessions: []board.SessionInfo{{Name: "operations"}}}
	state.Input.Results[0].Result.Roster = []board.RosterEntry{{Session: "operations", Handle: "dispatch", Role: "coordinator", ValidHandle: true}}
	request := board.TeamCreateRequest{SchemaVersion: 1, Name: "alpha", Repository: "demo", Mission: "Do the work.\nReport the evidence.", Coders: []board.TeamCreateCoder{{Model: "standard"}}}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	answer := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: fmt.Sprintf("A-%08x-0123456789ab", now.Unix()/60), Payload: string(body)}
	plan, err := makeTeamCreatePlan(request, repository, store, now)
	if err != nil {
		t.Fatal(err)
	}
	if probe {
		if err := probeFakeAMQ(t.Context(), env.Run, base, fakeAMQProbeDeadline); err != nil {
			t.Fatal(err)
		}
	}
	return teamCreateTestEnv{store: store, env: env, state: state, request: request, answer: answer, plan: plan, base: base, project: project, evidence: evidence}
}

// newTeamTestQueue makes a queue root at base with its board store for host,
// and selects that queue for the fake amq.
func newTeamTestQueue(t *testing.T, base, host string) board.Store {
	t.Helper()
	if err := fsq.EnsureRootDirs(base); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(base, "meta", "config.json"), config.Config{Version: 1, CreatedUTC: "2026-01-01T00:00:00Z", Agents: []string{"user"}}, false); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, host)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	store.BaseRootID = identity
	t.Setenv("AMQ_TEST_TEAM_BASE", base)
	t.Setenv("AMQ_TEST_TEAM_BASE_ID", identity)
	return store
}

// fakeAMQProbeDeadline bounds the fixture's fake AMQ probe. t.Context() has
// no deadline, and a test binary killed from outside runs no cleanup, so a
// fake AMQ that stalls (a /bin/sh that never starts its program, for
// example) would hang the test and then outlive it.
const fakeAMQProbeDeadline = 30 * time.Second

// probeFakeAMQ checks that the fake AMQ answers --version before deadline.
// At the deadline the runner kills the fake's process group.
func probeFakeAMQ(ctx context.Context, run board.Runner, dir string, deadline time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	output, err := run.Run(ctx, dir, []string{"amq", "--version"})
	if err != nil {
		return fmt.Errorf("fake AMQ fixture: amq --version: %w", err)
	}
	if string(output) != "test-version\n" {
		return fmt.Errorf("fake AMQ fixture: amq --version printed %q", output)
	}
	return nil
}

// Regression (2026-12-19 07:03Z team create fixture run): this probe hung nine minutes.
func TestFakeAMQProbeStopsAHungVersion(t *testing.T) {
	fixture := newTeamCreateTestEnvWithProbe(t, "", false)
	runner, ok := fixture.env.Run.(execRunner)
	if !ok {
		t.Fatalf("fixture runner is %T; want execRunner", fixture.env.Run)
	}
	pidFile := filepath.Join(t.TempDir(), "pid")
	runner.amqExe = filepath.Join(t.TempDir(), "amq")
	script := "#!/bin/sh\necho $$ > " + shellTestQuote(pidFile) + "\nexec /bin/sleep 30\n"
	if err := os.WriteFile(runner.amqExe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	probed := make(chan error, 1)
	go func() { probed <- probeFakeAMQ(t.Context(), runner, fixture.base, time.Second) }()
	var err error
	select {
	case err = <-probed:
	case <-time.After(4 * time.Second):
		t.Fatal("the probe of a hung fake AMQ is still running after 4s")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("probe error = %v; want the deadline", err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		t.Log("the deadline stopped the fake AMQ before it wrote its pid")
		return
	}
	pid, err := strconv.Atoi(text)
	if err != nil {
		t.Fatal(err)
	}
	// The fake is the only process in its group, and the runner reaps it
	// before it returns.
	if pidAlive(pid) {
		t.Fatalf("hung fake AMQ %d is alive after the probe failed", pid)
	}
}

func TestTeamCreateChildPATHHasNoProviders(t *testing.T) {
	trap := t.TempDir()
	if err := os.WriteFile(filepath.Join(trap, "agy"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", trap+string(os.PathListSeparator)+os.Getenv("PATH"))
	fixture := newTeamCreateTestEnvWithMode(t, "")
	if _, err := fixture.env.Run.Run(t.Context(), fixture.project, []string{"amq", "provider-path"}); err != nil {
		t.Fatalf("team-create child found a provider on PATH: %v", err)
	}
}

func shellTestQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func provisionTeamTestRoster(sessionRoot string, handles []string) ([]string, error) {
	cfg, err := config.LoadConfig(filepath.Join(sessionRoot, "meta", "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		cfg = config.Config{Version: 1, CreatedUTC: time.Now().UTC().Format(time.RFC3339)}
	} else if err != nil {
		return nil, err
	}
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	cfg.Agents = append(cfg.Agents, handles...)
	slices.Sort(cfg.Agents)
	cfg.Agents = slices.Compact(cfg.Agents)
	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		return nil, err
	}
	root, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	for _, handle := range handles {
		if err := root.EnsureAgentDirs(handle); err != nil {
			return nil, err
		}
	}
	if err := config.WriteConfigOn(root, cfg, true); err != nil {
		return nil, err
	}
	return cfg.Agents, nil
}

// teamTestRoster is the roster of a committed launch. A real session always has
// more mailboxes than the seats: user, and one for each handle of the base
// roster. Fake launches without them hid that team new refused every real team
// (agent-message-queue-e180).
func teamTestRoster(desired, present []string) launchapi.RosterDriftV1 {
	return launchapi.RosterDriftV1{Desired: desired, Present: present, Extra: []string{"claude", "user"}}
}

func readyTeamStartup(context.Context, board.Env, teamCreatePlan, ownerCommandFunc) teamStartupReport {
	return teamStartupReport{state: teamSeatReady}
}

func newTeamTestOperations(t *testing.T, base string, capability bool, applyCall *int) teamCreateOperations {
	t.Helper()
	operations := newTeamTestOperationsForRecovery(t, base, capability, applyCall, true)
	operations.confirmedTrust = true
	return operations
}

func newTeamTestOperationsForRecovery(t *testing.T, base string, capability bool, applyCall *int, expectedRecovery bool) teamCreateOperations {
	t.Helper()
	action := launchapi.RequiredActionV1{ActionID: "sha256:" + strings.Repeat("1", 64), Kind: launchapi.RequiredActionTrustConfirmation,
		ReasonCode: "trust_confirmation_required", AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject, launchapi.DecisionDeny}}
	if capability {
		action.ActionID = "sha256:" + strings.Repeat("2", 64)
		action.Kind, action.ReasonCode = launchapi.RequiredActionUnsupportedCapability, "provider_capability_missing"
		action.AllowedDecisions = []launchapi.DecisionChoiceV1{launchapi.DecisionAcceptDegraded, launchapi.DecisionAbort}
	}
	var actions []launchapi.RequiredActionV1
	return teamCreateOperations{
		startup: readyTeamStartup,
		prepare: func(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
			if err := request.Validate(); err != nil {
				t.Fatalf("invalid fake prepare request: %v, request = %+v", err, request)
				return launchapi.PrepareResultV1{}, err
			}
			if request.Target.SessionRoot != filepath.Join(base, request.Target.Session) || request.Target.BaseRoot != "" || request.Launcher != "tmux" {
				return launchapi.PrepareResultV1{}, errors.New("wrong authenticated team target")
			}
			if request.RecoverExitedSeats != expectedRecovery {
				return launchapi.PrepareResultV1{}, errors.New("team launch changed the approved recovery value")
			}
			actions = []launchapi.RequiredActionV1{action}
			return launchapi.PrepareResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
				Outcome: teamTestPrepareOutcome(actions), SubjectDigest: "sha256:" + strings.Repeat("4", 64),
				Preview: launchapi.PreviewV1{Target: request.Target, Backend: "tmux"}, RequiredActions: actions}, nil
		},
		apply: func(_ context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
			*applyCall++
			if err := request.Validate(); err != nil {
				t.Fatalf("invalid fake apply request: %v", err)
				return launchapi.ApplyResultV1{}, err
			}
			if request.SubjectDigest != "sha256:"+strings.Repeat("4", 64) || len(actions) > 0 && (len(request.Decisions) != 1 || request.Decisions[0].ActionID != action.ActionID) {
				return launchapi.ApplyResultV1{}, errors.New("wrong subject or decision")
			}
			if len(actions) > 0 && request.Decisions[0].Choice != launchapi.DecisionTrustExactSubject && request.Decisions[0].Choice != launchapi.DecisionAcceptDegraded {
				return launchapi.ApplyResultV1{}, errors.New("unauthorized launch choice")
			}
			var roster []string
			var observations []launchapi.ParticipantObservationV1
			for _, participant := range request.Prepare.Intent.Participants {
				observations = append(observations, launchapi.ParticipantObservationV1{Handle: participant.Handle, Runnable: participant.Runnable})
				if participant.Runnable {
					roster = append(roster, participant.Handle)
				}
			}
			slices.Sort(roster)
			present, err := provisionTeamTestRoster(request.Prepare.Target.SessionRoot, roster)
			if err != nil {
				return launchapi.ApplyResultV1{}, err
			}
			return launchapi.ApplyResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
				SubjectDigest: request.SubjectDigest, Backend: "tmux", Outcome: "applied", Disposition: launchapi.MutationDispositionCommittedV1,
				BindingGeneration: "generation-1", Roster: teamTestRoster(slices.Clone(roster), present), Observations: observations}, nil
		},
	}
}

func teamTestPrepareOutcome(actions []launchapi.RequiredActionV1) string {
	if len(actions) > 0 {
		return launchapi.PrepareOutcomeActionRequired
	}
	return launchapi.PrepareOutcomeReady
}

func TestTeamCreateOneStartAndReplay(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	before, err := os.ReadFile(filepath.Join(f.base, "meta", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	ops := newTeamTestOperations(t, f.base, false, &f.applyCall)
	ops.confirmedTrust = true
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, ops, func(context.Context) bool { return true })
	if result.Indeterminate || result.Reason != "" || result.ID != "message-one" || f.applyCall != 1 {
		calls, _ := os.ReadFile(filepath.Join(f.evidence, "calls.ndjson"))
		t.Fatalf("first Start result = %+v, apply calls = %d, fake calls = %s", result, f.applyCall, calls)
	}
	after, _ := os.ReadFile(filepath.Join(f.base, "meta", "config.json"))
	if !bytes.Equal(before, after) {
		t.Fatal("the hub roster changed")
	}
	record, found, err := f.store.LookupOwnerAction(f.answer)
	if err != nil || !found || record.State != teamComplete || !record.Terminal {
		t.Fatalf("completed action record = %+v, %v, %v", record, found, err)
	}
	if bytes.Contains(record.Payload, []byte(f.request.Mission)) {
		t.Fatal("Mission was copied into the action payload")
	}
	stored, err := team.List(f.base)
	storedJSON, _ := json.Marshal(stored)
	if err != nil || len(stored) != 1 || stored[0].Name != "alpha" || len(stored[0].Coders) != 1 || stored[0].Coders[0].Handle != "alpha-1" ||
		bytes.Contains(storedJSON, []byte(f.request.Mission)) || bytes.Contains(storedJSON, []byte("repo_key")) {
		t.Fatalf("Team record = %s, %v", storedJSON, err)
	}
	replayed := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, ops, func(context.Context) bool { return true })
	if !replayed.Replayed || replayed.ID != "message-one" || f.applyCall != 1 {
		t.Fatalf("terminal replay = %+v, apply calls = %d", replayed, f.applyCall)
	}
	mission, _ := os.ReadFile(teamTestEvidence("mission"))
	if !strings.HasPrefix(string(mission), f.request.Mission+"\n\nTeam operating rule:\n") {
		t.Fatalf("Mission brief did not preserve the owner's exact words: %q", mission)
	}
	for _, required := range []string{
		"OWNER SAID:", "--to dispatch --session operations", "--kind event --notify passive", "Do not forward questions, status checks or chat",
		"When unsure, forward", "Wake the coordinator only for an act-now request.", teamLeadQualityBar,
	} {
		if !strings.Contains(string(mission), required) {
			t.Fatalf("Mission brief lacks %q: %q", required, mission)
		}
	}
}

func TestTeamLeadTagRuleMatchesCanonicalReference(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "amq-lead", "references", "task-tags.md"))
	if err != nil {
		t.Fatal(err)
	}
	const heading = "# Task tags\n"
	if !strings.HasPrefix(string(data), heading) {
		t.Fatal("canonical task tag heading changed")
	}
	want := strings.TrimSpace(strings.TrimPrefix(string(data), heading))
	if teamLeadTagRule != want {
		t.Fatalf("lead brief task tags differ from the canonical AMQ reference")
	}
}

func TestTeamLeadRelayUsesLiteralStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the relay example is a POSIX shell command")
	}
	coordinator := board.TeamCoordinator{Handle: "dispatch", Session: "operations"}
	brief, err := teamLeadBrief(board.TeamCreateRequest{Mission: "Preserve the exact mission."}, coordinator)
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(brief, "amq send --to dispatch")
	if start < 0 {
		t.Fatalf("relay command is missing: %s", brief)
	}
	relay := brief[start:]
	end := strings.Index(relay, "AMQ_OWNER_WORDS\n")
	if end < 0 {
		t.Fatalf("literal heredoc is missing: %s", relay)
	}
	relay = relay[:end+len("AMQ_OWNER_WORDS\n")]
	ownerWords := "Keep $HOME, \"double quotes\", 'single quotes', and `printf shell-expanded` literal"
	relay = strings.Replace(relay, "<the owner's exact words>", ownerWords, 1)
	bin := t.TempDir()
	bodyPath := filepath.Join(t.TempDir(), "body")
	argvPath := filepath.Join(t.TempDir(), "argv")
	fake := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGV_FILE\"\ncat > \"$BODY_FILE\"\n"
	if err := os.WriteFile(filepath.Join(bin, "amq"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", relay)
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "BODY_FILE="+bodyPath, "ARGV_FILE="+argvPath)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("literal relay failed: %v\n%s\ncommand:\n%s", err, output, relay)
	}
	body, err := os.ReadFile(bodyPath)
	if err != nil || string(body) != "OWNER SAID: "+ownerWords+"\n" {
		t.Fatalf("relay body = %q, error=%v", body, err)
	}
	argv, err := os.ReadFile(argvPath)
	if err != nil || !strings.Contains(string(argv), "--body\n-\n") {
		t.Fatalf("relay argv = %q, error=%v", argv, err)
	}
}

// The coordinator home guide gives the owner a message that adds the relay
// rule to a lead created without one. It must match the rule of a new brief.
func TestCoordinatorHomeGuideQuotesTheBriefRelayRule(t *testing.T) {
	guide, err := os.ReadFile(filepath.Join(amqBoardTestPackageDir(), "..", "..", "docs", "coordinator-home.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, block, found := strings.Cut(string(guide), "<<'RULE'\n")
	block, _, closed := strings.Cut(block, "\nRULE\n")
	if !found || !closed {
		t.Fatal("the guide has no RULE message")
	}
	brief, err := teamLeadBrief(board.TeamCreateRequest{Mission: "Read."}, board.TeamCoordinator{Handle: "coordinator", Session: "office"})
	if err != nil {
		t.Fatal(err)
	}
	_, rule, _ := strings.Cut(brief, "Team operating rule:\n")
	rule, _, _ = strings.Cut(rule, "\n\n")
	if want := "Team operating rule:\n" + rule; block != want {
		t.Fatalf("guide rule:\n%s\nbrief rule:\n%s", block, want)
	}
}

func TestTeamCreateCoordinatorRouting(t *testing.T) {
	roster := []board.RosterSession{{Session: "operations", Agents: []board.RosterAgent{
		{RosterEntry: board.RosterEntry{Session: "operations", Handle: "dispatch", Role: "coordinator", ValidHandle: true}},
		{RosterEntry: board.RosterEntry{Session: "", Handle: "user", Role: "coordinator", Human: true, ValidHandle: true}},
		{RosterEntry: board.RosterEntry{Session: "operations", Handle: "worker", Role: "coder", ValidHandle: true}},
	}}}
	coordinator, count := board.TeamCoordinatorFromRoster(roster)
	if count != 1 || coordinator.Handle != "dispatch" || coordinator.Session != "operations" {
		t.Fatalf("published coordinator = %+v, count %d", coordinator, count)
	}
	brief, err := teamLeadBrief(board.TeamCreateRequest{Mission: "Preserve the exact mission."}, coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(brief, "amq send --to dispatch --session operations --kind event --notify passive") || !strings.Contains(brief, teamLeadQualityBar) || !strings.Contains(brief, teamLeadTagRule) {
		t.Fatalf("coordinator brief = %q", brief)
	}
	without, err := teamLeadBrief(board.TeamCreateRequest{Mission: "Preserve the exact mission."}, board.TeamCoordinator{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(without, "Run: amq send") || !strings.Contains(without, "No upward relay command was included.") {
		t.Fatalf("brief without a coordinator = %q", without)
	}
}

func TestTeamCreateRefusesAmbiguousCoordinatorBeforeReservation(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	f.state.Input.Results[0].Result.Roster = append(f.state.Input.Results[0].Result.Roster, board.RosterEntry{Session: "other", Handle: "another", Role: "coordinator", ValidHandle: true})
	f.state.Input.Results[0].Result.AMQ.Sessions = append(f.state.Input.Results[0].Result.AMQ.Sessions, board.SessionInfo{Name: "other"})
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, newTeamTestOperations(t, f.base, false, &f.applyCall), func(context.Context) bool { return true })
	if result.Reason == "" || result.ActionID != f.answer.ActionID || result.Indeterminate || f.applyCall != 0 {
		t.Fatalf("ambiguous coordinator result = %+v", result)
	}
	if _, found, err := f.store.LookupOwnerAction(f.answer); err != nil || found {
		t.Fatalf("ambiguous Start reserved an action: found=%t, err=%v", found, err)
	}
	if _, err := os.Stat(filepath.Join(f.base, "alpha")); !os.IsNotExist(err) {
		t.Fatalf("ambiguous Start created a session: %v", err)
	}
}

// agent-message-queue-pa6d: the board showed only "inspect the board log"
// even when Prepare supplied the launcher's real detection failure.
func TestRunTeamLaunchPrepareRefusals(t *testing.T) {
	for _, test := range []struct {
		name, reason, evidence, want string
	}{
		{name: "without evidence", reason: "placement_unsupported", want: "launch preparation refused before mutation; inspect the board log"},
		{name: "launcher detection", reason: "launcher_not_available", evidence: `tmux: cannot open "/home/John Smith/tmux socket": permission denied`,
			want: "launch preparation refused before mutation: tmux: cannot open <path>: permission denied"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newTeamCreateTestEnvWithMode(t, "")
			ops := newTeamTestOperationsForRecovery(t, f.base, false, &f.applyCall, true)
			ops.prepare = func(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
				return launchapi.PrepareResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
					Outcome: launchapi.PrepareOutcomeUnsupported, Reason: test.reason, Evidence: test.evidence}, nil
			}
			result := runTeamLaunch(t.Context(), f.store, f.env, board.OwnerActionRecord{State: teamSetupApplied}, f.answer, f.plan, ops)
			if result.Reason != test.want || strings.Contains(result.Reason, "John Smith") || strings.Contains(result.LogCause, "John Smith") || f.applyCall != 0 {
				t.Fatalf("Prepare refusal = %+v, applies = %d", result, f.applyCall)
			}
		})
	}
}

// The page and staged controller run through Live.Submit. The test replaces
// only external commands and launch operations; production dispatch is unchanged.
func TestTeamCreateChoiceAndAbort(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	if _, found, err := f.store.ReserveOwnerAction(f.answer, teamSetupApplied); err != nil || found {
		t.Fatalf("reserve = %v, %t", err, found)
	}
	f.plan.Launcher = "tmux"
	record, _, _ := f.store.LookupOwnerAction(f.answer)
	ops := newTeamTestOperationsForRecovery(t, f.base, true, &f.applyCall, true)
	result := runTeamLaunch(t.Context(), f.store, f.env, record, f.answer, f.plan, ops)
	if result.Indeterminate || len(result.Choices) != 1 || result.Choices[0].Kind != string(launchapi.RequiredActionUnsupportedCapability) || f.applyCall != 0 {
		t.Fatalf("required choice = %+v, apply calls = %d", result, f.applyCall)
	}
	saved, found, err := f.store.LookupOwnerAction(f.answer)
	if err != nil || !found || saved.State != teamLaunchPrepared || saved.Terminal {
		t.Fatalf("saved choice = %+v, %v, %v", saved, found, err)
	}
	answer := f.answer
	answer.Item = result.Choices[0].ActionID
	answer.Option = string(launchapi.DecisionAbort)
	record, _, _ = f.store.LookupOwnerAction(answer)
	plan, err := decodeTeamCreatePlan(record.Payload, f.request, f.store)
	if err != nil {
		t.Fatal(err)
	}
	result = runTeamLaunch(t.Context(), f.store, f.env, record, answer, plan, ops)
	if !strings.Contains(result.Reason, "Launch aborted") || strings.Contains(result.Reason, "launch close") || f.applyCall != 0 {
		t.Fatalf("abort = %+v, apply calls = %d", result, f.applyCall)
	}
	saved, _, _ = f.store.LookupOwnerAction(answer)
	if saved.State != teamRefused || !saved.Terminal {
		t.Fatalf("abort state = %+v", saved)
	}
}

func TestTeamCreateIndependentLaunchDecisionsAndDeny(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	trust := launchapi.RequiredActionV1{ActionID: "sha256:" + strings.Repeat("1", 64), Kind: launchapi.RequiredActionTrustConfirmation,
		AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject, launchapi.DecisionDeny}}
	ack := launchapi.RequiredActionV1{ActionID: "sha256:" + strings.Repeat("2", 64), Kind: launchapi.RequiredActionUnsupportedCapability,
		AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionAcceptDegraded, launchapi.DecisionAbort}}
	actions := []launchapi.RequiredActionV1{trust, ack}
	ops := newTeamTestOperationsForRecovery(t, f.base, false, &f.applyCall, true)
	ops.prepare = func(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		return launchapi.PrepareResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
			Outcome: launchapi.PrepareOutcomeActionRequired, SubjectDigest: "sha256:" + strings.Repeat("4", 64),
			Preview: launchapi.PreviewV1{Target: request.Target, Backend: "tmux"}, RequiredActions: actions}, nil
	}
	ops.apply = func(_ context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		f.applyCall++
		if len(request.Decisions) != 2 || request.Decisions[0].ActionID != trust.ActionID || request.Decisions[0].Choice != launchapi.DecisionTrustExactSubject ||
			request.Decisions[1].ActionID != ack.ActionID || request.Decisions[1].Choice != launchapi.DecisionAcceptDegraded {
			t.Fatalf("Apply decisions = %+v", request.Decisions)
		}
		handles := make([]string, 0, len(request.Prepare.Intent.Participants))
		for _, participant := range request.Prepare.Intent.Participants {
			if participant.Runnable {
				handles = append(handles, participant.Handle)
			}
		}
		slices.Sort(handles)
		present, err := provisionTeamTestRoster(request.Prepare.Target.SessionRoot, handles)
		if err != nil {
			t.Fatal(err)
		}
		return launchapi.ApplyResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
			SubjectDigest: request.SubjectDigest, Backend: "tmux", Outcome: "applied", Disposition: launchapi.MutationDispositionCommittedV1,
			BindingGeneration: "generation-1", Roster: teamTestRoster(handles, present)}, nil
	}
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, ops, func(context.Context) bool { return true })
	if len(result.Choices) != 2 {
		t.Fatalf("initial choices = %+v", result.Choices)
	}
	answer := f.answer
	answer.Item, answer.Option = trust.ActionID, string(launchapi.DecisionTrustExactSubject)
	result = submitTeamCreate(t.Context(), f.store, f.env, f.state, answer, ops, func(context.Context) bool { return true })
	if len(result.Choices) != 1 || result.Choices[0].ActionID != ack.ActionID || f.applyCall != 0 {
		t.Fatalf("partial choices = %+v, applies = %d", result.Choices, f.applyCall)
	}
	record, found, err := f.store.LookupOwnerAction(answer)
	if err != nil || !found {
		t.Fatalf("partial decision record: found=%t err=%v", found, err)
	}
	saved, err := decodeTeamCreatePlan(record.Payload, f.request, f.store)
	if err != nil || len(saved.Decisions) != 1 || saved.Decisions[0].ActionID != trust.ActionID || saved.Decisions[0].Choice != launchapi.DecisionTrustExactSubject {
		t.Fatalf("saved partial decisions = %+v, err=%v", saved.Decisions, err)
	}
	answer.Item, answer.Option = ack.ActionID, string(launchapi.DecisionAcceptDegraded)
	result = submitTeamCreate(t.Context(), f.store, f.env, f.state, answer, ops, func(context.Context) bool { return true })
	if result.Reason != "" || f.applyCall != 1 {
		t.Fatalf("completed independent decisions = %+v, applies = %d", result, f.applyCall)
	}
}

func TestTeamCreateSignedStartConfirmsOnlyTrust(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	trust := launchapi.RequiredActionV1{ActionID: "sha256:" + strings.Repeat("1", 64), Kind: launchapi.RequiredActionTrustConfirmation,
		AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject, launchapi.DecisionDeny}}
	ack := launchapi.RequiredActionV1{ActionID: "sha256:" + strings.Repeat("2", 64), Kind: launchapi.RequiredActionUnsupportedCapability,
		AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionAcceptDegraded, launchapi.DecisionAbort}}
	if _, found, err := f.store.ReserveOwnerAction(f.answer, teamSetupApplied); err != nil || found {
		t.Fatalf("reserve = %v, %t", err, found)
	}
	f.plan.Launcher = "tmux"
	record, _, _ := f.store.LookupOwnerAction(f.answer)
	ops := newTeamTestOperationsForRecovery(t, f.base, false, &f.applyCall, true)
	ops.confirmedTrust = true
	ops.prepare = func(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		return launchapi.PrepareResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
			Outcome: launchapi.PrepareOutcomeActionRequired, SubjectDigest: "sha256:" + strings.Repeat("4", 64),
			Preview: launchapi.PreviewV1{Target: request.Target, Backend: "tmux"}, RequiredActions: []launchapi.RequiredActionV1{trust, ack}}, nil
	}
	result := runTeamLaunch(t.Context(), f.store, f.env, record, f.answer, f.plan, ops)
	if len(result.Choices) != 1 || result.Choices[0].ActionID != ack.ActionID || result.Reason != "" || f.applyCall != 0 {
		t.Fatalf("signed Start mixed choices = %+v, applies = %d", result, f.applyCall)
	}
	savedRecord, _, _ := f.store.LookupOwnerAction(f.answer)
	saved, err := decodeTeamCreatePlan(savedRecord.Payload, f.request, f.store)
	if err != nil || len(saved.Decisions) != 1 || saved.Decisions[0].ActionID != trust.ActionID {
		t.Fatalf("signed Start saved decisions = %+v, err = %v", saved.Decisions, err)
	}
	answer := f.answer
	answer.Item, answer.Option = ack.ActionID, string(launchapi.DecisionAcceptDegraded)
	var appliedDecisions []launchapi.DecisionV1
	ops.apply = func(ctx context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		appliedDecisions = slices.Clone(request.Decisions)
		return launchapi.ApplyResultV1{}, errors.New("stop after recording the apply request")
	}
	_ = runTeamLaunch(t.Context(), f.store, f.env, savedRecord, answer, saved, ops)
	if len(appliedDecisions) != 2 || f.applyCall != 0 {
		t.Fatalf("saved trust plus unrelated answer: apply decisions = %+v", appliedDecisions)
	}
	f = newTeamCreateTestEnvWithMode(t, "")
	if _, found, err := f.store.ReserveOwnerAction(f.answer, teamSetupApplied); err != nil || found {
		t.Fatalf("reserve mixed continuation = %v, %t", err, found)
	}
	f.plan.Launcher = "tmux"
	record, _, _ = f.store.LookupOwnerAction(f.answer)
	ops = newTeamTestOperationsForRecovery(t, f.base, false, &f.applyCall, true)
	ops.prepare = func(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		return launchapi.PrepareResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
			Outcome: launchapi.PrepareOutcomeActionRequired, SubjectDigest: "sha256:" + strings.Repeat("4", 64),
			Preview: launchapi.PreviewV1{Target: request.Target, Backend: "tmux"}, RequiredActions: []launchapi.RequiredActionV1{trust, ack}}, nil
	}
	result = runTeamLaunch(t.Context(), f.store, f.env, record, f.answer, f.plan, ops)
	if len(result.Choices) != 2 {
		t.Fatalf("initial mixed choices = %+v", result)
	}
	savedRecord, _, _ = f.store.LookupOwnerAction(f.answer)
	saved, err = decodeTeamCreatePlan(savedRecord.Payload, f.request, f.store)
	if err != nil {
		t.Fatal(err)
	}
	answer = f.answer
	answer.Item, answer.Option = ack.ActionID, string(launchapi.DecisionAcceptDegraded)
	result = runTeamLaunch(t.Context(), f.store, f.env, savedRecord, answer, saved, ops)
	if len(result.Choices) != 1 || result.Choices[0].ActionID != trust.ActionID || result.Reason != "" || f.applyCall != 0 {
		t.Fatalf("unrelated answer auto-confirmed trust = %+v, applies = %d", result, f.applyCall)
	}
	answer.Item, answer.Option = "sha256:"+strings.Repeat("f", 64), string(launchapi.DecisionAcceptDegraded)
	result = runTeamLaunch(t.Context(), f.store, f.env, savedRecord, answer, saved, ops)
	if result.Reason != "the launch choice is unknown; review the current choices" || f.applyCall != 0 {
		t.Fatalf("unknown answer = %+v, applies = %d", result, f.applyCall)
	}
}

func TestTeamCreateTrustDenyRefusesAndRollsBack(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	prepared := launchapi.PrepareResultV1{RequiredActions: []launchapi.RequiredActionV1{{ActionID: "sha256:" + strings.Repeat("1", 64),
		Kind: launchapi.RequiredActionTrustConfirmation, AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject, launchapi.DecisionDeny}}}}
	ops := newTeamTestOperationsForRecovery(t, f.base, false, &f.applyCall, true)
	ops.prepare = func(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		result, err := newTeamTestOperationsForRecovery(t, f.base, false, new(int), true).prepare(context.Background(), request)
		result.RequiredActions = prepared.RequiredActions
		result.Outcome = launchapi.PrepareOutcomeActionRequired
		return result, err
	}
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, ops, func(context.Context) bool { return true })
	if len(result.Choices) != 1 {
		t.Fatalf("initial trust choices = %+v", result)
	}
	answer := f.answer
	answer.Item, answer.Option = result.Choices[0].ActionID, string(launchapi.DecisionDeny)
	result = submitTeamCreate(t.Context(), f.store, f.env, f.state, answer, ops, func(context.Context) bool { return true })
	if result.Outcome != "refused" || !strings.Contains(result.Reason, "Launch aborted") || f.applyCall != 0 {
		t.Fatalf("trust Deny = %+v, applies = %d", result, f.applyCall)
	}
	saved, _, _ := f.store.LookupOwnerAction(answer)
	if saved.State != teamRefused || !saved.Terminal {
		t.Fatalf("trust Deny saved state = %+v", saved)
	}
}

func TestTeamCreateSessionBindsChildRootAndFleet(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	plan, _, err := createTeamSession(t.Context(), f.store, f.env, f.plan, teamCreateOperations{})
	if err != nil {
		t.Fatalf("createTeamSession: %v", err)
	}
	if plan.SessionRootID == "" {
		t.Fatal("the child session identity was not recorded")
	}
	fleet, err := os.ReadFile(plan.FleetPath)
	if err != nil || !bytes.Equal(fleet, plan.FleetData) {
		t.Fatalf("board-owned fleet = %v", err)
	}
}

func TestTeamCreateKeepsActionSnapshotWithinJournalLimit(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	repository := f.plan.Repository
	repository.Models = map[string]string{f.request.Coders[0].Model: "model-coder"}
	repository.HarnessModels = map[string]map[string]string{"codex": {}}
	for i := 0; i < 2048; i++ {
		suffix := fmt.Sprintf("%04d", i)
		repository.Models["model-"+suffix] = "full-model-" + suffix
		repository.HarnessModels["codex"]["model-"+suffix] = "full-model-" + suffix
	}
	plan, err := makeTeamCreatePlan(f.request, repository, f.store, f.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	if plan.Repository.HarnessModels != nil {
		t.Fatalf("schema-1 snapshot retained %d new catalogs", len(plan.Repository.HarnessModels))
	}
	if len(plan.Repository.Models) != 1 || plan.Repository.Models["standard"] != "model-coder" {
		t.Fatalf("snapshot retained unused model choices: %+v", plan.Repository.Models)
	}
	raw, err := json.Marshal(plan)
	if err != nil || len(raw) > 16<<10 {
		t.Fatalf("snapshot exceeds the action journal limit: %d, %v", len(raw), err)
	}
}

func TestTeamCreatePlanRefusesUnknownRepositoryKey(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	raw, err := json.Marshal(f.plan)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	document["repository"].(map[string]any)["zzz"] = 1
	raw, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeTeamCreatePlan(raw, f.request, f.store); err == nil {
		t.Fatal("saved plan accepted an unknown repository key")
	}
}

func TestTeamCreateRejectsMalformedRequiredActions(t *testing.T) {
	action := launchapi.RequiredActionV1{ActionID: "sha256:" + strings.Repeat("2", 64), Kind: launchapi.RequiredActionUnsupportedCapability,
		ReasonCode: "provider_capability_missing", AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionAbort}}
	for _, prepared := range []launchapi.PrepareResultV1{
		{RequiredActions: []launchapi.RequiredActionV1{action, action}},
		{RequiredActions: []launchapi.RequiredActionV1{{ActionID: "sha256:abcd", Kind: launchapi.RequiredActionUnsupportedCapability}}},
	} {
		if _, err := teamLaunchChoices(prepared); err == nil {
			t.Fatalf("accepted malformed required actions: %+v", prepared.RequiredActions)
		}
	}
}

// agent-message-queue-lo9s: only the declaration of an ended team of this
// project may be replaced.
func TestTeamCreateRefusesDifferentDeclarationBeforeMutation(t *testing.T) {
	const (
		remove = "amq session remove --root BASE another-team"
		end    = "amq launch close --root BASE/another-team --stop and then " + remove
		ways   = ". To continue, choose another project root for this team (for example a lead worktree) in board config team.roots. Or "
		reuse  = "run amq team new again with the name another-team and the same seats, or "
		unused = " if nothing else needs this declaration"
	)
	for _, tc := range []struct {
		name, state string
		foreign     bool   // the record names another project
		session     bool   // the session folder exists
		root        string // the session that .amqrc selects, if it exists
		want        string // BASE stands for the queue, LAUNCH and AMQRC for the files
	}{
		{"no record", "", false, false, "another-team", "project PROJECT already declares team another-team without a Team record" + ways + reuse + "remove LAUNCH and AMQRC" + unused},
		{"no record with a session", "", false, true, "another-team", "without a Team record" + ways + "first end its session: " + end + " and then " + reuse + "remove LAUNCH and AMQRC" + unused},
		// The session of that name belonged to the hub, and the refusal told the
		// person to end it.
		{"no record and a session of the hub", "", false, true, "a-queue", "without a Team record" + ways + "remove LAUNCH and AMQRC" + unused},
		{"open record", "open", false, true, "", ", or end that team first: " + end},
		{"open record of a removed session", "open", false, false, "", ", or end that team first: " + remove},
		{"open team of another project", "open", true, true, "", "belongs to another project" + ways + "remove LAUNCH" + unused},
		{"ended team of another project", "closed", true, false, "", "belongs to another project" + ways + "remove LAUNCH" + unused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTeamCreateTestEnvWithMode(t, "")
			project := f.project
			if tc.foreign {
				project = t.TempDir()
			}
			if tc.state != "" {
				writeTeamRecordForTest(t, f.base, project, "another-team", tc.state)
			}
			if tc.session {
				if err := os.Mkdir(filepath.Join(f.base, "another-team"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			raw := writeTeamDeclarationForTest(t, f.project, "another-team")
			amqrc := filepath.Join(f.project, ".amqrc")
			if tc.root != "" {
				if err := os.WriteFile(amqrc, mustTeamProofJSON(t, map[string]string{"root": filepath.Join(f.base, tc.root)}), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want := strings.NewReplacer("BASE", f.base, "PROJECT", f.project, "LAUNCH", filepath.Join(f.project, ".amq", "launch.json"), "AMQRC", amqrc).Replace(tc.want)
			result := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, newTeamTestOperations(t, f.base, false, &f.applyCall), func(context.Context) bool { return true })
			if result.Indeterminate || !strings.Contains(result.Reason, "already declares team another-team") ||
				!strings.HasSuffix(result.Reason, want) {
				t.Fatalf("declaration refusal = %+v", result)
			}
			if after, err := os.ReadFile(filepath.Join(f.project, ".amq", "launch.json")); err != nil || !bytes.Equal(raw, after) {
				t.Fatalf("declaration changed: %v", err)
			}
			if _, err := os.Stat(filepath.Join(f.base, "alpha")); !os.IsNotExist(err) {
				t.Fatalf("session was created: %v", err)
			}
			if _, _, err := f.store.LookupOwnerAction(f.answer); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func writeTeamDeclarationForTest(t *testing.T, project, name string) []byte {
	t.Helper()
	raw := []byte("{\n  \"schema\": 1,\n  \"default_session\": \"" + name + "\",\n  \"agents\": [{\"handle\": \"" + name + "-lead\", \"command\": [\"claude\"]}]\n}\n")
	if err := os.MkdirAll(filepath.Join(project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".amq", "launch.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return raw
}

// writeTeamRecordForTest records a launched team, open or ended.
func writeTeamRecordForTest(t *testing.T, base, project, name, state string) {
	t.Helper()
	record := team.Record{
		Schema: team.SchemaVersion, Name: name, Repo: project, Session: name, State: "open",
		SubjectDigest: "sha256:" + strings.Repeat("a", 64), CreatedUTC: "2026-12-09T20:00:00Z",
		Lead: team.Seat{Handle: name + "-lead", Program: "claude", Model: "old-model", Worktree: project}, Coders: []team.Seat{},
	}
	if err := team.EnsureRecord(base, record); err != nil {
		t.Fatal(err)
	}
	if state != "closed" {
		return
	}
	path := filepath.Join(base, "extensions", "amq-team", "teams", name+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte(`"state": "open"`), []byte(`"state": "closed", "closed_utc": "2026-12-09T21:00:00Z"`), 1)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if record, err := team.ReadRecord(base, name); err != nil || record.State != state {
		t.Fatalf("test record = %+v, %v", record, err)
	}
}

func TestTeamCreateUncertainMissionDoesNotRetry(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "send-failure")
	ops := newTeamTestOperations(t, f.base, false, &f.applyCall)
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, ops, func(context.Context) bool { return true })
	if !result.Indeterminate || f.applyCall != 1 {
		t.Fatalf("uncertain Mission = %+v", result)
	}
	first, err := os.ReadFile(teamTestEvidence("send-count"))
	if err != nil || string(first) != "1" {
		t.Fatalf("send count = %q, %v", first, err)
	}
	result = submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, ops, func(context.Context) bool { return true })
	if !result.Indeterminate {
		t.Fatalf("retry was not held: %+v", result)
	}
	second, _ := os.ReadFile(teamTestEvidence("send-count"))
	if !bytes.Equal(first, second) {
		t.Fatalf("Mission was retried: %q -> %q", first, second)
	}
}
