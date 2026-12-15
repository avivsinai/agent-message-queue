package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func permissionTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(amqhome.Under(home), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"AM_ROOT", "AM_ME", "AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID", binding.EnvPath} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func permissionInstallGateHook(t *testing.T, home string) {
	t.Helper()
	bin := filepath.Join(home, "amq-test")
	if err := os.WriteFile(bin, []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := claude.OptInGateHook(home, settings, bin); err != nil || !changed {
		t.Fatalf("install gate = %t, %v", changed, err)
	}
}

func permissionEnableQueuePolicy(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func permissionPhoneBinding(t *testing.T, root, actor string) {
	t.Helper()
	// An inherited binding path must not receive this fixture.
	t.Setenv(binding.EnvPath, filepath.Join(secureTempDirForTest(t), "binding.json"))
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Skip("no process identity on this platform")
	}
	if err := binding.WriteNamed(binding.Binding{Carrier: binding.CarrierMailbox, Root: root, Handle: actor,
		Holder: holder, Name: "queue", Label: "queue"}); err != nil {
		t.Fatal(err)
	}
}

func permissionTestEvent(t *testing.T) permlearn.Event {
	t.Helper()
	event, err := permlearn.ParseAtRoot([]byte(`{"hook_event_name":"PermissionRequest","tool_name":"Bash","cwd":"/work/project","tool_input":{"command":"go test"}}`), permissionTestTime(), "/work/project")
	if err != nil {
		t.Fatal(err)
	}
	return event
}

func permissionTestTime() (now time.Time) { return time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC) }

func permissionRecordEvent(t *testing.T, home string, event permlearn.Event) {
	t.Helper()
	root, err := gateconfig.OpenNativeRoot(amqhome.Under(home))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if _, err := permlearn.RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
}

func permissionOpenStore(t *testing.T, home string) *permlearn.Store {
	t.Helper()
	store, err := permlearn.OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestPermissionsOwnerBlockAndRecordOnlyStatus(t *testing.T) {
	home := permissionTestHome(t)
	store := permissionOpenStore(t, home)
	event := permissionTestEvent(t)
	permissionRecordEvent(t, home, event)
	output, err := captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var status struct {
		OwnsQuestions bool `json:"owns_questions"`
		Records       int  `json:"records"`
	}
	if err := json.Unmarshal([]byte(output), &status); err != nil || status.OwnsQuestions || status.Records != 1 {
		t.Fatalf("status = %s, %v", output, err)
	}
	key := string(permlearn.Key(event))
	if _, err := captureStdout(t, func() error { return runPermissions([]string{"decide", key, "block"}) }); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error { return runPermissions([]string{"decide", key, "block"}) }); err != nil {
		t.Fatalf("identical decision replay: %v", err)
	}
	if decision, seen, err := store.Seen(permlearn.Key(event)); err != nil || !seen || decision.Kind != permlearn.KindBlock {
		t.Fatalf("decision = %+v, %t, %v", decision, seen, err)
	}
	output, err = captureStdout(t, func() error { return runPermissions([]string{"show", "--json", key}) })
	var shown permlearn.PatternState
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(output), &shown); err != nil || shown.Status != permlearn.Decided {
		t.Fatalf("show = %s, %v", output, err)
	}
}

func TestPermissionsForgetWaitsForConsentRollout(t *testing.T) {
	if permlearn.AutoAllowConsentEnabled() {
		t.Fatal("test requires the mixed-reader gate")
	}
	if err := runPermissions([]string{"forget", "pattern"}); err == nil || !strings.Contains(err.Error(), "unknown permissions subcommand") {
		t.Fatalf("gated forget error = %v", err)
	}
	permissions := findCommand("permissions")
	if permissions == nil {
		t.Fatal("permissions command is missing")
	}
	for _, child := range permissions.Children {
		if child.Name == "forget" {
			t.Fatal("forget is registered before deployed readers accept it")
		}
	}
}

func TestPermissionsAgentCannotDecideOrReset(t *testing.T) {
	home := permissionTestHome(t)
	store := permissionOpenStore(t, home)
	event := permissionTestEvent(t)
	permissionRecordEvent(t, home, event)
	t.Setenv("AM_ME", "agent")
	key := string(permlearn.Key(event))
	if err := runPermissions([]string{"decide", key, "block"}); err == nil {
		t.Fatal("agent decision succeeded")
	}
	if err := runPermissionsForget([]string{key}); err == nil {
		t.Fatal("agent forget succeeded")
	}
	if err := runPermissions([]string{"reset"}); err == nil {
		t.Fatal("agent reset succeeded")
	}
	if _, seen, err := store.Seen(permlearn.Key(event)); err != nil || seen {
		t.Fatalf("agent changed decision: %t, %v", seen, err)
	}
}

