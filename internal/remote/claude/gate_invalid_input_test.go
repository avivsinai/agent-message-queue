package claude

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestGatePermissionKeepsInvalidBashReservationAnswerable(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "")
	h := permissionHook{now: time.Now, poll: 5 * time.Millisecond}
	var output bytes.Buffer
	done := make(chan struct{})
	go func() {
		h.run(strings.NewReader(input), &output, make(chan struct{}))
		close(done)
	}()
	request := openRequest(t, dir)
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 2, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("gate permission hook did not end")
	}
	if records := pendingGateRequests(t, home); len(records) != 1 || records[0].Status != actiongate.Denied {
		t.Fatalf("records = %+v, want one denied invalid-input reservation", records)
	}
}
