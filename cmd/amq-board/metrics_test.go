package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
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

// metricsTaskSnapshot publishes one session whose seats were launched with the
// named models, and no tasks.
func metricsTaskSnapshot(t *testing.T, now, launched time.Time, models map[string]string) board.Snapshot {
	t.Helper()
	s := board.Snapshot{Generation: 1, PublishedAt: now, BaseRoot: t.TempDir(), HistoryBaseline: now.Add(-2 * time.Hour), Messages: map[string]board.Message{}}
	var roster []board.RosterEntry
	for seat, model := range models {
		roster = append(roster, board.RosterEntry{Session: "one", Handle: seat, Model: model, StartedAt: launched})
	}
	s.Input.Results = []board.NamedResult{
		{Name: "amq", Result: board.Result{Status: board.StatusOK, Roster: roster}},
		{Name: "amq-history", Result: board.Result{Status: board.StatusOK}},
	}
	return s
}

func addMetricsDelivery(s board.Snapshot, task, seat string, at time.Time) {
	addMetricsEvent(s, "delivered-"+seat+"-"+task, seat, "handoff", at, map[string]any{"event": "delivered", "task": task, "sha": strings.Repeat("a", 40), "size": "S"})
}

func addMetricsReview(s board.Snapshot, task, verdict string, round int, at time.Time) {
	addMetricsEvent(s, fmt.Sprintf("reviewed-%d-%s", round, task), "lead", "review_response", at, map[string]any{"event": "reviewed", "task": task, "verdict": verdict, "round": round, "false_done": false, "findings": []any{}})
}

func addMetricsEvent(s board.Snapshot, id, from, kind string, at time.Time, context map[string]any) {
	key := s.BaseRoot + "#" + id
	s.Messages[key] = board.Message{Namespace: s.BaseRoot, Root: s.BaseRoot, Key: key, ID: id, Session: "one", From: from, Kind: kind, Created: at.Format(time.RFC3339Nano), Context: context, EvidenceHash: id}
}

// Review finding: a task whose model name is refused, and a task with an
// unclear event order, had no row and no count. The second one also hid a
// failed first review, so the first pass ratio of its model said 1.
func TestMetricsCountsTasksWithoutModelRow(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	launched := now.Add(-50 * time.Minute)
	var s board.Snapshot
	check := func(refused, unclear int, ratios ...string) {
		t.Helper()
		report, err := buildMetricsReport(s, board.DefaultConfig(), board.Freshness{}, now, "1h")
		if err != nil {
			t.Fatal(err)
		}
		data, err := renderMetrics(report, "json")
		if err != nil {
			t.Fatal(err)
		}
		text := renderPrometheusMetrics(report)
		for _, want := range []string{
			fmt.Sprintf(`amq_model_left_out_tasks{window="1h0m0s",reason="name_refused"} %d`, refused),
			fmt.Sprintf(`amq_model_left_out_tasks{window="1h0m0s",reason="order_unclear"} %d`, unclear),
			`amq_model_unattributed_tasks{window="1h0m0s"} 0`,
			`amq_model_delivered_tasks{window="1h0m0s",model="claude-sonnet-5"} 1`,
			`amq_model_delivered_tasks{window="1h0m0s",model="model-b"} 1`,
		} {
			if !strings.Contains(text, want) {
				t.Errorf("missing %q in %s", want, text)
			}
		}
		for _, model := range []string{"claude-sonnet-5", "model-b"} {
			want := slices.Contains(ratios, model)
			if got := strings.Contains(text, `amq_model_first_pass_ratio{window="1h0m0s",model="`+model+`"} 1`); got != want {
				t.Errorf("%s ratio present = %v, want %v", model, got, want)
			}
		}
		if got := *report.ModelLeftOutTasks; got != (metricsLeftOut{NameRefused: refused, OrderUnclear: unclear}) || !strings.Contains(string(data), fmt.Sprintf(`"order_unclear": %d`, unclear)) {
			t.Errorf("JSON count %+v in %s", got, data)
		}
		if strings.Contains(text+string(data)+report.omission(), "refused@name") {
			t.Errorf("the refused name is in the export: %s %s", text, data)
		}
	}
	for _, unclear := range []struct {
		seats  []string // that deliver the task at one time, after its first review
		ratios []string
	}{
		{seats: []string{"one"}, ratios: []string{"model-b"}},
		{seats: []string{"one", "two"}},
		{seats: []string{"four"}}, // no known model: the task can belong to each model
		// Found in the review of #2985: an alias did not hide the ratio of its model.
		{seats: []string{"five"}, ratios: []string{"model-b"}},
	} {
		s = metricsTaskSnapshot(t, now, launched, map[string]string{"one": "claude-sonnet-5", "two": "model-b", "three": "refused@name", "four": "", "five": "sonnet"})
		for task, seat := range map[string]string{"a": "one", "b": "two", "c": "three"} {
			addMetricsDelivery(s, task, seat, launched.Add(time.Minute))
			addMetricsReview(s, task, "pass", 1, launched.Add(2*time.Minute))
		}
		check(1, 0, "claude-sonnet-5", "model-b")
		addMetricsReview(s, "d", "fix", 1, launched.Add(3*time.Minute))
		for _, seat := range unclear.seats {
			addMetricsDelivery(s, "d", seat, launched.Add(4*time.Minute))
		}
		addMetricsReview(s, "d", "pass", 2, launched.Add(5*time.Minute))
		check(1, 1, unclear.ratios...)
	}
}

