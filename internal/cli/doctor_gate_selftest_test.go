package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

func setDoctorGateSelfTestHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	setOptionalEnv(t, envRoot, "", false)
	setOptionalEnv(t, envGlobalRoot, "", false)
	clearDoctorSessionPin(t)
}

func writeDoctorGatePolicy(t *testing.T, home string) {
	t.Helper()
	writeDoctorGatePolicyValue(t, home, `{"enabled":true}`)
}

func writeDoctorGatePolicyValue(t *testing.T, home, policy string) {
	t.Helper()
	dir := filepath.Join(home, ".amq")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "one-way-actions.json"), []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
}

var (
	doctorGateRemoteOnce sync.Once
	doctorGateRemoteBin  string
	doctorGateRemoteErr  error
)

func buildDoctorGateRemote(t *testing.T) string {
	t.Helper()
	doctorGateRemoteOnce.Do(func() {
		repo, err := cliTestRepoRoot()
		if err != nil {
			doctorGateRemoteErr = err
			return
		}
		doctorGateRemoteBin = filepath.Join(cliSecureTempRoot, "doctor-gate-amq-remote")
		command := exec.Command("go", "build", "-o", doctorGateRemoteBin, "./cmd/amq-remote")
		command.Dir = repo
		command.Env = cliTestBuildEnv
		if output, err := command.CombinedOutput(); err != nil {
			doctorGateRemoteErr = fmt.Errorf("build amq-remote: %w\n%s", err, output)
		}
	})
	if doctorGateRemoteErr != nil {
		t.Fatal(doctorGateRemoteErr)
	}
	return doctorGateRemoteBin
}

func doctorGateTree(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			tree[rel] = "dir"
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		tree[rel] = string(data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestDoctorGateSelfTestDefaultDecisions(t *testing.T) {
	home := t.TempDir()
	setDoctorGateSelfTestHome(t, home)
	writeDoctorGatePolicy(t, home)
	expected, disabled, err := doctorGateExpectations(home, t.TempDir())
	if err != nil || disabled {
		t.Fatalf("expectations disabled=%v, err=%v", disabled, err)
	}
	want := []string{gate.Allow, gate.Ask, gate.Ask, gate.Ask, gate.Allow, gate.Deny}
	if !reflect.DeepEqual(expected, want) {
		t.Fatalf("canned decisions = %v; want %v", expected, want)
	}
}

func TestDoctorGateSelfTestQueueScopeExpectations(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	setDoctorGateSelfTestHome(t, home)
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ME", "")
	expected, disabled, err := doctorGateExpectations(home, t.TempDir())
	if err != nil || disabled {
		t.Fatalf("expectations disabled=%v, err=%v", disabled, err)
	}
	want := []string{gate.Deny, gate.Deny, gate.Deny, gate.Deny, gate.Deny, gate.Deny}
	if !reflect.DeepEqual(expected, want) {
		t.Fatalf("queue-scope decisions = %v; want %v", expected, want)
	}
}

func TestDoctorGateSelfTestRealInstalledHookIsReadOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses the installed Unix hook command")
	}
	bin := buildDoctorGateRemote(t)
	home := t.TempDir()
	writeDoctorGatePolicy(t, home)
	if _, err := claude.OptInGateHook(home, claude.SettingsPath(home), bin); err != nil {
		t.Fatal(err)
	}
	// The installed-hook proof needs a real process boundary so the prepared
	// HOME survives TestMain's isolation. One child runs both phases serially.
	command := exec.Command(os.Args[0], "-test.run=^TestDoctorGateSelfTestReadOnlyHelper$")
	command.Env = append(os.Environ(), "HOME="+home, "USERPROFILE="+home, "AMQ_TEST_DOCTOR_READ_ONLY=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("read-only helper: %v\n%s", err, output)
	}
}

func TestDoctorGateSelfTestReadOnlyHelper(t *testing.T) {
	if os.Getenv("AMQ_TEST_DOCTOR_READ_ONLY") == "" {
		t.Skip("subprocess helper")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	before := doctorGateTree(t, home)
	check := checkGateHookSelfTest()
	if check.Status != "ok" || !strings.Contains(check.Message, "6 canned calls passed") {
		t.Fatalf("gate self-test = %+v", check)
	}
	if after := doctorGateTree(t, home); !reflect.DeepEqual(after, before) {
		t.Fatalf("direct check changed HOME: before=%v after=%v", before, after)
	}

	before = doctorGateTree(t, home)
	stdout, stderr, err := captureEnvOutput(t, func() error { return runDoctor([]string{"--json"}) })
	if err != nil || stderr != "" {
		t.Fatalf("doctor: err=%v stderr=%s", err, stderr)
	}
	var result doctorResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("decode doctor output: %v\n%s", err, stdout)
	}
	check = findDoctorCheck(t, result.Checks, "Claude gate self-test")
	if check.Status != "ok" {
		t.Fatalf("doctor gate check = %+v", check)
	}
	if after := doctorGateTree(t, home); !reflect.DeepEqual(after, before) {
		t.Fatalf("doctor changed HOME: before=%v after=%v", before, after)
	}
}

