package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestMetricsFreshnessAndOmissions(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s := board.Snapshot{Generation: 3, PublishedAt: now.Add(-24 * time.Hour), ProjectID: "project-" + strings.Repeat("a", 32)}
	cfg := board.DefaultConfig()
	stamp := board.Freshness{Generation: 2, At: now.Add(-time.Second)}
	stale, err := buildMetricsReport(s, cfg, stamp, now, "1d")
	if err != nil {
		t.Fatal(err)
	}
	if !stale.Board.SnapshotStale || stale.Board.SnapshotAgeSeconds != 86400 || stale.Board.FloorProblems != nil || stale.Board.OwnerWaiting != nil || stale.Reviews.Covered {
		t.Fatalf("stale report: %+v", stale)
	}
	text := renderPrometheusMetrics(stale)
	for _, name := range []string{"floor_problems", "owner_waiting", "review_verdicts", "amq_model_"} {
		if strings.Contains(text, name) {
			t.Errorf("invented %s in %s", name, text)
		}
	}
	stamp.Generation = s.Generation
	fresh, err := buildMetricsReport(s, cfg, stamp, now, "24h")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Board.SnapshotStale || fresh.Board.SnapshotAgeSeconds != 1 || !fresh.Window.Until.Equal(stamp.At) || fresh.Board.FloorProblems == nil || fresh.Window.Duration != stale.Window.Duration {
		t.Fatalf("wrong stamp: %+v", fresh)
	}
}

func TestMetricsWindowAndPrivacy(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s := board.Snapshot{Generation: 1, PublishedAt: now, BaseRoot: t.TempDir(), ProjectID: "private-project@example.invalid", Messages: map[string]board.Message{}}
	for i, session := range []string{"one", "two", "private@example.invalid", "41111111-2222-4333-8444-555555555555", "three"} {
		id := string(rune('a' + i))
		root := filepath.Join(s.BaseRoot, session)
		created := now.Add(-time.Minute)
		if session == "three" {
			created = now.Add(-2 * time.Hour)
		}
		s.Messages[id] = board.Message{Namespace: s.BaseRoot, Root: root, Session: session, Key: s.BaseRoot + "#" + id, ID: id, From: "lead", To: []string{"worker"}, Kind: "todo", Thread: id, Created: created.Format(time.RFC3339Nano), EvidenceHash: id, Subject: "Private subject", Body: "secret prompt", Copies: []board.MessageCopy{{Root: root, Session: session, Agents: []string{"lead", "worker"}}}}
	}
	report, err := buildMetricsReport(s, board.DefaultConfig(), board.Freshness{}, now, "1h")
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Seats) != 2 || report.Seats[0].Session != "one" || report.Seats[1].Session != "two" {
		t.Fatalf("seats: %+v", report.Seats)
	}
	for _, format := range []string{"json", "prom"} {
		data, err := renderMetrics(report, format)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for _, secret := range []string{"private", "Private", "secret", "41111111", s.BaseRoot, "done_median_seconds", "first_reply_median_seconds", "three"} {
			if strings.Contains(text, secret) {
				t.Errorf("unexpected %q in %s", secret, text)
			}
		}
		if format == "prom" && (!strings.Contains(text, `session="one",seat="worker"} 1`) || !strings.Contains(text, `session="two",seat="worker"} 1`)) {
			t.Error(text)
		}
	}
	for i := 0; i < maxMetricsRows; i++ {
		id := fmt.Sprintf("seat-%d", i)
		msg := s.Messages["a"]
		msg.Key, msg.ID, msg.Thread = s.BaseRoot+"#"+id, id, id
		msg.To = []string{id}
		msg.Copies = []board.MessageCopy{{Root: msg.Root, Session: msg.Session, Agents: []string{"lead", id}}}
		s.Messages[id] = msg
	}
	// Review finding: more than 256 seats stopped the complete export and named
	// a flag that sync, watch and the service do not have.
	report, err = buildMetricsReport(s, board.DefaultConfig(), board.Freshness{}, now, "1h")
	if err != nil {
		t.Fatal(err)
	}
	text := renderPrometheusMetrics(report)
	if len(report.Seats) != 0 || strings.Contains(text, "amq_seat_requests") || !strings.Contains(text, "amq_board_snapshot_stale") || !strings.Contains(report.omission(), "left out seats:") {
		t.Fatalf("omission %q, seats %d, export %s", report.omission(), len(report.Seats), text)
	}
}

