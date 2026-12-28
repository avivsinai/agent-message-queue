package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/loginservice"
)

var (
	productionLoginServiceRun       = loginservice.Run
	productionLoginServiceRunOutput = loginservice.RunOutput
)

func TestBoardStableExecutableWarningLabelsEveryBinaryPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TMPDIR", filepath.Join(root, "tmp"))
	home := filepath.Join(root, "home")
	self := filepath.Join(root, "opt", "amq-board")
	onPath := filepath.Join(home, ".local", "bin", "amq-board")
	for _, path := range []string{self, onPath} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", filepath.Dir(onPath))
	old := serviceExecutable
	serviceExecutable = func() (string, error) { return self, nil }
	t.Cleanup(func() { serviceExecutable = old })
	exe, warning, err := boardStableExecutable()
	if err != nil {
		t.Fatal(err)
	}
	if exe != self {
		t.Fatalf("operation executable = %q, want raw path", exe)
	}
	if strings.Contains(warning, root) || !strings.Contains(warning, "amq-board") {
		t.Fatalf("warning exposes a binary path: %q", warning)
	}
}

func TestBoardServiceDigestOnlyWatch(t *testing.T) {
	recipients, err := watchRecipients("", "floor")
	if err != nil || len(recipients) != 0 {
		t.Fatalf("digest-only recipients = %v, err = %v", recipients, err)
	}
	if _, err := watchRecipients("lead", ""); err == nil {
		t.Fatal("explicit recipients still require an observer")
	}
	unit := boardServiceUnit(strings.Repeat("a", 64))
	configureWatch(&unit, "/repo", "/bin/amq-board", "", "", "floor", "")
	if got := strings.Join(unit.Args, " "); got != "sync --watch --as floor" {
		t.Fatalf("digest-only service args = %q", got)
	}
}

