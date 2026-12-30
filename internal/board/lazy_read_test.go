package board

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// r414: a default board read exhausted its deadline reopening unprinted history.
func TestPlainBoardReadsOnlyPrintedEvidence(t *testing.T) {
	store, project := acquisitionTestStore(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	acq := Acquisition{ProjectID: project, Input: Input{Dir: store.BaseRoot}}
	for i := range 12 {
		entry := thread.Entry{ID: fmt.Sprintf("request-%d", i), Thread: "review", From: "worker", To: []string{"user"}, Kind: "review_request", Subject: "Review work", Body: "Please review the change.", Created: now.Format(time.RFC3339Nano)}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		acq.Evidence = append(acq.Evidence, raw)
		acq.Messages = append(acq.Messages, MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(raw)))
	}
	if err := store.Commit(context.Background(), acq); err != nil {
		t.Fatal(err)
	}

	// Successful cold reads populate the existing evidence memo. Count only
	// this store's files, independently of other readers in this process.
	paths := make([]string, 0, len(acq.Messages))
	evidenceMemo.Lock()
	for _, m := range acq.Messages {
		path := filepath.Join(store.Dir, "evidence", m.EvidenceHash+".json")
		paths = append(paths, path)
		delete(evidenceMemo.m, path)
	}
	evidenceMemo.Unlock()

	state, err := store.ReadView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	model := state.ProjectSummary(DefaultConfig(), now, "test", Freshness{})
	var out strings.Builder
	if err := WriteText(&out, model); err != nil {
		t.Fatal(err)
	}
	if err := state.EvidenceError(); err != nil {
		t.Fatal(err)
	}
	if requestCount(model) != len(paths) || out.Len() == 0 {
		t.Fatal("published requests missing from board")
	}
	evidenceMemo.Lock()
	for _, path := range paths {
		if _, opened := evidenceMemo.m[path]; opened {
			t.Errorf("plain board opened unprinted evidence %s", filepath.Base(path))
		}
	}
	evidenceMemo.Unlock()

	// A reader that holds the evidence of one rendering decodes nothing
	// again in the next one.
	hold := NewEvidenceHold()
	full := model
	if err := state.HoldEvidence(hold).FillModel(t.Context(), &full, true); err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	evidenceMemo.Lock()
	for _, path := range paths {
		if evidenceMemo.m[path].entry.Value() == nil {
			t.Errorf("held evidence %s must be read again", filepath.Base(path))
		}
	}
	evidenceMemo.Unlock()

	// The complete model prints those bodies. Swapping the evidence of
	// even one printed request must refuse the export and name the request.
	if err := os.WriteFile(paths[0], []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	publicKey := publicMessageKey(acq.Messages[0].Key, testLabelKey)
	if err := state.ViewContext(t.Context()).HoldEvidence(hold).FillModel(t.Context(), &model, true); err == nil || !strings.Contains(err.Error(), publicKey) || strings.Contains(err.Error(), acq.Messages[0].Key) {
		t.Fatalf("full board with damaged printed evidence did not name only the public key: %v", err)
	}
}
