package collect_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage"
	"github.com/avivsinai/agent-message-queue/usage/collect"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

var now = time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)

// fakeCodex answers `codex --version` and the app-server run with captured
// stdout, and counts app-server runs. Like Codex, the app-server names the
// canonical path of the CODEX_HOME it was given. versionTakes moves the clock
// while the version check runs.
type fakeCodex struct {
	version      string
	stdout       []byte
	versionTakes time.Duration
	mu           sync.Mutex
	clock        time.Time
	runs         int
	perHome      bool // the account id in the reply follows the home
}

func (f *fakeCodex) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clock
}

func (f *fakeCodex) run(_ context.Context, c edge.Command) edge.CommandReply {
	f.mu.Lock()
	defer f.mu.Unlock()
	if slices.Equal(c.Args, []string{"--version"}) {
		f.clock = f.clock.Add(f.versionTakes)
		return edge.CommandReply{Stdout: []byte("codex-cli " + f.version + "\n"), ExitCode: usage.Some(0)}
	}
	f.runs++
	stdout := f.stdout
	for _, e := range c.Env {
		if dir, ok := strings.CutPrefix(e, "CODEX_HOME="); ok {
			if canon, err := filepath.EvalSymlinks(dir); err == nil {
				dir = canon
			}
			named, _ := json.Marshal(dir)
			stdout = bytes.ReplaceAll(stdout, []byte(`"/codex-home"`), named)
			if f.perHome {
				stdout = bytes.ReplaceAll(stdout, []byte(`"accountId":"`), []byte(`"accountId":"`+filepath.Base(filepath.Dir(dir))))
			}
		}
	}
	if c.Done == nil || !c.Done(stdout) {
		return edge.CommandReply{Stdout: stdout, Failure: usage.FailTimeout}
	}
	return edge.CommandReply{Stdout: stdout, ExitCode: usage.Some(0)}
}

func setup(t *testing.T, fixture, version string) (*fakeCodex, edge.Effects, collect.Request, string) {
	t.Helper()
	stdout, err := os.ReadFile(filepath.Join("testdata", fixture))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "usage")
	store, err := usagecache.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	home := codexHome(t)
	f := &fakeCodex{version: version, stdout: stdout, clock: now}
	fx := edge.Effects{Clock: f.now, Command: f.run, Store: store}
	req := collect.Request{
		Codex:    collect.Codex{Bin: "codex", Homes: []string{home}},
		Interval: 5 * time.Minute, Deadline: 3 * time.Second,
		ClientName: "amq-board", ClientVersion: "test",
	}
	return f, fx, req, dir
}

// codexHome makes an empty Codex home.
func codexHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "codex-home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return home
}

