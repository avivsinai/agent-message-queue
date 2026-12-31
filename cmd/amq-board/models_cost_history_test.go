package main

import (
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

func readModelCostHistoryForTest(store edge.HistoryPersistence) (modelCostHistory, error) {
	ref := boardusage.SessionRef{Harness: boardusage.Claude, ID: modelCostNativeFixture}
	filter := boardusage.HistoryResponseFilter{Windows: map[boardusage.SessionRef][]boardusage.HistoryWindow{ref: {{}}}}
	return readModelCostHistory(store, boardusage.Prices{}, filter)
}

func TestReadModelCostHistoryUsesExactRowsWithoutWriting(t *testing.T) {
	store, dir, at := modelCostHistoryFixture(t)
	before := modelCostTree(t, dir)
	history, err := readModelCostHistoryForTest(store)
	if err != nil || history.partial {
		t.Fatalf("history = %#v, %v", history, err)
	}
	rows := history.rows[boardusage.SessionRef{Harness: boardusage.Claude, ID: modelCostNativeFixture}]
	if len(rows) != 1 || !rows[0].At.Equal(at) || rows[0].Counts.Cost == nil || *rows[0].Counts.Cost != 1.25 || rows[0].Counts.CostKind != "provider-billed" {
		t.Fatalf("exact rows = %+v", rows)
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
		history, err := readModelCostHistoryForTest(store)
		if err != nil || !history.partial || len(history.rows) != 0 {
			t.Fatalf("pending history = %#v, %v", history, err)
		}
	})
	t.Run("partial pass", func(t *testing.T) {
		store, _, at := modelCostHistoryFixture(t)
		if err := store.SaveJournal(edge.Journal{History: &edge.HistoryPass{State: "partial", StartedAt: at.Add(-time.Second), FinishedAt: at, ErrorCodes: []string{}}}); err != nil {
			t.Fatal(err)
		}
		history, err := readModelCostHistoryForTest(store)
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
		history, err := readModelCostHistoryForTest(store)
		if err != nil || !history.partial {
			t.Fatalf("capacity-limited history = %#v, %v", history, err)
		}
	})
	t.Run("missing store", func(t *testing.T) {
		history, err := readModelCostHistoryForTest(nil)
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
	}, reviewedAt.Add(time.Minute))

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
	storeModelCostAnswer(t, historyStore, state, boardusage.Prices{})
	state = attachModelCostHistory(state, historyStore, boardusage.Prices{}, time.Now())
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
	published, err := facts.ReadContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := historyStore.SaveJournal(edge.Journal{History: &edge.HistoryPass{State: "complete", StartedAt: at.Add(30 * time.Minute), FinishedAt: at.Add(31 * time.Minute), ErrorCodes: []string{}}}); err != nil {
		t.Fatal(err)
	}
	now := at.Add(time.Hour)
	newCache := func() *serveSnapshot {
		return &serveSnapshot{store: &facts, now: func() time.Time { return now }, generation: state.Generation, retro: retroSchedulerForFixture(facts),
			history: func() (edge.HistoryViewPersistence, error) { return historyStore, nil }}
	}
	cfg := board.DefaultFileConfig()
	cfg.Usage.Enabled = true
	unread := newCache().load(context.Background(), cfg, t.Logf, func() { t.Fatal("unexpected stop") })
	unreadJSON, err := json.Marshal(unread.Models)
	if err != nil {
		t.Fatal(err)
	}
	var unreadText, unreadPage strings.Builder
	if err := errors.Join(board.WriteModelsText(&unreadText, unread), board.WriteHTML(&unreadPage, unread, "fixture")); err != nil {
		t.Fatal(err)
	}
	for _, face := range []struct{ name, got, cell string }{
		{"JSON", string(unreadJSON), `"cost_per_accepted":{"status":"unavailable","usd":null,"reason":"not_read_yet"`},
		{"text", unreadText.String(), "Cost per accepted task: not read yet"},
		{"HTML", unreadPage.String(), ">not read yet<"},
	} {
		if !strings.Contains(face.got, face.cell) || !strings.Contains(face.got, modelCostNextPass) {
			t.Errorf("%s before the first usage pass lacks %q or the next-pass line", face.name, face.cell)
		}
	}
	storeModelCostAnswer(t, historyStore, published, boardusage.Prices{})
	model := newCache().load(context.Background(), cfg, t.Logf, func() { t.Fatal("unexpected stop") })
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

	failedCache := &serveSnapshot{store: &facts, now: func() time.Time { return now }, generation: state.Generation, retro: retroSchedulerForFixture(facts),
		history: func() (edge.HistoryViewPersistence, error) {
			return &historyCostErrorStore{HistoryViewPersistence: historyStore, statErr: errors.New("history stat unavailable")}, nil
		}}
	degraded := failedCache.load(context.Background(), cfg, t.Logf, func() { t.Error("unexpected stop") })
	if degraded.Models == nil || len(degraded.Models.Models) != 1 {
		t.Fatalf("degraded server model quality = %#v", degraded.Models)
	}
	cost = degraded.Models.Models[0].CostPerAccepted
	if cost.Status != "unavailable" || cost.Reason != "usage_history_incomplete" {
		t.Fatalf("failed cost read lost its coverage reason: %#v", cost)
	}
}

