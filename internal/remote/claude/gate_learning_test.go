package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func gateLearningStatePath(home string) string {
	return filepath.Join(home, ".amq", "extensions", "permlearn", "state.json")
}

func readGateLearningState(t *testing.T, home string) (string, struct {
	Records map[string]struct {
		Sources []string `json:"sources"`
		Event   struct {
			Denied bool `json:"denied"`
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
				Denied bool `json:"denied"`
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
	command := "gh pr merge 42 --body '{\"password\":\"VSECRETC\"}'"
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, command)), &output); code != 0 {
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
