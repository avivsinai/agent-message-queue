package source

import (
	"testing"
	"time"
)

func TestBuildAMQLaunchFactsJoinExactSessionAndHandle(t *testing.T) {
	capture := AMQCapture{
		SessionList: []byte(`{"sessions":[
			{"name":"one","path":"/q/one","kind":"canonical","agents":["shared"]},
			{"name":"two","path":"/q/two","kind":"canonical","agents":["shared"]}
		]}`),
		Who: []byte(`[
			{"name":"one","agents":[{"handle":"shared","active":true,"identity":{"harness":"pi","launch":{"role":"lead","cwd":"/work/one","model":"provider/model:high"},"observed_at":"2026-12-08T19:00:00Z"}}]},
			{"name":"two","agents":[{"handle":"shared","active":false,"identity":{"harness":"pi","launch":{"role":"coder","cwd":"/work/two"},"observed_at":"2026-12-08T19:00:00Z"}}]}
		]`),
		Doctor: map[string][]byte{
			"one": []byte(`{"ops":{"agents":[{"handle":"shared","unread_count":0}]}}`),
			"two": []byte(`{"ops":{"agents":[]}}`),
		},
		ThreadOpen: []byte(`{"schema":"amq/thread-open/v1","items":[]}`),
		ObservedAt: time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC),
	}
	result := BuildAMQ(capture)
	if result.ReadFailed || len(result.Roster) != 2 {
		t.Fatalf("AMQ result = %+v", result)
	}
	for _, entry := range result.Roster {
		if entry.Handle != "shared" {
			t.Fatalf("unexpected handle: %+v", entry)
		}
		switch entry.Session {
		case "one":
			if entry.Role != "lead" || entry.Cwd != "/work/one" || entry.Model != "provider/model:high" {
				t.Fatalf("active seat facts = %+v", entry)
			}
		case "two":
			if entry.Role != "coder" || entry.Cwd != "/work/two" || entry.Model != "" {
				t.Fatalf("second session facts = %+v", entry)
			}
		default:
			t.Fatalf("cross-session fact leaked: %+v", entry)
		}
	}
}

func TestDoctorOpsCarriesLaunchFacts(t *testing.T) {
	rows, _, err := parseDoctorOps("one", []byte(`{"ops":{"agents":[{"handle":"shared","identity":{"harness":"pi","launch":{"role":"coder","cwd":"/work/retired","model":"model-a"}}}]}}`), time.Time{})
	if err != nil || len(rows) != 1 {
		t.Fatalf("doctor rows = %+v, err = %v", rows, err)
	}
	if rows[0].Role != "coder" || rows[0].Cwd != "/work/retired" || rows[0].Model != "model-a" {
		t.Fatalf("doctor launch facts = %+v", rows[0])
	}
}
