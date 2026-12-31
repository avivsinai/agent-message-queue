package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/collect"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// steadyCountingStore forwards the streaming view methods the publisher's
// splice path needs, and counts record loads.
type steadyCountingStore struct {
	edge.HistoryViewPersistence
	recordLoads int
	// recordsSettled models the interval between collection and each merge.
	// Real identities still select the changed records.
	recordsSettled bool
}

func (s *steadyCountingStore) LoadRecord(path string) (edge.HistoryRecord, bool, error) {
	s.recordLoads++
	return s.HistoryViewPersistence.LoadRecord(path)
}

func (s *steadyCountingStore) VersionRecord(path string) (edge.HistoryRecordVersion, error) {
	version, err := s.HistoryViewPersistence.(edge.HistoryRecordVersioner).VersionRecord(path)
	if s.recordsSettled {
		// File ctime cannot be advanced portably; every other identity field is real.
		version.Versioned = version.Present
	}
	return version, err
}

func (s *steadyCountingStore) SaveHistoryViewStream(w func(io.Writer) error) ([32]byte, error) {
	type streamer interface {
		SaveHistoryViewStream(func(io.Writer) error) ([32]byte, error)
	}
	if st, ok := s.HistoryViewPersistence.(streamer); ok {
		return st.SaveHistoryViewStream(w)
	}
	return [32]byte{}, errors.New("stream save unsupported")
}

func (s *steadyCountingStore) LoadMergeState() ([]byte, bool) {
	return s.HistoryViewPersistence.(historyStateStore).LoadMergeState()
}

func (s *steadyCountingStore) SaveMergeState(write func(io.Writer) error) error {
	return s.HistoryViewPersistence.(historyStateStore).SaveMergeState(write)
}

func (s *steadyCountingStore) LoadModelCostHistory(project string) ([]byte, bool) {
	return s.HistoryViewPersistence.(modelCostHistoryPersistence).LoadModelCostHistory(project)
}

func (s *steadyCountingStore) SaveModelCostHistory(project string, data []byte) error {
	return s.HistoryViewPersistence.(modelCostHistoryPersistence).SaveModelCostHistory(project, data)
}

func (s *steadyCountingStore) LoadIndexMeta() (edge.HistoryIndex, error) {
	return s.HistoryViewPersistence.(interface {
		LoadIndexMeta() (edge.HistoryIndex, error)
	}).LoadIndexMeta()
}

func (s *steadyCountingStore) OpenHistoryView() (io.ReadCloser, error) {
	type opener interface {
		OpenHistoryView() (io.ReadCloser, error)
	}
	if st, ok := s.HistoryViewPersistence.(opener); ok {
		return st.OpenHistoryView()
	}
	return nil, errors.New("open view unsupported")
}

