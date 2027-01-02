//go:build darwin

package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func writeSeatAddFakeGhostty(t *testing.T, binDir string) string {
	t.Helper()
	terminals := filepath.Join(binDir, "terminals")
	pids := filepath.Join(binDir, "process-groups")
	dispatchLog := filepath.Join(binDir, "dispatch.log")
	newTabLog := filepath.Join(binDir, "new-tab.log")
	script := fmt.Sprintf(`#!/bin/sh
last=""
for arg in "$@"; do last="$arg"; done
case "$*" in
  *" app-running") printf 'true\n'; exit 0 ;;
  *" app-version") printf 'true 1.3.1\n'; exit 0 ;;
  *app-generation*) printf 'generation\n'; exit 0 ;;
  *"to launch"*) exit 0 ;;
  *"repeat with w in windows"*) printf 'window\n'; exit 0 ;;
  *"repeat with t in terminals"*) cat %s 2>/dev/null || true; exit 0 ;;
  *"return count of (terminals whose id"*) grep -i -c "$last" %s 2>/dev/null || printf '0\n'; exit 0 ;;
  *"return tty of item 1 of matches"*) printf '/dev/ttys005\n'; exit 0 ;;
  *"set newTab to new tab in win with configuration cfg"*)
    printf 'new-tab\n' >> %s
    printf 'AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA' > %s
    printf 'window|tab|AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA|tab\n'; exit 0 ;;
  *"set newTerm to split"*)
    count=$(awk -F, '{print NF}' %s)
    case "$count" in
      1) id='BBBBBBBB-BBBB-4BBB-8BBB-BBBBBBBBBBBB' ;;
      2) id='CCCCCCCC-CCCC-4CCC-8CCC-CCCCCCCCCCCC' ;;
      *) id='DDDDDDDD-DDDD-4DDD-8DDD-DDDDDDDDDDDD' ;;
    esac
    printf ',%%s' "$id" >> %s
    printf '%%s\n' "$id"; exit 0 ;;
  *"input text payload"*)
    /usr/bin/script -q /dev/null /bin/sh -c "$last" >> %s 2>&1 &
    printf '%%s\n' "$!" >> %s
    printf 'ok\n'; exit 0 ;;
  *'send key "enter"'*|*"equalize_splits"*|*"name override"*|*"focus (item 1 of matches)"*) printf 'ok\n'; exit 0 ;;
  *) printf 'unknown fake ghostty call: %%s\n' "$*" >&2; exit 1 ;;
esac
`, shellQuoteArg(terminals), shellQuoteArg(terminals), shellQuoteArg(newTabLog), shellQuoteArg(terminals), shellQuoteArg(terminals), shellQuoteArg(terminals), shellQuoteArg(dispatchLog), shellQuoteArg(pids))
	path := filepath.Join(binDir, "osascript")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return pids
}

// Ghostty coverage exercises terminal-only join evidence and pseudo-terminal dispatch through real hooks.
func TestLaunchSeatAddRealGhosttyDirectAndRoleHooks(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the real amq binary")
	}
	binDir := t.TempDir()
	amqBinary := filepath.Join(binDir, "amq")
	if err := os.Link(sharedTestAMQ(t), amqBinary); err != nil {
		t.Fatal(err)
	}
	processGroups := writeSeatAddFakeGhostty(t, binDir)
	t.Cleanup(func() { stopSeatAddFakeTerminalProcesses(t, processGroups) })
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
	for _, name := range []string{"cmux", "rex"} {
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
	local, err := launch.MarshalLocalConfig(launch.LocalConfig{Schema: launch.LocalConfigSchema, LauncherPreference: []string{launch.LauncherGhostty, launch.LauncherCommands}})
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
	env := append(seatAddIsolatedEnv(os.Environ()), "HOME="+t.TempDir(), "XDG_STATE_HOME="+xdgState, "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"), "AMQ_NO_UPDATE_CHECK=1")
	preview, previewErr, previewRunErr := runRealAMQStreams(t, amqBinary, project, env, "launch", "--launcher", "ghostty", "--dry-run", "--json")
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
	first := runRealAMQ(t, amqBinary, project, env, "launch", "--launcher", "ghostty", "--json")
	var launched launch.ReconcileResult
	if err := json.Unmarshal(first, &launched); err != nil || launched.AggregateCode != 0 || launched.Backend != launch.LauncherGhostty {
		t.Fatalf("initial launch = %s, decode=%v", first, err)
	}
	newTabCalls, err := os.ReadFile(filepath.Join(binDir, "new-tab.log"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(newTabCalls), "new-tab\n"); got != 1 {
		t.Fatalf("new tab calls = %d, want 1; log=%q", got, newTabCalls)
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
			output := runRealAMQ(t, amqBinary, project, env, append(args, "--json")...)
			var result launchSeatAddResult
			if err := json.Unmarshal(output, &result); err != nil || result.ExitCode != 0 || !result.DeclarationWritten {
				t.Fatalf("seat add = %s, decode=%v", output, err)
			}
			waitForSeatAddHookEvidence(t, sessionRoot, tc.handle, providerLog)
		})
	}
}