// Review finding: the named-session service fixture reused the base root instead of using a real child queue.
func TestBoardServiceInstallReportsDigestRouteResolutionAndConfigWarnings(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	amqExe := buildAnswerCLI(t)
	project := evalSymlinksFatal(t, t.TempDir())
	t.Chdir(project)
	t.Setenv("HOME", project)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(project, "xdg"))
	t.Setenv("TMPDIR", filepath.Join(project, "tmp"))
	t.Setenv("PATH", project+string(os.PathListSeparator)+os.Getenv("PATH"))
	base := filepath.Join(project, ".agent-mail")
	t.Setenv("AMQ_GLOBAL_ROOT", base)
	environment := []string{"HOME=" + project, "USERPROFILE=" + project, "PATH=" + os.Getenv("PATH"), "AMQ_NO_UPDATE_CHECK=1", "AMQ_GLOBAL_ROOT=" + base}
	runAMQ := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command(amqExe, args...)
		cmd.Env = environment
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("amq %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return out
	}
	runAMQ("init", "--root", base, "--agents", "floor")
	runAMQ("session", "create", "sample", "--root", base)
	child := filepath.Join(base, "sample")
	runAMQ("init", "--root", child, "--agents", "floor")
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	host, err := boardHostID(t.Context())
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
	var route boardContext
	if err := json.Unmarshal(runAMQ("env", "--session", "sample", "--json"), &route); err != nil || route.Root != child || route.BaseRoot != base || route.RootID == "" || route.BaseRootID == "" {
		t.Fatalf("named-session route = %+v, want root %s under %s, err = %v", route, child, base, err)
	}
	exe := filepath.Join(project, "amq-board")
	if err := os.WriteFile(exe, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(amqExe, filepath.Join(project, "amq")); err != nil {
		t.Fatal(err)
	}
	previous, previousRun, previousOutput := serviceExecutable, loginservice.Run, loginservice.RunOutput
	t.Cleanup(func() {
		serviceExecutable, loginservice.Run, loginservice.RunOutput = previous, previousRun, previousOutput
	})
	serviceExecutable = func() (string, error) { return exe, nil }
	loaded := false
	loginservice.Run = func(name string, args ...string) error {
		if name == "launchctl" && len(args) > 1 && args[0] == "print" && strings.Contains(args[1], ".amq-board.") && !loaded {
			return errors.New("not loaded")
		}
		if name == "launchctl" && len(args) > 0 {
			switch args[0] {
			case "bootout":
				loaded = false
			case "bootstrap":
				loaded = true
			}
		}
		return nil
	}
	loginservice.RunOutput = func(name string, _ ...string) (string, error) {
		if name == "launchctl" && !loaded {
			return "", errors.New("not running")
		}
		return "\tstate = running\n\tpid = 73\n", nil
	}
	if err := os.MkdirAll(filepath.Join(project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfig := func(digest string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(project, ".amq", "board.json"), []byte(fmt.Sprintf(`{"daily_digest":%q}`, digest)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig("25:00")
	code := 0
	_, stderr := captureTestOutput(t, func() { code = runServiceInstall("sample", nil, "floor", nil, false, "", serveNetwork{}) })
	if code != 0 || !strings.Contains(stderr, `daily_digest "25:00" is not a host-local HH:MM time`) {
		t.Fatalf("invalid config install exit = %d, stderr = %q", code, stderr)
	}
	writeConfig("06:30")
	metricsPath := filepath.Join(project, "metrics out", "board.prom")
	if err := os.Mkdir(filepath.Dir(metricsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	stdout, stderr := captureTestOutput(t, func() {
		code = service([]string{"install", "--session", "sample", "--as", "floor", "--json", "--metrics-out", filepath.Join("metrics out", "board.prom")})
	})
	watchUnit := boardServiceUnit(storeDigest(store.Dir))
	watchPath, pathErr := watchUnit.Path()
	if pathErr != nil {
		t.Fatal(pathErr)
	}
	installed, installErr := watchUnit.Installed(watchPath)
	if installErr != nil || !slices.Contains(installed.Args, "--metrics-out") || !slices.Contains(installed.Args, metricsPath) {
		t.Fatalf("watch args %q, err %v, stderr %s", installed.Args, installErr, stderr)
	}
	var result struct {
		Installed   bool `json:"installed"`
		DailyDigest struct {
			Error string `json:"error"`
		} `json:"daily_digest"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil || code != 0 || !result.Installed || !strings.Contains(result.DailyDigest.Error, "published coordinator route is unavailable") {
		t.Fatalf("unresolved JSON install = %+v, exit = %d, stdout = %s, stderr = %s, err = %v", result, code, stdout, stderr, err)
	}
	if err := os.Remove(filepath.Dir(metricsPath)); err != nil {
		t.Fatal(err)
	}
	oldUnit := boardServiceUnit(storeDigest(filepath.Join(project, "previous-store")))
	configureWatch(&oldUnit, project, exe, "sample", "", "floor", "")
	oldPath, err := oldUnit.Path()
	if err != nil {
		t.Fatal(err)
	}
	oldRaw, err := oldUnit.Content()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, oldRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr = captureTestOutput(t, func() { code = runServiceInstall("sample", nil, "floor", nil, false, "", serveNetwork{}) })
	if code != 0 || !strings.Contains(stdout, "Daily digest route is unresolved: published coordinator route is unavailable:") {
		t.Fatalf("unresolved text install exit = %d, stdout = %s, stderr = %s", code, stdout, stderr)
	}
	// Review findings: a plain reinstall removed the metrics export, also when
	// only the unit of an earlier store had none, and did not report that the
	// kept path has no folder.
	if kept, err := watchUnit.Installed(watchPath); err != nil || installedMetricsOut(kept) != metricsPath {
		t.Errorf("plain reinstall args %q, err %v", kept.Args, err)
	}
	if !strings.Contains(stdout, "Warning: ") || !strings.Contains(stdout, "keeps --metrics-out "+metricsPath+", but cannot write it now: ") {
		t.Errorf("plain reinstall output without the missing metrics folder: %s", stdout)
	}

	// Review finding: every service install row replaced the production service-manager runner.
	loginservice.Run, loginservice.RunOutput = productionLoginServiceRun, productionLoginServiceRunOutput
	managerLog := filepath.Join(project, "manager.log")
	managerState := filepath.Join(project, "manager.state")
	t.Setenv("AMQ_TEST_MANAGER_LOG", managerLog)
	t.Setenv("AMQ_TEST_MANAGER_STATE", managerState)
	managerName, managerScript, wantCall := "systemctl", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$AMQ_TEST_MANAGER_LOG\"\n", "restart"
	if runtime.GOOS == "darwin" {
		managerName = "launchctl"
		wantCall = "bootstrap"
		managerScript += `if [ "$1" = print ]; then
  case "$2" in
    *amq-board.*)
      if [ -f "$AMQ_TEST_MANAGER_STATE" ]; then printf '\tstate = running\n\tpid = 73\n'; else exit 1; fi
      ;;
    *) exit 0 ;;
  esac
elif [ "$1" = bootout ]; then
  rm -f "$AMQ_TEST_MANAGER_STATE"
elif [ "$1" = bootstrap ]; then
  : > "$AMQ_TEST_MANAGER_STATE"
fi
`
	}
	if err := os.WriteFile(filepath.Join(project, managerName), []byte(managerScript), 0o700); err != nil {
		t.Fatal(err)
	}
	stdout, stderr = captureTestOutput(t, func() { code = runServiceInstall("sample", nil, "floor", nil, false, "", serveNetwork{}) })
	rawCalls, err := os.ReadFile(managerLog)
	if code != 0 || err != nil || !strings.Contains(string(rawCalls), wantCall) {
		t.Fatalf("production manager install exit = %d, calls = %s, stdout = %s, stderr = %s, err = %v", code, rawCalls, stdout, stderr, err)
	}
}

func TestBoardServiceUnit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix service paths")
	}
	// These established byte fixtures cover escaping, not PATH selection.
	t.Setenv("PATH", "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin")
	const dir = `/var/work/board & 50%"`
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			unit := boardServiceUnit(storeDigest(filepath.Join(dir, "extensions", "board")))
			configureWatch(&unit, dir, "/opt/homebrew/bin/amq-board", "review", "lead,alt", "floor", filepath.Join(dir, "extensions", "board", "watch.log"))
			got, err := loginservice.Render(platform, unit)
			if err != nil {
				t.Fatal(err)
			}
			assertLoginItemAssociation(t, platform, got)
			want, err := os.ReadFile(filepath.Join("testdata", "board-service", platform+".golden"))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Fatalf("got:\n%s\nwant:\n%s", got, want)
			}
			serve := boardServeUnit(storeDigest(filepath.Join(dir, "extensions", "board")))
			configureServe(&serve, dir, "/opt/homebrew/bin/amq-board", "review", filepath.Join(dir, "extensions", "board", "serve.log"))
			got, err = loginservice.Render(platform, serve)
			if err != nil {
				t.Fatal(err)
			}
			assertLoginItemAssociation(t, platform, got)
			want, err = os.ReadFile(filepath.Join("testdata", "board-service", platform+"-serve.golden"))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Fatalf("serve got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func assertLoginItemAssociation(t *testing.T, platform string, unit []byte) {
	t.Helper()
	associated := bytes.Contains(unit, []byte("<key>AssociatedBundleIdentifiers</key>\n\t<string>io.github.avivsinai.amq.app</string>"))
	if platform == "darwin" && !associated {
		t.Fatalf("Darwin login service does not name AMQ.app:\n%s", unit)
	}
	if platform != "darwin" && associated {
		t.Fatalf("non-Darwin login service names AMQ.app:\n%s", unit)
	}
}

// Review found a newline in the project path could introduce a unit setting.
func TestBoardServiceRefusesMultilineDirectory(t *testing.T) {
	u := boardServiceUnit(storeDigest("/board"))
	configureWatch(&u, "/a\nb", "/bin/amq-board", "", "", "", "")
	if _, err := u.Content(); err == nil {
		t.Fatal("accepted a multiline project directory")
	}
}

type versionRunner struct {
	noGit
	exe string
}

func (r versionRunner) RunLimited(_ context.Context, _ string, argv []string, _ int) ([]byte, error) {
	if !slices.Equal(argv, []string{r.exe, "--version"}) {
		return nil, fmt.Errorf("unexpected version command %q", argv)
	}
	return []byte("1.2.3\n"), nil
}

func TestBoardServiceStatus(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix login service")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, path := range []string{amqhome.Under(home), filepath.Join(dir, "extensions", "board")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	config := `{"forges":{"github":{"repos":["example/repo"],"review_routes":{"example/repo":"review/reviewer","example/elsewhere":"other/alt"}}}}`
	if err := os.WriteFile(filepath.Join(amqhome.Under(home), "board.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	route, err := json.Marshal(boardContext{BaseRoot: dir, Root: dir, RootID: "root", BaseRootID: "root", Session: "review"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "amq"), []byte("#!/bin/sh\necho '"+string(route)+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("TMPDIR", filepath.Join(dir, "tmp"))
	t.Setenv("PATH", dir)
	exe := filepath.Join(dir, "amq-board")
	linkCurrentProcessImage(t, exe)
	previous, prevRun, prevOutput := serviceExecutable, loginservice.Run, loginservice.RunOutput
	t.Cleanup(func() { serviceExecutable, loginservice.Run, loginservice.RunOutput = previous, prevRun, prevOutput })
	serviceExecutable = func() (string, error) { return exe, nil }
	metricsPath := filepath.Join(dir, "board.prom")
	for _, tc := range []struct {
		name, state, version, session, notices, routeState string
		running                                            bool
	}{
		{"missing", "missing", "", "", "", "missing", false},
		{"running", "current", "1.2.3", "", "lead,alt", "notifying", true},
		{"wrong session", "current", "1.2.3", "other", "lead", "wrong_session", true},
		{"publish only", "current", "1.2.3", "review", "", "publish_only", true},
		{"old binary", "stale", "binary missing", "review", "lead", "stale", false},
		{"stopped", "current", "1.2.3", "review", "lead", "stopped", false},
		{"other store", "stale", "1.2.3", "review", "lead", "other_store", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loginservice.RunOutput = func(_ string, _ ...string) (string, error) {
				if tc.running {
					return managerOutputForBoardPID(os.Getpid())
				}
				return "", errors.New("inactive")
			}
			loginservice.Run = func(name string, args ...string) error { _, err := loginservice.RunOutput(name, args...); return err }
			installedExe := exe
			if tc.name == "old binary" {
				installedExe = filepath.Join(dir, "old", "amq-board")
			}
			if tc.state != "missing" {
				store := filepath.Join(dir, "extensions", "board")
				if tc.name == "other store" {
					store = filepath.Join(dir, "previous", "extensions", "board")
				}
				u := boardServiceUnit(storeDigest(store))
				configureWatch(&u, dir, installedExe, tc.session, tc.notices, "floor", filepath.Join(dir, "extensions", "board", "watch.log"))
				if tc.name == "publish only" {
					u.Args = append(u.Args, "--metrics-out", metricsPath)
				}
				raw, err := u.Content()
				if err != nil {
					t.Fatal(err)
				}
				path, err := u.Path()
				if err != nil {
					t.Fatal(err)
				}
				if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Remove(path) })
				if err = os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			st, err := inspectBoardService(versionRunner{exe: exe})
			if err != nil || st.State != tc.state || st.Version != tc.version || st.Running != tc.running || st.Notify != tc.notices ||
				(tc.notices != "" && (st.Exe != installedExe || st.As != "floor")) {
				t.Fatalf("status = %+v, %v; want %+v", st, err, tc)
			}
			// vc71: a configured review route previously disappeared from service status.
			code := 0
			output, stderr := captureTestOutput(t, func() { code = runServiceStatus(true) })
			var report struct {
				ServicePath string                                                                `json:"service_path"`
				MetricsOut  string                                                                `json:"metrics_out"`
				Routes      []struct{ Repository, Route, State, Fix, Eligibility, Detail string } `json:"review_routes"`
			}
			if err := json.Unmarshal([]byte(output), &report); err != nil || code != 0 || len(report.Routes) != 1 {
				t.Fatalf("status code %d: %s %s (%v)", code, output, stderr, err)
			}
			if tc.state != "missing" && report.ServicePath != st.PathEnv {
				t.Fatalf("status PATH = %q, want installed PATH %q", report.ServicePath, st.PathEnv)
			}
			row := report.Routes[0]
			if row.Repository != "example/repo" || row.Route != "review/reviewer" || row.State != tc.routeState {
				t.Fatalf("review route = %+v, want %s", row, tc.routeState)
			}
			if tc.routeState == "missing" && (!strings.Contains(row.Fix, "--session review --notify") || !strings.Contains(row.Detail, "External notifier unverified") || !strings.Contains(row.Eligibility, "one hour")) {
				t.Fatalf("missing route diagnostic = %+v", row)
			}
			if tc.name == "publish only" {
				output, _ = captureTestOutput(t, func() { code = runServiceStatus(false) })
				// Review finding: status did not show the metrics path.
				if code != 0 || report.MetricsOut != metricsPath || !strings.Contains(output, "Metrics: --metrics-out "+metricsPath+"\n") || !strings.Contains(output, "Observer: --as floor.") {
					t.Fatalf("digest-only status code %d: %s", code, output)
				}
			}
		})
	}
}

// bp1h: status ignores the inspecting shell's PATH and reports the unit's PATH.
func TestBoardServiceStatusUsesInstalledPath(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	dir := evalSymlinksFatal(t, t.TempDir())
	t.Chdir(dir)
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("TMPDIR", filepath.Join(dir, "tmp"))
	installedPath := filepath.Join(dir, "installed-tools") + string(os.PathListSeparator) + "/usr/bin"
	t.Setenv("PATH", installedPath)
	exe := filepath.Join(dir, "amq-board")
	if err := os.WriteFile(exe, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	previous, prevRun, prevOutput := serviceExecutable, loginservice.Run, loginservice.RunOutput
	t.Cleanup(func() { serviceExecutable, loginservice.Run, loginservice.RunOutput = previous, prevRun, prevOutput })
	serviceExecutable = func() (string, error) { return exe, nil }
	loginservice.Run = func(string, ...string) error { return errors.New("not loaded") }
	loginservice.RunOutput = func(string, ...string) (string, error) { return "", errors.New("not loaded") }
	u := boardServiceUnit(storeDigest(filepath.Join(dir, "extensions", "board")))
	configureWatch(&u, dir, exe, "review", "lead", "floor", "")
	raw, err := u.Content()
	if err != nil {
		t.Fatal(err)
	}
	path, err := u.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(dir, "unrelated-tools"))
	st, err := inspectBoardService(versionRunner{exe: exe})
	wantPath := filepath.Dir(exe) + string(os.PathListSeparator) + installedPath
	if err != nil || st.State != "current" || st.PathEnv != wantPath {
		t.Fatalf("status = %+v, %v; want current with installed PATH %q", st, err, wantPath)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	raw = bytes.ReplaceAll(raw, []byte(wantPath), []byte("/obsolete-tools"))
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err = inspectBoardService(versionRunner{exe: exe})
	if err != nil || st.State != "current" || st.PathEnv != "/obsolete-tools" {
		t.Fatalf("status after PATH edit = %+v, %v; PATH must not affect staleness", st, err)
	}
}

// Serve installation is opt-in: plain reinstall keeps it, explicit false
// removes it, and uninstall finds it without the publication store.
func TestBoardServeInstallDisableAndUninstall(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	project := evalSymlinksFatal(t, t.TempDir())
	t.Chdir(project)
	t.Setenv("HOME", project)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("TMPDIR", filepath.Join(project, "tmp"))
	run, _ := watchFixture(t)
	route := boardContext{Root: run.store.BaseRoot, RootID: run.store.BaseRootID, BaseRoot: run.store.BaseRoot, BaseRootID: run.store.BaseRootID, Session: "sample", Project: project, Me: "owner"}
	rawRoute, err := json.Marshal(route)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(project, "amq-board")
	amq := filepath.Join(project, "amq")
	for path, body := range map[string]string{
		exe: "",
		amq: "#!/bin/sh\nif [ \"$1\" = env ] && [ \"$2\" = --json ]; then printf '%s\\n' '" + string(rawRoute) + "'; fi\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", project)
	previousExe, previousRun, previousOutput := serviceExecutable, loginservice.Run, loginservice.RunOutput
	t.Cleanup(func() {
		serviceExecutable, loginservice.Run, loginservice.RunOutput = previousExe, previousRun, previousOutput
	})
	serviceExecutable = func() (string, error) { return exe, nil }
	allowStop, loaded := false, false
	loginservice.Run = func(name string, args ...string) error {
		if name == "launchctl" && len(args) > 1 && args[0] == "print" && strings.Contains(args[1], ".amq-board.") && !loaded {
			return errors.New("not loaded")
		}
		if name == "launchctl" && len(args) > 0 {
			switch args[0] {
			case "bootout":
				if !allowStop {
					return errors.New("not loaded")
				}
				loaded = false
			case "bootstrap":
				loaded = true
			}
		}
		return nil
	}
	loginservice.RunOutput = func(name string, _ ...string) (string, error) {
		if name == "launchctl" && !loaded {
			return "", errors.New("not running")
		}
		return "\tstate = running\n\tpid = 73\n", nil
	}
	serveUnit := boardServeUnit(storeDigest(run.store.Dir))
	servePath, err := serveUnit.Path()
	if err != nil {
		t.Fatal(err)
	}
	assertServe := func(want bool) {
		t.Helper()
		installed, err := serveUnit.Installed(servePath)
		if err != nil {
			t.Fatal(err)
		}
		if installed.Owned != want {
			t.Fatalf("serve installed = %v, want %v", installed.Owned, want)
		}
		if want && !slices.Equal(installed.Args, []string{exe, "serve", "--session", "sample"}) {
			t.Fatalf("serve args = %q", installed.Args)
		}
	}
	install := func(serve bool) {
		t.Helper()
		if code := runServiceInstall("sample", nil, "", &serve, false, "", serveNetwork{}); code != 0 {
			t.Fatalf("install --serve=%v exited %d", serve, code)
		}
	}
	// Review: a log-path failure must precede watch and page publication or retirement.
	if runtime.GOOS == "darwin" {
		for _, prior := range []bool{false, true} {
			t.Run(fmt.Sprintf("log_directory_prior_%t", prior), func(t *testing.T) {
				watchPath, err := boardServiceUnit(storeDigest(run.store.Dir)).Path()
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(watchPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				logPath := filepath.Join(run.store.Dir, "serve.log")
				if err := os.RemoveAll(logPath); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(logPath, 0o700); err != nil {
					t.Fatal(err)
				}
				var previousPath, previousWatchPath string
				var previousRaw, previousWatchRaw []byte
				if prior {
					oldStore := filepath.Join(project, "previous-store", "extensions", "board")
					oldUnit := boardServeUnit(storeDigest(oldStore))
					configureServe(&oldUnit, project, exe, "sample", filepath.Join(oldStore, "serve.log"))
					previousPath, err = oldUnit.Path()
					if err != nil {
						t.Fatal(err)
					}
					previousRaw, err = oldUnit.Content()
					if err != nil {
						t.Fatal(err)
					}
					if err := os.MkdirAll(filepath.Dir(previousPath), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(previousPath, previousRaw, 0o644); err != nil {
						t.Fatal(err)
					}
					oldWatch := boardServiceUnit(storeDigest(oldStore))
					configureWatch(&oldWatch, project, exe, "sample", "", "floor", filepath.Join(oldStore, "watch.log"))
					previousWatchPath, err = oldWatch.Path()
					if err != nil {
						t.Fatal(err)
					}
					previousWatchRaw, err = oldWatch.Content()
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(previousWatchPath, previousWatchRaw, 0o644); err != nil {
						t.Fatal(err)
					}
					loaded, allowStop = true, true
				}
				serviceChoice := true
				if code := runServiceInstall("sample", nil, "", &serviceChoice, false, "", serveNetwork{}); code == 0 {
					t.Fatal("install accepted a directory at the page log path")
				}
				installed, err := serveUnit.Installed(servePath)
				if err != nil {
					t.Fatal(err)
				}
				if installed.Owned {
					t.Error("a page unit was installed despite the log-path refusal")
				}
				if _, err := os.Stat(watchPath); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("watch unit changed before log refusal: %v", err)
				}
				if prior {
					after, err := os.ReadFile(previousPath)
					if err != nil || !slices.Equal(previousRaw, after) {
						t.Errorf("previous page unit was retired: %v", err)
					}
					after, err = os.ReadFile(previousWatchPath)
					if err != nil || !slices.Equal(previousWatchRaw, after) {
						t.Errorf("previous watch unit was retired: %v", err)
					}
				}
				if err := os.Remove(logPath); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
	if runtime.GOOS == "darwin" {
		t.Run("linked_log_does_not_change_target", func(t *testing.T) {
			logPath := filepath.Join(run.store.Dir, "serve.log")
			target := logPath + ".target"
			if err := os.WriteFile(target, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, logPath); err != nil {
				t.Fatal(err)
			}
			err := ensureBoardServeLog(logPath)
			info, statErr := os.Stat(target)
			if err == nil {
				t.Error("serve log accepted a symlink")
			}
			if statErr != nil || info.Mode().Perm() != 0o644 {
				t.Errorf("link target was changed: mode=%v err=%v", info.Mode(), statErr)
			}
			if err := os.Remove(logPath); err != nil {
				t.Fatal(err)
			}
		})
	}
	if err := os.WriteFile(filepath.Join(run.store.Dir, "serve.log"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// y6cl: let the full publication read exceed the old ten-second budget
	// deterministically, without building a large history or delaying CI.
	synctest.Test(t, func(t *testing.T) {
		writer, err := os.OpenFile(filepath.Join(run.store.Dir, "writer.lock"), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = writer.Close() }()
		if held, err := lock.TryLock(writer); err != nil || !held {
			t.Fatalf("hold publication lock: held=%v err=%v", held, err)
		}
		unlocked := make(chan struct{})
		go func() {
			defer close(unlocked)
			time.Sleep(11 * time.Second)
			if err := lock.Unlock(writer); err != nil {
				t.Error(err)
			}
		}()
		defer func() { <-unlocked }()
		withServe := true
		if code := runServiceInstall("sample", nil, "", &withServe, false, "", serveNetwork{}); code != 0 {
			t.Fatalf("install after delayed publication read exited %d", code)
		}
	})
	assertServe(true)
	info, err := os.Stat(filepath.Join(run.store.Dir, "serve.log"))
	wantLogMode := os.FileMode(0o644)
	if runtime.GOOS == "darwin" {
		wantLogMode = 0o600
	}
	if err != nil || info.Mode().Perm() != wantLogMode {
		t.Fatalf("serve.log mode = %v, want %v, error %v", info.Mode(), wantLogMode, err)
	}
	if code := runServiceInstall("sample", nil, "", nil, false, "", serveNetwork{}); code != 0 {
		t.Fatalf("plain reinstall exited %d", code)
	}
	assertServe(true)
	movedExe := filepath.Join(project, "amq-board-next")
	if err := os.Rename(exe, movedExe); err != nil {
		t.Fatal(err)
	}
	exe = movedExe
	if code := runServiceInstall("sample", nil, "", nil, false, "", serveNetwork{}); code != 0 {
		t.Fatalf("plain reinstall after executable move exited %d", code)
	}
	assertServe(true)
	runningRun, runningOutput := loginservice.Run, loginservice.RunOutput
	loginservice.Run = func(string, ...string) error { return errors.New("inactive") }
	loginservice.RunOutput = func(string, ...string) (string, error) { return "", errors.New("inactive") }
	st, err := inspectBoardServe(versionRunner{exe: exe})
	if err != nil || st.State != "current" || !filepath.IsAbs(st.Record) || st.StoreDigest != storeDigest(run.store.Dir) {
		t.Fatalf("serve status = %+v, %v", st, err)
	}
	raw, err := os.ReadFile(servePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(servePath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err = inspectBoardServe(versionRunner{exe: exe})
	if err != nil || st.State != "stale" || !strings.Contains(st.Fix, "--serve=true") {
		t.Fatalf("stale serve status = %+v, %v", st, err)
	}
	loginservice.Run, loginservice.RunOutput = runningRun, runningOutput
	allowStop = true
	install(false)
	assertServe(false)
	if code := runServiceInstall("sample", nil, "", nil, false, "", serveNetwork{}); code != 0 {
		t.Fatalf("plain reinstall without a page unit exited %d", code)
	}
	assertServe(false)
	install(true)
	assertServe(true)

	// Unit discovery must survive loss of the route and publication store.
	if err := os.RemoveAll(run.store.Dir); err != nil {
		t.Fatal(err)
	}
	watchUnit := boardServiceUnit(storeDigest(run.store.Dir))
	watchPath, err := watchUnit.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(watchPath); err != nil {
		t.Fatal(err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = write
	code := runServiceUninstall(true)
	os.Stdout = stdout
	_ = write.Close()
	resultJSON, err := io.ReadAll(read)
	_ = read.Close()
	if err != nil || code != 0 {
		t.Fatalf("uninstall exited %d: %v: %s", code, err, resultJSON)
	}
	var result map[string]any
	if err := json.Unmarshal(resultJSON, &result); err != nil {
		t.Fatal(err)
	}
	if result["path"] != filepath.Base(servePath) {
		t.Fatalf("serve-only uninstall label = %q, want %q: %s", result["path"], filepath.Base(servePath), resultJSON)
	}
	assertServe(false)
	if _, err := os.Stat(watchPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("watch unit remains after uninstall: %v", err)
	}
}

func TestBoardServeOptionIsTriState(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		set   bool
		value bool
	}{
		{set: false},
		{args: []string{"--serve"}, set: true, value: true},
		{args: []string{"--serve=false"}, set: true, value: false},
	} {
		var option boardServeOption
		flags := flag.NewFlagSet("test", flag.ContinueOnError)
		flags.Var(&option, "serve", "")
		if err := flags.Parse(tc.args); err != nil {
			t.Fatal(err)
		}
		choice := option.choice()
		if tc.set != (choice != nil) || tc.set && *choice != tc.value {
			t.Fatalf("args %q: option %+v, choice %v", tc.args, option, choice)
		}
	}
}

func TestServiceStatusDoesNotCreateAMQHome(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	home := t.TempDir()
	t.Chdir(home)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	countPath := filepath.Join(home, "route-count")
	t.Setenv("AMQ_TEST_ROUTE_COUNT", countPath)
	if err := os.WriteFile(filepath.Join(home, "amq"), []byte("#!/bin/sh\nprintf x >> \"$AMQ_TEST_ROUTE_COUNT\"\nexit 9\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", home)
	code := -1
	_, stderr := captureTestOutput(t, func() { code = runServiceStatus(true) })
	if code != 0 {
		t.Fatalf("status exited %d: %s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".amq")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only status created AMQ home: %v", err)
	}
	count, err := os.ReadFile(countPath)
	if err != nil || len(count) != 1 {
		t.Fatalf("route lookups = %q, error %v; want one", count, err)
	}
}

func TestServeStatusBindsURLToStoreAndLiveProcess(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	project := evalSymlinksFatal(t, t.TempDir())
	t.Chdir(project)
	t.Setenv("HOME", project)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("TMPDIR", filepath.Join(project, "tmp"))
	run, _ := watchFixture(t)
	route := boardContext{Root: run.store.BaseRoot, RootID: run.store.BaseRootID, BaseRoot: run.store.BaseRoot, BaseRootID: run.store.BaseRootID, Session: "sample", Project: project, Me: "owner"}
	rawRoute, err := json.Marshal(route)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(project, "amq-board")
	for path, body := range map[string]string{
		exe:                           "",
		filepath.Join(project, "amq"): "#!/bin/sh\nif [ \"$1\" = env ] && [ \"$2\" = --json ]; then printf '%s\\n' '" + string(rawRoute) + "'; fi\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", project)
	previousExe, previousRun, previousOutput := serviceExecutable, loginservice.Run, loginservice.RunOutput
	t.Cleanup(func() {
		serviceExecutable, loginservice.Run, loginservice.RunOutput = previousExe, previousRun, previousOutput
	})
	serviceExecutable = func() (string, error) { return exe, nil }
	linkCurrentProcessImage(t, exe)
	servicePID := os.Getpid()
	loginservice.Run = func(string, ...string) error { return nil }
	loginservice.RunOutput = func(string, ...string) (string, error) {
		if runtime.GOOS == "darwin" {
			return fmt.Sprintf("\tstate = running\n\tpid = %d\n", servicePID), nil
		}
		return fmt.Sprintf("%d\n", servicePID), nil
	}
	u := boardServeUnit(storeDigest(run.store.Dir))
	configureServe(&u, project, exe, "sample", filepath.Join(run.store.Dir, "serve.log"))
	content, err := u.Content()
	if err != nil {
		t.Fatal(err)
	}
	path, err := u.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := storeDigest(run.store.Dir)
	owner, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Skipf("process-start identity is unavailable: %v", err)
	}
	record := serveRecord{URL: "http://127.0.0.1:4242", Token: strings.Repeat("a", 32), PID: owner.PID, ProcessStart: owner.ProcessStart, StoreDigest: digest}
	write := func() {
		t.Helper()
		if err := writeServeFile(record); err != nil {
			t.Fatal(err)
		}
	}
	inspect := func() serveServiceState {
		t.Helper()
		st, err := inspectBoardServeForStore(versionRunner{exe: exe}, digest)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	if err := os.RemoveAll(filepath.Join(project, ".amq")); err != nil {
		t.Fatal(err)
	}
	if st := inspect(); st.URL != "" {
		t.Fatalf("URL without a discovery record = %q", st.URL)
	}
	if _, err := os.Stat(filepath.Join(project, ".amq")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("serve status created AMQ home: %v", err)
	}
	write()
	st := inspect()
	wantURL := "http://127.0.0.1:4242/" + record.Token + "/"
	if st.State != "current" || !st.Running || st.URL != wantURL {
		t.Fatalf("serve status = %+v, want current URL %q", st, wantURL)
	}
	if err := os.WriteFile(path, append(content, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if st = inspect(); st.State != "stale" || st.URL != wantURL {
		t.Fatalf("stale serve status = %+v", st)
	}

	record.StoreDigest = strings.Repeat("b", 64)
	write()
	if st = inspect(); st.URL != "" {
		t.Fatalf("wrong-store URL = %q", st.URL)
	}
	record.StoreDigest, record.PID = digest, 99999999
	write()
	if st = inspect(); st.URL != "" {
		t.Fatalf("dead-process URL = %q", st.URL)
	}

	record.PID = owner.PID
	write()
	status := func(asJSON bool) string {
		t.Helper()
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout := os.Stdout
		os.Stdout = write
		code := runServiceStatus(asJSON)
		os.Stdout = stdout
		_ = write.Close()
		output, err := io.ReadAll(read)
		_ = read.Close()
		if err != nil || code != 0 {
			t.Fatalf("status code=%d, error=%v", code, err)
		}
		return string(output)
	}
	if text := status(false); !strings.Contains(text, wantURL) {
		t.Fatalf("text status lacks URL: %s", text)
	}
	jsonText := status(true)
	if strings.Contains(jsonText, record.Token) || !strings.Contains(jsonText, `"store_digest":"`+digest+`"`) {
		t.Fatalf("JSON status exposes a token or lacks its store digest: %s", jsonText)
	}

	t.Run("requested_store_mismatch", func(t *testing.T) {
		previousStore := filepath.Join(project, "previous-store", "extensions", "board")
		previous := boardServeUnit(storeDigest(previousStore))
		configureServe(&previous, project, exe, "sample", filepath.Join(previousStore, "serve.log"))
		previousPath, err := previous.Path()
		if err != nil {
			t.Fatal(err)
		}
		previousRaw, err := previous.Content()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(previousPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(previousPath, previousRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = os.Remove(path)
			_ = os.Remove(previousPath)
			if err := os.WriteFile(path, content, 0o600); err != nil {
				t.Error(err)
			}
			record.StoreDigest = digest
			record.PID = owner.PID
			record.ProcessStart = owner.ProcessStart
		})
		record.StoreDigest = storeDigest(previousStore)
		write()
		st, err := inspectBoardServeForStore(versionRunner{exe: exe}, digest)
		if err != nil {
			t.Fatal(err)
		}
		if st.URL != "" {
			t.Fatalf("another store supplied a URL: %q", st.URL)
		}
		if st.Reason != "installed for another board store" {
			t.Fatalf("missing requested-store mismatch: %+v", st)
		}
		if out := status(false); strings.Contains(out, wantURL) {
			t.Fatalf("text status supplied another store's URL: %s", out)
		}

		previousWatch := boardServiceUnit(storeDigest(previousStore))
		configureWatch(&previousWatch, project, exe, "sample", "", "floor", filepath.Join(previousStore, "watch.log"))
		previousWatchPath, err := previousWatch.Path()
		if err != nil {
			t.Fatal(err)
		}
		previousWatchRaw, err := previousWatch.Content()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(previousWatchPath, previousWatchRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(previousWatchPath) })
		if out := status(false); strings.Contains(out, wantURL) {
			t.Fatalf("previous watch and page supplied the old store's URL: %s", out)
		}
	})

	t.Run("manager_process_mismatch", func(t *testing.T) {
		t.Cleanup(func() { servicePID = owner.PID })
		servicePID = 73
		write()
		if st := inspect(); st.URL != "" {
			t.Fatalf("another live serve replaced the manager-owned URL: %q", st.URL)
		}
	})
	for _, tc := range []struct{ name, start string }{{"missing", ""}, {"wrong", owner.ProcessStart + "-older"}} {
		t.Run("process_start_"+tc.name, func(t *testing.T) {
			record.ProcessStart = tc.start
			write()
			if st := inspect(); st.URL != "" {
				t.Fatalf("unknown or stale process identity supplied URL %q", st.URL)
			}
		})
	}
	record.ProcessStart = owner.ProcessStart
	for _, tc := range []struct{ name, rawURL string }{
		{"nonnumeric_port", "http://127.0.0.1:feedback"},
		{"out_of_range_port", "http://127.0.0.1:65536"},
		{"wrong_scheme", "https://127.0.0.1:4242"},
		{"wrong_host", "http://203.0.113.1:4242"},
		{"userinfo", "http://user@127.0.0.1:4242"},
		{"path", "http://127.0.0.1:4242/health"},
		{"query", "http://127.0.0.1:4242?from=another-serve"},
		{"fragment", "http://127.0.0.1:4242#another-serve"},
	} {
		t.Run("url_"+tc.name, func(t *testing.T) {
			record.URL = tc.rawURL
			write()
			if st := inspect(); st.URL != "" {
				t.Fatalf("malformed discovery address was offered: %q", st.URL)
			}
		})
	}
	record.URL = "http://127.0.0.1:4242"
	write()
	if st := inspect(); st.URL != wantURL {
		t.Fatalf("valid store, process and URL were rejected: %+v", st)
	}
	record.URL = "http://localhost:4242"
	write()
	if st := inspect(); st.URL != "http://127.0.0.1:4242/"+record.Token+"/" {
		t.Fatalf("an unproven localhost record did not fall back to IPv4: %+v", st)
	}
	record.URL = "http://127.0.0.1:4242"
	write()

	t.Run("newer_other_record_does_not_hide_service", func(t *testing.T) {
		other, err := launch.HolderOf(os.Getppid())
		if err != nil {
			t.Skipf("a second live process identity is unavailable: %v", err)
		}
		otherRecord := record
		otherRecord.PID = other.PID
		otherRecord.ProcessStart = other.ProcessStart
		otherRecord.StartedAt = time.Unix(1, 0).UTC()
		otherRecord.URL = "http://127.0.0.1:4243"
		otherRecord.Token = strings.Repeat("b", 32)
		home, err := amqhome.Dir()
		if err != nil {
			t.Fatal(err)
		}
		otherPath := filepath.Join(home, "board", ownServeFile(other.PID))
		raw, err := json.Marshal(otherRecord)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(otherPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if st := inspect(); st.URL != wantURL {
			t.Fatalf("newer record for another process hid manager URL: %+v", st)
		}
	})

	// PR #1975 review: an unresolved project store never authenticates a URL.
	t.Run("unresolved_project_store", func(t *testing.T) {
		amqPath := filepath.Join(project, "amq")
		valid, err := os.ReadFile(amqPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(amqPath, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.WriteFile(amqPath, valid, 0o700); err != nil {
				t.Error(err)
			}
		})
		out := status(false)
		if strings.Contains(out, "Board URL:") {
			t.Fatalf("unresolved project store supplied a URL: %s", out)
		}
		if !strings.Contains(out, "Page service ") || !strings.Contains(out, "requested store is unresolved") {
			t.Fatalf("installed service diagnosis was lost: %s", out)
		}
	})
}

// Service preflight uses its own PATH and preserves session resolution errors.
func TestInstallResolvesSessionWithServiceExecutable(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	project := t.TempDir()
	t.Chdir(project)
	t.Setenv("HOME", project)
	t.Setenv("TMPDIR", filepath.Join(project, "tmp"))
	ambient, bin := t.TempDir(), t.TempDir()
	t.Setenv("PATH", ambient)
	exe := filepath.Join(bin, "amq-board")
	for path, contents := range map[string]string{
		exe:                           "",
		filepath.Join(ambient, "amq"): "#!/bin/sh\nexit 9\n",
		filepath.Join(bin, "amq"): `#!/bin/sh
[ "${PATH%%:*}/amq" = "$0" ] || exit 9
case "$4" in
  missing) printf '{"root":"%s/missing","base_root":"%s","session_name":"missing"}\n' "$PWD" "$PWD" ;;
  *) echo "invalid session name" >&2; exit 2 ;;
esac
`,
	} {
		if err := os.WriteFile(path, []byte(contents), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	previous := serviceExecutable
	serviceExecutable = func() (string, error) { return exe, nil }
	t.Cleanup(func() { serviceExecutable = previous })
	for name, want := range map[string]int{"missing": 3, "bad/name": 2} {
		if got := service([]string{"install", "--session", name}); got != want {
			t.Errorf("install --session %q exited %d, want %d", name, got, want)
		}
	}
}
