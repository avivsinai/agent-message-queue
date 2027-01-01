package board

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// liveBoardUsage reads one Claude account shaped like the live board of
// 2026-11-02: a seven_day rejection three days ago whose reset is still
// ahead, spend before the aligned 7 d window starts, and spend in the last
// hour, all by the session mapped to s1/w.
func liveBoardUsage(t *testing.T) (Model, time.Time) {
	t.Helper()
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	const sid = "aaaaaaaa-0000-4000-8000-000000000001"
	resets := time.Date(2026, 11, 3, 3, 0, 0, 0, time.UTC).Unix()
	row := func(at, id string, out int, extra string) string {
		return `{"type":"assistant","timestamp":"` + at + `","sessionId":"` + sid + `","cwd":"/work/demo","version":"2.1.300","message":{"id":"` + id + `","usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":` + strconv.Itoa(out) + `}}` + extra + `}`
	}
	home := t.TempDir()
	path := filepath.Join(home, "projects", "-work-demo", sid+".jsonl")
	lines := []string{
		row("2026-10-26T18:00:00.000Z", "msg_old", 1000, ""),
		row("2026-10-30T06:34:00.000Z", "msg_rejected", 0, `,"quotaLimits":{"status":"rejected","resetsAt":`+strconv.FormatInt(resets, 10)+`,"rateLimitType":"seven_day"}`),
		row("2026-11-02T11:00:00.000Z", "msg_new", 10, ""),
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mapping := usage.Mapping{{Harness: usage.Claude, ID: sid}: {Session: "s1", Handle: "w"}}
	rep := usage.Read(usage.Config{Homes: map[string][]string{usage.Claude: {home}}}, now, []string{"/work/demo"}, mapping)
	m := Model{GeneratedAt: now, Roster: []RosterSession{{Session: "s1", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "s1", Handle: "w", ValidHandle: true}}}}}}
	return WithUsage(m, rep, mapping), now
}

// Observed on the live board 2026-11-02: the fleet added Claude's 7 d
// window, aligned to the account's reset, to Codex's trailing one and
// labelled the sum "last 7 d" (35.4M against 44.5M trailing). One aligned
// account is enough: the fleet must count the trailing window, not its.
func TestFleetCountsTheTrailingWindows(t *testing.T) {
	m, now := liveBoardUsage(t)
	if w := m.Usage.Accounts[0].Workers[0].Usage[1]; w.Label != "7 d window" || w.Fresh != 10 {
		t.Fatalf("worker 7 d = %q %d fresh, want the aligned window's 10", w.Label, w.Fresh)
	}
	f := m.Usage.Fleet[1]
	if f.Label != "last 7 d" || !f.WindowFrom.Equal(now.Add(-7*24*time.Hour)) || f.Fresh != 1010 {
		t.Fatalf("fleet 7 d = %q from %v, %d fresh; want last 7 d from %v, 1010 fresh", f.Label, f.WindowFrom, f.Fresh, now.Add(-7*24*time.Hour))
	}
}

// Observed on the live board 2026-11-02: the limits line read "7 d limit
// reached, resets 05:00" and the chip "limit reached until 05:00" from a
// rejection on Oct 30, after which the account spent ~3M fresh tokens. The
// sentence names the report and the work since it (slice x36b.11 copy).
func TestLimitTheAccountSpentAfterReadsAsPast(t *testing.T) {
	m, _ := liveBoardUsage(t)
	const want = "A 7 d limit was reported 3 d ago. The account has worked since."
	var b strings.Builder
	writeUsage(&b, m)
	if !strings.Contains(b.String(), want) || !strings.Contains(b.String(), m.Usage.Accounts[0].Key) {
		t.Errorf("limits text lacks %q:\n%s", want, b.String())
	}
}

// The 5 h cache-read share truncates to one decimal instead of rounding up:
// only a zero fresh count prints 100.0 (field observation 2026-11-25: 99.96%
// rounded to 100.0 would overstate the share). A window with no cache reads,
// such as a pi seat's, has no share.
func TestCacheReadShareTruncates(t *testing.T) {
	for _, test := range []struct {
		name string
		use  Usage
		want string
	}{
		{"Claude lead", Usage{CacheRead: 38630586, Fresh: 1394337}, "96.5%"},
		{"near-total share", Usage{CacheRead: 9996, Fresh: 4}, "99.9%"},
		{"no fresh tokens", Usage{CacheRead: 1000}, "100.0%"},
		{"no cache reads", Usage{Fresh: 87182}, ""},
	} {
		if got, ok := cacheReadShare(test.use); got != test.want || ok != (test.want != "") {
			t.Errorf("%s: cacheReadShare = %q, %t; want %q", test.name, got, ok, test.want)
		}
	}
}

// Review finding: an active home base name emitted terminal escapes and newlines through accountState.
func TestUsageTextCleansActiveHomeName(t *testing.T) {
	var b strings.Builder
	writeUsage(&b, Model{Usage: &UsageView{Accounts: []AccountUsage{{
		Key: "openai@/demo/home", Provider: "openai", Harness: usage.Codex, Active: true,
		ActiveHomes: []string{"/demo/re\x1b[2J\npo"},
	}}}})
	text := b.String()
	if strings.Contains(text, "\x1b") || strings.Contains(text, "\npo") || !strings.Contains(text, "active in re?[2J?po") {
		t.Fatalf("usage text did not clean the active home base name: %q", text)
	}
}

// A partial account with zero mapped-out sessions produces no such row.
func TestPartialAccountCountsOtherSessionsAsALowerBound(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now, Usage: &UsageView{Accounts: []AccountUsage{{Key: "claude:~/.claude", Harness: usage.Claude, Partial: true, Detail: "partial: 66 of 336 files"}}}}
	var b strings.Builder
	writeUsage(&b, m)
	if strings.Contains(b.String(), "other sessions in this project") {
		t.Errorf("text prints a zero other-sessions row:\n%s", b.String())
	}
}

// A session with prompts and no usage rows is not a session of the usage
// view (review x36b.7 P2-K): it joined no count before, but it inflated
// "other sessions (N)" and the seat's session list.
func TestPromptOnlySessionIsNoUsageSession(t *testing.T) {
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	home := t.TempDir()
	// One session: a typed prompt, then no assistant row.
	path := home + "/projects/-work-demo/aaaaaaaa-0000-4000-8000-000000000001.jsonl"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user","timestamp":"2026-10-22T10:00:00.000Z","sessionId":"aaaaaaaa-0000-4000-8000-000000000001","cwd":"/work/demo","version":"2.1.300","message":{"content":"check the floor"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep := usage.Read(usage.Config{Homes: map[string][]string{usage.Claude: {home}}}, now, []string{"/work/demo"}, nil)
	if len(rep.Accounts) == 0 || len(rep.Accounts[0].Sessions) != 1 {
		t.Fatalf("read keeps %d sessions, want the prompt-only session read", len(rep.Accounts[0].Sessions))
	}
	view := WithUsage(Model{}, rep, usage.Mapping{})
	if view.Usage == nil || len(view.Usage.Accounts) == 0 {
		t.Fatal("no account usage")
	}
	au := view.Usage.Accounts[0]
	if au.OtherSessions != 0 {
		t.Errorf("other sessions = %d, want 0: a prompt-only session is not a usage session", au.OtherSessions)
	}
	if len(au.Workers) != 0 {
		t.Errorf("workers = %d, want 0", len(au.Workers))
	}
}

