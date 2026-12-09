package board

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTeamMissionFixture(t *testing.T, session, data string) string {
	t.Helper()
	root := t.TempDir()
	writeTeamMissionAt(t, root, session, data)
	return root
}

func writeTeamMissionAt(t *testing.T, root, session, data string) {
	t.Helper()
	path := filepath.Join(root, "extensions", "teams", session+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLiveRefreshesMissionWhenOnlyItsRecordChanges(t *testing.T) {
	var logs []string
	var builds int
	l := liveFixture(t, filepath.Join(t.TempDir(), ConfigFile), &logs, &builds)
	build := l.Build
	root := t.TempDir()
	l.Build = func(ctx context.Context, cfg FileConfig, force bool) Model {
		model := build(ctx, cfg, force)
		model.BaseRoot = root
		mission, _ := readTeamMission(model.BaseRoot, "s1")
		model.TeamPage = TeamViewPage{Sessions: []TeamSessionPage{{Session: "s1", RepoKey: mission.RepoKey, Created: mission.Created, Mission: mission}}}
		return model
	}
	l.ReadRequests()
	// This fixture models unchanged queue facts. The optional file is the
	// only reason a normal read can need a new projection.
	l.ReadyBytes = func(context.Context, Config, uint64, int64) bool { return true }
	l.Refresh(context.Background(), true)
	for _, mission := range []string{"First verified mission", "Edited mission"} {
		writeTeamMissionAt(t, l.model.BaseRoot, "s1", `{"schema_version":1,"session":"s1","mission":"`+mission+`","updated_at":"2026-12-08T19:00:00Z"}`)
		l.Refresh(context.Background(), false)
		if got := l.model.TeamPage.Sessions[0].Mission.Text; got != mission {
			t.Fatalf("cached mission = %q, want %q", got, mission)
		}
	}
	if builds != 3 {
		t.Fatalf("builds after a missing, new, and edited record = %d, want 3", builds)
	}
	l.Refresh(context.Background(), false)
	if builds != 3 {
		t.Fatalf("unchanged record caused an extra build: %d", builds)
	}
	writeTeamMissionAt(t, l.model.BaseRoot, "s1", `{"schema_version":1,"session":"s1","mission":"Edited mission","updated_at":"2026-12-08T19:00:00Z","repo_key":"team-demo","created":"2026-12-01T09:00:00Z"}`)
	l.Refresh(context.Background(), false)
	if got := l.model.TeamPage.Sessions[0]; got.RepoKey != "team-demo" || got.Created != "2026-12-01T09:00:00Z" || builds != 4 {
		t.Fatalf("repository metadata was not refreshed: %+v, builds %d", got, builds)
	}
}

func TestReadTeamMissionUsesTheMatchingSessionRecord(t *testing.T) {
	root := writeTeamMissionFixture(t, "alpha", `{
		"schema_version": 1,
		"session": "alpha",
		"mission": "Ship the handoff\nwith receipts.",
		"updated_at": "2026-12-08T19:00:00+02:00",
		"repo_key": "team-demo",
		"created": "2026-12-01T09:00:00Z"
	}`)
	got, err := readTeamMission(root, "alpha")
	if err != nil || got.Text != "Ship the handoff\nwith receipts." || got.UpdatedAt != "2026-12-08T19:00:00+02:00" || got.RepoKey != "team-demo" || got.Created != "2026-12-01T09:00:00Z" || got.ReadError {
		t.Fatalf("mission = %+v, err = %v", got, err)
	}
	missing, err := readTeamMission(root, "missing")
	if err != nil || missing != (TeamMission{}) {
		t.Fatalf("missing mission = %+v, err = %v", missing, err)
	}
	root = writeTeamMissionFixture(t, "alpha", `{"schema_version":1,"session":"alpha","repo_key":"team-demo","created":"2026-12-01T09:00:00Z","updated_at":"2026-12-08T19:00:00Z"}`)
	metadata, err := readTeamMission(root, "alpha")
	if err != nil || metadata.Text != "" || metadata.RepoKey != "team-demo" || metadata.Created != "2026-12-01T09:00:00Z" {
		t.Fatalf("metadata without mission = %+v, err = %v", metadata, err)
	}
	unpinned, err := readTeamMission("", "alpha")
	if err == nil || !unpinned.ReadError {
		t.Fatalf("unpinned mission = %+v, err = %v", unpinned, err)
	}
}

func TestReadTeamMissionRefusesASymlink(t *testing.T) {
	root := writeTeamMissionFixture(t, "other", `{"schema_version":1,"session":"alpha","mission":"outside the record","updated_at":"2026-12-08T19:00:00Z"}`)
	if err := os.Symlink(filepath.Join(root, "extensions", "teams", "other.json"), filepath.Join(root, "extensions", "teams", "alpha.json")); err != nil {
		t.Fatal(err)
	}
	got, err := readTeamMission(root, "alpha")
	if err == nil || !got.ReadError || got.Text != "" {
		t.Fatalf("symlink mission = %+v, err = %v", got, err)
	}
}

func TestReadTeamMissionRefusesAnotherSessionOrAnOversizedRecord(t *testing.T) {
	for _, test := range []struct {
		name, data string
	}{
		{name: "path as repo name", data: `{"schema_version":1,"session":"alpha","mission":"visible","updated_at":"2026-12-08T19:00:00Z","repo_key":"../repo"}`},
		{name: "invalid creation time", data: `{"schema_version":1,"session":"alpha","mission":"visible","updated_at":"2026-12-08T19:00:00Z","created":"yesterday"}`},
		{name: "another session", data: `{"schema_version":1,"session":"other","mission":"wrong team","updated_at":"2026-12-08T19:00:00Z"}`},
		{name: "invalid UTF-8", data: "{\"schema_version\":1,\"session\":\"alpha\",\"mission\":\"\xff\",\"updated_at\":\"2026-12-08T19:00:00Z\"}"},
		{name: "unknown field", data: `{"schema_version":1,"session":"alpha","mission":"visible","updated_at":"2026-12-08T19:00:00Z","repo":"inferred"}`},
		{name: "trailing document", data: `{"schema_version":1,"session":"alpha","mission":"visible","updated_at":"2026-12-08T19:00:00Z"} {}`},
		{name: "oversized record", data: `{"schema_version":1,"session":"alpha","mission":"` + strings.Repeat("m", teamMissionRecordLimit) + `","updated_at":"2026-12-08T19:00:00Z"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := writeTeamMissionFixture(t, "alpha", test.data)
			got, err := readTeamMission(root, "alpha")
			if err == nil || !got.ReadError || got.Text != "" {
				t.Fatalf("mission = %+v, err = %v", got, err)
			}
			if strings.Contains(err.Error(), root) {
				t.Fatalf("public error leaks record path: %v", err)
			}
		})
	}
}
