package instruction

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPromiseWritesRejectOutOfOrder(t *testing.T) {
	if !promiseWritesReleased {
		t.Skip("promise writers are not enabled in this release")
	}
	for _, tt := range []struct {
		name      string
		created   func(time.Time) time.Time
		messageID string
	}{
		{name: "backdated", created: func(created time.Time) time.Time { return created.Add(-time.Second) }, messageID: "zz-order-redate"},
		{name: "same time smaller ID", created: func(created time.Time) time.Time { return created }, messageID: "aa-order-redate"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root, input, _, promoted := promotedFixture(t, "lead", "lead")
			add := promiseTestAction(ActionPromiseAdd, "lead", input.EventID, promoted.CurrentID, 1)
			add.MessageID = "zz-order-add"
			add.Due = "2026-12-16T18:00:00Z"
			add.Reason = "deliver"
			if _, _, err := Apply(root, add); err != nil {
				t.Fatal(err)
			}
			redate := promiseTestAction(ActionPromiseRedate, "lead", input.EventID, add.MessageID, 1)
			redate.MessageID = tt.messageID
			redate.Created = tt.created(add.Created)
			redate.Due = "2026-12-17T18:00:00Z"
			redate.Reason = "clock moved"
			if _, _, err := Apply(root, redate); !errors.Is(err, ErrConflict) {
				t.Fatalf("out-of-order re-date = %v", err)
			}
			path := filepath.Join(root.Base(), "agents", "lead", "outbox", "sent", redate.MessageID+".md")
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("out-of-order re-date wrote %s: %v", path, err)
			}
			_, lifecycle, err := Project(root, root.Base(), input.EventID)
			if err != nil || lifecycle.CurrentID != add.MessageID {
				t.Fatalf("project after refusal = %#v, %v", lifecycle, err)
			}
		})
	}
}

func TestOwnerDoneRejectOutOfOrder(t *testing.T) {
	for _, tt := range []struct {
		name      string
		created   func(time.Time) time.Time
		messageID string
	}{
		{name: "backdated", created: func(created time.Time) time.Time { return created.Add(-time.Second) }, messageID: "zz-owner-done"},
		{name: "same time smaller ID", created: func(created time.Time) time.Time { return created }, messageID: "aa-owner-done"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root, input, promotion, promoted := promotedFixture(t, "lead", "lead")
			resolve := newTestAction(ActionResolve, "user", input.EventID)
			resolve.MessageID = tt.messageID
			resolve.Created = tt.created(promotion.Created)
			resolve.ExpectedID = promoted.CurrentID
			resolve.State = StateDone
			if _, _, err := Apply(root, resolve); !errors.Is(err, ErrConflict) {
				t.Fatalf("out-of-order owner Done = %v", err)
			}
			path := filepath.Join(root.Base(), "agents", "user", "outbox", "sent", resolve.MessageID+".md")
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("out-of-order owner Done wrote %s: %v", path, err)
			}
			_, lifecycle, err := Project(root, root.Base(), input.EventID)
			if err != nil || lifecycle.CurrentID != promoted.CurrentID {
				t.Fatalf("project after refusal = %#v, %v", lifecycle, err)
			}
		})
	}
}
