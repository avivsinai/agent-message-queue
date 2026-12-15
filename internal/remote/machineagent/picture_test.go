package machineagent

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestPhoneTextHidesStoredPicturePaths(t *testing.T) {
	const body = "Choose one\n\n[image: agents/alice/remote-files/id_0_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png]"
	for name, text := range map[string]string{
		"owner question": askText("A session", format.Header{Kind: format.KindQuestion}, body, nil),
		"mailbox reply":  buzzText(body),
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
