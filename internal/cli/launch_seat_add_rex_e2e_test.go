//go:build !windows

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const seatAddFakeRexPython = `#!/usr/bin/env python3
import json, os, pty, subprocess, sys

STATE = os.environ["AMQ_TEST_REX_STATE"]
PIDS = os.environ["AMQ_TEST_REX_PIDS"]
LOG = os.environ["AMQ_TEST_REX_LOG"]
CREATOR = "com.superlogical.terminal"
PREFIX = "019c5a10-75d8-7eef-8db7-"
INSTANCE = PREFIX + "eeeeeeeeeeee"
SESSION = "session:" + PREFIX + "000000000001"
WINDOW = "window:" + PREFIX + "000000000001"
LAUNCHER = "block:" + PREFIX + "000000000001"

def emit(value):
    print(json.dumps(value))

def load():
    if not os.path.exists(STATE):
        return {"seq": 1, "sessions": [{"id": SESSION, "windows": [{"id": WINDOW, "label": "existing", "panes": [{"id": LAUNCHER, "label": "shell", "creator": CREATOR, "command": [], "cwd": "", "pid": 0}]}]}]}
    with open(STATE) as f:
        return json.load(f)

def save(state):
    with open(STATE, "w") as f:
        json.dump(state, f)

def next_id(state, kind):
    state["seq"] += 1
    return kind + ":" + PREFIX + "%012x" % state["seq"]

def spawn(command, cwd, block_id):
    env = os.environ.copy()
    env["REX_BLOCK"] = block_id
    with open(LOG, "a") as out:
        proc = subprocess.Popen([__file__, "--pty-run", json.dumps(command), cwd], stdout=out, stderr=out, env=env)
    with open(PIDS, "a") as f:
        f.write(str(proc.pid) + "\n")
    return proc.pid

def add_layout(state, window, node):
    if "split" in node and node["split"] is not None:
        split = node["split"]
        add_layout(state, window, split["before"])
        add_layout(state, window, split["after"])
        return
    block = node["block"]
    options = block["options"]
    pane = {"id": next_id(state, "block"), "label": block.get("label", ""), "creator": CREATOR,
            "command": options.get("command", []), "cwd": options.get("cwd", ""), "pid": 0}
    if pane["command"]:
        pane["pid"] = spawn(pane["command"], pane["cwd"], pane["id"])
    window["panes"].append(pane)

def session(state, sid):
    return next((s for s in state["sessions"] if s["id"] == sid), None)

def block_json(p):
    return {"block_id": p["id"], "label": p["label"], "creator_name": p["creator"], "flavor": p["creator"] + ".shell"}

def inventory(state):
    reads = []
    for s in state["sessions"]:
        windows, listed = [], []
        for w in s["windows"]:
            blocks = [block_json(p) for p in w["panes"]]
            listed.extend(blocks)
            windows.append({"window_id": w["id"], "label": w["label"], "layers": [{"kind": "tiled", "blocks": blocks}]})
        reads.append({"blocks": listed, "view": {"session_id": s["id"], "label": "existing", "revision": 1, "windows": windows}})
    return {"instance_id": INSTANCE, "host_id": PREFIX + "4057000000a1", "api_revision": 24, "sessions": reads}

def guarded(state, call):
    if call["instance"] != INSTANCE:
        return {"instance_id": INSTANCE, "refused": "generation"}
    s = session(state, call["session"])
    if s is None:
        return {"instance_id": INSTANCE, "error": "session.attach: session not found"}
    method, params = call["method"], call["params"]
    if params.get("session_id") != call["session"]:
        return {"instance_id": INSTANCE, "error": "session identity mismatch"}
    if method == "session.new_window":
        window = {"id": next_id(state, "window"), "label": params["window_label"], "panes": []}
        add_layout(state, window, params["layout"])
        s["windows"].append(window)
        save(state)
        return {"instance_id": INSTANCE, "result": {"window_id": window["id"], "block_ids": [p["id"] for p in window["panes"]], "revision": 2}}
    if method == "session.new_split":
        anchor = params["anchor_id"]
        window = next((w for w in s["windows"] if any(p["id"] == anchor for p in w["panes"])), None)
        if window is None:
            return {"instance_id": INSTANCE, "error": "session.new_split: block not found"}
        before = len(window["panes"])
        add_layout(state, window, params["layout"])
        save(state)
        return {"instance_id": INSTANCE, "result": {"anchor_id": anchor, "block_ids": [p["id"] for p in window["panes"][before:]], "revision": 3}}
    if method == "session.focus_block":
        return {"instance_id": INSTANCE, "result": {}}
    return {"instance_id": INSTANCE, "error": "unsupported fake method " + method}

def join(state, call):
    if call["instance"] != INSTANCE:
        return {"instance_id": INSTANCE, "refused": "generation"}
    s = session(state, call["session"])
    if s is None:
        return {"instance_id": INSTANCE, "error": "session.attach: session not found"}
    window = next((w for w in s["windows"] if w["id"] == call["window"]), None)
    if window is None:
        return {"instance_id": INSTANCE, "refused": "inventory"}
    if not call.get("shared", False) and {p["id"] for p in window["panes"]} != set(call["siblings"]):
        return {"instance_id": INSTANCE, "refused": "inventory"}
    split = call["split"]
    if split.get("session_id") != call["session"]:
        return {"instance_id": INSTANCE, "refused": "inventory"}
    if not any(p["id"] == split["anchor_id"] for p in window["panes"]):
        return {"instance_id": INSTANCE, "refused": "inventory"}
    before = len(window["panes"])
    add_layout(state, window, split["layout"])
    save(state)
    return {"instance_id": INSTANCE, "result": {"anchor_id": split["anchor_id"], "block_ids": [p["id"] for p in window["panes"][before:]], "revision": 3}}

def processes(state, args):
    s = session(state, args["session"])
    if s is None:
        return {"instance_id": INSTANCE, "error": "session.attach: session not found"}
    panes = {p["id"]: p for w in s["windows"] for p in w["panes"]}
    rows = []
    for bid in args["blocks"]:
        if bid not in panes:
            return {"instance_id": INSTANCE, "error": "process: block not found"}
        pid = panes[bid]["pid"]
        row = {"block_id": bid, "exited": False, "idle": False, "pids": [pid] if pid else []}
        if pid:
            row["child_pid"] = pid
        rows.append(row)
    return {"instance_id": INSTANCE, "panes": rows}

def pty_run(command, cwd):
    pid, fd = pty.fork()
    if pid == 0:
        if cwd:
            os.chdir(cwd)
        os.execvp(command[0], command)
    while True:
        try:
            data = os.read(fd, 4096)
            if not data:
                break
            os.write(sys.stdout.fileno(), data)
        except OSError:
            break

def main():
    if len(sys.argv) > 1 and sys.argv[1] == "--pty-run":
        pty_run(json.loads(sys.argv[2]), sys.argv[3])
        return
    args = sys.argv[1:]
    while args and args[0] == "--autostart=false":
        args = args[1:]
    while args and args[0] == "--timeout":
        args = args[2:]
    if args == ["whoami", "--json"]:
        emit({"instance_id": INSTANCE, "api_revision": 24, "rex_version": "0.1.0-preview.25", "session_id": SESSION, "window_id": WINDOW, "block_id": LAUNCHER})
        return
    if len(args) != 6 or args[0] != "do" or args[1] != "-e" or args[3] != "--args":
        sys.exit("unknown fake rex call: " + repr(args))
    payload = sys.stdin.read()
    with open(LOG + ".calls", "a") as log:
        log.write(repr(args) + " " + payload + "\n")
    request = json.loads(payload) if payload else {}
    state = load()
    if "method" in request:
        emit(guarded(state, request))
    elif "split" in request:
        emit(join(state, request))
    elif "blocks" in request:
        emit(processes(state, request))
    else:
        emit(inventory(state))

if __name__ == "__main__":
    main()
`

