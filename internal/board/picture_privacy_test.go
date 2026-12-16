package board

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestFillInboxRedactsBeforeShortening(t *testing.T) {
	for _, target := range []string{
		"/private/queue/agents/alice/remote-files/" + strings.Repeat("a", 64) + ".png",
		"~/queue/agents/alice/remote-files/" + strings.Repeat("b", 64) + ".png",
		"file:///private/queue/agents/alice/remote-files/" + strings.Repeat("c", 64) + ".png",
		`C:\queue\agents\alice\remote-files\` + strings.Repeat("d", 64) + ".png",
	} {
		t.Run(target[:4], func(t *testing.T) {
			entry := thread.Entry{ID: "reply", From: "user", To: []string{"alice"}, Kind: format.KindAnswer,
				Created: time.Now().UTC().Format(time.RFC3339Nano), Body: "[image: " + target + "]"}
			snapshot := teamEvidenceFixture(t, "inbox-evidence", entry)
			var key string
			for key = range snapshot.Messages {
			}
			inbox := Inbox{Answered: []AnsweredItem{{ID: key}}, Decided: []DecidedRecord{{replyKey: key}}}
			if err := snapshot.FillInbox(&inbox, false); err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{inbox.Answered[0].Answer, inbox.Decided[0].Replied} {
				if strings.Contains(text, target[:12]) || !strings.Contains(text, "[picture attached]") {
					t.Fatalf("shortened inbox text leaked a path: %q", text)
				}
			}
		})
	}
}

func TestPublicPictureViewReloadsAmbiguousSummary(t *testing.T) {
	entry := thread.Entry{
		ID: "relative", From: "alice", To: []string{"user"}, Kind: format.KindQuestion,
		Created: time.Now().UTC().Format(time.RFC3339Nano), Body: "[image: My Docs;v2/x.png]",
	}
	snapshot := teamEvidenceFixture(t, "relative-evidence", entry)
	snapshot.Messages = maps.Clone(snapshot.Messages)
	for key, stored := range snapshot.Messages {
		stored.Body = ""
		stored.Derived = derivedFromEntry(entry)
		snapshot.Messages[key] = stored
	}
	model := snapshot.Project(DefaultConfig(), time.Now(), "test")
	if len(model.Inbox.Items) != 1 || strings.Contains(model.Inbox.Items[0].Summary, "My Docs") {
		t.Fatalf("compact relative summary leaked a path fragment: %#v", model.Inbox.Items)
	}
}

func TestPictureEvidenceVerifiesAndPublicFacesRedact(t *testing.T) {
	const digest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const path = "agents/alice/remote-files/id_0_" + digest + ".png"
	entry := thread.Entry{
		ID: "id", From: "alice", To: []string{"user"}, Kind: format.KindQuestion,
		Created: time.Now().UTC().Format(time.RFC3339Nano), Body: "Choose the layout for agent-message-queue-abcd.\n\n[image: " + path + "]",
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
	persisted := snapshot
	persisted.Messages = maps.Clone(snapshot.Messages)
	for key, stored := range persisted.Messages {
		stored.Body = ""
		stored.Derived = derivedFromEntry(entry)
		persisted.Messages[key] = stored
	}
	model := persisted.Project(DefaultConfig(), time.Now(), "test")
	if len(model.Inbox.Items) != 1 || !strings.Contains(model.Inbox.Items[0].Summary, "Choose the layout") || !strings.Contains(model.Inbox.Items[0].Summary, "[picture attached]") {
		t.Fatalf("persisted picture summary = %#v", model.Inbox.Items)
	}
	ctx := context.Background()
	if err := persisted.ViewContext(ctx).FillModel(ctx, &model, true); err != nil {
		t.Fatal(err)
	}
	var text, html bytes.Buffer
	if err := WriteText(&text, model); err != nil {
		t.Fatal(err)
	}
	if err := WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"relative": entry.Body,
		"legacy":   "[image: /private/queue/agents/alice/remote-files/legacy.png]",
		"inline":   "Before [image: agents/alice/remote-files/legacy.png] after",
		"native":   `[image: C:\private\queue\agents\alice\remote-files\legacy.png]`,
	} {
		team := teamChatMessage(Message{Body: body}, teamMemberRef{})
		view := (Snapshot{Messages: map[string]Message{"stored": {Body: body}}}).publicPictureView().Messages["stored"]
		for face, text := range map[string]string{"team": team.Body, "snapshot": view.Body} {
			if strings.Contains(text, "agents/alice") || strings.Contains(text, `agents\alice`) || strings.Contains(text, "/private/") || strings.Contains(text, "legacy.png") || !strings.Contains(text, "[picture attached]") {
				t.Fatalf("%s %s picture text = %q", name, face, text)
			}
		}
	}
	for _, body := range []string{
		"[image: a cat on a mat] is the caption",
		"Use the form [image: <path>] in your body.",
	} {
		team := teamChatMessage(Message{Body: body}, teamMemberRef{})
		view := (Snapshot{Messages: map[string]Message{"prose": {Body: body}}}).publicPictureView().Messages["prose"]
		if team.Body != body || view.Body != body {
			t.Fatalf("ordinary board prose changed: %q / %q", team.Body, view.Body)
		}
	}
	legacySnapshot := Snapshot{Messages: map[string]Message{"legacy": {Derived: &MessageDerived{Summary: "Choose [image: /private/legacy.png] and [image: " + path + "]"}}}}
	derived := legacySnapshot.publicPictureView().Messages["legacy"].Derived
	if strings.Contains(derived.Summary, "/private/") || strings.Contains(derived.Summary, path) || strings.Count(derived.Summary, "[picture attached]") != 2 {
		t.Fatalf("flattened summary = %q", derived.Summary)
	}
	for _, summary := range []string{
		"Choose [image: agents/alice/remote-fi…",
		"[image: /private/zz/a",
		`[image: C:\queue\John…`,
	} {
		compact := (Snapshot{Messages: map[string]Message{"compact": {
			Derived: &MessageDerived{Summary: summary},
		}}}).publicPictureView().Messages["compact"].Derived.Summary
		if strings.Contains(compact, "[image:") || strings.Contains(compact, "remote-fi") || strings.Contains(compact, "/private/") || strings.Contains(compact, `C:\queue`) || !strings.Contains(compact, "[picture attached]") {
			t.Fatalf("compact summary leaked an ambiguous fragment: %q", compact)
		}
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
