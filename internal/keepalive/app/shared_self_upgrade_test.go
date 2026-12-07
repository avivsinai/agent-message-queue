package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

func TestSharedSelfUpgradeSwitchDefersExecAndNamesSource(t *testing.T) {
	t.Setenv(selfupgrade.EnvNoSelfUpgrade, "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".amq", "self-upgrade.json")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	locator := filepath.Join(dir, "locator")
	incumbentPath := filepath.Join(dir, "incumbent")
	writeExecutableForSelfUpgradeTest(t, incumbentPath, "same image")
	if err := os.Link(incumbentPath, locator); err != nil {
		t.Fatal(err)
	}
	previousExecutable := selfUpgradeExecutable
	t.Cleanup(func() { selfUpgradeExecutable = previousExecutable })
	selfUpgradeExecutable = func() (string, error) { return incumbentPath, nil }
	controller := newSelfUpgradeController(filepath.Join(dir, "registry.json"), locator, "1.0.0", true)
	if !controller.eligible {
		t.Fatalf("test controller ineligible: %s", controller.reason)
	}
	writeExecutableForSelfUpgradeTest(t, locator, "new image")
	previousCandidate := selfUpgradeCaptureCandidate
	previousExec := selfUpgradeExecImage
	t.Cleanup(func() {
		selfUpgradeCaptureCandidate = previousCandidate
		selfUpgradeExecImage = previousExec
	})
	selfUpgradeCaptureCandidate = func(path string) (selfupgrade.ImageEvidence, error) {
		return captureSelfUpgradeTestImage(t, path, "1.1.0"), nil
	}
	execs := 0
	selfUpgradeExecImage = func(selfupgrade.ImageEvidence, []string, []string) error {
		if execs > 0 {
			t.Fatal("replacement repeated without a fresh candidate")
		}
		execs++
		return nil
	}
	for _, tc := range []struct {
		content string
		execs   int
	}{
		{`{"schema":1,"settings":{"self_upgrade":false}}`, 0},
		{`{bad`, 0},
		{`{"schema":1,"settings":{"self_upgrade":true}}`, 1},
	} {
		if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := controller.maintain(context.Background()); err != nil {
			t.Fatalf("maintain() error = %v", err)
		}
		if execs != tc.execs {
			t.Fatalf("after %q exec calls = %d, want %d", tc.content, execs, tc.execs)
		}
	}
	t.Setenv(selfupgrade.EnvNoSelfUpgrade, "1")
	controller.sharedSwitch = selfupgrade.NewKillSwitch(false, nil)
	if err := controller.maintain(context.Background()); err != nil {
		t.Fatalf("maintain() error = %v", err)
	}
	if execs != 1 {
		t.Fatalf("shared environment switch did not prevent another exec: %d calls", execs)
	}
}

func TestDoctorNamesSharedSelfUpgradeSwitch(t *testing.T) {
	t.Setenv(selfupgrade.EnvNoSelfUpgrade, "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".amq", "self-upgrade.json")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schema":1,"settings":{"self_upgrade":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	registryPath := testRegistryTempPath(t)
	output := &bytes.Buffer{}
	diagnostics := &bytes.Buffer{}
	code := (App{Stdout: output, Stderr: diagnostics}).Run(
		context.Background(), []string{"doctor", "--registry", registryPath},
	)
	if code != 0 {
		t.Fatalf("doctor exit = %d", code)
	}
	var report struct {
		SelfUpgrade map[string]any `json:"self_upgrade"`
	}
	if err := json.Unmarshal(output.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if got := report.SelfUpgrade["disabled_by"]; got != "~/.amq/self-upgrade.json" ||
		!strings.Contains(fmt.Sprint(report.SelfUpgrade["restart"]), "restart") {
		t.Fatalf("doctor shared switch = %#v, want source and restart instruction", report.SelfUpgrade)
	}
	if err := os.WriteFile(path, []byte(`{bad`), 0o600); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if code := (App{Stdout: output, Stderr: diagnostics}).Run(
		context.Background(), []string{"doctor", "--registry", registryPath},
	); code != 0 {
		t.Fatalf("doctor with refused switch exit = %d", code)
	}
	if !strings.Contains(diagnostics.String(), "self-upgrade setting refused") {
		t.Fatalf("doctor stderr = %q, want shared switch refusal", diagnostics.String())
	}
}