// TestHistoryPublicationSteadyPassesAvoidFullMerge: steady passes over a
// large store — one transcript that grows, and a subagent transcript that
// repeats a parent row — must arm the incremental merge and load a bounded
// number of records, not rescan the store. Each pass is a new publisher, as
// each pass of a watch is a new process. A damaged saved state costs one full
// merge and changes no figure.
func TestHistoryPublicationSteadyPassesAvoidFullMerge(t *testing.T) {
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
	at := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	source := filepath.Join(home, "transcripts")
	const n = 120
	line := func(i int) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":"%s","sessionId":"s%03d","cwd":"/work/demo","version":"2.1.300","requestId":"r%03d","message":{"id":"m%03d","model":"claude-sonnet-4-6","usage":{"input_tokens":1000,"output_tokens":100}}}`+"\n",
			at.Add(time.Duration(i)*time.Second).UTC().Format(time.RFC3339Nano), i, i, i)
	}
	// The conversations of one project: a small part of the machine's history.
	responseFilter := boardusage.HistoryResponseFilter{Windows: map[boardusage.SessionRef][]boardusage.HistoryWindow{}}
	for _, id := range []string{"s000", "s005", "s120"} {
		responseFilter.Windows[boardusage.SessionRef{Harness: boardusage.Claude, ID: id}] = []boardusage.HistoryWindow{{}}
	}
	for i := 0; i < n; i++ {
		path := filepath.Join(source, "projects", "projA", fmt.Sprintf("s%03d.jsonl", i))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(line(i)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store := &steadyCountingStore{HistoryViewPersistence: base, recordsSettled: true}
	fx := edge.Effects{Clock: func() time.Time { return at }, Command: func(context.Context, edge.Command) edge.CommandReply { return edge.CommandReply{} },
		Store: root, History: boardusage.NewHistoryDecoder()}
	cfg := boardusage.Config{Homes: map[string][]string{boardusage.Claude: {source}}}
	req := limitsRequest(cfg, serveLimitsDeadline)
	req.Claude, req.Codex = collect.Claude{}, collect.Codex{}
	collect.Run(context.Background(), req, fx)
	// The store wrapper models each collection's settle interval without
	// changing record identities or the merge assertions.
	if err := (&historyPublisher{modelCost: &modelCostRequest{project: "first", filter: responseFilter}}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	// Steady pass: grow one transcript; the collector rewrites its record.
	parentPath := filepath.Join(source, "projects", "projA", "s005.jsonl")
	extra := fmt.Sprintf(`{"type":"assistant","timestamp":"%s","sessionId":"s005","cwd":"/work/demo","version":"2.1.300","requestId":"r9000","message":{"id":"m9000","model":"claude-sonnet-4-6","usage":{"input_tokens":1100,"output_tokens":100}}}`+"\n",
		at.Add(6*time.Minute).UTC().Format(time.RFC3339Nano))
	f, err := os.OpenFile(parentPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(extra); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	at = at.Add(6 * time.Minute)
	store.recordLoads = 0
	if err := (&historyPublisher{modelCost: &modelCostRequest{project: "first", filter: responseFilter}}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	t.Logf("steady pass record loads: %d for %d records", store.recordLoads, n)
	if store.recordLoads > 20 {
		t.Fatalf("steady pass loaded %d records; a full merge would load %d", store.recordLoads, n)
	}
	// Field repetition: a subagent transcript repeats the parent's row
	// verbatim. Its holder (the parent, same session) is inside the
	// incremental selection, so the pass must still arm.
	sub := fmt.Sprintf(`{"type":"assistant","timestamp":"%s","sessionId":"s005","cwd":"/work/demo","version":"2.1.300","requestId":"r005","message":{"id":"m005","model":"claude-sonnet-4-6","usage":{"input_tokens":1000,"output_tokens":100}}}`+"\n",
		at.Add(5*time.Second).UTC().Format(time.RFC3339Nano))
	subPath := filepath.Join(source, "projects", "projA", "s005", "subagents", "agent-abc123.jsonl")
	if err := os.MkdirAll(filepath.Dir(subPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subPath, []byte(sub), 0o600); err != nil {
		t.Fatal(err)
	}
	at = at.Add(6 * time.Minute)
	store.recordLoads = 0
	if err := (&historyPublisher{modelCost: &modelCostRequest{project: "first", filter: responseFilter}}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	t.Logf("subagent-copy pass record loads: %d for %d records", store.recordLoads, n)
	if store.recordLoads > 20 {
		t.Fatalf("subagent-copy pass loaded %d records; a full merge would load %d", store.recordLoads, n)
	}
	// Round 2 review: a delta can add a cross-session duplicate holder. Both
	// holders enter this delta, so the sidecar must retain one global winner
	// and the changed session's unique rows without rebuilding other sessions.
	secondExtra := fmt.Sprintf(`{"type":"assistant","timestamp":"%s","sessionId":"s005","cwd":"/work/demo","version":"2.1.300","requestId":"r9001","message":{"id":"m9001","model":"claude-sonnet-4-6","usage":{"input_tokens":1200,"output_tokens":100}}}`+"\n",
		at.Add(time.Minute).UTC().Format(time.RFC3339Nano))
	f, err = os.OpenFile(parentPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(secondExtra); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	// The newer timestamp makes the s120 holder the global winner. Request and
	// message IDs still name the same response as the original s005 row.
	crossOriginal := fmt.Sprintf(`{"type":"assistant","timestamp":"%s","sessionId":"s120","cwd":"/work/demo","version":"2.1.300","requestId":"r005","message":{"id":"m005","model":"claude-sonnet-4-6","usage":{"input_tokens":1000,"output_tokens":100}}}`+"\n",
		at.Add(2*time.Minute).UTC().Format(time.RFC3339Nano))
	crossPath := filepath.Join(source, "projects", "projA", "s120.jsonl")
	if err := os.WriteFile(crossPath, []byte(crossOriginal), 0o600); err != nil {
		t.Fatal(err)
	}
	at = at.Add(6 * time.Minute)
	store.recordLoads = 0
	if err := (&historyPublisher{modelCost: &modelCostRequest{project: "first", filter: responseFilter}}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	if store.recordLoads > 20 {
		t.Fatalf("cross-session duplicate pass loaded %d records; a full merge would load %d", store.recordLoads, n)
	}
	view, err := loadHistoryView(base)
	if err != nil || view == nil || view.Merge.Stats.Rows != n+2 {
		t.Fatalf("view after both passes = %+v, %v", view, err)
	}
	refs := slices.Collect(maps.Keys(responseFilter.Windows))
	answer := func(project string) map[boardusage.SessionRef][]edge.HistoryLine {
		t.Helper()
		document, found := loadModelCostHistoryDocument(store, project)
		if !found {
			t.Fatalf("project %q has no usage answer", project)
		}
		rows, _ := document.answer(refs, cfg.Prices, at)
		return rows
	}
	published := answer("first")
	changed := published[boardusage.SessionRef{Harness: boardusage.Claude, ID: "s005"}]
	unchanged := published[boardusage.SessionRef{Harness: boardusage.Claude, ID: "s000"}]
	crossSession := published[boardusage.SessionRef{Harness: boardusage.Claude, ID: "s120"}]
	if len(changed) != 2 || len(unchanged) != 1 || len(crossSession) != 1 {
		t.Fatalf("incremental sidecar changed=%d unchanged=%d cross-session=%d rows; want 2, 1 and 1", len(changed), len(unchanged), len(crossSession))
	}

	state := filepath.Join(home, "usage", "history-v1", "merge.state")
	data, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)/2] ^= 0xff
	if err := os.WriteFile(state, data, 0o600); err != nil {
		t.Fatal(err)
	}
	store.recordLoads = 0
	if err := (&historyPublisher{modelCost: &modelCostRequest{project: "first", filter: responseFilter}}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	full, err := loadHistoryView(base)
	if err != nil || full == nil || store.recordLoads < n {
		t.Fatalf("damaged state: %d record loads, want a full merge of %d; view %+v, %v", store.recordLoads, n, full, err)
	}
	if full.Merge.Stats.Rows != view.Merge.Stats.Rows || !reflect.DeepEqual(full.Merge.Buckets, view.Merge.Buckets) {
		t.Fatalf("damaged state changed the figures:\n%+v\nwant\n%+v", full.Merge.Buckets, view.Merge.Buckets)
	}
	if rebuilt := answer("first"); !reflect.DeepEqual(rebuilt, published) {
		t.Fatal("the answer after a full merge differs from the answer after a delta merge")
	}

	// Field defect: the state of one project made the next pass of another
	// project merge in full. A pass of a second project stays small and keeps
	// the answer of the first.
	narrowExtra := fmt.Sprintf(`{"type":"assistant","timestamp":"%s","sessionId":"s000","cwd":"/work/demo","version":"2.1.300","requestId":"r9002","message":{"id":"m9002","model":"claude-sonnet-4-6","usage":{"input_tokens":1300,"output_tokens":100}}}`+"\n",
		at.Add(time.Minute).UTC().Format(time.RFC3339Nano))
	narrowPath := filepath.Join(source, "projects", "projA", "s000.jsonl")
	f, err = os.OpenFile(narrowPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(narrowExtra); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	at = at.Add(6 * time.Minute)
	narrowFilter := boardusage.HistoryResponseFilter{Windows: map[boardusage.SessionRef][]boardusage.HistoryWindow{
		{Harness: boardusage.Claude, ID: "s000"}: {{}},
	}}
	store.recordLoads = 0
	if err := (&historyPublisher{modelCost: &modelCostRequest{project: "narrow", filter: narrowFilter}}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	if store.recordLoads > 20 {
		t.Fatalf("pass of a second project loaded %d records; a full merge would load %d", store.recordLoads, n+1)
	}
	if narrow := answer("narrow"); len(narrow) != 1 || len(narrow[boardusage.SessionRef{Harness: boardusage.Claude, ID: "s000"}]) != 2 {
		t.Fatalf("answer of the second project = %+v", narrow)
	}
	if !reflect.DeepEqual(answer("first"), published) {
		t.Fatal("the pass of a second project changed the answer of the first")
	}
}
