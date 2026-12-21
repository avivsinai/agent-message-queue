package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// watchFixture acquires no installed tools: every source is unavailable and
// the history enumerator is the fixture runner, not an installed amq. The
// publication and generation probe use the real board store.
func watchFixture(t *testing.T) (*syncRun, *board.Live) {
	t.Helper()
	home := t.TempDir()
	root := filepath.Join(home, ".agent-mail")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	host, err := boardHostID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(root, identity, host)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store.ProjectID = initial.ProjectID
	// Run the shared test binary as the history enumerator (TestMain prints the
	// empty-history JSON) instead of writing a 0o700 script, which would race
	// concurrent fork/exec in the parallel watch tests (ETXTBSY).
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runner := execRunner{amqExe: exe, amqEnv: []string{"HOME=" + home, "CLAUDE_CONFIG_DIR=" + filepath.Join(home, "claude-none"), "CODEX_HOME=" + filepath.Join(home, "codex-none"), historyFixtureEnv + "=" + root}, amqValidate: func(context.Context) error { return nil }}
	env := board.Env{Dir: home, Now: time.Now, Run: runner, LookPath: func(string) (string, error) { return "", errors.New("not installed") }}
	cfg := board.DefaultFileConfig()
	cfg.SourceGitHub = false
	loader := &board.Live{Load: func() (board.FileConfig, []string) { return cfg, nil }, Now: time.Now, Logf: func(string, ...any) {}}
	return &syncRun{dir: home, env: env, store: store, loader: loader, memos: map[string]*providerMemo{}, limits: &serveLimits{}, watch: true, held: initial, retro: retroSchedulerForFixture(store)}, loader
}

func publicationFiles(t *testing.T, store board.Store) map[string]time.Time {
	t.Helper()
	out := map[string]time.Time{}
	for _, name := range []string{"snapshot.json", "journal.jsonl", "snapshot.backup.json", "snapshot.backup.journal.jsonl"} {
		info, err := os.Stat(filepath.Join(store.Dir, name))
		if err == nil {
			out[name] = info.ModTime()
		}
	}
	return out
}

func TestWatchPassKeysClaudeHomeReference(t *testing.T) {
	run, _ := watchFixture(t)
	state, err := run.pass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(run.dir, "claude-none")
	sum := sha256.Sum256([]byte("container\x00claude-home\x00" + home))
	legacy := "container:" + hex.EncodeToString(sum[:6])
	for _, result := range state.Input.Results {
		if result.Name != "claude-tasks" {
			continue
		}
		detail := result.Result.Detail
		if !strings.Contains(detail, "Claude home container:") || !strings.Contains(detail, " is absent") {
			t.Fatalf("sync did not publish a current Claude home reference: %q", detail)
		}
		if strings.Contains(detail, legacy) || strings.Contains(detail, home) {
			t.Fatalf("sync published a retired or raw Claude home reference: %q", detail)
		}
		return
	}
	t.Fatal("sync omitted the Claude source")
}

func TestUnchangedWatchPassPublishesNothingButFreshness(t *testing.T) {
	run, _ := watchFixture(t)
	ctx := context.Background()
	first, err := run.pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := publicationFiles(t, run.store)
	second, err := run.pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second.Generation != first.Generation {
		t.Fatalf("unchanged pass published generation %d after %d", second.Generation, first.Generation)
	}
	after := publicationFiles(t, run.store)
	if len(before) != len(after) {
		t.Fatalf("publication files changed: %v -> %v", before, after)
	}
	for name, modified := range before {
		if !after[name].Equal(modified) {
			t.Errorf("unchanged pass rewrote %s", name)
		}
	}
	stamp := run.store.Freshness()
	if stamp.Generation != second.Generation || stamp.At.IsZero() {
		t.Fatalf("quiet pass did not write its freshness stamp: %+v", stamp)
	}

	// agent-message-queue-vupf installed acceptance: a restarted writer's
	// metadata must publish once even when no source fact changed. Use the
	// entire exact state above; only the prior publisher version is rewound.
	old := second
	old.Input.Version = "0.200.0"
	old, err = run.store.CommitState(ctx, board.Acquisition{ProjectID: old.ProjectID, Input: old.Input, Usage: old.Usage, UsageState: old.UsageState})
	if err != nil {
		t.Fatal(err)
	}
	run.held = old
	republished, err := run.pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if republished.Input.Version != version {
		t.Fatalf("publisher = %q, want upgraded %q", republished.Input.Version, version)
	}
	if got := OlderPublisherNotice(republished.Input.Version, version); got != "" {
		t.Fatalf("upgraded publisher kept notice: %q", got)
	}
	if republished.Generation != old.Generation+1 {
		t.Fatalf("metadata publication generation = %d, want %d", republished.Generation, old.Generation+1)
	}
	before = publicationFiles(t, run.store)
	quiet, err := run.pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if quiet.Generation != republished.Generation || quiet.Input.Version != version {
		t.Fatalf("same-version pass generation=%d publisher=%q, want unchanged %d %q", quiet.Generation, quiet.Input.Version, republished.Generation, version)
	}
	after = publicationFiles(t, run.store)
	if len(after) != len(before) {
		t.Fatalf("same-version pass added files: %v -> %v", before, after)
	}
	for name, modified := range before {
		if !after[name].Equal(modified) {
			t.Errorf("second upgraded pass rewrote %s", name)
		}
	}
}