func writeSeatAddFakeRex(t *testing.T, binDir string) string {
	t.Helper()
	path := filepath.Join(binDir, "rex")
	if err := os.WriteFile(path, []byte(seatAddFakeRexPython), 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(binDir, "rex-processes")
}

// Rex coverage exercises join deltas and REX_BLOCK assignment through the real hook handlers.
func TestLaunchSeatAddRealRexDirectAndRoleHooks(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the Rex launcher requires macOS")
	}
	if testing.Short() {
		t.Skip("builds and executes the real amq binary")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required for the fake Rex CLI")
	}
	repo, err := cliTestRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	amqBinary := filepath.Join(binDir, "amq")
	buildTestAMQ(t, repo, amqBinary)
	processes := writeSeatAddFakeRex(t, binDir)
	t.Cleanup(func() { stopSeatAddFakeTerminalProcesses(t, processes) })
	project := t.TempDir()
	providerLog := filepath.Join(t.TempDir(), "provider.log")
	provider := fmt.Sprintf(`#!/bin/sh
set -eu
if [ "${1-}" = --version ]; then echo '1.0.0 (Claude Code)'; exit 0; fi
if [ "${1-}" = --help ]; then echo '--session-id <uuid> --resume [value]'; exit 0; fi
session_id=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = --session-id ]; then session_id="$2"; shift 2; continue; fi
  shift
done
printf '%%s %%s\n' "$AM_ME" "$session_id" >> %s
printf '{"session_id":"%%s","hook_event_name":"SessionStart","source":"startup"}' "$session_id" | %s --no-update-check coop hook session-start >> %s 2>&1
printf '{"session_id":"%%s","hook_event_name":"UserPromptSubmit","prompt":"work"}' "$session_id" | /bin/sh -c '%s --no-update-check coop hook seat-status --host-pid "$PPID" >> %s 2>&1'
/bin/sleep 60 &
child=$!
trap 'kill "$child" 2>/dev/null || true' TERM INT
wait "$child"
`, shellQuoteArg(providerLog), shellQuoteArg(amqBinary), shellQuoteArg(providerLog), shellQuoteArg(amqBinary), shellQuoteArg(providerLog))
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(provider), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"osascript", "cmux"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\nexit 97\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	guardSeatAddHostExecutables(t, binDir)
	if err := os.MkdirAll(filepath.Join(project, ".amq", "roles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".amq", "roles", "reviewer.json"), []byte(`{"schema":1,"command":["claude","--model","role-model"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	config := launch.ProjectConfig{Schema: launch.ProjectConfigSchema, DefaultSession: "collab", Layout: launch.LayoutIntent{Type: launch.LayoutColumns}, Agents: []launch.ProjectAgentConfig{{Handle: "claude", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: launch.ResumeEnabled}}}
	data, err := launch.MarshalProjectConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
		t.Fatal(err)
	}
	local, err := launch.MarshalLocalConfig(launch.LocalConfig{Schema: launch.LocalConfigSchema, LauncherPreference: []string{launch.LauncherRex, launch.LauncherCommands}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupLocalConfigPath), local, 0o600); err != nil {
		t.Fatal(err)
	}
	baseRoot := filepath.Join(project, defaultCoopRoot)
	sessionRoot := filepath.Join(baseRoot, "collab")
	for _, rootPath := range []string{baseRoot, sessionRoot} {
		if err := fsq.EnsureRootDirs(rootPath); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rootPath, "meta", "config.json"), []byte(`{"version":1,"agents":["claude"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := fsq.EnsureAgentDirs(sessionRoot, "claude"); err != nil {
		t.Fatal(err)
	}
	xdgState := t.TempDir()
	env := append(seatAddIsolatedEnv(os.Environ()),
		"HOME="+t.TempDir(), "XDG_STATE_HOME="+xdgState,
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"TERM_PROGRAM=rex", "REX_BLOCK=block:019c5a10-75d8-7eef-8db7-000000000001", "REX_BIN_DIR="+binDir,
		"AMQ_TEST_REX_STATE="+filepath.Join(binDir, "state.json"), "AMQ_TEST_REX_PIDS="+processes, "AMQ_TEST_REX_LOG="+filepath.Join(binDir, "dispatch.log"), "AMQ_NO_UPDATE_CHECK=1")
	preview, previewErr, previewRunErr := runRealAMQStreams(t, amqBinary, project, env, "launch", "--launcher", "rex", "--dry-run", "--json")
	var initial struct {
		Digest string `json:"semantic_digest"`
	}
	if err := json.Unmarshal(preview, &initial); err != nil || initial.Digest == "" {
		t.Fatalf("initial dry-run = %s, stderr=%s, error=%v, decode=%v", preview, previewErr, previewRunErr, err)
	}
	store, err := launch.OpenSessionTrustStore(filepath.Join(xdgState, "amq"), project, "", sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Replace(launch.TrustRecord{SemanticDigest: initial.Digest}); err != nil {
		t.Fatal(err)
	}
	first := runRealAMQ(t, amqBinary, project, env, "launch", "--launcher", "rex", "--json")
	var launched launch.ReconcileResult
	if err := json.Unmarshal(first, &launched); err != nil || launched.AggregateCode != 0 || launched.Backend != launch.LauncherRex {
		t.Fatalf("initial launch = %s, decode=%v", first, err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	waitForSeatAddConversation(t, root, "claude")

	for _, tc := range []struct{ handle, kind string }{{handle: "worker", kind: "--adapter"}, {handle: "reviewer", kind: "--role"}} {
		t.Run(tc.kind, func(t *testing.T) {
			args := []string{"launch", "seat", "add", "--session", "collab", "--handle", tc.handle, tc.kind}
			if tc.kind == "--adapter" {
				args = append(args, "claude")
			} else {
				args = append(args, "reviewer")
			}
			trustSeatAddDryRun(t, amqBinary, project, sessionRoot, xdgState, env, args...)
			output, stderr, runErr := runRealAMQStreams(t, amqBinary, project, env, append(args, "--json")...)
			if runErr != nil {
				state, _ := os.ReadFile(filepath.Join(binDir, "state.json"))
				dispatch, _ := os.ReadFile(filepath.Join(binDir, "dispatch.log"))
				calls, _ := os.ReadFile(filepath.Join(binDir, "dispatch.log.calls"))
				t.Fatalf("seat add error=%v, stdout=%s, stderr=%s, state=%s, dispatch=%s, calls=%s", runErr, output, stderr, state, dispatch, calls)
			}
			var result launchSeatAddResult
			if err := json.Unmarshal(output, &result); err != nil || result.ExitCode != 0 || !result.DeclarationWritten {
				t.Fatalf("seat add = %s, decode=%v", output, err)
			}
			waitForSeatAddHookEvidence(t, sessionRoot, tc.handle, providerLog)
		})
	}
	testSeatAddRexBindingWrittenRetry(t, amqBinary, project, sessionRoot, xdgState, env, root, providerLog)
}

// Review finding (PR #2770 maintainer review): the printed retry repeated the old generation and could not clear the journal.
func testSeatAddRexBindingWrittenRetry(t *testing.T, amqBinary, project, sessionRoot, xdgState string, env []string, root *fsq.DeliveryRoot, providerLog string) {
	t.Helper()
	binding, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"launch", "seat", "add", "--session", "collab", "--handle", "crashworker", "--adapter", "claude", "--if-generation", binding.EffectiveGeneration()}
	trustSeatAddDryRun(t, amqBinary, project, sessionRoot, xdgState, env, args...)
	t.Chdir(project)
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			t.Setenv(key, value)
		}
	}
	for _, key := range []string{envRoot, envBaseRoot, envRootID, envBaseRootID, envSession, envGlobalRoot, envMe} {
		previous, present := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if present {
				_ = os.Setenv(key, previous)
			}
		})
	}
	previousBackends, previousAdapters := launchBackends, launchAdapters
	previousPath, previousTerminal := launchAMQPath, launchIsTerminal
	previousHostIdentity := launchHostIdentity
	t.Cleanup(func() {
		launchBackends, launchAdapters = previousBackends, previousAdapters
		launchAMQPath, launchIsTerminal = previousPath, previousTerminal
		launchHostIdentity = previousHostIdentity
		seatAddReconcileCrashHook = nil
	})
	launchBackends = func() map[string]launch.Backend {
		return map[string]launch.Backend{launch.LauncherRex: launch.NewRexBackend("rex")}
	}
	launchAdapters = defaultLaunchAdapters
	launchAMQPath = func() string { return amqBinary }
	launchIsTerminal = func() bool { return false }
	launchHostIdentity = launch.RequestHostIdentity
	seatAddReconcileCrashHook = func(stage string) error {
		if stage == "binding_written" {
			return errors.New("injected crash after binding write")
		}
		return nil
	}
	first, firstErr := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "crashworker", adapter: "claude", generation: binding.EffectiveGeneration(), json: true})
	if firstErr == nil || !first.DeclarationWritten || first.RetryCommand == "" || strings.Contains(first.RetryCommand, "--if-generation") {
		t.Fatalf("binding crash = %+v, error=%v", first, firstErr)
	}
	journal, err := launch.LoadJournal(root)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Fields(first.RetryCommand)
	if len(parts) < 3 || parts[0] != "amq" || parts[1] != "launch" {
		t.Fatalf("invalid retry command %q", first.RetryCommand)
	}
	seatAddReconcileCrashHook = nil
	output, stderr, retryErr := captureEnvOutput(t, func() error { return runLaunch(parts[2:]) })
	var retry launchSeatAddResult
	if err := json.Unmarshal([]byte(output), &retry); err != nil || retryErr != nil || retry.ExitCode != 0 || retry.Generation != journal.LaunchNonce {
		t.Fatalf("printed retry = %s, stderr=%s, error=%v, result=%+v, decode=%v", output, stderr, retryErr, retry, err)
	}
	if _, err := launch.LoadJournal(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal remains after printed retry: %v", err)
	}
	waitForSeatAddHookEvidence(t, sessionRoot, "crashworker", providerLog)
}
