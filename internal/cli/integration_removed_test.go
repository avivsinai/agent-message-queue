package cli

import (
	"strings"
	"testing"
)

// The integration adapters were removed (bead agent-message-queue-32u3.3):
// every invocation, including --help, prints one line on stderr and exits 2.
// External orchestrators emit ordinary AMQ messages directly with `amq send`.
func TestIntegrationCommandsRefuseAsRemoved(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{
			name: "bare group",
			args: nil,
			want: "amq integration was removed. There is no replacement command: emit ordinary AMQ messages with \"amq send\". The CLI exits with code 2.",
		},
		{
			name: "symphony init",
			args: []string{"symphony", "init", "--me", "alice"},
			want: "amq integration symphony was removed. There is no replacement command: remove the \"AMQ MANAGED\" block from WORKFLOW.md and emit ordinary AMQ messages with \"amq send\". The CLI exits with code 2.",
		},
		{
			name: "symphony emit",
			args: []string{"symphony", "emit", "--event", "after_run", "--me", "alice"},
			want: "amq integration symphony was removed. There is no replacement command: remove the \"AMQ MANAGED\" block from WORKFLOW.md and emit ordinary AMQ messages with \"amq send\". The CLI exits with code 2.",
		},
		{
			name: "kanban bridge",
			args: []string{"kanban", "bridge", "--me", "alice"},
			want: "amq integration kanban was removed. There is no replacement command: emit ordinary AMQ messages with \"amq send\". The CLI exits with code 2.",
		},
		{
			name: "unknown subcommand",
			args: []string{"nope"},
			want: "amq integration nope was removed. There is no replacement command: emit ordinary AMQ messages with \"amq send\". The CLI exits with code 2.",
		},
		{
			name: "--help also refuses",
			args: []string{"symphony", "--help"},
			want: "amq integration symphony was removed. There is no replacement command: remove the \"AMQ MANAGED\" block from WORKFLOW.md and emit ordinary AMQ messages with \"amq send\". The CLI exits with code 2.",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, stderr, err := captureEnvOutput(t, func() error {
				return runIntegration(test.args)
			})
			if GetExitCode(err) != ExitUsage {
				t.Fatalf("exit=%d err=%v, want usage (2)", GetExitCode(err), err)
			}
			if !strings.Contains(stderr, test.want) {
				t.Fatalf("stderr = %q, want it to contain %q", stderr, test.want)
			}
		})
	}
}
