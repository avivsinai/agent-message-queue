package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

type observeSelfUpgradeController struct {
	*selfupgrade.Controller
	checks int
}

func (r *observeSelfUpgradeController) Check(t time.Time) selfupgrade.Decision {
	r.checks++
	return r.Controller.Check(t)
}

func TestSharedSelfUpgradeSwitchDefersExecAndNamesSource(t *testing.T) {
	t.Setenv(selfupgrade.EnvNoSelfUpgrade, "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".amq", "self-upgrade.json")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	locator := filepath.Join(dir, "amq-keepalive")
	if err := os.WriteFile(locator, []byte("non-release image"), 0o700); err != nil {
		t.Fatal(err)
	}
	driver := newSelfUpgradeDriver(filepath.Join(dir, "registry.json"), locator, "1.0.0", false, io.Discard)
	observer := &observeSelfUpgradeController{Controller: driver.ctrl.(*selfupgrade.Controller)}
	driver.ctrl = observer
	driver.settingsPath = path
	for _, tc := range []struct {
		content string
		wantOff bool
	}{
		{`{"schema":1,"settings":{"self_upgrade":false}}`, true},
		{`{bad`, true},
		{`{"schema":1,"settings":{"self_upgrade":true}}`, false},
	} {
		if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		if notice := driver.reloadSettings(); tc.content == `{"schema":1,"settings":{"self_upgrade":false}}` && !strings.Contains(notice, "~/.amq/self-upgrade.json") {
			t.Fatalf("notice = %q, want switch source", notice)
		}
		_ = driver.maintain(context.Background())
		if tc.wantOff && observer.checks != 0 {
			t.Fatalf("switch permitted candidate observation after %s", tc.content)
		}
	}
	if observer.checks != 1 {
		t.Fatalf("candidate observations after cold switch recovery = %d, want 1", observer.checks)
	}
	t.Setenv(selfupgrade.EnvNoSelfUpgrade, "1")
	restarted := newSelfUpgradeDriver(filepath.Join(dir, "registry.json"), locator, "1.0.0", false, io.Discard)
	restartedObserver := &observeSelfUpgradeController{Controller: restarted.ctrl.(*selfupgrade.Controller)}
	restarted.ctrl = restartedObserver
	_ = restarted.maintain(context.Background())
	if restartedObserver.checks != 0 {
		t.Fatalf("environment switch permitted candidate observation")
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
