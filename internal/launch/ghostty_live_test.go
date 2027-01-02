package launch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

const (
	ghosttyLiveEnv          = "AMQ_GHOSTTY_LIVE"
	ghosttyLiveGitstatusEnv = "AMQ_GHOSTTY_LIVE_GITSTATUS"
)

type ghosttyLiveGitstatusInfo struct {
	PluginPath string
	Dir        string
	Revision   string
}

func resolveGhosttyLiveGitstatus(raw string) (ghosttyLiveGitstatusInfo, error) {
	path := strings.TrimSpace(raw)
	if path == "" {
		return ghosttyLiveGitstatusInfo{}, fmt.Errorf("%s is unset; supply a real gitstatus directory or gitstatus.plugin.zsh path", ghosttyLiveGitstatusEnv)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return ghosttyLiveGitstatusInfo{}, fmt.Errorf("resolve %s: %w", ghosttyLiveGitstatusEnv, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return ghosttyLiveGitstatusInfo{}, fmt.Errorf("stat %s: %w", abs, err)
	}
	pluginPath := abs
	dir := filepath.Dir(abs)
	if info.IsDir() {
		dir = abs
		pluginPath = filepath.Join(abs, "gitstatus.plugin.zsh")
	}
	pluginInfo, err := os.Stat(pluginPath)
	if err != nil {
		return ghosttyLiveGitstatusInfo{}, fmt.Errorf("gitstatus.plugin.zsh not found at %s: %w", pluginPath, err)
	}
	if !pluginInfo.Mode().IsRegular() {
		return ghosttyLiveGitstatusInfo{}, fmt.Errorf("gitstatus plugin %s is not a regular file", pluginPath)
	}
	return ghosttyLiveGitstatusInfo{
		PluginPath: pluginPath,
		Dir:        dir,
		Revision:   readGitstatusRevision(dir),
	}, nil
}

func readGitstatusRevision(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--short", "HEAD").Output(); err == nil {
		if rev := strings.TrimSpace(string(out)); rev != "" {
			return "git:" + rev
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "build.info")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "gitstatus_version=") {
				val := strings.Trim(strings.TrimPrefix(trimmed, "gitstatus_version="), `"'`)
				if val != "" {
					return "version:" + val
				}
			}
		}
	}
	return "unknown"
}

