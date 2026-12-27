//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestCoopExecHonorsDeclaredDefaultSessionSelectorFree(t *testing.T) {
	base := initCoopProjectForTest(t, "alice")
	clearCoopSessionPinForTest(t)
	writeProjectLaunchJSON(t, "dev")

	env, stderr, err := captureCoopExecStderr(t, []string{"--no-wake", "--me", "alice", "sh"})
	if err != nil {
		t.Fatalf("coop exec: %v", err)
	}
	wantRoot := filepath.Join(base, "dev")
	if got := envValue(env, envRoot); !sameTreeIdentity(got, wantRoot) {
		t.Fatalf("AM_ROOT = %q, want declared session %q", got, wantRoot)
	}
	if got := envValue(env, envSession); got != "dev" {
		t.Fatalf("AM_SESSION = %q, want dev", got)
	}
	requireDeprecationWarningCount(t, stderr, 1)
	if _, statErr := os.Stat(filepath.Join(wantRoot, "agents", "alice", "inbox", "new")); statErr != nil {
		t.Fatalf("declared session was not created: %v", statErr)
	}
}

// Review of agent-message-queue-lo9s: the .amqrc of a launched team selects its
// session folder. Coop exec made a session below it, and after the end of the
// team that folder kept the project from every later team.
func TestCoopExecFromProjectThatSelectsItsSession(t *testing.T) {
	base := initCoopProjectForTest(t, "alice")
	clearCoopSessionPinForTest(t)
	writeProjectLaunchJSON(t, "dev")
	selected, err := json.Marshal(map[string]string{"root": filepath.Join(base, "dev")})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(".amqrc", selected, 0o600); err != nil {
		t.Fatal(err)
	}
	for session, selector := range map[string][]string{"dev": nil, "other": {"--session", "other"}} {
		env, _, err := captureCoopExecStderr(t, append(selector, "--no-wake", "--me", "alice", "sh"))
		if err != nil {
			t.Fatalf("coop exec: %v", err)
		}
		if got := envValue(env, envRoot); !sameTreeIdentity(got, filepath.Join(base, session)) {
			t.Fatalf("AM_ROOT = %q, want session %s below %q", got, session, base)
		}
	}
}

func TestCoopExecNoWakeReplacesInheritedSeatHostOwner(t *testing.T) {
	initCoopProjectForTest(t, "alice")
	clearCoopSessionPinForTest(t)
	t.Setenv(envSeatHostOwner, "bogus-inherited-owner")
	env, _, err := captureCoopExecStderr(t, []string{"--no-wake", "--me", "alice", "sh"})
	if err != nil {
		t.Fatalf("coop exec: %v", err)
	}
	var encoded []string
	for _, entry := range env {
		if strings.HasPrefix(entry, envSeatHostOwner+"=") {
			encoded = append(encoded, strings.TrimPrefix(entry, envSeatHostOwner+"="))
		}
	}
	if len(encoded) != 1 {
		t.Fatalf("owner entries = %d, env=%v", len(encoded), env)
	}
	var record seatHostOwner
	if err := json.Unmarshal([]byte(encoded[0]), &record); err != nil {
		t.Fatal(err)
	}
	wantHolder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if record.Handle != "alice" || !sameTreeIdentity(record.Root, envValue(env, envRoot)) || record.Holder != wantHolder {
		t.Fatalf("owner record = %+v, AM_ROOT=%q, want holder=%+v", record, envValue(env, envRoot), wantHolder)
	}
}

func writeProjectLaunchJSON(t *testing.T, defaultSession string) {
	t.Helper()
	if err := os.MkdirAll(".amq", 0o700); err != nil {
		t.Fatalf("mkdir .amq: %v", err)
	}
	body, err := launch.MarshalProjectConfig(launch.ProjectConfig{
		Schema:         launch.ProjectConfigSchema,
		DefaultSession: defaultSession,
		Agents: []launch.ProjectAgentConfig{{
			Handle:       "claude",
			Adapter:      "claude",
			Command:      []string{"claude"},
			ResumePolicy: launch.ResumeEnabled,
		}},
		Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
	})
	if err != nil {
		t.Fatalf("marshal launch.json: %v", err)
	}
	if err := os.WriteFile(setupConfigPath, body, 0o600); err != nil {
		t.Fatalf("write launch.json: %v", err)
	}
}

func captureCoopExecStderr(t *testing.T, args []string) ([]string, string, error) {
	t.Helper()
	sentinel := errors.New("exec sentinel")
	var execEnv []string
	oldExec := coopExecProcess
	coopExecProcess = func(_ string, _ []string, env []string) error {
		execEnv = append([]string(nil), env...)
		return sentinel
	}
	t.Cleanup(func() { coopExecProcess = oldExec })

	_, stderr, err := captureEnvOutput(t, func() error {
		return runCoopExec(args)
	})
	if !errors.Is(err, sentinel) {
		return execEnv, stderr, err
	}
	return execEnv, stderr, nil
}

func requireDeprecationWarningCount(t *testing.T, stderr string, want int) {
	t.Helper()
	got := strings.Count(stderr, coopExecCreationDeprecated)
	if got != want {
		t.Fatalf("deprecation warning count = %d, want %d\nstderr:\n%s", got, want, stderr)
	}
	if want == 0 {
		return
	}
	if strings.Contains(coopExecCreationDeprecated, "\n") {
		t.Fatal("deprecation warning constant must be a single line")
	}
}