func watchInstructionRun(t *testing.T, historyMode string) *syncRun {
	t.Helper()
	return watchInstructionRunWithCapture(t, historyMode, true)
}

func watchInstructionRunWithCapture(t *testing.T, historyMode string, heldCapture bool) *syncRun {
	t.Helper()
	run, _ := watchFixture(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(exe, filepath.Join(bin, "amq")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	runner := run.env.Run.(execRunner)
	runner.amqEnv = append(runner.amqEnv, historyFixtureEnv+"="+run.store.BaseRoot, historyInstructionEnv+"="+historyMode)
	run.env.Run = runner
	if !heldCapture {
		return run
	}
	entry := thread.Entry{ID: "capture-1", Thread: "owner-instructions", From: "user", To: []string{"user"}, Kind: "event",
		Created: "2026-01-02T03:04:05Z", Context: map[string]any{"owner_input": map[string]any{"schema": 1}}}
	blob, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(blob)
	msg := board.MessageFromEntry(run.store.BaseRoot, run.store.BaseRoot, "", entry, hex.EncodeToString(sum[:]))
	held, err := run.store.CommitState(t.Context(), board.Acquisition{ProjectID: run.held.ProjectID,
		Input: board.Input{Dir: run.dir}, Messages: []board.Message{msg}, Evidence: [][]byte{blob}})
	if err != nil {
		t.Fatal(err)
	}
	run.held = held
	return run
}

func TestWatchPassShowsUnrecordedOwnerSummary(t *testing.T) {
	for _, tc := range []struct {
		name        string
		historyMode string
		heldCapture bool
	}{
		{name: "held capture uses acquisition gate", historyMode: "3", heldCapture: true},
		{name: "new capture uses history refresh gate", historyMode: "4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearOwnerActionTestEnvironment()
			run := watchInstructionRunWithCapture(t, tc.historyMode, tc.heldCapture)
			if _, err := run.pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			state, err := run.store.ReadView(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			model := state.Project(board.DefaultConfig(), time.Now(), "test")
			var text strings.Builder
			if err := board.WriteViewText(&text, model, "instructions"); err != nil {
				t.Fatal(err)
			}
			spec, err := board.SelectView(t.Context(), "instructions", state, &model, false)
			if err != nil {
				t.Fatal(err)
			}
			fields, err := json.Marshal(spec.JSONFields(model))
			if err != nil {
				t.Fatal(err)
			}
			var html strings.Builder
			if err := board.WriteHTML(&html, model, ""); err != nil {
				t.Fatal(err)
			}
			for name, output := range map[string]string{"text": text.String(), "html": html.String()} {
				if !strings.Contains(output, "1 owner message not recorded") || !strings.Contains(output, "base root") {
					t.Fatalf("%s omitted the synced unrecorded summary: %s", name, output)
				}
			}
			if !strings.Contains(string(fields), `"count":1`) || !strings.Contains(string(fields), `"scope":"base_root"`) {
				t.Fatalf("JSON summary = %s", fields)
			}
		})
	}
}

func watchUnrecordedCommandCounter(t *testing.T, run *syncRun) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "unrecorded-reads")
	runner := run.env.Run.(execRunner)
	runner.amqEnv = append(runner.amqEnv, historyUnrecordedCountEnv+"="+path)
	run.env.Run = runner
	return path
}

