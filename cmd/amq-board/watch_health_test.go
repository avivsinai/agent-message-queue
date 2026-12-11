package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// Regression for the observed fallback storm: three fallbacks in one hour
// become one visible source fact with the log reason, not repeated health rows.
func TestRepeatedWatchFallbackPublishesOneSourceHealthFact(t *testing.T) {
	var log bytes.Buffer
	run, loader := watchFixture(t)
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	s := &eventScheduler{run: run, now: func() time.Time { return now },
		log: func(format string, args ...any) { _, _ = fmt.Fprintf(&log, format, args...) }}
	for i, cause := range []string{"directory watch failed: permission denied", "directory watch failed: permission denied", "directory watch failed: permission denied"} {
		s.recordFallback(now.Add(time.Duration(i)*time.Minute), cause)
	}
	if strings.Count(log.String(), "full pass runs each minute") != 1 {
		t.Fatalf("health transition count = %q", log.String())
	}
	results := run.withWatcherHealth(nil)
	if len(results) != 1 || results[0].Name != "board-watcher" || results[0].Result.Status != board.StatusDegraded {
		t.Fatalf("watcher source = %+v", results)
	}
	if got := results[0].Result.Detail; !strings.Contains(got, "full pass runs each minute: directory watch failed: permission denied") {
		t.Fatalf("source reason = %q", got)
	}
	if !s.nextPass.Equal(now.Add(2 * time.Minute)) {
		t.Fatalf("health publication was not requested immediately: %v", s.nextPass)
	}
	model := board.Build(board.Input{Now: now, Results: results, Config: board.DefaultConfig()})
	var html bytes.Buffer
	if err := board.WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"board-watcher", "full pass runs each minute: directory watch failed: permission denied"} {
		if !strings.Contains(html.String(), want) {
			t.Errorf("Sources page lacks %q", want)
		}
	}
	// An unchanged retained fact stays singular on subsequent passes.
	if got := run.withWatcherHealth(run.withWatcherHealth(nil)); len(got) != 1 {
		t.Fatalf("retained fact was duplicated: %+v", got)
	}
	run.env.Now = func() time.Time { return now }
	loader.Now = func() time.Time { return now }
	published, err := run.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	served := published.ProjectFresh(board.DefaultConfig(), now, "test", run.store.Freshness())
	found := false
	for _, result := range served.Sources {
		if result.Name == "board-watcher" && result.Detail == "full pass runs each minute: directory watch failed: permission denied" {
			found = true
		}
	}
	if !found {
		t.Fatalf("published watcher fact is not served: %+v", served.Sources)
	}
}
