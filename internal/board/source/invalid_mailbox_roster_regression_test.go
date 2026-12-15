package source_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestInvalidMailboxNamesAreBoundedCoverageGapsRoster(t *testing.T) {
	m := runBoard(t, fakeRunner{t: t, outputs: outputs("thread-open.json"), edit: map[string]func(string) string{
		"amq session list --json": func(s string) string {
			return strings.Replace(s, `"agents": ["alpha", "beta", "user"]`, `"agents": ["alpha", "--session", "beta", "user"]`, 1)
		},
	}}, true)
	if _, found := rosterAgent(m, "s1", "--session"); found {
		t.Fatal("invalid mailbox remained in the public roster")
	}
	var got []string
	for _, session := range m.Roster {
		if session.Session == "s1" {
			for _, agent := range session.Agents {
				got = append(got, agent.Handle)
			}
		}
	}
	if want := []string{"alpha", "beta", "user"}; !slices.Equal(got, want) {
		t.Fatalf("s1 roster handles = %v, want %v", got, want)
	}
	s := source_(m, "amq")
	if s.Status != board.StatusOK || !s.Partial || s.ReadFailed || s.Coverage.Skipped != 1 || !strings.Contains(s.Coverage.Detail, "1 invalid mailbox name") {
		t.Fatalf("AMQ source = %+v", s)
	}
	if strings.Contains(s.Coverage.Detail, "--session") || strings.Contains(s.Coverage.Detail, "/") {
		t.Fatalf("coverage gap leaked a handle or path: %q", s.Coverage.Detail)
	}
}
