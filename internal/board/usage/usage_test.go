package usage

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	topusage "github.com/avivsinai/agent-message-queue/usage"
)

var testNow = time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)

func writeFile(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func claudeLineJSON(version, msgID string) string {
	return `{"type":"assistant","timestamp":"2026-10-22T11:00:00.000Z","sessionId":"aaaaaaaa-0000-4000-8000-000000000001","cwd":"/work/demo","version":"` + version + `","message":{"id":"` + msgID + `","usage":{"input_tokens":2,"cache_creation_input_tokens":275,"cache_read_input_tokens":800,"output_tokens":650}}}`
}

var demoRoots = []string{"/work/demo"}

func TestPiUncostedHourlyCacheWriteUsesHourlyPrice(t *testing.T) {
	// agent-message-queue-qotz: a stock pi uncosted record may carry cacheWrite1h.
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "agent", "sessions", "--work-demo--", "2026-10-22T10-00-00-000Z_eeeeeeee-0000-4000-8000-000000000005.jsonl"),
		`{"type":"session","version":3,"id":"eeeeeeee-0000-4000-8000-000000000005","timestamp":"2026-10-22T10:00:00Z","cwd":"/work/demo"}`,
		`{"type":"message","id":"m1","timestamp":"2026-10-22T10:00:05Z","message":{"role":"assistant","model":"fixture-model","usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":50,"cacheWrite1h":30}}}`)
	prices := Prices{Models: []Price{{Match: "fixture-model", Rates: Rates{CacheWrite: 2, CacheWrite1h: 10}}}}
	a := Read(Config{Homes: map[string][]string{Pi: {home}}, Prices: prices}, testNow, demoRoots, nil).Accounts[0]
	if len(a.Sessions) != 1 || len(a.Sessions[0].events) != 1 {
		t.Fatalf("read = %+v, want one usage event", a.Sessions)
	}
	got, ok := prices.price(a.Sessions[0].events[0])
	if ok || got.Cost == nil || math.Abs(*got.Cost-0.00034) > 1e-12 || got.Fresh() != 50 {
		t.Fatalf("hourly fallback = %+v, %v; want cost 0.00034, fresh 50", got, ok)
	}
}

func TestModelAliasesNormalizeBeforeGroupingAndPricing(t *testing.T) {
	t.Run("claude bare family and suffix", func(t *testing.T) {
		home := t.TempDir()
		first, second := "aaaaaaaa-0000-4000-8000-000000000001", "bbbbbbbb-0000-4000-8000-000000000002"
		row := func(session, id, model string) string {
			return `{"type":"assistant","timestamp":"2026-10-22T11:00:00.000Z","sessionId":"` + session + `","cwd":"/work/demo","version":"2.1.300","message":{"id":"` + id + `","model":"` + model + `","usage":{"input_tokens":2,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0}}}`
		}
		project := filepath.Join(home, "projects", "-work-demo")
		writeFile(t, filepath.Join(project, first+".jsonl"), row(first, "full", "claude-sonnet-5-4[1m]"))
		writeFile(t, filepath.Join(project, first, "subagents", "agent-one.jsonl"), row(first, "bare", "sonnet"))
		writeFile(t, filepath.Join(project, second+".jsonl"), row(second, "fallback", "sonnet"))
		prices := Prices{Families: map[string]string{"sonnet": "claude-sonnet-5-5"}, Models: []Price{{Match: "claude-sonnet", Rates: Rates{Input: 2}}}}
		a := Read(Config{Homes: map[string][]string{Claude: {home}}, Prices: prices}, testNow, demoRoots, nil).Accounts[0]
		sessions := map[string]Session{}
		for _, s := range a.Sessions {
			sessions[s.ID] = s
		}
		for _, tc := range []struct {
			session, model string
			fresh          int64
		}{
			{first, "claude-sonnet-5-4", 4}, {second, "claude-sonnet-5-5", 2},
		} {
			models := sessions[tc.session].ByModel(testNow.Add(-span), testNow)
			counts, ok := models[tc.model]
			if len(models) != 1 || !ok || counts.Fresh() != tc.fresh || counts.Cost == nil || counts.Unpriced != 0 {
				t.Errorf("session %s models = %+v; want only priced %s", tc.session, models, tc.model)
			}
		}
	})

	t.Run("pi hosted public model", func(t *testing.T) {
		home := t.TempDir()
		writeFile(t, filepath.Join(home, "agent", "sessions", "--work-demo--", "2026-10-22T10-00-00-000Z_eeeeeeee-0000-4000-8000-000000000005.jsonl"),
			`{"type":"session","version":3,"id":"eeeeeeee-0000-4000-8000-000000000005","timestamp":"2026-10-22T10:00:00Z","cwd":"/work/demo"}`,
			`{"type":"message","id":"m1","timestamp":"2026-10-22T10:00:05Z","message":{"role":"assistant","model":"acme-host/orgname-glm-5.3-flash[1m]","usage":{"input":1000,"output":0,"cacheRead":0,"cacheWrite":0}}}`)
		a := Read(Config{Homes: map[string][]string{Pi: {home}}, Prices: shipped}, testNow, demoRoots, nil).Accounts[0]
		models := a.Sessions[0].ByModel(testNow.Add(-span), testNow)
		counts := models["orgname-glm-5.3-flash"]
		if len(models) != 1 || counts.Cost == nil || math.Abs(*counts.Cost-0.00015) > 1e-12 || counts.Unpriced != 0 {
			t.Fatalf("models = %+v; want hosted id priced as public glm-5.3-flash", models)
		}
	})
}

func TestBareFamilyResolutionSpansAccountSplitSessions(t *testing.T) {
	const root = "aaaaaaaa-0000-4000-8000-000000000001"
	sessions := []Session{
		{Harness: Claude, ID: root, RemoteKey: "first", events: []event{{model: "claude-sonnet-5-4[1m]"}}},
		{Harness: Claude, ID: root, RemoteKey: "second", events: []event{{model: "sonnet"}}, turnEvents: []event{{model: "sonnet"}}},
	}
	prices := Prices{Families: map[string]string{"sonnet": "claude-sonnet-5-5"}}
	prices.normalizeSessions(sessions)
	if got := sessions[1].events[0].model; got != "claude-sonnet-5-4" {
		t.Errorf("split-session bare model = %q; want the root session's full id", got)
	}
	if got := sessions[1].turnEvents[0].model; got != "claude-sonnet-5-4" {
		t.Errorf("split-session turn model = %q; want the root session's full id", got)
	}
}

// Each way a read can miss data leaves the totals incomplete, so the
// account must say "at least", never show a complete figure. Regression for
// Codex review of PR #1203 (P2: unreadable files, unsearchable directories
// and skipped lines counted as complete reads).
func TestIncompleteReadsKeepTheAccountPartial(t *testing.T) {
	session := func(home string) string {
		return filepath.Join(home, "projects", "-work-demo", "aaaaaaaa-0000-4000-8000-000000000001.jsonl")
	}
	unixOnly := func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("needs Unix permissions that bind the test user")
		}
	}
	partial := func(t *testing.T, home string) {
		t.Helper()
		rep := Read(Config{Homes: map[string][]string{Claude: {home}}}, testNow, demoRoots, nil)
		if a := rep.Accounts[0]; !a.Partial() {
			t.Fatalf("account is complete: %+v", a)
		}
	}
	t.Run("line over the limit", func(t *testing.T) {
		home := t.TempDir()
		long := `{"type":"assistant","usage":"` + strings.Repeat("x", maxLine) + `"}`
		writeFile(t, session(home), claudeLineJSON("2.1.300", "msg_a"), long, claudeLineJSON("2.1.300", "msg_b"))
		partial(t, home)
	})
	t.Run("unreadable file", func(t *testing.T) {
		unixOnly(t)
		home := t.TempDir()
		writeFile(t, session(home), claudeLineJSON("2.1.300", "msg_a"))
		if err := os.Chmod(session(home), 0); err != nil {
			t.Fatal(err)
		}
		partial(t, home)
	})
	t.Run("unsearchable directory", func(t *testing.T) {
		unixOnly(t)
		home := t.TempDir()
		writeFile(t, session(home), claudeLineJSON("2.1.300", "msg_a"))
		dir := filepath.Dir(session(home))
		if err := os.Chmod(dir, 0o444); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		partial(t, home)
	})
}

