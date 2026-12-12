package cli

import "github.com/avivsinai/agent-message-queue/internal/gate"

func warnAboutSecretBody(body string) {
	if kind, line, ok := gate.FindSharedSecret(body); ok {
		_ = writeStderr("warning: message body line %d looks like a %s; it is not redacted\n", line, kind)
	}
}
