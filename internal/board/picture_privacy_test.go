package board

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestMessageFromEntryHidesPictureEvidenceFromPublicFaces(t *testing.T) {
	const digest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const path = "agents/alice/remote-files/id_0_" + digest + ".png"
	entry := thread.Entry{
		ID: "id", Body: "Choose\n\n[image: " + path + "]",
		Context: map[string]any{
			"task_ref": "t-one",
			"pictures": []any{map[string]any{"ref": path, "sha256": digest}},
		},
	}
	message := MessageFromEntry("base", "/queue", "collab", entry, "evidence")
	data, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, forbidden := range []string{path, digest, "context.pictures"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("public message leaked %q: %s", forbidden, text)
		}
	}
	if !strings.Contains(message.Body, "[picture attached]") || message.Context["task_ref"] != "t-one" {
		t.Fatalf("public message lost safe facts: %#v", message)
	}
	derived := messageFromEvidence("base", message, entry, true)
	derivedJSON, err := json.Marshal(derived)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(derivedJSON), path) || strings.Contains(string(derivedJSON), digest) {
		t.Fatalf("derived public evidence leaked picture data: %s", derivedJSON)
	}
	if _, err := (Store{BaseRoot: "base"}).verifyEntry(message, entry, "base#id"); err != nil {
		t.Fatalf("sanitized message failed evidence verification: %v", err)
	}
}