// Records of a format version the readers were not checked against are not
// counted, tokens or limits: the spend is unknown, not a number. Regression
// for Codex review of PR #1203 (P2: no version guard before counting).
func TestUnverifiedVersionsAreNotCounted(t *testing.T) {
	claude, codex, pi := t.TempDir(), t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(claude, "projects", "-work-demo", "aaaaaaaa-0000-4000-8000-000000000001.jsonl"),
		claudeLineJSON("3.0.0", "msg_a"))
	writeFile(t, filepath.Join(codex, "sessions", "2026", "10", "22", "rollout-2026-10-22T06-00-00-cccccccc-0000-4000-8000-000000000003.jsonl"),
		`{"timestamp":"2026-10-22T06:00:00.000Z","type":"session_meta","payload":{"id":"cccccccc-0000-4000-8000-000000000003","cwd":"/work/demo","cli_version":"1.0.0","source":"cli"}}`,
		`{"timestamp":"2026-10-22T11:00:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":800,"output_tokens":100,"total_tokens":1100}}}}`)
	writeFile(t, filepath.Join(pi, "agent", "sessions", "--work-demo--", "2026-10-22T10-00-00-000Z_eeeeeeee-0000-4000-8000-000000000005.jsonl"),
		`{"type":"session","version":4,"id":"eeeeeeee-0000-4000-8000-000000000005","timestamp":"2026-10-22T10:00:00.000Z","cwd":"/work/demo"}`,
		`{"type":"message","timestamp":"2026-10-22T10:00:05.000Z","message":{"role":"assistant","usage":{"input":100,"output":50,"cacheRead":0,"cacheWrite":0}}}`)
	cfg := Config{Homes: map[string][]string{Claude: {claude}, Codex: {codex}, Pi: {pi}}}
	rep := Read(cfg, testNow, demoRoots, nil)
	if len(rep.Accounts) != 3 {
		t.Fatalf("accounts = %d, want 3", len(rep.Accounts))
	}
	for _, a := range rep.Accounts {
		for _, s := range a.Sessions {
			if c, _ := s.Totals(testNow.Add(-span), testNow); c.Fresh() != 0 || c.CacheRead != 0 {
				t.Errorf("%s counted an unverified record: %+v", a.Key, c)
			}
		}
		if !a.Partial() {
			t.Errorf("%s totals look complete despite an unverified file", a.Key)
		}
		var reasons []string
		for _, l := range a.Limits {
			reasons = append(reasons, l.Reason)
		}
		if !strings.Contains(strings.Join(reasons, "; "), "not verified") {
			t.Errorf("%s limits = %v, want the unverified version named", a.Key, reasons)
		}
	}
}

// Listing session files and reading one long line both spend the run's
// budget: a spent wall budget lists nothing more, and a byte budget stops
// inside a line instead of after it. Regression for Codex review of
// PR #1203 (P2: discovery outside the budget; a long line read whole).
func TestReaderStaysInsideItsBudget(t *testing.T) {
	t.Run("listing", func(t *testing.T) {
		// The wall budget is spent as soon as the run starts.
		home := t.TempDir()
		for _, slug := range []string{"-work-demo", "-work-other"} {
			writeFile(t, filepath.Join(home, "projects", slug, "aaaaaaaa-0000-4000-8000-000000000001.jsonl"), claudeLineJSON("2.1.300", "msg_a"))
		}
		t0, started := time.Now(), false
		clock := func() time.Time {
			if !started {
				started = true
				return t0
			}
			return t0.Add(time.Hour)
		}
		rep := read(Config{Homes: map[string][]string{Claude: {home}}}, testNow, demoRoots, nil, clock)
		if a := rep.Accounts[0]; a.Files != 0 || !a.Partial() {
			t.Fatalf("spent budget still listed %d files (partial %v)", a.Files, a.Partial())
		}
	})
	t.Run("large directory", func(t *testing.T) {
		// The clock runs out after the second check: on the listing of a
		// directory with more than two batches of entries, that is before the
		// third batch, so no session below it is listed.
		root := t.TempDir()
		for i := 0; i < 3*listBatch; i++ {
			dir := filepath.Join(root, fmt.Sprintf("d%04d", i))
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if i >= 2*listBatch {
				writeFile(t, filepath.Join(dir, "s.jsonl"), "{}")
			}
		}
		t0 := time.Now()
		calls := 0
		b := &budget{deadline: t0.Add(time.Second), bytes: 1 << 30, clock: func() time.Time {
			calls++
			if calls > 2 {
				return t0.Add(time.Hour)
			}
			return t0
		}}
		files, cut := listPattern(root, []string{"*", "s.jsonl"}, testNow.Add(-span), func(string) bool { return false }, b)
		if len(files) != 0 || !cut {
			t.Fatalf("listed %d sessions (cut %v) after the budget ran out inside a directory", len(files), cut)
		}
	})
	t.Run("nested workflow byte budget", func(t *testing.T) {
		home := t.TempDir()
		path := filepath.Join(home, "projects", "-work-demo", "session", "subagents", "workflows", "review", "agent-child.jsonl")
		writeFile(t, path, claudeLineJSON("2.1.300", "nested-budget")+strings.Repeat(" ", 256))
		now := time.Now()
		a := Read(Config{Homes: map[string][]string{Claude: {home}}, BudgetBytes: 1, BudgetWall: time.Hour}, now, demoRoots, nil).Accounts[0]
		if a.Files != 1 || !a.Partial() {
			t.Fatalf("nested byte-budget read = %d files, partial %v", a.Files, a.Partial())
		}
	})
	t.Run("long line", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "long.jsonl")
		writeFile(t, path, `{"usage":"`+strings.Repeat("x", 3<<20)+`"}`)
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		const allowance = 64 << 10
		b := &budget{deadline: time.Now().Add(time.Hour), bytes: allowance, clock: time.Now}
		skipped := 0
		done := scan(f, 0, claudeUsageKeys, b, &skipped, func([]byte) bool { return true }).done
		if spent := allowance - b.bytes; done || spent > allowance+1<<20 {
			t.Fatalf("read %d bytes on a %d byte budget (done %v), want a stop within one chunk", spent, allowance, done)
		}
	})
}

