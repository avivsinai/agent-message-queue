package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const modelCostNativeFixture = "native-private-exact-task-cost"

func modelCostHistoryFixture(t *testing.T) (edge.HistoryViewPersistence, string, time.Time) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "usage")
	root, err := usagecache.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := root.History()
	if err != nil {
		t.Fatal(err)
	}
	view, ok := store.(edge.HistoryViewPersistence)
	if !ok {
		t.Fatal("history store does not expose its view interface")
	}
	at := time.Date(2026, 12, 10, 8, 7, 6, 500, time.UTC)
	file := usagecache.HistoryFile{Harness: boardusage.Claude, Session: modelCostNativeFixture,
		Cwd: "/work/private", Fingerprint: "exact-task-cost", Cursor: usagecache.HistoryCursor{Size: 1, Offset: 1}}
	recorded := 1.25
	record := usagecache.HistoryRecord{Path: "/work/native-private.jsonl", Fingerprint: file.Fingerprint, File: file,
		Strings: []string{modelCostNativeFixture, "/work/private", "claude-sonnet-4-6"},
		Rows: []usagecache.HistoryRow{{Hash: 99, At: at.UnixNano(), Refs: [3]uint32{0, 1, 2},
			Counts: [5]int64{20, 2, 0, 0, 0}, Cost: &recorded, CostKind: 2}}}
	if err := store.SaveRecord(record); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: map[string]usagecache.HistoryFile{record.Path: file}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJournal(edge.Journal{History: &edge.HistoryPass{State: "complete", StartedAt: at.Add(-time.Second), FinishedAt: at, ErrorCodes: []string{}}}); err != nil {
		t.Fatal(err)
	}
	return view, dir, at
}

func modelCostTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if rel != "." {
				out[rel+string(os.PathSeparator)] = "directory"
			}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[rel] = string(data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func readModelCostHistoryForTest(store edge.HistoryPersistence, merger *boardusage.HistoryMerger) (modelCostHistory, error) {
	ref := boardusage.SessionRef{Harness: boardusage.Claude, ID: modelCostNativeFixture}
	filter := boardusage.HistoryResponseFilter{Windows: map[boardusage.SessionRef][]boardusage.HistoryWindow{ref: {{}}}}
	return readModelCostHistory(store, boardusage.Prices{}, merger, filter)
}

func TestReadModelCostHistoryUsesExactRowsWithoutWriting(t *testing.T) {
	store, dir, at := modelCostHistoryFixture(t)
	before := modelCostTree(t, dir)
	history, err := readModelCostHistoryForTest(store, nil)
	if err != nil || history.partial || history.merger == nil {
		t.Fatalf("history = %#v, %v", history, err)
	}
	rows := history.rows[boardusage.SessionRef{Harness: boardusage.Claude, ID: modelCostNativeFixture}]
	if len(rows) != 1 || !rows[0].At.Equal(at) || rows[0].Counts.Cost == nil || *rows[0].Counts.Cost != 1.25 || rows[0].Counts.CostKind != "provider-billed" {
		t.Fatalf("exact rows = %+v", rows)
	}
	if _, err := readModelCostHistoryForTest(store, history.merger); err != nil {
		t.Fatal(err)
	}
	if after := modelCostTree(t, dir); !reflect.DeepEqual(before, after) {
		t.Fatal("read-only history adapter changed stored files")
	}
}

func TestReadModelCostHistoryMarksIncompleteEvidence(t *testing.T) {
	t.Run("pending index", func(t *testing.T) {
		store, _, _ := modelCostHistoryFixture(t)
		index, err := store.LoadIndex()
		if err != nil {
			t.Fatal(err)
		}
		index.Pending = true
		if err := store.SaveIndex(index); err != nil {
			t.Fatal(err)
		}
		history, err := readModelCostHistoryForTest(store, nil)
		if err != nil || !history.partial || len(history.rows) != 0 {
			t.Fatalf("pending history = %#v, %v", history, err)
		}
	})
	t.Run("partial pass", func(t *testing.T) {
		store, _, at := modelCostHistoryFixture(t)
		if err := store.SaveJournal(edge.Journal{History: &edge.HistoryPass{State: "partial", StartedAt: at.Add(-time.Second), FinishedAt: at, ErrorCodes: []string{}}}); err != nil {
			t.Fatal(err)
		}
		history, err := readModelCostHistoryForTest(store, nil)
		if err != nil || !history.partial || len(history.rows) != 1 {
			t.Fatalf("partial-pass history = %#v, %v", history, err)
		}
	})
	t.Run("capacity subset", func(t *testing.T) {
		store, _, _ := modelCostHistoryFixture(t)
		index, err := store.LoadIndex()
		if err != nil {
			t.Fatal(err)
		}
		index.Full = true
		if err := store.SaveIndex(index); err != nil {
			t.Fatal(err)
		}
		history, err := readModelCostHistoryForTest(store, nil)
		if err != nil || !history.partial {
			t.Fatalf("capacity-limited history = %#v, %v", history, err)
		}
	})
	t.Run("missing store", func(t *testing.T) {
		history, err := readModelCostHistoryForTest(nil, nil)
		if err == nil || !history.partial || history.rows != nil {
			t.Fatalf("missing history = %#v, %v", history, err)
		}
	})
}

func modelCostHistoryForNativeRows(t *testing.T, rows map[string][]usagecache.HistoryRow, finished time.Time) edge.HistoryViewPersistence {
	t.Helper()
	root, err := usagecache.New(filepath.Join(t.TempDir(), "usage"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := root.History()
	if err != nil {
		t.Fatal(err)
	}
	view, ok := store.(edge.HistoryViewPersistence)
	if !ok {
		t.Fatal("history store does not expose its view interface")
	}
	files := map[string]usagecache.HistoryFile{}
	for native, nativeRows := range rows {
		path := "/work/" + native + ".jsonl"
		file := usagecache.HistoryFile{Harness: boardusage.Claude, Session: native, Cwd: "/work/private", Fingerprint: native + "-fingerprint", Cursor: usagecache.HistoryCursor{Size: 1, Offset: 1}}
		record := usagecache.HistoryRecord{Path: path, Fingerprint: file.Fingerprint, File: file,
			Strings: []string{native, "/work/private", "fixture-model"}, Rows: nativeRows}
		if err := store.SaveRecord(record); err != nil {
			t.Fatal(err)
		}
		files[path] = file
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: files}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJournal(edge.Journal{History: &edge.HistoryPass{State: "complete", StartedAt: finished.Add(-time.Second), FinishedAt: finished, ErrorCodes: []string{}}}); err != nil {
		t.Fatal(err)
	}
	return view
}

func TestModelCostHistoryPricesRealCLIProtocol(t *testing.T) {
	exe := buildAnswerCLI(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, ".agent-mail")
	hostile := filepath.Join(t.TempDir(), "hostile-root")
	t.Setenv("AM_ROOT", hostile)
	t.Setenv("AM_ME", "hostile")
	t.Setenv("AMQ_GLOBAL_ROOT", hostile)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	t.Setenv("PATH", filepath.Dir(exe)+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range []string{"AM_ROOT", "AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID", "AM_ME"} {
		value, present := os.LookupEnv(name)
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if present {
				_ = os.Setenv(name, value)
			} else {
				_ = os.Unsetenv(name)
			}
		})
	}
	run := func(args ...string) map[string]any {
		t.Helper()
		cmd := exec.Command(exe, args...)
		cmd.Dir = base
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("amq %v: %v: %s", args, err, output)
		}
		var result map[string]any
		if err := json.Unmarshal(output, &result); err != nil {
			t.Fatalf("amq %v output %q: %v", args, output, err)
		}
		return result
	}
	if output, err := exec.Command(exe, "init", "--root", root, "--agents", "lead,worker").CombinedOutput(); err != nil {
		t.Fatalf("amq init: %v: %s", err, output)
	}
	if err := os.WriteFile(filepath.Join(base, ".amqrc"), []byte("{\"root\":\".agent-mail\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resolved := run("env", "--json")
	if resolved["base_root"] != root {
		t.Fatalf("fixture resolved base_root = %#v, want %q", resolved["base_root"], root)
	}
	assigned := run("dispatch", "assign", "t-cli", "--root", root, "--me", "lead", "--to", "worker", "--body", "Build the protocol fixture.", "--tracker", "none", "--json")
	opener, _ := assigned["opener_id"].(string)
	if opener == "" {
		t.Fatalf("dispatch result has no opener: %#v", assigned)
	}
	delivered := run("reply", "--root", root, "--me", "worker", "--id", opener, "--kind", "status", "--labels", "done,task:t-cli", "--context", `{"event":"delivered","task":"t-cli","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","size":"S"}`, "--body", "Delivered.", "--notify", "passive", "--json")
	deliveryID, _ := delivered["id"].(string)
	if deliveryID == "" {
		t.Fatalf("delivery result has no ID: %#v", delivered)
	}
	run("reply", "--root", root, "--me", "lead", "--id", deliveryID, "--kind", "review_response", "--labels", "task:t-cli", "--context", `{"event":"reviewed","task":"t-cli","verdict":"pass","round":1,"findings":[],"false_done":false}`, "--body", "Passed.", "--notify", "passive", "--json")

	result, messages, _, _ := source.ReadHistory(t.Context(), board.Env{Dir: base, Now: time.Now, Run: execRunner{}}, root, nil, nil)
	if result.ReadFailed || len(messages) != 3 {
		t.Fatalf("real CLI history = %#v, messages=%d", result, len(messages))
	}
	byID := map[string]board.Message{}
	state := board.Snapshot{Schema: board.SnapshotSchema, BaseRoot: root, Messages: map[string]board.Message{}}
	for _, message := range messages {
		byID[message.ID] = message
		state.Messages[message.Key] = message
	}
	openerMessage, ok := byID[opener]
	if !ok || openerMessage.Context["task_ref"] != "t-cli" {
		t.Fatalf("dispatch opener did not retain task_ref: %#v", openerMessage)
	}
	delivery, ok := byID[deliveryID]
	if !ok || delivery.Context["task"] != "t-cli" || delivery.Context["event"] != "delivered" {
		t.Fatalf("delivered event did not retain its task binding: %#v", delivery)
	}
	var review board.Message
	for _, message := range messages {
		if message.Context["event"] == "reviewed" {
			review = message
		}
	}
	if review.ID == "" || review.Context["verdict"] != "pass" {
		t.Fatalf("reviewed event missing from real CLI history: %#v", review)
	}
	parseTime := func(message board.Message) time.Time {
		t.Helper()
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	openedAt, deliveredAt, reviewedAt := parseTime(openerMessage), parseTime(delivery), parseTime(review)
	if !openedAt.Before(deliveredAt) || !deliveredAt.Before(reviewedAt) {
		t.Fatalf("protocol timestamps are not ordered: %s %s %s", openedAt, deliveredAt, reviewedAt)
	}
	workerNative, leadNative := "native-cli-worker-private", "native-cli-lead-private"
	row := func(native string, at time.Time, usd float64) usagecache.HistoryRow {
		return usagecache.HistoryRow{Hash: uint64(at.UnixNano()), At: at.UnixNano(), Refs: [3]uint32{0, 1, 2},
			Counts: [5]int64{20, 2, 0, 0, 0}, Cost: &usd, CostKind: 2}
	}
	workerAt := openedAt.Add(deliveredAt.Sub(openedAt) / 3)
	leadAt := openedAt.Add(2 * deliveredAt.Sub(openedAt) / 3)
	finalReviewAt := deliveredAt.Add(reviewedAt.Sub(deliveredAt) / 2)
	historyStore := modelCostHistoryForNativeRows(t, map[string][]usagecache.HistoryRow{
		workerNative: {row(workerNative, workerAt, 2)},
		leadNative:   {row(leadNative, leadAt, 1), row(leadNative, finalReviewAt, 100)},
	}, reviewedAt)

	state.HistoryBaseline = openedAt.Add(-time.Second)
	state.Input.Results = []board.NamedResult{{Result: board.Result{
		Roster: []board.RosterEntry{{Handle: "worker", StartedAt: openedAt.Add(-time.Second)}, {Handle: "lead", StartedAt: openedAt.Add(-time.Second)}},
		AMQ: &board.AMQContext{Conversations: []board.Conversation{
			{Handle: "worker", Provider: boardusage.Claude, ID: workerNative, State: "ready"},
			{Handle: "lead", Provider: boardusage.Claude, ID: leadNative, State: "ready"},
		}},
	}}}
	state.ModelObservations = []boardusage.ModelObservation{
		{Handle: "worker", Harness: boardusage.Claude, ConversationID: workerNative, At: workerAt, Model: "fixture-model"},
		{Handle: "lead", Harness: boardusage.Claude, ConversationID: leadNative, At: leadAt, Model: "fixture-model"},
	}
	state, _, err = attachModelCostHistory(state, historyStore, boardusage.Prices{}, nil)
	if err != nil {
		t.Fatalf("native history: %v", err)
	}
	report, err := state.ModelHistory(openedAt.Add(-time.Second), reviewedAt.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Tasks) != 1 {
		t.Fatalf("real CLI tasks = %#v", report.Tasks)
	}
	task := report.Tasks[0]
	cost := task.Cost
	if task.Task != "t-cli" || task.Seat != "worker" || cost.USD == nil || *cost.USD != 3 || cost.AcceptedRows != 2 || cost.Status != "ok" || cost.Reason != "" {
		t.Fatalf("real CLI task cost = %#v, task=%#v", cost, task)
	}
}

func TestServeModelsUsesExactCostHistoryWithoutNativeIDs(t *testing.T) {
	historyStore, _, at := modelCostHistoryFixture(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	queueRoot := filepath.Join(base, ".agent-mail")
	state := modelsCommandSnapshot()
	state.Schema = board.SnapshotSchema
	state.BaseRoot = queueRoot
	state.HistoryBaseline = at.Add(-8 * 24 * time.Hour)
	state.PublishedAt = at.Add(time.Hour)
	state.Input.Results[0].Result.Roster = []board.RosterEntry{{Session: "fixture-coop", Handle: "fixture-coop-lead", StartedAt: at.Add(-time.Hour)}}
	state.Input.Results[0].Result.AMQ = &board.AMQContext{Conversations: []board.Conversation{{
		Session: "fixture-coop", Handle: "fixture-coop-lead", Provider: boardusage.Claude, ID: modelCostNativeFixture, State: "ready",
	}}}
	delivered := at.Add(10 * time.Minute)
	state.ModelObservations = []boardusage.ModelObservation{{Session: "fixture-coop", Handle: "fixture-coop-lead",
		Harness: boardusage.Claude, ConversationID: modelCostNativeFixture, At: delivered, Model: "fixture-model"}}
	var evidence [][]byte
	var messages []board.Message
	add := func(id, kind string, at time.Time, context map[string]any) {
		to := []string{"fixture-coop-lead"}
		if kind == "handoff" {
			// Model attribution distinguishes a builder handoff from a self-recorder event.
			to = []string{"fixture-reviewer"}
		}
		raw, err := json.Marshal(thread.Entry{ID: id, Thread: "fixture", From: "fixture-coop-lead",
			To: to, Kind: kind, Created: at.Format(time.RFC3339Nano), Context: context})
		if err != nil {
			t.Fatal(err)
		}
		entry := thread.Entry{}
		if err := json.Unmarshal(raw, &entry); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		message := board.MessageFromEntry(queueRoot, queueRoot, "fixture-coop", entry, hex.EncodeToString(sum[:]))
		state.Messages[message.Key] = message
		messages = append(messages, message)
		evidence = append(evidence, raw)
	}
	add("history-start", "note", at.Add(-8*24*time.Hour), nil)
	add("cost-assign", "status", at.Add(-10*time.Minute), map[string]any{"event": "assigned", "task": "t-server-cost"})
	add("cost-delivery", "handoff", delivered, map[string]any{"event": "delivered", "task": "t-server-cost", "sha": strings.Repeat("a", 40), "size": "S"})
	add("cost-review", "review_response", at.Add(20*time.Minute), map[string]any{"event": "reviewed", "task": "t-server-cost", "verdict": "pass", "round": 1, "false_done": false, "findings": []any{}})

	if err := fsq.EnsureRootDirs(queueRoot); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(queueRoot, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	record := team.Record{Schema: 1, Name: "fixture-coop", Repo: base, Session: "fixture-coop", State: "open",
		SubjectDigest: "sha256:" + strings.Repeat("b", 64), CreatedUTC: at.Add(-time.Hour).Format(time.RFC3339),
		Lead: team.Seat{Handle: "fixture-coop-lead", Program: boardusage.Claude, Model: "fixture-model", Worktree: base}}
	if err := team.EnsureRecord(queueRoot, record); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(queueRoot)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := board.NewStore(queueRoot, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := facts.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	initial, err := facts.ReadContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := facts.PublishPass(context.Background(), board.Acquisition{ProjectID: initial.ProjectID, Input: state.Input,
		Messages: messages, ModelObservations: state.ModelObservations, Evidence: evidence}, initial, func() time.Time { return at.Add(-8 * 24 * time.Hour) }); err != nil {
		t.Fatal(err)
	}
	now := at.Add(time.Hour)
	cache := &serveSnapshot{store: &facts, now: func() time.Time { return now }, generation: state.Generation, retro: retroSchedulerForFixture(facts),
		history: func() (edge.HistoryViewPersistence, error) { return historyStore, nil }}
	cfg := board.DefaultFileConfig()
	cfg.Usage.Enabled = true
	model := cache.load(context.Background(), cfg, t.Logf, func() { t.Fatal("unexpected stop") })
	if model.Models == nil || len(model.Models.Models) != 1 {
		t.Fatalf("server model quality = %#v", model.Models)
	}
	cost := model.Models.Models[0].CostPerAccepted
	if cost.USD == nil || *cost.USD != 1.25 || cost.Status != "ok" || cost.Reason != "" || cost.AcceptedTasks != 1 || cost.CoveredTasks != 1 {
		t.Fatalf("server exact cost = %#v", cost)
	}
	var html strings.Builder
	if err := board.WriteHTML(&html, model, "fixture"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), "$1.25") || !strings.Contains(html.String(), "1 of 1 accepted tasks with cost") {
		t.Fatalf("server HTML lost exact cost coverage: %s", html.String())
	}
	encoded, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html.String(), modelCostNativeFixture) || strings.Contains(string(encoded), modelCostNativeFixture) {
		t.Fatal("server exposed a native conversation ID")
	}

	for _, failure := range []struct {
		name     string
		indexErr error
		statErr  error
	}{
		{name: "index read", indexErr: errors.New("cost index unavailable")},
		{name: "history view stat", statErr: errors.New("history stat unavailable")},
	} {
		t.Run(failure.name, func(t *testing.T) {
			failedCache := &serveSnapshot{store: &facts, now: func() time.Time { return now }, generation: state.Generation, retro: retroSchedulerForFixture(facts),
				history: func() (edge.HistoryViewPersistence, error) {
					return &historyCostErrorStore{HistoryViewPersistence: historyStore, indexErr: failure.indexErr, statErr: failure.statErr}, nil
				}}
			degraded := failedCache.load(context.Background(), cfg, t.Logf, func() { t.Error("unexpected stop") })
			if degraded.Models == nil || len(degraded.Models.Models) != 1 {
				t.Fatalf("degraded server model quality = %#v", degraded.Models)
			}
			cost = degraded.Models.Models[0].CostPerAccepted
			if cost.Status != "unavailable" || cost.Reason != "usage_history_incomplete" {
				t.Fatalf("failed cost read lost its coverage reason: %#v", cost)
			}
		})
	}
}

type modelCostHistoryCountingStore struct {
	edge.HistoryViewPersistence
	concrete *usagecache.HistoryStore
	dir      string
	loads    int
}

func (s *modelCostHistoryCountingStore) LoadRecord(path string) (edge.HistoryRecord, bool, error) {
	s.loads++
	return s.HistoryViewPersistence.LoadRecord(path)
}

func (s *modelCostHistoryCountingStore) LoadRecordVersion(path string) (edge.HistoryRecord, bool, edge.HistoryRecordVersion, error) {
	s.loads++
	return s.concrete.LoadRecordVersion(path)
}

func (s *modelCostHistoryCountingStore) LoadModelCostHistory() ([]byte, bool) {
	data, err := os.ReadFile(filepath.Join(s.dir, "history-v1", "model-cost.json"))
	return data, err == nil
}

func (s *modelCostHistoryCountingStore) SaveModelCostHistory(data []byte) error {
	return os.WriteFile(filepath.Join(s.dir, "history-v1", "model-cost.json"), data, 0o600)
}

func (s *modelCostHistoryCountingStore) LoadIndexMeta() (edge.HistoryIndex, error) {
	return s.concrete.LoadIndexMeta()
}

// Regression for agent-message-queue-hip3i: a current published answer keeps
// the exact merge content and opens no compact response records.
// One unbounded claude/modelCostNativeFixture window. A literal keeps the
// regression runnable against the pre-sidecar implementation.
const modelCostFixtureFilterHash = "f77c1a5e59351ab65788c756b998becdd9d618472b52e6e1ed8bc4ad830bd257"

func writeModelCostFixtureSidecar(t *testing.T, dir string, rows map[boardusage.SessionRef][]edge.HistoryLine) {
	t.Helper()
	type line struct {
		At             time.Time          `json:"at"`
		Model          string             `json:"model"`
		Counts         edge.HistoryCounts `json:"counts"`
		UnknownVersion bool               `json:"unknown_version,omitempty"`
	}
	type sessionLines struct {
		Ref   int    `json:"ref"`
		Lines []line `json:"lines"`
	}
	document := struct {
		Schema     int            `json:"schema"`
		Revision   uint64         `json:"revision"`
		FilterHash string         `json:"filter_hash"`
		PriceHash  string         `json:"price_hash"`
		Partial    bool           `json:"partial"`
		Rows       []sessionLines `json:"rows"`
	}{Schema: 1, Revision: 1, FilterHash: modelCostFixtureFilterHash, Rows: []sessionLines{}}
	var err error
	document.PriceHash, err = boardusage.HistoryPriceHash(boardusage.Prices{})
	if err != nil {
		t.Fatal(err)
	}
	for _, lines := range rows {
		row := sessionLines{Lines: make([]line, 0, len(lines))}
		for _, source := range lines {
			row.Lines = append(row.Lines, line{At: source.At, Model: source.Model, Counts: source.Counts, UnknownVersion: source.UnknownVersion})
		}
		document.Rows = append(document.Rows, row)
	}
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "history-v1", "model-cost.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Regression for agent-message-queue-hip3i: the models read must use the
// background answer instead of reopening every compact record.
func TestAttachModelCostHistoryReadsPublishedAnswer(t *testing.T) {
	store, dir, _ := modelCostHistoryFixture(t)
	want, err := readModelCostHistoryForTest(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	writeModelCostFixtureSidecar(t, dir, want.rows)
	counting := &modelCostHistoryCountingStore{HistoryViewPersistence: store, concrete: store.(*usagecache.HistoryStore), dir: dir}
	ref := boardusage.SessionRef{Harness: boardusage.Claude, ID: modelCostNativeFixture}
	filter := boardusage.HistoryResponseFilter{Windows: map[boardusage.SessionRef][]boardusage.HistoryWindow{ref: {{}}}}
	if _, _, err := attachFilteredCostHistory(board.Snapshot{}, counting, boardusage.Prices{}, boardusage.NewHistoryMerger(counting), filter, nil); err != nil {
		t.Fatal(err)
	}
	if counting.loads != 0 {
		t.Fatalf("published read opened %d compact records", counting.loads)
	}
}

func TestPublishedModelCostHistoryValidationAndFallback(t *testing.T) {
	store, dir, _ := modelCostHistoryFixture(t)
	want, err := readModelCostHistoryForTest(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	release, locked, err := store.TryLock()
	if err != nil || !locked {
		t.Fatalf("lock history: locked=%v err=%v", locked, err)
	}
	ref := boardusage.SessionRef{Harness: boardusage.Claude, ID: modelCostNativeFixture}
	filter := boardusage.HistoryResponseFilter{Windows: map[boardusage.SessionRef][]boardusage.HistoryWindow{ref: {{}}}}
	background, mergeErr := boardusage.NewHistoryMerger(store).MergeListPricesWithResponsesLocked(boardusage.Prices{}, filter)
	release()
	if mergeErr != nil {
		t.Fatal(mergeErr)
	}
	priceHash, err := boardusage.HistoryPriceHash(boardusage.Prices{})
	if err != nil {
		t.Fatal(err)
	}
	publishedHistory := modelCostHistoryFromMerge(background)
	if !reflect.DeepEqual(publishedHistory.rows, want.rows) {
		t.Fatalf("background response costs differ from the exact read:\ngot  %#v\nwant %#v", publishedHistory.rows, want.rows)
	}
	if err := publishModelCostHistory(store, publishedHistory, filter, priceHash); err != nil {
		t.Fatal(err)
	}
	counting := &modelCostHistoryCountingStore{HistoryViewPersistence: store, concrete: store.(*usagecache.HistoryStore), dir: dir}
	got, published, err := readPublishedModelCostHistory(counting, filter, priceHash)
	if err != nil || !published {
		t.Fatalf("published read: published=%v err=%v", published, err)
	}
	if !reflect.DeepEqual(got.rows, want.rows) || got.partial != want.partial || got.revision != want.revision {
		t.Fatalf("published history differs:\ngot  %#v\nwant %#v", got, want)
	}
	if counting.loads != 0 {
		t.Fatalf("published read opened %d compact records", counting.loads)
	}

	path := filepath.Join(dir, "history-v1", "model-cost.json")
	valid, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(valid, []byte(modelCostNativeFixture)) {
		t.Fatal("published sidecar persists a native session ID")
	}
	otherFilter := boardusage.HistoryResponseFilter{Windows: map[boardusage.SessionRef][]boardusage.HistoryWindow{
		{Harness: boardusage.Claude, ID: "another-session"}: {{}},
	}}
	rewrite := func(t *testing.T, mutate func(*modelCostHistoryDocument)) {
		t.Helper()
		var document modelCostHistoryDocument
		if err := json.Unmarshal(valid, &document); err != nil {
			t.Fatal(err)
		}
		mutate(&document)
		data, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name      string
		filter    boardusage.HistoryResponseFilter
		priceHash string
		prepare   func(t *testing.T)
	}{
		{name: "missing", filter: filter, priceHash: priceHash, prepare: func(t *testing.T) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "corrupt", filter: filter, priceHash: priceHash, prepare: func(t *testing.T) {
			if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "invalid schema", filter: filter, priceHash: priceHash, prepare: func(t *testing.T) {
			rewrite(t, func(document *modelCostHistoryDocument) { document.Schema++ })
		}},
		{name: "stale revision", filter: filter, priceHash: priceHash, prepare: func(t *testing.T) {
			rewrite(t, func(document *modelCostHistoryDocument) { document.Revision++ })
		}},
		{name: "null rows", filter: filter, priceHash: priceHash, prepare: func(t *testing.T) {
			rewrite(t, func(document *modelCostHistoryDocument) { document.Rows = nil })
		}},
		{name: "filter mismatch", filter: otherFilter, priceHash: priceHash, prepare: func(t *testing.T) {
			if err := os.WriteFile(path, valid, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "price mismatch", filter: filter, priceHash: "another-price", prepare: func(t *testing.T) {
			if err := os.WriteFile(path, valid, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.prepare(t)
			counting.loads = 0
			if _, published, err := readPublishedModelCostHistory(counting, test.filter, test.priceHash); err != nil || published {
				t.Fatalf("invalid publication used: published=%v err=%v", published, err)
			}
			if counting.loads != 0 {
				t.Fatalf("publication validation opened %d compact records", counting.loads)
			}
			fallback, err := readModelCostHistoryForTest(counting, nil)
			if err != nil || !reflect.DeepEqual(fallback.rows, want.rows) || counting.loads == 0 {
				t.Fatalf("exact fallback: history=%#v loads=%d err=%v", fallback, counting.loads, err)
			}
		})
	}
}