// The null-windows fixtures are real replies of codex 0.163.0 and 0.164.0
// on a plan whose windows are null, with emails and ids scrubbed; the
// windows fixture is built from the protocol schema codex 0.163.0
// generates, with the weekly window in the primary slot.
func TestRunCodexFacts(t *testing.T) {
	for _, tc := range []struct {
		fixture   string
		version   string
		linked    bool // the home is reached through a symlink
		accountID string
		windows   map[string]usage.Window // by slot
		money     []usage.Money
		status    usage.Status
	}{
		{
			fixture:   "app-server-null-windows.jsonl",
			version:   "0.163.0",
			accountID: "00000000-0000-4000-8000-000000000001",
			windows: map[string]usage.Window{
				"primary":   {LimitID: "codex", Slot: "primary", Reported: usage.Null},
				"secondary": {LimitID: "codex", Slot: "secondary", Reported: usage.Null},
			},
			money: []usage.Money{
				{LimitID: "codex", Kind: usage.MoneyBalance, Unit: "credits", Amount: usage.Some("209.7055460214615"), Unlimited: usage.Some(false)},
				{LimitID: "codex", Kind: usage.MoneyCap, Amount: usage.Some("290.2944539785385"), Limit: usage.Some("500.00"),
					RemainingPercent: usage.Some(42.0), ResetsAt: usage.Some(time.Unix(1793491200, 0).UTC())},
			},
			status: usage.StatusPartial,
		},
		{
			fixture:   "app-server-0.164.0.jsonl",
			version:   "0.164.0",
			accountID: "00000000-0000-4000-8000-000000000002",
			windows: map[string]usage.Window{
				"primary":   {LimitID: "codex", Slot: "primary", Reported: usage.Null},
				"secondary": {LimitID: "codex", Slot: "secondary", Reported: usage.Null},
			},
			money: []usage.Money{
				{LimitID: "codex", Kind: usage.MoneyBalance, Unit: "credits", Amount: usage.Some("198.5649837255478"), Unlimited: usage.Some(false)},
				{LimitID: "codex", Kind: usage.MoneyCap, Amount: usage.Some("301.4350162744522"), Limit: usage.Some("500.00"),
					RemainingPercent: usage.Some(40.0), ResetsAt: usage.Some(time.Unix(1793491201, 0).UTC())},
			},
			status: usage.StatusPartial,
		},
		{
			fixture:   "app-server-windows.jsonl",
			version:   "0.163.0",
			accountID: "00000000-0000-4000-8000-000000000002",
			windows: map[string]usage.Window{
				"primary": {LimitID: "codex", Slot: "primary", Reported: usage.Present, Kind: usage.WindowWeekly,
					DurationMinutes: usage.Some[int64](10080), UsedPercent: usage.Some(12.0), ResetsAt: usage.Some(time.Unix(1793491200, 0).UTC())},
				"secondary": {LimitID: "codex", Slot: "secondary", Reported: usage.Present, Kind: usage.Window5h,
					DurationMinutes: usage.Some[int64](300), UsedPercent: usage.Some(37.0), ResetsAt: usage.Some(time.Unix(1792940400, 0).UTC())},
			},
			money: []usage.Money{
				{LimitID: "codex", Kind: usage.MoneyBalance, Unit: "credits", Amount: usage.Some("0"), Unlimited: usage.Some(false)},
			},
			status: usage.StatusFresh,
		},
		{
			// usage slice review finding 1: Codex canonicalizes CODEX_HOME,
			// so a home reached through a symlink read as another home.
			fixture:   "app-server-windows.jsonl",
			version:   "0.163.0",
			linked:    true,
			accountID: "00000000-0000-4000-8000-000000000002",
			windows: map[string]usage.Window{
				"primary": {LimitID: "codex", Slot: "primary", Reported: usage.Present, Kind: usage.WindowWeekly,
					DurationMinutes: usage.Some[int64](10080), UsedPercent: usage.Some(12.0), ResetsAt: usage.Some(time.Unix(1793491200, 0).UTC())},
				"secondary": {LimitID: "codex", Slot: "secondary", Reported: usage.Present, Kind: usage.Window5h,
					DurationMinutes: usage.Some[int64](300), UsedPercent: usage.Some(37.0), ResetsAt: usage.Some(time.Unix(1792940400, 0).UTC())},
			},
			money: []usage.Money{
				{LimitID: "codex", Kind: usage.MoneyBalance, Unit: "credits", Amount: usage.Some("0"), Unlimited: usage.Some(false)},
			},
			status: usage.StatusFresh,
		},
	} {
		name := tc.fixture
		if tc.linked {
			name += "/linked"
		}
		t.Run(name, func(t *testing.T) {
			_, fx, req, _ := setup(t, tc.fixture, tc.version)
			if tc.linked {
				link := filepath.Join(t.TempDir(), "link")
				if err := os.Symlink(req.Codex.Homes[0], link); err != nil {
					t.Fatal(err)
				}
				req.Codex.Homes = []string{link}
			}
			home := req.Codex.Homes[0]
			got := collect.Run(context.Background(), req, fx)
			if len(got.Failures) != 0 {
				t.Fatalf("failures: %+v", got.Failures)
			}
			want := usage.Account{Provider: usage.ProviderCodex, Home: home, Remote: usage.RemoteKey(usage.ProviderCodex, tc.accountID)}
			if len(got.Windows) != len(tc.windows) {
				t.Fatalf("windows: %+v", got.Windows)
			}
			for _, w := range got.Windows {
				if w.Account != want || w.Value != tc.windows[w.Value.Slot] {
					t.Errorf("window %s = %+v %+v", w.Value.Slot, w.Account, w.Value)
				}
			}
			var money []usage.Money
			for _, m := range got.Money {
				money = append(money, m.Value)
			}
			if !slices.Equal(money, tc.money) {
				t.Errorf("money = %+v, want %+v", money, tc.money)
			}
			if a := usage.Assess(got, usage.ProviderCodex, home, now, 15*time.Minute); a.Status != tc.status {
				t.Errorf("status = %s, want %s", a.Status, tc.status)
			}
			if read := collect.Read(context.Background(), fx.Store); len(read.Windows) != len(got.Windows) || len(read.Money) != len(got.Money) {
				t.Errorf("snapshot does not hold the published facts: %+v", read)
			}
		})
	}
}

func TestRunTwoCallersOneChild(t *testing.T) {
	f, fx, req, _ := setup(t, "app-server-windows.jsonl", "0.163.0")
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			collect.Run(context.Background(), req, fx)
		}()
	}
	wg.Wait()
	got := collect.Run(context.Background(), req, fx)
	if f.runs != 1 {
		t.Fatalf("app-server ran %d times, want 1", f.runs)
	}
	if len(got.Windows) != 2 {
		t.Fatalf("third caller did not get the first caller's facts: %+v", got)
	}
}

