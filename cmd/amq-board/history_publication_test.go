package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

type historyWriteRefusal struct {
	edge.HistoryViewPersistence
	fail bool
}

func (s *historyWriteRefusal) SaveHistoryView(data []byte) error {
	if s.fail {
		return errors.New("forced view write failure")
	}
	return s.HistoryViewPersistence.SaveHistoryView(data)
}

func TestHistoryPublicationRecordsFailedWriteAndRecovery(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := usagecache.New(filepath.Join(home, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := root.History()
	if err != nil {
		t.Fatal(err)
	}
	base := history.(edge.HistoryViewPersistence)
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	previous := boardusage.HistoryViewSnapshot{Schema: boardusage.HistoryViewSchema,
		Merge:      boardusage.HistoryMerge{Buckets: []boardusage.HistoryBucket{}, Stats: boardusage.HistoryMergeStats{Revision: 1}},
		SourceTime: at.Add(-time.Hour), ErrorCodes: []string{}}
	data, err := boardusage.EncodeHistoryView(previous)
	if err != nil {
		t.Fatal(err)
	}
	if err := base.SaveHistoryView(data); err != nil {
		t.Fatal(err)
	}
	store := &historyWriteRefusal{HistoryViewPersistence: base, fail: true}
	source := filepath.Join(home, "transcripts")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	fx := edge.Effects{
		Clock: func() time.Time { return at },
		Command: func(context.Context, edge.Command) edge.CommandReply {
			t.Fatal("history publication started a provider command")
			return edge.CommandReply{}
		},
		Store: root, History: boardusage.NewHistoryDecoder(),
	}
	cfg := boardusage.Config{Homes: map[string][]string{boardusage.Claude: {source}}}
	publisher := &historyPublisher{}
	if err := publisher.publishHistoryView(context.Background(), cfg, fx, store); err == nil || !strings.Contains(err.Error(), "forced view write failure") {
		t.Fatalf("forced view write did not surface its error: %v", err)
	}
	journal, err := store.LoadJournal()
	if err != nil {
		t.Fatal(err)
	}
	if journal.HistoryPublish == nil || !journal.HistoryPublish.At.Equal(at) || journal.HistoryPublish.ErrorCode != "history_write" {
		t.Fatalf("failed publication was not recorded: %+v", journal.HistoryPublish)
	}
	if journal.History == nil || journal.History.State != "complete" {
		t.Fatalf("recording publication replaced the last pass: %+v", journal.History)
	}
	view, err := loadHistoryView(store)
	if err != nil || view == nil || !view.SourceTime.Equal(previous.SourceTime) {
		t.Fatalf("failed write superseded last good data: %+v, %v", view, err)
	}
	store.fail = false
	at = at.Add(time.Minute)
	if err := publisher.publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	journal, err = store.LoadJournal()
	if err != nil || journal.HistoryPublish == nil || !journal.HistoryPublish.At.Equal(at) || journal.HistoryPublish.ErrorCode != "" {
		t.Fatalf("healthy publication did not clear the prior failed write: %+v, %v", journal.HistoryPublish, err)
	}
}
