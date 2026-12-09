package board

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func teamEvidenceFixture(t *testing.T, session string, entries ...thread.Entry) Snapshot {
	t.Helper()
	store, project := acquisitionTestStore(t)
	acq := Acquisition{ProjectID: project, Input: Input{Dir: store.BaseRoot}}
	for _, entry := range entries {
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		acq.Evidence = append(acq.Evidence, raw)
		acq.Messages = append(acq.Messages, MessageFromEntry(store.BaseRoot, store.BaseRoot, session, entry, evidenceDigest(raw)))
	}
	if err := store.Commit(context.Background(), acq); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func teamTestEntry(id, from, to string, at int, body string) thread.Entry {
	return thread.Entry{ID: id, Thread: teamDirectThread(from, to), From: from, To: []string{to}, Kind: "status", Body: body, Created: time.Date(2026, 12, 8, 12, at, 0, 0, time.UTC).Format(time.RFC3339Nano)}
}

func TestTeamConversationSelectsDeclaredDirectMessages(t *testing.T) {
	entries := []thread.Entry{
		teamTestEntry("01", "hub", "captain", 1, "Mission instructions"),
		teamTestEntry("02", "captain", "hub", 2, "An older report"),
		teamTestEntry("03", "captain", "hub", 3, "Ready with receipts"),
		teamTestEntry("04", "coder-1", "captain", 4, "A coding update"),
	}
	custom := teamTestEntry("05", "coder-1", "captain", 5, "A custom thread is not direct-thread evidence")
	custom.Thread = "custom-review"
	foreign := teamTestEntry("06", "captain", "hub", 6, "Another session is not this team's report")
	broadcast := teamTestEntry("07", "captain", "hub", 7, "A broadcast is not one direct recipient")
	broadcast.To = []string{"hub", "coder-1"}
	state := teamEvidenceFixture(t, "alpha", append(entries, custom, broadcast)...)
	foreignState := teamEvidenceFixture(t, "beta", foreign)
	for key, message := range foreignState.Messages {
		message.Session = "beta"
		state.Messages[key] = message
	}
	members := []teamMemberRef{{Session: "alpha", Handle: "hub", Role: "coordinator"}, {Session: "alpha", Handle: "captain", Role: "lead"}, {Session: "alpha", Handle: "coder-1", Role: "coder"}}
	got := readTeamConversation(state, "alpha", members)
	if len(got.Messages) != 4 || got.LastReport == nil || got.LastReport.Text != "Ready with receipts" {
		t.Fatalf("messages = %+v, last report = %+v", got.Messages, got.LastReport)
	}
	if got.Lead != "captain" || got.Coordinator != "hub" || got.LeadStatus != "recorded" || got.CoordinatorStatus != "recorded" {
		t.Fatalf("declared identities = %+v", got)
	}
	if got.BodyReadError || got.Threads[0].Read != 3 || got.Threads[1].Read != 1 {
		t.Fatalf("conversation evidence = %+v", got)
	}
	for _, message := range got.Messages {
		if strings.Contains(message.Body, "Another session") || strings.Contains(message.Body, "custom thread") || strings.Contains(message.Body, "broadcast") {
			t.Fatalf("a non-direct message entered Team: %+v", message)
		}
	}
	if got.Messages[len(got.Messages)-1].Badge != "C"+"1" {
		t.Fatalf("coder badge = %+v", got.Messages[len(got.Messages)-1])
	}
}

func TestTeamConversationAppliesTheThreadBoundBeforeReadingBodies(t *testing.T) {
	entries := make([]thread.Entry, 51)
	for i := range entries {
		entries[i] = teamTestEntry(fmt.Sprintf("%02d", i), "hub", "captain", i, fmt.Sprintf("body-%02d", i))
	}
	state := teamEvidenceFixture(t, "alpha", entries...)
	got := readTeamConversation(state, "alpha", []teamMemberRef{{Session: "alpha", Handle: "hub", Role: "coordinator"}, {Session: "alpha", Handle: "captain", Role: "lead"}})
	if len(got.Messages) != teamThreadMessages || got.Messages[0].Body != "body-01" || got.Messages[len(got.Messages)-1].Body != "body-50" {
		t.Fatalf("bounded messages = %d, first = %q, last = %q", len(got.Messages), got.Messages[0].Body, got.Messages[len(got.Messages)-1].Body)
	}
	if len(got.Threads) != 1 || got.Threads[0].Read != teamThreadMessages || !got.Threads[0].Cut {
		t.Fatalf("thread bound = %+v", got.Threads)
	}
	if got.BodyReadError || len(state.evidence.values) != teamThreadMessages {
		t.Fatalf("body reads = %d, error = %v, evidence error = %v", len(state.evidence.values), got.BodyReadError, state.EvidenceError())
	}
}

func TestTeamConversationWithholdsUnverifiableTextButKeepsMetadata(t *testing.T) {
	entry := teamTestEntry("report-1", "captain", "hub", 1, "Verified report body")
	state := teamEvidenceFixture(t, "alpha", entry)
	var key string
	for key = range state.Messages {
	}
	evidence := filepath.Join(state.evidence.store.Dir, "evidence", state.Messages[key].EvidenceHash+".json")
	if err := os.Remove(evidence); err != nil {
		t.Fatal(err)
	}
	got := readTeamConversation(state, "alpha", []teamMemberRef{{Session: "alpha", Handle: "captain", Role: "lead"}, {Session: "alpha", Handle: "hub", Role: "coordinator"}})
	if !got.BodyReadError || got.LastReport == nil || got.LastReport.Text != "Message text unavailable." {
		t.Fatalf("unavailable report = %+v, conversation error = %v", got.LastReport, got.BodyReadError)
	}
	message := got.LastReport.Message
	if message.ID != "report-1" || message.From != "captain" || !message.BodyReadError || message.Body != "" {
		t.Fatalf("unverified message = %+v", message)
	}
}

func TestTeamConversationUsesRosterWideCoordinator(t *testing.T) {
	report := teamTestEntry("report-global", "captain", "hub", 8, "The base-root lead has this report")
	state := teamEvidenceFixture(t, "alpha", report)
	got := readTeamConversation(state, "alpha", []teamMemberRef{
		{Session: "alpha", Handle: "captain", Role: "lead"},
		{Session: "alpha", Handle: "coder-1", Role: "coder"},
		{Session: "", Handle: "hub", Role: "coordinator"},
	})
	if got.Coordinator != "hub" || got.CoordinatorStatus != "recorded" || got.LastReport == nil || got.LastReport.Message.Body != report.Body {
		t.Fatalf("global coordinator conversation = %+v", got)
	}
}

func TestTeamCoordinatorIdentityIsDeclarativeAndUnique(t *testing.T) {
	state := Snapshot{Messages: map[string]Message{}}
	for _, test := range []struct {
		name, want string
		count      int
		roster     []teamMemberRef
	}{
		{name: "absent", want: "not_recorded", roster: []teamMemberRef{{Handle: "coordinator", Session: "alpha", Role: ""}}},
		{name: "ambiguous", want: "ambiguous", count: 2, roster: []teamMemberRef{{Handle: "hub", Session: "alpha", Role: "coordinator"}, {Handle: "hub", Session: "beta", Role: "coordinator"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := readTeamConversation(state, "alpha", test.roster)
			if got.Coordinator != "" || got.CoordinatorStatus != test.want || got.CoordinatorCount != test.count {
				t.Fatalf("coordinator = %+v, want %s count %d", got, test.want, test.count)
			}
		})
	}
}