// A Codex account's windows align to the reset the app-server reports, like
// Claude's, instead of trailing (audit 2026-11-10).
func TestCodexWindowsAlignToReportedReset(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	r5, r7 := now.Add(2*time.Hour), now.Add(3*24*time.Hour)
	ws := accountWindows(usage.Account{Limits: []usage.Limit{
		{Kind: "window", Name: "5h", ResetsAt: &r5},
		{Kind: "window", Name: "weekly", ResetsAt: &r7},
	}}, now)
	if !ws[0].from.Equal(r5.Add(-5*time.Hour)) || ws[0].label != "5 h window" ||
		!ws[1].from.Equal(r7.Add(-7*24*time.Hour)) || ws[1].label != "7 d window" {
		t.Fatalf("windows = %+v, want both aligned to the reported resets", ws)
	}
}

// An app-server "reached" limit the account spent tokens after reads as past
// in the limits line, as it does on the chip (audit 2026-11-10).
func TestLimitsLineReadsPastAppServerLimitAsPast(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	l := usage.Limit{Kind: "reached", Name: "seven_day", Source: appServer, Past: true, AsOf: now.Add(-3 * 24 * time.Hour)}
	got := limitsLine([]usage.Limit{l}, now, "codex")
	if !strings.Contains(got, "A 7 d limit was reported 3 d ago. The account has worked since.") {
		t.Fatalf("limitsLine = %q, want the past form", got)
	}
}

// A reached limit keeps its three wordings apart: one in force with its
// reset, one the account worked after, and the plan that reported none.
// Observed in the x36b.11 review: the in-force form printed the past
// sentence, which said the account had worked since a limit it still sat on.
func TestLimitFactSentenceKeepsTheReachedCasesApart(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	resets := now.Add(2 * time.Hour)
	for _, tc := range []struct {
		name string
		l    usage.Limit
		want string
	}{
		{
			name: "reached in force with its reset",
			l:    usage.Limit{Kind: "reached", Name: "five_hour", ResetsAt: &resets, AsOf: now.Add(-30 * time.Minute), Source: "transcript-rejection"},
			want: "5 h limit reached, resets " + resets.Local().Format("15:04"),
		},
		{
			name: "reached and worked after",
			l:    usage.Limit{Kind: "reached", Name: "five_hour", Past: true, AsOf: now.Add(-12 * time.Minute)},
			want: "A 5 h limit was reported 12 min ago. The account has worked since.",
		},
		{
			name: "not reported",
			l:    usage.Limit{Kind: "unknown", Source: "rollout", Reason: "windows not reported by this plan"},
			want: "Codex did not report its 5 h and weekly limits.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := limitFactSentence(tc.l, usage.Codex, now); got != tc.want {
				t.Errorf("limitFactSentence = %q, want %q", got, tc.want)
			}
		})
	}
}

// The seat usage section is not on the Teams page: no page prints a seat's
// spend or context line. Per-seat use is on Usage.
func TestHTMLPageShowsNoSeatUsageDump(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	m := Build(Input{Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, Feeds: []Column{ColumnWaiting}}}}, Config: DefaultConfig(), Now: now})
	m.Roster = []RosterSession{{Session: "s1", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "s1", Handle: "w", ValidHandle: true},
		Usage: []Usage{{Window: usage.Window5h, Fresh: 1394337, CacheRead: 38630586, LastContextTokens: 887765, LastAt: now.Add(-time.Hour)}}}}}}
	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(page.String())
	for _, dump := range []string{"5 h 1.4M fresh, 38.6M cached", "context 887.8K", "Seat usage", "Recent presence"} {
		if strings.Contains(html, dump) {
			t.Errorf("the page still prints the seat usage dump %q", dump)
		}
	}
}

// twoModelUsage reads one mapped Claude session that used a priced model
// and an unpriced one; the unpriced model spent more tokens. The priced
// request's prompt is over its model's tier, and half of its cache writes
// are 1-hour writes.
func twoModelUsage(t *testing.T, extra ...usage.Account) Model {
	t.Helper()
	m, _ := twoModelUsageReport(t, extra...)
	return m
}

func twoModelUsageReport(t *testing.T, extra ...usage.Account) (Model, usage.Report) {
	t.Helper()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	const sid = "aaaaaaaa-0000-4000-8000-000000000001"
	row := func(id, model string, in, read, write, out int) string {
		return `{"type":"assistant","timestamp":"2026-11-26T11:00:00.000Z","sessionId":"` + sid + `","cwd":"/work/demo","version":"2.1.300","message":{"id":"` + id + `","model":"` + model + `","usage":{"input_tokens":` + strconv.Itoa(in) + `,"cache_creation_input_tokens":` + strconv.Itoa(write) + `,"cache_creation":{"ephemeral_5m_input_tokens":` + strconv.Itoa(write-write/2) + `,"ephemeral_1h_input_tokens":` + strconv.Itoa(write/2) + `},"cache_read_input_tokens":` + strconv.Itoa(read) + `,"output_tokens":` + strconv.Itoa(out) + `}}}`
	}
	home := t.TempDir()
	path := filepath.Join(home, "projects", "-work-demo", sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	lines := row("msg_a", "model-priced-1", 1_000_000, 10_000_000, 2_000_000, 500_000) + "\n" + row("msg_b", "model-unpriced-1", 3_000_000, 90_000_000, 0, 1_000_000) + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	prices := usage.Prices{AsOf: "2026-11-26", Models: []usage.Price{{Match: "model-priced", Rates: usage.Rates{Input: 4, CacheRead: 0.2, CacheWrite: 5, CacheWrite1h: 8, Output: 20},
		OverPromptTokens: 12_000_000, Over: &usage.Rates{Input: 8, CacheRead: 0.4, CacheWrite: 10, CacheWrite1h: 16, Output: 40}}}}
	mapping := usage.Mapping{{Harness: usage.Claude, ID: sid}: {Session: "s1", Handle: "w"}}
	rep := usage.Read(usage.Config{Homes: map[string][]string{usage.Claude: {home}}, Prices: prices}, now, []string{"/work/demo"}, mapping)
	rep.Accounts = append(rep.Accounts, extra...)
	m := Model{GeneratedAt: now, Roster: []RosterSession{{Session: "s1", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "s1", Handle: "w", ValidHandle: true}}}}}}
	return WithUsage(m, rep, mapping), rep
}

