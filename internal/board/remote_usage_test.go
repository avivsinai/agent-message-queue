package board

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

var remoteTestNow = time.Date(2026, 12, 31, 9, 30, 0, 0, time.UTC)

// usageRow is one hour of claude use, an hour before remoteTestNow. A negative
// cost means a model without a price.
func usageRow(session, cwd string, tokens int64, cost float64) usage.HistoryBucket {
	row := usage.HistoryBucket{Time: remoteTestNow.Add(-time.Hour).Truncate(time.Hour), Harness: usage.Claude, Model: "claude-sonnet-4-6",
		Session: session, Cwd: cwd, Counts: usage.Counts{In: tokens, Unpriced: tokens}}
	if cost >= 0 {
		row.Counts.Unpriced, row.Counts.Cost = 0, &cost
		row.CostKind, row.Counts.CostKind = usage.ListPrice, usage.ListPrice
	}
	return row
}

func usageHistory(rows ...usage.HistoryBucket) usage.HistoryViewSnapshot {
	return usage.HistoryViewSnapshot{Schema: usage.HistoryViewSchema, SourceTime: remoteTestNow,
		Merge: usage.HistoryMerge{Stats: usage.HistoryMergeStats{Revision: 1, Rows: len(rows)}, Buckets: rows}}
}

// remoteUsageOf is the record of a computer that printed its snapshot.
func remoteUsageOf(t *testing.T, name, window string, rows ...usage.HistoryBucket) RemoteUsage {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	snapshot, err := NewUsageSnapshot(usageHistory(rows...), window)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeUsageSnapshot(data, remoteTestNow)
	return RemoteUsage{Name: name}.Record(decoded, err, remoteTestNow)
}

type joinedUsage struct {
	Total        *MachineTokens `json:"token_total"`
	Cost         *float64       `json:"cost_usd"`
	CostKind     string         `json:"cost_kind"`
	Unpriced     *int64         `json:"unpriced_tokens"`
	HostWarnings []string       `json:"host_warnings"`
	Hosts        []struct {
		Host   string             `json:"host"`
		Status string             `json:"status"`
		Usage  MachineHistoryPart `json:"usage"`
	} `json:"hosts"`
	text, page string
}

// readJoinedUsage reads the three faces of the cost view.
func readJoinedUsage(t *testing.T, local *usage.HistoryViewSnapshot, window string, remote ...RemoteUsage) joinedUsage {
	t.Helper()
	m := Model{labelKey: testLabelKey, GeneratedAt: remoteTestNow, UsageState: "ready", RemoteUsage: remote}
	if m = WithMachineHistorySnapshot(m, local); local == nil {
		m = WithMachineHistoryStatus(m, true, false)
	}
	m = WithMachineHistoryWindow(m, window)
	var out joinedUsage
	data, err := json.Marshal(m.MachineHistory)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	writeUsage(&text, m)
	var page bytes.Buffer
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	out.text, out.page = text.String(), page.String()
	return out
}

