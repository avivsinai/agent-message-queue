package dialog

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"fiatjaf.com/nostr"
)

type externalProofFixture struct {
	dir    string
	req    Request
	answer Answer
	event  nostr.Event
}

func newExternalProofFixture(t *testing.T) externalProofFixture {
	t.Helper()
	opened := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	req := Request{
		ID: NewID(), Harness: "claude", Session: "session", Tool: "Bash",
		Options:  []Option{{N: 1, Label: "Allow once", Value: "allow", Scope: ScopeOnce}, {N: 2, Label: "Deny", Value: "deny", Deny: true, Scope: ScopeOnce}},
		OpenedAt: opened, ExpiresAt: opened.Add(10 * time.Minute), Complete: true,
		ApprovalRequest: "g-0123456789abcdef0123456789abcdef",
	}
	req.Text = ExternalCommandText(req, "$ gh pr merge 42")
	dir := t.TempDir()
	if err := Open(dir, req); err != nil {
		t.Fatal(err)
	}
	post := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	created := opened.Add(time.Second)
	event := nostr.Event{Kind: 9, Content: req.Text, CreatedAt: nostr.Timestamp(created.Unix()),
		Tags: nostr.Tags{{"h", "channel"}, {"e", post, "", "reply"}}}
	if err := event.Sign(nostr.SecretKey{7}); err != nil {
		t.Fatal(err)
	}
	raw, err := event.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	return externalProofFixture{dir: dir, req: req, event: event, answer: Answer{
		ID: req.ID, Option: 1, By: ByBuzz, At: created, Event: event.ID.Hex(), SignedEvent: raw,
		ReceivedAt: created, Agent: "agent", Channel: "channel", PostEvent: post,
	}}
}

func TestExternalRefusalRetentionBound(t *testing.T) {
	dir := t.TempDir()
	request := "g-0123456789abcdef0123456789abcdef"
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	for i := 0; i < maxExternalRefusals+1; i++ {
		if err := RecordExternalRefusal(dir, ExternalRefusal{Request: request, Attempt: fmt.Sprintf("a-%032x", i),
			Reason: "refused", At: base.Add(time.Duration(i) * time.Nanosecond)}); err != nil {
			t.Fatal(err)
		}
	}
	refusals, err := ExternalRefusals(dir, request)
	if err != nil || len(refusals) != maxExternalRefusals || refusals[0].Attempt != fmt.Sprintf("a-%032x", 1) {
		t.Fatalf("bounded refusals = %d, first %+v, %v", len(refusals), refusals[0], err)
	}
}

func TestExternalAnswerNoticeRetriesAreBoundedAndPreserveProof(t *testing.T) {
	f := newExternalProofFixture(t)
	won, err := WriteAnswer(f.dir, f.answer)
	if err != nil || !won {
		t.Fatalf("answer = %t, %v", won, err)
	}
	_, _, current, _, err := Lookup(f.dir, f.req.ID)
	if err != nil || current == nil || !current.NoticePending {
		t.Fatalf("pending answer = %+v, %v", current, err)
	}
	proof := *current
	proof.NoticePending, proof.NoticeAttempts = false, 0
	for attempt := 1; attempt <= maxExternalAnswerNoticeAttempts; attempt++ {
		if err := FinishExternalAnswerNotice(f.dir, *current, false); err != nil {
			t.Fatal(err)
		}
		_, _, current, _, err = Lookup(f.dir, f.req.ID)
		if err != nil || current == nil {
			t.Fatalf("answer attempt %d = %+v, %v", attempt, current, err)
		}
		if current.NoticeAttempts != attempt || current.NoticePending != (attempt < maxExternalAnswerNoticeAttempts) {
			t.Fatalf("notice attempt %d = %+v", attempt, current)
		}
	}
	got := *current
	got.NoticePending, got.NoticeAttempts = false, 0
	if !reflect.DeepEqual(got, proof) {
		t.Fatalf("notice delivery changed proof: got %+v want %+v", got, proof)
	}
	pending, err := PendingExternalAnswers(f.dir)
	if err != nil || len(pending) != 0 {
		t.Fatalf("bounded pending notices = %+v, %v", pending, err)
	}
}