// A one-shot board must count this project's recent sessions even when the
// home holds many files of other projects: listing them cannot spend the
// budget reading needs. Regression for the live board of 2026-10-25, whose
// Claude account read "partial: 0 of 560 files; session files not all
// listed".
func TestListingCannotStarveRecentProjectSessions(t *testing.T) {
	home := t.TempDir()
	at := func(path string, mtime time.Time, lines ...string) {
		writeFile(t, path, lines...)
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	other := `{"type":"assistant","timestamp":"2026-10-22T11:50:00.000Z","sessionId":"bbbbbbbb-0000-4000-8000-000000000002","cwd":"/work/other","version":"2.1.300","message":{"id":"msg_o","usage":{"input_tokens":1,"output_tokens":1}}}`
	for d := 0; d < 6; d++ {
		for i := 0; i < 50; i++ {
			at(filepath.Join(home, "projects", fmt.Sprintf("-work-other-%d", d), fmt.Sprintf("old-%02d.jsonl", i)), testNow.Add(-10*24*time.Hour), other)
		}
	}
	for i := 0; i < 20; i++ {
		at(filepath.Join(home, "projects", "-work-other-0", fmt.Sprintf("busy-%02d.jsonl", i)), testNow.Add(-10*time.Minute), other)
	}
	for i := 0; i < 3; i++ {
		at(filepath.Join(home, "projects", "-work-demo", fmt.Sprintf("recent-%d.jsonl", i)), testNow.Add(-time.Hour), claudeLineJSON("2.1.300", fmt.Sprintf("msg_%d", i)))
	}
	// Each budget check advances the clock 10 ms, so the 1 s budget holds
	// 100 checks: fewer than one listing of every file needs.
	t0 := time.Now()
	ticks := 0
	clock := func() time.Time {
		ticks++
		return t0.Add(time.Duration(ticks) * 10 * time.Millisecond)
	}
	cfg := Config{Homes: map[string][]string{Claude: {home}}, BudgetWall: time.Second}
	a := read(cfg, testNow, []string{"/work/demo"}, nil, clock).Accounts[0]
	var fresh int64
	for _, s := range a.Sessions {
		c, _ := s.Totals(testNow.Add(-span), testNow)
		fresh += c.Fresh()
	}
	if want := int64(3 * (2 + 275 + 650)); fresh != want || a.Read < 3 {
		t.Fatalf("project sessions counted %d fresh tokens from %d of %d files (%s), want %d", fresh, a.Read, a.Files, a.Detail, want)
	}
	if !a.Partial() {
		t.Fatalf("account is complete although the budget stopped it: %+v", a)
	}
}

// The watcher held an expanded event for each Pi entry during fork
// deduplication and then copied it into the owning session. Check the
// per-entry cost directly, independent of runtime GC and allocator timing.
func TestPiForkIndexIsSmallerThanAnEvent(t *testing.T) {
	var entries piEntries
	if size := unsafe.Sizeof(entries.list[0]); size >= unsafe.Sizeof(event{}) {
		t.Fatalf("fork index holds %d bytes per entry, a full event is %d", size, unsafe.Sizeof(event{}))
	}
}

// Each spend record counts once, at its final value. Regressions for the
// design review of usage-library-design-r2 (2026-10-25): Claude kept the
// first streaming row of a message although a later row carries the final
// output; a Codex total that went down counted again in full; a pi fork
// copies its parent's entries, which counted twice. The copies belong to the
// parent's worker, never to the fork's, even when the newer fork is read
// first and its header has the copied entry's timestamp (Codex review of
// PR #1227, P2, two rounds).
func TestEachSpendRecordCountsOnce(t *testing.T) {
	const sid = "aaaaaaaa-0000-4000-8000-000000000001"
	claudeRow := func(out int) string {
		return `{"type":"assistant","timestamp":"2026-10-22T11:00:00.000Z","sessionId":"` + sid + `","cwd":"/work/demo","version":"2.1.300","message":{"id":"msg_a","usage":{"input_tokens":2,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":` + fmt.Sprint(out) + `}}}`
	}
	codexTotal := func(at string, total int) string {
		return `{"timestamp":"2026-10-22T` + at + `.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":` + fmt.Sprint(total) + `,"cached_input_tokens":0,"output_tokens":0,"total_tokens":` + fmt.Sprint(total) + `}}}}`
	}
	// xs67: request records survive a legacy mirror, a long cumulative increment,
	// a fork that rewrites timestamps, and archiving the original file.
	const rollout = "sessions/2026/10/22/rollout-"
	header := func(id, parent string) string {
		return fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/work/demo","cli_version":"0.174.0","forked_from_id":%q}}`, id, parent)
	}
	const legacyTurn = `{"type":"turn_context","payload":{"turn_id":"legacy","model":"gpt-6.2-sol"}}`
	const turn = `{"type":"turn_context","payload":{"turn_id":"turn","model":"gpt-6.2-sol"}}`
	request := func(id string, input, total int) string {
		return fmt.Sprintf(`{"timestamp":"2026-10-22T11:00:01Z","type":"token_usage_record","payload":{"thread_id":"thread","session_id":"thread","turn_id":"turn","response_id":%q,"usage":{"input_tokens":%d,"total_tokens":%d},"thread_token_usage":{"input_tokens":%d,"total_tokens":%d}}}`, id, input, input, total, total)
	}
	piEntry := func(id, at string, in, out int) string {
		return `{"type":"message","id":"` + id + `","parentId":null,"timestamp":"2026-10-22T` + at + `.000Z","message":{"role":"assistant","usage":{"input":` + fmt.Sprint(in) + `,"output":` + fmt.Sprint(out) + `,"cacheRead":0,"cacheWrite":0}}}`
	}
	const (
		piParent = "eeeeeeee-0000-4000-8000-000000000005"
		piFork   = "ffffffff-0000-4000-8000-000000000006"
		piDir    = "agent/sessions/--work-demo--/"
	)
	parentFile := piDir + "2026-10-22T10-00-00-000Z_" + piParent + ".jsonl"
	forkFile := piDir + "2026-10-22T10-30-00-000Z_" + piFork + ".jsonl"
	parentWorker, forkWorker := RosterKey{Session: "s", Handle: "parent"}, RosterKey{Session: "s", Handle: "fork"}
	type priceCheck struct {
		dollars  float64
		unpriced int64
	}
	for _, tc := range []struct {
		name    string
		harness string
		files   map[string][]string
		want    int64
		// mtime, mapping and workers check attribution: each file's
		// modification time, the session-to-worker mapping, and each
		// worker's fresh tokens.
		mtime   map[string]time.Time
		mapping Mapping
		workers map[RosterKey]int64
		price   *priceCheck
	}{
		{"claude streaming rows", Claude, map[string][]string{
			"projects/-work-demo/" + sid + ".jsonl": {claudeRow(1), claudeRow(650)},
		}, 2 + 650, nil, nil, nil, nil},
		// Regression (agent-message-queue-3dbw): a Claude response forked or
		// copied into a second session file shares (message id, request id)
		// with the original. Count it once, at the session that holds the
		// first visit of the key; a later-visited file that holds an earlier
		// partial row does not displace the complete row.
		{"claude copy counted once by request id", Claude, map[string][]string{
			"projects/-work-demo/aaaaaaaa-0000-4000-8000-000000000001.jsonl": {
				`{"type":"assistant","timestamp":"2026-10-22T10:00:04.000Z","sessionId":"aaaaaaaa-0000-4000-8000-000000000001","cwd":"/work/demo","version":"2.1.300","message":{"id":"msg_a","usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1000}},"requestId":"req-001"}`,
			},
			// Second file holds only an earlier partial row of the same key. The
			// winner rule keeps the complete row's 1000 tokens; the old
			// last-visit-wins rule would replace it with 50. The original file's
			// later mtime makes it visit first; the second file's visit then
			// offers an older row and the rule keeps the complete one.
			"projects/-work-demo/cccccccc-0000-4000-8000-000000000007.jsonl": {
				`{"type":"assistant","timestamp":"2026-10-22T10:00:01.000Z","sessionId":"cccccccc-0000-4000-8000-000000000007","cwd":"/work/demo","version":"2.1.300","message":{"id":"msg_a","usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":50}},"requestId":"req-001"}`,
			},
		}, 1000, map[string]time.Time{
			"projects/-work-demo/aaaaaaaa-0000-4000-8000-000000000001.jsonl": testNow.Add(-5 * time.Minute),
			"projects/-work-demo/cccccccc-0000-4000-8000-000000000007.jsonl": testNow.Add(-60 * time.Minute),
		}, nil, nil, nil},
		{"codex total goes down", Codex, map[string][]string{
			"sessions/2026/10/22/rollout-2026-10-22T11-00-00-cccccccc-0000-4000-8000-000000000003.jsonl": {
				`{"timestamp":"2026-10-22T11:00:00.000Z","type":"session_meta","payload":{"id":"cccccccc-0000-4000-8000-000000000003","cwd":"/work/demo","cli_version":"0.163.0","source":"cli"}}`,
				codexTotal("11:00:01", 1000), codexTotal("11:00:02", 1500), codexTotal("11:00:03", 1200),
			},
		}, 1500, nil, nil, nil, nil},
		{"codex request and legacy spans", Codex, map[string][]string{
			rollout + "main.jsonl": {header("thread", ""), legacyTurn, codexTotal("11:00:00", 100), turn, request("r1", 500, 600), codexTotal("11:00:02", 600), request("r2", 300, 900)},
			rollout + "copy.jsonl": {header("thread", ""), legacyTurn, codexTotal("11:00:00", 100), turn, codexTotal("11:00:02", 600), request("r2", 300, 900)},
		}, 900, map[string]time.Time{rollout + "copy.jsonl": testNow, rollout + "main.jsonl": testNow.Add(-time.Minute)}, nil, nil, &priceCheck{dollars: 0.0018}},
		{"codex request tiers", Codex, map[string][]string{
			rollout + "main.jsonl": {header("thread", ""), turn, request("r1", 150000, 150000), request("r2", 150000, 300000), codexTotal("11:00:02", 300000)},
		}, 300000, nil, nil, nil, &priceCheck{dollars: 0.60}},
		{"codex inherited prefix", Codex, map[string][]string{
			rollout + "parent.jsonl": {header("thread", ""), turn, codexTotal("11:00:01", 1000)},
			rollout + "fork.jsonl":   {header("fork", "thread"), turn, codexTotal("11:01:01", 1000), codexTotal("11:01:03", 1300)},
		}, 1300, nil, nil, nil, &priceCheck{dollars: 0.0026}},
		{"codex legacy tier without request sizes", Codex, map[string][]string{
			rollout + "main.jsonl": {header("thread", ""), turn, codexTotal("11:00:01", 300000)},
		}, 300000, nil, nil, nil, &priceCheck{unpriced: 300000}},
		{"codex archived rollout", Codex, map[string][]string{
			"archived_sessions/rollout-old.jsonl": {header("thread", ""), turn, codexTotal("11:00:01", 1000)},
		}, 1000, nil, nil, nil, &priceCheck{dollars: 0.002}},
		{"pi fork copies parent entries", Pi, map[string][]string{
			parentFile: {
				`{"type":"session","version":3,"id":"` + piParent + `","timestamp":"2026-10-22T10:00:00.000Z","cwd":"/work/demo"}`,
				piEntry("a1b2c3d4", "10:00:05", 100, 50),
			},
			forkFile: {
				`{"type":"session","version":3,"id":"` + piFork + `","timestamp":"2026-10-22T10:00:05.000Z","cwd":"/work/demo","parentSession":@parent}`,
				piEntry("a1b2c3d4", "10:00:05", 100, 50),
				piEntry("b5c6d7e8", "10:31:00", 10, 5),
			},
		}, 165,
			map[string]time.Time{parentFile: testNow.Add(-90 * time.Minute), forkFile: testNow.Add(-30 * time.Minute)},
			Mapping{{Harness: Pi, ID: piParent}: parentWorker, {Harness: Pi, ID: piFork}: forkWorker},
			map[RosterKey]int64{parentWorker: 150, forkWorker: 15}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			// @parent is the parent file's path as pi records it.
			parent, err := json.Marshal(filepath.Join(home, filepath.FromSlash(parentFile)))
			if err != nil {
				t.Fatal(err)
			}
			for path, lines := range tc.files {
				full := filepath.Join(home, filepath.FromSlash(path))
				for i := range lines {
					lines[i] = strings.ReplaceAll(lines[i], "@parent", string(parent))
				}
				writeFile(t, full, lines...)
				if at, ok := tc.mtime[path]; ok {
					if err := os.Chtimes(full, at, at); err != nil {
						t.Fatal(err)
					}
				}
			}
			a := Read(Config{Prices: shipped, Homes: map[string][]string{tc.harness: {home}}}, testNow, demoRoots, tc.mapping).Accounts[0]
			var dollars float64
			var unpriced int64
			var fresh int64
			workers := map[RosterKey]int64{}
			for _, s := range a.Sessions {
				c, _ := s.Totals(testNow.Add(-span), testNow)
				fresh += c.Fresh()
				unpriced += s.ByModel(testNow.Add(-span), testNow)["gpt-6.2-sol"].Unpriced
				if c.Cost != nil {
					dollars += *c.Cost
				}
				if w, ok := tc.mapping[SessionRef{Harness: s.Harness, ID: s.ID}]; ok {
					workers[w] += c.Fresh()
				}
			}
			if pc := tc.price; pc != nil {
				if math.Abs(dollars-pc.dollars) > 1e-10 || unpriced != pc.unpriced {
					t.Errorf("cost $%.8f, %d unpriced model tokens; want $%.8f, %d", dollars, unpriced, pc.dollars, pc.unpriced)
				}
				if pc.unpriced > 0 && (!a.Partial() || !strings.Contains(a.Detail, "request")) {
					t.Errorf("unresolved spend lacks a partial account and reason: %q", a.Detail)
				}
			}
			if fresh != tc.want {
				t.Fatalf("counted %d fresh tokens, want %d", fresh, tc.want)
			}
			for w, want := range tc.workers {
				if workers[w] != want {
					t.Fatalf("worker %s counted %d fresh tokens, want %d (all: %v)", w.Handle, workers[w], want, workers)
				}
			}
		})
	}
}

