package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestSendAndReplyWarnAboutSecretShapedBody(t *testing.T) {
	secret := testenv.FakeToken("ghp_", 36)
	const warning = "warning: message body looks like it contains a secret; sending it unchanged\n"

	for _, tc := range []struct {
		name     string
		command  string
		body     string
		fromFile bool
	}{
		{name: "send literal", command: "send", body: "credential: " + secret},
		{name: "send file", command: "send", body: "credential: " + secret, fromFile: true},
		{name: "send ordinary", command: "send", body: "ordinary status"},
		{name: "reply literal", command: "reply", body: "credential: " + secret},
		{name: "reply ordinary", command: "reply", body: "ordinary status"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := initializedSendMailboxRoot(t, "alice", "bob")
			args := []string{"--root", root, "--me", "alice", "--body", tc.body}
			if tc.fromFile {
				bodyPath := filepath.Join(t.TempDir(), "body.md")
				if err := os.WriteFile(bodyPath, []byte(tc.body), 0o600); err != nil {
					t.Fatal(err)
				}
				args[len(args)-1] = "@" + bodyPath
			}

			if tc.command == "send" {
				args = append(args, "--to", "bob", "--subject", "secret warning")
			} else {
				stdout, stderr, err := captureEnvOutput(t, func() error {
					return Run([]string{"--no-update-check", "send", "--root", root, "--me", "bob", "--to", "alice", "--subject", "opener", "--body", "please reply"}, "test")
				})
				if err != nil {
					t.Fatalf("send opener: %v; stdout=%q stderr=%q", err, stdout, stderr)
				}
				id := strings.TrimSpace(strings.TrimPrefix(stdout, "Sent "))
				id = strings.SplitN(id, " ", 2)[0]
				args = append(args, "--id", id)
			}

			stdout, stderr, err := captureEnvOutput(t, func() error {
				return Run(append([]string{"--no-update-check", tc.command}, args...), "test")
			})
			if err != nil {
				t.Fatalf("%s: %v; stdout=%q stderr=%q", tc.command, err, stdout, stderr)
			}
			if strings.Contains(stdout+stderr, secret) {
				t.Fatalf("%s output exposed the matched text: stdout=%q stderr=%q", tc.command, stdout, stderr)
			}
			wantWarning := strings.Contains(tc.body, secret)
			if got := stderr == warning; got != wantWarning {
				t.Fatalf("%s stderr = %q, want warning %v", tc.command, stderr, wantWarning)
			}

			if wantWarning {
				drained, drainStderr, err := captureEnvOutput(t, func() error {
					return Run([]string{"--no-update-check", "drain", "--root", root, "--me", "bob", "--include-body"}, "test")
				})
				if err != nil {
					t.Fatalf("drain delivered body: %v; stderr=%q", err, drainStderr)
				}
				if !strings.Contains(drained, tc.body) {
					t.Fatalf("delivered body changed or missing: %q", drained)
				}
			}
		})
	}
}
