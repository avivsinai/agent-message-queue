package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestDialogsOpenListsPostedAnswerableDialogsReadOnly(t *testing.T) {
	dir := canonicalTempDir(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(binding.EnvPath, filepath.Join(dir, "remote", "binding.json"))

	seatRoot := filepath.Join(dir, "proj", ".agent-mail", "session1")
	if err := os.MkdirAll(seatRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := processHolder(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	pub, relayKey := strings.Repeat("c", 64), strings.Repeat("d", 64)
	writeMarker(t, dir, machineMarkerDir, map[string]any{
		"name": "_machine", "pubkey": pub, "display_name": "AMQ Remote @ box",
		"relay_key": relayKey, "host": hostStandalone, "worker": self,
		"updated": time.Now().UTC().Format(time.RFC3339),
	})

	live := binding.Binding{
		Carrier: binding.CarrierMailbox,
		Root:    seatRoot,
		Handle:  "claude",
		Harness: "claude",
		Name:    "claude-proj-session1",
		Holder:  self,
	}
	if err := binding.WriteNamed(live); err != nil {
		t.Fatal(err)
	}
	// Write a dead binding to verify --open never mutates bindings by pruning.
	dead := binding.Binding{
		Carrier: binding.CarrierMailbox,
		Root:    seatRoot,
		Handle:  "dead-seat",
		Harness: "claude",
		Name:    "dead-proj-session1",
		Holder:  launch.HolderIdentity{PID: 99999999, ProcessStart: "1"},
	}
	if err := binding.WriteNamed(dead); err != nil {
		t.Fatal(err)
	}

	records := filepath.Join(dir, "remote", "acp", "channels", relayKey, pub)
	if err := os.MkdirAll(records, 0o700); err != nil {
		t.Fatal(err)
	}
	chanRec, _ := json.Marshal(map[string]any{
		"name":       live.Name,
		"identity":   live.SessionIdentity(),
		"reg":        "r1",
		"state":      "active",
		"label":      "claude · proj/session1 @ box",
		"channel_id": "6eff60e4-32ab-48ec-bd3d-f4c97872f370",
	})
	if err := os.WriteFile(filepath.Join(records, live.Name+".json"), chanRec, 0o600); err != nil {
		t.Fatal(err)
	}

	ddir, err := dialog.DirFor(live.Name)
	if err != nil {
		t.Fatal(err)
	}
	posts := filepath.Join(dir, "remote", "acp", "dialogs", live.Name)
	if err := os.MkdirAll(posts, 0o700); err != nil {
		t.Fatal(err)
	}
	markPosted := func(id string) {
		post := `{"channel":"c","event":"` + strings.Repeat("a", 64) + `","text":"posted"}`
		if err := os.WriteFile(filepath.Join(posts, id+".json"), []byte(post), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	opened := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	wantPromptID := "550e8400-e29b-41d4-a716-446655440000"
	// 1. Open, posted, answerable Bash dialog -> must be included without prompt text.
	wantReq := dialog.Request{
		ID:       dialog.NewID(),
		PromptID: wantPromptID,
		Harness:  "claude",
		Tool:     "Bash",
		Text:     "SECRET_TOKEN_MUST_NOT_APPEAR",
		OpenedAt: opened,
		Options: []dialog.Option{
			{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce},
			{N: 2, Label: "Deny", Value: "deny", Deny: true},
		},
	}
	if err := dialog.Open(ddir, wantReq); err != nil {
		t.Fatal(err)
	}
	markPosted(wantReq.ID)

	// 2. Open, unposted dialog -> omitted.
	unposted := dialog.Request{
		ID: dialog.NewID(), Harness: "claude", Tool: "Edit", Text: "edit", OpenedAt: opened.Add(time.Second),
		Options: []dialog.Option{{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce}},
	}
	if err := dialog.Open(ddir, unposted); err != nil {
		t.Fatal(err)
	}

	// 3. Open, posted, option-less (terminal-only) dialog -> omitted.
	terminalOnly := dialog.Request{
		ID: dialog.NewID(), Harness: "pi", Text: "select", OpenedAt: opened.Add(2 * time.Second),
	}
	if err := dialog.Open(ddir, terminalOnly); err != nil {
		t.Fatal(err)
	}
	markPosted(terminalOnly.ID)

	// 4. Answered, posted dialog -> omitted.
	answered := dialog.Request{
		ID: dialog.NewID(), Harness: "claude", Tool: "Bash", Text: "$ pwd", OpenedAt: opened.Add(3 * time.Second),
		Options: []dialog.Option{{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce}},
	}
	if err := dialog.Open(ddir, answered); err != nil {
		t.Fatal(err)
	}
	markPosted(answered.ID)
	if _, err := dialog.WriteAnswer(ddir, dialog.Answer{ID: answered.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if code := run([]string{"dialogs", "--open", "--json"}, nil, &out, io.Discard); code != 0 {
		t.Fatalf("dialogs --open --json exit %d: %s", code, out.String())
	}
	if strings.Contains(out.String(), "SECRET_TOKEN_MUST_NOT_APPEAR") {
		t.Fatalf("dialogs --open leaked prompt text: %s", out.String())
	}
	var got openDialogReport
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode openDialogReport: %v\n%s", err, out.String())
	}
	if got.Schema != "amq/remote-open-dialogs/v1" || got.Machine != agentRunning {
		t.Fatalf("header = %+v; want schema amq/remote-open-dialogs/v1 and running machine", got)
	}
	if len(got.Dialogs) != 1 {
		t.Fatalf("dialogs = %+v; want exactly 1 open posted answerable dialog", got.Dialogs)
	}
	d := got.Dialogs[0]
	if d.ID != wantReq.ID || d.PromptID != wantPromptID || d.Binding != live.Name || d.Root != canonicalDialogRoot(seatRoot) || d.Handle != "claude" || d.Tool != "Bash" {
		t.Fatalf("dialog identity = %+v", d)
	}
	if d.ChannelName != "claude · proj/session1 @ box" {
		t.Fatalf("channel_name = %q", d.ChannelName)
	}
	if wantHint := "React ✅ = 1, ❌ = Deny, or reply a number / yes / no"; d.AnswerHint != wantHint {
		t.Fatalf("answer_hint = %q; want %q", d.AnswerHint, wantHint)
	}

	// Verify read-only: dead binding must not be pruned by --open.
	if _, err := os.Stat(filepath.Join(dir, "remote", "bindings", dead.Name+".json")); err != nil {
		t.Fatalf("dead binding was mutated/pruned by read-only dialogs --open: %v", err)
	}
}
