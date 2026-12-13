package collect

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func TestHistoryCollectorOnlyAdvanceRetainsPublishedOverlay(t *testing.T) {
	_, store := historyReviewFixture(t)
	start := time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
	attempt := usage.Attempt{ID: "transcript-history:one", Operation: historyOperation, ReservedAt: start}
	codes := []string{}
	digest := "0000000000000000000000000000000000000000000000000000000000000000"
	oldPass := &edge.HistoryPass{State: "complete", ErrorCodes: []string{}, StartedAt: start, FinishedAt: start}
	journal := edge.Journal{History: oldPass, Attempts: []usage.Attempt{attempt}, HistoryPublish: &edge.HistoryPublishAttempt{
		At: start, SourceTime: &start, ViewPass: oldPass, ViewErrorCodes: &codes, ViewSHA256: digest,
	}}
	finishHistory(usage.Result{}, attempt, start.Add(time.Second), journal, store,
		&edge.HistoryPass{State: "partial", More: true, ErrorCodes: []string{"cache_read"}, StartedAt: start, FinishedAt: start.Add(time.Second)})
	got, err := store.LoadJournal()
	if err != nil || got.HistoryPublish == nil || got.HistoryPublish.ViewPass == nil || got.HistoryPublish.ViewPass.State != "complete" || got.HistoryPublish.ViewErrorCodes == nil || len(*got.HistoryPublish.ViewErrorCodes) != 0 || got.HistoryPublish.ViewSHA256 != digest {
		t.Fatalf("collector changed publication A: %+v, %v", got.HistoryPublish, err)
	}
	if got.History == nil || got.History.State != "partial" || !got.History.More {
		t.Fatalf("collection B did not advance independently: %+v", got.History)
	}
}

func TestHistoryPassPersistsCountersWithoutRawErrors(t *testing.T) {
	_, store := historyReviewFixture(t)
	start := time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
	attempt := usage.Attempt{ID: "transcript-history:one", Operation: historyOperation,
		Key: usage.Account{Provider: historyProvider, Home: historyHome}, ReservedAt: start, Interval: time.Minute}
	stats := historyStats{files: 9, reused: 7, appended: 2, rebuilt: 1, bytesRead: 42, unknown: 3, skipped: 1, more: true}
	got := usage.Result{Failures: []usage.Fact[usage.Failure]{{Value: usage.Failure{Code: usage.FailUnsupportedVersion, Detail: "raw reader diagnostic"}}}}
	finishHistory(got, attempt, start.Add(time.Second), edge.Journal{Attempts: []usage.Attempt{attempt}}, store, historyPassSummary(got, stats, start, start.Add(time.Second)))
	journal, err := store.LoadJournal()
	if err != nil || journal.History == nil {
		t.Fatalf("history pass was not retained: %+v, %v", journal.History, err)
	}
	pass := *journal.History
	if pass.State != "partial" || pass.FilesDiscovered != 9 || pass.FilesRead != 3 || pass.FilesReused != 7 || pass.BytesRead != 42 ||
		pass.UnknownVersionResponses != 3 || pass.MalformedRows != 1 || !pass.More || !pass.StartedAt.Equal(start) || !pass.FinishedAt.Equal(start.Add(time.Second)) {
		t.Fatalf("persisted pass = %+v", pass)
	}
	if len(pass.ErrorCodes) != 1 || pass.ErrorCodes[0] != "unsupported_version" {
		t.Fatalf("normalized error codes = %v", pass.ErrorCodes)
	}
	encoded, err := json.Marshal(pass)
	if err != nil || strings.Contains(string(encoded), "raw reader diagnostic") {
		t.Fatalf("raw diagnostic entered the persisted pass: %s, %v", encoded, err)
	}
}

func TestHistoryPassSummarySeparatesPartialAndFailed(t *testing.T) {
	start := time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name  string
		code  string
		stats historyStats
		want  string
	}{
		{name: "deadline", code: usage.FailCacheRead, stats: historyStats{more: true}, want: "partial"},
		{name: "partial source read", code: usage.FailCacheRead, stats: historyStats{errors: 1, more: true}, want: "partial"},
		{name: "capacity", code: usage.FailCacheWrite, stats: historyStats{full: true, unindexed: 20}, want: "partial"},
		{name: "hard failure", code: usage.FailCacheRead, want: "failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := infraFailure(test.code, errors.New("source failed"))
			pass := historyPassSummary(got, test.stats, start, start.Add(time.Second))
			if pass.State != test.want {
				t.Fatalf("state = %q, want %q", pass.State, test.want)
			}
			if pass.Validate() != nil {
				t.Fatalf("summary is not a valid persisted pass: %+v", pass)
			}
			pass.ErrorCodes = []string{"/untrusted/error.txt"}
			if err := pass.Validate(); err == nil {
				t.Fatal("a raw error-code field was accepted")
			}
		})
	}
}

func TestHistoryPassAllowsEmptyErrors(t *testing.T) {
	pass := historyPassSummary(usage.Result{}, historyStats{}, time.Now().UTC(), time.Now().UTC())
	if pass.ErrorCodes == nil || pass.State != "complete" {
		t.Fatalf("complete pass = %+v", pass)
	}
	if err := pass.Validate(); err != nil {
		t.Fatal(err)
	}
}
