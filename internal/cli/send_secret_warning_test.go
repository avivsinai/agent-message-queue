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
	secretBody := "ordinary first line\ncredential: " + secret
	const warning = "warning: message body line 2 looks like a token; it is not redacted\n"
	ordinaryCode := "authorization := ...\ntoken = %q\npassword: see vault\napi_key=${API_KEY}"

	for _, tc := range []struct {
		name        string
		command     string
		body        string
		source      string
		wantWarning bool
	}{
		{name: "send literal", command: "send", body: secretBody, wantWarning: true},
		{name: "send file", command: "send", body: secretBody, source: "file", wantWarning: true},
		{name: "send stdin", command: "send", body: secretBody, source: "stdin", wantWarning: true},
		{name: "send ordinary code and prose", command: "send", body: ordinaryCode},
		{name: "reply literal", command: "reply", body: secretBody, wantWarning: true},
		{name: "reply file", command: "reply", body: secretBody, source: "file", wantWarning: true},
		{name: "reply ordinary", command: "reply", body: "ordinary status"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := initializedSendMailboxRoot(t, "alice", "bob")
			args := []string{"--root", root, "--me", "alice", "--body", tc.body}
			if tc.source == "file" {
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

			if tc.source == "stdin" {
				oldStdin := os.Stdin
				r, w, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				if _, err := w.WriteString(tc.body); err != nil {
					t.Fatal(err)
				}
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				os.Stdin = r
				defer func() {
					os.Stdin = oldStdin
					_ = r.Close()
				}()
				args[len(args)-1] = "-"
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
			wantStderr := ""
			if tc.wantWarning {
				wantStderr = warning
			}
			if stderr != wantStderr {
				t.Fatalf("%s stderr = %q, want %q", tc.command, stderr, wantStderr)
			}

			if tc.wantWarning {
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
