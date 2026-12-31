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

func captureRegistryStdout(t *testing.T, fn func() error) string {
	t.Helper()

	output, err := captureEnvStdout(t, fn)

	if err != nil {
		t.Fatalf("captured function error: %v", err)
	}
	return output
}