// amq-board showed "codex 0.165.0 is not a verified version" and no plan
// limits for the installed codex-cli 0.165.0 (2026-10-29): an exact version
// list refused the release before its reply was read. The version alone no
// longer refuses; the reply's shape still decides.
func TestRunReadsANewCodexRelease(t *testing.T) {
	f, fx, req, _ := setup(t, "app-server-windows.jsonl", "0.165.0")
	got := collect.Run(context.Background(), req, fx)
	if f.runs != 1 {
		t.Fatalf("app-server ran %d times, want 1", f.runs)
	}
	if len(got.Windows) != 2 {
		t.Fatalf("windows = %+v, failures = %+v", got.Windows, got.Failures)
	}
}

// PR #1235 review: the reservation's deadline was set before the version
// check, and the app-server still started with a fresh full deadline after
// that deadline had passed.
func TestRunDoesNotDispatchPastTheReservedDeadline(t *testing.T) {
	f, fx, req, _ := setup(t, "app-server-windows.jsonl", "0.163.0")
	f.versionTakes = req.Deadline + time.Second
	got := collect.Run(context.Background(), req, fx)
	if f.runs != 0 {
		t.Fatalf("app-server started %d times after the pass deadline", f.runs)
	}
	if len(got.Failures) != 1 || got.Failures[0].Value.Code != usage.FailTimeout {
		t.Fatalf("failures = %+v", got.Failures)
	}
}

// journalCleanupFailure sets the corrupt journal aside in the real store,
// then reports that pruning older set-aside journals failed.
type journalCleanupFailure struct {
	edge.Persistence
}

func (s journalCleanupFailure) SetAsideJournal() (string, error) {
	kept, err := s.Persistence.SetAsideJournal()
	if err != nil {
		return kept, err
	}
	return kept, errors.New("journal cleanup failed")
}

// PR #1235 review: a schema-1 journal attempt without its deadline and
// interval held nothing back, so the next run dispatched at once; and an
// attempt that finished before it was reserved (a wall clock set back
// during the run) released its reservation early.
func TestRunHonorsTheJournal(t *testing.T) {
	attempt := func(home, fields string) string {
		key, _ := json.Marshal(home)
		return `{"schema":1,"attempts":[{"id":"a","operation":"codex.app-server.rate-limits",` +
			`"key":{"provider":"codex","home":` + string(key) + `},` + fields + `}]}`
	}
	for _, tc := range []struct {
		name    string
		journal func(home string) string
		failure string
		runs    int
		dropped bool // the attempt is gone from the journal after the pass
		kept    bool // the journal file was set aside, and the next pass finds a clean one
		cleanup bool // pruning older set-aside journals fails after the set-aside
	}{
		{
			// post-release review v0.113.2 finding U1: an entry the reader
			// rejects blocked collection for good; it is dropped with a
			// diagnostic and the pass runs.
			name:    "incomplete attempt",
			journal: func(h string) string { return attempt(h, `"reserved_at":"2026-10-25T11:59:00Z"`) },
			failure: usage.FailJournalRecovered,
			runs:    1,
			dropped: true,
		},
		{
			// post-release review v0.113.2 finding U1: a journal file that
			// cannot be parsed blocked collection forever; it is set aside
			// and the pass starts from an empty journal.
			name:    "garbage journal",
			journal: func(string) string { return "not json" },
			failure: usage.FailJournalRecovered,
			runs:    1,
			kept:    true,
		},
		{
			// Takeover review of U1: a cleanup error after the journal
			// was set aside dropped the pass and its readings.
			name:    "set-aside journal cleanup failed",
			journal: func(string) string { return "not json" },
			failure: usage.FailJournalRecovered,
			runs:    1,
			kept:    true,
			cleanup: true,
		},
		{
			name: "deadline before reserved",
			journal: func(h string) string {
				return attempt(h, `"reserved_at":"2026-10-25T11:50:10Z","deadline_at":"2026-10-25T11:50:03Z",`+
					`"interval":300000000000`)
			},
			failure: usage.FailJournalRecovered,
			runs:    1,
			dropped: true,
		},
		{
			name: "finished before reserved",
			journal: func(h string) string {
				return attempt(h, `"reserved_at":"2026-10-25T11:50:00Z","deadline_at":"2026-10-25T11:50:03Z",`+
					`"interval":300000000000,"finished_at":{"presence":"present","value":"2026-10-25T10:30:00Z"},`+
					`"failure_code":"unsupported_version"`)
			},
		},
		{
			// usage slice review finding 2: one failing home held back
			// every other home of the provider for its failure hold.
			name: "another home failed",
			journal: func(string) string {
				return attempt("/other-home", `"reserved_at":"2026-10-25T11:49:00Z","deadline_at":"2026-10-25T11:49:03Z",`+
					`"interval":300000000000,"finished_at":{"presence":"present","value":"2026-10-25T11:49:02Z"},`+
					`"failure_code":"home_mismatch"`)
			},
			runs: 1,
		},
		{
			// usage slice review finding 9: an attempt reserved in the
			// future (a wall clock set back since) held dispatch until wall
			// time caught up, and the journal never dropped it.
			name: "reserved in the future",
			journal: func(h string) string {
				return attempt(h, `"reserved_at":"2026-10-25T13:00:00Z","deadline_at":"2026-10-25T13:00:03Z",`+
					`"interval":300000000000`)
			},
			runs:    1,
			dropped: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, fx, req, dir := setup(t, "app-server-windows.jsonl", "0.163.0")
			if err := os.WriteFile(filepath.Join(dir, "coordination-v1.json"), []byte(tc.journal(req.Codex.Homes[0])), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.cleanup {
				fx.Store = journalCleanupFailure{Persistence: fx.Store}
			}
			got := collect.Run(context.Background(), req, fx)
			if f.runs != tc.runs {
				t.Fatalf("app-server ran %d times against the journal, want %d", f.runs, tc.runs)
			}
			var codes []string
			for _, x := range got.Failures {
				codes = append(codes, x.Value.Code)
			}
			if want := []string{tc.failure}; tc.failure == "" && len(codes) != 0 || tc.failure != "" && !slices.Equal(codes, want) {
				t.Fatalf("failures = %v, want %q", codes, tc.failure)
			}
			if tc.cleanup && !strings.Contains(got.Failures[0].Value.Detail, "journal cleanup failed") {
				t.Fatalf("journal diagnostic = %q, want the cleanup failure", got.Failures[0].Value.Detail)
			}
			if tc.kept {
				if len(got.Windows) != 2 || len(got.Money) == 0 {
					t.Fatalf("recovered pass discarded usable readings: %+v", got)
				}
				if m, _ := filepath.Glob(filepath.Join(dir, "coordination-v1.json.unreadable-*")); len(m) != 1 {
					t.Fatalf("kept files = %v, want 1", m)
				}
				f.clock = f.clock.Add(req.Interval + time.Second)
				if again := collect.Run(context.Background(), req, fx); len(again.Failures) != 0 {
					t.Fatalf("next pass failures = %+v", again.Failures)
				}
			}
			if tc.dropped {
				j, err := fx.Store.LoadJournal()
				if err != nil {
					t.Fatal(err)
				}
				for _, a := range j.Attempts {
					if a.ID == "a" {
						t.Fatalf("journal kept the dropped attempt: %+v", a)
					}
				}
			}
		})
	}
}

