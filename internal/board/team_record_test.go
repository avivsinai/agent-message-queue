package board

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTeamRecordFixture(t *testing.T, session, data string) string {
	t.Helper()
	root := t.TempDir()
	writeTeamRecordAt(t, root, session, data)
	return root
}

func writeTeamRecordAt(t *testing.T, root, session, data string) {
	t.Helper()
	path := filepath.Join(root, "extensions", "teams", session+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLiveRefreshesTeamRecordWhenOnlyItChanges(t *testing.T) {
	var logs []string
	var builds int
	l := liveFixture(t, filepath.Join(t.TempDir(), ConfigFile), &logs, &builds)
	build := l.Build
	root := t.TempDir()
	l.Build = func(ctx context.Context, cfg FileConfig, force bool) Model {
		model := build(ctx, cfg, force)
		model.BaseRoot = root
		record, _ := readTeamRecord(model.BaseRoot, "s1")
		model.TeamPage = TeamViewPage{Sessions: []TeamSessionPage{{Session: "s1", Created: record.Created, RecordReadError: record.ReadError}}}
		return model
	}
	l.ReadRequests()
	// This fixture models unchanged queue facts. The optional file is the
	// only reason a normal read can need a new projection.
	l.ReadyBytes = func(context.Context, Config, uint64, int64) bool { return true }
	l.Refresh(context.Background(), true)
	start := builds
	for i, created := range []string{"2026-12-01T09:00:00Z", "2026-12-02T09:00:00Z"} {
		writeTeamRecordAt(t, l.model.BaseRoot, "s1", `{"schema_version":1,"session":"s1","created":"`+created+`"}`)
		l.Refresh(context.Background(), false)
		if got := l.model.TeamPage.Sessions[0].Created; got != created {
			t.Fatalf("cached creation time = %q, want %q", got, created)
		}
		if builds != start+i+1 {
			t.Fatalf("record %d caused %d builds", i+1, builds)
		}
	}
	l.Refresh(context.Background(), false)
	if builds != start+2 {
		t.Fatalf("unchanged record caused an extra build: %d", builds)
	}
}

func TestReadTeamRecordUsesTheMatchingSessionAndOptionalCreation(t *testing.T) {
	root := writeTeamRecordFixture(t, "alpha", `{"schema_version":1,"session":"alpha","created":"2026-12-01T09:00:00+02:00"}`)
	got, err := readTeamRecord(root, "alpha")
	if err != nil || got.Created != "2026-12-01T09:00:00+02:00" || got.ReadError {
		t.Fatalf("record = %+v, err = %v", got, err)
	}
	missing, err := readTeamRecord(root, "missing")
	if err != nil || missing != (teamRecord{}) {
		t.Fatalf("missing record = %+v, err = %v", missing, err)
	}
	withoutTime, err := readTeamRecord(writeTeamRecordFixture(t, "alpha", `{"schema_version":1,"session":"alpha"}`), "alpha")
	if err != nil || withoutTime != (teamRecord{}) {
		t.Fatalf("optional creation time = %+v, err = %v", withoutTime, err)
	}
	unpinned, err := readTeamRecord("", "alpha")
	if err == nil || !unpinned.ReadError {
		t.Fatalf("unpinned record = %+v, err = %v", unpinned, err)
	}
}

func TestReadTeamRecordRefusesASymlink(t *testing.T) {
	root := writeTeamRecordFixture(t, "other", `{"schema_version":1,"session":"alpha","created":"2026-12-01T09:00:00Z"}`)
	if err := os.Symlink(filepath.Join(root, "extensions", "teams", "other.json"), filepath.Join(root, "extensions", "teams", "alpha.json")); err != nil {
		t.Fatal(err)
	}
	got, err := readTeamRecord(root, "alpha")
	if err == nil || !got.ReadError || got.Created != "" {
		t.Fatalf("symlink record = %+v, err = %v", got, err)
	}
}

func TestReadTeamRecordRefusesInvalidRecords(t *testing.T) {
	for _, test := range []struct {
		name, data string
	}{
		{name: "stored mission", data: `{"schema_version":1,"session":"alpha","mission":"not the source"}`},
		{name: "stored repository", data: `{"schema_version":1,"session":"alpha","repo_key":"not the source"}`},
		{name: "another session", data: `{"schema_version":1,"session":"other","created":"2026-12-01T09:00:00Z"}`},
		{name: "invalid creation time", data: `{"schema_version":1,"session":"alpha","created":"yesterday"}`},
		{name: "invalid UTF-8", data: "{\"schema_version\":1,\"session\":\"alpha\",\"created\":\"\xff\"}"},
		{name: "unknown field", data: `{"schema_version":1,"session":"alpha","updated_at":"2026-12-08T19:00:00Z"}`},
		{name: "trailing document", data: `{"schema_version":1,"session":"alpha"} {}`},
		{name: "oversized record", data: `{"schema_version":1,"session":"alpha","created":"` + strings.Repeat("m", teamRecordLimit) + `"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := writeTeamRecordFixture(t, "alpha", test.data)
			got, err := readTeamRecord(root, "alpha")
			if err == nil || !got.ReadError || got.Created != "" {
				t.Fatalf("record = %+v, err = %v", got, err)
			}
			if strings.Contains(err.Error(), root) {
				t.Fatalf("public error leaks record path: %v", err)
			}
		})
	}
}