// "windows not reported by this plan" is a claim about the plan, so it needs
// a rate limit report that carried no windows; with none read, the windows
// are unknown. Regression for the design review of usage-library-design-r2
// (2026-10-25): the text showed with no Codex record read at all.
func TestCodexPlanWindowsNeedARateLimitReport(t *testing.T) {
	a := Read(Config{Homes: map[string][]string{Codex: {t.TempDir()}}}, testNow, demoRoots, nil).Accounts[0]
	for _, l := range a.Limits {
		if strings.Contains(l.Reason, "not reported by this plan") {
			t.Fatalf("limit %+v claims the plan's windows with no rate limit report read", l)
		}
	}
}

// Review of the Floor build: Claude Code writes API errors (a 401 that asks
// for /login, a usage limit) into the transcript as "<synthetic>" turns with
// a message id and zero usage. Counting them advanced the newest spend time,
// so a seat whose every turn failed read as working.
func TestClaudeErrorTurnsAreNotSpend(t *testing.T) {
	const sid = "aaaaaaaa-0000-4000-8000-000000000001"
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "projects", "-work-demo", sid+".jsonl"),
		claudeLineJSON("2.1.300", "msg_a"),
		`{"type":"assistant","timestamp":"2026-10-22T11:30:00.000Z","sessionId":"`+sid+`","cwd":"/work/demo","version":"2.1.300","isApiErrorMessage":true,"error":"authentication_failed","message":{"id":"0f1e2d3c-0000-4000-8000-000000000009","model":"<synthetic>","role":"assistant","usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"content":[{"type":"text","text":"Please run /login · API Error: 401"}]}}`)
	a := Read(Config{Homes: map[string][]string{Claude: {home}}}, testNow, demoRoots, nil).Accounts[0]
	if len(a.Sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(a.Sessions))
	}
	if _, asOf := a.Sessions[0].Totals(testNow.Add(-span), testNow); !asOf.Equal(time.Date(2026, 10, 22, 11, 0, 0, 0, time.UTC)) {
		t.Errorf("newest spend at %v, want the real turn at 11:00", asOf)
	}
}

