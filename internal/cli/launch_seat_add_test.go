//go:build darwin || linux

package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func prepareSeatAddCLI(t *testing.T) (string, string) {
	t.Helper()
	project, _ := launchCLIFixture(t, "collab")
	backend := &rebootFixtureBackend{inspect: launch.InspectPresent}
	launchBackends = func() map[string]launch.Backend {
		return map[string]launch.Backend{launch.LauncherTMux: backend}
	}
	prepareRebootSession(t, project, "collab", "current")
	return project, filepath.Join(project, setupConfigPath)
}

func TestLaunchSeatAddNonInteractiveTrustWritesNothing(t *testing.T) {
	project, declaration := prepareSeatAddCLI(t)
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "add", "--session", "collab", "--handle", "worker", "--adapter", "claude", "--json"})
	})
	if GetExitCode(runErr) != ExitActionRequired {
		t.Fatalf("error = %v (%d), output=%s", runErr, GetExitCode(runErr), stdout)
	}
	var result struct {
		Reason  string `json:"reason"`
		Remedy  string `json:"remedy"`
		Written bool   `json:"declaration_written"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("decode %s: %v", stdout, err)
	}
	if result.Reason != "untrusted_config_digest" || result.Written || !bytes.Contains([]byte(result.Remedy), []byte("launch API")) {
		t.Fatalf("result = %+v", result)
	}
	after, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("non-interactive trust refusal changed the declaration")
	}
	if _, err := os.Stat(filepath.Join(project, defaultCoopRoot, "collab", "agents", "worker")); !os.IsNotExist(err) {
		t.Fatalf("trust refusal provisioned worker mailbox: %v", err)
	}
}

func TestLaunchSeatAddDryRunShowsDigestWithoutWriting(t *testing.T) {
	project, declaration := prepareSeatAddCLI(t)
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "add", "--session", "collab", "--handle", "worker", "--adapter", "claude", "--dry-run", "--json"})
	})
	if err != nil {
		t.Fatalf("seat add dry-run: %v; output=%s", err, stdout)
	}
	var result struct {
		Outcome            string `json:"outcome"`
		DeclarationDigest  string `json:"declaration_digest"`
		DeclarationWritten bool   `json:"declaration_written"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("decode %s: %v", stdout, err)
	}
	if result.Outcome != "preview" || result.DeclarationDigest == "" || result.DeclarationWritten {
		t.Fatalf("result = %+v, want digest-only preview", result)
	}
	after, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("dry-run changed declaration:\n%s", after)
	}
	if _, err := os.Stat(filepath.Join(project, defaultCoopRoot, "collab", "agents", "worker")); !os.IsNotExist(err) {
		t.Fatalf("dry-run provisioned worker mailbox: %v", err)
	}
}

func TestLaunchSeatAddRetryKeepsOneDeclarationAfterLaunchFailure(t *testing.T) {
	_, declaration := prepareSeatAddCLI(t)
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(bytes.NewBufferString("y\n")) }
	options := launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"}
	var first launchSeatAddResult
	_, _, runErr := captureEnvOutput(t, func() error {
		var err error
		first, err = executeLaunchSeatAdd(options)
		return err
	})
	if runErr == nil && first.ExitCode == 0 {
		t.Fatalf("fake backend unexpectedly joined the seat: %+v", first)
	}
	if first.ExitCode == 0 || first.Reason == "untrusted_config_digest" {
		t.Fatalf("first result = %+v, want a post-trust launch failure", first)
	}
	if !first.DeclarationWritten || first.RetryCommand == "" {
		t.Fatalf("first result = %+v, want written declaration and retry; error=%v", first, runErr)
	}
	written, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(written, []byte(`"handle": "worker"`)) != 1 {
		t.Fatalf("worker declaration count is not one:\n%s", written)
	}
	var second launchSeatAddResult
	_, _, _ = captureEnvOutput(t, func() error {
		var err error
		second, err = executeLaunchSeatAdd(options)
		return err
	})
	if second.DeclarationWritten {
		t.Fatal("retry rewrote the existing declaration")
	}
	after, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(after, []byte(`"handle": "worker"`)) != 1 || string(after) != string(written) {
		t.Fatalf("retry duplicated or changed declaration:\n%s", after)
	}
}