// Review finding: a relaunch removed the tasks delivered before it without a
// count, so a model with a failed first review showed a perfect first pass.
func TestMetricsCountsTasksDeliveredBeforeRelaunch(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	launched := now.Add(-30 * time.Minute)
	s := metricsTaskSnapshot(t, now, launched, map[string]string{"worker": "model-a"})
	deliver := func(task, verdict string, at time.Time) {
		addMetricsDelivery(s, task, "worker", at)
		addMetricsReview(s, task, verdict, 1, at.Add(time.Minute))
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
	addMetricsReview(s, "before", "pass", 2, launched.Add(-5*time.Minute))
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
		if board.SafePublicID(id) {
			t.Errorf("accepted %q", id)
		}
	}
	// Review finding: names with "/" or ":" had no rows and no message.
	for id, want := range map[string]bool{
		"provider/model-a": true, "gpt-5.5:high": true, "/local/path": false, "a/../b": false, "name@example.invalid": false,
		"C:/local/path": false, "https://example.invalid/a": false, "provider/41111111-2222-4333-8444-555555555555": false,
	} {
		if board.SafePublicModel(id) != want {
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

	taskFile := filepath.Join(bin, "tasks.json")
	if code := runTasks([]string{"--json", "--out", taskFile, "--metrics-out", out}); code != 0 {
		t.Fatalf("paired tasks exit %d", code)
	}
	data, err = os.ReadFile(taskFile)
	var tasks board.TaskActivityReport
	if err != nil || json.Unmarshal(data, &tasks) != nil || tasks.Schema != board.TasksSchema || tasks.Project != report.Project {
		t.Fatalf("tasks output %s %v", data, err)
	}
	data, err = os.ReadFile(out)
	age := fmt.Sprintf("amq_board_snapshot_age_seconds{project=%q} %s\n", tasks.Project, promFloat(tasks.SnapshotAgeSeconds))
	if err != nil || !strings.Contains(string(data), age) {
		t.Fatalf("paired metrics missing %q: %s %v", age, data, err)
	}
}

func TestMetricsExportsActiveWorkAndNotCounted(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	projectID := "project-" + strings.Repeat("a", 32)
	s := board.Snapshot{
		Generation:  1,
		PublishedAt: now,
		ProjectID:   projectID,
		Tasks:       map[string]board.Task{},
		Facts:       map[string]board.AliasFact{},
		Messages:    map[string]board.Message{},
	}
	addBead := func(id, status, issueType string, state board.State, owner board.Owner, updatedAt time.Time) {
		ref, _ := board.Bead(id)
		alias := "beads:/work/.beads:" + id
		ev := []board.Evidence{{Field: "status", Value: status, At: updatedAt}}
		if issueType != "" {
			ev = append(ev, board.Evidence{Field: "issue_type", Value: issueType, At: updatedAt})
		}
		fact := board.Item{
			Source: "beads", Namespace: "/work/.beads", Ref: ref, Title: id,
			State: state, Owner: owner, Structural: true, UpdatedAt: updatedAt,
			Reason: board.Reason{Field: "status", Since: updatedAt}, Evidence: ev,
		}
		s.Tasks["bead:"+id] = board.Task{ID: "bead:" + id, Title: id, Authority: alias, Aliases: []string{alias}, Fact: fact, ObservedAt: now}
		s.Facts[alias] = board.AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
	}

	addBead("demo-active", "in_progress", "task", board.StateActive, board.Owner{Kind: board.OwnerAgent, Session: "s1", Handle: "live"}, now.Add(-10*time.Minute))
	addBead("demo-epic", "in_progress", "epic", board.StateActive, board.Owner{Kind: board.OwnerAgent, Session: "s1", Handle: "live"}, now.Add(-10*time.Minute))
	addBead("demo-blocked", "in_progress", "task", board.StateBlocked, board.Owner{Kind: board.OwnerAgent, Session: "s1", Handle: "live"}, now.Add(-10*time.Minute))
	addBead("demo-owner", "in_progress", "task", board.StateActive, board.Owner{Kind: board.OwnerHuman, Display: "user"}, now.Add(-10*time.Minute))
	addBead("demo-stale", "in_progress", "task", board.StateActive, board.Owner{Kind: board.OwnerAgent, Session: "s1", Handle: "live"}, now.Add(-48*time.Hour))
	s.Input.Results = []board.NamedResult{
		{Name: "amq", Result: board.Result{
			Status: board.StatusOK, ObservedAt: now,
			AMQ:    &board.AMQContext{Project: "demo", Sessions: []board.SessionInfo{{Name: "s1", Agents: []string{"live"}}}},
			Roster: []board.RosterEntry{{Session: "s1", Handle: "live", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastSentAt: now.Add(-time.Minute)}},
		}},
	}

	report, err := buildMetricsReport(s, board.DefaultConfig(), board.Freshness{}, now, "1h")
	if err != nil {
		t.Fatal(err)
	}
	if report.Board.ActiveWork.Active != 1 || report.Board.ActiveWork.Waiting != 0 || report.Board.ActiveWork.NotCountedTotal != 4 {
		t.Fatalf("metrics active_work = %+v", report.Board.ActiveWork)
	}
	prom := renderPrometheusMetrics(report)
	for _, want := range []string{
		fmt.Sprintf(`amq_board_wip_active{project=%q} 1`, projectID),
		fmt.Sprintf(`amq_board_wip_waiting{project=%q} 0`, projectID),
		fmt.Sprintf(`amq_board_wip_not_counted{project=%q,reason="epic"} 1`, projectID),
		fmt.Sprintf(`amq_board_wip_not_counted{project=%q,reason="blocked"} 1`, projectID),
		fmt.Sprintf(`amq_board_wip_not_counted{project=%q,reason="owner"} 1`, projectID),
		fmt.Sprintf(`amq_board_wip_not_counted{project=%q,reason="merged_open"} 0`, projectID),
		fmt.Sprintf(`amq_board_wip_not_counted{project=%q,reason="paused"} 0`, projectID),
		fmt.Sprintf(`amq_board_wip_not_counted{project=%q,reason="stale"} 1`, projectID),
	} {
		if !strings.Contains(prom, want) {
			t.Errorf("missing %q in:\n%s", want, prom)
		}
	}
	for _, forbidden := range []string{"demo-active", "demo-epic", "demo-blocked", "demo-owner", "demo-stale"} {
		if strings.Contains(prom, forbidden) {
			t.Errorf("task ID %q leaked into Prometheus output:\n%s", forbidden, prom)
		}
	}
	rawJSON, err := renderMetrics(report, "json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawJSON), `"not_counted_total": 4`) || strings.Contains(string(rawJSON), "demo-active") {
		t.Errorf("unexpected JSON metrics output:\n%s", rawJSON)
	}
}