func TestCostViewKeepsShippedModelPrice(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	const sid = "aaaaaaaa-0000-4000-8000-000000000001"
	home := t.TempDir()
	path := filepath.Join(home, "projects", "-work-demo", sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	row := `{"type":"assistant","timestamp":"2026-12-08T11:00:00.000Z","sessionId":"` + sid + `","cwd":"/work/demo","version":"2.1.300","message":{"id":"msg_a","model":"claude-opus-5-5","usage":{"input_tokens":1000,"cache_creation_input_tokens":3000,"cache_creation":{"ephemeral_1h_input_tokens":1000},"cache_read_input_tokens":2000,"output_tokens":4000}}}` + "\n"
	if err := os.WriteFile(path, []byte(row), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := usage.DefaultConfig(home)
	cfg.Homes = map[string][]string{usage.Claude: {home}}
	rep := usage.Read(cfg, now, []string{"/work/demo"}, nil)
	got := WithUsage(Model{}, rep, nil).Usage.Fleet[1]
	// 1K input, 2K cached, 2K five-minute writes, 1K one-hour writes, 4K output.
	const want = 0.004 + 0.0004 + 0.01 + 0.008 + 0.08
	if got.CostUSD == nil || *got.CostUSD != want || got.CostKind != usage.ListPrice || got.Unpriced != 0 {
		t.Fatalf("Cost row = %+v; want unchanged shipped price %v", got, want)
	}
}

// A row's cost is its priced tokens at list prices, the whole request at
// the tier of its prompt size and each cache write at its recorded
// lifetime; the tokens of a model with no price are counted beside it,
// never priced at zero, and per-model rows list the largest cost first
// (field, 2026-11-26: the board printed tokens only, with no common unit
// across harnesses and no model; 43 percent of cache writes were 1-hour).
func TestCostPricesEachModelAndCountsTheUnpriced(t *testing.T) {
	m := twoModelUsage(t)
	// A 13M prompt is over the 12M tier: 1M × $8 + 10M × $0.40 + 1M × $10
	// (5-minute writes) + 1M × $16 (1-hour writes) + 0.5M × $40.
	const want = 8 + 4 + 10 + 16 + 20.0
	w := m.Usage.Accounts[0].Workers[0].Usage[1]
	if w.CostUSD == nil || *w.CostUSD != want || w.CostKind != usage.ListPrice || w.Unpriced != 3_000_000+90_000_000+1_000_000 {
		t.Fatalf("worker 7 d cost = %v %q with %d unpriced tokens, want $%v list price with 94M unpriced", w.CostUSD, w.CostKind, w.Unpriced, want)
	}
	models := m.Usage.Accounts[0].Models
	if len(models) != 2 || models[0].Model != "model-priced-1" || models[1].Model != "model-unpriced-1" || models[1].Usage[1].CostUSD != nil {
		t.Fatalf("models = %+v, want the priced model first and the unpriced one without a cost", models)
	}
	// Review of the cost follow-up: a partial account that never used the
	// model made every fleet model row "at least".
	partial := twoModelUsage(t, usage.Account{Key: "codex:~/.codex", Harness: usage.Codex, Files: 2, Read: 1})
	if f, fm := partial.Usage.Fleet[1], partial.Usage.FleetModels[0]; !f.Partial || fm.Model != "model-priced-1" || fm.Usage[1].Partial {
		t.Fatalf("fleet partial %v, %s row partial %v; want a partial fleet and a complete row for a model only the complete account used", f.Partial, fm.Model, fm.Usage[1].Partial)
	}
}

// The text view prints the cost block: the fleet per window with the
// unpriced tokens, the models, and the seats (field, 2026-11-26).
func TestTextPrintsTheCostBlock(t *testing.T) {
	var b strings.Builder
	writeUsage(&b, twoModelUsage(t))
	for _, want := range []string{
		"cost (list-price equivalent, prices as of 2026-11-26):\n",
		"  fleet: 5 h $58.00 · 7 d $58.00 · 94.0M tokens of an unpriced model not counted\n",
		"  by model, 7 d · unknown kind: model-priced-1 $58.00 (10.0M cached, 500.0K out) · model-unpriced-1 no price (90.0M cached, 1.0M out)\n",
		"  by seat, 7 d: w $58.00 + 94.0M tokens unpriced\n",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, b.String())
		}
	}

	// Review of this change: the text fleet note must use list-price
	// coverage, not recorded coverage.
	m := twoModelUsage(t)
	for i := range m.Usage.Fleet {
		m.Usage.Fleet[i].Unpriced = 0
		m.Usage.Fleet[i].ListPriceUnpriced = 42_000_000
	}
	b.Reset()
	writeUsage(&b, m)
	if want := "7 d $58.00 · 42.0M tokens of an unpriced model not counted"; !strings.Contains(b.String(), want) {
		t.Errorf("text lacks list-price coverage %q:\n%s", want, b.String())
	}
}

// x36b.14: a seat whose model has no price reads "not priced" with its
// tokens in Cost (text and HTML), never $0.00 as if free.
func TestUnpricedSeatReadsNotPricedWithTokens(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	const sid = "01a0bb0f-e4c5-7252-9ab1-9528fe62bdf1"
	home := t.TempDir()
	path := filepath.Join(home, "agent", "sessions", "--work-demo--", "2026-11-28T11-00-00-000Z_"+sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	lines := `{"type":"session","version":3,"id":"` + sid + `","timestamp":"2026-11-28T11:00:00.000Z","cwd":"/work/demo"}` + "\n" +
		`{"type":"message","id":"m1","timestamp":"2026-11-28T11:05:00.000Z","message":{"role":"assistant","model":"custom-unpriced-model","usage":{"input":100000,"output":50000,"cacheRead":850000,"cacheWrite":0,"cost":{"total":0,"totalFromProvider":false}}}}` + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	mapping := usage.Mapping{{Harness: usage.Pi, ID: sid}: {Session: "s1", Handle: "worker"}}
	rep := usage.Read(usage.Config{Homes: map[string][]string{usage.Pi: {home}}}, now, []string{"/work/demo"}, mapping)
	m := WithUsage(Model{
		GeneratedAt: now,
		Roster:      []RosterSession{{Session: "s1", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true}}}}},
	}, rep, mapping)

	var txt strings.Builder
	writeUsage(&txt, m)
	if !strings.Contains(txt.String(), "  by seat, 7 d: worker not priced (1.0M tokens)\n") {
		t.Errorf("text cost block missing unpriced seat with tokens:\n%s", txt.String())
	}
	if strings.Contains(txt.String(), "worker $0.00") {
		t.Errorf("text cost block priced unpriced seat at $0.00:\n%s", txt.String())
	}
	page := buildCostPage(m.Usage, now)
	if len(page.Seats) != 1 || page.Seats[0].Cost != "not priced (1.0M tokens)" || page.Seats[0].Cost5h != "not priced (1.0M tokens)" {
		t.Errorf("HTML cost seat row = %+v, want not priced (1.0M tokens)", page.Seats)
	}
}

