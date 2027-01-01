package format

import "testing"

func TestParseDispatchParkRejectsNonStringEnd(t *testing.T) {
	event := map[string]any{
		"event":      DispatchParkEvent,
		"reason":     "owner decision",
		"started_at": "2027-01-01T10:00:00Z",
		"ended_at":   1,
	}
	park, present, err := ParseDispatchPark(event)
	if !present || err == nil {
		t.Fatalf("ParseDispatchPark() = (%+v, %v, %v), want a present invalid event", park, present, err)
	}
	if !park.EndedAt.IsZero() {
		t.Fatalf("EndedAt = %v, want zero", park.EndedAt)
	}
}
