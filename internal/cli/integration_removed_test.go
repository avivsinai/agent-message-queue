package cli

import "testing"

// The integration adapters were removed (bead agent-message-queue-32u3.3):
// every invocation returns one usage error with the full ruled sentence and
// exit 2. External orchestrators emit ordinary AMQ messages with `amq send`.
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
			name: "unknown subcommand gets the bare-group sentence",
			args: []string{"nope"},
			want: "amq integration was removed. There is no replacement command: emit ordinary AMQ messages with \"amq send\". The CLI exits with code 2.",
		},
		{
			name: "--help also refuses",
			args: []string{"symphony", "--help"},
			want: "amq integration symphony was removed. There is no replacement command: remove the \"AMQ MANAGED\" block from WORKFLOW.md and emit ordinary AMQ messages with \"amq send\". The CLI exits with code 2.",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := runIntegration(test.args)
			if GetExitCode(err) != ExitUsage {
				t.Fatalf("exit=%d err=%v, want usage (2)", GetExitCode(err), err)
			}
			if err.Error() != test.want {
				t.Fatalf("error = %q, want %q", err.Error(), test.want)
			}
		})
	}
}
