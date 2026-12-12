package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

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
	dir := filepath.Join(home, ".amq")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "one-way-actions.json"), []byte(`{"enabled":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func buildDoctorGateRemote(t *testing.T) string {
	t.Helper()
	repo, err := cliTestRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "amq-remote")
	command := exec.Command("go", "build", "-o", bin, "./cmd/amq-remote")
	command.Dir = repo
	command.Env = cliTestBuildEnv
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build amq-remote: %v\n%s", err, output)
	}
	return bin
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
	home := t.TempDir()
	setDoctorGateSelfTestHome(t, home)
	writeDoctorGatePolicy(t, home)
	bin := buildDoctorGateRemote(t)
	if _, err := claude.OptInGateHook(home, claude.SettingsPath(home), bin); err != nil {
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

func TestDoctorGateSelfTestReportsMissingAndUnreadableHooks(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		home := t.TempDir()
		setDoctorGateSelfTestHome(t, home)
		check := checkGateHookSelfTest()
		if check.Status != "warn" || !strings.Contains(check.Message, "not installed") {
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