// modelCostHistoryCountingStore counts the transcript records that a read opens.
type modelCostHistoryCountingStore struct {
	edge.HistoryPersistence // only the interface, so every load passes here
	modelCostHistoryPersistence
	loads int
}

func (s *modelCostHistoryCountingStore) LoadRecord(path string) (edge.HistoryRecord, bool, error) {
	s.loads++
	return s.HistoryPersistence.LoadRecord(path)
}

// settledCostState has one task for each handle, each settled with one pass
// review. The conversation of a handle is "native-" plus its name.
func settledCostState(t *testing.T, at time.Time, handles ...string) board.Snapshot {
	t.Helper()
	root := filepath.Join(t.TempDir(), ".agent-mail")
	state := modelsCommandSnapshot()
	state.Schema, state.BaseRoot, state.BaseRootID = board.SnapshotSchema, root, "root-id"
	state.HistoryBaseline = at.Add(-time.Hour)
	add := func(id, from, to, kind string, at time.Time, context map[string]any) {
		message := board.MessageFromEntry(root, root, "", thread.Entry{ID: id, Thread: "fixture", From: from, To: []string{to}, Kind: kind,
			Created: at.Format(time.RFC3339Nano), Context: context}, strings.Repeat("c", 64))
		state.Messages[message.Key] = message
	}
	result := &state.Input.Results[0].Result
	result.Roster = []board.RosterEntry{{Handle: "lead", StartedAt: at.Add(-time.Hour)}}
	result.AMQ = &board.AMQContext{}
	for i, handle := range append([]string{"lead"}, handles...) {
		result.AMQ.Conversations = append(result.AMQ.Conversations, board.Conversation{Handle: handle, Provider: boardusage.Claude, ID: "native-" + handle, State: "ready"})
		if handle == "lead" {
			continue
		}
		result.Roster = append(result.Roster, board.RosterEntry{Handle: handle, StartedAt: at.Add(-time.Hour)})
		task, start := "t-"+handle, at.Add(time.Duration(10*(i-1))*time.Minute)
		add(task+"-assign", "lead", handle, "status", start, map[string]any{"event": "assigned", "task": task})
		add(task+"-delivery", handle, "lead", "handoff", start.Add(4*time.Minute), map[string]any{"event": "delivered", "task": task, "sha": strings.Repeat("a", 40), "size": "S"})
		add(task+"-review", "lead", handle, "review_response", start.Add(5*time.Minute), map[string]any{"event": "reviewed", "task": task, "verdict": "pass", "round": 1, "false_done": false, "findings": []any{}})
	}
	return state
}

// settledCostStore has one response of input tokens for each handle, one minute
// after the start of its task.
func settledCostStore(t *testing.T, at time.Time, handles ...string) (*modelCostHistoryCountingStore, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "usage")
	root, err := usagecache.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := root.History()
	if err != nil {
		t.Fatal(err)
	}
	store := &modelCostHistoryCountingStore{HistoryPersistence: opened, modelCostHistoryPersistence: opened.(modelCostHistoryPersistence)}
	files := map[string]usagecache.HistoryFile{}
	for i, handle := range handles {
		native := "native-" + handle
		file := usagecache.HistoryFile{Harness: boardusage.Claude, Session: native, Cwd: "/work/private", Fingerprint: handle, Cursor: usagecache.HistoryCursor{Size: 1, Offset: 1}}
		path := "/work/" + native + ".jsonl"
		if err := store.SaveRecord(usagecache.HistoryRecord{Path: path, Fingerprint: file.Fingerprint, File: file, Strings: []string{native, "/work/private", "claude-sonnet-4-6"},
			Rows: []usagecache.HistoryRow{{Hash: uint64(i + 1), At: at.Add(time.Duration(10*i+1) * time.Minute).UnixNano(), Refs: [3]uint32{0, 1, 2}, Prompt: 1_000_000, Counts: [5]int64{1_000_000}}}}); err != nil {
			t.Fatal(err)
		}
		files[path] = file
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: files}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJournal(edge.Journal{History: &edge.HistoryPass{State: "complete", StartedAt: at.Add(time.Hour), FinishedAt: at.Add(time.Hour), ErrorCodes: []string{}}}); err != nil {
		t.Fatal(err)
	}
	return store, dir
}