// Bead agent-message-queue-x36b.14: a renamed pi build whose home is not
// configured in usage.homes is measured in Cost by seat when its ready
// conversation carries session_file.
func TestRenamedPiBuildMeasuredViaRecordedSessionFile(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	defaultPiHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	renamedHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const sid = "019a165a-0000-7000-8000-0000000000aa"
	dir := filepath.Join(renamedHome, "agent", "sessions", "--work-demo--")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sessionFile := filepath.Join(dir, "2026-11-28T11-00-00-000Z_"+sid+".jsonl")
	lines := `{"type":"session","version":3,"id":"` + sid + `","timestamp":"2026-11-28T11:00:00.000Z","cwd":"/work/demo"}` + "\n" +
		`{"type":"message","id":"m1","timestamp":"2026-11-28T11:05:00.000Z","message":{"role":"assistant","model":"claude-sonnet-4-6","usage":{"input":1000,"output":500,"cacheRead":0,"cacheWrite":0,"cost":{"total":1.25,"totalFromProvider":true}}}}` + "\n"
	if err := os.WriteFile(sessionFile, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	convs := []Conversation{{Session: "s1", Handle: "worker", Provider: usage.Pi, ID: sid, State: "ready", Source: "pi-bridge", SessionFile: sessionFile}}
	mapping := UsageMapping(convs)
	rep := usage.Read(usage.Config{
		Homes:        map[string][]string{usage.Pi: {defaultPiHome}},
		SessionFiles: UsageSessionFiles(convs),
	}, now, []string{"/work/demo"}, mapping)
	m := WithUsage(Model{
		GeneratedAt:   now,
		Conversations: convs,
		Roster:        []RosterSession{{Session: "s1", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true}}}}},
	}, rep, mapping)
	page := buildCostPage(m.Usage, now)
	if len(page.Seats) != 1 || page.Seats[0].Name != "worker" || page.Seats[0].Cost != "not priced (1.5K tokens)" || fmt.Sprint(page.Seats[0].CostNotes) != "[recorded $1.25 billed by the provider]" {
		t.Fatalf("Cost seats = %+v, want separate list-price and recorded figures", page.Seats)
	}

	// Unsupported pi header version (including an object holding arbitrary text)
	// reports one fixed diagnostic and never leaks file bytes into coverage,
	// text, --json, or the HTML page.
	const marker = "NEVER_LEAK_VERSION_MARKER_9876"
	badSid := "019a165a-0000-7000-8000-0000000000bb"
	badFile := filepath.Join(dir, "2026-11-28T11-01-00-000Z_"+badSid+".jsonl")
	badLine := `{"type":"session","version":{"secret":"` + marker + `"},"id":"` + badSid + `","timestamp":"2026-11-28T11:01:00.000Z","cwd":"/work/demo"}` + "\n"
	if err := os.WriteFile(badFile, []byte(badLine), 0o600); err != nil {
		t.Fatal(err)
	}
	badConvs := []Conversation{{Session: "s1", Handle: "worker", Provider: usage.Pi, ID: badSid, State: "ready", Source: "pi-bridge", SessionFile: badFile}}
	badMap := UsageMapping(badConvs)
	badRep := usage.Read(usage.Config{
		Homes:        map[string][]string{usage.Pi: {defaultPiHome}},
		SessionFiles: UsageSessionFiles(badConvs),
	}, now, []string{"/work/demo"}, badMap)
	if len(badRep.Accounts) != 1 || badRep.Accounts[0].Unverified != 1 {
		t.Fatalf("bad version accounts = %+v, want 1 account with Unverified=1", badRep.Accounts)
	}
	if len(badRep.Accounts[0].Sessions) != 1 || badRep.Accounts[0].Sessions[0].Unknown != "pi session version is not verified" {
		t.Fatalf("session Unknown = %+v, want fixed diagnostic", badRep.Accounts[0].Sessions)
	}
	badModel := WithUsage(withTestLabelKeyModel(Model{
		GeneratedAt:   now,
		Conversations: badConvs,
		Roster:        []RosterSession{{Session: "s1", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true}}}}},
	}), badRep, badMap)
	var textOut, htmlOut strings.Builder
	if err := WriteText(&textOut, badModel); err != nil {
		t.Fatal(err)
	}
	if err := WriteHTML(&htmlOut, badModel, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	jsonOut, err := json.Marshal(badModel)
	if err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{
		"detail": badRep.Accounts[0].Detail,
		"text":   textOut.String(),
		"json":   string(jsonOut),
		"html":   htmlOut.String(),
	} {
		if strings.Contains(out, marker) {
			t.Errorf("%s leaked pi header version marker %q", name, marker)
		}
	}
}

// A plan window used faster than its clock says it is on pace to reach the
// limit before the reset; a window used slower says nothing more (field,
// 2026-11-26: the board had no burn rate for a known limit).
func TestWindowPaceNamesALimitReachedBeforeItsReset(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	resets := now.Add(3 * time.Hour) // 40% of a 5 h window has passed
	const pace = "5 h 62% used at 40% of the window: on pace to reach the limit before it resets"
	for _, tc := range []struct {
		used float64
		want bool
	}{{62, true}, {30, false}} {
		l := usage.Limit{Kind: "window", Name: "5h", UsedPercent: &tc.used, WindowMinutes: 300, ResetsAt: &resets, AsOf: now}
		if got := limitsLine([]usage.Limit{l}, now, "codex"); strings.Contains(got, "on pace") != tc.want || tc.want && !strings.Contains(got, pace) {
			t.Errorf("used %v%%: limitsLine = %q, want pace sentence %v", tc.used, got, tc.want)
		}
	}
}

