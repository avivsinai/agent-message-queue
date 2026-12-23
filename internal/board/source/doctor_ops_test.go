package source

import (
	"bytes"
	"errors"
	"log"
	"strings"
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
		{"handle":"stuck","unread_count":0,"dialog":{"state":"open","opened_at":"2026-11-28T11:48:00Z","age_seconds":720,"harness":"claude","what":"Bash","prompt_id":"550e8400-e29b-41d4-a716-446655440000"}},
		{"handle":"old","unread_count":0},
		{"handle":"managed","unread_count":0,"doorbell":{"state":"not_running","reason":"holder pid is not running","process_gone":true}}
	]}}`)
	entries, _, err := parseDoctorOps("s1", data, observed)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("entries = %+v, want 3", entries)
	}
	d := entries[0].Dialog
	if d == nil || d.State != "open" || d.OpenedAt != "2026-11-28T11:48:00Z" || d.AgeSeconds != 720 || d.Harness != "claude" || d.What != "Bash" || d.PromptID != "550e8400-e29b-41d4-a716-446655440000" {
		t.Fatalf("dialog = %+v, want the marker's own fields carried unchanged", d)
	}
	if entries[1].Dialog != nil || entries[1].Doorbell != nil {
		t.Fatalf("older amq facts = %+v, want nil new fields", entries[1])
	}
	if entries[2].Doorbell == nil || entries[2].Doorbell.State != "not_running" || entries[2].Doorbell.Reason != "holder pid is not running" {
		t.Fatalf("doorbell = %+v", entries[2].Doorbell)
	}
	if !entries[2].Doorbell.ProcessGone {
		t.Fatal("doorbell lost process-gone evidence")
	}
}

func TestParseDoctorOpsReadsHookActivity(t *testing.T) {
	// The board never reads the native hook session ID, so intake drops it.
	data := []byte(`{"ops":{"agents":[{"handle":"worker","presence_status":"finished","hook_activity":{"state":"running","observed_at":"2026-11-28T11:59:00Z","background_active":true,"session_id":"session-1"}}]}}`)
	entries, _, err := parseDoctorOps("s1", data, time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %+v, err=%v", entries, err)
	}
	a := entries[0].HookActivity
	if entries[0].PresenceStatus != "finished" || a == nil || a.State != "running" || a.ObservedAt != "2026-11-28T11:59:00Z" || !a.BackgroundActive || a.SessionID != "" {
		t.Fatalf("hook activity = %+v, manual status = %q", a, entries[0].PresenceStatus)
	}
}

func TestParseDoctorOpsRefusesQueueErrorText(t *testing.T) {
	var logs bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	_, _, err := parseDoctorOps("s1", []byte(`{"error":"open /private/queue/agents: permission denied"}`), time.Now())
	if !errors.Is(err, errDoctorReported) {
		t.Fatalf("error = %v, want the fixed doctor error", err)
	}
	if !strings.Contains(logs.String(), "/private/queue/agents") {
		t.Fatalf("private doctor log lost the raw cause: %q", logs.String())
	}
}

func TestParseDoctorOpsReadsDoorbellDelivery(t *testing.T) {
	data := []byte(`{"ops":{"agents":[{"handle":"pi","presence_source":"notifier_live","doorbell_delivery":{"state":"queued","attempt_id":"doorbell-abc-1","generation":"gen-1","observed_at":"2026-11-28T11:58:00Z","age_source":"enqueued","age_seconds":120,"inspect":"amq wake check --me pi"}}]}}`)
	entries, _, err := parseDoctorOps("s1", data, time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %+v, err=%v", entries, err)
	}
	d := entries[0].DoorbellDelivery
	if d == nil || d.State != "queued" || d.AttemptID != "doorbell-abc-1" || d.Generation != "gen-1" || d.AgeSource != "enqueued" || d.ObservedAt != "2026-11-28T11:58:00Z" {
		t.Fatalf("doorbell delivery = %+v", d)
	}
}
