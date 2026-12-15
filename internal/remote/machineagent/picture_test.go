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
	const inline = "Before [image: /private/queue/agents/alice/remote-files/legacy.png] after"
	const native = `[image: C:\private\queue\agents\alice\remote-files\legacy.png]`
	for name, text := range map[string]string{
		"owner question":  askText("A session", format.Header{Kind: format.KindQuestion}, body, nil),
		"mailbox reply":   buzzText(body),
		"prefixed status": buzzText(mailboxStatusText("alice", reference)),
		"legacy question": askText("A session", format.Header{Kind: format.KindQuestion}, legacy, nil),
		"legacy reply":    buzzText(legacy),
		"legacy status":   buzzText(mailboxStatusText("alice", legacy)),
		"inline question": askText("A session", format.Header{Kind: format.KindQuestion}, inline, nil),
		"inline reply":    buzzText(inline),
		"native question": askText("A session", format.Header{Kind: format.KindQuestion}, native, nil),
		"native reply":    buzzText(native),
	} {
		t.Run(name, func(t *testing.T) {
			if strings.Contains(text, "agents/alice") || strings.Contains(text, `agents\alice`) || strings.Contains(text, "aaaaaaaa") || strings.Contains(text, "legacy.png") {
				t.Fatalf("phone text leaked picture evidence: %q", text)
			}
			if !strings.Contains(text, "[picture attached]") {
				t.Fatalf("phone text lost the picture fact: %q", text)
			}
		})
	}
	for _, body := range []string{
		"[image: a cat on a mat] is the caption",
		"Use the form [image: <path>] in your body.",
	} {
		if text := askText("A session", format.Header{Kind: format.KindQuestion}, body, nil); !strings.Contains(text, body) {
			t.Fatalf("ordinary phone question changed: %q", text)
		}
		if text := buzzText(body); text != body {
			t.Fatalf("ordinary phone reply changed: %q", text)
		}
	}
}