func TestDoctorGateSelfTestReportsDecisionMismatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX fake hook")
	}
	home := t.TempDir()
	setDoctorGateSelfTestHome(t, home)
	writeDoctorGatePolicy(t, home)
	bin := filepath.Join(home, "fake-amq-remote")
	script := "#!/bin/sh\nif [ \"$3\" = \"--self-test-capability\" ]; then\nprintf '%s\\n' '{\"schema\":\"amq-claude-gate-self-test/v1\"}'\nexit 0\nfi\ncat >/dev/null\nprintf '%s\\n' '{\"hookSpecificOutput\":{\"hookEventName\":\"PreToolUse\",\"permissionDecision\":\"allow\",\"permissionDecisionReason\":\"fake\"}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := claude.OptInGateHook(home, claude.SettingsPath(home), bin); err != nil {
		t.Fatal(err)
	}
	before := doctorGateTree(t, home)
	check := checkGateHookSelfTest()
	if check.Status != "warn" || !strings.Contains(check.Message, "pull request merge: got allow, want ask") {
		t.Fatalf("mismatch check = %+v", check)
	}
	if after := doctorGateTree(t, home); !reflect.DeepEqual(after, before) {
		t.Fatalf("mismatch check changed HOME: before=%v after=%v", before, after)
	}
}

func TestDoctorGateSelfTestRefusesOlderHookBeforeItWrites(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX fake hook")
	}
	home := t.TempDir()
	setDoctorGateSelfTestHome(t, home)
	writeDoctorGatePolicy(t, home)
	bin := filepath.Join(home, "old-amq-remote")
	script := "#!/bin/sh\nif [ \"$3\" != \"--self-test-capability\" ]; then\nprintf called >>\"$HOME/old-hook-called\"\nfi\ncat >/dev/null\nprintf '%s\\n' 'old hook'\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := claude.OptInGateHook(home, claude.SettingsPath(home), bin); err != nil {
		t.Fatal(err)
	}
	before := doctorGateTree(t, home)
	check := checkGateHookSelfTest()
	if after := doctorGateTree(t, home); !reflect.DeepEqual(after, before) {
		t.Fatalf("older hook ran past capability: before=%v after=%v", before, after)
	}
	if check.Status != "warn" || !strings.Contains(check.Message, "does not support the read-only self-test") {
		t.Fatalf("older hook check = %+v", check)
	}
}

func TestDoctorGateSelfTestTimeoutIncludesPipeDescendants(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX fake hook")
	}
	home := t.TempDir()
	setDoctorGateSelfTestHome(t, home)
	writeDoctorGatePolicy(t, home)
	bin := filepath.Join(home, "slow-amq-remote")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 25\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := claude.OptInGateHook(home, claude.SettingsPath(home), bin); err != nil {
		t.Fatal(err)
	}
	oldTimeout := gateSelfTestCommandTimeout
	gateSelfTestCommandTimeout = 200 * time.Millisecond
	t.Cleanup(func() { gateSelfTestCommandTimeout = oldTimeout })
	started := time.Now()
	check := checkGateHookSelfTest()
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("doctor waited %v for a pipe descendant", elapsed)
	}
	if check.Status != "warn" || !strings.Contains(check.Message, "timed out") {
		t.Fatalf("timeout check = %+v", check)
	}
}

func TestDoctorGateSelfTestBoundsHookOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX output tools")
	}
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			home := t.TempDir()
			setDoctorGateSelfTestHome(t, home)
			writeDoctorGatePolicy(t, home)
			bin := filepath.Join(home, "noisy-amq-remote")
			redirect := ""
			if stream == "stderr" {
				redirect = " >&2"
			}
			script := "#!/bin/sh\nprintf 'GH_TOKEN=fixture-secret '\nhead -c 10000000 /dev/zero | tr '\\000' 'x'" + redirect + "\n"
			if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := claude.OptInGateHook(home, claude.SettingsPath(home), bin); err != nil {
				t.Fatal(err)
			}
			check := checkGateHookSelfTest()
			if check.Status != "warn" || len(check.Message) >= 1024 {
				t.Fatalf("noisy hook check status=%q message bytes=%d", check.Status, len(check.Message))
			}
			if stream == "stdout" && !strings.Contains(check.Message, "exceeds 64 KiB") {
				t.Fatalf("oversized stdout was not bounded: %q", check.Message)
			}
			if strings.Contains(check.Message, "fixture-secret") {
				t.Fatalf("noisy hook leaked a secret: %q", check.Message)
			}
		})
	}
}

func TestDoctorGateSelfTestOutcomeTable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses the installed Unix hook command")
	}
	bin := buildDoctorGateRemote(t)
	for _, tc := range []struct {
		name, mode, policy, wantStatus, wantText string
	}{
		{name: "duplicated hook", mode: "duplicate", policy: `{"enabled":true}`, wantStatus: "warn", wantText: "installed 2 times"},
		{name: "unrecognized command", mode: "unrecognized", policy: `{"enabled":true}`, wantStatus: "warn", wantText: "unrecognized command"},
		{name: "custom make ask rule", mode: "normal", policy: `{"enabled":true,"rules":[{"tool":"Bash","command_prefix":"make","effect":"ask"}]}`, wantStatus: "ok", wantText: "6 canned calls passed"},
		{name: "disabled policy", mode: "normal", policy: `{"enabled":false}`, wantStatus: "ok", wantText: "policy disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			setDoctorGateSelfTestHome(t, home)
			writeDoctorGatePolicyValue(t, home, tc.policy)
			settings := claude.SettingsPath(home)
			if tc.mode == "unrecognized" {
				if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
					t.Fatal(err)
				}
				content := `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"AMQ_GATE_HOOK=1 :; echo unrecognized"}]}]}}`
				if err := os.WriteFile(settings, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := claude.OptInGateHook(home, settings, bin); err != nil {
					t.Fatal(err)
				}
			}
			if tc.mode == "duplicate" {
				data, err := os.ReadFile(settings)
				if err != nil {
					t.Fatal(err)
				}
				var document map[string]any
				if err := json.Unmarshal(data, &document); err != nil {
					t.Fatal(err)
				}
				hooks := document["hooks"].(map[string]any)
				pre := hooks["PreToolUse"].([]any)
				hooks["PreToolUse"] = append(pre, pre[0])
				data, err = json.Marshal(document)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(settings, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			check := checkGateHookSelfTest()
			if check.Status != tc.wantStatus || !strings.Contains(check.Message, tc.wantText) {
				t.Fatalf("doctor outcome = %+v; want status=%q text=%q", check, tc.wantStatus, tc.wantText)
			}
		})
	}
}

func TestDoctorGateSelfTestReportsMissingAndUnreadableHooks(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		home := t.TempDir()
		setDoctorGateSelfTestHome(t, home)
		check := checkGateHookSelfTest()
		if check.Status != "warn" || !strings.Contains(check.Message, "not installed") || !strings.Contains(check.Message, "amq-remote claude install-gate-hook") {
			t.Fatalf("missing hook check = %+v", check)
		}
	})
	t.Run("unreadable settings", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Unix permissions")
		}
		home := t.TempDir()
		setDoctorGateSelfTestHome(t, home)
		if err := os.MkdirAll(filepath.Dir(claude.SettingsPath(home)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(claude.SettingsPath(home), []byte(`{"hooks":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(claude.SettingsPath(home), 0); err != nil {
			t.Fatal(err)
		}
		check := checkGateHookSelfTest()
		if check.Status != "warn" || check.Message == "" {
			t.Fatalf("unreadable hook check = %+v", check)
		}
	})
	t.Run("missing executable", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("uses the installed Unix hook command")
		}
		home := t.TempDir()
		setDoctorGateSelfTestHome(t, home)
		writeDoctorGatePolicy(t, home)
		bin := filepath.Join(home, "missing-amq-remote")
		if _, err := claude.OptInGateHook(home, claude.SettingsPath(home), bin); err != nil {
			t.Fatal(err)
		}
		check := checkGateHookSelfTest()
		if check.Status != "warn" || !strings.Contains(check.Message, "installed hook") {
			t.Fatalf("missing executable check = %+v", check)
		}
	})
}
