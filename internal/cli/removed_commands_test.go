package cli

import (
	"strings"
	"testing"
)

func TestRemovedCommandsRefuseWithExit2AndReplacement(t *testing.T) {
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{
			name: "integration bare group",
			args: []string{"integration"},
			want: `amq integration was removed. There is no replacement command: emit ordinary AMQ messages with "amq send". The CLI exits with code 2.`,
		},
		{
			name: "integration symphony init",
			args: []string{"integration", "symphony", "init", "--me", "alice"},
			want: `amq integration symphony was removed. There is no replacement command: remove the "AMQ MANAGED" block from WORKFLOW.md and emit ordinary AMQ messages with "amq send". The CLI exits with code 2.`,
		},
		{
			name: "integration symphony --help",
			args: []string{"integration", "symphony", "--help"},
			want: `amq integration symphony was removed. There is no replacement command: remove the "AMQ MANAGED" block from WORKFLOW.md and emit ordinary AMQ messages with "amq send". The CLI exits with code 2.`,
		},
		{
			name: "integration kanban bridge",
			args: []string{"integration", "kanban", "bridge", "--me", "alice"},
			want: `amq integration kanban was removed. There is no replacement command: emit ordinary AMQ messages with "amq send". The CLI exits with code 2.`,
		},
		{
			name: "integration unknown subcommand gets bare group message",
			args: []string{"integration", "nope"},
			want: `amq integration was removed. There is no replacement command: emit ordinary AMQ messages with "amq send". The CLI exits with code 2.`,
		},
		{
			name: "zap bare",
			args: []string{"zap"},
			want: `amq zap was removed. Run "amq-zap" directly instead. The CLI exits with code 2.`,
		},
		{
			name: "zap subcommand with leading global flag",
			args: []string{"--no-update-check", "zap", "status"},
			want: `amq zap was removed. Run "amq-zap" directly instead. The CLI exits with code 2.`,
		},
		{
			name: "zap --help",
			args: []string{"zap", "--help"},
			want: `amq zap was removed. Run "amq-zap" directly instead. The CLI exits with code 2.`,
		},
		{
			name: "help zap",
			args: []string{"help", "zap"},
			want: `amq zap was removed. Run "amq-zap" directly instead. The CLI exits with code 2.`,
		},
		{
			name: "help integration symphony",
			args: []string{"help", "integration", "symphony"},
			want: `amq integration symphony was removed. There is no replacement command: remove the "AMQ MANAGED" block from WORKFLOW.md and emit ordinary AMQ messages with "amq send". The CLI exits with code 2.`,
		},
		{
			name: "doctor --migrate-home",
			args: []string{"doctor", "--migrate-home", "--dry-run"},
			want: removedDoctorMigrateHomeMessage,
		},
		{
			name: "watch",
			args: []string{"watch", "--me", "alice"},
			want: `amq watch was removed. Run "amq monitor --peek" instead. The CLI exits with code 2.`,
		},
		{
			name: "watch --help",
			args: []string{"watch", "--help"},
			want: `amq watch was removed. Run "amq monitor --peek" instead. The CLI exits with code 2.`,
		},
		{
			name: "help watch",
			args: []string{"help", "watch"},
			want: `amq watch was removed. Run "amq monitor --peek" instead. The CLI exits with code 2.`,
		},
		{
			name: "session resume",
			args: []string{"session", "resume", "feature-x"},
			want: `amq session resume was removed. Run "amq launch --session <name> --resume-only" instead. The CLI exits with code 2.`,
		},
		{
			name: "session resume --help",
			args: []string{"session", "resume", "--help"},
			want: `amq session resume was removed. Run "amq launch --session <name> --resume-only" instead. The CLI exits with code 2.`,
		},
		{
			name: "help session resume",
			args: []string{"help", "session", "resume"},
			want: `amq session resume was removed. Run "amq launch --session <name> --resume-only" instead. The CLI exits with code 2.`,
		},
		{
			name: "peer bare",
			args: []string{"peer"},
			want: `amq peer was removed. Run "amq-bridge peer add --root <dir> --from-line <line> ..." for a pairing line, or "amq-bridge peer pair --root <dir> --dial <host> ..." to dial a host. The CLI exits with code 2.`,
		},
		{
			name: "peer pair",
			args: []string{"peer", "pair", "--dial", "box"},
			want: `amq peer pair was removed. Run "amq-bridge peer add --root <dir> --from-line <line> ..." for a pairing line, or "amq-bridge peer pair --root <dir> --dial <host> ..." to dial a host. The CLI exits with code 2.`,
		},
		{
			name: "peer pair --help",
			args: []string{"peer", "pair", "--help"},
			want: `amq peer pair was removed. Run "amq-bridge peer add --root <dir> --from-line <line> ..." for a pairing line, or "amq-bridge peer pair --root <dir> --dial <host> ..." to dial a host. The CLI exits with code 2.`,
		},
		{
			name: "help peer pair",
			args: []string{"help", "peer", "pair"},
			want: `amq peer pair was removed. Run "amq-bridge peer add --root <dir> --from-line <line> ..." for a pairing line, or "amq-bridge peer pair --root <dir> --dial <host> ..." to dial a host. The CLI exits with code 2.`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := Run(test.args, "test")
			if GetExitCode(err) != ExitUsage {
				t.Fatalf("exit=%d err=%v, want usage (2)", GetExitCode(err), err)
			}
			if err.Error() != test.want {
				t.Fatalf("error = %q, want %q", err.Error(), test.want)
			}
		})
	}
}

func TestRegistryExposesLaunchAndThreadSettleChildren(t *testing.T) {
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	for _, tc := range []struct {
		path []string
		want string
	}{
		{path: []string{"help", "launch", "close"}, want: "amq launch close"},
		{path: []string{"help", "launch", "resume"}, want: "amq launch resume"},
		{path: []string{"help", "launch", "seat"}, want: "amq launch seat"},
		{path: []string{"help", "launch", "seat", "add"}, want: "amq launch seat add"},
		{path: []string{"help", "thread", "settle"}, want: "amq thread settle"},
	} {
		t.Run(strings.Join(tc.path, "_"), func(t *testing.T) {
			stdout, stderr, err := captureEnvOutput(t, func() error {
				return Run(tc.path, "test")
			})
			out := stdout + stderr
			if err != nil {
				t.Fatalf("Run(%v) error = %v", tc.path, err)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("Run(%v) output missing %q:\n%s", tc.path, tc.want, out)
			}
		})
	}
	completion, err := captureEnvStdout(t, func() error {
		return runCompletion([]string{"bash"})
	})
	if err != nil {
		t.Fatalf("runCompletion(bash) error = %v", err)
	}
	for _, group := range []string{"launch)", "thread)"} {
		if !strings.Contains(completion, group) {
			t.Fatalf("bash completion missing %q", group)
		}
	}
	// Only the top-level list counts: amq owner watch is a subcommand.
	_, commands, ok := strings.Cut(completion, `local commands="`)
	commands, _, _ = strings.Cut(commands, `"`)
	if !ok {
		t.Fatal("bash completion has no top-level command list")
	}
	for _, removed := range []string{"zap", "watch", "peer"} {
		if strings.Contains(" "+commands+" ", " "+removed+" ") {
			t.Fatalf("bash completion still lists removed command %q", removed)
		}
	}
}