func TestCostViewCountsTheUsageOfSeveralComputers(t *testing.T) {
	local := usageHistory(usageRow("copied", "/work/alpha", 1000, 1), usageRow("local", "/work/alpha", 200, 0.25))
	got := readJoinedUsage(t, &local, "7d",
		remoteUsageOf(t, "laptop", "30d", usageRow("copied", "/home/me/alpha", 3000, 1.5), usageRow("remote", "/home/me/beta", 5000, 2.5)),
		RemoteUsage{Name: "worker", Error: "no answer in 15 s"})
	if got.Total == nil || got.Total.Total != 8200 || got.Cost == nil || math.Abs(*got.Cost-4.25) > 1e-9 {
		t.Fatalf("total = %+v, cost %v; want 8200 tokens and $4.25", got.Total, got.Cost)
	}
	for _, want := range []string{
		"All your computers, Last 7 d: at least 8k tokens; at least $4.25",
		"This computer: 200 tokens; $0.25; ok",
		"laptop: 8k tokens; $4.00; ok",
		"worker: no reading; unreachable (no answer in 15 s)",
		"beta (laptop): 5k tokens",
	} {
		if !strings.Contains(got.text, want) {
			t.Errorf("text lacks %q:\n%s", want, got.text)
		}
	}
	for _, want := range []string{"All usage on your computers", "By computer", "unreachable (no answer in 15 s)", "worker: no usage is stored yet."} {
		if !strings.Contains(got.page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// Review finding: two fresh copies can begin with the same saved session and
// then add different work. Their unequal cumulative totals do not prove that
// one copy contains the other.
func TestFreshSessionOverlapIsALowerBound(t *testing.T) {
	local := usageHistory(
		usageRow("copied", "/work/alpha", 1000, 1),
		usageRow("copied", "/work/alpha", 100, 0.1),
	)
	got := readJoinedUsage(t, &local, "30d", remoteUsageOf(t, "laptop", "30d",
		usageRow("copied", "/home/me/alpha", 1000, 1),
		usageRow("copied", "/home/me/alpha", 200, 0.2),
	))
	if got.Total == nil || got.Total.Total != 1200 {
		t.Fatalf("total = %+v; want the larger 1,200-token copy as the lower bound", got.Total)
	}
	if len(got.HostWarnings) != 2 {
		t.Fatalf("JSON host warnings = %q; want one for each computer", got.HostWarnings)
	}
	for _, want := range []string{
		"at least 1k tokens",
		"This computer: a session bucket also has usage on another computer; only the larger copy is counted, which can leave out work done on both.",
		"laptop: a session bucket also has usage on another computer; only the larger copy is counted, which can leave out work done on both.",
	} {
		if !strings.Contains(got.text, want) {
			t.Errorf("text lacks %q:\n%s", want, got.text)
		}
		if !strings.Contains(got.page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// Regressions from the review of the first version, which kept one row of each
// session, hour and model, and did not say what the totals leave out.
func TestJoinedUsageTotals(t *testing.T) {
	old := usageRow("old", "/work/alpha", 700, 1)
	old.Time = remoteTestNow.Add(-20 * 24 * time.Hour).Truncate(time.Hour)
	for _, tc := range []struct {
		name          string
		local, remote []usage.HistoryBucket
		snapshot      string // the window of the remote snapshot
		tokens        int64
		cost          float64 // negative: no cost is known
		unpriced      int64
		kind          string
		text          string
	}{
		{name: "all rows of the larger copy stay",
			local:  []usage.HistoryBucket{usageRow("s", "/work/alpha", 100, 1), usageRow("s", "/work/beta", 200, 2), usageRow("s", "/work/beta", 400, -1)},
			remote: []usage.HistoryBucket{usageRow("s", "/work/alpha", 100, 1), usageRow("s", "/work/beta", 300, 3), usageRow("s", "/work/beta", 400, -1)}, snapshot: "30d",
			tokens: 800, cost: 4, unpriced: 400, kind: "list_price_equivalent"},
		{name: "local and remote list prices are one price kind",
			local:  []usage.HistoryBucket{usageRow("s", "/work/alpha", 100, 1)},
			remote: []usage.HistoryBucket{usageRow("other", "/work/alpha", 10, 1)}, snapshot: "30d",
			tokens: 110, cost: 2, kind: "list_price_equivalent"},
		{name: "a larger copy without a price is not free",
			local:  []usage.HistoryBucket{usageRow("s", "/work/alpha", 100, 1)},
			remote: []usage.HistoryBucket{usageRow("s", "/work/alpha", 150, -1)}, snapshot: "30d",
			tokens: 150, cost: -1, unpriced: 150, kind: "unpriced"},
		{name: "a snapshot that starts after the window is named",
			local:  []usage.HistoryBucket{usageRow("s", "/work/alpha", 100, 1)},
			remote: []usage.HistoryBucket{usageRow("other", "/work/alpha", 10, 1), old}, snapshot: "7d",
			tokens: 110, cost: 2, kind: "list_price_equivalent", text: "laptop: the reading covers only the time since Dec 2"},
		{name: "a shared login counts this computer only",
			local:  []usage.HistoryBucket{usageRow("s", "/work/alpha", 100, 1)},
			remote: []usage.HistoryBucket{usageRow("other", "/work/alpha", 10, 1)}, snapshot: "30d",
			tokens: 110, cost: 2, kind: "list_price_equivalent", text: "counts only this computer's part in the login lines"},
		{name: "a computer without its own history shows the others",
			remote: []usage.HistoryBucket{usageRow("other", "/work/alpha", 10, 1)}, snapshot: "30d",
			tokens: 10, cost: 1, kind: "list_price_equivalent", text: "This computer: no usage is stored yet."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var local *usage.HistoryViewSnapshot
			if tc.local != nil {
				view := usageHistory(tc.local...)
				local = &view
			}
			got := readJoinedUsage(t, local, "30d", remoteUsageOf(t, "laptop", tc.snapshot, tc.remote...), RemoteUsage{Name: "worker", Error: "no answer"})
			if got.Total == nil || got.Total.Total != tc.tokens || got.CostKind != tc.kind || got.Unpriced == nil || *got.Unpriced != tc.unpriced {
				t.Fatalf("total = %+v, kind %q, unpriced %v", got.Total, got.CostKind, got.Unpriced)
			}
			if (got.Cost == nil) != (tc.cost < 0) || got.Cost != nil && math.Abs(*got.Cost-tc.cost) > 1e-9 {
				t.Fatalf("cost = %v, want %v", got.Cost, tc.cost)
			}
			if tc.text != "" && (!strings.Contains(got.text, tc.text) || !strings.Contains(strings.ReplaceAll(got.page, "&#39;", "'"), tc.text)) {
				t.Errorf("a face lacks %q:\n%s", tc.text, got.text)
			}
			if len(got.Hosts) != 3 || got.Hosts[2].Usage.Tokens != nil {
				t.Fatalf("hosts = %+v; want no figure for the computer that gave no reading", got.Hosts)
			}
			var sum int64
			for _, host := range got.Hosts[:2] {
				if host.Usage.Tokens != nil {
					sum += host.Usage.Tokens.Total
				}
			}
			if sum != tc.tokens {
				t.Errorf("the computers add up to %d, want %d", sum, tc.tokens)
			}
		})
	}
}

// Review finding: this computer was always "ok", so a history that ended before
// the window counted nothing and the total looked complete.
func TestThisComputerCanBeLate(t *testing.T) {
	early := usageRow("s", "/work/alpha", 100, 6)
	early.Time = early.Time.Add(-10 * time.Hour)
	local := usageHistory(early)
	local.SourceTime = remoteTestNow.Add(-10 * time.Hour)
	got := readJoinedUsage(t, &local, "5h", remoteUsageOf(t, "laptop", "30d", usageRow("other", "/work/alpha", 10, 10.5)))
	for _, want := range []string{"at least $10.50", "This computer: 0 tokens; $0.00; stale, 10 h old", "This computer: the reading is 10 h old."} {
		if !strings.Contains(got.text, want) {
			t.Errorf("text lacks %q:\n%s", want, got.text)
		}
	}
	if !strings.Contains(got.page, "at least $10.50") {
		t.Error("the page shows a complete total")
	}
}

// Review finding: a path in a model name, the user name of a home folder and a
// folder with the name of an address left the computer.
func TestUsageSnapshotLabelsHidePrivateNames(t *testing.T) {
	for _, tc := range []struct{ cwd, model, wantProject, wantModel string }{
		{"/work/alpha", "/Users/someone/models/y.gguf", "alpha", "y.gguf"},
		{"/work/alpha", `C:\Users\someone\y.gguf`, "alpha", "y.gguf"},
		{"/Users/someone", "m", "Home", "m"},
		{"/home/someone/", "m", "Home", "m"},
		{`C:\Users\someone`, "m", "Home", "m"},
		{"/root", "m", "Home", "m"},
		{"/home/someone/work", "m", "work", "m"},
		{"/work/someone@example.com", "m", "Other projects", "m"},
		{"/work/..", "m", "Other projects", "m"},
	} {
		row := usageRow("s", tc.cwd, 1, 1)
		row.Model = tc.model
		got := remoteUsageOf(t, "laptop", "30d", row).Snapshot
		if got == nil || len(got.Rows) != 1 || got.Rows[0].Project != tc.wantProject || got.Rows[0].Model != tc.wantModel {
			t.Errorf("%s and %s gave %+v, want %q and %q", tc.cwd, tc.model, got, tc.wantProject, tc.wantModel)
		}
	}
}

// Review findings: a reading from the future was "0 s old, ok" and blocked good
// ones, and counts near the integer limit gave a negative total.
func TestUsageSnapshotRefusals(t *testing.T) {
	const row = `{"time":"2026-12-31T08:00:00Z","harness":"claude","session":"s","project":"private-name",`
	for _, tc := range []struct{ name, data, want string }{
		{"future", `{"schema":1,"source_time":"2026-12-31T09:36:00Z","rows":[]}`, "its clock is 6m0s ahead of this computer"},
		{"overflow", `{"schema":1,"source_time":"2026-12-31T09:00:00Z","rows":[` + row + `"input":9007199254740992,"cost_usd":1},` + row + `"input":1}]}`, "the answer has counts that cannot be added"},
		{"negative", `{"schema":1,"source_time":"2026-12-31T09:00:00Z","rows":[` + row + `"output":-1}]}`, "the answer has counts that cannot be added"},
		{"future hour", `{"schema":1,"source_time":"2026-12-31T09:00:00Z","rows":[{"time":"2026-12-31T10:00:00Z","input":1,"cost_usd":1}]}`, "the answer has usage of a future hour"},
		{"more without a price than used", `{"schema":1,"source_time":"2026-12-31T09:00:00Z","rows":[` + row + `"input":1,"unpriced":2}]}`, "the answer has costs that do not match its tokens"},
		{"no word on the price", `{"schema":1,"source_time":"2026-12-31T09:00:00Z","rows":[` + row + `"input":1}]}`, "the answer has costs that do not match its tokens"},
		{"newer format", `{"schema":2,"source_time":"2026-12-31T09:00:00Z"}`, "the answer has format 2 and this computer reads format 1; use the same AMQ release on both"},
		{"other text", "private-name: Permission denied", "the answer is not a usage snapshot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			good := &UsageSnapshot{SourceTime: remoteTestNow}
			snapshot, err := DecodeUsageSnapshot([]byte(tc.data), remoteTestNow)
			got := RemoteUsage{Snapshot: good}.Record(snapshot, err, remoteTestNow)
			if got.Error != tc.want || got.Snapshot != good {
				t.Fatalf("record = %+v, want the good reading and %q", got, tc.want)
			}
		})
	}
}