func TestResolveGhosttyLiveGitstatus(t *testing.T) {
	if _, err := resolveGhosttyLiveGitstatus(""); err == nil {
		t.Fatal("empty path succeeded, want error")
	}
	if _, err := resolveGhosttyLiveGitstatus(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing path succeeded, want error")
	}
	dir := t.TempDir()
	plugin := filepath.Join(dir, "gitstatus.plugin.zsh")
	if err := os.WriteFile(plugin, []byte("# stub plugin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "build.info"), []byte("gitstatus_version=\"v1.5.4\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fromDir, err := resolveGhosttyLiveGitstatus(dir)
	if err != nil {
		t.Fatalf("resolve from dir: %v", err)
	}
	if fromDir.PluginPath != plugin || fromDir.Revision != "version:v1.5.4" {
		t.Fatalf("fromDir = %+v", fromDir)
	}
	fromFile, err := resolveGhosttyLiveGitstatus(plugin)
	if err != nil {
		t.Fatalf("resolve from file: %v", err)
	}
	if fromFile.PluginPath != plugin || fromFile.Dir != dir {
		t.Fatalf("fromFile = %+v", fromFile)
	}
}

// Regression test for PR #2083 review finding: cleanup must close only the
// exact window IDs recorded as test-owned and never touch windows a user opens
// concurrently during the proof.
func TestGhosttyLiveCleanupClosesOnlyOwnedWindows(t *testing.T) {
	open := []string{"user-before", "test-owned-1", "user-opened-during-test"}
	var closed []string
	list := func(context.Context) ([]string, error) { return append([]string(nil), open...), nil }
	closeWin := func(_ context.Context, id string) error {
		closed = append(closed, id)
		open = slices.DeleteFunc(open, func(w string) bool { return w == id })
		return nil
	}
	if err := closeOwnedGhosttyWindows(context.Background(), []string{"test-owned-1"}, list, closeWin, 2*time.Second); err != nil {
		t.Fatalf("closeOwnedGhosttyWindows: %v", err)
	}
	if !slices.Equal(closed, []string{"test-owned-1"}) {
		t.Fatalf("closed = %v, want only [test-owned-1]", closed)
	}
	if !slices.Equal(open, []string{"user-before", "user-opened-during-test"}) {
		t.Fatalf("remaining windows = %v, want user windows untouched", open)
	}
}

func closeOwnedGhosttyWindows(ctx context.Context, owned []string, list func(context.Context) ([]string, error), closeWin func(context.Context, string) error, timeout time.Duration) error {
	if len(owned) == 0 {
		return nil
	}
	listed, err := list(ctx)
	if err != nil {
		return fmt.Errorf("cleanup list windows: %w", err)
	}
	var errs []error
	for _, id := range owned {
		if !slices.Contains(listed, id) {
			continue
		}
		if closeErr := closeWin(ctx, id); closeErr != nil {
			errs = append(errs, fmt.Errorf("cleanup close owned window %s: %w", id, closeErr))
		}
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		after, listErr := list(ctx)
		if listErr == nil {
			remaining := false
			for _, id := range owned {
				if slices.Contains(after, id) {
					remaining = true
					break
				}
			}
			if !remaining {
				return errors.Join(errs...)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	after, listErr := list(ctx)
	if listErr != nil {
		errs = append(errs, fmt.Errorf("cleanup verify owned windows closed: %w", listErr))
		return errors.Join(errs...)
	}
	for _, id := range owned {
		if slices.Contains(after, id) {
			errs = append(errs, fmt.Errorf("test-owned Ghostty window %s remained open after cleanup", id))
		}
	}
	return errors.Join(errs...)
}

// TestGhosttyLiveInteractiveShellRecovery proves Ghostty seat replace and seat
// remove against a real interactive login zsh with a test-owned ZDOTDIR and an
// explicitly supplied real gitstatus installation. It opens one disposable
// Ghostty window, leaves account dotfiles and all pre-existing panes untouched,
// and closes only windows it created.
func TestGhosttyLiveInteractiveShellRecovery(t *testing.T) {
	if os.Getenv(ghosttyLiveEnv) != "1" {
		t.Skip("set AMQ_GHOSTTY_LIVE=1 and AMQ_GHOSTTY_LIVE_GITSTATUS=<path> to run the real Ghostty interactive shell proof")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("Ghostty live proof requires macOS (no live-proof claim)")
	}
	if _, err := os.Stat("/bin/zsh"); err != nil {
		t.Skipf("/bin/zsh unavailable: %v (no live-proof claim)", err)
	}
	gitstatus, err := resolveGhosttyLiveGitstatus(os.Getenv(ghosttyLiveGitstatusEnv))
	if err != nil {
		t.Skipf("gitstatus helper unavailable: %v (no live-proof claim)", err)
	}

	probeBackend := NewGhosttyBackend()
	detect := probeBackend.Detect()
	if !detect.Available {
		t.Skipf("Ghostty backend unavailable (%s): %+v (no live-proof claim)", ghosttyProfileVersionRange, detect.Degradations)
	}

	ctx := context.Background()
	if _, err := probeBackend.listWindowIDs(ctx); err != nil {
		t.Skipf("Ghostty AppleScript list-windows unavailable: %v (no live-proof claim)", err)
	}

	var (
		ownedMu      sync.Mutex
		ownedWindows []string
	)
	recordOwnedWindow := func(windowID string) {
		if windowID == "" {
			return
		}
		ownedMu.Lock()
		defer ownedMu.Unlock()
		if !slices.Contains(ownedWindows, windowID) {
			ownedWindows = append(ownedWindows, windowID)
		}
	}
	t.Cleanup(func() {
		ownedMu.Lock()
		toClose := append([]string(nil), ownedWindows...)
		ownedMu.Unlock()
		err := closeOwnedGhosttyWindows(
			context.Background(),
			toClose,
			probeBackend.listWindowIDs,
			func(c context.Context, id string) error {
				return ghosttyLiveCloseWindow(c, id)
			},
			5*time.Second,
		)
		if err != nil {
			t.Error(err)
		}
	})

	zdotdir := t.TempDir()
	readyDir := filepath.Join(zdotdir, "ready")
	if err := os.MkdirAll(readyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(zdotdir, ".zshenv"), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	zshrc := fmt.Sprintf(`PROMPT='%%# '
source %s
gitstatus_stop AMQ_LIVE >/dev/null 2>&1 || true
_amq_gs_started=0
_amq_gs_pid=""
if gitstatus_start -s -1 -u -1 -c -1 -d -1 AMQ_LIVE >/dev/null 2>&1; then
  _amq_gs_started=1
  _amq_gs_pid="${GITSTATUS_DAEMON_PID_AMQ_LIVE:-}"
fi
_amq_tty=$(tty 2>/dev/null | sed 's|/|_|g')
printf 'started=%%s pid=%%s\n' "$_amq_gs_started" "$_amq_gs_pid" > %s/"$_amq_tty"
`, shellSingleQuote(gitstatus.PluginPath), shellSingleQuote(readyDir))
	if err := os.WriteFile(filepath.Join(zdotdir, ".zshrc"), []byte(zshrc), 0o600); err != nil {
		t.Fatal(err)
	}

	// Build the real amq binary so execution tickets and holders run unmodified.
	binDir := t.TempDir()
	amqBin := filepath.Join(binDir, "amq")
	if err := testenv.BuildGoProgram(context.Background(), testenv.GoBuildOptions{
		Output:   amqBin,
		Packages: []string{"../../cmd/amq"},
	}); err != nil {
		t.Fatalf("build amq binary: %v", err)
	}

	projectDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", projectDir).CombinedOutput(); err != nil {
		t.Fatalf("git init scratch project: %v: %s", err, out)
	}
	baseRoot := filepath.Join(projectDir, ".agent-mail")
	if out, err := exec.Command(amqBin, "init", "--root", baseRoot, "--agents", "seat-a,seat-b,seat-c,user").CombinedOutput(); err != nil {
		t.Fatalf("amq init: %v: %s", err, out)
	}
	sessionRootPath := filepath.Join(baseRoot, "proof")
	if out, err := exec.Command(amqBin, "session", "create", "--root", baseRoot, "proof").CombinedOutput(); err != nil {
		t.Fatalf("amq session create: %v: %s", err, out)
	}
	rootSnap, err := fsq.SnapshotDeliveryRoot(sessionRootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(sessionRootPath, rootSnap)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })

	stubDir := t.TempDir()
	stubPath := filepath.Join(binDir, "seat-stub")
	stubScript := fmt.Sprintf(`#!/bin/sh
me="${AM_ME:-unknown}"
printf '%%s\n' "$$" > %s/"$me.pid"
n=0
while [ $n -lt 1500 ] && [ ! -e %s/"$me.exit" ]; do
  sleep 0.1
  n=$((n+1))
done
exit 0
`, shellSingleQuote(stubDir), shellSingleQuote(stubDir))
	if err := os.WriteFile(stubPath, []byte(stubScript), 0o700); err != nil {
		t.Fatal(err)
	}

	backend := NewGhosttyBackend()
	// Wrap only window/split creation so test panes run an isolated /bin/zsh -l
	// with the test-owned ZDOTDIR instead of account dotfiles.
	realRun := backend.run
	backend.run = func(callCtx context.Context, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "new-tab" {
			created, err := ghosttyLiveCreateIsolatedWindow(callCtx, args[1], zdotdir)
			if err != nil {
				return "", err
			}
			if rawID, _, _ := strings.Cut(strings.TrimSpace(created), "|"); rawID != "" {
				if id, idErr := parseGhosttyOpaqueID(rawID); idErr == nil {
					recordOwnedWindow(id)
				}
			}
			windowID, _, termID, _, parseErr := parseGhosttyCreatedWindow(created)
			if parseErr == nil {
				recordOwnedWindow(windowID)
				waitGhosttyLiveGitstatusReady(t, realRun, termID, readyDir, gitstatus)
			}
			return created, nil
		}
		if len(args) > 0 && args[0] == "split" {
			dir := "right"
			if len(args) > 3 {
				dir = args[3]
			}
			termID, err := ghosttyLiveCreateIsolatedSplit(callCtx, args[1], args[2], dir, zdotdir)
			if err != nil {
				return "", err
			}
			waitGhosttyLiveGitstatusReady(t, realRun, termID, readyDir, gitstatus)
			return termID, nil
		}
		return realRun(callCtx, args...)
	}

	cfg := ProjectConfig{
		Schema:         ProjectConfigSchema,
		DefaultSession: "proof",
		Layout:         LayoutIntent{Type: LayoutColumns},
		Agents: []ProjectAgentConfig{
			{Handle: "seat-a", Adapter: ClaudeProvider, Command: []string{stubPath}, ResumePolicy: ResumeFresh},
			{Handle: "seat-b", Adapter: ClaudeProvider, Command: []string{stubPath}, ResumePolicy: ResumeFresh},
			{Handle: "seat-c", Adapter: ClaudeProvider, Command: []string{stubPath}, ResumePolicy: ResumeFresh},
		},
	}
	trustDir := t.TempDir()
	trustStore, err := OpenSessionTrustStore(trustDir, projectDir, "", root.Base())
	if err != nil {
		t.Fatal(err)
	}
	adapters := map[string]HarnessAdapter{ClaudeProvider: NewClaudeAdapter(stubPath)}
	backends := map[string]Backend{LauncherGhostty: backend}

	reconcileRes, err := Reconcile(ReconcileRequest{
		Context:      ctx,
		ProjectRoot:  projectDir,
		Session:      "proof",
		AMQPath:      amqBin,
		Root:         root,
		Config:       cfg,
		Launcher:     LauncherGhostty,
		Adapters:     adapters,
		Backends:     backends,
		TrustStore:   trustStore,
		ConfirmTrust: func(Plan, string) (bool, error) { return true, nil },
	})
	if err != nil || reconcileRes.AggregateCode != 0 {
		t.Fatalf("Reconcile failed: code=%d outcome=%s reason=%s err=%v", reconcileRes.AggregateCode, reconcileRes.Outcome, reconcileRes.Reason, err)
	}

	for _, h := range []string{"seat-a", "seat-b", "seat-c"} {
		waitFileExists(t, filepath.Join(stubDir, h+".pid"), 15*time.Second)
	}

	binding, err := LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	seatBRes, _ := findBoundResource(binding, "seat-b")
	seatBTerm, err := parseGhosttyTerminalResource(seatBRes.OpaqueID)
	if err != nil {
		t.Fatal(err)
	}

	stopStub := func(handle string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(stubDir, handle+".exit"), []byte("stop\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		waitGhosttyPaneIdle(t, realRun, handle, func() string {
			b, err := LoadBinding(root)
			if err != nil {
				t.Fatal(err)
			}
			res, _ := findBoundResource(b, handle)
			id, err := parseGhosttyTerminalResource(res.OpaqueID)
			if err != nil {
				t.Fatal(err)
			}
			return id
		}(), 15*time.Second)
	}

	makeReplaceReq := func(handle string, currentCfg ProjectConfig) SeatReplaceRequest {
		req := SeatReplaceRequest{
			Context:      ctx,
			ProjectRoot:  projectDir,
			Session:      "proof",
			Handle:       handle,
			AMQPath:      amqBin,
			Root:         root,
			Config:       currentCfg,
			Adapters:     adapters,
			Backends:     backends,
			TrustStore:   trustStore,
			HostIdentity: detect.HostIdentity,
			ConfirmTrust: func(Plan, string) (bool, error) { return true, nil },
			CheckSeatRuntime: func(ExecutionTicket, SeatRuntimeState) (string, error) {
				return "", nil
			},
		}
		req.ReloadConfig = func() (ProjectConfig, error) { return currentCfg, nil }
		return req
	}
	makeRemoveReq := func(handle string, withoutCfg ProjectConfig) SeatRemoveRequest {
		return SeatRemoveRequest{
			Context:      ctx,
			ProjectRoot:  projectDir,
			Session:      "proof",
			Handle:       handle,
			Root:         root,
			LoadConfig:   func() (ProjectConfig, error) { return withoutCfg, nil },
			Backends:     backends,
			HostIdentity: detect.HostIdentity,
			CheckSeatRuntime: func(ExecutionTicket, SeatRuntimeState) (string, error) {
				return "", nil
			},
		}
	}
	cfgWithout := func(base ProjectConfig, drop string) ProjectConfig {
		out := base
		out.Agents = make([]ProjectAgentConfig, 0, len(base.Agents))
		for _, a := range base.Agents {
			if a.Handle != drop {
				out.Agents = append(out.Agents, a)
			}
		}
		return out
	}

	// 1. Exit seat-a back to its idle login zsh prompt with real gitstatus helper
	// running, then prove ReplaceSeat succeeds.
	stopStub("seat-a")
	_ = os.Remove(filepath.Join(stubDir, "seat-a.pid"))
	_ = os.Remove(filepath.Join(stubDir, "seat-a.exit"))
	replaced := ReplaceSeat(makeReplaceReq("seat-a", cfg))
	if replaced.ExitCode != 0 || replaced.Outcome != "replaced" {
		t.Fatalf("idle ReplaceSeat with gitstatus failed: %+v", replaced)
	}
	waitFileExists(t, filepath.Join(stubDir, "seat-a.pid"), 15*time.Second)
	stopStub("seat-a")
	binding, err = LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	seatARes, _ := findBoundResource(binding, "seat-a")
	seatATerm, err := parseGhosttyTerminalResource(seatARes.OpaqueID)
	if err != nil {
		t.Fatal(err)
	}

	assertRefusalPreservesAll := func(label, handle, termID string, jobPID int, currentCfg ProjectConfig) {
		t.Helper()
		bindingBefore := readBindingBytes(t, root)
		rep := ReplaceSeat(makeReplaceReq(handle, currentCfg))
		if rep.ExitCode != 6 {
			t.Fatalf("%s: ReplaceSeat exit=%d outcome=%s reason=%s, want 6", label, rep.ExitCode, rep.Outcome, rep.Reason)
		}
		rem := RemoveSeat(makeRemoveReq(handle, cfgWithout(currentCfg, handle)))
		if rem.ExitCode != 6 {
			t.Fatalf("%s: RemoveSeat exit=%d outcome=%s reason=%s, want 6", label, rem.ExitCode, rem.Outcome, rem.Reason)
		}
		if !pidAlive(jobPID) {
			t.Fatalf("%s: job pid %d did not survive refusal", label, jobPID)
		}
		if count, err := realRun(ctx, "terminal-count", termID); err != nil || strings.TrimSpace(count) != "1" {
			t.Fatalf("%s: terminal %s did not survive refusal (count=%q err=%v)", label, termID, count, err)
		}
		if !bytes.Equal(bindingBefore, readBindingBytes(t, root)) {
			t.Fatalf("%s: binding mutated during refusal", label)
		}
	}

	// 2. Attached background job -> exit 6; process, pane, and binding survive.
	bgPIDFile := filepath.Join(stubDir, "bg.pid")
	ghosttyLiveSendCommand(t, realRun, seatATerm, fmt.Sprintf("/bin/sleep 300 & echo $! > %s", shellSingleQuote(bgPIDFile)))
	bgPID := waitPIDFile(t, bgPIDFile, 10*time.Second)
	assertRefusalPreservesAll("background job", "seat-a", seatATerm, bgPID, cfg)
	ghosttyLiveSendCommand(t, realRun, seatATerm, fmt.Sprintf("kill %d 2>/dev/null; wait 2>/dev/null", bgPID))
	waitGhosttyPaneIdle(t, realRun, "seat-a", seatATerm, 10*time.Second)

	// 3. Foreground job -> exit 6; process, pane, and binding survive.
	fgPIDFile := filepath.Join(stubDir, "fg.pid")
	ghosttyLiveSendCommand(t, realRun, seatATerm, fmt.Sprintf("sh -c 'echo $$ > %s; exec /bin/sleep 300'", shellSingleQuote(fgPIDFile)))
	fgPID := waitPIDFile(t, fgPIDFile, 10*time.Second)
	assertRefusalPreservesAll("foreground job", "seat-a", seatATerm, fgPID, cfg)
	if _, err := realRun(ctx, "send-control-c", seatATerm); err != nil {
		t.Fatalf("interrupt foreground job: %v", err)
	}
	waitGhosttyPaneIdle(t, realRun, "seat-a", seatATerm, 10*time.Second)

	// 4. Idle prompt with real gitstatus helper -> RemoveSeat succeeds.
	cfgAfterRemove := cfgWithout(cfg, "seat-a")
	removed := RemoveSeat(makeRemoveReq("seat-a", cfgAfterRemove))
	if removed.ExitCode != 0 || removed.Outcome != "removed" {
		t.Fatalf("idle RemoveSeat with gitstatus failed: %+v", removed)
	}

	// 5. Program that replaced the shell via exec -> exit 6; process, pane, and binding survive.
	stopStub("seat-b")
	execPIDFile := filepath.Join(stubDir, "exec.pid")
	ghosttyLiveSendCommand(t, realRun, seatBTerm, fmt.Sprintf("echo $$ > %s; exec /bin/sleep 300", shellSingleQuote(execPIDFile)))
	execPID := waitPIDFile(t, execPIDFile, 10*time.Second)
	waitGhosttyTTYContains(t, realRun, seatBTerm, "sleep", 10*time.Second)
	assertRefusalPreservesAll("exec replacing shell", "seat-b", seatBTerm, execPID, cfgAfterRemove)
	_ = exec.Command("/bin/kill", strconv.Itoa(execPID)).Run()
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func ghosttyLiveCloseWindow(ctx context.Context, windowID string) error {
	const script = `
on run argv
	set winID to item 1 of argv
	tell application "Ghostty"
		set wins to windows whose id is winID
		if (count of wins) is 0 then error "ghostty window is absent"
		close window (item 1 of wins)
	end tell
end run
`
	out, err := exec.CommandContext(ctx, "osascript", "-e", script, windowID).CombinedOutput()
	if err != nil {
		return fmt.Errorf("close test-owned Ghostty window: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func ghosttyLiveCreateIsolatedWindow(ctx context.Context, cwd, zdotdir string) (string, error) {
	const script = `
on run argv
	set cwd to item 1 of argv
	set zdotdir to item 2 of argv
	tell application "Ghostty"
		set cfg to new surface configuration
		set initial working directory of cfg to cwd
		set command of cfg to "/bin/zsh -l"
		set environment variables of cfg to {"ZDOTDIR=" & zdotdir}
		set win to new window with configuration cfg
		set term to terminal 1 of selected tab of win
		return (id of win) & "|" & (id of selected tab of win) & "|" & (id of term) & "|window"
	end tell
end run
`
	out, err := exec.CommandContext(ctx, "osascript", "-e", script, cwd, zdotdir).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("isolated new-window: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func ghosttyLiveCreateIsolatedSplit(ctx context.Context, targetID, cwd, dir, zdotdir string) (string, error) {
	const script = `
on run argv
	set targetID to item 1 of argv
	set cwd to item 2 of argv
	set dir to item 3 of argv
	set zdotdir to item 4 of argv
	tell application "Ghostty"
		set cfg to new surface configuration
		set initial working directory of cfg to cwd
		set command of cfg to "/bin/zsh -l"
		set environment variables of cfg to {"ZDOTDIR=" & zdotdir}
		set matches to terminals whose id is targetID
		if (count of matches) is not 1 then error "ghostty terminal not unique"
		if dir is "down" then
			set newTerm to split (item 1 of matches) direction down with configuration cfg
		else
			set newTerm to split (item 1 of matches) direction right with configuration cfg
		end if
		return id of newTerm
	end tell
end run
`
	out, err := exec.CommandContext(ctx, "osascript", "-e", script, targetID, cwd, dir, zdotdir).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("isolated split: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func waitGhosttyLiveGitstatusReady(t *testing.T, run func(context.Context, ...string) (string, error), termID, readyDir string, info ghosttyLiveGitstatusInfo) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var tty string
	for time.Now().Before(deadline) {
		raw, err := run(context.Background(), "terminal-tty", termID)
		if err == nil && strings.HasPrefix(strings.TrimSpace(raw), "/dev/") {
			tty = strings.TrimSpace(raw)
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if tty == "" {
		t.Fatalf("terminal %s tty never became readable", termID)
	}
	marker := filepath.Join(readyDir, strings.ReplaceAll(tty, "/", "_"))
	waitFileExists(t, marker, 15*time.Second)
	raw, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSpace(string(raw))
	started := strings.Contains(text, "started=1")
	t.Logf("gitstatus helper on %s (%s): plugin=%s revision=%s started=%t (%s)", termID, tty, info.PluginPath, info.Revision, started, text)
	if !started {
		t.Fatalf("gitstatus helper failed to start on %s (%s): %s", termID, tty, text)
	}
}

func ghosttyLiveSendCommand(t *testing.T, run func(context.Context, ...string) (string, error), termID, cmd string) {
	t.Helper()
	if _, err := run(context.Background(), "input-text", termID, cmd); err != nil {
		t.Fatalf("input-text on %s: %v", termID, err)
	}
	if _, err := run(context.Background(), "send-key-enter", termID); err != nil {
		t.Fatalf("send-key-enter on %s: %v", termID, err)
	}
}

func waitGhosttyPaneIdle(t *testing.T, run func(context.Context, ...string) (string, error), handle, termID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		tty, err := run(context.Background(), "terminal-tty", termID)
		if err != nil {
			lastErr = err
			time.Sleep(150 * time.Millisecond)
			continue
		}
		raw, err := run(context.Background(), "terminal-processes", strings.TrimPrefix(strings.TrimSpace(tty), "/dev/"))
		if err != nil {
			lastErr = err
			time.Sleep(150 * time.Millisecond)
			continue
		}
		if _, err := ghosttyPaneForeground(raw); err == nil {
			t.Logf("pane %s (%s) idle ps:\n%s", handle, termID, strings.TrimSpace(raw))
			return
		} else {
			lastErr = err
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("pane %s (%s) did not reach idle prompt within %s: %v", handle, termID, timeout, lastErr)
}

func waitGhosttyTTYContains(t *testing.T, run func(context.Context, ...string) (string, error), termID, substr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastRaw string
	for time.Now().Before(deadline) {
		tty, err := run(context.Background(), "terminal-tty", termID)
		if err == nil {
			raw, psErr := run(context.Background(), "terminal-processes", strings.TrimPrefix(strings.TrimSpace(tty), "/dev/"))
			if psErr == nil {
				lastRaw = raw
				if strings.Contains(raw, substr) {
					return
				}
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("terminal %s ps never contained %q; last ps:\n%s", termID, substr, lastRaw)
}

func waitFileExists(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

func waitPIDFile(t *testing.T, path string, timeout time.Duration) int {
	t.Helper()
	waitFileExists(t, path, timeout)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid pid in %s: %q (%v)", path, string(raw), err)
	}
	return pid
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	out, err := exec.Command("/bin/ps", "-p", strconv.Itoa(pid), "-o", "pid=").Output()
	return err == nil && strings.TrimSpace(string(out)) == strconv.Itoa(pid)
}

func readBindingBytes(t *testing.T, root *fsq.DeliveryRoot) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root.Base(), bindingDirectory, bindingFilename))
	if err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			t.Fatalf("read binding bytes: %v", err)
		}
		t.Fatal(err)
	}
	return raw
}
