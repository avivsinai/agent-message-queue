package board

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestPictureEvidenceVerifiesAndPublicFacesRedact(t *testing.T) {
	const digest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const path = "agents/alice/remote-files/id_0_" + digest + ".png"
	entry := thread.Entry{
		ID: "id", From: "alice", To: []string{"user"}, Kind: format.KindQuestion,
		Created: time.Now().UTC().Format(time.RFC3339Nano), Body: "[image: " + path + "]",
		Context: map[string]any{
			"task_ref": "t-one",
			"pictures": []any{map[string]any{"ref": path, "sha256": digest}},
		},
	}
	message := MessageFromEntry("base", "/queue", "collab", entry, "evidence")
	if message.Body != entry.Body || message.Context["pictures"] == nil {
		t.Fatal("evidence projection changed the main-shaped row")
	}
	if _, err := (Store{BaseRoot: "base"}).verifyEntry(message, entry, "base#id"); err != nil {
		t.Fatalf("main-shaped row failed evidence verification: %v", err)
	}
	snapshot := teamEvidenceFixture(t, "evidence", entry)
	model := snapshot.Project(DefaultConfig(), time.Now(), "test")
	ctx := context.Background()
	if err := snapshot.ViewContext(ctx).FillModel(ctx, &model, true); err != nil {
		t.Fatal(err)
	}
	var text, html bytes.Buffer
	if err := WriteText(&text, model); err != nil {
		t.Fatal(err)
	}
	if err := WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	jsonFace, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	for name, face := range map[string]string{"text": text.String(), "html": html.String(), "json": string(jsonFace)} {
		t.Run(name, func(t *testing.T) {
			for _, forbidden := range []string{path, digest, `"pictures"`} {
				if strings.Contains(face, forbidden) {
					t.Fatalf("public face leaked %q", forbidden)
				}
			}
		})
	}
}