func settledCostPrices(input float64) boardusage.Prices {
	return boardusage.Prices{Models: []boardusage.Price{{Match: "claude-sonnet-4-6", Rates: boardusage.Rates{Input: input}}}}
}

func settledCostReport(t *testing.T, state board.Snapshot, at time.Time) (map[string]board.ModelCost, string) {
	t.Helper()
	history, err := state.ModelHistory(at.Add(-time.Minute), at.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	costs := map[string]board.ModelCost{}
	for _, task := range history.Tasks {
		costs[task.Task] = task.Cost
	}
	var text strings.Builder
	if err := board.WriteModelsText(&text, board.Model{Models: &history.Report}); err != nil {
		t.Fatal(err)
	}
	return costs, text.String()
}

// Field defect: each new transcript line made the stored answer useless, so
// the report merged the whole history again and ended with "board read timed
// out". Task two is newer than the answer: the usage of its builder and of the
// lead in its time is not read yet.
func TestModelCostHistoryAnswersAfterTheIndexAndTheBoardMovedOn(t *testing.T) {
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	store, dir := settledCostStore(t, at, "one", "two")
	storeModelCostAnswer(t, store, settledCostState(t, at, "one"), settledCostPrices(1))
	index, err := store.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	index.Revision++
	if err := store.SaveIndex(index); err != nil {
		t.Fatal(err)
	}
	store.loads = 0
	// The new price table also applies: the answer holds tokens, not list prices.
	state := attachModelCostHistory(settledCostState(t, at, "one", "two"), store, settledCostPrices(3), at.Add(64*time.Minute))
	if store.loads != 0 {
		t.Fatalf("the report opened %d transcript records of the history", store.loads)
	}
	costs, text := settledCostReport(t, state, at)
	if one := costs["t-one"]; one.USD == nil || *one.USD != 3 || one.Status != "ok" {
		t.Fatalf("cost of the task in the answer = %+v", one)
	}
	if two := costs["t-two"]; two.USD != nil || two.Status != "unavailable" || two.Reason != "not_read_yet" {
		t.Fatalf("cost of the task after the answer = %+v", two)
	}
	if want := "The usage history is 4 min old; usage of 2 conversations is not read yet."; !strings.Contains(text, want) {
		t.Fatalf("report text lacks %q:\n%s", want, text)
	}
	files, err := filepath.Glob(filepath.Join(dir, "history-v1", "model-cost*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("stored answers = %v, %v", files, err)
	}
	if data, err := os.ReadFile(files[0]); err != nil || strings.Contains(string(data), "native-") {
		t.Fatalf("the stored answer has a native session ID: %s, %v", data, err)
	}
}

const modelCostNextPass = "The usage of this project is not read yet. The next usage pass of amq-board sync --watch fills it."

// Field defect: a project without a stored answer merged the whole history in
// the report, so each report of it ended with "board read timed out".
func TestModelsReportWithoutAStoredAnswerSaysNotReadYet(t *testing.T) {
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	state := settledCostState(t, at, "one")
	project := modelCostProject(state.BaseRootID, state.ProjectID)
	for _, test := range []struct{ name, stored string }{{name: "missing"}, {"damaged", `{"schema":2,"read_at":"no"}`}, {"other schema", `{"schema":1,"rows":[]}`}} {
		t.Run(test.name, func(t *testing.T) {
			store, dir := settledCostStore(t, at, "one")
			if test.stored != "" {
				if err := store.SaveModelCostHistory(project, []byte(test.stored)); err != nil {
					t.Fatal(err)
				}
			}
			attached := attachModelCostHistory(state, store, settledCostPrices(1), at.Add(2*time.Hour))
			if store.loads != 0 {
				t.Fatalf("the report opened %d transcript records of the history", store.loads)
			}
			costs, text := settledCostReport(t, attached, at)
			if one := costs["t-one"]; one.USD != nil || one.Status != "unavailable" || one.Reason != "not_read_yet" {
				t.Fatalf("cost = %+v", one)
			}
			if !strings.Contains(text, modelCostNextPass) {
				t.Fatalf("report text:\n%s", text)
			}
			if asked, err := filepath.Glob(filepath.Join(dir, "history-v1", "model-cost-*.asked")); err != nil || len(asked) != 1 {
				t.Fatalf("requests for the next answer = %v, %v", asked, err)
			}
		})
	}
}
