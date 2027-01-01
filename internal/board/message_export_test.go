package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func ambiguousEvidenceSnapshot() Snapshot {
	const id = "2026-12-10T00-00-00.000Z_pid1_cccccccc"
	a, b := "/r/f5d14058f6f4", "/r/11cc4bdb721e"
	messages := map[string]Message{a + "#" + id: {Key: a + "#" + id, ID: id}, b + "#" + id: {Key: b + "#" + id, ID: id}}
	public := publicMessageKey(a+"#"+id, testLabelKey)
	messages[public] = Message{Key: public, ID: id}
	return Snapshot{labelKey: testLabelKey, Messages: messages, evidence: &messageSource{ctx: context.Background(), values: map[string]Message{}, reads: map[string]messageRead{}, publicKeys: publicMessageKeyIndex(messages, testLabelKey)}}
}

func TestUnresolvedPublicMessageFailsEvidenceCallers(t *testing.T) {
	const id = "2026-12-10T00-00-00.000Z_pid1_cccccccc"
	public := publicMessageKey("/r/f5d14058f6f4#"+id, testLabelKey)
	tests := []struct {
		name string
		run  func(Snapshot) error
	}{
		{name: "FillInbox", run: func(s Snapshot) error {
			inbox := Inbox{Answered: []AnsweredItem{{ID: public}}}
			return s.FillInbox(&inbox, false)
		}},
		{name: "FillCard", run: func(s Snapshot) error {
			card := Card{Attachments: []Attachment{{Message: Message{Key: public}}}}
			return s.FillCard(&card, true)
		}},
		{name: "FillModel", run: func(s Snapshot) error {
			model := Model{Config: DefaultConfig(), Generation: 1, PublishedAt: time.Now(), Requests: RequestView{Recent: []Request{{Message: Message{Key: public}}}}}
			return s.FillModel(context.Background(), &model, true)
		}},
		{name: "CheckQuotes", run: func(s Snapshot) error {
			return s.CheckQuotes([]ModelAttachment{{Unit: EvidenceUnit{MessageKey: public}}})
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.run(ambiguousEvidenceSnapshot())
			if err == nil || !strings.Contains(err.Error(), "message not found") {
				t.Fatalf("ambiguous public key did not fail closed: %v", err)
			}
		})
	}

	state := ambiguousEvidenceSnapshot()
	cached := errors.New("cached ambiguous message error")
	state.evidence.reads[public] = messageRead{err: cached}
	inbox := Inbox{Answered: []AnsweredItem{{ID: public}}}
	if err := state.FillInbox(&inbox, false); !errors.Is(err, cached) {
		t.Fatalf("cached evidence error was not preserved: %v", err)
	}
}

func TestInboxMissingAnswerMessageRemainsAnError(t *testing.T) {
	store, project := acquisitionTestStore(t)
	now := time.Now().UTC()
	acq := Acquisition{ProjectID: project, Input: Input{Dir: store.BaseRoot}}
	add := func(entry thread.Entry) Message {
		t.Helper()
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		acq.Evidence = append(acq.Evidence, raw)
		message := MessageFromEntry(store.BaseRoot, store.BaseRoot, "owner", entry, evidenceDigest(raw))
		acq.Messages = append(acq.Messages, message)
		return message
	}
	add(thread.Entry{ID: "missing-question", Thread: "p2p/lead__user", From: "lead", To: []string{reservedHuman}, Kind: "question", Subject: "Missing answer", Created: now.Add(-3 * time.Hour).Format(time.RFC3339Nano)})
	missing := add(thread.Entry{ID: "missing-answer", Thread: "p2p/lead__user", From: reservedHuman, To: []string{"lead"}, Kind: "answer", Body: "missing body", Created: now.Add(-time.Hour).Format(time.RFC3339Nano), Refs: []string{"missing-question"}})
	if err := store.Commit(t.Context(), acq); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := state.ProjectFresh(DefaultConfig(), now, "test", Freshness{})
	if len(model.Inbox.Answered) != 1 {
		t.Fatalf("answered rows before evidence loading = %+v", model.Inbox.Answered)
	}
	delete(state.Messages, missing.Key)
	err = state.FillModel(t.Context(), &model, true)
	want := "message not found: " + publicMessageKey(missing.Key, state.labelKey)
	if err == nil || err.Error() != want {
		t.Fatalf("missing answer error = %v, want %q", err, want)
	}
}

func TestFillModelPreloadCachesOnlyRawMessageKeys(t *testing.T) {
	store, project := acquisitionTestStore(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	acq := Acquisition{ProjectID: project, Input: Input{Dir: store.BaseRoot}}
	for i := range 12 {
		entry := thread.Entry{ID: fmt.Sprintf("request-%d", i), Thread: "review", From: "worker", To: []string{"user"}, Kind: "review_request", Subject: "Review work", Body: "Please review the change.", Created: now.Format(time.RFC3339Nano)}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		acq.Evidence = append(acq.Evidence, raw)
		acq.Messages = append(acq.Messages, MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(raw)))
	}
	if err := store.Commit(context.Background(), acq); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	model := state.ProjectFresh(DefaultConfig(), now, "test", Freshness{})
	if err := state.FillModel(t.Context(), &model, true); err != nil {
		t.Fatal(err)
	}
	for key := range state.evidence.values {
		if _, raw := state.Messages[key]; !raw {
			t.Errorf("preload cached public key %q instead of its raw key", key)
		}
	}
	for key := range state.evidence.reads {
		if _, raw := state.Messages[key]; !raw {
			t.Errorf("preload cached a read error under public key %q", key)
		}
	}
	if len(state.evidence.values) != len(state.Messages) {
		t.Fatalf("preload cached %d raw messages, want %d", len(state.evidence.values), len(state.Messages))
	}
}
