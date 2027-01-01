package cli

import (
	"strings"
	"testing"
)

func TestPrintUsageRegistry(t *testing.T) {
	output := captureRegistryStdout(t, func() error {
		return printUsageRegistry()
	})

	if !strings.Contains(output, "Commands:") {
		t.Fatalf("printUsageRegistry output missing Commands section:\n%s", output)
	}
	for _, part := range []string{"Messages", "Seats", "Team work", "Several computers", "docs/architecture.md"} {
		if !strings.Contains(output, part) {
			t.Fatalf("printUsageRegistry output missing product context %q:\n%s", part, output)
		}
	}
	if !strings.Contains(output, "swarm        Claude Code Agent Teams integration") {
		t.Fatalf("printUsageRegistry output missing swarm command:\n%s", output)
	}
	if !strings.Contains(output, "session") || !strings.Contains(output, "Create, list, remove, and restore named AMQ sessions") {
		t.Fatalf("printUsageRegistry output missing session command:\n%s", output)
	}
	if !strings.Contains(output, "Exit codes:") {
		t.Fatalf("printUsageRegistry output missing Exit codes section:\n%s", output)
	}
	if !strings.Contains(output, "6  Action required") {
		t.Fatalf("printUsageRegistry output missing exit code 6:\n%s", output)
	}
}

func TestHelpPointsToOwningDocs(t *testing.T) {
	tests := []struct {
		name string
		run  func() error
		want string
	}{
		{name: "launch", run: func() error { return runLaunch([]string{"--help"}) }, want: "docs/launch-api.md"},
		{name: "coop", run: func() error { return runCoop([]string{"--help"}) }, want: "COOP.md"},
		{name: "wake", run: func() error { newWakeStartFlags().usage(); return nil }, want: "docs/wake-operations.md"},
		{name: "gate", run: func() error { return runGate([]string{"--help"}) }, want: "docs/one-way-actions.md"},
		{name: "permissions", run: func() error { return runPermissions([]string{"--help"}) }, want: "docs/permission-learning.md"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output, _, err := captureEnvOutput(t, test.run)
			if err != nil {
				t.Fatalf("help: %v", err)
			}
			if !strings.Contains(output, test.want) {
				t.Fatalf("%s help does not name %s:\n%s", test.name, test.want, output)
			}
		})
	}
}

func captureRegistryStdout(t *testing.T, fn func() error) string {
	t.Helper()

	output, err := captureEnvStdout(t, fn)

	if err != nil {
		t.Fatalf("captured function error: %v", err)
	}
	return output
}
