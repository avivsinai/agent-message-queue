//go:build darwin || linux

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/roster"
)

// Bead agent-message-queue-t97.4 (research 1, Pro finding 7): coop exec
// --me reviewer left no record of the harness, so the handle stayed
// unregistered; the record must come from the common exec boundary, also
// with --no-wake, naming disabled and an unknown binary.
func TestCoopExecRecordsTheHarnessItStarts(t *testing.T) {
	root := filepath.Join(secureTempDirForTest(t), "queue")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pi"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	sentinel := errors.New("exec sentinel")
	oldExec := coopExecProcess
	coopExecProcess = func(string, []string, []string) error { return sentinel }
	t.Cleanup(func() { coopExecProcess = oldExec })

	for _, tc := range []struct{ binary, harness string }{{"sh", "other"}, {"pi", "pi"}} {
		err := runCoopExec([]string{"--root", root, "--me", "reviewer", "--no-wake", "--named=false", "-y", tc.binary})
		if !errors.Is(err, sentinel) {
			t.Fatalf("coop exec %s: %v, want exec sentinel", tc.binary, err)
		}
		rec, err := agentidentity.Read(root, "reviewer")
		if err != nil || rec.Harness != tc.harness || rec.Wrapper != "" {
			t.Fatalf("after coop exec %s: record %+v err=%v, want harness %s", tc.binary, rec, err, tc.harness)
		}
	}
	reg := roster.ClassifyAt(roster.For(root, ""), root, "reviewer")
	if reg.Status != registrationObserved {
		t.Fatalf("reviewer registration = %q, want observed", reg.Status)
	}
}