func TestExternalProofRequiresKindOptionAndDialogReply(t *testing.T) {
	t.Run("wrong kind", func(t *testing.T) {
		f := newExternalProofFixture(t)
		f.event.Kind = 1
		if err := f.event.Sign(nostr.SecretKey{7}); err != nil {
			t.Fatal(err)
		}
		f.answer.SignedEvent, _ = f.event.MarshalJSON()
		f.answer.Event = f.event.ID.Hex()
		if _, _, err := VerifyExternalProof(f.dir, f.req, f.answer, nil, f.req.OpenedAt.Add(2*time.Second)); err == nil {
			t.Fatal("kind-1 event approved")
		}
	})
	t.Run("missing dialog reply", func(t *testing.T) {
		f := newExternalProofFixture(t)
		f.event.Tags = nostr.Tags{{"h", "channel"}}
		if err := f.event.Sign(nostr.SecretKey{7}); err != nil {
			t.Fatal(err)
		}
		f.answer.SignedEvent, _ = f.event.MarshalJSON()
		f.answer.Event = f.event.ID.Hex()
		if _, _, err := VerifyExternalProof(f.dir, f.req, f.answer, nil, f.req.OpenedAt.Add(2*time.Second)); err == nil {
			t.Fatal("event without the dialog reply approved")
		}
	})
	t.Run("mention-prefixed signed reply", func(t *testing.T) {
		f := newExternalProofFixture(t)
		f.event.Content = "@agent " + f.event.Content
		if err := f.event.Sign(nostr.SecretKey{7}); err != nil {
			t.Fatal(err)
		}
		f.answer.SignedEvent, _ = f.event.MarshalJSON()
		f.answer.Event = f.event.ID.Hex()
		if _, _, err := VerifyExternalProof(f.dir, f.req, f.answer, nil, f.req.OpenedAt.Add(2*time.Second)); err == nil {
			t.Fatal("noncanonical signed reply approved")
		}
	})
	t.Run("answer option differs", func(t *testing.T) {
		f := newExternalProofFixture(t)
		f.answer.Option = 2
		if _, _, err := VerifyExternalProof(f.dir, f.req, f.answer, nil, f.req.OpenedAt.Add(2*time.Second)); err == nil {
			t.Fatal("deny option with signed allow approved")
		}
	})
	t.Run("board answer with valid signature", func(t *testing.T) {
		f := newExternalProofFixture(t)
		f.answer.By = ByBoard
		if _, _, err := VerifyExternalProof(f.dir, f.req, f.answer, nil, f.req.OpenedAt.Add(2*time.Second)); err == nil {
			t.Fatal("board answer approved")
		}
	})
}

func TestExternalProofResolutionMustMatchSignature(t *testing.T) {
	f := newExternalProofFixture(t)
	resolved := &Resolved{ID: f.req.ID, Outcome: OutcomeAllowed, Label: "Wrong label", By: ByBuzz, At: f.answer.ReceivedAt}
	if _, _, err := VerifyExternalProof(f.dir, f.req, f.answer, resolved, f.req.OpenedAt.Add(2*time.Second)); err == nil {
		t.Fatal("mismatched dialog resolution approved")
	}
}

func TestExternalProofEventBindingCannotMove(t *testing.T) {
	f := newExternalProofFixture(t)
	other := f.req
	other.ID = NewID()
	if err := Open(f.dir, other); err != nil {
		t.Fatal(err)
	}
	if bound, err := BindEvent(f.dir, f.answer.Event, other.ID); err != nil || bound != other.ID {
		t.Fatalf("prebind = %q, %v", bound, err)
	}
	if _, _, err := VerifyExternalProof(f.dir, f.req, f.answer, nil, f.req.OpenedAt.Add(2*time.Second)); err == nil {
		t.Fatal("event bound to another dialog approved")
	}
}

func TestExternalProofTimeEdges(t *testing.T) {
	for _, test := range []struct {
		name              string
		created, received time.Duration
		now               time.Duration
		valid             bool
	}{
		{name: "valid", created: time.Second, received: 2 * time.Second, now: 3 * time.Second, valid: true},
		{name: "retry at expiry", created: time.Second, received: 2 * time.Second, now: 10 * time.Minute},
		{name: "retry before expiry", created: time.Second, received: 2 * time.Second, now: 10*time.Minute - time.Nanosecond, valid: true},
		{name: "signed before clock skew", created: -61 * time.Second, received: time.Second, now: 2 * time.Second},
		{name: "signed after expiry", created: 11 * time.Minute, received: time.Second, now: 2 * time.Second},
		{name: "received before signature beyond skew", created: 2 * time.Minute, received: time.Second, now: 3 * time.Minute},
		{name: "received after retry", created: time.Second, received: time.Minute, now: 2 * time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newExternalProofFixture(t)
			created := f.req.OpenedAt.Add(test.created)
			f.event.CreatedAt = nostr.Timestamp(created.Unix())
			if err := f.event.Sign(nostr.SecretKey{7}); err != nil {
				t.Fatal(err)
			}
			f.answer.SignedEvent, _ = f.event.MarshalJSON()
			f.answer.Event = f.event.ID.Hex()
			f.answer.ReceivedAt = f.req.OpenedAt.Add(test.received)
			_, _, err := VerifyExternalProof(f.dir, f.req, f.answer, nil, f.req.OpenedAt.Add(test.now))
			if (err == nil) != test.valid {
				t.Fatalf("proof error = %v, want valid %t", err, test.valid)
			}
		})
	}
}
