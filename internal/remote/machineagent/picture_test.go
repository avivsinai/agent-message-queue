package machineagent

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestPhoneTextHidesStoredPicturePaths(t *testing.T) {
	const reference = "[image: agents/alice/remote-files/id_0_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png]"
	const body = "Choose one\n\n" + reference
	const legacy = "[image: /private/queue/agents/alice/remote-files/legacy.png]"
	for name, text := range map[string]string{
		"owner question":  askText("A session", format.Header{Kind: format.KindQuestion}, body, nil),
		"mailbox reply":   buzzText(body),
		"prefixed status": buzzText(mailboxStatusText("alice", reference)),
		"legacy question": askText("A session", format.Header{Kind: format.KindQuestion}, legacy, nil),
		"legacy reply":    buzzText(legacy),
		"legacy status":   buzzText(mailboxStatusText("alice", legacy)),
	} {
		t.Run(name, func(t *testing.T) {
			if strings.Contains(text, "agents/alice") || strings.Contains(text, "aaaaaaaa") {
				t.Fatalf("phone text leaked picture evidence: %q", text)
			}
			if !strings.Contains(text, "[picture attached]") {
				t.Fatalf("phone text lost the picture fact: %q", text)
			}
		})
	}
}
