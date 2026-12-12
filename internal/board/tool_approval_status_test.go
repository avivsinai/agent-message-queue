package board

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestStatusToolApprovalReadFailureMakesNeedsYouUnknown(t *testing.T) {
	now := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	model := Model{Config: DefaultConfig(), GeneratedAt: now, PublishedAt: now}
	set := readToolApprovals(func(time.Time) ([]ToolApproval, error) {
		return nil, fmt.Errorf("approval state read failed")
	}, now)
	attachToolApprovals(&model, set)
	view := statusForModel(model)
	if view.NeedsYouUnavailable != statusMissingApprovals || len(view.NeedsYou) != 0 {
		t.Fatalf("Status hid approval uncertainty: %+v", view)
	}
	encoded, err := json.Marshal(view)
	if err != nil || !strings.Contains(string(encoded), `"needs_you_unavailable":"tool_approvals_unavailable"`) {
		t.Fatalf("Status JSON lacks approval uncertainty: %s, %v", encoded, err)
	}
	page := statusViewPage(nil, model).(statusPage)
	if page.Tiles[0].Value != "-" || page.Tiles[0].Note != "tool approvals unknown" || !strings.Contains(page.NeedsEmpty, "requests may be missing") {
		t.Fatalf("Status HTML data claims a complete owner queue: %+v", page)
	}
	var text strings.Builder
	writeStatus(&text, model)
	if !strings.Contains(text.String(), "Needs you: unknown (tool approvals unavailable)") || strings.Contains(text.String(), "Needs you: 0") {
		t.Fatalf("Status text claims a complete owner queue: %s", text.String())
	}
	var html bytes.Buffer
	if err := WriteHTML(&html, model, "fixture"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), "tool approvals unknown") || !strings.Contains(html.String(), "Tool approval state is unknown; other requests may be missing.") {
		t.Fatalf("Status HTML lacks approval uncertainty")
	}
}

func TestApprovedExpiryBeforeSuccessfulRunLeavesWaitingState(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	store := openToolApprovalStore(t)
	auth, call := prepareToolApproval(t, store, 1, now)
	model := Model{Config: DefaultConfig(), GeneratedAt: now, PublishedAt: now}
	attachToolApprovals(&model, readToolApprovals(toolApprovalStoreReader(store), now))
	if len(model.Inbox.Items) != 1 {
		t.Fatalf("pending approval is not waiting: %+v", model.Inbox.Items)
	}
	resolveToolApproval(t, store, auth, call, true, now)
	approved := readToolApprovals(toolApprovalStoreReader(store), now.Add(2*time.Second))
	if len(approved.Records) != 1 || approved.Records[0].Status != "approved" {
		t.Fatalf("board approval did not start as approved: %+v", approved.Records)
	}
	attachToolApprovals(&model, approved)
	if len(model.Inbox.Items) != 0 {
		t.Fatalf("approved approval remained waiting: %+v", model.Inbox.Items)
	}
	later := now.Add(2 * time.Hour)
	expired := readToolApprovals(toolApprovalStoreReader(store), later)
	if len(expired.Records) != 1 || expired.Records[0].Status != "expired" || expired.Records[0].DecidedAt.IsZero() || !expired.Records[0].SpentAt.IsZero() {
		t.Fatalf("approved reservation did not expire before a successful run: %+v", expired.Records)
	}
	model.GeneratedAt = later
	attachToolApprovals(&model, expired)
	if len(model.Inbox.Items) != 0 || len(statusForModel(model).NeedsYou) != 0 {
		t.Fatalf("expired approval remained waiting: %+v", model.Inbox.Items)
	}
	const label = "Approved, expired before a successful run"
	page := buildToolApprovalsPage(expired, later)
	if len(page.Records) != 1 || page.Records[0].State != label {
		t.Fatalf("expiry card label = %+v", page.Records)
	}
	var requests strings.Builder
	writeRequests(&requests, model, later)
	if !strings.Contains(requests.String(), label) {
		t.Fatalf("Requests text lacks expiry outcome: %s", requests.String())
	}
	var html bytes.Buffer
	if err := writeLiveHTML(&html, model, "fixture-write-authority", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), label) {
		t.Fatalf("reload HTML lacks expiry outcome")
	}
}