func setWatchInstructionMode(run *syncRun, mode string) {
	runner := run.env.Run.(execRunner)
	for i, value := range runner.amqEnv {
		if strings.HasPrefix(value, historyInstructionEnv+"=") {
			runner.amqEnv[i] = historyInstructionEnv + "=" + mode
		}
	}
	run.env.Run = runner
}

func watchUnrecordedSummary(t *testing.T, run *syncRun) string {
	t.Helper()
	state, err := run.store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := state.Project(board.DefaultConfig(), time.Now(), "test")
	var text strings.Builder
	if err := board.WriteViewText(&text, model, "instructions"); err != nil {
		t.Fatal(err)
	}
	return text.String()
}

func unrecordedCommandCount(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(strings.Fields(string(data)))
}

func TestWatchUnrecordedMemoSkipsIdleReads(t *testing.T) {
	clearOwnerActionTestEnvironment()
	run := watchInstructionRunWithCapture(t, "3", true)
	countPath := watchUnrecordedCommandCounter(t, run)
	for key, message := range run.held.Messages {
		if message.ID == "capture-1" {
			message.Context = nil
			run.held.Messages[key] = message
		}
	}
	if _, err := run.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := unrecordedCommandCount(t, countPath); got != 1 {
		t.Fatalf("first pass commands = %d", got)
	}
	if _, err := run.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := unrecordedCommandCount(t, countPath); got != 1 {
		t.Fatalf("idle pass commands = %d", got)
	}

	// A different base-root capture on pass 3 must invalidate the memo once.
	setWatchInstructionMode(run, "7")
	if _, err := run.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := unrecordedCommandCount(t, countPath); got != 2 {
		t.Fatalf("new-capture pass commands = %d", got)
	}
	for pass := 4; pass <= 5; pass++ {
		if _, err := run.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := unrecordedCommandCount(t, countPath); got != 2 {
			t.Fatalf("idle pass %d commands = %d", pass, got)
		}
	}
	if !strings.Contains(watchUnrecordedSummary(t, run), "1 owner message not recorded") {
		t.Fatalf("memoized owner summary = %q", watchUnrecordedSummary(t, run))
	}
}

func TestWatchUnrecordedMemoDoesNotReopenEvidence(t *testing.T) {
	clearOwnerActionTestEnvironment()
	run := watchInstructionRunWithCapture(t, "3", true)
	countPath := watchUnrecordedCommandCounter(t, run)
	var capture board.Message
	for key, message := range run.held.Messages {
		if message.ID == "capture-1" {
			capture = message
			message.Context = nil
			run.held.Messages[key] = message
		}
	}
	if capture.EvidenceHash == "" {
		t.Fatal("capture fixture is missing")
	}
	if _, err := run.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run.store.Dir, "evidence", capture.EvidenceHash+".json"), []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		if _, err := run.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if got := unrecordedCommandCount(t, countPath); got != 1 || !strings.Contains(watchUnrecordedSummary(t, run), "1 owner message not recorded") {
		t.Fatalf("idle passes reads = %d summary = %q", got, watchUnrecordedSummary(t, run))
	}
}

func TestWatchUnrecordedRetryDoesNotReopenEvidence(t *testing.T) {
	clearOwnerActionTestEnvironment()
	run := watchInstructionRunWithCapture(t, "5", true)
	countPath := watchUnrecordedCommandCounter(t, run)
	var capture board.Message
	for key, message := range run.held.Messages {
		if message.ID == "capture-1" {
			capture = message
			message.Context = nil
			run.held.Messages[key] = message
		}
	}
	if capture.EvidenceHash == "" {
		t.Fatal("capture fixture is missing")
	}
	if _, err := run.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run.store.Dir, "evidence", capture.EvidenceHash+".json"), []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		if _, err := run.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	// A failed read keeps the memo in retry. Retry passes must reuse the
	// capture-evidence walk, so the corrupted envelope stays unopened.
	if got := unrecordedCommandCount(t, countPath); got != 3 || !run.unrecordedEvidenceRead || !run.unrecordedHas {
		t.Fatalf("retry passes reopened evidence: reads=%d evidenceRead=%v has=%v", got, run.unrecordedEvidenceRead, run.unrecordedHas)
	}
}