// A partial snapshot said "at least" in the headline, every table cell and
// every text row of the Cost view, and never explained itself. The
// uncertainty is said once: "at least" in the headline sentence (text: the
// fleet line), an "or more" mark per partial row, and one note naming the
// lower bounds. F13 in the board design pass.
func TestCostSaysItsUncertaintyOnce(t *testing.T) {
	cost := 1.25
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	fleet := []Usage{
		{Window: usage.Window5h, Fresh: 10, CostUSD: &cost, CostKind: usage.ListPrice, Partial: true},
		{Window: usage.Window7d, Fresh: 20, CostUSD: &cost, CostKind: usage.ListPrice, Partial: true},
	}
	u := &UsageView{Fleet: fleet, FleetModels: []ModelUsage{{Model: "m", Harness: usage.Claude, Usage: fleet}}, Accounts: []AccountUsage{{
		Key: "claude:~/.claude", Harness: usage.Claude, Partial: true,
		Workers: []WorkerUsage{{Session: "s1", Handle: "w", Usage: fleet}},
	}}}

	page := buildCostPage(u, now)
	if !strings.HasPrefix(page.Headline, "List-price equivalent: at least ") {
		t.Fatalf("headline = %q, want it to say at least once", page.Headline)
	}
	if got := strings.Count(page.Headline, "at least"); got != 1 {
		t.Fatalf("headline says at least %d times, want once: %q", got, page.Headline)
	}
	var lowerNote string
	for _, n := range page.Notes {
		if strings.Contains(n, "Lower bounds") {
			lowerNote = n
		}
	}
	if lowerNote == "" {
		t.Fatalf("notes %v lack the one lower-bounds note", page.Notes)
	}
	for _, row := range append(append([]pageCostRow{}, page.Models...), page.Seats...) {
		if !row.OrMore {
			t.Fatalf("row %q is partial but has no or-more mark", row.Name)
		}
		if strings.Contains(row.Cost, "at least") {
			t.Fatalf("cell %q says at least; the headline said it", row.Cost)
		}
	}

	var b strings.Builder
	writeCost(&b, u)
	line := b.String()
	if got := strings.Count(line, "at least"); got != 1 {
		t.Fatalf("text cost block says at least %d times, want once:\n%s", got, line)
	}
	if !strings.Contains(line, "or more") {
		t.Fatalf("text cost block lacks the row's or-more mark:\n%s", line)
	}
	if !strings.Contains(line, "fleet: at least 5 h ") {
		t.Fatalf("text fleet line does not lead with its at-least words:\n%s", line)
	}
	for _, l := range strings.Split(line, "\n") {
		if strings.Contains(l, "  fleet:") && strings.Count(l, "at least") != 1 {
			t.Fatalf("fleet line says at least %d times, want once: %q", strings.Count(l, "at least"), l)
		}
	}
}

// The Cost view's turns table: one row per measured seat with its share of
// the seat's cost, the note naming what is not measured, and no table when
// no seat has prompt records.
func TestCostPageShowsTheTurnsTable(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	cost := func(f float64) *float64 { return &f }
	since := time.Date(2026, 10, 22, 10, 0, 0, 0, time.UTC)
	view := &UsageView{
		Fleet: []Usage{{Window: usage.Window7d, CostUSD: cost(1.0)}},
		Accounts: []AccountUsage{{Key: "claude:/h", Harness: usage.Claude, Workers: []WorkerUsage{{
			Session: "pi-builder5", Handle: "pi-builder5",
			Usage: []Usage{{Window: usage.Window7d, CostUSD: cost(0.8)}},
		}}}},
		SeatTurns: []SeatTurns{{
			Session: "pi-builder5", Handle: "pi-builder5",
			DoorbellTurns: 12, DoorbellCost: cost(0.2), DoorbellListPriceCost: cost(0.2), DoorbellMedian: cost(0.015), DoorbellListPriceMedian: cost(0.015),
			OwnerTurns: 4, OwnerCost: cost(0.6), OwnerListPriceCost: cost(0.6), PromptsSince: since,
		}},
		TurnCoverage: []string{usage.Pi},
	}
	p := buildCostPage(view, now)
	if len(p.Turns) != 1 {
		t.Fatalf("turn rows = %d, want 1", len(p.Turns))
	}
	row := p.Turns[0]
	if row.Name != "pi-builder5" || row.Turns != "12" || row.Cost != dollars(0.2) || row.Median != dollars(0.015) {
		t.Fatalf("turn row = %+v", row)
	}
	if row.Share != "25.0%" {
		t.Fatalf("share = %q, want 25.0%% (0.2 of the seat's 0.8)", row.Share)
	}
	if !strings.Contains(p.TurnsNote, "(Pi)") || !strings.Contains(p.TurnsNote, "no prompt rows") {
		t.Fatalf("note = %q, want pi named as not measured", p.TurnsNote)
	}

	view.SeatTurns, view.TurnCoverage = nil, nil
	p = buildCostPage(view, now)
	if len(p.Turns) != 0 || p.TurnsNote != "" {
		t.Fatalf("a view with no prompt records built a turns table: %+v", p)
	}

	// A seat with turns and another session that read no prompt rows keeps
	// its row: its figures cover the sessions with prompts, and the note
	// names what is out.
	view.SeatTurns = []SeatTurns{{
		Session: "pi-builder5", Handle: "pi-builder5",
		DoorbellTurns: 12, DoorbellCost: cost(0.2), PromptsSince: since,
	}}
	view.TurnCoverage = []string{usage.Claude}
	p = buildCostPage(view, now)
	if len(p.Turns) != 1 || !strings.Contains(p.TurnsNote, "(Claude)") {
		t.Fatalf("a mixed seat lost its row or its note: %+v / %q", p.Turns, p.TurnsNote)
	}
}