// usage slice review finding 3: each pass that read an identity but no
// readings added one more identity to the snapshot.
func TestRunKeepsOneIdentityPerHome(t *testing.T) {
	f, fx, req, _ := setup(t, "app-server-windows.jsonl", "0.163.0")
	lines := bytes.SplitAfter(f.stdout, []byte("\n"))
	f.stdout = append(bytes.Join(lines[:2], nil), []byte(`{"id":3,"error":{"code":-32000}}`+"\n")...)
	for range 2 {
		collect.Run(context.Background(), req, fx)
		f.clock = f.clock.Add(10 * time.Minute)
	}
	if f.runs != 2 {
		t.Fatalf("app-server ran %d times, want 2", f.runs)
	}
	if got := collect.Read(context.Background(), fx.Store); len(got.Identities) != 1 {
		t.Fatalf("snapshot holds %d identities, want 1: %+v", len(got.Identities), got.Identities)
	}
}

// failingSnapshot is a store whose snapshot cannot be written.
type failingSnapshot struct{ edge.Persistence }

func (failingSnapshot) SaveFacts(usage.Result) error { return errors.New("disk full") }

// usage slice review finding 4: a pass whose snapshot was not written was
// recorded as a success.
func TestRunRecordsAFailedSnapshotWrite(t *testing.T) {
	_, fx, req, _ := setup(t, "app-server-windows.jsonl", "0.163.0")
	fx.Store = failingSnapshot{fx.Store}
	collect.Run(context.Background(), req, fx)
	j, err := fx.Store.LoadJournal()
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Attempts) != 1 || j.Attempts[0].FailureCode != usage.FailCacheWrite {
		t.Fatalf("journal = %+v, want one attempt that failed with %s", j.Attempts, usage.FailCacheWrite)
	}
}

// clockStepStore moves the clock forward when the lock is taken, as an NTP
// step or a sleep between the pass's first clock reading and its reservation.
type clockStepStore struct {
	edge.Persistence
	f    *fakeCodex
	step time.Duration
}

func (s clockStepStore) TryLock() (func(), bool, error) {
	s.f.mu.Lock()
	s.f.clock = s.f.clock.Add(s.step)
	s.f.mu.Unlock()
	return s.Persistence.TryLock()
}

