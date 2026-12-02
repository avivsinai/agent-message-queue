package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/claudeidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"time"
)

func writeCoopHookFixture(t *testing.T, path string, hooks []hookfile.CommandHook) {
	t.Helper()
	if _, err := hookfile.Edit(path, []byte(`{"hooks":{}}`), func(raw []byte) ([]byte, error) { return raw, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := hookfile.InstallCommandHooksAt(path, hooks); err != nil {
		t.Fatal(err)
	}
}

// Aged or foreign-only files lose mail announcements; these cases pin each
// doctor diagnosis before comparing command bytes, not run-state claims.
func TestDoctorCoopHookChecks(t *testing.T) {
	bin := mustExecutable(t)
	for _, tt := range []struct {
		name, harness, wantStatus string
		prepare                   func(path string, hooks []hookfile.CommandHook)
		want                      []string
		omit                      bool
	}{
		{name: "current Claude", harness: "claude", wantStatus: "ok", prepare: func(path string, hooks []hookfile.CommandHook) {
			writeCoopHookFixture(t, path, hooks)
		}, want: []string{"the co-op hook commands at ", " are the ones this amq installs"}},
		{name: "partial Codex waiter and foreign Stop are stale", harness: "codex", wantStatus: "warn", prepare: func(path string, hooks []hookfile.CommandHook) {
			old := slices.Clone(hooks)
			old[0].Command = strings.Replace(old[0].Command, bin, bin+"-old", 1)
			old[1].Command = strings.Replace(old[1].Command, bin, bin+"-old", 1)
			writeCoopHookFixture(t, path, old[:2])
		}, want: []string{"missing UserPromptSubmit (codex-prompt)", "missing Stop (codex-stop)", "SessionStart (codex-wait) is not the entry this amq installs", "Stop (codex-wait) is not the entry this amq installs", "amq coop install-hooks --harness codex, approve the entries in Codex, then start a new chat"}},
		{name: "foreign hook alone names ambient seat", harness: "claude", wantStatus: "warn", prepare: func(path string, hooks []hookfile.CommandHook) {
			writeCoopHookFixture(t, path, []hookfile.CommandHook{{Event: "SessionStart", Marker: "OTHER_TOOL ", Command: "OTHER_TOOL run other"}})
		}, want: []string{"seat is recorded as a claude seat; ", " holds no co-op hook entry; install: amq coop install-hooks"}},
		{name: "foreign hook alone is quiet without ambient seat", wantStatus: "omit", prepare: func(path string, hooks []hookfile.CommandHook) {
			writeCoopHookFixture(t, path, []hookfile.CommandHook{{Event: "SessionStart", Marker: "OTHER_TOOL ", Command: "OTHER_TOOL run other"}})
		}, omit: true},
		{name: "unreadable file is unknown", harness: "claude", wantStatus: "warn", prepare: func(path string, hooks []hookfile.CommandHook) {
			writeCoopHookFixture(t, path, hooks)
			if err := os.WriteFile(path, []byte("not JSON"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, want: []string{"cannot read ", "; the state of the co-op hooks is unknown"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("AMQ_SETTINGS_LOCK_DIR", filepath.Join(home, ".amq", "locks"))
			path := filepath.Join(home, ".claude", "settings.json")
			hooks := coopHooks(bin, filepath.Join(home, ".amq", "claude-sessions", "sessions"))
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Dir(path))
			if tt.harness == "codex" {
				t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
				path = filepath.Join(home, ".codex", "hooks.json")
				hooks = codexCoopHooks(bin, filepath.Join(home, ".amq", "codex-threads", "threads"))
			}
			tt.prepare(path, hooks)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			identity := ""
			if !tt.omit {
				identity = tt.harness
			}
			check, ok := doctorCoopHookCheck(path, hooks, tt.harness, "seat", identity)
			if ok == tt.omit {
				t.Fatalf("present = %v, want omit %v", ok, tt.omit)
			}
			if !tt.omit && check.Status != tt.wantStatus {
				t.Fatalf("check = %+v, want %q", check, tt.wantStatus)
			}
			if tt.omit {
				return
			}
			for _, want := range tt.want {
				if !strings.Contains(check.Message, want) {
					t.Errorf("message %q lacks %q", check.Message, want)
				}
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != string(before) {
				t.Fatalf("doctor changed file: %v", err)
			}
		})
	}
}

func TestDoctorReportsCoopHooksWithoutWritingPrivateState(t *testing.T) {
	clearSendMailboxTestEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AMQ_SETTINGS_LOCK_DIR", filepath.Join(home, ".amq", "locks"))
	base := filepath.Join(t.TempDir(), "queue")
	root := filepath.Join(base, "work")
	if err := runInit([]string{"--root", root, "--agents", "claude"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envRoot, root)
	t.Setenv(envBaseRoot, base)
	t.Setenv(envSession, "work")
	t.Setenv(envMe, "claude")
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	delivery, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := agentidentity.Publish(delivery, agentidentity.New("claude", "claude", "", time.Now())); err != nil {
		t.Fatal(err)
	}
	if err := delivery.Close(); err != nil {
		t.Fatal(err)
	}
	bin := mustExecutable(t)
	path := filepath.Join(home, ".claude", "settings.json")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Dir(path))
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	writeCoopHookFixture(t, path, coopHooks(bin, claudeidentity.SessionsDir(home)))
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stdout, _, err := captureEnvOutput(t, func() error { return runDoctor([]string{"--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var result doctorResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("doctor output: %v\n%s", err, stdout)
	}
	var names [][]string
	for _, check := range result.Checks {
		if strings.HasSuffix(check.Name, "co-op hooks") {
			names = append(names, []string{check.Name, check.Status, check.Message})
		}
	}
	if len(names) != 1 || names[0][0] != "Claude co-op hooks" || names[0][1] != "ok" || !strings.Contains(names[0][2], "are the ones this amq installs") {
		t.Fatalf("co-op checks = %+v", names)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("settings changed: %v", err)
	}
}
