package collect

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func TestHistoryCapacityLeavesHeadroomAndDropsOldest(t *testing.T) {
	dir, base := historyReviewFixture(t)
	home := filepath.Join(dir, "claude")
	anchor := "/work/old-anchor.jsonl"
	files := map[string]edge.HistoryFile{
		anchor: {Harness: "claude", Missing: true, Cursor: edge.HistoryCursor{Size: 1, Offset: 1, MtimeNS: 1}},
	}
	for i := 0; i < 5; i++ {
		path := fmt.Sprintf("%s/projects/demo/grow-%02d.jsonl", home, i)
		files[path] = edge.HistoryFile{Harness: "claude", Missing: true, Cursor: edge.HistoryCursor{Size: 1, Offset: 1, MtimeNS: int64(1000 + i)}}
	}
	index := edge.HistoryIndex{Schema: 1, Full: true, Files: files}
	encoded, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	anchorFile := index.Files[anchor]
	anchorFile.Cwd = strings.Repeat("x", edge.HistoryIndexLimit*89/100-len(encoded)-1)
	if anchorFile.Cwd == "" {
		t.Fatal("capacity fixture cannot establish its baseline")
	}
	index.Files[anchor] = anchorFile
	for path, file := range index.Files {
		record := historyReviewRecord(path)
		record.File = file
		record.Fingerprint, record.File.Fingerprint = "retained", "retained"
		if err := base.SaveRecord(record); err != nil {
			t.Fatal(err)
		}
		size, mtime, err := base.StatRecord(path)
		if err != nil {
			t.Fatal(err)
		}
		file.RecordSize, file.RecordMtimeNS = size, mtime
		index.Files[path] = file
	}
	if err := base.SaveIndex(index); err != nil {
		t.Fatal(err)
	}
	measure := func(next edge.HistoryIndex) int {
		data, err := json.Marshal(next)
		if err != nil {
			t.Fatal(err)
		}
		return len(data) + 1
	}
	if size := measure(index); size >= historyHighWater || size < historyHighWater*88/100 {
		t.Fatalf("baseline must sit below high water: %d bytes", size)
	}
	for i := 0; i < 5; i++ {
		path := fmt.Sprintf("%s/projects/demo/grow-%02d.jsonl", home, i)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		header := `{"sessionId":"session-` + fmt.Sprint(i) + `","cwd":"/work/` + strings.Repeat("c", 320<<10) + `","type":"progress","timestamp":"2026-12-08T10:00:00Z"}` + "\n"
		if err := os.WriteFile(path, []byte(header+historyCursorFixture(fmt.Sprintf("grow-%02d", i))), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store := &historyReviewStore{HistoryPersistence: base}
	now := time.Now()
	config := History{Homes: map[string][]string{"claude": {home}}, Bytes: 64 << 20}
	if _, err := historyReviewPass(t, config, store, boardusage.NewHistoryDecoder(), now); err != nil {
		t.Fatalf("known growth must not fail a save for size: %v", err)
	}
	index, err = store.LoadIndex()
	if err != nil || index.Pending || !index.Full {
		t.Fatalf("capacity checkpoint: %+v, %v", index, err)
	}
	if size := measure(index); size > historyLowWater {
		t.Fatalf("capacity checkpoint did not reach low water: %d bytes", size)
	}
	if _, ok := index.Files[anchor]; ok {
		t.Fatal("oldest known path survived the high-water trim")
	}
	for i := 0; i < 5; i++ {
		path := fmt.Sprintf("%s/projects/demo/grow-%02d.jsonl", home, i)
		if _, ok := index.Files[path]; !ok {
			t.Fatalf("growing known path was not retained: %s", path)
		}
	}
	if _, found, err := store.LoadRecord(anchor); err != nil || !found {
		t.Fatalf("capacity trim deleted the retained record: found=%t err=%v", found, err)
	}
	if index.UnindexedFiles != 1 {
		t.Fatalf("unindexed files = %d, want 1", index.UnindexedFiles)
	}
	for pass := 0; pass < 3; pass++ {
		revision, writes := index.Revision, store.saveIndexNs
		stats, passErr := historyReviewPass(t, config, store, boardusage.NewHistoryDecoder(), now)
		index, err = store.LoadIndex()
		if passErr != nil || err != nil || stats.bytesRead != 0 || index.Revision != revision || store.saveIndexNs != writes {
			t.Fatalf("idle pass %d rewrote history: stats=%+v index=%+v writes=%d err=%v/%v", pass+1, stats, index, store.saveIndexNs-writes, passErr, err)
		}
	}
}
