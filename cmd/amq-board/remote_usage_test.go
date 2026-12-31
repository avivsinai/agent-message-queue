package main

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// Review findings: a watch ran the command again on each pass, a removed
// computer stayed, a refused entry lost its last reading, and a sync that a
// person started obeyed the wait after a failure.
func TestSyncReadsOnlyTheComputersThatAreDue(t *testing.T) {
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	answer, err := json.Marshal(board.UsageSnapshot{Schema: 1, SourceTime: now})
	if err != nil {
		t.Fatal(err)
	}
	host := func(name string) boardusage.Host { return boardusage.Host{Name: name, Command: []string{name}} }
	both := boardusage.Settings{Hosts: []boardusage.Host{host("laptop"), host("worker")}}
	var held []board.RemoteUsage
	for _, step := range []struct {
		name       string
		settings   boardusage.Settings
		after      time.Duration
		unattended bool
		runs, want string
	}{
		{"first pass", both, 0, true, "laptop worker", "laptop:ok worker:failed"},
		{"quiet pass", both, 4 * time.Minute, true, "", "laptop:ok worker:failed"},
		{"a person retries the failed one", both, 4 * time.Minute, false, "worker", "laptop:ok worker:failed"},
		{"refused entry", boardusage.Settings{Hosts: both.Hosts[1:], HostsRefused: true}, 4 * time.Minute, true, "", "worker:failed laptop:failed+reading"},
		{"repaired entry", both, 4 * time.Minute, true, "laptop", "laptop:ok worker:failed"},
		{"removed entry", boardusage.Settings{Hosts: both.Hosts[:1]}, 4 * time.Minute, true, "", "laptop:ok"},
	} {
		runs := make(chan string, 2)
		held = nextRemoteUsage(t.Context(), step.settings, held, now.Add(step.after), step.unattended, func(_ context.Context, argv []string) ([]byte, error) {
			runs <- argv[0]
			if argv[0] == "worker" {
				return nil, errors.New("no answer")
			}
			return answer, nil
		}, t.Logf)
		close(runs)
		ran := map[string]bool{}
		for name := range runs {
			ran[name] = true
		}
		var names, got []string
		for _, name := range []string{"laptop", "worker"} {
			if ran[name] {
				names = append(names, name)
			}
		}
		for _, r := range held {
			state := r.Name + ":ok"
			if r.Error != "" {
				state = r.Name + ":failed"
				if r.Snapshot != nil {
					state += "+reading"
				}
			}
			got = append(got, state)
		}
		if strings.Join(names, " ") != step.runs || strings.Join(got, " ") != step.want {
			t.Fatalf("%s: ran %q and holds %q; want %q and %q", step.name, names, got, step.runs, step.want)
		}
	}
}

// Review finding: a reading that only a computer changed was not stored, and a
// computer that left the configuration stayed on the page.
func TestSyncStoresTheComputersThatChanged(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cache, err := usagecache.Open()
	if err != nil {
		t.Fatal(err)
	}
	store, err := historyViewStore(edge.Effects{Store: cache})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	settings := boardusage.Settings{Enabled: true, Hosts: []boardusage.Host{{Name: "laptop", Command: []string{"never-run"}}}}
	data, err := json.Marshal([]board.RemoteUsage{{Name: "laptop", NextAttemptAt: now.Add(time.Minute)}, {Name: "gone", NextAttemptAt: now.Add(time.Minute)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.(remoteUsagePersistence).SaveRemoteUsage(data); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"laptop", ""} {
		if err := refreshRemoteUsage(t.Context(), settings, now, true, t.Logf); err != nil {
			t.Fatal(err)
		}
		model, _ := (&serveSnapshot{history: readHistoryViewStore}).attachSavedHistory(board.Model{})
		var got []string
		for _, r := range model.RemoteUsage {
			got = append(got, r.Name)
		}
		if strings.Join(got, " ") != want {
			t.Fatalf("a view shows %q, want %q", got, want)
		}
		settings.Hosts = nil
	}
	// A damaged file must not look like no configured computer.
	if err := store.(remoteUsagePersistence).SaveRemoteUsage([]byte("null")); err != nil {
		t.Fatal(err)
	}
	if model, _ := (&serveSnapshot{history: readHistoryViewStore}).attachSavedHistory(board.Model{}); len(model.RemoteUsage) != 1 || model.RemoteUsage[0].Error == "" {
		t.Fatalf("a view shows %+v, want an error", model.RemoteUsage)
	}
}

// smallRemoteStore refuses more than limit bytes, as the store does at 64 MiB.
type smallRemoteStore struct {
	remoteUsagePersistence
	limit int
	saved []board.RemoteUsage
}

func (s *smallRemoteStore) SaveRemoteUsage(data []byte) error {
	if len(data) > s.limit {
		return edge.ErrHistoryLimit
	}
	return json.Unmarshal(data, &s.saved)
}

// Review finding: when all readings together were too large, none was stored,
// no view named a computer, and each pass ran all commands again.
func TestSyncStoresTheReadingsThatFit(t *testing.T) {
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	reading := func(name string, rows int) board.RemoteUsage {
		return board.RemoteUsage{Name: name}.Record(&board.UsageSnapshot{Schema: 1, SourceTime: now, Rows: make([]board.UsageSnapshotRow, rows)}, nil, now)
	}
	held := []board.RemoteUsage{reading("grown", 2), reading("small", 1)}
	next := []board.RemoteUsage{reading("grown", 100), reading("small", 3), reading("added", 90)}
	store := &smallRemoteStore{limit: 3000}
	if err := saveRemoteUsage(store, held, next, now, t.Logf); err != nil {
		t.Fatal(err)
	}
	if len(store.saved) != 3 {
		t.Fatalf("stored %d records, want one for each computer", len(store.saved))
	}
	for i, wantRows := range []int{2, 3, -1} {
		r, rows := store.saved[i], -1
		if r.Snapshot != nil {
			rows = len(r.Snapshot.Rows)
		}
		if rows != wantRows || (r.Error != "") != (r.Name != "small") || r.Due(now.Add(time.Minute), true) {
			t.Errorf("%s has %d rows, error %q, next attempt %s; want %d rows and a wait", r.Name, rows, r.Error, r.NextAttemptAt, wantRows)
		}
	}
}

// Review findings: the time limit stopped the command and not its children, so
// 3 seconds became 42, and the first line of its error output was published.
func TestRemoteUsageCommandIsBounded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	for _, tc := range []struct{ name, script, want string }{
		{"child holds the output", "sleep 4 & sleep 4", "no answer in 15 s; run the command by hand to see its own error"},
		{"private error text", "echo private-user@private-host >&2; exit 255", "the command ended with exit code 255; run the command by hand to see its own error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			start := time.Now()
			_, err := runRemoteUsage(ctx, []string{"/bin/sh", "-c", tc.script})
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if took := time.Since(start); took > 3*time.Second {
				t.Fatalf("the command held the sync for %s", took)
			}
		})
	}
}
