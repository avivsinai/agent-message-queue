package source

import (
	"testing"
	"time"
)

// The board's AMQ source parses the doctor --ops dialog object into the
// roster: one open marker reads open with its fields; an agent without the
// object (an older amq binary) keeps a nil dialog and the board shows it no
// prompt wait.
func TestParseDoctorOpsReadsTheDialogObject(t *testing.T) {
	observed := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	data := []byte(`{"ops":{"agents":[
		{"handle":"stuck","unread_count":0,"dialog":{"state":"open","opened_at":"2026-11-28T11:48:00Z","age_seconds":720,"harness":"claude","what":"Bash"}},
		{"handle":"old","unread_count":0}
	]}}`)
	entries, _, err := parseDoctorOps("s1", data, observed)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %+v, want 2", entries)
	}
	d := entries[0].Dialog
	if d == nil || d.State != "open" || d.OpenedAt != "2026-11-28T11:48:00Z" || d.AgeSeconds != 720 || d.Harness != "claude" || d.What != "Bash" {
		t.Fatalf("dialog = %+v, want the marker's own fields carried unchanged", d)
	}
	if entries[1].Dialog != nil {
		t.Fatalf("dialog = %+v, want nil without a dialog object", entries[1].Dialog)
	}
}
