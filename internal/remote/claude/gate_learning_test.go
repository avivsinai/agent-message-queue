package claude

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
)

func gateLearningStatePath(home string) string {
	return filepath.Join(home, ".amq", "extensions", "permlearn", "state.json")
}

func readGateLearningState(t *testing.T, home string) (string, struct {
	Records map[string]struct {
		Sources []string `json:"sources"`
		Event   struct {
			Denied      bool   `json:"denied"`
			Project     string `json:"project"`
			ProjectRoot string `json:"project_root"`
			ProjectID   string `json:"project_id"`
		} `json:"event"`
	} `json:"records"`
}) {
	t.Helper()
	data, err := os.ReadFile(gateLearningStatePath(home))
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Records map[string]struct {
			Sources []string `json:"sources"`
			Event   struct {
				Denied      bool   `json:"denied"`
				Project     string `json:"project"`
				ProjectRoot string `json:"project_root"`
				ProjectID   string `json:"project_id"`
			} `json:"event"`
		} `json:"records"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	return string(data), state
}

func TestGateLearningAskStoresNoSecretOrRawInput(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	command := testMergeCommand + " --body password=VSECRETC"
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayloadRaw(cwd, command)), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if _, decision, _ := gateResponse(t, output.String()); decision != "ask" {
		t.Fatalf("decision = %q", decision)
	}
	data, state := readGateLearningState(t, home)
	if len(state.Records) != 1 || strings.Contains(data, "VSECRETC") || strings.Contains(data, command) || strings.Contains(data, "tool_input") {
		t.Fatalf("learning state retained raw input: %s", data)
	}
	info, err := os.Stat(gateLearningStatePath(home))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode = %v, %v", info.Mode(), err)
	}
	dirInfo, err := os.Stat(filepath.Dir(gateLearningStatePath(home)))
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("state directory mode = %v, %v", dirInfo.Mode(), err)
	}
}

func TestGateLearningDenyRecordsDeniedSource(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	var output bytes.Buffer
	payload := gatePayloadWithPermissionMode(cwd, "gh pr merge 42", "plan")
	if code := RunGateHook(home, strings.NewReader(payload), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if _, decision, _ := gateResponse(t, output.String()); decision != "deny" {
		t.Fatalf("decision = %q", decision)
	}
	_, state := readGateLearningState(t, home)
	if len(state.Records) != 1 {
		t.Fatalf("records = %+v", state.Records)
	}
	for _, record := range state.Records {
		if !record.Event.Denied || len(record.Sources) != 1 || record.Sources[0] != "denied" {
			t.Fatalf("denied record = %+v", record)
		}
	}
}

func TestGateLearningPermissionDeniedRecordsAndFailsOpen(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	payload := strings.Replace(gatePayload(cwd, "rg --count file"), `"hook_event_name":"PreToolUse"`, `"hook_event_name":"PermissionDenied"`, 1)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(payload), &output); code != 0 || output.Len() != 0 {
		t.Fatalf("denied hook: exit = %d, output = %q", code, output.String())
	}
	_, state := readGateLearningState(t, home)
	if len(state.Records) != 1 {
		t.Fatalf("denied records = %+v", state.Records)
	}
	for _, record := range state.Records {
		if !record.Event.Denied {
			t.Fatalf("denied event = %+v", record.Event)
		}
	}
}

func TestGateLearningQueuePublishesOneDecisionQuestion(t *testing.T) {
	cwd, queue := t.TempDir(), t.TempDir()
	if err := fsq.EnsureAgentDirs(queue, "agent"); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(queue)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(queue, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	scope := &gateScope{root: root, actor: "agent", queue: true, phone: true}
	recordGateLearning(scope, []byte(gatePayload(cwd, "make test")), gate.Result{Decision: gate.Deny}, cwd)
	matches, err := filepath.Glob(filepath.Join(queue, "agents", "user", "inbox", "new", "*.md"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("questions = %v, %v", matches, err)
	}
	message, err := format.ReadMessageFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := format.ParseDecision(message.Header.Context); err != nil || !ok {
		t.Fatalf("decision question = %t, %v", ok, err)
	}
	if message.Header.Context[format.TaskRefKey] == "" {
		t.Fatal("learning task ref is missing")
	}
}

func TestGateLearningUnboundQueueRecordsWithoutPublishing(t *testing.T) {
	cwd, queue := t.TempDir(), t.TempDir()
	if err := fsq.EnsureAgentDirs(queue, "agent"); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(queue)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(queue, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	scope := &gateScope{root: root, actor: "agent", queue: true}
	recordGateLearning(scope, []byte(gatePayload(cwd, "make test")), gate.Result{Decision: gate.Deny}, cwd)
	matches, err := filepath.Glob(filepath.Join(queue, "agents", "user", "inbox", "new", "*.md"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("unbound seat published = %v, %v", matches, err)
	}
	if _, err := os.Stat(filepath.Join(queue, "extensions", "permlearn", "state.json")); err != nil {
		t.Fatalf("unbound seat did not record: %v", err)
	}
}

func TestGateLearningDisabledPolicyCreatesNoStateOrLock(t *testing.T) {
	home, cwd, queue := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range []string{"AM_ROOT", "AM_ME", "AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID", binding.EnvPath} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	for _, handle := range []string{"agent", "user"} {
		if err := fsq.EnsureAgentDirs(queue, handle); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(queue, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(queue, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", queue)
	t.Setenv("AM_ME", "agent")
	payload := strings.Replace(gatePayload(cwd, "make test"), `"hook_event_name":"PreToolUse"`, `"hook_event_name":"PermissionDenied"`, 1)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(payload), &output); code != 0 || output.Len() != 0 {
		t.Fatalf("denied hook: exit = %d, output = %q", code, output.String())
	}
	for _, name := range []string{"state.json", "state.lock"} {
		if _, err := os.Stat(filepath.Join(queue, "extensions", "permlearn", name)); !os.IsNotExist(err) {
			t.Fatalf("disabled policy created %s: %v", name, err)
		}
	}
}

func TestGateLearningBindingErrorKeepsGateDenial(t *testing.T) {
	home, queue, cwd := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range []string{"AM_ROOT", "AM_ME", "AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID", binding.EnvPath} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	for _, handle := range []string{"agent", "user"} {
		if err := fsq.EnsureAgentDirs(queue, handle); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(home, ".amq", "remote"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(home, ".amq", "remote", "bindings")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(queue, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(queue, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", queue)
	t.Setenv("AM_ME", "agent")
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "git status")), &output); code != 0 {
		t.Fatalf("gate exit = %d", code)
	}
	_, decision, reason := gateResponse(t, output.String())
	if decision != "deny" || !strings.Contains(reason, "gate scope:") {
		t.Fatalf("binding error decision = %q, reason = %q", decision, reason)
	}
}

func TestGateLearningPhoneGuardEndToEnd(t *testing.T) {
	for _, mode := range []string{"unbound", "mailbox", "mailbox-unknown", "mailbox-partial-hooks", "native", "mailbox-other-root", "mailbox-other-handle"} {
		t.Run(mode, func(t *testing.T) {
			home, cwd, queue := t.TempDir(), t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			store, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv(binding.EnvPath, filepath.Join(store, "binding.json"))
			for _, name := range []string{"AM_ROOT", "AM_ME", "AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID"} {
				t.Setenv(name, "")
				if err := os.Unsetenv(name); err != nil {
					t.Fatal(err)
				}
			}
			for _, handle := range []string{"agent", "user"} {
				if err := fsq.EnsureAgentDirs(queue, handle); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(filepath.Join(queue, "meta"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(queue, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AM_ROOT", queue)
			t.Setenv("AM_ME", "agent")
			settings := SettingsPath(home)
			if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(settings, []byte(`{}`), 0o600); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(home, "amq-remote")
			if err := os.WriteFile(bin, []byte("fixture"), 0o700); err != nil {
				t.Fatal(err)
			}
			if changed, err := OptInGateHook(home, settings, bin); err != nil || !changed {
				t.Fatalf("install gate = %t, %v", changed, err)
			}
			if mode == "mailbox-partial-hooks" {
				raw, err := os.ReadFile(settings)
				if err != nil {
					t.Fatal(err)
				}
				var document map[string]any
				if err := json.Unmarshal(raw, &document); err != nil {
					t.Fatal(err)
				}
				delete(document["hooks"].(map[string]any), "PermissionDenied")
				raw, err = json.Marshal(document)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(settings, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			holder, err := launch.HolderOf(os.Getpid())
			if err != nil {
				t.Skip("no process identity on this platform")
			}
			switch mode {
			case "mailbox", "mailbox-partial-hooks":
				err = binding.WriteNamed(binding.Binding{Carrier: binding.CarrierMailbox, Root: queue, Handle: "agent", Holder: holder, Name: "queue", Label: "queue"})
			case "mailbox-unknown":
				err = binding.WriteNamed(binding.Binding{Carrier: binding.CarrierMailbox, Root: queue, Handle: "agent", Name: "queue", Label: "queue"})
			case "mailbox-other-root":
				err = binding.WriteNamed(binding.Binding{Carrier: binding.CarrierMailbox, Root: t.TempDir(), Handle: "agent", Holder: holder, Name: "queue", Label: "queue"})
			case "mailbox-other-handle":
				err = binding.WriteNamed(binding.Binding{Carrier: binding.CarrierMailbox, Root: queue, Handle: "user", Holder: holder, Name: "queue", Label: "queue"})
			case "native":
				err = binding.WriteNamed(binding.Binding{Carrier: binding.CarrierNative, NativeSession: "fixture-session", Target: "claude:12345", Root: queue, Handle: "agent", Holder: holder, Name: "native", Label: "native"})
			}
			if err != nil {
				t.Fatalf("write binding: %v", err)
			}
			payload := strings.Replace(gatePayload(cwd, "make test"), `"hook_event_name":"PreToolUse"`, `"hook_event_name":"PermissionDenied"`, 1)
			var output bytes.Buffer
			if code := RunGateHook(home, strings.NewReader(payload), &output); code != 0 || output.Len() != 0 {
				t.Fatalf("denied hook: exit = %d, output = %q", code, output.String())
			}
			questions, _ := filepath.Glob(filepath.Join(queue, "agents", "user", "inbox", "new", "*.md"))
			if _, err := os.Stat(filepath.Join(queue, "extensions", "permlearn", "state.json")); err != nil {
				t.Fatalf("denied event was not recorded: %v", err)
			}
			want := 0
			if mode == "mailbox" {
				want = 1
			}
			if len(questions) != want {
				t.Fatalf("%s published %d questions, want %d", mode, len(questions), want)
			}
		})
	}
}

func learningQuestionMailboxFixture(t *testing.T) (string, string) {
	t.Helper()
	home, queue := t.TempDir(), t.TempDir()
	store, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(binding.EnvPath, filepath.Join(store, "binding.json"))
	for _, name := range []string{"AM_ROOT", "AM_ME", "AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	for _, handle := range []string{"agent", "user"} {
		if err := fsq.EnsureAgentDirs(queue, handle); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(queue, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(queue, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "amq-remote")
	if err := os.WriteFile(bin, []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	if changed, err := OptInGateHook(home, settings, bin); err != nil || !changed {
		t.Fatalf("install gate = %t, %v", changed, err)
	}
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Skip("no process identity on this platform")
	}
	if err := binding.WriteNamed(binding.Binding{Carrier: binding.CarrierMailbox, Root: queue, Handle: "agent", Holder: holder, Name: "queue", Label: "queue"}); err != nil {
		t.Fatal(err)
	}
	return home, queue
}

func requireLearningQuestionMailbox(t *testing.T, home, queue, want string) {
	t.Helper()
	name, err := LearningQuestionMailbox(home, queue, "agent", "")
	if err != nil || name != want {
		t.Fatalf("learning question mailbox = %q, %v; want %q", name, err, want)
	}
}

// A direct ownership check keeps openGateScope's policy guard from hiding a
// missing policy predicate in LearningQuestionMailbox.
func TestLearningQuestionMailboxPolicyGuard(t *testing.T) {
	home, queue := learningQuestionMailboxFixture(t)
	requireLearningQuestionMailbox(t, home, queue, "queue")
	if err := os.WriteFile(filepath.Join(queue, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	requireLearningQuestionMailbox(t, home, queue, "")
}

// The enabled policy stays satisfied so only the complete-hook predicate can
// refuse ownership after one required hook is removed.
func TestLearningQuestionMailboxHookGuard(t *testing.T) {
	home, queue := learningQuestionMailboxFixture(t)
	requireLearningQuestionMailbox(t, home, queue, "queue")
	settings := SettingsPath(home)
	raw, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	delete(document["hooks"].(map[string]any), "PermissionDenied")
	raw, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	requireLearningQuestionMailbox(t, home, queue, "")
}

func TestGateLearningAllowCreatesNoStateOrLock(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "make test")), &output); code != 0 || output.Len() != 0 {
		t.Fatalf("allow: exit = %d, output = %q", code, output.String())
	}
	for _, name := range []string{"state.json", "state.lock"} {
		path := filepath.Join(filepath.Dir(gateLearningStatePath(home)), name)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("allow created %s: %v", name, err)
		}
	}
}

func TestGateLearningSlackMessageIsNotStored(t *testing.T) {
	message := strings.Repeat("private message ", 20)
	payload := `{"hook_event_name":"PreToolUse","session_id":"fixture-session","permission_mode":"default","cwd":` + mustJSON(t.TempDir()) + `,"tool_use_id":"toolu_fixture","tool_name":"mcp__slack__send_message","tool_input":{"prompt":` + mustJSON(message) + `}}`
	home := t.TempDir()
	enableGateForTest(t, home)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(payload), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if _, decision, _ := gateResponse(t, output.String()); decision != "ask" {
		t.Fatalf("decision = %q", decision)
	}
	data, _ := readGateLearningState(t, home)
	if strings.Contains(data, "private message") {
		t.Fatalf("learning state retained message text: %s", data)
	}
}

func TestGateLearningScopeErrorCreatesNoStateOrLock(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ME", "")
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(t.TempDir(), "git status")), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if _, decision, _ := gateResponse(t, output.String()); decision != "deny" {
		t.Fatalf("decision = %q", decision)
	}
	for _, name := range []string{"state.json", "state.lock"} {
		path := filepath.Join(filepath.Dir(gateLearningStatePath(home)), name)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("scope error created %s: %v", name, err)
		}
	}
}

func TestGateLearningOversizedInputCreatesNoStateOrLock(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	command := "gh pr merge 42 --body " + strings.Repeat("x", 65<<10)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, command)), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	for _, name := range []string{"state.json", "state.lock"} {
		path := filepath.Join(filepath.Dir(gateLearningStatePath(home)), name)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("oversized input created %s: %v", name, err)
		}
	}
}

func learningGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
}

func initLearningRepo(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	learningGit(t, root, "init", "--quiet")
	learningGit(t, root, "config", "user.name", "Fixture")
	learningGit(t, root, "config", "user.email", "fixture@example.invalid")
	learningGit(t, root, "commit", "--allow-empty", "--quiet", "-m", "initial")
}

func runLearningHook(t *testing.T, home, cwd string) {
	t.Helper()
	runLearningHookWithID(t, home, cwd, "toolu_fixture")
}

func runLearningHookWithID(t *testing.T, home, cwd, id string) {
	t.Helper()
	payload := strings.Replace(gatePayload(cwd, "gh pr merge 42"), `"tool_use_id":"toolu_fixture"`, `"tool_use_id":`+mustJSON(id), 1)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(payload), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if _, decision, _ := gateResponse(t, output.String()); decision != "ask" && decision != "deny" {
		t.Fatalf("cwd = %q, decision = %q, output = %q", cwd, decision, output.String())
	}
}

func TestGateLearningUsesCanonicalGitCommonDir(t *testing.T) {
	base := t.TempDir()
	firstRoot := filepath.Join(base, "alice", "shared")
	secondRoot := filepath.Join(base, "bob", "shared")
	initLearningRepo(t, firstRoot)
	initLearningRepo(t, secondRoot)
	home := t.TempDir()
	enableGateForTest(t, home)
	runLearningHook(t, home, firstRoot)
	runLearningHook(t, home, secondRoot)
	_, state := readGateLearningState(t, home)
	if len(state.Records) != 2 {
		t.Fatalf("same-basename repositories produced %d records", len(state.Records))
	}

	subfolder := filepath.Join(firstRoot, "cmd", "tool")
	if err := os.MkdirAll(subfolder, 0o700); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(base, "linked")
	learningGit(t, firstRoot, "worktree", "add", "--quiet", "--detach", linked)
	runLearningHook(t, home, subfolder)
	runLearningHook(t, home, linked)
	_, state = readGateLearningState(t, home)
	if len(state.Records) != 2 {
		t.Fatalf("subfolder or linked worktree split the project: %d records", len(state.Records))
	}
	canonical := func(path string) string {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		return resolved
	}
	wantRoots := map[string]bool{canonical(firstRoot): true, canonical(secondRoot): true}
	for _, record := range state.Records {
		if record.Event.Project != "shared" || len(record.Event.ProjectID) != 64 || !wantRoots[record.Event.ProjectRoot] {
			t.Fatalf("project metadata = %+v", record.Event)
		}
	}

	bare := filepath.Join(base, "bare")
	if err := os.MkdirAll(bare, 0o700); err != nil {
		t.Fatal(err)
	}
	learningGit(t, bare, "init", "--quiet", "--bare")
	bareHome := t.TempDir()
	enableGateForTest(t, bareHome)
	runLearningHook(t, bareHome, bare)
	_, bareState := readGateLearningState(t, bareHome)
	if len(bareState.Records) != 1 {
		t.Fatalf("bare repository produced %d records", len(bareState.Records))
	}

	if err := os.RemoveAll(firstRoot); err != nil {
		t.Fatal(err)
	}
	brokenHome := t.TempDir()
	enableGateForTest(t, brokenHome)
	runLearningHook(t, brokenHome, linked)
	if _, err := os.Stat(gateLearningStatePath(brokenHome)); !os.IsNotExist(err) {
		t.Fatalf("broken worktree created state: %v", err)
	}
}

func TestGateLearningSeparatesTrailingSpaceRepositories(t *testing.T) {
	for _, bare := range []bool{true, false} {
		t.Run(fmt.Sprintf("bare=%t", bare), func(t *testing.T) {
			base := t.TempDir()
			first := filepath.Join(base, "b")
			second := filepath.Join(base, "b ")
			for _, root := range []string{first, second} {
				if bare {
					if err := os.MkdirAll(root, 0o700); err != nil {
						t.Fatal(err)
					}
					learningGit(t, root, "init", "--quiet", "--bare")
				} else {
					initLearningRepo(t, root)
				}
			}
			home := t.TempDir()
			enableGateForTest(t, home)
			runLearningHookWithID(t, home, first, "toolu_first")
			runLearningHookWithID(t, home, second, "toolu_second")
			if _, state := readGateLearningState(t, home); len(state.Records) != 2 {
				t.Fatalf("trailing-space repositories produced %d records", len(state.Records))
			}
		})
	}
}

func TestGateLearningGitFailureCreatesNoState(t *testing.T) {
	bin := t.TempDir()
	git := filepath.Join(bin, "git")
	if err := os.WriteFile(git, []byte("#!/bin/sh\necho 'fatal: synthetic git failure' >&2\nexit 128\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	home := t.TempDir()
	enableGateForTest(t, home)
	runLearningHook(t, home, t.TempDir())
	if _, err := os.Stat(gateLearningStatePath(home)); !os.IsNotExist(err) {
		t.Fatalf("Git failure created state: %v", err)
	}
}

func TestGateLearningEvictsOldestDecidedAndKeepsGateOutput(t *testing.T) {
	home := t.TempDir()
	enableGateForTest(t, home)
	records := map[string]any{}
	for i := 0; i < 1000; i++ {
		key := fmt.Sprintf("key-%04d", i)
		records[key] = map[string]any{
			"key": key, "sources": []string{"prompt"}, "status": "decided",
			"decision": map[string]any{"key": key, "kind": "block", "at": "2026-12-13T12:00:00Z", "proof": map[string]any{"channel": "terminal"}},
		}
	}
	data, err := json.Marshal(map[string]any{"version": 1, "records": records})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(gateLearningStatePath(home)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gateLearningStatePath(home), data, 0o600); err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = writer
	var output bytes.Buffer
	code := RunGateHook(home, strings.NewReader(gatePayload(t.TempDir(), "gh pr merge 42")), &output)
	os.Stderr = oldStderr
	_ = writer.Close()
	diagnostic, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if _, decision, _ := gateResponse(t, output.String()); decision != "ask" {
		t.Fatalf("decision = %q", decision)
	}
	digest := sha256.Sum256([]byte("key-0000"))
	if count := strings.Count(string(diagnostic), fmt.Sprintf("permission learning: evicted %x", digest)); count != 1 {
		t.Fatalf("diagnostic count = %d, text %q", count, diagnostic)
	}
	_, state := readGateLearningState(t, home)
	if len(state.Records) != 1000 {
		t.Fatalf("records = %d", len(state.Records))
	}
	if _, exists := state.Records["key-0000"]; exists {
		t.Fatal("oldest decided record was retained")
	}
}

func TestGateLearningFailureDoesNotChangeGateOutput(t *testing.T) {
	cwd := t.TempDir()
	payload := gatePayload(cwd, "gh pr merge 42")
	healthyHome := t.TempDir()
	enableGateForTest(t, healthyHome)
	var healthy bytes.Buffer
	if code := RunGateHook(healthyHome, strings.NewReader(payload), &healthy); code != 0 {
		t.Fatalf("healthy exit = %d", code)
	}
	brokenHome := t.TempDir()
	enableGateForTest(t, brokenHome)
	if err := os.MkdirAll(filepath.Dir(gateLearningStatePath(brokenHome)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gateLearningStatePath(brokenHome), []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	var broken bytes.Buffer
	if code := RunGateHook(brokenHome, strings.NewReader(payload), &broken); code != 0 {
		t.Fatalf("broken exit = %d", code)
	}
	if broken.String() != healthy.String() {
		t.Fatalf("learning failure changed output: healthy %q, broken %q", healthy.String(), broken.String())
	}
}