// Review finding: a relaunch removed the tasks delivered before it without a
// count, so a model with a failed first review showed a perfect first pass.
func TestMetricsCountsTasksDeliveredBeforeRelaunch(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	launched := now.Add(-30 * time.Minute)
	s := board.Snapshot{Generation: 1, PublishedAt: now, BaseRoot: t.TempDir(), HistoryBaseline: now.Add(-2 * time.Hour), Messages: map[string]board.Message{}}
	s.Input.Results = []board.NamedResult{
		{Name: "amq", Result: board.Result{Status: board.StatusOK, Roster: []board.RosterEntry{{Session: "one", Handle: "worker", Model: "model-a", StartedAt: launched}}}},
		{Name: "amq-history", Result: board.Result{Status: board.StatusOK}},
	}
	add := func(id, from, kind string, at time.Time, context map[string]any) {
		key := s.BaseRoot + "#" + id
		s.Messages[key] = board.Message{Namespace: s.BaseRoot, Root: s.BaseRoot, Key: key, ID: id, Session: "one", From: from, Kind: kind, Created: at.Format(time.RFC3339Nano), Labels: []string{"task:" + id[1:]}, Context: context, EvidenceHash: id}
	}
	deliver := func(task, verdict string, at time.Time) {
		add("d"+task, "worker", "handoff", at, map[string]any{"event": "delivered", "task": task, "sha": strings.Repeat("a", 40), "size": "S"})
		add("r"+task, "lead", "review_response", at.Add(time.Minute), map[string]any{"event": "reviewed", "task": task, "verdict": verdict, "round": 1, "false_done": false, "findings": []any{}})
	}
	export := func() (metricsReport, string) {
		t.Helper()
		report, err := buildMetricsReport(s, board.DefaultConfig(), board.Freshness{}, now, "1h")
		if err != nil || len(report.Models) != 1 || report.Models[0].DeliveredTasks != 1 {
			t.Fatalf("models %+v, err %v", report.Models, err)
		}
		return report, renderPrometheusMetrics(report)
	}
	deliver("after", "pass", launched.Add(10*time.Minute))
	if _, text := export(); !strings.Contains(text, `amq_model_unattributed_tasks{window="1h0m0s"} 0`) || !strings.Contains(text, `amq_model_first_pass_ratio{window="1h0m0s",model="model-a"} 1`) {
		t.Fatalf("complete attribution: %s", text)
	}
	deliver("before", "fix", launched.Add(-10*time.Minute))
	add("sbefore", "lead", "review_response", launched.Add(-5*time.Minute), map[string]any{"event": "reviewed", "task": "before", "verdict": "pass", "round": 2, "false_done": false, "findings": []any{}})
	report, text := export()
	if !strings.Contains(text, `amq_model_unattributed_tasks{window="1h0m0s"} 1`) || strings.Contains(text, "_ratio") || strings.Contains(text, "amq_model_mean_rework_rounds") {
		t.Fatalf("relaunch: %s", text)
	}
	data, err := renderMetrics(report, "json")
	if err != nil || !strings.Contains(string(data), `"model_unattributed_tasks": 1`) || strings.Contains(string(data), "first_pass_ratio") {
		t.Fatalf("relaunch: %s %v", data, err)
	}
}

// Review finding: sync checked the metrics folder with its flags, so a missing
// folder ended the watcher with exit 2 and the board stopped.
func TestSyncWatchPublishesWithoutMetricsFolder(t *testing.T) {
	resetCollectorPercent(t)
	run, loader := watchFixture(t)
	missing := filepath.Join(run.dir, "missing", "board.prom")
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	// The sync flags accept the path; startup then stops at the absent amq.
	code := 0
	_, stderr := captureTestOutput(t, func() {
		code = runSyncWithContext(t.Context(), []string{"--watch", "--metrics-out", missing})
	})
	if code == exitUsage || strings.Contains(stderr, "metrics-out") {
		t.Fatalf("sync exit %d, stderr %q", code, stderr)
	}
	var log strings.Builder
	loader.Logf = func(format string, args ...any) { fmt.Fprintf(&log, format+"\n", args...) }
	run.metricsOut = missing
	before := run.held.Generation
	state, err := run.pass(t.Context())
	if err != nil || state.Generation == before || !strings.Contains(log.String(), "metrics export failed") {
		t.Fatalf("generation %d after %d, err %v, log %q", state.Generation, before, err, log.String())
	}
}

