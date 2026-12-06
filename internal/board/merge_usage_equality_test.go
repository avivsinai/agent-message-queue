package board

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Regression (agent-message-queue-hgqq) per lead read 09:48:13: when no
// account is kept from prev, the merge must return next unchanged. When
// at least one prev account is kept, Fleet and FleetModels must equal the
// figures WithUsage would build from the same account set, or the merge
// silently publishes a different fleet shape. Tests are field-by-field.
// Includes the amit8 fix-diff finding: a known-model bucket carries its
// own session set's Unknown/Partial, never the account's uncounted
// unknown session's state.
func TestFleetMatchesWithUsageConstruction(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	const sid = "aaaaaaaa-0000-4000-8000-000000000001"
	// Account home-a: mapped worker with counted model spend.
	homeA := t.TempDir()
	writeClaudeRow(t, homeA, sid, "msg_ok", 1000, now.Add(-time.Hour))
	// Account home-b: one other session + a separate uncounted unknown-
	// version session contributing a cross-session unknown reason.
	homeB := t.TempDir()
	// other session, empty (no counted lines)
	otherSid := "aaaaaaaa-0000-4000-8000-000000000002"
	writeClaudeEmptySession(t, homeB, otherSid)
	unknownSid := "aaaaaaaa-0000-4000-8000-000000000003"
	writeClaudeUnsupportedSession(t, homeB, unknownSid)
	rep := usage.Read(
		usage.Config{Homes: map[string][]string{usage.Claude: {homeA, homeB}}},
		now, []string{"/work/demo"}, nil,
	)
	mapping := usage.Mapping{
		{Harness: usage.Claude, ID: sid}: {Session: "owner-sess", Handle: "amit2"},
	}
	view := WithUsage(Model{}, rep, mapping)
	u := view.Usage
	if u == nil || len(u.Accounts) != 2 {
		t.Fatalf("expected two accounts, got %+v", u)
	}
	if len(u.FleetModels) == 0 {
		t.Fatalf("expected fleet models from counted spend, got %+v", u.FleetModels)
	}
	rebuilt := fleetFromSelected(u.Accounts, u.Fleet)
	if !reflect.DeepEqual(rebuilt, u.Fleet) {
		t.Errorf("fleetFromSelected != WithUsage.Fleet:\n got %+v\nwant %+v", rebuilt, u.Fleet)
	}
	rebuiltModels := fleetModelsFromSelected(u.Accounts)
	if !reflect.DeepEqual(rebuiltModels, u.FleetModels) {
		t.Errorf("fleetModelsFromSelected != WithUsage.FleetModels:\n got %+v\nwant %+v", rebuiltModels, u.FleetModels)
	}
}

// Regression (agent-message-queue-hgqq): merge with no kept-prev accounts
// returns next byte-equal (fast path). With one kept account the body is
// recomputed but matches the shape WithUsage would build.
func TestMergeUsageFastPathReturnsNextUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	next := &UsageView{
		Fleet: []Usage{{Window: "5h", Label: "last 5 h", Fresh: 1}},
		Accounts: []AccountUsage{
			{Key: "claude:home-a", Partial: true, Other: []Usage{{Fresh: 1}}},
		},
	}
	got := mergePublishedUsage(&UsageView{}, next, now.Add(-time.Minute), now)
	if !reflect.DeepEqual(got, next) {
		t.Errorf("fast-path merge altered next: got %+v, want %+v", got, next)
	}
	// nil-next path.
	if mergePublishedUsage(&UsageView{}, nil, now, now) != nil {
		t.Error("nil next must store nil (usage off)")
	}
}

// Regression (agent-message-queue-hgqq / lead 09:48:13 #1): two views that
// differ ONLY in the AsOf of an unchanged app-server limit reading have
// the same facts digest. ProjectedRunout must be derived from the reading's
// own clock (AsOf) so the digest does not move with the projection clock.
func TestProjectedRunoutDoesNotMoveTheFactsDigest(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	mk := func(asOf time.Time) *UsageView {
		p := 50.0
		fixedResets := time.Date(2026, 12, 6, 13, 0, 0, 0, time.UTC)
		return &UsageView{
			Accounts: []AccountUsage{{
				Key: "claude:home-a", Harness: usage.Claude,
				Limits: []usage.Limit{{
					Kind: "window", Name: "5h", Source: appServer,
					UsedPercent: &p, WindowMinutes: int64((5 * time.Hour) / time.Minute),
					ResetsAt: ptrTime(fixedResets), AsOf: asOf,
				}},
			}},
		}
	}
	mkOne := func(asOf time.Time) Acquisition {
		return Acquisition{
			ProjectID: "amq",
			Input:     Input{Now: now, Config: DefaultConfig()},
			Usage:     mk(asOf),
			Messages:  nil,
			Evidence:  nil,
		}
	}
	d1 := mkOne(now.Add(-time.Hour)).factsMarker()
	d2 := mkOne(now.Add(-30 * time.Minute)).factsMarker()
	if d1 != d2 {
		t.Fatalf("unchanged app-server reading changed the digest across AsOf moves: %s vs %s", d1, d2)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

// writeClaudeRow drops one assistant line in a Claude Code transcript under
// home, with model claude-opus-5-5. Verified against a pinned version so the
// record is counted.
func writeClaudeRow(t *testing.T, home, sid, msgID string, outputTokens int, at time.Time) {
	t.Helper()
	line := `{"type":"assistant","timestamp":"` + at.Format(time.RFC3339Nano) + `","sessionId":"` + sid + `","cwd":"/work/demo","version":"2.1.300","message":{"id":"` + msgID + `","model":"claude-opus-5-5","usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":` + strconv.Itoa(outputTokens) + `}}}`
	writeClaudeFile(t, home, sid, line)
}

func writeClaudeEmptySession(t *testing.T, home, sid string) {
	t.Helper()
	line := `{"type":"assistant","timestamp":"2026-11-01T00:00:00.000Z","sessionId":"` + sid + `","cwd":"/work/demo","version":"2.1.300","message":{"id":"msg_empty","usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0}}}`
	writeClaudeFile(t, home, sid, line)
}

// writeClaudeUnsupportedSession writes a row carrying a version the reader
// has not verified, so the session becomes unknown rather than counted.
func writeClaudeUnsupportedSession(t *testing.T, home, sid string) {
	t.Helper()
	line := `{"type":"assistant","timestamp":"2026-11-01T00:00:00.000Z","sessionId":"` + sid + `","cwd":"/work/demo","version":"999.0.0","message":{"id":"msg_unk","usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}`
	writeClaudeFile(t, home, sid, line)
}

func writeClaudeFile(t *testing.T, home, sid, body string) {
	t.Helper()
	path := filepath.Join(home, "projects", "-work-demo", sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
