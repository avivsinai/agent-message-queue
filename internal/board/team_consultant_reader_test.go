package board

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	usagefacts "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

func TestTeamCreateSchemaTwoReadsConsultant(t *testing.T) {
	for _, test := range []struct {
		name, raw, wantSecondType string
	}{
		{name: "without consultant", raw: `{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"claude","model":"lead-model"},{"type":"coder","harness":"codex","model":"coder-model"}],"launcher":"tmux"}`, wantSecondType: "coder"},
		{name: "with consultant", raw: `{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"claude","model":"lead-model"},{"type":"consultant","harness":"pi","model":"consultant-model"}],"launcher":"tmux"}`, wantSecondType: "consultant"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request, err := DecodeTeamCreatePayload(test.raw)
			if err != nil || len(request.Seats) != 2 || request.Seats[1].Type != test.wantSecondType {
				t.Fatalf("request = %+v, %v", request, err)
			}
		})
	}
}

func TestTeamCreateSchemaTwoRejectsUnavailableSeatTypes(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want string
	}{
		{name: "reviewer", raw: `{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"claude","model":"lead-model"},{"type":"reviewer","harness":"pi","model":"seat-model"}],"launcher":"tmux"}`, want: "invalid schema-2 seat"},
		{name: "researcher", raw: `{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"claude","model":"lead-model"},{"type":"researcher","harness":"pi","model":"seat-model"}],"launcher":"tmux"}`, want: "invalid schema-2 seat"},
		{name: "builder", raw: `{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"claude","model":"lead-model"},{"type":"builder","harness":"pi","model":"seat-model"}],"launcher":"tmux"}`, want: "invalid schema-2 seat"},
		{name: "noncanonical order", raw: `{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"claude","model":"lead-model"},{"type":"coder","harness":"codex","model":"coder-model"},{"type":"consultant","harness":"pi","model":"consultant-model"}],"launcher":"tmux"}`, want: "schema-2 seats must be ordered lead, consultants, then coders"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := DecodeTeamCreatePayload(test.raw)
			if err == nil || err.Error() != test.want {
				t.Fatalf("%s error = %v, want %q", test.name, err, test.want)
			}
		})
	}
}

func writeConsultantTeamRecord(t *testing.T, root string) team.Record {
	t.Helper()
	initTeamRecordRoot(t, root)
	repo := filepath.Join(root, "repo")
	record := team.Record{Schema: team.SchemaVersion, Name: "alpha", Repo: repo, Session: "alpha", State: "open",
		SubjectDigest: "sha256:" + strings.Repeat("a", 64), CreatedUTC: "2026-12-01T09:00:00Z",
		Lead: team.Seat{Handle: "alpha-lead", Program: "claude", Model: "lead-model", Worktree: repo},
		Coders: []team.Seat{
			{Handle: "alpha-consultant-1", Role: "consultant", Program: "pi", Model: "consultant-model", Worktree: repo},
			{Handle: "alpha-1", Program: "codex", Model: "coder-model", Worktree: filepath.Join(repo, ".worktrees", "alpha-coder-1")},
		}}
	if err := team.EnsureRecord(root, record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestBoardReaderPreservesConsultantRecord(t *testing.T) {
	root := t.TempDir()
	record := writeConsultantTeamRecord(t, root)
	facts, err := readTeamRecordsAt(root, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	model, ok := facts[record.Session].models[usagefacts.RosterKey{Session: record.Session, Handle: "alpha-consultant-1"}]
	if !ok || model != "consultant-model" {
		t.Fatalf("consultant record facts = %+v, model %q, present %t", facts[record.Session], model, ok)
	}
}

func TestBoardViewShowsConsultantRecord(t *testing.T) {
	root := t.TempDir()
	record := writeConsultantTeamRecord(t, root)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	model := Model{BaseRoot: root, Config: DefaultConfig(), GeneratedAt: now, PublishedAt: now, Roster: []RosterSession{{
		Session: record.Session,
		Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: record.Session, Handle: "alpha-lead", Role: "lead", Harness: "claude"}},
			{RosterEntry: RosterEntry{Session: record.Session, Handle: "alpha-consultant-1", Role: "consultant", Harness: "pi"}},
			{RosterEntry: RosterEntry{Session: record.Session, Handle: "alpha-1", Role: "coder", Harness: "codex"}},
		},
	}}}
	(Snapshot{BaseRoot: root}).fillTeam(&model)
	if len(model.TeamPage.Sessions) != 1 {
		t.Fatalf("team view = %+v", model.TeamPage)
	}
	found := false
	for _, seat := range model.TeamPage.Sessions[0].Agents {
		if seat.Handle == "alpha-consultant-1" {
			found = true
			if seat.RoleLabel != "Consultant" || seat.Model != "consultant-model" {
				t.Fatalf("consultant view seat = %+v", seat)
			}
		}
	}
	if !found {
		t.Fatalf("consultant missing from team view: %+v", model.TeamPage.Sessions[0].Agents)
	}
	var out strings.Builder
	if err := WriteHTML(&out, model, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "alpha-consultant-1") || !strings.Contains(out.String(), "Consultant") {
		t.Fatal("rendered board omitted the consultant seat")
	}
}
