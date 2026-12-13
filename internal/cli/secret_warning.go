package cli

import "github.com/avivsinai/agent-message-queue/internal/gate"

func warnAboutSecretText(text, noun string) {
	if kind, line, ok := gate.FindSharedSecret(text); ok {
		_ = writeStderr("warning: %s line %d looks like a %s; it is not redacted\n", noun, line, kind)
	}
}