// post-release review v0.113.2 finding U1: a forward clock step between the
// pass deadline and the reservation stored a deadline before its own
// reservation, which the reader refused for good.
func TestRunKeepsTheJournalReadableAcrossAClockStep(t *testing.T) {
	f, fx, req, _ := setup(t, "app-server-windows.jsonl", "0.163.0")
	fx.Store = clockStepStore{Persistence: fx.Store, f: f, step: 10 * time.Second}
	collect.Run(context.Background(), req, fx)
	j, err := fx.Store.LoadJournal()
	if err != nil || len(j.Attempts) != 1 {
		t.Fatalf("journal = %+v, err = %v", j, err)
	}
	if f.runs != 1 {
		t.Fatalf("app-server ran %d times, want 1", f.runs)
	}
}

// Both harness homes share pacing and publication, but identity-only reads
// do not invent Codex quota or retain raw auth output.
func TestRunClaudeAuthStoresOnlyNormalizedIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	store, err := usagecache.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "claude-home")
	if err := os.MkdirAll(filepath.Join(home, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	clock := now
	var command edge.Command
	fx := edge.Effects{
		Clock: func() time.Time { return clock },
		Command: func(_ context.Context, c edge.Command) edge.CommandReply {
			command = c
			return edge.CommandReply{Stdout: []byte(`{"email":"private@example.invalid","orgName":"private","orgId":"private-id","authMethod":"claude.ai"}`), ExitCode: usage.Some(0)}
		},
		Store: store,
	}
	got := collect.Run(context.Background(), collect.Request{
		Claude: collect.Claude{Bin: "claude", Homes: []string{home}}, Interval: 5 * time.Minute, Deadline: 3 * time.Second,
	}, fx)
	if len(got.Identities) != 1 || got.Identities[0].Value.Kind != usage.KindSubscription {
		t.Fatalf("identity = %+v, failures = %+v", got.Identities, got.Failures)
	}
	encoded, _ := json.Marshal(got)
	for _, secret := range []string{"private@", "orgName", "private-id"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("stored identity contains %q: %s", secret, encoded)
		}
	}
	if strings.Join(command.Args, " ") != "auth status --json" || command.MaxOut != 64<<10 || !slices.Contains(command.Env, "CLAUDE_CONFIG_DIR="+home) {
		t.Errorf("command envelope = %+v", command)
	}
	journal, err := store.LoadJournal()
	if err != nil || len(journal.Attempts) != 1 || journal.Attempts[0].Operation != "claude.auth-status" || journal.Attempts[0].FailureCode != "" {
		t.Errorf("journal = %+v, err = %v", journal.Attempts, err)
	}
}

