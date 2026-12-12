package cli

import "github.com/avivsinai/agent-message-queue/internal/gate"

func warnAboutSecretBody(body string) {
	if gate.ContainsSharedSecrets(body) {
		_ = writeStderr("warning: message body looks like it contains a secret; sending it unchanged\n")
	}
}
