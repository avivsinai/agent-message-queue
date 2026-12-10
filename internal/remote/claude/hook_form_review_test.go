package claude

import (
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/hookfile"
)

func TestHookFormsDistinguishLegacyUngatedAndMalformedCommands(t *testing.T) {
	programs := map[string]string{
		HookApproval: "permission-hook",
		HookStop:     "stop-hook",
		HookPrompt:   "prompt-hook",
		HookGate:     "gate-hook; fi",
	}
	for kind, program := range programs {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			settings := filepath.Join(home, "settings.json")
			row := hookKinds[kind]
			for _, tc := range []struct {
				name, command, want string
			}{
				{"legacy ungated", row.spec.Marker + "'/opt/amq-remote' claude " + program, HookFormUngated},
				{"malformed", row.spec.Marker + "unbalanced command '", HookFormStale},
			} {
				t.Run(tc.name, func(t *testing.T) {
					entry := hookfile.CommandEntry(hookfile.CommandHook{Command: tc.command, Timeout: 10})
					if _, err := hookfile.Replace(settings, row.spec, entry); err != nil {
						t.Fatal(err)
					}
					form, err := kindForm(home, settings, kind)
					if err != nil || form != tc.want {
						t.Fatalf("form = %q, %v; want %q", form, err, tc.want)
					}
				})
			}
		})
	}
}
