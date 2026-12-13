package cli

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestSendWarnsAboutSecretShapedBody(t *testing.T) {
	root := initializedSendMailboxRoot(t, "alice", "bob")
	secret := testenv.FakeToken("ghp_", 36)
	body := "ordinary first line\ncredential: " + secret
	stdout, stderr, err := captureEnvOutput(t, func() error {
		return Run([]string{"--no-update-check", "send", "--root", root, "--me", "alice", "--to", "bob", "--subject", "secret warning", "--body", body}, "test")
	})
	if err != nil {
		t.Fatalf("send: %v; stdout=%q stderr=%q", err, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, secret) {
		t.Fatalf("send output exposed the matched text: stdout=%q stderr=%q", stdout, stderr)
	}
	const warning = "warning: message body line 2 looks like a token; it is not redacted\n"
	if stderr != warning {
		t.Fatalf("stderr = %q, want %q", stderr, warning)
	}

	drained, drainStderr, err := captureEnvOutput(t, func() error {
		return Run([]string{"--no-update-check", "drain", "--root", root, "--me", "bob", "--include-body"}, "test")
	})
	if err != nil {
		t.Fatalf("drain delivered body: %v; stderr=%q", err, drainStderr)
	}
	if !strings.Contains(drained, body) {
		t.Fatalf("delivered body changed or missing: %q", drained)
	}
}
