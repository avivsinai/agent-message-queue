package board

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Regression for agent-message-queue-a1gy: events later than the report's
// read clock must not appear in any board usage or turn window.
func TestWithUsageExcludesEventsAfterTheReportClock(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	home := t.TempDir()
	dir := filepath.Join(home, "projects", "-work")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rows := func(session, prompt string) string {
		return `{"type":"assistant","timestamp":"2026-12-06T12:01:00Z","sessionId":"` + session + `","cwd":"/work","version":"2.1.267","message":{"id":"response-` + session + `","model":"claude-sonnet-4-5","usage":{"input_tokens":9,"output_tokens":4}}}` + "\n" +
			`{"type":"user","timestamp":"2026-12-06T12:01:00Z","sessionId":"` + session + `","cwd":"/work","version":"2.1.267","message":{"content":"` + prompt + `"}}` + "\n" +
			`{"type":"assistant","timestamp":"2026-12-06T12:01:00Z","sessionId":"` + session + `","cwd":"/work","version":"2.1.267","message":{"id":"turn-` + session + `","model":"claude-sonnet-4-5","usage":{"output_tokens":5}}}` + "\n"
	}
	for _, fixture := range []struct{ session, content string }{
		{"other", rows("other", "")},
		{"worker", rows("worker", "owner request")},
	} {
		path := filepath.Join(dir, fixture.session+".jsonl")
		if err := os.WriteFile(path, []byte(fixture.content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now, now); err != nil {
			t.Fatal(err)
		}
	}
	mapping := usage.Mapping{{Harness: usage.Claude, ID: "worker"}: {Session: "s1", Handle: "worker"}}
	rep := usage.Read(usage.Config{Homes: map[string][]string{usage.Claude: {home}}}, now, []string{"/work"}, mapping)
	view := WithUsage(withTestLabelKeyModel(Model{GeneratedAt: now}), rep, mapping).Usage
	assertEmpty := func(face string, rows []Usage) {
		t.Helper()
		for _, row := range rows {
			if row.In != 0 || row.Out != 0 || row.CacheRead != 0 || row.CacheWrite != 0 || row.Fresh != 0 {
				t.Errorf("%s contains events after r.Now: %+v", face, row)
			}
		}
	}
	assertEmpty("Fleet", view.Fleet)
	for _, kind := range view.FleetByKind {
		assertEmpty("FleetByKind/"+string(kind.Kind), kind.Usage)
		for _, model := range kind.Models {
			assertEmpty("FleetByKind model/"+model.Model, model.Usage)
		}
	}
	if len(view.FleetModels) != 0 {
		t.Errorf("FleetModels contains events after r.Now: %+v", view.FleetModels)
	}
	if len(view.Accounts) != 1 {
		t.Fatalf("accounts = %+v", view.Accounts)
	}
	for _, worker := range view.Accounts[0].Workers {
		assertEmpty("Worker/"+worker.Handle, worker.Usage)
	}
	assertEmpty("Other", view.Accounts[0].Other)
	if len(view.SeatTurns) != 0 {
		t.Errorf("SeatTurns contains events after r.Now: %+v", view.SeatTurns)
	}
}
