package collect

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

type historyCapacityScaleStore struct {
	edge.HistoryPersistence
	source                            map[string]edge.HistoryFile
	fullWrites, folderLists, recovers int
}

func (s *historyCapacityScaleStore) SaveIndex(index edge.HistoryIndex) error {
	if index.Full {
		s.fullWrites++
		if s.fullWrites > 1 {
			return errors.New("capacity recovery required more than one write")
		}
	}
	return s.HistoryPersistence.SaveIndex(index)
}

func (s *historyCapacityScaleStore) RecoverRecords(ctx context.Context, after string, budget *int64, indexed map[string]edge.HistoryFile) (map[string]edge.HistoryFile, string, bool, int, int, error) {
	s.recovers++
	if budget == nil {
		return nil, after, false, 0, 0, errors.New("history scale fixture requires a budget")
	}
	// The source map is an immutable fixture; the collector only reads it.
	*budget -= int64(len(s.source)) * 2 * 1024
	return s.source, "", false, 0, 0, ctx.Err()
}

func (s *historyCapacityScaleStore) StatRecord(path string) (int64, int64, error) {
	file, ok := s.source[path]
	if !ok {
		return 0, 0, os.ErrNotExist
	}
	return file.RecordSize, file.RecordMtimeNS, nil
}

func (s *historyCapacityScaleStore) CountUnindexedRecords(ctx context.Context, indexed map[string]edge.HistoryFile) (int, error) {
	s.folderLists++
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return len(s.source) - len(indexed), nil
}

func TestHistoryCapacityRecoversLargeFileSetWithOneWrite(t *testing.T) {
	_, base := historyReviewFixture(t)
	const newFiles = 33500
	knownPath := "/work/known.jsonl"
	known := historyReviewRecord(knownPath)
	known.File.RecordSize, known.File.RecordMtimeNS = 1400, 1
	if err := base.SaveRecord(known); err != nil {
		t.Fatal(err)
	}
	if err := base.SaveIndex(edge.HistoryIndex{Pending: true, Recovery: &edge.HistoryRecovery{}, Files: map[string]edge.HistoryFile{knownPath: known.File}}); err != nil {
		t.Fatal(err)
	}
	padding := strings.Repeat("n", 1024)
	source := make(map[string]edge.HistoryFile, newFiles+1)
	source[knownPath] = known.File
	for i := 0; i < newFiles; i++ {
		path := fmt.Sprintf("/work/records/%05d.jsonl", i)
		record := historyReviewRecord(path)
		record.File.Cwd = padding
		record.File.RecordSize, record.File.RecordMtimeNS = 1400, 1
		source[path] = record.File
	}
	store := &historyCapacityScaleStore{HistoryPersistence: base, source: source}
	stats, err := historyReviewPass(t, History{Bytes: 96 << 20}, store, boardusage.NewHistoryDecoder(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	index, err := store.LoadIndex()
	if err != nil || !index.Full || index.Pending || stats.unindexed != newFiles+1-len(index.Files) {
		t.Fatalf("large capacity checkpoint: stats=%+v full=%t pending=%t files=%d writes=%d recoveries=%d error=%v", stats, index.Full, index.Pending, len(index.Files), store.fullWrites, store.recovers, err)
	}
	if _, ok := index.Files[knownPath]; !ok {
		t.Fatal("a new path displaced the previously indexed path")
	}
	if _, ok := index.Files[fmt.Sprintf("/work/records/%05d.jsonl", newFiles-1)]; ok {
		t.Fatal("the final new path survived the retained prefix")
	}
	if store.fullWrites != 1 || store.folderLists != 1 || store.recovers != 1 {
		t.Fatalf("capacity work required %d writes, %d directory lists, and %d recoveries, want one each", store.fullWrites, store.folderLists, store.recovers)
	}
}
