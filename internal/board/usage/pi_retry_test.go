package usage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// p9dr review: arbitrary request ids and quota/credential terms in a
// connection error must not produce another wake attempt.
func TestClassifyPiModelErrorDoesNotReadIncidentalSubstrings(t *testing.T) {
	for _, test := range []struct {
		detail string
		retry  bool
	}{
		{"HTTP 502 Bad Gateway", true},
		{"400 invalid request: input too long (request id req-5027)", false},
		{"408 request timeout", true},
		{"Erro 502", false},
		{"HTTP 503 Service Unavailable (request id req-429-abc)", true},
		{"HTTP 500 Internal Server Error", true},
		{"HTTP 429 rate limit exceeded", false},
		{"HTTP 429: upstream connection reset", false},
		{"HTTP 401: connection failed", false},
		{"connection refused: invalid credentials", false},
		{"rate limit exceeded by upstream connection", false},
		{"socket broken", true},
		{"The model provider could not be reached: no connection to the model service. Check your connection, then try again.", true},
	} {
		if got := retryableModelConnectionError(test.detail); got != test.retry {
			t.Errorf("classify(%q) retry = %v, want %v", test.detail, got, test.retry)
		}
	}
}

// Classification consumes the whole message, not the bounded display text.
func TestClassifyPiModelErrorSeesPastDisplayLimit(t *testing.T) {
	text := "connection refused after "
	for len(text) < 130 {
		text += "x"
	}
	if retryableModelConnectionError(text + " quota exceeded") {
		t.Fatal("quota hidden beyond display limit became retryable")
	}
}

// A new turn does not resolve an old connection failure, and it does not affirm
// a completed turn. Only a final successful assistant stop does that. A
// bookkeeping row after the failure changes nothing (agent-message-queue-syjg).
func TestPiModelStopRequiresAffirmativeCompletion(t *testing.T) {
	home := CanonicalHome(t.TempDir())
	path := filepath.Join(home, "sessions", "--work-demo--", "2026-10-22T11-00-00-000Z_aaaaaaaa-0000-4000-8000-000000000001.jsonl")
	header := `{"type":"session","version":3,"id":"seat","cwd":"/work/demo"}`
	errorRow := `{"type":"message","timestamp":"2026-10-22T11:00:00Z","message":{"role":"assistant","stopReason":"error","errorMessage":"HTTP 502 Bad Gateway"}}`
	for _, test := range []struct {
		name     string
		last     string
		complete bool
		present  bool
		inFlight bool
	}{
		{"completed", `{"type":"message","timestamp":"2026-10-22T11:00:01Z","message":{"role":"assistant","model":"example","stopReason":"stop"}}`, true, true, false},
		{"intermediate user", `{"type":"message","timestamp":"2026-10-22T11:00:01Z","message":{"role":"user","content":[]}}`, false, true, true},
		{"bookkeeping", `{"type":"custom","timestamp":"2026-10-22T11:00:01Z","data":{"role":"assistant"}}`, false, true, false},
		{"tool use", `{"type":"message","timestamp":"2026-10-22T11:00:01Z","message":{"role":"assistant","stopReason":"toolUse"}}`, false, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(header+"\n"+errorRow+"\n"+test.last+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			report := Read(Config{Homes: map[string][]string{Pi: {filepath.Dir(home)}}, SessionFiles: map[string][]string{Pi: {path}}}, testNow, demoRoots, Mapping{{Harness: Pi, ID: "seat"}: {Session: "s1", Handle: "worker"}})
			stop, ok := report.PiModelStops[path]
			if ok != test.present || stop.Completed != test.complete || stop.Retry != (test.present && !test.complete) || stop.InFlight != test.inFlight {
				t.Fatalf("stop = %#v, ok=%v, want completed=%v present=%v", stop, ok, test.complete, test.present)
			}
			if test.complete && (stop.Model != "example" || stop.At.Format(time.RFC3339) != "2026-10-22T11:00:01Z") {
				t.Fatalf("completion model or time missing: %+v", stop)
			}
		})
	}

	// Current-window assistant usage identifies the model on the final error.
	if err := os.WriteFile(path, []byte(header+"\n"+errorRow+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := `{"type":"message","timestamp":"` + testNow.Add(-2*time.Minute).Format(time.RFC3339) + `","message":{"role":"assistant","model":"old-model","usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"totalTokens":0},"stopReason":"toolUse"}}`
	current := `{"type":"message","timestamp":"` + testNow.Add(-time.Minute).Format(time.RFC3339) + `","message":{"role":"assistant","model":"kimi","usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"totalTokens":0},"stopReason":"error","errorMessage":"HTTP 502 Bad Gateway"}}`
	if err := os.WriteFile(path, []byte(header+"\n"+previous+"\n"+current+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := Read(Config{Homes: map[string][]string{Pi: {filepath.Dir(home)}}, SessionFiles: map[string][]string{Pi: {path}}}, testNow, demoRoots, Mapping{{Harness: Pi, ID: "seat"}: {Session: "s1", Handle: "worker"}})
	if stop := report.PiModelStops[path]; stop.Model != "kimi" {
		t.Fatalf("final assistant model = %#v, want kimi", stop)
	}
}