// A Pi seat with queued mail stopped on a provider 503. The floor reported
// only silence until someone read the last assistant message (agent-message-queue-pafg).
func TestFloorReportsPiModelErrorUntilNextTurn(t *testing.T) {
	now := time.Date(2026, 12, 9, 7, 41, 0, 0, time.UTC)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "seat.jsonl")
	const header = `{"type":"session","version":3,"id":"seat","cwd":"/work/demo"}`
	const failed = `{"type":"message","id":"m1","parentId":"u1","timestamp":"2026-12-09T07:40:00Z","message":{"role":"assistant","content":[],"usage":{"input":0,"output":0},"stopReason":"error","errorMessage":"HTTP 503: circuit breakers open\u001b\nprovider trace"}}`
	if err := os.WriteFile(file, []byte(header+"\n"+failed+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	listed := filepath.Join(dir, "agent", "sessions", "--work-demo--", "seat.jsonl")
	if err := os.MkdirAll(filepath.Dir(listed), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, listed); err != nil {
		t.Fatal(err)
	}
	convs := []Conversation{{Session: "s1", Handle: "worker", Provider: usage.Pi, ID: "seat", State: "ready", SessionFile: file}}
	mapping := UsageMapping(convs)
	seat := RosterAgent{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", UnreadCount: 1, OldestUnreadAt: now.Add(-time.Hour)}}
	var stops usage.PiStops
	read := func() (Model, []Problem) {
		t.Helper()
		report := usage.Read(usage.Config{Homes: map[string][]string{usage.Pi: {dir}}, SessionFiles: UsageSessionFiles(convs)}, now, []string{"/work/demo"}, mapping)
		report.PiModelStops = stops.Read([]string{file}, []string{"/work/demo"})
		m := WithUsage(Model{
			Generation: 1, PublishedAt: now, GeneratedAt: now, Conversations: convs,
			Roster: []RosterSession{{Session: "s1", Agents: []RosterAgent{seat}}},
		}, report, mapping)
		cfg := DefaultConfig()
		buildFloor(&m, now, cfg, now, "")
		problems, err := Check(m, cfg, now)
		if err != nil {
			t.Fatalf("floor = %+v, check error = %v", m.Stations, err)
		}
		return m, problems
	}
	m, problems := read()
	if len(m.Stations) != 1 {
		t.Fatalf("floor = %+v", m.Stations)
	}
	st := m.Stations[0]
	const detail = "HTTP 503: circuit breakers open?; retry or pick another model in the seat"
	if strings.ToLower(st.State.Title()) != "stopped: model error" || st.OldestUnreadAgeSeconds != 3600 || st.StateWhy != detail || len(problems) != 1 || !strings.HasPrefix(problems[0].Text, "s1/worker stopped: model error: "+detail) {
		t.Fatalf("floor %q %q, problems %+v", st.State.Title(), st.StateWhy, problems)
	}
	seat.Dialog = &RosterDialog{State: "open"}
	if waiting, _ := read(); len(waiting.Stations) != 1 || waiting.Stations[0].State != StationDialog {
		t.Fatalf("open prompt: %+v", waiting.Stations)
	}
	seat.Dialog = nil
	seat.PresenceSource = ""
	seat.UnreadCount = 0
	now = now.Add(48 * time.Hour)
	if closed, problems := read(); len(closed.Stations) != 0 || len(problems) != 0 {
		t.Fatalf("closed seat: %+v, %+v", closed.Stations, problems)
	}
	now = now.Add(-48 * time.Hour)
	seat.PresenceSource = "notifier_live"
	const next = `{"type":"message","id":"u2","timestamp":"2026-12-09T07:41:00Z","message":{"role":"user","content":"retry"}}`
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(next + "\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	m, problems = read()
	if len(m.Stations) != 1 || strings.ToLower(m.Stations[0].State.Title()) == "stopped: model error" || len(problems) != 0 {
		t.Fatalf("after retry: %+v, %+v", m.Stations, problems)
	}
}

// p9dr review: affirmative completion must reach the retry controller,
// which reads Station.ModelStop, not the display-only model error string.
func TestAttachUsagePreservesPiCompletionForRetryState(t *testing.T) {
	conversations := []Conversation{{Session: "s1", Handle: "worker", Provider: usage.Pi, ID: "seat", State: "ready", SessionFile: "transcript"}}
	m := Model{Conversations: conversations, Usage: &UsageView{ModelStops: map[string]usage.PiModelStop{
		"transcript": {SessionID: "seat", Completed: true},
	}}, Roster: []RosterSession{{Session: "s1", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "s1", Handle: "worker"}}}}}}
	attachUsage(&m)
	if stop := m.Roster[0].Agents[0].modelStop; !stop.Completed || stop.Detail != "" {
		t.Fatalf("completion did not reach roster's model stop: %+v", stop)
	}
	st := newStation(&m, m.Roster[0].Agents[0], false, time.Now(), DefaultConfig(), time.Now())
	if !st.ModelStop.Completed || st.ModelStop.Detail != "" {
		t.Fatalf("completion did not reach floor's model stop: %+v", st.ModelStop)
	}
}

// The model-error notice reads the stopped seat's open work from the
// notification snapshot, which omits the full Requests view.
func TestModelErrorNoticeIdentifiesTheStoppedSeatsAssignments(t *testing.T) {
	now := requestNow
	first := requestMessage("first", "todo", "work", "lead", []string{"worker"}, "s1", now.Add(-time.Hour))
	second := requestMessage("second", "review_request", "review", "lead", []string{"worker"}, "s1", now.Add(-time.Hour))
	other := requestMessage("other-seat", "todo", "work", "lead", []string{"worker"}, "s2", now.Add(-time.Hour))
	update := requestMessage("update", "status", "work", "worker", []string{"lead"}, "s1", now, "first")
	update.Body = "Parser is ready."
	snap := requestSnapshot(first, second, other, update)
	snap.Generation, snap.PublishedAt = 1, now
	amq := &snap.Input.Results[0].Result
	amq.AMQ.Sessions = []SessionInfo{{Name: "s1"}, {Name: "s2"}}
	amq.AMQ.Conversations = []Conversation{{Session: "s1", Handle: "worker", Provider: usage.Pi, ID: "seat", SessionFile: "transcript", State: "ready"}}
	amq.Roster = []RosterEntry{{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live"}, {Session: "s2", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live"}}
	snap.Usage = &UsageView{ModelStops: map[string]usage.PiModelStop{"transcript": {SessionID: "seat", Detail: "HTTP 503"}}}
	snap.Tasks["card-1"] = Task{ID: "card-1", Title: "Assigned work", Authority: "beads:card-1", Fact: Item{State: StateActive, Owner: Owner{Kind: OwnerAgent, Session: "s1", Handle: "worker"}}}
	cfg := DefaultConfig()
	m := snap.ProjectCheck(cfg, now, Freshness{})
	problems, err := Check(m, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		if p.Kind != ProblemSeatModelError {
			continue
		}
		for _, want := range []string{"s1/worker", publicMessageKey(first.Key, testLabelKey), publicMessageKey(second.Key, testLabelKey), "Parser is ready.", "Requests (2)", wrapProjectCommand("/base/s1", "s1", "", "amq thread --agents worker --id work --message-ids first,update --include-body") + " (" + projectFolderHint + ")", "amq-board catalogue --task card-1", "More assignments may exist"} {
			if !strings.Contains(p.Text, want) {
				t.Errorf("missing %q in %s", want, p.Text)
			}
		}
		if strings.Contains(p.Text, "other-seat") {
			t.Fatalf("included another session's assignment: %s", p.Text)
		}
		if !strings.Contains(p.noticeText, "Open requests: 2; inspect: "+wrapProjectCommand("/base/s1", "s1", "", "amq thread open --owed-by worker")+" ("+projectFolderHint+")") {
			t.Fatalf("model-error notice body = %q", p.noticeText)
		}
		return
	}
	t.Fatalf("missing model-error problem: %+v", problems)
}

