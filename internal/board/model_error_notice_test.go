package board

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// Repeated Kimi 503 failures on 2026-12-10 must not create a lead notice for
// each automatic retry. The retry controller itself still uses its own key.
func TestNotifyModelErrorDedupesRetriesUntilCompletionOrModelChange(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	now := time.Date(2026, time.December, 10, 6, 45, 0, 0, time.UTC)
	plan.Now = func() time.Time { return now }
	stop := ModelStop{SessionID: "seat", Model: "kimi", Class: "connection", Detail: "HTTP 503 Service Unavailable", Retry: true}
	model := Model{PublishedAt: now, GeneratedAt: now, Stations: []Station{{Session: "s1", Handle: "worker", State: StationModelError, ModelStop: stop}}}
	plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
	for i := 0; i < 4; i++ {
		stop.At = now
		stop.Detail = fmt.Sprintf("HTTP 503 Service Unavailable (request %d)", i)
		model.Stations[0].ModelStop = stop
		report := Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 1 {
			t.Fatalf("retry %d sent another notice: calls=%d err=%v notice=%v", i, len(r.calls), report.Err, report.NoticeErr)
		}
		now = now.Add(2 * time.Minute)
		if i == 1 {
			model.Stations[0].ModelStop = ModelStop{SessionID: "seat", Model: "kimi"}
			model.Stations[0].State = StationWorking
			if report := Notify(context.Background(), plan); report.NoticeErr != nil || len(r.calls) != 1 {
				t.Fatalf("intermediate working pass cleared the unresolved outage: %+v %v", r.calls, report.NoticeErr)
			}
			model.Stations[0].State = StationDialog
			if report := Notify(context.Background(), plan); report.NoticeErr != nil || len(r.calls) != 1 {
				t.Fatalf("in-flight/dialog pass repeated or cleared the outage: %+v %v", r.calls, report.NoticeErr)
			}
			model.Stations[0].State = StationModelError
		}
	}
	stop = ModelStop{SessionID: "seat", Model: "kimi", Completed: true}
	model.Stations[0].ModelStop = stop
	model.Stations[0].State = StationWorking
	if report := Notify(context.Background(), plan); report.NoticeErr != nil || len(r.calls) != 1 {
		t.Fatalf("successful turn did not re-arm the next outage: %+v notice=%v", r.calls, report.NoticeErr)
	}
	stop = ModelStop{SessionID: "seat", Model: "kimi", Class: "connection", Detail: "HTTP 503 Service Unavailable", Retry: true}
	model.Stations[0].State = StationModelError
	model.Stations[0].ModelStop = stop
	if report := Notify(context.Background(), plan); report.NoticeErr != nil || len(r.calls) != 2 {
		t.Fatalf("new outage after successful completion was not reported: %+v", r.calls)
	}
	stop = ModelStop{SessionID: "seat", Model: "other-model", Class: "connection", Detail: "HTTP 503 Service Unavailable", Retry: true}
	model.Stations[0].ModelStop = stop
	if report := Notify(context.Background(), plan); report.NoticeErr != nil || len(r.calls) != 3 {
		t.Fatalf("model change did not create the requested new incident: %+v", r.calls)
	}
}

func TestNotifyModelErrorMigratesUnambiguousLegacyNotice(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	now := time.Date(2026, time.December, 10, 6, 45, 0, 0, time.UTC)
	plan.Now = func() time.Time { return now }
	stop := ModelStop{SessionID: "seat", Model: "kimi", Class: "connection", Detail: "HTTP 503", Retry: true}
	model := Model{PublishedAt: now, GeneratedAt: now, Stations: []Station{{Session: "s1", Handle: "worker", State: StationModelError, ModelStop: stop}, {Session: "s1", Handle: "worker2", State: StationModelError, ModelStop: stop}}}
	plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
	legacy := Problem{Kind: ProblemSeatModelError, Session: "s1", Handle: "worker", modelStop: stop}
	legacyIncident, _ := json.Marshal([]string{string(legacy.Kind), legacy.Session, legacy.Handle, stop.SessionID, stop.Detail})
	other := legacy
	other.Handle = "worker2"
	otherIncident, _ := json.Marshal([]string{string(other.Kind), other.Session, other.Handle, stop.SessionID, stop.Detail})
	if err := store.writeDelivered(map[deliveredEntry]time.Time{plan.deliveredPair(string(legacyIncident), "lead"): now, plan.deliveredPair(string(legacyIncident), "alt"): now, plan.deliveredPair(string(otherIncident), "lead"): now}, nil); err != nil {
		t.Fatal(err)
	}
	if report := Notify(context.Background(), plan); report.NoticeErr != nil || len(r.calls) != 0 {
		t.Fatalf("existing legacy notices replayed on upgrade: %+v %v", r.calls, report.NoticeErr)
	}
	persisted, err := store.readDelivered()
	if err != nil {
		t.Fatal(err)
	}
	for _, incident := range []string{legacy.Incident(), other.Incident()} {
		if _, ok := persisted[plan.deliveredPair(incident, "lead")]; !ok {
			t.Errorf("new durable incident %q was not persisted for lead: %+v", incident, persisted)
		}
	}
	if _, ok := persisted[plan.deliveredPair(legacy.Incident(), "alt")]; !ok {
		t.Errorf("second recipient was not migrated: %+v", persisted)
	}
	now = now.Add(time.Minute)
	stop.At = now
	model.Stations[0].ModelStop = stop
	if report := Notify(context.Background(), plan); report.NoticeErr != nil || len(r.calls) != 0 {
		t.Fatalf("migrated outage notice repeated: %+v %v", r.calls, report.NoticeErr)
	}
}
