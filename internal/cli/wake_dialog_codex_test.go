//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

func stubCodexHolderExecutable(t *testing.T, holder launch.HolderIdentity, executable string) {
	t.Helper()
	previous := inspectCodexNamingProcess
	t.Cleanup(func() { inspectCodexNamingProcess = previous })
	inspectCodexNamingProcess = func(pid int) wakeProcessInfo {
		process := previous(pid)
		if pid == holder.PID {
			process.ExecutablePath = executable
			process.Executable = filepath.Base(executable)
		}
		return process
	}
}

// The Codex approval guard, happy path. The installed Codex commands run
// under /bin/sh and zsh (Codex runs hooks under the user's $SHELL) with a
// fake binary: with AM_ME the open starts it, and with neither AM_ME nor the
// codex-threads identity store nothing starts. Then the real receiver opens the
// marker from the PermissionRequest Codex 0.163 sent, and the turn's Stop
// removes it.
func TestCodexDialogHookHoldsUntilTheTurnEnds(t *testing.T) {
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	fake := filepath.Join(dir, "amq")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\ntouch \"$RAN\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "root")
	if err := os.MkdirAll(fsq.AgentBase(root, "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	shells := []string{"/bin/sh"}
	if zsh, err := exec.LookPath("zsh"); err == nil {
		shells = append(shells, zsh)
	}
	store := filepath.Join(dir, "codex-threads", "current")
	for _, shell := range shells {
		for _, tc := range []struct {
			name  string
			env   []string
			start bool
		}{
			{"participant", []string{"AM_ME=codex", "AM_ROOT=" + root}, true},
			{"no AM_ME and no store", nil, false},
		} {
			for _, hook := range codexDialogHooks(fake, store) {
				if hook.Event != "PermissionRequest" {
					continue
				}
				_ = os.Remove(ran)
				cmd := exec.Command(shell, "-c", hook.Command)
				cmd.Dir = dir
				cmd.Env = append([]string{"PATH=/usr/bin:/bin", "RAN=" + ran}, tc.env...)
				cmd.Stdin = strings.NewReader(`{"hook_event_name":"PermissionRequest"}`)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%s %s: %v: %s", shell, tc.name, err, out)
				}
				if _, err := os.Stat(ran); (err == nil) != tc.start {
					t.Errorf("%s %s: started amq = %v, want %v", shell, tc.name, err == nil, tc.start)
				}
			}
		}
	}

	clearSendMailboxTestEnv(t)
	setOptionalEnv(t, "CODEX_THREAD_ID", "", false)
	t.Setenv(envMe, "codex")
	t.Setenv(envRoot, root)
	marker := filepath.Join(fsq.AgentBase(root, "codex"), wakeDialogFileName)
	hook := func(verb, input string) {
		t.Helper()
		if err := runWakeDialog([]string{"--harness", "codex", verb}, strings.NewReader(input)); err != nil {
			t.Fatalf("wake dialog %s: %v", verb, err)
		}
	}
	held := func() bool {
		_, err := os.Lstat(marker)
		return err == nil
	}
	hook("open", `{"session_id":"01a165af-5f6d-7270-bb60-671490b46ea1","turn_id":"t-1","hook_event_name":"PermissionRequest",`+
		`"tool_name":"Bash","tool_input":{"command":"touch hello.txt","description":"Allow running touch hello.txt outside the read-only sandbox?"}}`)
	if !held() {
		t.Fatal("PermissionRequest wrote no marker")
	}
	hook("close", `{"session_id":"01a165af-5f6d-7270-bb60-671490b46ea1","turn_id":"t-1","hook_event_name":"Stop"}`)
	if held() {
		t.Fatal("the turn's Stop kept the hold")
	}

	// post-release review v0.113.2 finding S3: the Stop of a daemon turn
	// admitted before this terminal started removed its Startup marker.
	// Only a prompt typed in the launch releases it; this test process
	// stands in for the launch.
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	selfJSON, err := json.Marshal(self)
	if err != nil {
		t.Fatal(err)
	}
	startup := `{"schema":1,"event":"Startup","harness":"codex","kind":"hook_review","cwd":"/work","opened_at":"x","launch":` + string(selfJSON) + `}` + "\n"
	if err := os.WriteFile(marker, []byte(startup), 0o600); err != nil {
		t.Fatal(err)
	}
	hook("close", `{"session_id":"01a165af-5f6d-7270-bb60-671490b46ea1","turn_id":"t-0","hook_event_name":"Stop"}`)
	if !held() {
		t.Fatal("an earlier turn's Stop released the Startup hold")
	}
	hook("close", `{"session_id":"01a165af-5f6d-7270-bb60-671490b46ea1","turn_id":"t-2","hook_event_name":"UserPromptSubmit"}`)
	if held() {
		t.Fatal("the typed prompt kept the Startup hold")
	}
}

// Regression: #1181 review (Codex P1), two rounds. Codex gives a prompt no
// call token. A parallel call A that Codex allowed without asking emits no
// PermissionRequest, and its PostToolUse can carry the same tool and input
// as call B whose prompt still shows; the guard closed on that PostToolUse.
// The installed entries now have no PostToolUse, the receiver ignores one
// from an older entry, and only a turn or session event closes the hold.
func TestCodexDialogHookKeepsTheHoldWhenAnAllowedParallelCallCompletes(t *testing.T) {
	for _, hook := range codexDialogHooks("/opt/amq", "/store") {
		if hook.Event == "PostToolUse" {
			t.Fatal("the Codex guard installs a PostToolUse close")
		}
	}
	root := filepath.Join(t.TempDir(), "root")
	if err := os.MkdirAll(fsq.AgentBase(root, "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	clearSendMailboxTestEnv(t)
	setOptionalEnv(t, "CODEX_THREAD_ID", "", false)
	t.Setenv(envMe, "codex")
	t.Setenv(envRoot, root)
	marker := filepath.Join(fsq.AgentBase(root, "codex"), wakeDialogFileName)
	hook := func(verb, input string) {
		t.Helper()
		if err := runWakeDialog([]string{"--harness", "codex", verb}, strings.NewReader(input)); err != nil {
			t.Fatalf("wake dialog %s: %v", verb, err)
		}
	}
	held := func() bool {
		_, err := os.Lstat(marker)
		return err == nil
	}
	// B asks; A, allowed, runs and completes with the same command.
	hook("open", `{"turn_id":"t-1","hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"make test","description":"Allow make test?"}}`)
	hook("close", `{"turn_id":"t-1","hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"make test"},"tool_use_id":"exec-a"}`)
	if !held() {
		t.Fatal("allowed call A's completion released the hold while B's prompt still showed")
	}
	hook("close", `{"turn_id":"t-1","hook_event_name":"Interrupt"}`)
	if held() {
		t.Fatal("Interrupt kept the hold")
	}
}

// Regression: #1181 review (Codex P2). Doctor said installed when a
// trusted_hash was merely present, and ignored a hook disabled in /hooks;
// Codex runs a hook only when the stored hash equals its hash of the current
// definition and the hook is enabled, and an async open lets the prompt
// show before the marker. The open/close hash vectors are what Codex 0.163.0
// stored after "Trust all". The macOS submit vector uses the same canonical hash.
func TestCodexDialogDoctorRequiresTheCurrentTrustHashAndEnabled(t *testing.T) {
	vectors := map[string]string{
		"PermissionRequest": "sha256:fe78dd4a15b3c1c35b0c628953d4e02449fc377c2408ae7251f777dbf1bcaaf9",
		"SessionStart":      "sha256:8c709b0c37c4279f695f3322bf75d319934805e2e21f9826489c4b1afb309025",
		"SessionEnd":        "sha256:b44de35c2436de60e88f511bbb4bec5107bcb8fb4d2f28b0a151ec70523dd9d2",
		"UserPromptSubmit":  "sha256:64f7f1ac81c7b4b48128cdbe1821773829074054b6d866a58e6260d1a0800e78",
		"Stop":              "sha256:3c28993c804b7956ebe068dcbb7ee0bf54c242f77dc70b058a40b97b54808156",
		"Interrupt":         "sha256:c6eba46087ac266c2635e898a09fae01113beeadc6eb5c258873acfa2e1c604c",
	}
	if runtime.GOOS != "darwin" {
		vectors["UserPromptSubmit"] = "sha256:c361e1751c5d6259bc2d63f8dcc33e9ba2f84258816dd70beabfa1e4b4960d7f"
	}
	vecPath := filepath.Join(t.TempDir(), "hooks.json")
	legacyHooks := codexDialogHooks("/opt/amq/bin/amq", "/home/user/.amq/codex-threads/current")
	for i := range legacyHooks {
		legacyHooks[i].StatusMessage = ""
	}
	if _, err := hookfile.InstallCommandHooksAt(vecPath, legacyHooks); err != nil {
		t.Fatal(err)
	}
	vecEntries, err := readCodexHookEntries(vecPath)
	if err != nil {
		t.Fatal(err)
	}
	for event, want := range vectors {
		if got := vecEntries[event][0].hash(event); got != want {
			t.Errorf("%s trust hash = %s, Codex stored %s", event, got, want)
		}
	}
	// A person's Stop hook: Codex drops the matcher of Stop and keeps statusMessage.
	status := "s"
	if got := (codexHookEntry{matcherSet: true, Matcher: "ignored", Command: "true", Timeout: 7, StatusMessage: &status}).hash("Stop"); got != "sha256:2a979f53236556da2a090ad26b2953c14bb033031c343116b154b104810259be" {
		t.Errorf("foreign Stop hook trust hash = %s", got)
	}

	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	codexRequirementsPath = filepath.Join(home, "no-requirements.toml")
	t.Cleanup(func() { codexRequirementsPath = "/etc/codex/requirements.toml" })
	bin := filepath.Join(home, "amq")
	if err := os.WriteFile(bin, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := codexDialogStore()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(codexHome, "hooks.json")
	hooks := codexDialogHooks(bin, store)
	for i := range hooks {
		if hooks[i].Event == "Interrupt" {
			// Existing installations can still have an unnamed handler.
			hooks[i].StatusMessage = ""
		}
	}
	if _, err := hookfile.InstallCommandHooksAt(path, hooks); err != nil {
		t.Fatal(err)
	}
	entries, err := readCodexHookEntries(path)
	if err != nil {
		t.Fatal(err)
	}
	// The install fixture mixes current entries with an older, unnamed Interrupt.
	for event, handlers := range entries {
		for _, handler := range handlers {
			if event == "Interrupt" {
				if handler.StatusMessage != nil {
					t.Fatalf("legacy Interrupt has a statusMessage: %q", *handler.StatusMessage)
				}
			} else if handler.StatusMessage == nil || *handler.StatusMessage != "AMQ approval guard" {
				t.Fatalf("%s missing the installed label %q", event, "AMQ approval guard")
			}
		}
	}
	writeState := func(hash func(event string) string, disabled string) {
		t.Helper()
		var b strings.Builder
		for event, list := range entries {
			fmt.Fprintf(&b, "[hooks.state.%q]\ntrusted_hash = %q\n", list[0].key(path, event), hash(event))
			if event == disabled {
				b.WriteString("enabled = false\n")
			}
		}
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	current := func(event string) string { return entries[event][0].hash(event) }
	for _, tc := range []struct {
		name     string
		hash     func(string) string
		disabled string
		want     string
	}{
		{"stale hashes", func(string) string { return "sha256:00" }, "", "Stop, UserPromptSubmit, Interrupt, SessionStart, SessionEnd, PermissionRequest"},
		// fqmy: after review only Interrupt retained its previous command hash.
		{"only Interrupt changed", func(event string) string {
			if event == "Interrupt" {
				return "sha256:00"
			}
			return current(event)
		}, "", "Codex skips untrusted hooks for Interrupt;"},
		{"disabled", current, "Stop", "disabled"},
		{"trusted and enabled", current, "", "installed"},
	} {
		writeState(tc.hash, tc.disabled)
		check, ok := checkCodexDialogHook()
		if !ok || !strings.Contains(check.Message, tc.want) || (tc.want == "installed") != (check.Status == "ok") {
			t.Errorf("%s: doctor = %+v, want %q", tc.name, check, tc.want)
		}
	}
	t.Run("trusted legacy prompt close stays enabled", func(t *testing.T) {
		// Review finding: warning on an existing close hook disabled the approval guard.
		legacy := codexDialogHooks(bin, store)
		for i := range legacy {
			if legacy[i].Event == "UserPromptSubmit" {
				legacy[i].Command = codexDialogHookCommand(bin, store, "close")
			}
		}
		if _, err := hookfile.InstallCommandHooksAt(path, legacy); err != nil {
			t.Fatal(err)
		}
		entries, err = readCodexHookEntries(path)
		if err != nil {
			t.Fatal(err)
		}
		writeState(current, "")
		check, ok := checkCodexDialogHook()
		if !ok || check.Status != "ok" || !dialogGuardEnabled("codex") {
			t.Fatalf("trusted legacy prompt close: doctor=%+v ok=%t guard=%t", check, ok, dialogGuardEnabled("codex"))
		}
	})
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	async := strings.Replace(string(raw), `codex open || true","timeout":5`, `codex open || true","timeout":5,"async":true`, 1)
	if async == string(raw) {
		t.Fatal("setup: no PermissionRequest entry to make async")
	}
	if err := os.WriteFile(path, []byte(async), 0o600); err != nil {
		t.Fatal(err)
	}
	// Trust the async definition as it is, so only the async check can refuse it.
	if entries, err = readCodexHookEntries(path); err != nil {
		t.Fatal(err)
	}
	writeState(current, "")
	if check, _ := checkCodexDialogHook(); check.Status == "ok" || !strings.Contains(check.Message, "PermissionRequest") {
		t.Errorf("async open: doctor = %+v, want a stale PermissionRequest", check)
	}
}

// Pre-merge review of fix/wake-holds-0113 (Codex, binding rule 2): any
// UserPromptSubmit cleared any Codex Startup marker, including one adopted
// through the thread identity record and one from another client of the
// thread. Only a prompt hook with its own identity that runs under the
// marker's launch process releases it.
func TestCodexStartupMarkerClosesOnlyForAPromptOfItsLaunch(t *testing.T) {
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	other := exec.Command("sleep", "5")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	elsewhere, err := launch.HolderOf(other.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	prompt := wakeDialogHookInput{Event: "UserPromptSubmit", SessionID: "01a165af-5f6d-7270-bb60-671490b46ea1"}
	for _, tc := range []struct {
		name        string
		launch      launch.HolderIdentity
		ownIdentity bool
		closed      bool
	}{
		{"own identity under the launch", self, true, true},
		{"identity adopted through the thread record", self, false, false},
		{"another process tree", elsewhere, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := secureTempDirForTest(t)
			if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
				t.Fatal(err)
			}
			agentDir, err := openWakeAgentDir(root, "codex")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = agentDir.Close() })
			holder := tc.launch
			raw, err := json.Marshal(wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: "codex", Kind: wakeStartupKindReview, Cwd: "/work", Launch: &holder})
			if err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(fsq.AgentBase(root, "codex"), wakeDialogFileName)
			if err := os.WriteFile(marker, append(raw, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			in := prompt
			in.ownIdentity = tc.ownIdentity
			if err := agentDir.withFD(func(dirfd int) error { return clearTurnDialogMarker(dirfd, agentDir, in) }); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(marker); os.IsNotExist(err) != tc.closed {
				t.Fatalf("marker closed = %v, want %v", os.IsNotExist(err), tc.closed)
			}
		})
	}
}

// W1 review (Pro finding 2): a PermissionRequest from an older daemon turn
// replaced this launch's Codex Startup marker, and that turn's Stop then
// removed it while the startup screen still showed.
func TestCodexTurnOpenKeepsAStartupMarker(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	clearSendMailboxTestEnv(t)
	setOptionalEnv(t, "CODEX_THREAD_ID", "", false)
	t.Setenv(envMe, "codex")
	t.Setenv(envRoot, root)
	marker := filepath.Join(fsq.AgentBase(root, "codex"), wakeDialogFileName)
	startup := `{"schema":1,"event":"Startup","harness":"codex","kind":"hook_review","cwd":"/work","opened_at":"x"}` + "\n"
	if err := os.WriteFile(marker, []byte(startup), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ verb, input string }{
		{"open", `{"session_id":"01a165af-5f6d-7270-bb60-671490b46ea1","turn_id":"t-old","hook_event_name":"PermissionRequest"}`},
		{"close", `{"session_id":"01a165af-5f6d-7270-bb60-671490b46ea1","turn_id":"t-old","hook_event_name":"Stop"}`},
	} {
		if err := runWakeDialog([]string{"--harness", "codex", step.verb}, strings.NewReader(step.input)); err != nil {
			t.Fatal(err)
		}
	}
	if raw, err := os.ReadFile(marker); err != nil || string(raw) != startup {
		t.Fatalf("Startup marker after an older turn's open and Stop = %q, %v", raw, err)
	}
}

// Bead agent-message-queue-x36b.14: an embedded Codex seat started via coop exec
// had no thread binding until a hook observed its live session_id. Both the
// Startup-release receiver (wake dialog --harness codex close) and coop hook
// codex-prompt publish the live thread once per launch when authenticated and
// running under the recorded launch, and refuse unauthenticated or foreign calls.
func TestCodexHooksPublishLiveThreadOncePerLaunch(t *testing.T) {
	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	base := secureTempDirForTest(t)
	if err := runInit([]string{"--root", base, "--agents", "codex"}); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "s1")
	if err := runInit([]string{"--root", root, "--agents", "codex"}); err != nil {
		t.Fatal(err)
	}
	env := buildCoopExecEnvironment(nil, root, "codex", "s1")
	id := harnessidentity.IdentityFromEnv(env)
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ancestors := launch.Ancestors()
	if len(ancestors) < 3 {
		t.Skip("test needs a recorded holder at each proven hook position")
	}
	execHolder := ancestors[1]
	startUnix, err := launch.ProcessStartUnix(execHolder)
	if err != nil {
		t.Fatal(err)
	}
	env, err = withDirectSeatHostOwner(env, root, "codex", wakeOwner{
		PID: execHolder.PID, ProcessStart: execHolder.ProcessStart, BootID: execHolder.BootID,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	clearSendMailboxTestEnv(t)
	setOptionalEnv(t, "CODEX_THREAD_ID", "", false)
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	for k, v := range id.Env() {
		t.Setenv(k, v)
	}
	t.Setenv(envSeatHostOwner, envValue(env, envSeatHostOwner))
	t.Setenv("AMQ_SEAT_STATUS", "1")

	const threadStartup = "019a165a-5f6d-7270-bb60-671490b46ea1"
	const threadPrompt = "019a165a-5f6d-7270-bb60-671490b46ea2"
	const threadRefused = "019a165a-5f6d-7270-bb60-671490b46ea3"

	// 1. Startup-release seam publishes the live thread with marker.Launch proof.
	raw, err := json.Marshal(wakeDialogMarker{
		Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.CodexProvider,
		Kind: wakeStartupKindReview, Cwd: "/work", Launch: &self,
	})
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(fsq.AgentBase(root, "codex"), wakeDialogFileName)
	if err := os.WriteFile(marker, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	inStartup := `{"session_id":"` + threadStartup + `","hook_event_name":"UserPromptSubmit"}`
	if err := runWakeDialog([]string{"--harness", "codex", "close"}, strings.NewReader(inStartup)); err != nil {
		t.Fatal(err)
	}
	got, ok, err := harnessidentity.CodexHolder(id.Root, id.RootID, id.Me)
	if err != nil || !ok || got != threadStartup {
		t.Fatalf("after Startup release: holder=(%q,%v,%v), want %q", got, ok, err, threadStartup)
	}

	// 2. Prompt seam refuses without a recorded Codex exec launch.
	var buf bytes.Buffer
	inRefused := `{"session_id":"` + threadRefused + `","prompt":"hello"}`
	if err := runCoopPromptCodex(strings.NewReader(inRefused), &buf); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := harnessidentity.CodexHolder(id.Root, id.RootID, id.Me); err != nil || !ok || got != threadStartup {
		t.Fatalf("without exec record: holder=(%q,%v,%v), want %q", got, ok, err, threadStartup)
	}

	// 3. Record the Codex exec launch at the hook shell's parent; the prompt
	// seam publishes once for a new thread.
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness: launch.CodexProvider, Holder: execHolder, StartUnix: startUnix,
		Root: id.Root, BaseRoot: id.BaseRoot, Session: id.Session,
		Me: id.Me, RootID: id.RootID, BaseRootID: id.BaseRootID,
	}); err != nil {
		t.Fatal(err)
	}
	inPrompt := `{"session_id":"` + threadPrompt + `","prompt":"hello"}`
	if err := runCoopPromptCodex(strings.NewReader(inPrompt), &buf); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := harnessidentity.CodexHolder(id.Root, id.RootID, id.Me); err != nil || !ok || got != threadPrompt {
		t.Fatalf("after codex-prompt: holder=(%q,%v,%v), want %q", got, ok, err, threadPrompt)
	}
	bindingsBefore, err := harnessidentity.CodexBindings()
	if err != nil {
		t.Fatal(err)
	}
	// Repeat prompt for the same thread must not publish again.
	if err := runCoopPromptCodex(strings.NewReader(inPrompt), &buf); err != nil {
		t.Fatal(err)
	}
	bindingsAfter, err := harnessidentity.CodexBindings()
	if err != nil {
		t.Fatal(err)
	}
	if len(bindingsAfter) != len(bindingsBefore) {
		t.Fatalf("repeat codex-prompt published again: %d -> %d bindings", len(bindingsBefore), len(bindingsAfter))
	}

	// 4. Child/subagent thread (agent_id set) must never repoint the seat's main thread.
	const threadChild = "019a165a-5f6d-7270-bb60-671490b46ea4"
	inChild := `{"session_id":"` + threadChild + `","agent_id":"sub-1","prompt":"child work"}`
	if err := runCoopPromptCodex(strings.NewReader(inChild), &buf); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := harnessidentity.CodexHolder(id.Root, id.RootID, id.Me); err != nil || !ok || got != threadPrompt {
		t.Fatalf("after child thread prompt: holder=(%q,%v,%v), want %q", got, ok, err, threadPrompt)
	}

	// Review finding: PR #2815 review: a nested Codex prompt replaced the main
	// thread record, so the main seat could not return to idle.
	// 5. A nested prompt with the recorded holder at ancestors[2] must not
	// replace the main thread. The main Stop still returns the seat to idle.
	nestedHolder := ancestors[2]
	nestedStartUnix, err := launch.ProcessStartUnix(nestedHolder)
	if err != nil {
		t.Fatal(err)
	}
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness: launch.CodexProvider, Holder: nestedHolder, StartUnix: nestedStartUnix,
		Root: id.Root, BaseRoot: id.BaseRoot, Session: id.Session,
		Me: id.Me, RootID: id.RootID, BaseRootID: id.BaseRootID,
	}); err != nil {
		t.Fatal(err)
	}
	nestedEnv, err := withDirectSeatHostOwner(append([]string(nil), env...), root, "codex", wakeOwner{
		PID: nestedHolder.PID, ProcessStart: nestedHolder.ProcessStart, BootID: nestedHolder.BootID,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(envSeatHostOwner, envValue(nestedEnv, envSeatHostOwner))
	const threadNested = "019a165a-5f6d-7270-bb60-671490b46ea6"
	inNested := `{"session_id":"` + threadNested + `","prompt":"nested"}`
	provider, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stubCodexHolderExecutable(t, nestedHolder, provider)
	if err := runCoopPromptCodex(strings.NewReader(inNested), &buf); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envSeatHostOwner, envValue(env, envSeatHostOwner))
	inMainStop := `{"session_id":"` + threadPrompt + `","hook_event_name":"Stop"}`
	if err := runCoopStopCodex(strings.NewReader(inMainStop), &buf); err != nil {
		t.Fatal(err)
	}
	activity, err := presence.Read(id.Root, id.Me)
	if err != nil || activity.HookActivity == nil || activity.HookActivity.State != "idle" || activity.HookActivity.SessionID != codexSeatStatusFence(threadPrompt) {
		t.Fatalf("main Stop after nested prompt: activity=%+v, err=%v", activity.HookActivity, err)
	}
	if got, ok, err := harnessidentity.CodexHolder(id.Root, id.RootID, id.Me); err != nil || !ok || got != threadPrompt {
		t.Fatalf("after nested thread prompt: holder=(%q,%v,%v), want main thread %q", got, ok, err, threadPrompt)
	}

	// 6. Adopted identity at the Startup seam must never publish (even when
	// the process descends from marker.Launch and adopts a thread record).
	const threadAdopted = "019a165a-5f6d-7270-bb60-671490b46ea5"
	if err := os.WriteFile(marker, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, k := range identityEnvKeys {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	if err := runWakeDialog([]string{"--harness", "codex", "close"}, strings.NewReader(`{"session_id":"`+threadPrompt+`","hook_event_name":"UserPromptSubmit"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("adopted identity released Startup marker: %v", err)
	}
	publishCodexLaunchThread(false, threadAdopted, "", "", &self)
	if got, ok, err := harnessidentity.CodexHolder(id.Root, id.RootID, id.Me); err != nil || !ok || got != threadPrompt {
		t.Fatalf("adopted identity at Startup seam published: holder=(%q,%v,%v), want %q", got, ok, err, threadPrompt)
	}

	// 7. Unauthenticated env (missing AM_ROOT_ID) refuses to publish.
	for k, v := range id.Env() {
		t.Setenv(k, v)
	}
	t.Setenv(envRootID, "")
	if err := runCoopPromptCodex(strings.NewReader(inRefused), &buf); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := harnessidentity.CodexHolder(id.Root, id.RootID, id.Me); err != nil || !ok || got != threadPrompt {
		t.Fatalf("without root token: holder=(%q,%v,%v), want %q", got, ok, err, threadPrompt)
	}

	// 8. An older Node launcher remains valid at ancestors[2]. Its native
	// Codex child runs the hook shell at ancestors[1].
	for k, v := range id.Env() {
		t.Setenv(k, v)
	}
	const threadOlderNode = "019a165a-5f6d-7270-bb60-671490b46ea7"
	inOlderNode := `{"session_id":"` + threadOlderNode + `","prompt":"older Node"}`
	node := filepath.Join(t.TempDir(), "node")
	stubCodexHolderExecutable(t, nestedHolder, node)
	if err := runCoopPromptCodex(strings.NewReader(inOlderNode), &buf); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := harnessidentity.CodexHolder(id.Root, id.RootID, id.Me); err != nil || !ok || got != threadOlderNode {
		t.Fatalf("older Node prompt: holder=(%q,%v,%v), want %q", got, ok, err, threadOlderNode)
	}

	// 9. A distribution that installs Node as nodejs is the same launcher.
	const threadNodejs = "019a165a-5f6d-7270-bb60-671490b46ea8"
	inNodejs := `{"session_id":"` + threadNodejs + `","prompt":"nodejs"}`
	stubCodexHolderExecutable(t, nestedHolder, filepath.Join(t.TempDir(), "nodejs"))
	if err := runCoopPromptCodex(strings.NewReader(inNodejs), &buf); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := harnessidentity.CodexHolder(id.Root, id.RootID, id.Me); err != nil || !ok || got != threadNodejs {
		t.Fatalf("nodejs prompt: holder=(%q,%v,%v), want %q", got, ok, err, threadNodejs)
	}

	// Review finding: PR #2815 review: a Volta launcher (volta-shim) at ancestors[2] lost thread publication
	// 10. Volta keeps its shim above the native Codex child at the same position.
	const threadVolta = "019a165a-5f6d-7270-bb60-671490b46ea9"
	inVolta := `{"session_id":"` + threadVolta + `","prompt":"volta"}`
	stubCodexHolderExecutable(t, nestedHolder, filepath.Join(t.TempDir(), "volta-shim"))
	if err := runCoopPromptCodex(strings.NewReader(inVolta), &buf); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := harnessidentity.CodexHolder(id.Root, id.RootID, id.Me); err != nil || !ok || got != threadVolta {
		t.Fatalf("Volta prompt: holder=(%q,%v,%v), want %q", got, ok, err, threadVolta)
	}
}
