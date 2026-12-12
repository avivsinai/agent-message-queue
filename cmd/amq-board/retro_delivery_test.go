package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func requireRetroCommandDelivery(view board.RetroView, since, until time.Time, eventID string) error {
	report := view.Delivery
	if report == nil || report.Schema != 1 || !report.Since.Equal(since) || !report.Until.Equal(until) || !report.HistoryCovered || len(report.Rows) != 1 {
		return fmt.Errorf("delivery report = %+v, want one covered row in [%s, %s)", report, since, until)
	}
	row := report.Rows[0]
	if row.Task == "" || row.DeliveryEventID != eventID || row.Session != "s1" || row.Seat != "worker" || row.SHA == nil || len(*row.SHA) != 40 || row.Size == nil || *row.Size != "S" {
		return fmt.Errorf("delivery identity = %+v", row)
	}
	if row.CI != nil || !slices.Contains(row.Reasons, "repo_not_declared") {
		return fmt.Errorf("undeclared repository produced CI: %+v", row)
	}
	if row.Review == nil || row.Review.Verdict != "pass" || row.Review.Round != 1 || row.Review.Reviewer != "reviewer" || !row.Review.ReviewedAt.After(row.DeliveredAt) {
		return fmt.Errorf("delivery review = %+v", row.Review)
	}
	if len(row.Review.EventIDs) != 1 || row.Review.EventIDs[0] != strings.Replace(eventID, "delivery-", "review-", 1) {
		return fmt.Errorf("review event IDs = %v", row.Review.EventIDs)
	}
	if len(report.Seats) != 1 || report.Seats[0].Session != "s1" || report.Seats[0].Seat != "worker" {
		return fmt.Errorf("delivery seats = %+v", report.Seats)
	}
	seat := report.Seats[0]
	if seat.CI.Matched != 0 || seat.CI.Total != 1 || seat.CI.Reasons["repo_not_declared"] != 1 || seat.Reviews.Matched != 1 || seat.Reviews.Total != 1 || len(seat.Reviews.Reasons) != 0 {
		return fmt.Errorf("delivery coverage = %+v", seat)
	}
	return nil
}

func TestRetroDeliveryPublishedTextJSONAndComparison(t *testing.T) {
	fixture := retroReviewCommandFixture()
	cfg := board.FileConfig{Board: fixture.Input.Config}
	now := fixture.PublishedAt
	since := now.Add(-14 * 24 * time.Hour)
	previous := since.Add(-14 * 24 * time.Hour)
	code := 0
	output := captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, cfg, "14d", true, false, board.Freshness{}, now)
	})
	if code != 0 {
		t.Fatalf("delivery JSON exit = %d", code)
	}
	var envelope struct {
		Schema string `json:"schema"`
		board.RetroView
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Schema != board.RetroSchema || envelope.Requests != 3 {
		t.Fatalf("existing retro envelope changed: %+v", envelope)
	}
	if err := requireRetroCommandDelivery(envelope.RetroView, since, now, "delivery-current"); err != nil {
		t.Fatal(err)
	}
	text := captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, cfg, "14d", false, false, board.Freshness{}, now)
	})
	if code != 0 || !strings.Contains(text, "Delivery cohort ["+since.UTC().Format(time.RFC3339Nano)+", "+now.UTC().Format(time.RFC3339Nano)+"): 1 delivery") {
		t.Fatalf("delivery text exit=%d output=%s", code, text)
	}
	comparisonJSON := captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, cfg, "14d", true, true, board.Freshness{}, now)
	})
	if code != 0 {
		t.Fatalf("comparison delivery JSON exit = %d", code)
	}
	var comparison board.RetroComparison
	if err := json.Unmarshal([]byte(comparisonJSON), &comparison); err != nil {
		t.Fatal(err)
	}
	if comparison.Current.Retro == nil || comparison.Previous.Retro == nil {
		t.Fatalf("covered comparison lost its retro views: %+v", comparison)
	}
	if err := requireRetroCommandDelivery(*comparison.Current.Retro, since, now, "delivery-current"); err != nil {
		t.Fatalf("current cohort: %v", err)
	}
	if err := requireRetroCommandDelivery(*comparison.Previous.Retro, previous, since, "delivery-previous"); err != nil {
		t.Fatalf("previous cohort: %v", err)
	}
	comparisonText := captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, cfg, "14d", false, true, board.Freshness{}, now)
	})
	if code != 0 || strings.Count(comparisonText, "Delivery cohort") != 2 {
		t.Fatalf("comparison delivery text exit=%d output=%s", code, comparisonText)
	}
	for _, private := range []string{"private-thread", "unstructured private delivery text", "unstructured private review text"} {
		for name, face := range map[string]string{"json": output, "text": text, "comparison JSON": comparisonJSON, "comparison text": comparisonText} {
			if strings.Contains(face, private) {
				t.Errorf("%s exposes %q", name, private)
			}
		}
	}
	for name, face := range map[string]string{"json": output, "comparison JSON": comparisonJSON} {
		if strings.Contains(face, "cost") {
			t.Errorf("%s unexpectedly includes cost data", name)
		}
	}
}