// A byte budget that cannot hold every file still reads the mapped session
// whole, subagents included, and this project's own sessions before other
// folders. Regressions for the live board of 2026-11-02: a mapped worker's
// subagent files were ordered by age with the rest, and sibling folders
// named <project>-wt-scratch-* were read first as if they were the
// project's, so the same window read less from one run to the next.
func TestByteBudgetReadsTheMappedSessionAndTheProjectFirst(t *testing.T) {
	const mapped, other = "aaaaaaaa-0000-4000-8000-000000000001", "bbbbbbbb-0000-4000-8000-000000000002"
	row := func(sid, cwd, id string, out int) string {
		return `{"type":"assistant","timestamp":"2026-10-22T11:00:00.000Z","sessionId":"` + sid + `","cwd":"` + cwd + `","version":"2.1.300","message":{"id":"` + id + `","usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":` + fmt.Sprint(out) + `}}}`
	}
	// pad is a line larger than the whole budget.
	pad := `{"type":"user","text":"` + strings.Repeat("x", 256<<10) + `"}`
	at := func(path string, age time.Duration, lines ...string) {
		writeFile(t, path, lines...)
		if err := os.Chtimes(path, testNow.Add(-age), testNow.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	fresh := func(a Account, sid string) int64 {
		for _, s := range a.Sessions {
			if s.ID == sid {
				c, _ := s.Totals(testNow.Add(-span), testNow)
				return c.Fresh()
			}
		}
		return 0
	}
	run := func(home string, mapping Mapping) Account {
		cfg := Config{Homes: map[string][]string{Claude: {home}}, BudgetBytes: 64 << 10}
		return read(cfg, testNow, demoRoots, mapping, func() time.Time { return testNow }).Accounts[0]
	}
	t.Run("mapped subagents before other sessions", func(t *testing.T) {
		home := t.TempDir()
		dir := filepath.Join(home, "projects", "-work-demo")
		at(filepath.Join(dir, mapped+".jsonl"), 3*time.Hour, row(mapped, "/work/demo", "msg_main", 1))
		at(filepath.Join(dir, mapped, "subagents", "agent-a1.jsonl"), 5*time.Hour, row(mapped, "/work/demo", "msg_sub", 2))
		at(filepath.Join(dir, other+".jsonl"), time.Hour, row(other, "/work/demo", "msg_other", 4), pad)
		a := run(home, Mapping{{Harness: Claude, ID: mapped}: {Session: "s1", Handle: "w"}})
		if got := fresh(a, mapped); got != 3 {
			t.Fatalf("mapped session counted %d fresh tokens (%s), want 3 with its subagent", got, a.Detail)
		}
	})
	t.Run("project folder before sibling folders", func(t *testing.T) {
		home := t.TempDir()
		at(filepath.Join(home, "projects", "-work-demo", other+".jsonl"), 2*time.Hour, row(other, "/work/demo", "msg_other", 4))
		at(filepath.Join(home, "projects", "-work-demo-wt-scratch-x", mapped+".jsonl"), time.Hour, pad, row(mapped, "/work/demo-wt-scratch-x", "msg_sib", 8))
		a := run(home, nil)
		if got := fresh(a, other); got != 4 {
			t.Fatalf("project session counted %d fresh tokens (%s), want 4", got, a.Detail)
		}
	})
}

// The newest counted response's prompt size (input + cache reads + cache
// writes) is the seat's context fact; the board shows it per worker. One
// happy path per harness reader, from measured seats. Origin: Field
// observation, 2026-11-25: a seat's latest response carried an 888K-token
// context and the board showed only window sums. (Claude and pi record it
// per response; Codex's delta between cumulative totals is the response.)
func TestLastResponseContextIsTheNewestCountedEvent(t *testing.T) {
	const claudeID = "aaaaaaaa-0000-4000-8000-000000000001"
	claudeRow := func(at, id string, in, read int) string {
		return `{"type":"assistant","timestamp":"2026-10-22T` + at + `.000Z","sessionId":"` + claudeID + `","cwd":"/work/demo","version":"2.1.300","message":{"id":"` + id + `","model":"claude-test-1","usage":{"input_tokens":` + fmt.Sprint(in) + `,"cache_creation_input_tokens":0,"cache_read_input_tokens":` + fmt.Sprint(read) + `,"output_tokens":10}}}`
	}
	codexTurn := `{"timestamp":"2026-10-22T11:00:00.500Z","type":"turn_context","payload":{"cwd":"/work/demo","model":"gpt-test-1"}}`
	codexMeta := `{"timestamp":"2026-10-22T11:00:00.000Z","type":"session_meta","payload":{"id":"cccccccc-0000-4000-8000-000000000003","cwd":"/work/demo","cli_version":"0.163.0","source":"cli"}}`
	codexTotal := func(at string, in, cached int) string {
		return `{"timestamp":"2026-10-22T` + at + `.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":` + fmt.Sprint(in) + `,"cached_input_tokens":` + fmt.Sprint(cached) + `,"output_tokens":0,"total_tokens":` + fmt.Sprint(in+cached) + `}}}}`
	}
	piLine := func(at, id string, in int) string {
		return `{"type":"message","id":"` + id + `","timestamp":"2026-10-22T` + at + `.000Z","message":{"role":"assistant","provider":"test","model":"pi-test-1","usage":{"input":` + fmt.Sprint(in) + `,"output":5,"cacheRead":0,"cacheWrite":0}}}`
	}
	piHeader := `{"type":"session","version":3,"id":"eeeeeeee-0000-4000-8000-000000000005","timestamp":"2026-10-22T10:00:00.000Z","cwd":"/work/demo"}`
	for _, tc := range []struct {
		name       string
		harness    string
		files      map[string][]string
		wantTokens int64
		wantAt     string
		// wantModel is the model every counted response of the session
		// keeps (field, 2026-11-26: the board could not say which model
		// spent what).
		wantModel string
	}{
		{"claude", Claude, map[string][]string{
			"projects/-work-demo/" + claudeID + ".jsonl": {
				claudeRow("10:00:00", "msg_a", 100, 1000),
				// The newest message's full prompt is the context, not a
				// window sum of both messages.
				claudeRow("11:00:00", "msg_b", 2, 886312),
			},
		}, 2 + 886312, "2026-10-22T11:00:00Z", "claude-test-1"},
		{"codex", Codex, map[string][]string{
			"sessions/2026/10/22/rollout-2026-10-22T11-00-00-cccccccc-0000-4000-8000-000000000003.jsonl": {
				codexMeta,
				codexTurn,
				codexTotal("11:00:01", 1000, 800),
				codexTotal("11:00:02", 1000, 800),    // repeated total: no spend
				codexTotal("11:00:03", 1000, 800),    // repeated total: no spend
				codexTotal("11:00:05", 109435, 1000), // the delta is the response
			},
		}, 108235 + 200, "2026-10-22T11:00:05Z", "gpt-test-1"},
		{"pi", Pi, map[string][]string{
			"agent/sessions/--work-demo--/2026-10-22T10-00-00-000Z_eeeeeeee-0000-4000-8000-000000000005.jsonl": {
				piHeader,
				piLine("10:00:05", "a1b2c3d4", 100),
				piLine("11:00:00", "b5c6d7e8", 86359),
			},
		}, 86359, "2026-10-22T11:00:00Z", "pi-test-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			for path, lines := range tc.files {
				writeFile(t, filepath.Join(home, filepath.FromSlash(path)), lines...)
			}
			a := Read(Config{Homes: map[string][]string{tc.harness: {home}}}, testNow, demoRoots, nil).Accounts[0]
			if len(a.Sessions) != 1 {
				t.Fatalf("sessions = %d, want 1", len(a.Sessions))
			}
			got, at := a.Sessions[0].Last()
			if got.In+got.CacheRead+got.CacheWrite != tc.wantTokens {
				t.Errorf("last response = %d in + %d cached + %d written, want %d context tokens", got.In, got.CacheRead, got.CacheWrite, tc.wantTokens)
			}
			wantAt, _ := time.Parse(time.RFC3339, tc.wantAt)
			if !at.Equal(wantAt) {
				t.Errorf("last response at %v, want %v", at, wantAt)
			}
			if models := a.Sessions[0].ByModel(testNow.Add(-span), testNow); len(models) != 1 || models[tc.wantModel].Fresh() == 0 {
				t.Errorf("spend by model = %v, want all of it on %q", models, tc.wantModel)
			}
		})
	}
}