func TestMetricsQualityAndVerdicts(t *testing.T) {
	report := metricsReport{Reviews: metricsReviewsFromReport(board.RetroReviewReport{Seats: []board.RetroReviewSeat{{Handle: "lead", Go: 2, ChangesRequested: 1, Hold: 3}}})}
	zero, nan, inf := 0.0, math.NaN(), math.Inf(1)
	report.Models = []metricsModel{{Model: "model-a", DeliveredTasks: 2, FirstPassRatio: knownMetric(&zero), MeanReworkRounds: knownMetric(&nan), EscapeRatio: knownMetric(&inf)}}
	text := renderPrometheusMetrics(report)
	for _, want := range []string{`verdict="pass"} 2`, `verdict="fix"} 1`, `verdict="takeover"} 3`, `amq_model_first_pass_ratio{window="",model="model-a"} 0`} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %s", want, text)
		}
	}
	if strings.Count(text, "# TYPE amq_seat_review_verdicts gauge") != 1 || strings.Contains(text, "mean_rework_rounds") || strings.Contains(text, "escape_ratio") {
		t.Error(text)
	}
	data, err := renderMetrics(report, "json")
	if err != nil || !json.Valid(data) || strings.Contains(string(data), "escape_ratio") || !strings.Contains(string(data), `"first_pass_ratio": 0`) {
		t.Fatalf("%s %v", data, err)
	}
	// Review finding: the JSON export printed null without a reviewing seat.
	for _, covered := range []board.RetroReviewReport{{}, {Seats: []board.RetroReviewSeat{}}} {
		data, err := json.Marshal(metricsReviewsFromReport(covered))
		if err != nil || !strings.Contains(string(data), `"seats":[]`) {
			t.Errorf("reviews %s %v", data, err)
		}
	}
	if got := promEscapeLabel("a\\b\"\nc"); got != `a\\b\"\nc` {
		t.Errorf("escaped: %q", got)
	}
	for _, id := range []string{"", "/local/path", "name@example.invalid", "a\nb", strings.Repeat("a", 65), "41111111-2222-4333-8444-555555555555"} {
		if safeMetricID(id) {
			t.Errorf("accepted %q", id)
		}
	}
	// Review finding: names with "/" or ":" had no rows and no message.
	for id, want := range map[string]bool{
		"provider/model-a": true, "gpt-5.5:high": true, "/local/path": false, "a/../b": false, "name@example.invalid": false,
		"C:/local/path": false, "https://example.invalid/a": false, "provider/41111111-2222-4333-8444-555555555555": false,
	} {
		if safeMetricModel(id) != want {
			t.Errorf("model %q accepted = %v, want %v", id, !want, want)
		}
	}
}

func TestMetricsOutputReplacement(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "board.prom")
	if err := os.WriteFile(file, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeMetricsFile(file, []byte("after")); err != nil {
		t.Fatal(err)
	}
	current, err := os.Stat(file)
	if err != nil || os.SameFile(original, current) {
		t.Fatalf("not replaced: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("leftovers %v %v", entries, err)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "after" {
		t.Fatalf("%s %v", b, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(file, link); err == nil {
		if err := writeMetricsFile(link, nil); err == nil {
			t.Fatal("accepted symlink")
		}
	}
	for _, args := range [][]string{{"--format", "bad"}, {"--since", "0s"}, {"--since", "bad"}, {"--out", ""}, {"--out", dir}, {"--out", filepath.Join(dir, "missing", "file")}, {"--out", file + string(os.PathSeparator)}, {"extra"}} {
		if _, code := parseMetricsOptions(args); code != exitUsage {
			t.Errorf("accepted %v", args)
		}
	}
	if code := runMetrics([]string{"--help"}); code != 0 {
		t.Errorf("help exit %d", code)
	}
}

func TestMetricsSyncAndRead(t *testing.T) {
	exe := buildAnswerCLI(t)
	f := newAnswerFixtureMode(t, exe, "", false, true, "")
	testenv.ClearSessionRouting()
	t.Setenv("AM_ME", thread.HumanHandle)
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	bin := t.TempDir()
	if err := os.Symlink(exe, filepath.Join(bin, "amq")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(f.projectDir)
	out := filepath.Join(bin, "board.prom")
	if code := runSync([]string{"--metrics-out", out}); code != 0 {
		t.Fatalf("sync exit %d", code)
	}
	data, err := os.ReadFile(out)
	if err != nil || !strings.Contains(string(data), "amq_board_snapshot_age_seconds") {
		t.Fatalf("sync output %s %v", data, err)
	}
	if code := runMetrics([]string{"--format", "json", "--out", out}); code != 0 {
		t.Fatalf("metrics exit %d", code)
	}
	prom := string(data)
	data, err = os.ReadFile(out)
	var report metricsReport
	if err != nil || json.Unmarshal(data, &report) != nil || report.Schema != metricsSchema || report.Project == "" || !strings.Contains(prom, report.Project) {
		t.Fatalf("json output %s %v", data, err)
	}
}
