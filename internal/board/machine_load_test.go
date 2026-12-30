package board

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A quiet pass publishes no generation, so the second pass proves that Status
// shows the newest reading and not the one from the last publication.
func TestStatusShowsTheComputerLoadOfTheLastPass(t *testing.T) {
	ctx := context.Background()
	store := noticeStore(t)
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	at := initial.PublishedAt.Add(time.Minute).Truncate(time.Second)
	pass := func(held Snapshot, now time.Time, machine MachineLoad) Snapshot {
		t.Helper()
		state, err := store.PublishPass(ctx, Acquisition{ProjectID: initial.ProjectID, Input: Input{Now: now}, Machine: machine}, held, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	first := pass(initial, at, MachineLoad{})
	at = at.Add(time.Minute)
	state := pass(first, at, parseProcMachineLoad(at, "88.04 70.21 41.00 9/4021 77\n",
		"cpu  9 9 9 9\ncpu0 4 4 4 4\ncpu1 5 5 5 5\nintr 1\n", "MemTotal: 50331648 kB\nMemFree: 1048576 kB\nMemAvailable: 3355443 kB\n"))
	if state.Generation != first.Generation {
		t.Fatalf("a new reading published generation %d after %d", state.Generation, first.Generation)
	}
	// The retrospective's own publication takes no reading and keeps this one.
	state = pass(state, at.Add(time.Second), MachineLoad{})
	read := store.Freshness()
	unread := read
	unread.Machine = MachineLoad{At: at}

	for _, tc := range []struct {
		name  string
		fresh Freshness
		now   time.Time
		text  string
		json  string
	}{
		{"current", read, at.Add(12 * time.Minute),
			"Computer load: 88.0 (1 min), 70.2 (5 min) on 2 cores; 3.2 GiB memory available; read 12 min ago (whole computer, all projects)\n",
			`"state":"current","read_at":"` + at.Format(time.RFC3339) + `","cores":2,"load_1m":88.04,"load_5m":70.21,"available_memory_bytes":3435973632}`},
		{"old", read, at.Add(21 * time.Minute),
			"Computer load (old reading): 88.0 (1 min), 70.2 (5 min) on 2 cores; 3.2 GiB memory available; read 21 min ago (whole computer, all projects)\n",
			`"state":"old"`},
		{"unknown", unread, at,
			"Computer load: unknown (whole computer, all projects)\n",
			`"state":"unknown","read_at":null,"cores":null,"load_1m":null,"load_5m":null,"available_memory_bytes":null}`},
	} {
		m := state.ProjectFresh(DefaultConfig(), tc.now, "test", tc.fresh)
		var text strings.Builder
		writeStatus(&text, m)
		data, err := json.Marshal(statusForModel(m))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text.String(), tc.text) || !strings.Contains(string(data), tc.json) {
			t.Errorf("%s:\n%s\n%s", tc.name, text.String(), data)
		}
	}
}
