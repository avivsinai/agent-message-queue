package picture

import (
	"strings"
	"testing"
)

func TestNativeAbsoluteAdmissionMatchesStoredReferences(t *testing.T) {
	for _, body := range []string{
		`[image: C:\queue\agents\alice\remote-files\legacy.png]`,
		`[image: C:/queue/agents/alice/remote-files/legacy.png]`,
		`[image: C:\queue\agents/alice\remote-files\legacy.png]`,
		`[image: \\server\queue\agents\alice\remote-files\legacy.png]`,
		`[image: \/server\queue\agents\alice\remote-files\legacy.png]`,
		`[image: \queue\agents\alice\remote-files\legacy.png]`,
	} {
		t.Run(body, func(t *testing.T) {
			strict := References(body)
			stored := DisplayReferences(body)
			if len(strict) != 1 || len(stored) != 1 {
				t.Fatalf("strict/stored reference counts = %d/%d", len(strict), len(stored))
			}
			if !strict[0].Absolute || strict[0].Name != stored[0].Name || strict[0].Absolute != stored[0].Absolute {
				t.Fatalf("strict/stored native references = %#v / %#v", strict[0], stored[0])
			}
			if err := Authorize("agent", body, 0); err == nil {
				t.Fatal("native absolute reference bypassed recipient admission")
			}
			if text := RedactBody(body); strings.Contains(text, "legacy.png") || !strings.Contains(text, "[picture attached]") {
				t.Fatalf("native absolute redaction = %q", text)
			}
		})
	}
}