// Auth status may initialize an empty home. No reservation or command reaches
// such a home, and no harness kind is manufactured.
func TestRunSkipsIneligibleClaudeHomesWithoutStarvingOtherProviders(t *testing.T) {
	f, fx, req, _ := setup(t, "app-server-windows.jsonl", "0.163.0")
	empty := filepath.Join(t.TempDir(), "empty-claude")
	valid := filepath.Join(t.TempDir(), "working-claude")
	for _, home := range []string{empty} {
		if err := os.Mkdir(home, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(valid, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	req.Claude = collect.Claude{Bin: "claude", Homes: []string{empty, valid}}
	run := fx.Command
	var claudeRuns []string
	fx.Command = func(ctx context.Context, c edge.Command) edge.CommandReply {
		if slices.Contains(c.Args, "status") {
			for _, entry := range c.Env {
				if home, ok := strings.CutPrefix(entry, "CLAUDE_CONFIG_DIR="); ok {
					claudeRuns = append(claudeRuns, home)
				}
			}
			return edge.CommandReply{Stdout: []byte(`{"authMethod":"api_key"}`), ExitCode: usage.Some(0)}
		}
		return run(ctx, c)
	}
	if collect.Due(usage.Result{}, collect.Request{Claude: collect.Claude{Bin: "claude", Homes: []string{empty}}}, now) {
		t.Fatal("home without projects always looks due")
	}
	got := collect.Run(context.Background(), req, fx)
	if len(got.ForHome(usage.ProviderCodex, req.Codex.Homes[0]).Windows) == 0 {
		t.Fatalf("empty Claude home starved Codex: %+v", got)
	}
	f.clock = f.clock.Add(time.Second)
	got = collect.Run(context.Background(), req, fx)
	if len(got.ForHome(usage.ProviderClaude, valid).Identities) != 1 || !slices.Equal(claudeRuns, []string{valid}) {
		t.Fatalf("empty home starved runnable Claude home: runs=%v facts=%+v", claudeRuns, got)
	}
	f.clock = f.clock.Add(req.Interval + time.Second)
	got = collect.Run(context.Background(), req, fx)
	if f.runs != 2 || len(got.ForHome(usage.ProviderCodex, req.Codex.Homes[0]).Windows) == 0 {
		t.Fatalf("Codex did not refresh after other homes: runs=%d facts=%+v", f.runs, got)
	}
	journal, err := fx.Store.LoadJournal()
	if err != nil || len(journal.Attempts) != 3 {
		t.Fatalf("skipped home created attempts: %+v err=%v", journal.Attempts, err)
	}
	noBinary := collect.Request{Interval: req.Interval, Deadline: req.Deadline, Codex: collect.Codex{Homes: req.Codex.Homes}, Claude: collect.Claude{Homes: []string{valid}}}
	if collect.Due(usage.Result{}, noBinary, now) {
		t.Fatal("blank binaries look due")
	}
	before := f.runs
	collect.Run(context.Background(), noBinary, fx)
	if f.runs != before || len(claudeRuns) != 1 {
		t.Fatal("blank binary invoked a command")
	}
}

func TestRunSkipsClaudeHomeWithoutProjects(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	store, err := usagecache.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "claude-home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	fx := edge.Effects{Clock: func() time.Time { return now }, Store: store,
		Command: func(_ context.Context, c edge.Command) edge.CommandReply {
			t.Fatalf("auth command ran for empty home: %+v", c)
			return edge.CommandReply{}
		}}
	got := collect.Run(context.Background(), collect.Request{Interval: 5 * time.Minute, Deadline: 3 * time.Second,
		Claude: collect.Claude{Bin: "claude", Homes: []string{home}}}, fx)
	if len(got.Identities) != 0 || len(got.Failures) != 0 {
		t.Fatalf("empty home facts = %+v", got)
	}
	journal, err := store.LoadJournal()
	if err != nil || len(journal.Attempts) != 0 {
		t.Fatalf("empty home attempts = %+v, error = %v", journal.Attempts, err)
	}
}

func TestCollectClaudeReplacesIdentityAndAdvancesProviders(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	store, err := usagecache.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	claudeHome := filepath.Join(t.TempDir(), "claude-home")
	if err := os.MkdirAll(filepath.Join(claudeHome, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	codexHome := filepath.Join(t.TempDir(), "codex-home")
	if err := os.Mkdir(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	clock := now
	fx := edge.Effects{Clock: func() time.Time { return clock }, Store: store,
		Command: func(_ context.Context, c edge.Command) edge.CommandReply {
			if slices.Contains(c.Args, "status") {
				return edge.CommandReply{Stdout: []byte(`{"authMethod":"api_key"}`), ExitCode: usage.Some(0)}
			}
			if slices.Contains(c.Args, "--version") {
				return edge.CommandReply{Stdout: []byte("codex 0.163.0\n"), ExitCode: usage.Some(0)}
			}
			return edge.CommandReply{Stdout: []byte(`{"jsonrpc":"2.0","id":1,"result":{}}
{"jsonrpc":"2.0","id":3,"result":{}}
`), ExitCode: usage.Some(0), Failure: usage.FailRPC, Err: errors.New("no replies")}
		}}
	req := collect.Request{Interval: 5 * time.Minute, Deadline: 3 * time.Second,
		Claude: collect.Claude{Bin: "claude", Homes: []string{claudeHome}},
		Codex:  collect.Codex{Bin: "codex", Homes: []string{codexHome}}}
	got := collect.Run(context.Background(), req, fx)
	if len(got.ForHome(usage.ProviderCodex, codexHome).Failures) != 1 {
		t.Fatalf("oldest home not attempted first: %+v", got.Failures)
	}
	clock = clock.Add(time.Second)
	quota := usage.Window{Reported: usage.Present, Kind: usage.Window5h, UsedPercent: usage.Some(25.0)}
	if err := store.SaveFacts(usage.Result{
		Windows:    []usage.Fact[usage.Window]{{Account: usage.Account{Provider: usage.ProviderClaude, Home: claudeHome}, Evidence: usage.Evidence{Source: "status", ObservedAt: clock}, Value: quota}},
		Identities: []usage.Fact[usage.Identity]{{Account: usage.Account{Provider: usage.ProviderClaude, Home: claudeHome, Org: "old-account"}, Evidence: usage.Evidence{Source: "claude-auth-status", ObservedAt: clock}, Value: usage.Identity{Kind: usage.KindSubscription}}},
	}); err != nil {
		t.Fatal(err)
	}
	got = collect.Run(context.Background(), req, fx)
	if identities := got.ForHome(usage.ProviderClaude, claudeHome).Identities; len(identities) != 2 || identities[1].Value.Kind != usage.KindMetered || identities[0].Value.Kind != usage.KindSubscription {
		t.Fatalf("distinct account identity erased: %+v", got.Identities)
	}
	if identities := got.ForHome(usage.ProviderClaude, claudeHome).Identities; len(identities) != 2 || identities[0].Account.Org == identities[1].Account.Org {
		t.Fatalf("opaque organization join identity lost: %+v", identities)
	}
	fx.Command = func(_ context.Context, c edge.Command) edge.CommandReply {
		if slices.Contains(c.Args, "status") {
			return edge.CommandReply{Stdout: []byte(`{"authMethod":"third_party","orgId":"new-account","email":"do-not-store@example.invalid"}`), ExitCode: usage.Some(0)}
		}
		return edge.CommandReply{Failure: usage.FailTimeout, Err: errors.New("unused")}
	}
	clock = clock.Add(6 * time.Minute)
	got = collect.Run(context.Background(), req, fx)
	if claude := got.ForHome(usage.ProviderClaude, claudeHome); len(claude.Identities) != 3 || claude.Identities[2].Value.Kind != usage.KindUnknown || len(claude.Windows) != 1 {
		t.Fatalf("identity or retained quota lost: %+v", claude)
	}
}

func TestRunKeepsClaudeIdentityDueAfterFailedAttempt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	store, err := usagecache.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "claude-home")
	if err := os.MkdirAll(filepath.Join(home, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	calls := 0
	fx := edge.Effects{Clock: func() time.Time { return now }, Store: store,
		Command: func(_ context.Context, _ edge.Command) edge.CommandReply {
			calls++
			return edge.CommandReply{Stdout: []byte(`{"authMethod":"api_key"}`), ExitCode: usage.Some(1)}
		}}
	req := collect.Request{Interval: 5 * time.Minute, Deadline: 3 * time.Second,
		Claude: collect.Claude{Bin: "claude", Homes: []string{home}}}
	first := collect.Run(context.Background(), req, fx)
	if len(first.Failures) != 1 {
		t.Fatalf("initial failure = %+v", first)
	}
	quota := usage.Window{Reported: usage.Present, Kind: usage.Window5h, UsedPercent: usage.Some(25.0)}
	first.Windows = append(first.Windows, usage.Fact[usage.Window]{Account: usage.Account{Provider: usage.ProviderClaude, Home: home}, Evidence: usage.Evidence{Source: "claude-statusline", ObservedAt: now}, Value: quota})
	if err := store.SaveFacts(first); err != nil {
		t.Fatal(err)
	}
	if !collect.Due(first, req, now) {
		t.Fatal("failure suppressed an identity that is still unknown")
	}
	fx.Clock = func() time.Time { return now.Add(6 * time.Minute) }
	collect.Run(context.Background(), req, fx)
	if calls != 2 {
		t.Fatalf("retry calls = %d, want 2", calls)
	}
}

func TestDueDoesNotSubstituteIdentityForCodexQuota(t *testing.T) {
	for _, provider := range []string{usage.ProviderCodex, usage.ProviderClaude} {
		home := filepath.Join(t.TempDir(), provider)
		req := collect.Request{Interval: 5 * time.Minute}
		if provider == usage.ProviderCodex {
			req.Codex = collect.Codex{Bin: "codex", Homes: []string{home}}
		} else {
			req.Claude = collect.Claude{Bin: "claude", Homes: []string{home}}
		}
		identity := usage.Identity{Kind: usage.KindSubscription}
		if provider == usage.ProviderCodex {
			identity.Type = usage.Some("chatgpt")
		}
		account := usage.Account{Provider: provider, Home: home}
		got := usage.Result{
			Windows: []usage.Fact[usage.Window]{{Account: account, Evidence: usage.Evidence{ObservedAt: now.Add(-time.Hour)},
				Value: usage.Window{Reported: usage.Present, Kind: usage.Window5h, UsedPercent: usage.Some(25.0)}}},
			Identities: []usage.Fact[usage.Identity]{{Account: account, Evidence: usage.Evidence{ObservedAt: now}, Value: identity}},
		}
		if gotDue := collect.Due(got, req, now); gotDue != (provider == usage.ProviderCodex) {
			t.Errorf("%s Due = %t with stale quota and fresh identity", provider, gotDue)
		}
	}
}

// Each home is paced alone: inside one interval every home is read once,
// and a further pass finds each held by its own read.
func TestRunPacesPerHome(t *testing.T) {
	for _, tc := range []struct {
		name       string
		homes      int
		sameRemote bool // every home reports one account
	}{
		{
			// post-release review v0.113.2 finding U3: one Codex home was
			// read per interval across every home, so with three homes
			// each reading aged past LimitsStaleAfter.
			name: "three homes of distinct accounts", homes: 3,
		},
		{
			// Codex review of 099225ab, finding 1: an account a home proved
			// before admitted or held back its next read, although its
			// login can change unseen. The account plays no part.
			name: "two homes of one account", homes: 2, sameRemote: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, fx, req, _ := setup(t, "app-server-windows.jsonl", "0.163.0")
			for range tc.homes - 1 {
				req.Codex.Homes = append(req.Codex.Homes, codexHome(t))
			}
			f.perHome = !tc.sameRemote
			for range tc.homes + 1 {
				collect.Run(context.Background(), req, fx)
				f.clock = f.clock.Add(time.Second)
			}
			if f.runs != tc.homes {
				t.Fatalf("app-server ran %d times for %d homes inside one interval, want %d", f.runs, tc.homes, tc.homes)
			}
		})
	}
}

// post-release review v0.113.2 finding U4: a failed account/read was
// dropped, so a read with no identity looked complete.
func TestRunKeepsRateLimitsWhenAccountReadFails(t *testing.T) {
	f, fx, req, _ := setup(t, "app-server-windows.jsonl", "0.163.0")
	lines := bytes.SplitAfter(f.stdout, []byte("\n"))
	lines[1] = []byte(`{"id":2,"error":{"code":-32000}}` + "\n")
	f.stdout = bytes.Join(lines, nil)
	got := collect.Run(context.Background(), req, fx)
	if len(got.Windows) != 2 || len(got.Failures) != 1 || got.Failures[0].Value.Code != usage.FailRPC ||
		!strings.Contains(got.Failures[0].Value.Detail, "account/read") {
		t.Fatalf("windows %d, failures %+v", len(got.Windows), got.Failures)
	}
	if a := usage.Assess(got, usage.ProviderCodex, req.Codex.Homes[0], now, 15*time.Minute); a.Status != usage.StatusPartial {
		t.Fatalf("status = %s, want partial", a.Status)
	}
}

// post-release review v0.113.2 finding U4 follow-up: a failed account/read
// beside good limits set the attempt's failure code, so pacing backed off to
// 15 minutes and every reading went stale.
func TestRunPartialReadKeepsTheInterval(t *testing.T) {
	f, fx, req, _ := setup(t, "app-server-windows.jsonl", "0.163.0")
	lines := bytes.SplitAfter(f.stdout, []byte("\n"))
	lines[1] = []byte(`{"id":2,"error":{"code":-32000}}` + "\n")
	f.stdout = bytes.Join(lines, nil)
	for range 6 {
		collect.Run(context.Background(), req, fx)
		f.clock = f.clock.Add(req.Interval + time.Second)
	}
	if f.runs != 6 {
		t.Fatalf("app-server ran %d times in 6 intervals, want 6", f.runs)
	}
}

func TestRunKeepsPriorCodexAccountQuotaAfterLoginSwitches(t *testing.T) {
	f, fx, req, _ := setup(t, "app-server-windows.jsonl", "0.163.0")
	first := collect.Run(context.Background(), req, fx)
	if len(first.Windows) == 0 || len(first.Money) == 0 {
		t.Fatalf("precondition lacks windows or money: %+v", first)
	}
	priorRemote := first.Windows[0].Account.Remote
	f.stdout = bytes.ReplaceAll(f.stdout, []byte("00000000-0000-4000-8000-000000000002"), []byte("00000000-0000-4000-8000-000000000003"))
	f.clock = f.clock.Add(20 * time.Minute)
	got := collect.Run(context.Background(), req, fx)
	if priorRemote == "" {
		t.Fatal("fixture did not identify the first codex account")
	}
	switchRemote := ""
	for _, w := range got.Windows {
		if w.Evidence.ObservedAt.Equal(f.clock) {
			switchRemote = w.Account.Remote
		}
	}
	if switchRemote == "" || switchRemote == priorRemote {
		t.Fatalf("test did not switch codex accounts: %+v", got.Windows)
	}
	assertRetainedAccounts := func(result usage.Result) {
		home := result.ForHome(usage.ProviderCodex, req.Codex.Homes[0])
		windows, money := map[string]bool{}, map[string]bool{}
		for _, w := range home.Windows {
			windows[w.Account.Remote] = true
		}
		for _, m := range home.Money {
			money[m.Account.Remote] = true
		}
		if len(home.Windows) != len(first.Windows)*2 || len(home.Money) != len(first.Money)*2 || !windows[priorRemote] || !windows[switchRemote] || !money[priorRemote] || !money[switchRemote] {
			t.Fatalf("login switch lost or duplicated an account's quota: %+v", result)
		}
		if len(home.Identities) != 2 {
			t.Fatalf("login history lost: %+v", result.Identities)
		}
	}
	assertRetainedAccounts(got)
	assertRetainedAccounts(collect.Read(context.Background(), fx.Store))
	assertRetainedAccounts(collect.Run(context.Background(), req, fx))
}