func TestWatchUnrecordedMemoRefreshTriggers(t *testing.T) {
	testWatchUnrecordedMemoRefreshTriggers(t, false)
}
func TestWatchUnrecordedMemoRefreshTriggersAfterPublication(t *testing.T) {
	testWatchUnrecordedMemoRefreshTriggers(t, true)
}
func testWatchUnrecordedMemoRefreshTriggers(t *testing.T, afterPublication bool) {
	if afterPublication {
		testWatchUnrecordedMemoRefreshTriggersAfterPublication(t)
		return
	}
	t.Run("slow interval ignores a closed history gate", func(t *testing.T) {
		clearOwnerActionTestEnvironment()
		run := watchInstructionRunWithCapture(t, "3", false)
		countPath := watchUnrecordedCommandCounter(t, run)
		start := time.Now()
		clock := start
		run.loader.Now = func() time.Time { return clock }
		for _, step := range []struct {
			at    time.Duration
			reads int
		}{{0, 0}, {59 * time.Minute, 0}, {61 * time.Minute, 1}} {
			clock = start.Add(step.at)
			if _, err := run.pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := unrecordedCommandCount(t, countPath); got != step.reads {
				t.Fatalf("at %v reads = %d, want %d", step.at, got, step.reads)
			}
		}
		if !run.unrecordedMemo.read || len(run.unrecordedMemo.captures) != 1 {
			t.Fatalf("slow interval did not repair the pruned-history zero: %#v", run.unrecordedMemo)
		}
	})
	t.Run("failed read retries", func(t *testing.T) {
		clearOwnerActionTestEnvironment()
		run := watchInstructionRunWithCapture(t, "5", true)
		countPath := watchUnrecordedCommandCounter(t, run)
		for pass := 1; pass <= 2; pass++ {
			if _, err := run.pass(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if got := unrecordedCommandCount(t, countPath); got != 2 {
			t.Fatalf("failed-read retry ran %d reads", got)
		}
	})
	t.Run("another writer publication refreshes", func(t *testing.T) {
		clearOwnerActionTestEnvironment()
		run := watchInstructionRunWithCapture(t, "3", true)
		countPath := watchUnrecordedCommandCounter(t, run)
		if _, err := run.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		held := run.held
		if _, err := run.store.CommitStateFrom(t.Context(), board.Acquisition{ProjectID: held.ProjectID, Input: held.Input}, held); err != nil {
			t.Fatal(err)
		}
		if _, err := run.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := unrecordedCommandCount(t, countPath); got != 2 {
			t.Fatalf("outside publication ran %d reads", got)
		}
	})
}

func testWatchUnrecordedMemoRefreshTriggersAfterPublication(t *testing.T) {
	t.Run("history capture after source read refreshes again", func(t *testing.T) {
		clearOwnerActionTestEnvironment()
		run := watchInstructionRunWithCapture(t, "7", true)
		countPath := watchUnrecordedCommandCounter(t, run)
		if _, err := run.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := unrecordedCommandCount(t, countPath); got != 2 {
			t.Fatalf("source read plus history capture ran %d reads, want 2", got)
		}
	})
	t.Run("degraded source does not reread until recovery", func(t *testing.T) {
		clearOwnerActionTestEnvironment()
		run := watchInstructionRunWithCapture(t, "3", true)
		countPath := watchUnrecordedCommandCounter(t, run)
		for pass := 0; pass < 2; pass++ {
			if _, err := run.pass(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		setWatchInstructionMode(run, "9")
		for pass := 0; pass < 3; pass++ {
			if _, err := run.pass(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if got := unrecordedCommandCount(t, countPath); got != 1 || !strings.Contains(watchUnrecordedSummary(t, run), "not read") {
			t.Fatalf("degraded passes reads = %d summary = %q", got, watchUnrecordedSummary(t, run))
		}
		setWatchInstructionMode(run, "3")
		if _, err := run.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := unrecordedCommandCount(t, countPath); got != 2 || !strings.Contains(watchUnrecordedSummary(t, run), "1 owner message not recorded") {
			t.Fatalf("recovered pass reads = %d summary = %q", got, watchUnrecordedSummary(t, run))
		}
	})
	t.Run("promotion invalidates the memo", func(t *testing.T) {
		clearOwnerActionTestEnvironment()
		run := watchInstructionRunWithCapture(t, "3", true)
		countPath := watchUnrecordedCommandCounter(t, run)
		for pass := 0; pass < 2; pass++ {
			if _, err := run.pass(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		setWatchInstructionMode(run, "1")
		if _, err := run.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := unrecordedCommandCount(t, countPath); got != 2 || !strings.Contains(watchUnrecordedSummary(t, run), "0 owner messages not recorded") {
			t.Fatalf("promotion pass reads = %d summary = %q", got, watchUnrecordedSummary(t, run))
		}
	})
}

func TestWatchPassReportsUnrecordedReadFailure(t *testing.T) {
	for _, tc := range []struct {
		name        string
		historyMode string
		heldCapture bool
	}{
		{name: "all-records read failed", historyMode: "5", heldCapture: true},
		{name: "history was never read", historyMode: "6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearOwnerActionTestEnvironment()
			run := watchInstructionRunWithCapture(t, tc.historyMode, tc.heldCapture)
			if _, err := run.pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			state, err := run.store.ReadView(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			model := state.Project(board.DefaultConfig(), time.Now(), "test")
			if !model.InstructionsRead {
				t.Fatal("failed all-records read also failed the open-instruction read")
			}
			spec, err := board.SelectView(t.Context(), "instructions", state, &model, false)
			if err != nil {
				t.Fatal(err)
			}
			fields, err := json.Marshal(spec.JSONFields(model))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(fields), `"instructions_read":true`) ||
				!strings.Contains(string(fields), `"unrecorded_owner_messages":{"read":false,"status":"not read","count":null,"oldest_age_seconds":null,"scope":"base_root"}`) {
				t.Fatalf("failed-read JSON = %s", fields)
			}
			var text strings.Builder
			if err := board.WriteViewText(&text, model, "instructions"); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(text.String(), "Owner messages not recorded: not read; base root only.") ||
				strings.Contains(text.String(), "0 owner messages not recorded") {
				t.Fatalf("failed-read text = %q", text.String())
			}
			problems, err := board.Check(model, board.DefaultConfig(), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			for _, problem := range problems {
				if problem.Kind == board.ProblemInstructionOverdue {
					t.Fatalf("failed unrecorded read created a Floor problem: %#v", problem)
				}
			}
		})
	}
}

func TestWatchPromotionRefreshesOnceAndIdlePassStaysQuiet(t *testing.T) {
	run := watchInstructionRun(t, "1")
	first, err := run.pass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	instructions := func(state board.Snapshot) (int, bool) {
		t.Helper()
		for _, result := range state.Input.Results {
			if result.Name == "amq" {
				return len(result.Result.Instructions), result.Result.InstructionsRead
			}
		}
		t.Fatal("missing AMQ result")
		return 0, false
	}
	if count, read := instructions(first); count != 1 || !read {
		t.Fatalf("promotion pass instructions = %d, read = %v, messages=%d", count, read, len(first.Messages))
	}
	if run.lifecycleGen != first.Generation || !run.lifecycleHas {
		t.Fatalf("memo not updated after publish: gen=%d has=%v", run.lifecycleGen, run.lifecycleHas)
	}
	second, err := run.pass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if second.Generation != first.Generation {
		t.Fatalf("idle instruction pass published %d after %d", second.Generation, first.Generation)
	}
	if count, read := instructions(second); count != 1 || !read {
		t.Fatalf("idle pass instructions = %d, read = %v", count, read)
	}
}

func TestWatchRestartReadsOwnerInstructionsWithoutNewMessages(t *testing.T) {
	for _, name := range []string{"AM_ME", "AM_ROOT", "AM_BASE_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT_ID", "AM_SESSION",
		"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_HOST_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION",
		"AI_AGENT", "CODEX_THREAD_ID", "AMQ_PI_SESSION_ID", "AMQ_MANAGED_SESSION"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	run := watchInstructionRun(t, "1")
	if _, err := run.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A restarted watcher starts from the published bytes, which hold no
	// owner rows, and its first pass sees no new history message.
	initial, err := run.store.ReadPublication(t.Context(), board.Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	run.held, run.history, run.lifecycleGen = initial, source.WatchHistory{}, 0
	for pass := range 2 {
		// The assertion below must come from this pass's mailbox read. A sidecar
		// left by the pre-restart pass would otherwise supply the row by itself.
		if err := os.Remove(filepath.Join(run.store.Dir, "owner-instructions.json")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if _, err := run.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		owner, err := run.store.ReadPublication(t.Context(), board.Snapshot{})
		if err != nil {
			t.Fatal(err)
		}
		for _, result := range owner.Input.Results {
			if result.Name == "amq" && (len(result.Result.Instructions) != 1 || !result.Result.InstructionsRead) {
				t.Fatalf("owner read after restart pass %d: instructions = %d, read = %v", pass, len(result.Result.Instructions), result.Result.InstructionsRead)
			}
		}
	}
}

func TestWatchOutsideWriterPromotionRecomputesLifecycleMemo(t *testing.T) {
	run := watchInstructionRun(t, "2")
	first, err := run.pass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	entry := thread.Entry{ID: "promote-1", Thread: "owner-instructions", From: "lead", To: []string{"user"}, Kind: "event",
		Created: "2026-01-02T03:04:05Z", Refs: []string{"capture-1"},
		Context: map[string]any{"instruction_lifecycle": map[string]any{"operation": "promote", "assignee": "coder", "schema": 1}}}
	blob, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(blob)
	msg := board.MessageFromEntry(run.store.BaseRoot, run.store.BaseRoot, "", entry, hex.EncodeToString(sum[:]))
	if _, err := run.store.CommitState(t.Context(), board.Acquisition{ProjectID: first.ProjectID,
		Input: board.Input{Dir: run.dir}, Messages: []board.Message{msg}, Evidence: [][]byte{blob}}); err != nil {
		t.Fatal(err)
	}
	second, err := run.pass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range second.Input.Results {
		if result.Name != "amq" {
			continue
		}
		if len(result.Result.Instructions) != 1 || !result.Result.InstructionsRead {
			t.Fatalf("outside-writer promotion instructions = %#v, read = %v", result.Result.Instructions, result.Result.InstructionsRead)
		}
		if run.lifecycleGen != second.Generation || !run.lifecycleHas {
			t.Fatalf("outside-writer memo gen=%d has=%v, state generation=%d", run.lifecycleGen, run.lifecycleHas, second.Generation)
		}
		return
	}
	t.Fatal("missing AMQ result")
}

func TestWatchPassPublishesConfigurationChange(t *testing.T) {
	run, loader := watchFixture(t)
	ctx := context.Background()
	cfg := board.DefaultFileConfig()
	cfg.SourceGitHub = false
	loader.Load = func() (board.FileConfig, []string) { return cfg, nil }
	first, err := run.pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Board.LivenessWindow = 2 * time.Hour
	second, err := run.pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second.Generation <= first.Generation {
		t.Fatalf("configuration edit did not publish: %d -> %d", first.Generation, second.Generation)
	}
}

func TestWatchHeldStateReloadsAnotherWritersGeneration(t *testing.T) {
	run, _ := watchFixture(t)
	ctx := context.Background()
	file := filepath.Join(run.dir, "goal")
	item := board.Item{Ref: board.Ref{Kind: "codex-goal", ID: "119f0000-0000-4000-8000-000000000002"}, Namespace: file, Container: "019f0000-0000-7000-8000-000000000002", Title: "External publication", State: board.StateActive, Structural: true, UpdatedAt: time.Now()}
	external := run.store
	if _, err := external.CommitState(ctx, board.Acquisition{ProjectID: run.held.ProjectID, Input: board.Input{Results: []board.NamedResult{{Name: "codex-goals", Result: board.Result{Status: board.StatusOK, Items: []board.Item{item}, NativeScopes: map[string]board.NativeScope{file: {Complete: true}}}}}}}); err != nil {
		t.Fatal(err)
	}
	state, err := run.loadState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Tasks) != 1 {
		t.Fatalf("held state did not read the other writer's publication: %d tasks", len(state.Tasks))
	}
}

// x36b.19 (live watch profile): an unchanged publication replayed every
// journal operation on each watch pass, even with verified state in memory.
func TestWatchRetainedPublicationAvoidsReplay(t *testing.T) {
	run, _ := watchFixture(t)
	ctx := t.Context()
	generation := run.held.Generation + 1
	type op struct {
		Path  []string `json:"p"`
		Value any      `json:"v"`
	}
	ops := []op{{Path: []string{"generation"}, Value: generation}}
	for i := range 512 {
		ops = append(ops, op{Path: []string{"dismissed", fmt.Sprint(i)}, Value: true})
	}
	record, err := json.Marshal(struct {
		Generation uint64 `json:"generation"`
		Ops        []op   `json:"ops"`
	}{generation, ops})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run.store.Dir, "journal.jsonl"), append(record, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run.loadState(ctx); err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(5, func() {
		got, err := run.loadState(ctx)
		if err != nil || got.Generation != generation || len(got.Dismissed) != 512 {
			t.Fatalf("retained publication = generation %d, %d dismissals, error %v", got.Generation, len(got.Dismissed), err)
		}
	})
	// Leave headroom for bounded file reads and locking. Replaying the
	// ordinary record would allocate for each of its 512 independent paths.
	if allocs > 200 {
		t.Fatalf("unchanged publication allocated %.0f times, want no journal replay", allocs)
	}
}

// The fleet watcher kept a verified body for every message between source passes.
func TestWatchKeepsMessageMetadataBetweenPasses(t *testing.T) {
	run, _ := watchFixture(t)
	entry := thread.Entry{ID: "retained", Thread: "review", From: "worker", To: []string{"lead"}, Body: "Read the full request.", Created: time.Now().UTC().Format(time.RFC3339Nano)}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	msg := board.MessageFromEntry(run.store.BaseRoot, run.store.BaseRoot, "", entry, hex.EncodeToString(sum[:]))
	ctx := context.Background()
	if err := run.store.Commit(ctx, board.Acquisition{ProjectID: run.held.ProjectID, Messages: []board.Message{msg}, Evidence: [][]byte{raw}}); err != nil {
		t.Fatal(err)
	}
	if _, err := run.loadState(ctx); err != nil {
		t.Fatal(err)
	}
	if len(run.held.Messages) != 0 {
		t.Fatalf("watch retained %d full message envelopes in memory; want compact index only", len(run.held.Messages))
	}
	m, ok := run.held.HistoryMeta(msg.Key)
	if !ok || m.Body != "" || m.Derived != nil || m.EvidenceHash != msg.EvidenceHash {
		t.Fatalf("watch must retain compact verified metadata without body or derived summary: ok=%v msg=%+v", ok, m)
	}
	loaded, err := run.held.HistoryLoad(ctx, msg.Key)
	if err != nil || loaded.Derived == nil || loaded.EvidenceHash != msg.EvidenceHash {
		t.Fatalf("watch must reload verified envelope from evidence on demand: err=%v msg=%+v", err, loaded)
	}
}

// The active fleet rewrote its entire publication for a single new message.
func TestWatchAllocationForOneNewMessage(t *testing.T) {
	run, _ := watchFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	message := func(i int) (board.Message, []byte) {
		entry := thread.Entry{ID: fmt.Sprintf("event-%04d", i), Thread: "review", From: "worker", To: []string{"lead"}, Body: "Please review.", Created: now.Format(time.RFC3339)}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		return board.MessageFromEntry(run.store.BaseRoot, run.store.BaseRoot, "", entry, hex.EncodeToString(sum[:])), raw
	}
	publish := func(a board.Acquisition) {
		var err error
		run.held, err = run.store.PublishPass(ctx, a, run.held, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		if _, err = run.loadState(ctx); err != nil {
			t.Fatal(err)
		}
	}
	const history = 64
	a := board.Acquisition{ProjectID: run.held.ProjectID}
	for i := range history {
		m, b := message(i)
		a.Messages = append(a.Messages, m)
		a.Evidence = append(a.Evidence, b)
	}
	publish(a)
	n := history
	allocs := testing.AllocsPerRun(1, func() {
		m, b := message(n)
		n++
		publish(board.Acquisition{ProjectID: a.ProjectID, Messages: []board.Message{m}, Evidence: [][]byte{b}})
	})
	if allocs > 3500 {
		t.Fatalf("one new message with %d existing messages allocated %.0f objects", history, allocs)
	}
	reopened, err := run.store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(reopened.Messages) != n || reopened.Messages[run.store.BaseRoot+"#event-0065"].Body != "Please review." {
		t.Fatal("cold read lost a published message")
	}
}