// A renamed Pi build was published as Other (agent-message-queue-yuef).
func TestCoopExecRunsTheDeclaredAlias(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	userDir := filepath.Join(home, ".amq")
	if err := os.Mkdir(userDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "harnesses.json"), []byte(`{"aliases":{"work-agent":"pi"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "WORK-AGENT.exe")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(secureTempDirForTest(t), "queue")
	sentinel := errors.New("exec sentinel")
	old := coopExecProcess
	var actualPath string
	var actualArgv []string
	coopExecProcess = func(path string, argv, _ []string) error {
		actualPath, actualArgv = path, argv
		return sentinel
	}
	t.Cleanup(func() { coopExecProcess = old })
	_, stderr := captureOutput(t, func() error {
		err := runCoopExec([]string{"--root", root, "--me", "reviewer", "--no-wake", "--named", bin, "--", "--name", "user-selected", "a b"})
		if !errors.Is(err, sentinel) {
			t.Fatalf("exec: %v", err)
		}
		return nil
	})
	record, err := agentidentity.Read(root, "reviewer")
	if err != nil || record.Harness != "pi" || record.UserAlias != "WORK-AGENT.exe" {
		t.Fatalf("alias identity = %+v, err=%v", record, err)
	}
	if actualPath != bin || !slices.Equal(actualArgv, []string{bin, "--name", "user-selected", "a b"}) {
		t.Fatalf("exec path=%q argv=%q", actualPath, actualArgv)
	}
	if strings.Count(stderr, "WORK-AGENT.exe runs as harness pi (user alias)") != 1 {
		t.Fatalf("missing or duplicate alias notice: %q", stderr)
	}
}

func TestCoopExecRefusesAliasLaunchBeforeProvisioning(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", t.TempDir())
	for _, key := range []string{"CODEX_EXEC_SERVER_URL", "OPENAI_FEDERATION_RULE_ID", "OPENAI_IDENTITY_TOKEN_FILE"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	installTrustedCodexDialogHookForTest(t)
	userDir := filepath.Join(home, ".amq")
	if err := os.MkdirAll(userDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "work-agent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(secureTempDirForTest(t), "queue")
	for _, tc := range []struct {
		document, reason string
		code             int
	}{
		{`{"aliases":{"work-agent":"pi","work-agent":"claude"}}`, "duplicate alias", ExitUsage},
		{`{"aliases":{"WORK-Agent.exe":"pi","work-agent":"pi"}}`, "duplicate alias", ExitUsage},
		{`{"aliases":{},"aliases":{}}`, "duplicate key", ExitUsage},
		{`{"aliases":{"PI.exe":"claude"}}`, "reserved", ExitUsage},
		{`{"aliases":{"cursor":"pi"}}`, "reserved", ExitUsage},
		{`{"aliases":{"amq-acp":"pi"}}`, "reserved", ExitUsage},
		{`{"aliases":{"/bin/work-agent":"pi"}}`, "invalid alias basename", ExitUsage},
		{`{"aliases":{"work-agent":"next","next":"pi"}}`, "known harness", ExitUsage},
		{`{"aliases":{"work-agent":"other"}}`, "known harness", ExitUsage},
		{`{"aliases":[]}`, "expected an object", ExitUsage},
		{`{"alias":{}}`, "unknown key", ExitUsage},
		{`{}` + `{}`, "invalid JSON", ExitUsage},
		// Pre-merge review: a shared daemon's hook cannot release a hold bound to the TUI.
		{`{"aliases":{"work-agent":"codex"}}`, "--no-daemon", ExitActionRequired},
	} {
		if err := os.WriteFile(filepath.Join(userDir, "harnesses.json"), []byte(tc.document), 0o600); err != nil {
			t.Fatal(err)
		}
		err := runCoopExec([]string{"--root", root, "--me", "worker", "-y", "--require-wake", bin})
		if GetExitCode(err) != tc.code || !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("%s: got %v, want exit %d containing %q", tc.document, err, tc.code, tc.reason)
		}
		if _, err := os.Stat(root); !os.IsNotExist(err) {
			t.Fatalf("%s: queue created before refusal: %v", tc.document, err)
		}
	}
}

// Review of the identity-harness branch (P1): a managed launch took the
// harness from the ticket's provider executable, which the ticket stores
// symlink-resolved, so a symlinked claude install (a versions/2.1.310
// target) and a pi behind amq-acp (a node_modules cli.js target) were
// recorded as other.
func TestManagedLaunchRecordsTheHarnessOfASymlinkedInstall(t *testing.T) {
	for _, tc := range []struct {
		ticket launch.ExecutionTicket
		want   harness.Invocation
	}{
		{launch.ExecutionTicket{
			Provider:           launch.ClaudeProvider,
			ProviderExecutable: "/home/u/.local/share/claude/versions/2.1.310",
			TargetArgv:         []string{"/home/u/.local/bin/claude"},
		}, harness.Invocation{Harness: harness.Claude}},
		{launch.ExecutionTicket{
			Provider:           launch.ACPProvider,
			ProviderExecutable: "/home/u/.npm/lib/node_modules/pi/dist/cli.js",
			Wrapper:            &launch.Wrapper{Executable: "/opt/amq/amq-acp", Args: []string{"host", "--"}},
			TargetArgv:         []string{"/opt/amq/amq-acp", "host", "--", "/home/u/.npm/bin/pi", "--acp"},
		}, harness.Invocation{Harness: harness.Pi, Wrapper: "amq-acp"}},
	} {
		if got := managedInvocation(tc.ticket); got != tc.want {
			t.Fatalf("provider %s: invocation %+v, want %+v", tc.ticket.Provider, got, tc.want)
		}
	}
}

// PR #1201 review (Codex P2, twice): coop exec took the expected root
// identity from a lookup of the root path, not from the directory it had
// opened and proven, so a root replaced while its mailbox was provisioned
// received identity.json.
func TestCoopExecIdentitySkipsARootReplacedAfterSelection(t *testing.T) {
	root := filepath.Join(secureTempDirForTest(t), "queue")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("exec sentinel")
	oldExec := coopExecProcess
	coopExecProcess = func(string, []string, []string) error { return sentinel }
	t.Cleanup(func() { coopExecProcess = oldExec })
	// The first directory sync is the mailbox creation inside the opened
	// root: swap a queue with that mailbox in at the root path there.
	swapped := false
	fsq.SetPackageSyncDirFaultForTest(func(string) error {
		if swapped {
			return nil
		}
		swapped = true
		if err := os.Rename(root, root+".selected"); err != nil {
			return err
		}
		return fsq.EnsureAgentDirs(root, "reviewer")
	})
	t.Cleanup(func() { fsq.SetPackageSyncDirFaultForTest(nil) })

	err := runCoopExec([]string{"--root", root, "--me", "reviewer", "--no-wake", "--named=false", "-y", "sh"})
	if !errors.Is(err, sentinel) || !swapped {
		t.Fatalf("coop exec: %v (swapped %v), want exec sentinel after the swap", err, swapped)
	}
	if _, err := os.Lstat(filepath.Join(root, "agents", "reviewer", "identity.json")); !os.IsNotExist(err) {
		t.Fatalf("identity.json in the replacement root: %v", err)
	}
}