func TestPerSeatCacheWriteTTLSplitAcrossFaces(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	claudeHome := t.TempDir()
	piHome := t.TempDir()

	writeFile := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	const (
		sidSplit    = "aaaaaaaa-0000-4000-8000-000000000011"
		sidUnknown  = "aaaaaaaa-0000-4000-8000-000000000012"
		sidUnpriced = "aaaaaaaa-0000-4000-8000-000000000013"
		sidPi       = "01a0bb0f-e4c5-7252-9ab1-9528fe62bd15"
	)

	// Seat 1 (claude): explicit 400K 5m ($2.00) + 600K 1h ($4.80) on claude-opus-5-5.
	// Regression (PR #2823 r1): mixing priced and unpriced 5m events on one seat must
	// surface "+ 600.0K not priced" instead of understating the 5m bucket cost.
	writeFile(filepath.Join(claudeHome, "projects", "-work-demo", sidSplit+".jsonl"),
		`{"type":"assistant","timestamp":"2026-12-08T11:00:00.000Z","sessionId":"`+sidSplit+`","cwd":"/work/demo","version":"2.1.300","message":{"id":"m_split","model":"claude-opus-5-5","usage":{"input_tokens":100000,"cache_creation_input_tokens":1000000,"cache_creation":{"ephemeral_5m_input_tokens":400000,"ephemeral_1h_input_tokens":600000},"cache_read_input_tokens":5000000,"output_tokens":50000}}}`+"\n"+
			`{"type":"assistant","timestamp":"2026-12-08T11:02:00.000Z","sessionId":"`+sidSplit+`","cwd":"/work/demo","version":"2.1.300","message":{"id":"m_split_unp","model":"custom-unpriced-model","usage":{"input_tokens":0,"cache_creation_input_tokens":600000,"cache_creation":{"ephemeral_5m_input_tokens":600000,"ephemeral_1h_input_tokens":0},"cache_read_input_tokens":0,"output_tokens":0}}}`+"\n")
	// Seat 2 (claude): cache_creation omitted -> unknown TTL coverage (250K).
	writeFile(filepath.Join(claudeHome, "projects", "-work-demo", sidUnknown+".jsonl"),
		`{"type":"assistant","timestamp":"2026-12-08T11:05:00.000Z","sessionId":"`+sidUnknown+`","cwd":"/work/demo","version":"2.1.300","message":{"id":"m_unk","model":"claude-opus-5-5","usage":{"input_tokens":10000,"cache_creation_input_tokens":250000,"cache_read_input_tokens":0,"output_tokens":1000}}}`+"\n")
	// Seat 3 (claude): unpriced model with explicit 5m cache writes -> never $0.00.
	writeFile(filepath.Join(claudeHome, "projects", "-work-demo", sidUnpriced+".jsonl"),
		`{"type":"assistant","timestamp":"2026-12-08T11:10:00.000Z","sessionId":"`+sidUnpriced+`","cwd":"/work/demo","version":"2.1.300","message":{"id":"m_unp","model":"custom-unpriced-model","usage":{"input_tokens":1000,"cache_creation_input_tokens":200000,"cache_creation":{"ephemeral_5m_input_tokens":200000,"ephemeral_1h_input_tokens":0},"cache_read_input_tokens":0,"output_tokens":1000}}}`+"\n")
	// Seat 4 (pi): provider-billed recorded cost ($3.00) + cacheWrite1h only.
	// Regression (PR #2823 r1): pi records only cacheWrite1h, so the 400K remainder
	// must go to cache_write_unknown_ttl and never be inferred as 5m.
	writeFile(filepath.Join(piHome, "agent", "sessions", "--work-demo--", "2026-12-08T11-00-00-000Z_"+sidPi+".jsonl"),
		`{"type":"session","version":3,"id":"`+sidPi+`","timestamp":"2026-12-08T11:00:00.000Z","cwd":"/work/demo"}`+"\n"+
			`{"type":"message","id":"m_pi","timestamp":"2026-12-08T11:20:00.000Z","message":{"role":"assistant","model":"claude-opus-5-5","usage":{"input":100000,"output":50000,"cacheRead":200000,"cacheWrite":1000000,"cacheWrite1h":600000,"cost":{"total":3.0,"totalFromProvider":true}}}}`+"\n")

	mapping := usage.Mapping{
		{Harness: usage.Claude, ID: sidSplit}:    {Session: "s1", Handle: "alpha"},
		{Harness: usage.Claude, ID: sidUnknown}:  {Session: "s1", Handle: "beta"},
		{Harness: usage.Claude, ID: sidUnpriced}: {Session: "s1", Handle: "gamma"},
		{Harness: usage.Pi, ID: sidPi}:           {Session: "s1", Handle: "epsilon"},
	}
	cfg := usage.DefaultConfig(claudeHome)
	cfg.Homes = map[string][]string{usage.Claude: {claudeHome}, usage.Pi: {piHome}}
	rep := usage.Read(cfg, now, []string{"/work/demo"}, mapping)
	m := WithUsage(Model{
		GeneratedAt: now,
		labelKey:    testLabelKey,
		Roster: []RosterSession{{
			Session: "s1",
			Agents: []RosterAgent{
				{RosterEntry: RosterEntry{Session: "s1", Handle: "alpha", ValidHandle: true}},
				{RosterEntry: RosterEntry{Session: "s1", Handle: "beta", ValidHandle: true}},
				{RosterEntry: RosterEntry{Session: "s1", Handle: "gamma", ValidHandle: true}},
				{RosterEntry: RosterEntry{Session: "s1", Handle: "epsilon", ValidHandle: true}},
			},
		}},
	}, rep, mapping)

	// 1. JSON face (through publicUsageView allow-list).
	pub := publicUsageView(testLabelKey, m.Usage)
	byHandle := map[string]Usage{}
	for _, a := range pub.Accounts {
		for _, w := range a.Workers {
			row, ok := windowOf(w.Usage, usage.Window7d)
			if !ok {
				t.Fatalf("worker %s missing 7d window", w.Handle)
			}
			byHandle[w.Handle] = row
		}
	}
	alpha := byHandle["alpha"]
	if alpha.CacheWrite != 1_600_000 || alpha.CacheWrite5m != 1_000_000 || alpha.CacheWrite1h != 600_000 || alpha.CacheWriteUnknownTTL != 0 || alpha.CacheWrite5mUnpriced != 600_000 {
		t.Fatalf("alpha split = %+v", alpha)
	}
	if alpha.CacheWrite5mListPriceUSD == nil || *alpha.CacheWrite5mListPriceUSD != 2.0 || alpha.CacheWrite1hListPriceUSD == nil || *alpha.CacheWrite1hListPriceUSD != 4.8 {
		t.Fatalf("alpha split USD = 5m:%v 1h:%v; want 2.0 / 4.8", alpha.CacheWrite5mListPriceUSD, alpha.CacheWrite1hListPriceUSD)
	}
	beta := byHandle["beta"]
	if beta.CacheWrite != 250_000 || beta.CacheWrite5m != 0 || beta.CacheWrite1h != 0 || beta.CacheWriteUnknownTTL != 250_000 || beta.CacheWrite5mListPriceUSD != nil {
		t.Fatalf("beta unknown TTL = %+v", beta)
	}
	gamma := byHandle["gamma"]
	if gamma.CacheWrite5m != 200_000 || gamma.CacheWrite5mListPriceUSD != nil || gamma.CacheWrite5mUnpriced != 200_000 || gamma.Unpriced == 0 {
		t.Fatalf("gamma unpriced split = %+v", gamma)
	}
	epsilon := byHandle["epsilon"]
	if epsilon.CacheWrite5m != 0 || epsilon.CacheWrite1h != 600_000 || epsilon.CacheWriteUnknownTTL != 400_000 || epsilon.CacheWrite5mListPriceUSD != nil || epsilon.CacheWrite1hListPriceUSD == nil || *epsilon.CacheWrite1hListPriceUSD != 4.8 {
		t.Fatalf("epsilon list-price split = %+v", epsilon)
	}
	// Regression (PR #2823 r1): pre-split stored snapshots must conserve
	// cache_write via cache_write_unknown_ttl in public JSON.
	legacyPub := publicUsageView(testLabelKey, &UsageView{Fleet: []Usage{{Window: usage.Window7d, CacheWrite: 500}}})
	if got := legacyPub.Fleet[0]; got.CacheWrite5m != 0 || got.CacheWrite1h != 0 || got.CacheWriteUnknownTTL != 500 {
		t.Fatalf("legacy snapshot publicUsage = %+v; want cache_write_unknown_ttl=500", got)
	}
	rawJSON, err := json.Marshal(pub)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"cache_write":1600000`, `"cache_write_5m":1000000`, `"cache_write_1h":600000`, `"cache_write_unknown_ttl":400000`, `"cache_write_5m_list_price_usd":2`, `"cache_write_1h_list_price_usd":4.8`, `"cache_write_5m_unpriced_tokens":600000`} {
		if !strings.Contains(string(rawJSON), key) {
			t.Errorf("JSON missing %s:\n%s", key, rawJSON)
		}
	}

	// 2. Text face.
	var txt strings.Builder
	writeUsage(&txt, m)
	for _, want := range []string{
		"cache writes by seat, 7 d:",
		"alpha 5m 1.0M ($2.00 + 600.0K not priced) · 1h 600.0K ($4.80)",
		"beta unknown TTL 250.0K",
		"gamma 5m 200.0K (not priced)",
		"epsilon 1h 600.0K ($4.80 list price) · unknown TTL 400.0K",
	} {
		if !strings.Contains(txt.String(), want) {
			t.Errorf("text missing %q:\n%s", want, txt.String())
		}
	}

	// 3. Web face (shared projection + rendered HTML).
	page := buildCostPage(m.Usage, now)
	rowByName := map[string]pageCostRow{}
	for _, r := range page.Seats {
		rowByName[r.Name] = r
	}
	// A row is the total and one line for each cache lifetime that the
	// record names; a row with no named lifetime is the total alone.
	for _, want := range []struct {
		name, total string
		notes       []string
	}{
		{"alpha", "1.6M", []string{"kept 5 min: 1.0M ($2.00 + 600.0K not priced)", "kept 1 h: 600.0K ($4.80)"}},
		{"beta", "250.0K", nil},
		{"gamma", "200.0K", []string{"kept 5 min: 200.0K (not priced)"}},
		{"epsilon", "1.0M", []string{"kept 1 h: 600.0K ($4.80 list price)", "time not recorded: 400.0K"}},
	} {
		if row := rowByName[want.name]; row.CacheWrites != want.total || !slices.Equal(row.CacheNotes, want.notes) {
			t.Errorf("web %s cache writes = %q %q, want %q %q", want.name, row.CacheWrites, row.CacheNotes, want.total, want.notes)
		}
	}
	var htmlBuf strings.Builder
	if err := WriteHTML(&htmlBuf, m, ""); err != nil {
		t.Fatalf("WriteHTML() error = %v", err)
	}
	html := htmlBuf.String()
	for _, want := range []string{
		// The folded table names the column; the cell is the total and its lines.
		`data-label="Cache writes, 7 d">1.6M<span class="cell-sub">kept 5 min: 1.0M ($2.00 &#43; 600.0K not priced)</span><span class="cell-sub">kept 1 h: 600.0K ($4.80)</span></td>`,
		`data-label="Cache writes, 7 d">250.0K</td>`,
		`data-label="Cache writes, 7 d">200.0K<span class="cell-sub">kept 5 min: 200.0K (not priced)</span></td>`,
		`data-label="Cache writes, 7 d">1.0M<span class="cell-sub">kept 1 h: 600.0K ($4.80 list price)</span><span class="cell-sub">time not recorded: 400.0K</span></td>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("HTML missing %q", want)
		}
	}
	// The split is in the folded table. What makes a cost a lower bound stays
	// in view: the tokens with no price, in the agent's row and under the
	// lead figure.
	inView := withoutFolds(viewHTML(t, html, `<section class="view view-cost"`))
	for _, want := range []string{
		`data-label="Cost, 7 d">$9.20<span class="cell-sub">600.0K tokens have no price</span></td>`,
		`data-label="Cost, 7 d">not priced (202.0K tokens)</td>`,
		`<p class="note">802.0K tokens of a model with no price are not counted.</p>`,
	} {
		if !strings.Contains(inView, want) {
			t.Errorf("HTML does not show %q outside a fold", want)
		}
	}
	// beta has no line of its own: one sentence says what a row with no
	// split means.
	if want := "Where no split is shown, the program did not record how long the cache is kept."; !strings.Contains(html, want) {
		t.Errorf("HTML missing %q", want)
	}
}

// Every page names a provider by its proper name, never by its key. The
// terminal faces keep their released labels (TestTerminalFacesKeepReleasedWords).
func TestProviderNamesAreProperNames(t *testing.T) {
	for key, want := range map[string]string{"claude": "Claude", "codex": "Codex", "cursor": "Cursor", "grok": "Grok", "pi": "Pi", "agy": "Gemini"} {
		if got := pageHarnessLabel(key); got != want {
			t.Errorf("pageHarnessLabel(%q) = %q, want %q", key, got, want)
		}
	}
}