func TestPermissionsCorruptionWarnsAndOwnerResetPreserves(t *testing.T) {
	home := permissionTestHome(t)
	permissionRecordEvent(t, home, permissionTestEvent(t))
	statePath := filepath.Join(amqhome.Under(home), "extensions", "permlearn", "state.json")
	if err := os.WriteFile(statePath, []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var status struct {
		OwnsQuestions bool   `json:"owns_questions"`
		Warning       string `json:"warning"`
	}
	if err := json.Unmarshal([]byte(output), &status); err != nil || status.OwnsQuestions || status.Warning == "" {
		t.Fatalf("corrupt status = %s, %v", output, err)
	}
	if _, err := captureStdout(t, func() error { return runPermissions([]string{"reset"}) }); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(statePath))
	if err != nil {
		t.Fatal(err)
	}
	backups := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "state.json.bad-") {
			backups++
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(statePath), entry.Name()))
			if err != nil || string(raw) != "bad" {
				t.Fatalf("backup = %q, %v", raw, err)
			}
		}
	}
	if backups != 1 {
		t.Fatalf("backups = %d", backups)
	}
}

func TestPermissionsDecideNamesDifferentStoredChoice(t *testing.T) {
	home := permissionTestHome(t)
	event := permissionTestEvent(t)
	permissionRecordEvent(t, home, event)
	store := permissionOpenStore(t, home)
	record, err := store.Show(permlearn.Key(event))
	if err != nil {
		t.Fatal(err)
	}
	question := &permlearn.Question{ID: "2026-12-13T12-00-00.000Z_pid1_abcd1234", Thread: "permlearn/test", From: "native",
		Digest: strings.Repeat("a", 64), Created: permissionTestTime(), PublishedAt: permissionTestTime()}
	record.Question, record.Published, record.Status = question, true, permlearn.Decided
	record.Decision = &permlearn.Decision{Key: record.Key, Kind: permlearn.KindAllow, At: permissionTestTime().Add(time.Second), Proof: permlearn.OwnerProof{
		Channel: "buzz", QuestionID: question.ID, QuestionDigest: question.Digest, OptionLabel: permlearn.LabelAllow,
		AnswerMessageID: "2026-12-13T12-01-00.000Z_pid2_abcd1235", EventID: strings.Repeat("b", 64),
	}}
	data, err := json.Marshal(map[string]any{"version": 1, "records": map[string]permlearn.PatternState{string(record.Key): record}})
	if err != nil {
		t.Fatal(err)
	}
	root, err := gateconfig.OpenNativeRoot(amqhome.Under(home))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if _, err := root.WriteFileAtomic("extensions/permlearn", "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = captureStdout(t, func() error { return runPermissions([]string{"decide", string(record.Key), "block"}) })
	if err == nil || !strings.Contains(err.Error(), "allow already recorded") {
		t.Fatalf("conflicting decision = %v", err)
	}
}

func TestPermissionsTerminalBlockClosesPublishedQuestion(t *testing.T) {
	home := permissionTestHome(t)
	event := permissionTestEvent(t)
	root, err := gateconfig.OpenNativeRoot(amqhome.Under(home))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	question := &permlearn.Question{ID: "2026-12-13T12-00-00.000Z_pid1_abcd1234", Thread: "permlearn/test", From: "native",
		Digest: strings.Repeat("a", 64), Created: permissionTestTime(), PublishedAt: permissionTestTime()}
	record := permlearn.PatternState{Key: permlearn.Key(event), Event: event, Sources: []permlearn.Source{permlearn.SourceDenied},
		FirstSeen: permissionTestTime(), LastSeen: permissionTestTime(), Status: permlearn.Pending, Published: true, Question: question}
	data, err := json.Marshal(map[string]any{"version": 1, "records": map[string]permlearn.PatternState{string(record.Key): record}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic("extensions/permlearn", "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	store := permissionOpenStore(t, home)
	if _, err := captureStdout(t, func() error { return runPermissions([]string{"decide", string(record.Key), "block"}) }); err != nil {
		t.Fatal(err)
	}
	matches, err := filepath.Glob(filepath.Join(amqhome.Under(home), "agents", "user", "inbox", "new", "*.md"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("withdrawal markers = %v, %v", matches, err)
	}
	closed := false
	for _, path := range matches {
		message, err := format.ReadMessageFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, ref := range message.Header.Refs {
			if message.Header.Kind == format.KindDecision && ref == record.Question.ID {
				for _, label := range message.Header.Labels {
					closed = closed || label == thread.SettledThrough
				}
			}
		}
	}
	if !closed {
		t.Fatal("terminal block did not settle the phone question")
	}
	record, err = store.Show(permlearn.Key(event))
	if err != nil || record.Decision == nil || record.Decision.Kind != permlearn.KindBlock {
		t.Fatalf("terminal decision = %+v, %v", record.Decision, err)
	}
}

func TestPermissionsTerminalBlockClosesDeliveredUnmarkedQuestion(t *testing.T) {
	home := permissionTestHome(t)
	event := permissionTestEvent(t)
	permissionRecordEvent(t, home, event)
	root, err := gateconfig.OpenNativeRoot(amqhome.Under(home))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := permlearn.Publish(root, "native", event, permissionTestTime(), claude.SettingsPath(home)); err != nil {
		t.Fatal(err)
	}
	store := permissionOpenStore(t, home)
	record, err := store.Show(permlearn.Key(event))
	if err != nil {
		t.Fatal(err)
	}
	record.Published = false
	record.Question.PublishedAt = time.Time{}
	data, err := json.Marshal(map[string]any{"version": 1, "records": map[string]permlearn.PatternState{string(record.Key): record}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic("extensions/permlearn", "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error { return runPermissions([]string{"decide", string(record.Key), "block"}) }); err != nil {
		t.Fatal(err)
	}
	matches, err := filepath.Glob(filepath.Join(amqhome.Under(home), "agents", "user", "inbox", "new", "*.md"))
	if err != nil || len(matches) != 2 {
		t.Fatalf("question and withdrawal = %v, %v", matches, err)
	}
}

func TestPermissionsQueueStatusWithoutGateHookKeepsFallback(t *testing.T) {
	permissionTestHome(t)
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "agent"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ME", "agent")
	output, err := captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var status struct {
		OwnsQuestions bool `json:"owns_questions"`
		Records       int  `json:"records"`
	}
	if err := json.Unmarshal([]byte(output), &status); err != nil || status.OwnsQuestions || status.Records != 0 {
		t.Fatalf("queue status = %s, %v", output, err)
	}
	for _, name := range []string{"state.json", "state.lock"} {
		if _, err := os.Stat(filepath.Join(root, "extensions", "permlearn", name)); !os.IsNotExist(err) {
			t.Fatalf("empty status created %s: %v", name, err)
		}
	}
}

func TestPermissionsQueueStatusUnboundKeepsFallback(t *testing.T) {
	home := permissionTestHome(t)
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "agent"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ME", "agent")
	permissionInstallGateHook(t, home)
	output, err := captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var status struct {
		OwnsQuestions bool `json:"owns_questions"`
	}
	if err := json.Unmarshal([]byte(output), &status); err != nil || status.OwnsQuestions {
		t.Fatalf("unbound queue status = %s, %v", output, err)
	}
}

func TestPermissionsQueueStatusOwnsHealthyFlow(t *testing.T) {
	home := permissionTestHome(t)
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "agent"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ME", "agent")
	permissionInstallGateHook(t, home)
	permissionPhoneBinding(t, root, "agent")
	permissionEnableQueuePolicy(t, root)
	settings := claude.SettingsPath(home)
	output, err := captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var status struct {
		OwnsQuestions bool `json:"owns_questions"`
		Records       int  `json:"records"`
	}
	if err := json.Unmarshal([]byte(output), &status); err != nil || !status.OwnsQuestions || status.Records != 0 {
		t.Fatalf("queue status = %s, %v", output, err)
	}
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
	output, err = captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(output), &status); err != nil || status.OwnsQuestions {
		t.Fatalf("missing denied hook status = %s, %v", output, err)
	}
}

func TestPermissionsQueueStatusRequiresLiveMailbox(t *testing.T) {
	for _, mode := range []string{"unknown", "live"} {
		t.Run(mode, func(t *testing.T) {
			home := permissionTestHome(t)
			root := t.TempDir()
			if err := fsq.EnsureAgentDirs(root, "agent"); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AM_ROOT", root)
			t.Setenv("AM_ME", "agent")
			permissionInstallGateHook(t, home)
			permissionEnableQueuePolicy(t, root)
			if mode == "live" {
				permissionPhoneBinding(t, root, "agent")
			} else {
				t.Setenv(binding.EnvPath, filepath.Join(secureTempDirForTest(t), "binding.json"))
				if err := binding.WriteNamed(binding.Binding{Carrier: binding.CarrierMailbox, Root: root, Handle: "agent", Name: "unknown", Label: "unknown"}); err != nil {
					t.Fatal(err)
				}
			}
			output, err := captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
			if err != nil {
				t.Fatal(err)
			}
			var status struct {
				OwnsQuestions bool `json:"owns_questions"`
			}
			want := mode == "live"
			if err := json.Unmarshal([]byte(output), &status); err != nil || status.OwnsQuestions != want {
				t.Fatalf("%s binding status = %s, %v; want %t", mode, output, err, want)
			}
			if !want {
				text, err := captureStdout(t, func() error { return runPermissions([]string{"status"}) })
				if err != nil || !strings.Contains(text, "kit questions remain active") {
					t.Fatalf("%s binding text = %q, %v", mode, text, err)
				}
			}
		})
	}
}

func TestPermissionsQueueStatusRequiresActiveExecutableHooks(t *testing.T) {
	for _, mode := range []string{"disabled", "missing-executable"} {
		t.Run(mode, func(t *testing.T) {
			home := permissionTestHome(t)
			root := t.TempDir()
			if err := fsq.EnsureAgentDirs(root, "agent"); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AM_ROOT", root)
			t.Setenv("AM_ME", "agent")
			permissionInstallGateHook(t, home)
			permissionPhoneBinding(t, root, "agent")
			permissionEnableQueuePolicy(t, root)
			switch mode {
			case "disabled":
				settings := claude.SettingsPath(home)
				raw, err := os.ReadFile(settings)
				if err != nil {
					t.Fatal(err)
				}
				var document map[string]any
				if err := json.Unmarshal(raw, &document); err != nil {
					t.Fatal(err)
				}
				document["disableAllHooks"] = true
				raw, err = json.Marshal(document)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(settings, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			case "missing-executable":
				if err := os.Remove(filepath.Join(home, "amq-test")); err != nil {
					t.Fatal(err)
				}
			}
			output, err := captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
			if err != nil {
				t.Fatal(err)
			}
			var status struct {
				OwnsQuestions bool `json:"owns_questions"`
			}
			if err := json.Unmarshal([]byte(output), &status); err != nil || status.OwnsQuestions {
				t.Fatalf("%s hook status = %s, %v", mode, output, err)
			}
			text, err := captureStdout(t, func() error { return runPermissions([]string{"status"}) })
			if err != nil || !strings.Contains(text, "kit questions remain active") {
				t.Fatalf("%s hook text = %q, %v", mode, text, err)
			}
		})
	}
}

func TestPermissionsQueueStatusPolicyUnavailableKeepsFallback(t *testing.T) {
	for _, mode := range []string{"disabled", "missing", "unreadable", "corrupt"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "unreadable" && os.Geteuid() == 0 {
				t.Skip("permission bits are not enforced for root")
			}
			home := permissionTestHome(t)
			root := t.TempDir()
			if err := fsq.EnsureAgentDirs(root, "agent"); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AM_ROOT", root)
			t.Setenv("AM_ME", "agent")
			permissionInstallGateHook(t, home)
			permissionPhoneBinding(t, root, "agent")
			if mode != "missing" {
				if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
					t.Fatal(err)
				}
				content := `{"one_way_actions":{"enabled":false}}`
				switch mode {
				case "unreadable":
					content = `{"one_way_actions":{"enabled":true}}`
				case "corrupt":
					content = `{`
				}
				policyPath := filepath.Join(root, "meta", "config.json")
				if err := os.WriteFile(policyPath, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				if mode == "unreadable" {
					if err := os.Chmod(policyPath, 0o000); err != nil {
						t.Fatal(err)
					}
					defer func() { _ = os.Chmod(policyPath, 0o600) }()
				}
			}
			output, err := captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
			if err != nil {
				t.Fatal(err)
			}
			var status struct {
				OwnsQuestions bool `json:"owns_questions"`
			}
			if err := json.Unmarshal([]byte(output), &status); err != nil || status.OwnsQuestions {
				t.Fatalf("%s policy status = %s, %v", mode, output, err)
			}
			text, err := captureStdout(t, func() error { return runPermissions([]string{"status"}) })
			if err != nil || !strings.Contains(text, "kit questions remain active") {
				t.Fatalf("%s policy text = %q, %v; want the local question flow kept active", mode, text, err)
			}
		})
	}
}

func TestPermissionsQueueStatusDifferentDeniedBinaryKeepsFallback(t *testing.T) {
	home := permissionTestHome(t)
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "agent"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ME", "agent")
	permissionInstallGateHook(t, home)
	permissionPhoneBinding(t, root, "agent")
	permissionEnableQueuePolicy(t, root)
	settings := claude.SettingsPath(home)
	raw, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	denied := document["hooks"].(map[string]any)["PermissionDenied"].([]any)
	entries := denied[0].(map[string]any)["hooks"].([]any)
	entry := entries[0].(map[string]any)
	bin := filepath.Join(home, "amq-test")
	if err := os.WriteFile(bin+"-other", []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	entry["command"] = strings.ReplaceAll(entry["command"].(string), bin, bin+"-other")
	raw, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var status struct {
		OwnsQuestions bool `json:"owns_questions"`
	}
	if err := json.Unmarshal([]byte(output), &status); err != nil || status.OwnsQuestions {
		t.Fatalf("different denied binary status = %s, %v", output, err)
	}
}

func TestPermissionsQueueStatusReadOnlyStoreKeepsFallback(t *testing.T) {
	home := permissionTestHome(t)
	rootPath := t.TempDir()
	if err := fsq.EnsureAgentDirs(rootPath, "agent"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", rootPath)
	t.Setenv("AM_ME", "agent")
	permissionInstallGateHook(t, home)
	permissionPhoneBinding(t, rootPath, "agent")
	permissionEnableQueuePolicy(t, rootPath)
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := permlearn.RecordEvent(root, permissionTestEvent(t)); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(rootPath, "extensions", "permlearn")
	before, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stateDir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(stateDir, 0o700) }()
	output, err := captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var status struct {
		OwnsQuestions bool `json:"owns_questions"`
	}
	if err := json.Unmarshal([]byte(output), &status); err != nil || status.OwnsQuestions {
		t.Fatalf("read-only queue status = %s, %v", output, err)
	}
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(stateDir, "state.lock")
	if err := os.Chmod(lockPath, 0o400); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(lockPath, 0o600) }()
	output, err = captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(output), &status); err != nil || status.OwnsQuestions {
		t.Fatalf("read-only lock status = %s, %v", output, err)
	}
	if err := os.Chmod(lockPath, 0o600); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(stateDir, "state.json")
	if err := os.Chmod(statePath, 0o400); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(statePath, 0o600) }()
	output, err = captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(output), &status); err != nil || !status.OwnsQuestions {
		t.Fatalf("rename-only state status = %s, %v", output, err)
	}
	after, err := os.ReadDir(stateDir)
	if err != nil || len(after) != len(before) {
		t.Fatalf("status changed store files: before %d, after %d, %v", len(before), len(after), err)
	}
}

func TestPermissionsQueueOwnerTerminalCanBlock(t *testing.T) {
	home := permissionTestHome(t)
	rootPath := t.TempDir()
	if err := fsq.EnsureAgentDirs(rootPath, "agent"); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	event := permissionTestEvent(t)
	if _, err := permlearn.RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	if err := permlearn.Publish(root, "agent", event, permissionTestTime(), claude.SettingsPath(home)); err != nil {
		t.Fatal(err)
	}
	_ = root.Close()
	t.Setenv("AM_ROOT", rootPath)
	if _, err := captureStdout(t, func() error {
		return runPermissions([]string{"decide", string(permlearn.Key(event)), "block"})
	}); err != nil {
		t.Fatal(err)
	}
	store, err := openPermissionsStore()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	record, err := store.Show(permlearn.Key(event))
	if err != nil || record.Decision == nil || record.Decision.Kind != permlearn.KindBlock {
		t.Fatalf("queue terminal decision = %+v, %v", record.Decision, err)
	}
}

func TestPermissionsResetEmptyCreatesNoLock(t *testing.T) {
	permissionTestHome(t)
	output, err := captureStdout(t, func() error { return runPermissions([]string{"reset"}) })
	if err != nil || !strings.Contains(output, "already empty") {
		t.Fatalf("reset output = %q, %v", output, err)
	}
	lockPath := filepath.Join(amqhome.Under(os.Getenv("HOME")), "extensions", "permlearn", "state.lock")
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("empty reset created lock: %v", err)
	}
}

func TestPermissionsStatusWithoutHomeDoesNotClaimOwnership(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	output, err := captureStdout(t, func() error { return runPermissions([]string{"status", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var status struct {
		OwnsQuestions bool `json:"owns_questions"`
	}
	if err := json.Unmarshal([]byte(output), &status); err != nil || status.OwnsQuestions {
		t.Fatalf("status = %s, %v", output, err)
	}
}
