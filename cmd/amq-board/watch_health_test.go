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

func TestRepeatedWatchFallbackUsesCadenceNeutralReason(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	run, _ := watchFixture(t)
	now := time.Date(2026, 12, 14, 21, 35, 0, 0, time.UTC)
	s := &eventScheduler{run: run, now: func() time.Time { return now },
		log: func(format string, args ...any) { _, _ = fmt.Fprintf(&log, format, args...) }}
	s.failCause("directory watch unavailable")
	for _, offset := range []time.Duration{0, 5 * time.Second, 10 * time.Second} {
		s.recordFallback(now.Add(offset), "directory watch failed")
	}
	if strings.Contains(log.String(), "each minute") || !strings.Contains(log.String(), "full passes retry until it works again") {
		t.Fatalf("watch failure claims a cadence: %q", log.String())
	}
	results := run.withWatcherHealth(nil)
	if len(results) != 1 || results[0].Result.Detail != "repeated full passes: directory watch failed" {
		t.Fatalf("fallback reason = %+v", results)
	}
}

// Regression for the observed fallback storm: three fallbacks in one hour
// become one visible source fact with the log reason, not repeated health rows.
func TestRepeatedWatchFallbackPublishesOneSourceHealthFact(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	run, loader := watchFixture(t)
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	s := &eventScheduler{run: run, now: func() time.Time { return now },
		log: func(format string, args ...any) { _, _ = fmt.Fprintf(&log, format, args...) }}
	for _, offset := range []int{0, 40, 61, 62} {
		s.recordFallback(now.Add(time.Duration(offset)*time.Minute), "directory watch failed: permission denied")
	}
	if strings.Count(log.String(), "repeated full passes") != 1 {
		t.Fatalf("health transition count = %q", log.String())
	}
	results := run.withWatcherHealth(nil)
	if len(results) != 1 || results[0].Name != "board-watcher" || results[0].Result.Status != board.StatusDegraded {
		t.Fatalf("watcher source = %+v", results)
	}
	if got := results[0].Result.Detail; !strings.Contains(got, "repeated full passes: directory watch failed: permission denied") {
		t.Fatalf("source reason = %q", got)
	}
	if !s.nextPass.Equal(now.Add(62 * time.Minute)) {
		t.Fatalf("health publication was not requested immediately: %v", s.nextPass)
	}
	model := board.Build(board.Input{Now: now, Results: results, Config: board.DefaultConfig()})
	var html bytes.Buffer
	if err := board.WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	// Health names the watcher and its failure in plain words, never by its
	// source key. The reason stays in the source fact and the text face.
	for _, want := range []string{">File watcher</th>", "The board could not read this source."} {
		if !strings.Contains(html.String(), want) {
			t.Errorf("Sources page lacks %q", want)
		}
	}
	if strings.Contains(html.String(), "permission denied") {
		t.Error("Sources page shows the reader's failure words")
	}
	if strings.Contains(html.String(), "board-watcher") {
		t.Error("Sources page shows the source key board-watcher")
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
		if result.Name == "board-watcher" && result.Detail == "repeated full passes: directory watch failed: permission denied" {
			found = true
		}
	}
	if !found {
		t.Fatalf("published watcher fact is not served: %+v", served.Sources)
	}
}
