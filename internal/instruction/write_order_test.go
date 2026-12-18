package instruction

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Regression for the #2649 defect hunt: a committed sender copy without
// owner delivery must converge on retry, not leave a hidden promotion.
func TestUndeliveredLifecycleActionConvergesOnRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory mode refusal requires Unix permissions")
	}
	fixture, input := newLifecycleRecord(t, "complete the exact owner instruction\n")
	root := fixture.root
	if err := root.EnsureAgentDirs(thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	promotion := newTestAction(ActionPromote, "lead", input.EventID)
	promotion.Kind = TypeInstruction
	promotion.Assignee = "lead"
	inboxNew := filepath.Join(root.Base(), "agents", thread.HumanHandle, "inbox", "new")
	if err := os.Chmod(inboxNew, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(inboxNew, 0o700) })
	_, lifecycle, err := Apply(root, promotion)
	if err == nil || lifecycle.State != "" || !strings.Contains(err.Error(), promotion.MessageID) {
		t.Fatalf("undelivered promotion = %#v, %v", lifecycle, err)
	}
	_, projected, err := Project(root, root.Base(), input.EventID)
	if err != nil || projected.State != StateUnpromoted {
		t.Fatalf("undelivered projection = %#v, %v", projected, err)
	}
	if err := os.Chmod(inboxNew, 0o700); err != nil {
		t.Fatal(err)
	}
	promotion.MessageID = "retry-with-a-new-id"
	promotion.Created = promotion.Created.Add(time.Second)
	_, lifecycle, err = Apply(root, promotion)
	if err != nil || lifecycle.State != StateOpen || lifecycle.CurrentID != ActionPromote+"-"+input.EventID {
		t.Fatalf("retry = %#v, %v", lifecycle, err)
	}
	_, projected, err = Project(root, root.Base(), input.EventID)
	if err != nil || projected.State != StateOpen {
		t.Fatalf("retried projection = %#v, %v", projected, err)
	}
	entries, err := root.ReadDir("agents/lead/outbox/sent")
	if err != nil {
		t.Fatal(err)
	}
	promotions := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "promote-") || strings.HasPrefix(entry.Name(), "retry-") {
			promotions++
		}
	}
	if promotions != 1 {
		t.Fatalf("sender promotions = %d, want 1", promotions)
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