// A user price entry replaces the shipped one with the same match; a
// refused entry is named in a warning and ignored, and usage stays on
// (field, 2026-11-26: the board had no price table to override).
func TestUserPricesOverrideTheShippedTable(t *testing.T) {
	shippedOpus, ok := shipped.lookup("claude-opus-5-5")
	if !ok {
		t.Fatal("the shipped table has no claude-opus-5-5 entry")
	}
	for _, tc := range []struct {
		name      string
		entry     string
		wantInput float64
		warning   string
	}{
		{"override", `{"match":"claude-opus-5-5","input":1,"cache_read":0.1,"cache_write":1.25,"output":5,"source":"user"}`, 1, ""},
		{"wrong type", `{"match":"claude-opus-5-5","input":"1","cache_read":0.1,"cache_write":1.25,"output":5}`, shippedOpus.Input, "usage.prices.models[0]"},
		{"missing class", `{"match":"claude-opus-5-5","input":1,"cache_read":0.1,"output":5}`, shippedOpus.Input, "cache_write needs a price"},
		// Review of the first cut: a finite huge price made the cost +Inf,
		// and the usage view no longer encoded as JSON.
		{"price out of range", `{"match":"claude-opus-5-5","input":1e308,"cache_read":0.1,"cache_write":1.25,"output":5}`, shippedOpus.Input, "input needs a price from 0 to 1000000"},
		// Review of the first cut: a repeated match was taken silently and
		// the last entry won.
		{"repeated match", `{"match":"claude-opus-5-5","input":1,"cache_read":0.1,"cache_write":1.25,"output":5},{"match":"claude-opus-5-5","input":2,"cache_read":0.1,"cache_write":1.25,"output":5}`, 1, `usage.prices.models[1]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "board.json")
			writeFile(t, path, `{"usage":{"prices":{"families":{"sonnet":"claude-sonnet-5"},"models":[`+tc.entry+`]}}}`)
			st, err := LoadSettings(path, t.TempDir())
			if err != nil || !st.Enabled {
				t.Fatalf("LoadSettings = enabled %v, err %v; want usage on", st.Enabled, err)
			}
			got, ok := st.Config.Prices.lookup("claude-opus-5-5")
			if !ok || got.Input != tc.wantInput {
				t.Errorf("input price = %v (found %v), want %v", got.Input, ok, tc.wantInput)
			}
			if family := st.Config.Prices.Families["sonnet"]; family != "claude-sonnet-5" {
				t.Errorf("sonnet fallback = %q, want user override", family)
			}
			switch {
			case tc.warning == "" && len(st.Warnings) > 0:
				t.Errorf("warnings = %q, want none", st.Warnings)
			case tc.warning != "" && (len(st.Warnings) != 1 || !strings.Contains(st.Warnings[0], tc.warning)):
				t.Errorf("warnings = %q, want one naming %q", st.Warnings, tc.warning)
			}
		})
	}
}

func TestUserPriceOverrideCarriesDeploymentSuffixes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.json")
	writeFile(t, path, `{"usage":{"prices":{"models":[{"match":"public-model","input":1,"cache_read":1,"cache_write":1,"output":1,"kind":"public API equivalent","suffixes":["-x1"]}]}}}`)
	st, err := LoadSettings(path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Config.Prices.lookup("acme-host/org-public-model-x1"); !ok {
		t.Fatal("user suffix override did not match its hosted deployment")
	}
}

// x36b.14: Codex and pi session files put a time prefix before the native
// session id while Claude Code does not. Both ListedIDs and read-priority
// mapping must extract the same native id from each real filename form.
func TestSessionFileIDMatchesListedIDsAndMapping(t *testing.T) {
	for _, tc := range []struct {
		name    string
		harness string
		relPath string
		wantID  string
	}{
		{
			name:    "claude session",
			harness: Claude,
			relPath: "projects/-work-demo/ed079f80-c4bc.jsonl",
			wantID:  "ed079f80-c4bc",
		},
		{
			name:    "claude subagent maps to owning session",
			harness: Claude,
			relPath: "projects/-work-demo/ed079f80-c4bc/subagents/agent-a1b2.jsonl",
			wantID:  "ed079f80-c4bc",
		},
		{
			name:    "claude workflow subagent maps to owning session",
			harness: Claude,
			relPath: "projects/-work-demo/ed079f80-c4bc/subagents/workflows/review/agent-a1b2.jsonl",
			wantID:  "ed079f80-c4bc",
		},
		{
			name:    "codex timestamped rollout",
			harness: Codex,
			relPath: "sessions/2026/11/28/rollout-2026-11-28T14-51-08-01a22235-9c37.jsonl",
			wantID:  "01a22235-9c37",
		},
		{
			name:    "codex untimestamped rollout",
			harness: Codex,
			relPath: "sessions/2026/11/28/rollout-thread-1.jsonl",
			wantID:  "thread-1",
		},
		{
			name:    "pi timestamped session",
			harness: Pi,
			relPath: "agent/sessions/--work-demo--/2026-09-19T19-06-21-253Z_01a0bb0f-e4c5.jsonl",
			wantID:  "01a0bb0f-e4c5",
		},
		{
			name:    "pi untimestamped session",
			harness: Pi,
			relPath: "agent/sessions/--work-demo--/pi-abc.jsonl",
			wantID:  "pi-abc",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			full := filepath.Join(home, filepath.FromSlash(tc.relPath))
			writeFile(t, full, "{}")
			mapping := Mapping{{Harness: tc.harness, ID: tc.wantID}: {Session: "s1", Handle: "w"}}
			if !mappedPath(tc.harness, full, mapping) {
				t.Errorf("mappedPath(%q, %q) = false, want true for %q", tc.harness, tc.relPath, tc.wantID)
			}
			rep := Read(Config{Homes: map[string][]string{tc.harness: {home}}}, testNow, demoRoots, mapping)
			if len(rep.Accounts) != 1 || len(rep.Accounts[0].ListedIDs) != 1 || rep.Accounts[0].ListedIDs[0] != tc.wantID {
				t.Fatalf("ListedIDs = %v, want [%q]", rep.Accounts[0].ListedIDs, tc.wantID)
			}
			if got := sessionFileID(tc.harness, full); got != tc.wantID {
				t.Fatalf("sessionFileID = %q, want %q", got, tc.wantID)
			}
		})
	}
}

// Bead agent-message-queue-x36b.14: a renamed pi build whose home is not
// configured in usage.homes is still measured when its ready seat records
// session_file; unsafe paths (symlink, grandparent symlink, .. segment,
// doubled separator, over-length, non-.jsonl, relative) fail closed with
// a reason in the account coverage note.

// Regression for a future row leaking into a read-time query.
func TestTotalsAndByModelExcludeRecordsAfterReadTime(t *testing.T) {
	home := t.TempDir()
	past := strings.Replace(claudeLineJSON("2.1.300", "msg_a"), `"message":{"id"`, `"message":{"model":"claude-test","id"`, 1)
	future := strings.Replace(past, "2026-10-22T11:00:00.000Z", testNow.Add(time.Minute).Format(time.RFC3339Nano), 1)
	future = strings.Replace(future, "msg_a", "msg_future", 1)
	future = strings.Replace(future, "claude-test", "claude-future", 1)
	writeFile(t, filepath.Join(home, "projects", "-work-demo", "aaaaaaaa-0000-4000-8000-000000000001.jsonl"), past, future)
	s := Read(Config{Homes: map[string][]string{Claude: {home}}}, testNow, demoRoots, nil).Accounts[0].Sessions[0]
	c, asOf := s.Totals(testNow.Add(-span), testNow)
	if c.Fresh() != 927 || !asOf.Equal(testNow.Add(-time.Hour)) {
		t.Fatalf("totals = fresh %d as-of %s, want 927 through the read time", c.Fresh(), asOf)
	}
	models := s.ByModel(testNow.Add(-span), testNow)
	if len(models) != 1 || models["claude-test"].Fresh() != 927 {
		t.Fatalf("models = %+v, want only the record at or before now", models)
	}
}

// Regression for the stalled over-budget watch.

// Regression for symlinked settings paths naming one physical home.
func TestAliasedHomeCountsOneDirectoryOnce(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "projects", "-work-demo", "aaaaaaaa-0000-4000-8000-000000000001.jsonl")
	writeFile(t, path, claudeLineJSON("2.1.300", "msg_a"))
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	rep := Read(Config{Homes: map[string][]string{Claude: {home, alias}}}, testNow, demoRoots, nil)
	if len(rep.Accounts) != 1 {
		t.Fatalf("accounts = %d, want one", len(rep.Accounts))
	}
	a := rep.Accounts[0]
	if !sameDirectory(a.Home, home) || len(a.Sessions) != 1 {
		t.Fatalf("account = %+v", a)
	}
	c, _ := a.Sessions[0].Totals(testNow.Add(-span), testNow)
	if c.Fresh() != 927 {
		t.Fatalf("fresh = %d, want 927 once", c.Fresh())
	}
}

func TestWarmReaderConvergesAcrossBudgetedPasses(t *testing.T) {
	home := t.TempDir()
	padding := `{"type":"progress","data":"` + strings.Repeat("x", 510) + `"}`
	const budgetBytes = int64(64 << 10)
	for i := 0; i < 3; i++ {
		path := filepath.Join(home, "projects", "-work-demo", fmt.Sprintf("%016x.jsonl", i))
		line := strings.Replace(claudeLineJSON("2.1.300", fmt.Sprintf("aaaaaaaa-0000-4000-8000-%012d", i+1)), "msg_a", fmt.Sprintf("msg_%d", i), 1)
		lines := []string{line}
		for len(strings.Join(lines, "\n")) < int(budgetBytes) {
			lines = append(lines, padding)
		}
		writeFile(t, path, lines...)
		if err := os.Chtimes(path, testNow.Add(-time.Minute), testNow.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{Homes: map[string][]string{Claude: {home}}, BudgetBytes: budgetBytes}
	diskNow := time.Now().Add(2 * fsq.FileVersionSettle)
	clock := func() time.Time { return diskNow }
	oneShot := read(cfg, testNow, demoRoots, nil, clock)
	if len(oneShot.Accounts) != 1 || !oneShot.Accounts[0].Partial() {
		t.Fatalf("cold read partial = %+v", oneShot.Accounts)
	}
	reader := &Reader{claude: map[string]transcript[claudeFile]{}, codex: map[string]transcript[codexFile]{}, pi: map[string]transcript[piFileRead]{}}
	var warm Report
	for pass := 1; pass <= 4; pass++ {
		warm = readWithCheckpoints(cfg, testNow, demoRoots, nil, clock, reader)
		if pass < 4 && !warm.Accounts[0].Partial() {
			t.Fatalf("pass %d complete too soon", pass)
		}
	}
	if warm.Accounts[0].Partial() {
		t.Fatalf("fourth warm pass still partial: %+v", warm.Accounts[0])
	}
	fresh := Read(Config{Homes: map[string][]string{Claude: {home}}}, testNow, demoRoots, nil)
	if !reflect.DeepEqual(warm, fresh) {
		t.Fatalf("warm full read differs from fresh:\nwarm %+v\nfresh %+v", warm, fresh)
	}
	var got int64
	for _, sess := range warm.Accounts[0].Sessions {
		c, _ := sess.Totals(testNow.Add(-span), testNow)
		got += c.Fresh()
	}
	if want := int64(3 * 927); got != want {
		t.Fatalf("totals = %d, want %d exactly once", got, want)
	}
}

// Regression for agy's gate of 22a8da15: a byte-limited resumed read
// that completed no new line erased its own resumable boundary.
func TestBudgetStopBeforeNewLineKeepsByteCutCheckpoint(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("stable file versions require Darwin or Linux")
	}
	home := t.TempDir()
	path := filepath.Join(home, "projects", "-work-demo", "session.jsonl")
	header := claudeLineJSON("2.1.300", "msg_a")
	writeFile(t, path, header, strings.Repeat("x", 2048))
	clock := func() time.Time { return time.Now().Add(2 * fsq.FileVersionSettle) }
	r := &Reader{claude: map[string]transcript[claudeFile]{}}
	base := Config{Homes: map[string][]string{Claude: {home}}}
	cfg := base
	cfg.BudgetBytes = int64(len(header) + 128)
	readWithCheckpoints(cfg, testNow, demoRoots, nil, clock, r)
	initial := r.claude[path].next
	if initial == 0 || !r.claude[path].byteLimited {
		t.Fatalf("priming checkpoint = next %d byteLimited %v", initial, r.claude[path].byteLimited)
	}
	cfg.BudgetBytes = int64(len(header) + 1)
	readWithCheckpoints(cfg, testNow, demoRoots, nil, clock, r)
	if r.claude[path].next != initial {
		t.Fatalf("zero-new-line pass changed checkpoint %d to %d", initial, r.claude[path].next)
	}
	warm := readWithCheckpoints(base, testNow, demoRoots, nil, clock, r)
	counts, _ := warm.Accounts[0].Sessions[0].Totals(testNow.Add(-span), testNow)
	if got := counts.Fresh(); got != 927 {
		t.Fatalf("completion replayed or lost usage: fresh tokens %d want 927", got)
	}
}

func TestRecordedPiSessionFileMeasuresUnconfiguredHomeAndFailsClosed(t *testing.T) {
	realDir := func() string {
		t.Helper()
		d := t.TempDir()
		r, err := filepath.EvalSymlinks(d)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	defaultPiHome := realDir()
	unconfiguredBuildHome := realDir()
	const sid = "01a0bb0f-e4c5-7000-8000-000000000001"
	subDir := filepath.Join(unconfiguredBuildHome, "agent", "sessions", "--work-demo--")
	recordedFile := filepath.Join(subDir, "2026-11-28T11-00-00-000Z_"+sid+".jsonl")
	body := `{"type":"session","version":3,"id":"` + sid + `","timestamp":"2026-11-28T11:00:00.000Z","cwd":"/work/demo"}` + "\n" +
		`{"type":"message","id":"m1","timestamp":"2026-11-28T11:05:00.000Z","message":{"role":"assistant","model":"claude-sonnet-4-6","usage":{"input":1200,"output":300,"cacheRead":0,"cacheWrite":0,"cost":{"total":0.05,"totalFromProvider":true}}}}` + "\n"
	writeFile(t, recordedFile, body)

	linkPath := filepath.Join(unconfiguredBuildHome, "symlink.jsonl")
	if err := os.Symlink(recordedFile, linkPath); err != nil {
		t.Fatal(err)
	}
	grandparentLink := filepath.Join(unconfiguredBuildHome, "gp-link")
	if err := os.Symlink(filepath.Join(unconfiguredBuildHome, "agent"), grandparentLink); err != nil {
		t.Fatal(err)
	}
	viaGrandparent := filepath.Join(grandparentLink, "sessions", "--work-demo--", filepath.Base(recordedFile))
	dotDotPath := subDir + string(filepath.Separator) + ".." + string(filepath.Separator) + "--work-demo--" + string(filepath.Separator) + filepath.Base(recordedFile)
	doubleSepPath := subDir + string(filepath.Separator) + string(filepath.Separator) + filepath.Base(recordedFile)
	tooLongPath := filepath.Join(unconfiguredBuildHome, strings.Repeat("a", maxRecordedSessionFileBytes)+".jsonl")
	nonJSONL := filepath.Join(unconfiguredBuildHome, "notes.txt")
	writeFile(t, nonJSONL, body)

	for _, tc := range []struct {
		name string
		path string
		want string
	}{
		{"grandparent symlink", viaGrandparent, "symlink in path"},
		{"dotdot segment", dotDotPath, "path is not clean"},
		{"doubled separator", doubleSepPath, "path is not clean"},
		{"over length cap", tooLongPath, "path exceeds 4096 bytes"},
		{"final symlink", linkPath, "symlink"},
		{"non-jsonl", nonJSONL, "not a .jsonl file"},
		{"relative", "relative/file.jsonl", "not an absolute path"},
	} {
		f, _, reason := openRecordedSessionFile(tc.path)
		if f != nil {
			_ = f.Close()
		}
		if reason != tc.want {
			t.Errorf("%s: openRecordedSessionFile reason = %q, want %q", tc.name, reason, tc.want)
		}
	}

	recordedTo := time.Date(2026, 11, 28, 11, 6, 0, 0, time.UTC)
	mapping := Mapping{{Harness: Pi, ID: sid}: {Session: "s1", Handle: "worker"}}
	rep := Read(Config{
		Homes: map[string][]string{Pi: {defaultPiHome}},
		SessionFiles: map[string][]string{
			Pi: {recordedFile, linkPath, viaGrandparent, dotDotPath, tooLongPath, nonJSONL, "relative/file.jsonl"},
		},
	}, testNow, demoRoots, mapping)
	if len(rep.Accounts) != 1 {
		t.Fatalf("accounts = %d, want 1", len(rep.Accounts))
	}
	acct := rep.Accounts[0]
	if len(acct.Sessions) != 1 || acct.Sessions[0].ID != sid {
		t.Fatalf("sessions = %+v, want [%s]", acct.Sessions, sid)
	}
	tot, _ := acct.Sessions[0].Totals(testNow.Add(-5*time.Hour), recordedTo)
	if tot.Fresh() != 1500 {
		t.Fatalf("fresh tokens = %d, want 1500", tot.Fresh())
	}
	for _, want := range []string{"symlink", "symlink in path", "path is not clean", "path exceeds 4096 bytes", "not a .jsonl file", "not an absolute path"} {
		if !strings.Contains(acct.Detail, want) {
			t.Errorf("account Detail = %q, want reason %q", acct.Detail, want)
		}
	}
}

// Regression for the ratified declared-account key grammar.
func TestAccountDeclarationsAcceptOnlyProviderScopedKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.json")
	writeFile(t, path, `{"usage":{"accounts":{"openai:01234567":{"kind":"metered","label":"work"},"anthropic@~/claude":{"kind":"subscription","label":"personal"},"0123456789abcdef0123456789abcdef1234?" :{"kind":"internal"},"x:y:z":{"kind":"unknown"}}}}`)
	st, err := LoadSettings(path, "/home/owner")
	if err != nil {
		t.Fatalf("accepted declarations refused: %v", err)
	}
	if len(st.Config.Accounts) != 2 {
		t.Fatalf("accounts = %+v; len %d want 2, warnings %v", st.Config.Accounts, len(st.Config.Accounts), st.Warnings)
	}
	if got := st.Config.Accounts["openai:01234567"]; got.Kind != KindMetered || got.Label != "work" {
		t.Fatalf("metered declaration = %+v", got)
	}
	if got := st.Config.Accounts["anthropic@"+filepath.Join("/home/owner", "claude")]; got.Kind != KindSubscription || got.Label != "personal" {
		t.Fatalf("home declaration = %+v", got)
	}
	if len(st.Warnings) != 2 {
		t.Fatalf("warnings = %v, want both invalid keys skipped", st.Warnings)
	}
}

func TestAccountDeclarationFullHashPrefixCollisionRefusesPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.json")
	writeFile(t, path, `{"usage":{"accounts":{"openai:0123456789abcdef0123456789abcdef":{"kind":"metered"},"openai:0123456700000000abcdef0123456789":{"kind":"internal"},"openai:01234567":{"kind":"internal"}}}}`)
	st, err := LoadSettings(path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Config.Accounts) != 2 || len(st.Warnings) != 1 || !strings.Contains(st.Warnings[0], "prefix collision") {
		t.Fatalf("config = %+v warnings = %v", st.Config.Accounts, st.Warnings)
	}
	for key := range st.Config.Accounts {
		if len(key) != len("openai:")+32 {
			t.Errorf("collision was accepted as %q", key)
		}
	}
}

func TestAccountDeclarationsScopePrefixToProvider(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	path := filepath.Join(dir, "board.json")
	content := `{"usage":{"accounts":{"openai:01234567":{"kind":"metered"},"anthropic:0123456789abcdef0123456789abcdef":{"kind":"metered"}}}}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := LoadSettings(path, home)
	if err != nil || len(st.Config.Accounts) != 2 || len(st.Warnings) != 0 {
		t.Fatalf("cross-provider prefix: accounts=%+v warnings=%v err=%v", st.Config.Accounts, st.Warnings, err)
	}
}

func TestAccountDeclarationWarningsAreSorted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.json")
	writeFile(t, path, `{"usage":{"accounts":{"invalid-z":"metered","invalid-a":"metered","openai:01234567":{"kind":"metered"}}}}`)
	home := t.TempDir()
	for i := 0; i < 100; i++ {
		st, err := LoadSettings(path, home)
		if err != nil || len(st.Warnings) != 2 || !strings.Contains(st.Warnings[0], `["invalid-a"]`) || !strings.Contains(st.Warnings[1], `["invalid-z"]`) {
			t.Fatalf("run %d warnings=%v err=%v", i, st.Warnings, err)
		}
	}
}

func TestAccountDeclarationsCanonicalizeHomeAndKeepGoodEntryAfterBadJSON(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix symlink permissions")
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "real")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "board.json")
	content := fmt.Sprintf(`{"usage":{"accounts":{"openai@%s":{"kind":"metered"},"openai:01234567":{"kind":"metered"},"openai:89abcdef":"metered"}}}`, link)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := LoadSettings(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Config.Accounts) != 2 || st.Config.Accounts["openai@"+canonical].Kind != KindMetered || st.Config.Accounts["openai:01234567"].Kind != KindMetered {
		t.Fatalf("canonical declarations=%+v", st.Config.Accounts)
	}
	if len(st.Warnings) != 1 || !strings.Contains(st.Warnings[0], "openai:89abcdef") || !strings.Contains(st.Warnings[0], "ignored") {
		t.Fatalf("bad entry warning=%v", st.Warnings)
	}
}

func TestAccountConfigJSONUsesDeclaredKindAndOptionalLabel(t *testing.T) {
	short, err := json.Marshal(AccountConfig{Kind: KindMetered})
	if err != nil || string(short) != `{"kind":"metered"}` {
		t.Fatalf("kind only=%s err=%v", short, err)
	}
	full, err := json.Marshal(AccountConfig{Kind: KindSubscription, Label: "work"})
	if err != nil || string(full) != `{"kind":"subscription","label":"work"}` {
		t.Fatalf("labeled=%s err=%v", full, err)
	}
}

func TestUsageReportCarriesDeclarationsAndOpaqueHashes(t *testing.T) {
	cfg := Config{Homes: map[string][]string{Claude: {t.TempDir()}}, Accounts: map[string]AccountConfig{"anthropic:01234567": {Kind: KindSubscription, Label: "declared"}}}
	rep := Read(cfg, testNow, demoRoots, nil)
	if rep.Declared["anthropic:01234567"].Kind != KindSubscription || rep.Declared["anthropic:01234567"].Label != "declared" {
		t.Fatalf("declared = %+v", rep.Declared)
	}
	const remote = "opaque-account\x00opaque-organization"
	got, want := RemoteKey(Claude, remote), topusage.RemoteKey(Claude, remote)
	if got != want || len(got) != 32 || strings.Contains(got, "opaque") {
		t.Fatalf("RemoteKey = %q, want established hash %q", got, want)
	}
}