func TestRetroDeliveryEmptyCohortUsesEmptyArrays(t *testing.T) {
	fixture := retroCommandFixture()
	code := 0
	output := captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, board.FileConfig{Board: fixture.Input.Config}, "14d", true, false, board.Freshness{}, fixture.PublishedAt)
	})
	if code != 0 {
		t.Fatalf("empty delivery JSON exit = %d", code)
	}
	var envelope struct {
		Delivery board.RetroDeliveryReport `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if !envelope.Delivery.HistoryCovered || envelope.Delivery.Rows == nil || len(envelope.Delivery.Rows) != 0 || envelope.Delivery.Seats == nil || len(envelope.Delivery.Seats) != 0 {
		t.Fatalf("empty delivery cohort is not explicit: %+v", envelope.Delivery)
	}
}

func TestRetroDeliveryCommandKeepsHistoryGapPerSeat(t *testing.T) {
	fixture := retroReviewCommandFixture()
	now := fixture.PublishedAt
	delivery := retroCommandMessage("delivery-recent", "handoff", "delivery-recent", "worker", []string{"coordinator"}, "s1", now.Add(-30*time.Minute))
	delivery.Context = map[string]any{"event": "delivered", "task": "task-recent", "sha": strings.Repeat("a", 40), "size": "S"}
	delivery.Labels = []string{"task:task-recent"}
	review := retroCommandMessage("review-recent", "review_response", "private-thread-recent", "reviewer", []string{"coordinator"}, "s1", now.Add(-29*time.Minute))
	review.Context = map[string]any{"event": "reviewed", "task": "task-recent", "verdict": "pass", "round": 1, "false_done": false, "findings": []any{}}
	review.Labels = []string{"task:task-recent"}
	fixture.Messages = map[string]board.Message{delivery.Key: delivery, review.Key: review}
	fixture.HistoryBaseline = now.Add(-time.Hour)
	code := 0
	output := captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, board.FileConfig{Board: fixture.Input.Config}, "14d", true, false, board.Freshness{}, fixture.PublishedAt)
	})
	if code != 0 {
		t.Fatalf("partial-history delivery JSON exit = %d", code)
	}
	var envelope struct {
		Delivery board.RetroDeliveryReport `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	report := envelope.Delivery
	if report.HistoryCovered || report.HistoryReason != "history_incomplete" || len(report.Rows) != 1 || len(report.Seats) != 1 {
		t.Fatalf("partial-history delivery = %+v", report)
	}
	if report.Seats[0].HistoryReason != "history_incomplete" {
		t.Fatalf("seat hides incomplete history: %+v", report.Seats[0])
	}
	text := captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, board.FileConfig{Board: fixture.Input.Config}, "14d", false, false, board.Freshness{}, fixture.PublishedAt)
	})
	if code != 0 || !strings.Contains(text, "unknown (history_incomplete)") || strings.Contains(text, "0 deliveries") {
		t.Fatalf("incomplete history text exit=%d output=%s", code, text)
	}
}

func TestRetroDeliveryComparisonPreviousKeepsLaterReview(t *testing.T) {
	fixture := retroReviewCommandFixture()
	now := fixture.PublishedAt
	since := now.Add(-14 * 24 * time.Hour)
	late := retroCommandMessage("review-previous-late", "review_response", "private-thread-previous-late", "reviewer", []string{"coordinator"}, "s1", since.Add(time.Hour))
	late.Context = map[string]any{"event": "reviewed", "task": "task-previous", "verdict": "fix", "round": 2, "false_done": false, "findings": []any{}}
	late.Labels = []string{"task:task-previous"}
	fixture.Messages[late.Key] = late
	code := 0
	output := captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, board.FileConfig{Board: fixture.Input.Config}, "14d", true, true, board.Freshness{}, now)
	})
	if code != 0 {
		t.Fatalf("comparison exit = %d", code)
	}
	var comparison board.RetroComparison
	if err := json.Unmarshal([]byte(output), &comparison); err != nil {
		t.Fatal(err)
	}
	if comparison.Previous.Retro == nil || comparison.Previous.Retro.Delivery == nil || len(comparison.Previous.Retro.Delivery.Rows) != 1 {
		t.Fatalf("previous delivery is unavailable: %+v", comparison.Previous)
	}
	review := comparison.Previous.Retro.Delivery.Rows[0].Review
	if review == nil || review.Verdict != "fix" || review.Round != 2 || !review.ReviewedAt.After(since) || len(review.EventIDs) != 1 || review.EventIDs[0] != late.ID {
		t.Fatalf("previous cohort lost its later review: %+v", review)
	}
}
